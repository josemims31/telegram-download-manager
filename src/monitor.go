package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const monitorPageSize = 40
const monitorProtected = "受保护的附件会被跳过"

var monitorMediaTypes = []string{"image", "video", "audio", "file"}

func normalizeMediaTypes(types []string) ([]string, bool) {
	ordered := make([]string, 0, len(monitorMediaTypes))
	for _, kind := range monitorMediaTypes {
		if slices.Contains(types, kind) {
			ordered = append(ordered, kind)
		}
	}
	if len(ordered) != len(types) {
		return nil, false
	}
	if len(ordered) == len(monitorMediaTypes) {
		return nil, true
	}
	return ordered, true
}

func acceptsMediaType(types []string, kind string) bool {
	return types == nil || slices.Contains(types, kind)
}

type monitorOptions struct {
	Peer        Peer
	Targets     []string
	DeleteAfter bool
	Helpers     []monitorHelper `json:",omitempty"`
	// Older rules omitted MediaTypes to select all. An explicit empty
	// array is kept on disk so it continues to select none after a reload.
	MediaTypes []string
}

func (o monitorOptions) enabled() bool {
	return len(o.Targets) > 0 && (o.MediaTypes == nil || len(o.MediaTypes) > 0)
}

type channelMonitor struct {
	monitorOptions
	Owner                   int64
	Revision, LastError     string
	Cursor, Offset, Highest int
}

const monitorColumns = "owner,revision,options,cursor,offset,highest,last_error"

func readMonitor(row scanner) (channelMonitor, error) {
	var m channelMonitor
	var options []byte
	if err := row.Scan(&m.Owner, &m.Revision, &options, &m.Cursor, &m.Offset, &m.Highest, &m.LastError); err != nil {
		return m, err
	}
	return m, json.Unmarshal(options, &m.monitorOptions)
}

func monitorStorageKey(p Peer) any {
	// Keep the integer keys created by v0.1.7. Other peer types use distinct text keys.
	if p.Kind == "channel" {
		return p.ID
	}
	return p.key()
}

func (q *queue) monitor(ctx context.Context, owner int64, peer Peer) (channelMonitor, error) {
	return readMonitor(q.db.QueryRowContext(ctx, "SELECT "+monitorColumns+" FROM channel_monitors WHERE owner=? AND channel=?", owner, monitorStorageKey(peer)))
}

func (q *queue) monitors(ctx context.Context, owner int64) ([]channelMonitor, error) {
	rows, err := q.db.QueryContext(ctx, "SELECT "+monitorColumns+" FROM channel_monitors WHERE owner=? ORDER BY channel", owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []channelMonitor
	for rows.Next() {
		m, err := readMonitor(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, m)
	}
	return result, rows.Err()
}

func (q *queue) putMonitor(ctx context.Context, m channelMonitor, expected string, resetCursor bool) (bool, error) {
	options, err := json.Marshal(m.monitorOptions)
	if err != nil {
		return false, err
	}
	var r sql.Result
	if expected == "" {
		r, err = q.db.ExecContext(ctx, `INSERT INTO channel_monitors(owner,channel,revision,options,cursor) VALUES(?,?,?,?,?)
			ON CONFLICT(owner,channel) DO NOTHING`, m.Owner, monitorStorageKey(m.Peer), m.Revision, string(options), m.Cursor)
	} else {
		r, err = q.db.ExecContext(ctx, `UPDATE channel_monitors SET revision=?,options=?,last_error='',
			cursor=CASE WHEN ? THEN ? ELSE cursor END,offset=CASE WHEN ? THEN 0 ELSE offset END,
			highest=CASE WHEN ? THEN 0 ELSE highest END
			WHERE owner=? AND channel=? AND revision=?`, m.Revision, string(options), resetCursor, m.Cursor,
			resetCursor, resetCursor, m.Owner, monitorStorageKey(m.Peer), expected)
	}
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}

func (q *queue) advanceMonitor(ctx context.Context, old, next channelMonitor, tasks []Task) (bool, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, `UPDATE channel_monitors SET cursor=?,offset=?,highest=?,last_error=?
		WHERE owner=? AND channel=? AND revision=? AND cursor=? AND offset=?`,
		next.Cursor, next.Offset, next.Highest, next.LastError, old.Owner, monitorStorageKey(old.Peer), old.Revision, old.Cursor, old.Offset)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	for _, task := range tasks {
		if err := saveTask(ctx, tx, task); err != nil {
			return false, err
		}
	}
	err = tx.Commit()
	return err == nil, err
}

