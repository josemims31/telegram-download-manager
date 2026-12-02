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
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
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
}

type dashboard struct {
	cfg      Config
	worker   *worker
	update   *updater
	password [32]byte
	demo     bool
	*sessionStore
	reload   chan struct{}
	changeMu sync.Mutex
	applying bool
}

func newDashboard(cfg Config, w *worker, u *updater, demo bool) *dashboard {
	return &dashboard{cfg: cfg, worker: w, update: u, password: sha256.Sum256([]byte(cfg.WebPassword)), demo: demo,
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
	protected("GET /manage/account", func(w http.ResponseWriter, r *http.Request) { respond(w, 200, d.worker.source.state()) })
	protected("POST /manage/account", d.account)
	protected("GET /manage/files", d.files)
	protected("GET /manage/download", d.file)
	protected("GET /manage/thumbnail", d.file)
	protected("POST /manage/files/delete", d.deleteFiles)
	protected("GET /manage/update", d.updateInfo)
	protected("POST /manage/update", d.checkUpdate)
	protected("POST /manage/update/install", d.installUpdate)
	protected("GET /manage/settings", d.getSettings)
	protected("PUT /manage/settings", d.putSettings)
	protected("GET /manage/local-folders", d.localFolders)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(d.cfg.AllowedClients) > 0 {
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			ip := net.ParseIP(host)
			permitted := false
			for _, addr := range d.cfg.AllowedClients {
				_, network, err := net.ParseCIDR(addr)
				if err == nil && network.Contains(ip) {
					permitted = true
					break
				}
			}
			if !permitted {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
		}
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			origin := r.Header.Get("Origin")
			u, err := url.Parse(origin)
			if err != nil || u.User != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) ||
				(u.Scheme != "http" && u.Scheme != "https") || r.Header.Get("Sec-Fetch-Site") == "cross-site" ||
				(d.cfg.SecureCookies && u.Scheme != "https") {
				problem(w, http.StatusForbidden, errors.New("拒绝跨站操作"))
				return
			}
		}
		mux.ServeHTTP(w, r)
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

func (d *dashboard) cookie(w http.ResponseWriter, token string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: "tdm_session", Value: token, Path: "/", MaxAge: seconds,
		HttpOnly: true, Secure: d.cfg.SecureCookies, SameSite: http.SameSiteStrictMode})
}
func (d *dashboard) login(w http.ResponseWriter, r *http.Request) {
	var input struct{ Password string }
	if !readJSON(w, r, &input) {
		return
	}
	digest := sha256.Sum256([]byte(input.Password))
	if subtle.ConstantTimeCompare(digest[:], d.password[:]) != 1 {
		problem(w, 401, errors.New("管理密码不正确"))
		return
	}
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
	d.cookie(w, token, 43200)
	respond(w, 200, map[string]bool{"ok": true})
}

func (d *dashboard) logout(w http.ResponseWriter, r *http.Request) {
	key, _, _ := d.session(r)
	d.mu.Lock()
	delete(d.sessions, key)
	d.mu.Unlock()
	d.cookie(w, "", -1)
	respond(w, 200, map[string]bool{"ok": true})
}

func (d *dashboard) state(w http.ResponseWriter, r *http.Request) {
	_, s, _ := d.session(r)
	type publicDestination struct{ ID, Name, Type string }
	list := make([]publicDestination, 0, len(d.cfg.Destinations))
	for _, target := range d.cfg.Destinations {
		list = append(list, publicDestination{target.ID, target.Name, target.Type})
	}
	respond(w, 200, map[string]any{"csrf": s.CSRF, "destinations": list, "account": d.worker.source.state(), "version": version, "demo": d.demo,
		"updateMode": d.cfg.Updates.Mode, "updateConfigured": d.cfg.Updates.Repository != ""})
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
	active := d.worker.active
	received := d.worker.bytes.Load()
	phase := d.worker.phase.Load().(string)
	d.worker.mu.Unlock()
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
		if active == t.ID {
			view.Received = received
			view.Phase = phase
		}
		result = append(result, view)
	}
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
		Links   []string
		Targets []string
	}
	if !readJSON(w, r, &input) {
		return
	}
	if !d.targetsAllowed(input.Targets) || len(input.Links) == 0 || len(input.Links) > 100 {
		problem(w, 400, errors.New("请选择保存目录，每次可添加 1 至 100 条链接"))
		return
	}
	if d.worker.source.state().Step != "ready" {
		problem(w, 409, errLogin)
		return
	}
	var list []Task
	for _, link := range input.Links {
		peer, post, err := parseLink(link)
		if err != nil {
			problem(w, 400, err)
			return
		}
		list = append(list, Task{Kind: "download", Input: peer, Post: post, Name: fmt.Sprintf("%s / %d", peer, post), Targets: input.Targets})
	}
	if err := d.worker.addMany(r.Context(), list); err != nil {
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
		Chat, Mode                  string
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
		problem(w, 400, errors.New("请检查聊天、范围、条数和保存目录"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	p, err := d.worker.source.resolve(ctx, input.Chat)
	if err != nil {
		problem(w, 400, err)
		return
	}
	task := Task{Kind: "history", Name: p.Title, Peer: p, Targets: input.Targets, Limit: input.Limit, Cursor: input.Offset, From: input.From, Before: input.Before}
	if task.Cursor == 0 && input.From == 0 && input.Before == 0 && input.Mode != "rescan" {
		position, err := d.worker.queue.position(ctx, scopeOf(d.worker.source.state().ID, p, input.Targets))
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
	if err := d.worker.add(ctx, task); err != nil {
		problem(w, 500, err)
		return
	}
	respond(w, 201, map[string]bool{"ok": true})
}

func (d *dashboard) dialogs(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	p, err := d.worker.source.dialogs(ctx)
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

func (d *dashboard) account(w http.ResponseWriter, r *http.Request) {
	var input struct{ Step, Value string }
	if !readJSON(w, r, &input) {
		return
	}
	if len(input.Value) > 256 {
		problem(w, 400, errors.New("登录输入过长"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	if err := d.worker.source.login(ctx, input.Step, input.Value); err != nil {
		problem(w, 400, err)
		return
	}
	respond(w, 200, d.worker.source.state())
}

func (d *dashboard) openDirectory(w http.ResponseWriter, r *http.Request, id string) (volume, bool) {
	dst, ok := d.worker.targets[id]
	if !ok {
		problem(w, 404, errors.New("找不到保存目录"))
		return nil, false
	}
	v, err := openVolume(r.Context(), dst)
	if err != nil {
		problem(w, 503, errors.New("保存目录不可用，请检查连接和权限"))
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

func (d *dashboard) updateInfo(w http.ResponseWriter, r *http.Request) {
	respond(w, 200, d.update.status())
}
func (d *dashboard) checkUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if !readJSON(w, r, &body) {
		return
	}
	if err := d.update.check(r.Context(), false, ""); err != nil {
		problem(w, 400, err)
		return
	}
	respond(w, 200, d.update.status())
}

func (d *dashboard) installUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct{ Version string }
	if !readJSON(w, r, &body) {
		return
	}
	if d.demo || !releaseTag.MatchString(body.Version) || !newer(body.Version, version) {
		problem(w, http.StatusBadRequest, errors.New("请选择检查到的较新版本。"))
		return
	}
	if err := d.update.check(r.Context(), true, body.Version); err != nil {
		problem(w, http.StatusBadRequest, err)
		return
	}
	respond(w, http.StatusAccepted, d.update.status())
}
