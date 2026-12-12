package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed web/*
var webFiles embed.FS

type webSession struct {
	CSRF    string
	Expires time.Time
}
type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]webSession
	login    loginThrottle
}

type dashboard struct {
	cfg      Config
	worker   *worker
	password [32]byte
	demo     bool
	*sessionStore
	reload   chan struct{}
	changeMu sync.Mutex
	applying atomic.Bool
}

func newDashboard(cfg Config, w *worker, demo bool) *dashboard {
	return &dashboard{cfg: cfg, worker: w, password: sha256.Sum256([]byte(cfg.WebPassword)), demo: demo,
		sessionStore: &sessionStore{sessions: map[string]webSession{}}, reload: make(chan struct{}, 1)}
}

func (d *dashboard) routes() http.Handler {
	mux := http.NewServeMux()
	fsys, _ := fs.Sub(webFiles, "web")
	for _, asset := range []string{"style.css", "app.js", "locale.js", "settings.js", "monitor.js"} {
		mux.HandleFunc("GET /"+asset, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, fsys, asset)
		})
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, fsys, "index.html")
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { respond(w, 200, map[string]bool{"ok": true}) })
	mux.HandleFunc("POST /login", d.login)
	protected := func(pattern string, fn http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			_, sess, ok := d.session(r)
			if !ok {
				problem(w, http.StatusUnauthorized, errors.New("请登录管理后台"))
				return
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead &&
				subtle.ConstantTimeCompare([]byte(sess.CSRF), []byte(r.Header.Get("X-CSRF-Token"))) != 1 {
				problem(w, http.StatusForbidden, errors.New("操作来源校验失败"))
				return
			}
			fn(w, r)
		})
	}
	protected("POST /manage/logout", d.logout)
	protected("GET /manage/state", d.state)
	protected("GET /manage/queue", d.queue)
	protected("POST /manage/queue", d.queueAction)
	protected("POST /manage/link", d.enqueueLink)
	protected("POST /manage/history", d.enqueueHistory)
	protected("GET /manage/dialogs", d.dialogs)
	protected("GET /manage/monitors", d.listMonitors)
	protected("PUT /manage/monitors", d.putMonitor)
	protected("DELETE /manage/monitors", d.removeMonitor)
	protected("GET /manage/account", d.getAccount)
	protected("POST /manage/account", d.account)
	protected("GET /manage/accounts", func(w http.ResponseWriter, r *http.Request) { respond(w, 200, d.accountViews()) })
	protected("POST /manage/accounts", d.addAccount)
	protected("PUT /manage/link/preferences", d.putLinkPreferences)
	protected("GET /manage/files", d.files)
	protected("GET /manage/download", d.file)
	protected("GET /manage/thumbnail", d.file)
	protected("POST /manage/files/delete", d.deleteFiles)
	protected("GET /manage/settings", d.getSettings)
	protected("PUT /manage/settings", d.putSettings)
	protected("POST /manage/settings/check-directory", d.checkDirectory)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		access, ok := requestAccess(r, d.cfg.TrustedProxies)
		if !ok || len(d.cfg.AllowedClients) > 0 && !containsIP(d.cfg.AllowedClients, access.ip) {
			problem(w, http.StatusForbidden, errors.New("客户端地址或代理配置不受信任"))
			return
		}
		if !access.secure && (!access.private() || d.cfg.SecureCookies && r.URL.Path != "/health") {
			problem(w, http.StatusForbidden, errors.New("请通过 HTTPS 访问管理后台"))
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			scheme := "http"
			if access.secure {
				scheme = "https"
			}
			u, err := url.Parse(r.Header.Get("Origin"))
			if err != nil || u.User != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) ||
				u.Scheme != scheme || u.Path != "" || u.RawQuery != "" || u.Fragment != "" ||
				r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				problem(w, http.StatusForbidden, errors.New("拒绝跨站操作"))
				return
			}
		}
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientAccessKey{}, access)))
	})
}

func respond(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func problem(w http.ResponseWriter, code int, err error) {
	respond(w, code, map[string]string{"error": err.Error()})
}
func readJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if kind != "application/json" {
		problem(w, 415, errors.New("仅接受 JSON 操作"))
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil || decoder.Decode(new(any)) != io.EOF {
		problem(w, 400, errors.New("请求格式无效"))
		return false
	}
	return true
}

func (d *dashboard) session(r *http.Request) (string, webSession, bool) {
	c, err := r.Cookie("tdm_session")
	if err != nil {
		return "", webSession{}, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	item, ok := d.sessions[c.Value]
	if !ok || time.Now().After(item.Expires) {
		delete(d.sessions, c.Value)
		return "", webSession{}, false
	}
	return c.Value, item, true
}

func (d *dashboard) cookie(w http.ResponseWriter, r *http.Request, token string, seconds int) {
	access := r.Context().Value(clientAccessKey{}).(clientAccess)
	http.SetCookie(w, &http.Cookie{Name: "tdm_session", Value: token, Path: "/", MaxAge: seconds,
		HttpOnly: true, Secure: access.secure, SameSite: http.SameSiteStrictMode})
}
func (d *dashboard) login(w http.ResponseWriter, r *http.Request) {
	source := r.Context().Value(clientAccessKey{}).(clientAccess).loginSource()
	if wait := d.sessionStore.login.reserve(source, time.Now()); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		problem(w, http.StatusTooManyRequests, errors.New("登录尝试过多，请稍后再试"))
		return
	}
	var input struct{ Password string }
	if !readJSON(w, r, &input) {
		return
	}
	digest := sha256.Sum256([]byte(input.Password))
	if subtle.ConstantTimeCompare(digest[:], d.password[:]) != 1 {
		problem(w, 401, errors.New("管理密码不正确"))
		return
	}
	d.sessionStore.login.reset(source)
	old, _, _ := d.session(r)
	token := newID() + newID()
	d.mu.Lock()
	delete(d.sessions, old)
	for key, value := range d.sessions {
		if time.Now().After(value.Expires) {
			delete(d.sessions, key)
		}
	}
	d.sessions[token] = webSession{newID() + newID(), time.Now().Add(12 * time.Hour)}
	d.mu.Unlock()
	d.cookie(w, r, token, 43200)
	respond(w, 200, map[string]bool{"ok": true})
}

func (d *dashboard) logout(w http.ResponseWriter, r *http.Request) {
	key, _, _ := d.session(r)
	d.mu.Lock()
	delete(d.sessions, key)
	d.mu.Unlock()
	d.cookie(w, r, "", -1)
	respond(w, 200, map[string]bool{"ok": true})
}

func (d *dashboard) state(w http.ResponseWriter, r *http.Request) {
	_, s, _ := d.session(r)
	type publicDestination struct{ ID, Name, Type string }
	list := make([]publicDestination, 0, len(d.cfg.Destinations))
	for _, target := range d.cfg.Destinations {
		list = append(list, publicDestination{target.ID, target.Name, target.Type})
	}
	preferences, err := d.worker.queue.linkPreferences(r.Context())
	if err != nil {
		problem(w, 500, err)
		return
	}
	respond(w, 200, map[string]any{"csrf": s.CSRF, "destinations": list, "account": d.worker.source.state(),
		"accounts": d.accountViews(), "linkPreferences": preferences, "version": version, "demo": d.demo})
}

type taskView struct {
	ID, Kind, Name, Source, State, Error, Phase string
	Created, Ready, Size, Received              int64
	Scanned, Found                              int
	Targets                                     []string
	Completed                                   map[string]string
	Cleanup                                     string `json:",omitempty"`
}

func (d *dashboard) queue(w http.ResponseWriter, r *http.Request) {
	taskList, err := d.worker.queue.snapshot(r.Context())
	if err != nil {
		problem(w, 500, errors.New("读取队列失败"))
		return
	}
	d.worker.mu.Lock()
	result := make([]taskView, 0, len(taskList))
	for _, t := range taskList {
		view := taskView{ID: t.ID, Kind: t.Kind, Name: t.Name, Source: t.Peer.Title, State: t.State, Error: t.Error,
			Created: t.Created, Ready: t.Ready, Size: t.Size, Scanned: t.Scanned, Found: t.Found, Targets: t.Targets,
			Completed: t.Completed, Cleanup: t.Cleanup}
		if view.Source == "" {
			view.Source = t.Input
		}
		if view.Name == "" {
			view.Name = view.Source
		}
		if active := d.worker.active[t.ID]; t.State == "running" && active != nil {
			view.Received = active.bytes.Load()
			view.Phase = active.phase.Load().(string)
		}
		result = append(result, view)
	}
	d.worker.mu.Unlock()
	respond(w, 200, result)
}
func (d *dashboard) queueAction(w http.ResponseWriter, r *http.Request) {
	var input struct{ ID, Action string }
	if !readJSON(w, r, &input) {
		return
	}
	if err := d.worker.manipulate(r.Context(), input.ID, input.Action); err != nil {
		problem(w, 400, err)
		return
	}
	respond(w, 200, map[string]bool{"ok": true})
}

func (d *dashboard) enqueueLink(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Links    []string
		Targets  []string
		Accounts []string
	}
	if !readJSON(w, r, &input) {
		return
	}
	if !d.targetsAllowed(input.Targets) || len(input.Links) == 0 || len(input.Links) > 100 {
		problem(w, 400, errors.New("请选择下载目录，每次可添加 1 至 100 条链接"))
		return
	}
	keys := input.Accounts
	if keys == nil {
		keys = []string{primaryAccount}
	}
	if len(keys) == 0 {
		problem(w, 400, errors.New("请选择至少一个 Telegram 账号"))
		return
	}
	owners, err := d.linkOwners(keys, true)
	if err != nil {
		problem(w, 409, err)
		return
	}
	var list []Task
	for _, link := range input.Links {
		peer, post, err := parseLink(link)
		if err != nil {
			problem(w, 400, err)
			return
		}
		task := Task{Kind: "download", Input: peer, Post: post, Name: fmt.Sprintf("%s / %d", peer, post), Targets: input.Targets}
		if len(owners) > 1 {
			task.Accounts = owners
		}
		list = append(list, task)
	}
	var preferences *linkPreferences
	if input.Accounts != nil {
		preferences = &linkPreferences{Accounts: keys, Targets: input.Targets}
	}
	if err := d.worker.addFor(r.Context(), owners[0], list, preferences); err != nil {
		problem(w, 500, err)
		return
	}
	respond(w, 201, map[string]int{"added": len(list)})
}

func (d *dashboard) targetsAllowed(list []string) bool {
	if len(list) == 0 || len(list) > len(d.cfg.Destinations) {
		return false
	}
	seen := map[string]bool{}
	for _, id := range list {
		if _, ok := d.worker.targets[id]; !ok || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func (d *dashboard) enqueueHistory(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Chat, Mode, Account         string
		Limit, Offset, From, Before int
		Targets                     []string
	}
	if !readJSON(w, r, &input) {
		return
	}
	input.Chat = strings.TrimSpace(input.Chat)
	if !d.targetsAllowed(input.Targets) || input.Chat == "" || len(input.Chat) > 100 || input.Limit < 0 || input.Limit > 50000 ||
		input.Offset < 0 || input.From < 0 || input.Before < 0 || input.Before > 0 && input.From >= input.Before ||
		!slices.Contains([]string{"older", "newer", "rescan"}, input.Mode) {
		problem(w, 400, errors.New("请检查聊天、范围、条数和下载目录"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	source := d.telegramAccount(input.Account)
	if source == nil || source.state().Step != "ready" {
		problem(w, 409, errLogin)
		return
	}
	owner := source.state().ID
	p, err := source.resolve(ctx, input.Chat)
	if err != nil {
		problem(w, 400, err)
		return
	}
	task := Task{Kind: "history", Name: p.Title, Peer: p, Targets: input.Targets, Limit: input.Limit, Cursor: input.Offset, From: input.From, Before: input.Before}
	if task.Cursor == 0 && input.From == 0 && input.Before == 0 && input.Mode != "rescan" {
		position, err := d.worker.queue.position(ctx, scopeOf(owner, p, input.Targets))
		if err != nil {
			problem(w, 500, err)
			return
		}
		if input.Mode == "older" {
			task.Cursor = position.Oldest
		} else {
			task.MinID = position.Newest
		}
	}
	if current := source.state(); current.ID != owner || current.Step != "ready" {
		problem(w, 409, errLogin)
		return
	}
	if err := d.worker.addFor(ctx, owner, []Task{task}, nil); err != nil {
		problem(w, 500, err)
		return
	}
	respond(w, 201, map[string]bool{"ok": true})
}

func (d *dashboard) dialogs(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	source := d.telegramAccount(r.URL.Query().Get("account"))
	if source == nil {
		problem(w, 404, errLogin)
		return
	}
	p, err := source.dialogs(ctx)
	if err != nil {
		problem(w, 400, err)
		return
	}
	monitorPicker := r.URL.Query().Get("picker") == "monitor"
	channels := make(map[int64]bool)
	if monitorPicker {
		for _, item := range p {
			if item.Kind == "channel" {
				channels[item.ID] = true
			}
		}
	}
	result := make([]map[string]any, 0, len(p))
	for _, item := range p {
		if r.URL.Query().Get("channels") == "1" && !item.Broadcast {
			continue
		}
		if monitorPicker && item.Kind == "chat" && item.migratedTo != 0 && channels[item.migratedTo] {
			continue
		}
		result = append(result, map[string]any{
			"key": item.key(), "title": item.Title, "kind": item.Kind, "broadcast": item.Broadcast,
			"migrated": item.migratedTo != 0,
		})
	}
	respond(w, 200, result)
}

func (d *dashboard) telegramAccount(key string) telegramSource {
	if key == "" || key == primaryAccount {
		return d.worker.source
	}
	if d.worker.accounts != nil {
		if account := d.worker.accounts.get(key); account != nil {
			return account
		}
	}
	return nil
}

func (d *dashboard) accountViews() []accountView {
	if d.worker.accounts != nil {
		return d.worker.accounts.views()
	}
	state := d.worker.source.state()
	return []accountView{{Key: primaryAccount, DisplayName: state.Label, AccountState: state, monitorOwner: state.ID}}
}

func (d *dashboard) getAccount(w http.ResponseWriter, r *http.Request) {
	source := d.telegramAccount(r.URL.Query().Get("account"))
	if source == nil {
		problem(w, 404, errLogin)
		return
	}
	respond(w, 200, source.state())
}

func (d *dashboard) addAccount(w http.ResponseWriter, r *http.Request) {
	if d.worker.accounts == nil {
		problem(w, 400, errors.New("当前模式无法添加 Telegram 账号"))
		return
	}
	view, err := d.worker.accounts.add(d.worker)
	if err != nil {
		problem(w, 400, err)
		return
	}
	respond(w, 201, view)
}

func (d *dashboard) account(w http.ResponseWriter, r *http.Request) {
	var input struct{ Step, Value, Account string }
	if !readJSON(w, r, &input) {
		return
	}
	if len(input.Value) > 256 {
		problem(w, 400, errors.New("登录输入过长"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	source := d.telegramAccount(input.Account)
	if source == nil {
		problem(w, 404, errLogin)
		return
	}
	var err error
	if a, ok := source.(*account); ok && d.worker.accounts != nil {
		err = d.worker.accounts.login(ctx, a, input.Step, input.Value)
	} else {
		err = source.login(ctx, input.Step, input.Value)
	}
	if err != nil {
		problem(w, 400, err)
		return
	}
	if a, ok := source.(*account); ok {
		key := input.Account
		if key == "" {
			key = primaryAccount
		}
		respond(w, 200, a.view(key))
		return
	}
	respond(w, 200, source.state())
}

func (d *dashboard) openDirectory(w http.ResponseWriter, r *http.Request, id string) (volume, bool) {
	dst, ok := d.worker.targets[id]
	if !ok {
		problem(w, 404, errors.New("找不到下载目录"))
		return nil, false
	}
	v, err := openVolume(r.Context(), dst)
	if err != nil {
		problem(w, 503, errors.New("下载目录不可用，请检查连接和权限"))
		return nil, false
	}
	return v, true
}
func (d *dashboard) files(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	dir := query.Get("dir")
	if dir != "" && !safeRelative(dir) {
		problem(w, 400, os.ErrInvalid)
		return
	}
	v, ok := d.openDirectory(w, r, query.Get("target"))
	if !ok {
		return
	}
	defer v.Close()
	result, err := v.list(r.Context(), dir)
	if err != nil {
		problem(w, 503, errors.New("读取目录失败，请检查连接和权限"))
		return
	}
	respond(w, 200, result)
}

func (d *dashboard) file(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	name := query.Get("path")
	if !safeRelative(name) {
		problem(w, 400, os.ErrInvalid)
		return
	}
	v, ok := d.openDirectory(w, r, query.Get("target"))
	if !ok {
		return
	}
	defer v.Close()
	file, info, err := v.open(r.Context(), name)
	if err != nil {
		problem(w, 404, errors.New("文件已移走或不可访问"))
		return
	}
	defer file.Close()
	if r.URL.Path == "/manage/thumbnail" {
		const max = 4 << 20
		if info.Size > max {
			w.WriteHeader(415)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(file, max+1))
		if err != nil || len(raw) > max {
			w.WriteHeader(415)
			return
		}
		kind := http.DetectContentType(raw)
		if !slices.Contains([]string{"image/jpeg", "image/png", "image/gif", "image/webp", "image/bmp"}, kind) {
			w.WriteHeader(415)
			return
		}
		w.Header().Set("Content-Type", kind)
		_, _ = w.Write(raw)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(name)}))
	if info.Size >= 0 {
		h.Set("Content-Length", strconv.FormatInt(info.Size, 10))
	}
	_, _ = io.Copy(w, file)
}

func (d *dashboard) deleteFiles(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Target string
		Paths  []string
	}
	if !readJSON(w, r, &input) {
		return
	}
	if len(input.Paths) == 0 || len(input.Paths) > 100 {
		problem(w, 400, os.ErrInvalid)
		return
	}
	for _, name := range input.Paths {
		if !safeRelative(name) {
			problem(w, 400, os.ErrInvalid)
			return
		}
	}
	v, ok := d.openDirectory(w, r, input.Target)
	if !ok {
		return
	}
	defer v.Close()
	var failed []string
	deleted := 0
	for _, name := range input.Paths {
		if err := v.remove(r.Context(), name); err != nil {
			failed = append(failed, path.Base(name))
		} else {
			deleted++
		}
	}
	respond(w, 200, map[string]any{"deleted": deleted, "failed": failed})
}