func (w *worker) wakeMonitors() {
	select {
	case w.monitorWake <- struct{}{}:
	default:
	}
}

func (w *worker) monitorLoop(ctx context.Context, updates *monitorUpdates, fallback <-chan time.Time) {
	w.monitorAccount(ctx, w.source, updates, fallback, w.monitorWake)
}

func (w *worker) monitorAccount(ctx context.Context, source telegramSource, updates *monitorUpdates, fallback <-chan time.Time, edited <-chan struct{}) {
	joinedChannels := make(map[string]bool)
	retry := make(map[string]bool)
	var owner int64
	var waitUntil time.Time
	var retryAll bool
	for ctx.Err() == nil {
		var peers map[string]int
		var all bool
		select {
		case <-ctx.Done():
			return
		case <-fallback:
			peers = make(map[string]int)
			for key, joined := range joinedChannels {
				if !joined {
					peers[key] = 0
				}
			}
			for key := range retry {
				peers[key] = 0
			}
		case <-edited:
			all = true
		case <-updates.wake:
			peers, all = updates.take()
		}
		state := source.state()
		if state.Step != "ready" {
			continue
		}
		if owner != state.ID {
			clear(joinedChannels)
			clear(retry)
			owner, all, waitUntil = state.ID, true, time.Time{}
		}
		if time.Now().Before(waitUntil) {
			continue
		}
		all = all || retryAll
		if !all && len(peers) == 0 {
			continue
		}
		retryAll = false
		rules, err := w.queue.monitors(ctx, owner)
		if err != nil {
			if ctx.Err() == nil {
				log.Print("读取自动下载设置失败")
				retryAll = true
			}
			continue
		}
		if all {
			active := make(map[string]bool, len(rules))
			for _, rule := range rules {
				active[rule.Peer.key()] = rule.enabled()
			}
			for key := range joinedChannels {
				if !active[key] {
					delete(joinedChannels, key)
				}
			}
			clear(retry)
		}
		for _, rule := range rules {
			key := rule.Peer.key()
			messageID, pending := peers[key]
			if !rule.enabled() || !all && !pending {
				continue
			}
			if !all && messageID > 0 && rule.Offset == 0 && messageID <= rule.Cursor {
				continue
			}
			current, joined, err := w.checkMonitorFor(ctx, source, rule)
			if ctx.Err() != nil {
				return
			}
			if rule.Peer.Kind == "channel" {
				// Preserve the existing fallback for public conversations
				// where the account is not subscribed to updates.
				if joined != nil {
					joinedChannels[key] = *joined
				} else if _, known := joinedChannels[key]; !known {
					joinedChannels[key] = messageID > 0
					if a, ok := source.(*account); ok && err == nil && messageID == 0 {
						op, cancel := context.WithTimeout(ctx, 5*time.Second)
						if member := a.monitorChannelMembership(op, rule); member != nil {
							joinedChannels[key] = *member
						}
						cancel()
					}
				}
			}
			delete(retry, key)
			if err != nil {
				retry[key] = true
				w.recordMonitorError(ctx, rule, err)
				var flood floodError
				if errors.As(err, &flood) {
					waitUntil = time.Unix(flood.Until, 0)
					retryAll = true
					break
				}
			} else if current.Offset != 0 || rule.Offset != 0 {
				// Finish paginated recovery, then look at the head once more.
				updates.notify(key, 0)
			} else if messageID > current.Cursor {
				// A push can arrive before the message is visible in history.
				retry[key] = true
			}
		}
	}
}

func (w *worker) recordMonitorError(ctx context.Context, rule channelMonitor, err error) {
	if err.Error() == rule.LastError {
		return
	}
	if _, writeErr := w.queue.db.ExecContext(ctx, `UPDATE channel_monitors SET last_error=?
		WHERE owner=? AND channel=? AND revision=?`, err.Error(), rule.Owner, monitorStorageKey(rule.Peer), rule.Revision); writeErr != nil && ctx.Err() == nil {
		log.Print("无法保存自动下载状态")
	}
}

func (w *worker) checkMonitor(ctx context.Context, rule channelMonitor) (channelMonitor, *bool, error) {
	return w.checkMonitorFor(ctx, w.source, rule)
}

func (w *worker) checkMonitorFor(ctx context.Context, source telegramSource, rule channelMonitor) (channelMonitor, *bool, error) {
	var joined *bool
	if !rule.enabled() {
		return rule, joined, nil
	}
	for _, id := range rule.Targets {
		if _, ok := w.targets[id]; !ok {
			return rule, joined, errors.New("所选下载目录不存在")
		}
	}
	// Bound each pass so a busy channel does not delay checking all the others.
	for range 3 {
		op, cancel := context.WithTimeout(ctx, 15*time.Second)
		page, err := source.history(op, Task{
			Owner: rule.Owner, Peer: rule.Peer, Cursor: rule.Offset, MinID: rule.Cursor, monitorCheck: true,
		}, monitorPageSize)
		cancel()
		if err != nil {
			return rule, joined, err
		}
		if page.ChannelJoined != nil {
			joined = page.ChannelJoined
		}
		var status string
		if page.Protected {
			status = monitorProtected
		}
		if page.Done && page.Highest <= rule.Cursor && rule.Offset == 0 && rule.LastError == status {
			return rule, joined, nil
		}
		next := rule
		next.Offset, next.Highest, next.LastError = page.Next, max(rule.Highest, page.Highest), status
		if page.Done {
			next.Cursor, next.Offset, next.Highest = max(rule.Cursor, next.Highest), 0, 0
		}
		tasks := make([]Task, 0, len(page.Found))
		for _, media := range page.Found {
			if !acceptsMediaType(rule.MediaTypes, media.MediaType) {
				continue
			}
			task := Task{Kind: "download", Peer: rule.Peer, Post: media.Post, Name: media.Name,
				Size: media.Size, Targets: rule.Targets, MediaTypes: rule.MediaTypes, Helpers: rule.Helpers}
			if rule.DeleteAfter {
				task.DeleteRule = rule.Revision
			}
			task, err = w.prepareTask(task, rule.Owner)
			if err != nil {
				return rule, joined, err
			}
			tasks = append(tasks, task)
		}
		applied, err := w.queue.advanceMonitor(ctx, rule, next, tasks)
		if err != nil || !applied {
			return rule, joined, err
		}
		if len(tasks) != 0 {
			w.signal()
		}
		if page.Done {
			return next, joined, nil
		}
		rule = next
	}
	return rule, joined, nil
}

type sourceMessageDeleter interface {
	deleteSourceMessage(context.Context, int64, Peer, int) error
}

func (w *worker) cleanSourceMessage(ctx context.Context, owner int64) {
	source, ok := w.sourceForOwner(owner).(sourceMessageDeleter)
	if !ok {
		return
	}
	task, err := readTask(w.queue.db.QueryRowContext(ctx, `SELECT payload FROM tasks
		WHERE state='done' AND json_extract(payload,'$.DeleteRule') IS NOT NULL
		AND json_extract(payload,'$.Cleanup') IS NULL AND json_extract(payload,'$.Owner')=?
		AND COALESCE(json_extract(payload,'$.CleanupReady'),0)<=? ORDER BY created,id LIMIT 1`, owner, time.Now().Unix()))
	if err != nil {
		return
	}
	w.monitorMu.Lock()
	defer w.monitorMu.Unlock()
	rule, err := w.queue.monitor(ctx, owner, task.Peer)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return
	}
	status := "自动删除已取消"
	var ready int64
	if err == nil && rule.enabled() && rule.DeleteAfter && rule.Revision == task.DeleteRule && task.Peer == rule.Peer &&
		task.Post > 0 && w.savedToAllTargets(task) {
		op, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = source.deleteSourceMessage(op, owner, task.Peer, task.Post)
		cancel()
		if ctx.Err() != nil {
			return
		}
		var flood floodError
		switch {
		case err == nil:
			status = "已删除 Telegram 原消息"
		case errors.As(err, &flood):
			status, ready = "", flood.Until
		case errors.Is(err, errLogin):
			return
		default:
			status = "文件已保存，Telegram 原消息删除失败"
		}
	}
	if _, err := w.queue.db.ExecContext(ctx, `UPDATE tasks SET payload=CASE WHEN ?=''
		THEN json_set(payload,'$.CleanupReady',?) ELSE json_set(payload,'$.Cleanup',?) END
		WHERE id=? AND state='done' AND json_extract(payload,'$.DeleteRule')=? AND json_extract(payload,'$.Cleanup') IS NULL`,
		status, ready, status, task.ID, task.DeleteRule); err != nil && ctx.Err() == nil {
		log.Print("无法保存消息删除状态")
	}
}

func (w *worker) savedToAllTargets(task Task) bool {
	if len(task.Targets) == 0 {
		return false
	}
	for _, id := range task.Targets {
		dst, ok := w.targets[id]
		if !ok || task.Completed[id] == "" || task.Locations[id] != location(dst) {
			return false
		}
	}
	return true
}

func monitorPeerKey(ref string) (Peer, bool) {
	kind, raw, ok := strings.Cut(ref, ":")
	if !ok || !slices.Contains([]string{"channel", "chat", "user", "self"}, kind) {
		return Peer{}, false
	}
	id, err := positive(raw, 64)
	p := Peer{Kind: kind, ID: id}
	return p, err == nil && p.key() == ref && (kind != "self" || id == 1)
}

func publicMonitorRef(ref string) string {
	if strings.HasPrefix(ref, "@") && userRE.MatchString(ref[1:]) {
		return ref
	}
	if peer, _, err := parseLink(ref); err == nil && strings.HasPrefix(peer, "@") {
		return peer
	}
	if strings.HasPrefix(ref, "t.me/") {
		ref = "https://" + ref
	}
	u, err := url.Parse(ref)
	if err == nil && u.Scheme == "https" && u.Host == "t.me" && u.User == nil &&
		u.RawQuery == "" && u.Fragment == "" {
		username := strings.TrimPrefix(strings.Trim(u.Path, "/"), "s/")
		if userRE.MatchString(username) {
			return "@" + username
		}
	}
	return ""
}

func (d *dashboard) listMonitors(w http.ResponseWriter, r *http.Request) {
	type helperView struct {
		ID   int64
		Name string
	}
	type view struct {
		Key, Title, Error, Kind string
		Account, AccountName    string
		Targets, MediaTypes     []string
		DeleteAfter, Broadcast  bool
		Helpers                 []helperView `json:",omitempty"`
	}
	result := make([]view, 0)
	if d.demo {
		respond(w, 200, result)
		return
	}
	keys := r.URL.Query()
	accounts := d.accountViews()
	names := make(map[int64]string, len(accounts))
	for _, account := range accounts {
		if account.monitorOwner != 0 {
			if _, exists := names[account.monitorOwner]; !exists || account.Step == "ready" {
				names[account.monitorOwner] = account.DisplayName
			}
		}
	}
	if keys.Get("all") != "1" {
		key := keys.Get("account")
		if key == "" {
			key = primaryAccount
		}
		idx := slices.IndexFunc(accounts, func(a accountView) bool { return a.Key == key })
		if idx < 0 {
			problem(w, 404, errLogin)
			return
		}
		accounts = accounts[idx : idx+1]
		if accounts[0].Step != "ready" {
			respond(w, 200, result)
			return
		}
	}
	// An account can be signed out from one slot and signed into another.
	// Prefer its active slot and list each owner's rules once.
	active := make(map[int64]string, len(accounts))
	for _, account := range accounts {
		if account.ID != 0 {
			active[account.ID] = account.Key
		}
	}
	seen := make(map[int64]bool, len(accounts))
	for _, account := range accounts {
		owner := account.monitorOwner
		if key := active[owner]; owner == 0 || seen[owner] || key != "" && key != account.Key {
			continue
		}
		seen[owner] = true
		rules, err := d.worker.queue.monitors(r.Context(), owner)
		if err != nil {
			problem(w, 500, errors.New("读取自动下载设置失败"))
			return
		}
		for _, rule := range rules {
			helpers := make([]helperView, 0, len(rule.Helpers))
			for _, helper := range rule.Helpers {
				helpers = append(helpers, helperView{helper.Owner, names[helper.Owner]})
			}
			result = append(result, view{
				Key: rule.Peer.key(), Title: rule.Peer.Title, Error: rule.LastError, Kind: rule.Peer.Kind,
				Account: account.Key, AccountName: account.DisplayName, Targets: rule.Targets,
				MediaTypes: rule.MediaTypes, DeleteAfter: rule.DeleteAfter, Broadcast: rule.Peer.Broadcast, Helpers: helpers,
			})
		}
	}
	respond(w, 200, result)
}

func (d *dashboard) putMonitor(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Key         string
		Targets     []string
		DeleteAfter bool
		MediaTypes  *[]string
		Helpers     *[]int64
	}
	if !readJSON(w, r, &input) {
		return
	}
	source := d.telegramAccount(r.URL.Query().Get("account"))
	if source == nil {
		problem(w, 404, errLogin)
		return
	}
	state := source.state()
	if state.Step != "ready" || d.demo {
		problem(w, 409, errLogin)
		return
	}
	input.Key = strings.TrimSpace(input.Key)
	if len(input.Key) > 256 {
		problem(w, 400, errors.New("请选择会话或输入公开用户名或链接"))
		return
	}
	if len(input.Targets) != 0 && !d.targetsAllowed(input.Targets) {
		problem(w, 400, errors.New("请检查所选下载目录"))
		return
	}
	var mediaTypes []string
	if input.MediaTypes != nil {
		var valid bool
		mediaTypes, valid = normalizeMediaTypes(*input.MediaTypes)
		if !valid {
			problem(w, 400, errors.New("请检查所选下载类型"))
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	q := d.worker.queue
	peer, knownKey := monitorPeerKey(input.Key)
	var publicRef string
	if !knownKey {
		publicRef = publicMonitorRef(input.Key)
		if publicRef == "" {
			problem(w, 400, errors.New("请选择会话或输入公开用户名或链接"))
			return
		}
		var err error
		peer, err = source.resolve(ctx, publicRef)
		if err != nil {
			problem(w, 400, err)
			return
		}
	}
	rule, err := q.monitor(ctx, state.ID, peer)
	if errors.Is(err, sql.ErrNoRows) {
		if knownKey {
			resolved, err := source.resolve(ctx, peer.key())
			if err != nil {
				problem(w, 400, err)
				return
			}
			if resolved.key() != peer.key() {
				problem(w, 400, errors.New("请选择可访问的会话"))
				return
			}
			peer = resolved
		}
		if _, ok := monitorPeerKey(peer.key()); !ok {
			problem(w, 400, errors.New("请选择可访问的会话"))
			return
		}
		rule = channelMonitor{monitorOptions: monitorOptions{Peer: peer, MediaTypes: []string{}}, Owner: state.ID}
	} else if err != nil {
		problem(w, 500, errors.New("读取自动下载设置失败"))
		return
	} else if !knownKey {
		// A public reference was resolved against the current session.
		rule.Peer = peer
	}
	if input.MediaTypes == nil {
		mediaTypes = rule.MediaTypes
	}
	helpers := rule.Helpers
	if input.Helpers != nil {
		helpers, err = checkMonitorHelpers(ctx, source, rule, publicRef, *input.Helpers, d.worker.sourceForOwner)
		if err != nil {
			problem(w, 400, err)
			return
		}
	}
	if rule.Revision != "" && slices.Equal(rule.Targets, input.Targets) && rule.DeleteAfter == input.DeleteAfter &&
		(rule.MediaTypes == nil) == (mediaTypes == nil) && slices.Equal(rule.MediaTypes, mediaTypes) &&
		slices.Equal(rule.Helpers, helpers) {
		respond(w, 200, map[string]bool{"ok": true})
		return
	}
	wasEnabled := rule.enabled()
	expected := rule.Revision
	rule.Targets, rule.DeleteAfter, rule.Revision = input.Targets, input.DeleteAfter, newID()
	rule.MediaTypes = mediaTypes
	rule.Helpers = helpers
	resetCursor := rule.enabled() && !wasEnabled
	if resetCursor {
		page, err := source.history(ctx, Task{Owner: state.ID, Peer: rule.Peer, monitorCheck: true}, 1)
		if err != nil {
			problem(w, 400, err)
			return
		}
		rule.Cursor = max(rule.Cursor, page.Highest)
	}
	d.worker.monitorMu.Lock()
	defer d.worker.monitorMu.Unlock()
	if current := source.state(); current.Step != "ready" || current.ID != state.ID {
		problem(w, 409, errLogin)
		return
	}
	saved, err := q.putMonitor(ctx, rule, expected, resetCursor)
	if err != nil {
		problem(w, 500, errors.New("无法保存自动下载设置"))
		return
	}
	if !saved {
		problem(w, 409, errors.New("会话设置已变化，请重新打开账号页"))
		return
	}
	if a, ok := source.(*account); ok {
		a.monitorUpdates.notify(peer.key(), 0)
	} else {
		d.worker.wakeMonitors()
	}
	respond(w, 200, map[string]bool{"ok": true})
}

func (d *dashboard) removeMonitor(w http.ResponseWriter, r *http.Request) {
	var input struct{ Key string }
	if !readJSON(w, r, &input) {
		return
	}
	source := d.telegramAccount(r.URL.Query().Get("account"))
	if source == nil {
		problem(w, 404, errLogin)
		return
	}
	state := source.state()
	if state.Step != "ready" || d.demo {
		problem(w, 409, errLogin)
		return
	}
	peer, ok := monitorPeerKey(input.Key)
	if !ok {
		problem(w, 400, errors.New("请选择可访问的会话"))
		return
	}
	d.worker.monitorMu.Lock()
	defer d.worker.monitorMu.Unlock()
	if _, err := d.worker.queue.db.ExecContext(r.Context(), "DELETE FROM channel_monitors WHERE owner=? AND channel=?", state.ID, monitorStorageKey(peer)); err != nil {
		problem(w, 500, errors.New("无法保存自动下载设置"))
		return
	}
	if a, ok := source.(*account); ok {
		a.monitorUpdates.notify("", 0)
	} else {
		d.worker.wakeMonitors()
	}
	respond(w, 200, map[string]bool{"ok": true})
}
