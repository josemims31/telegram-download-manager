package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const monitorPageSize = 40

type monitorOptions struct {
	Peer        Peer
	Targets     []string
	DeleteAfter bool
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

func (q *queue) monitor(ctx context.Context, owner, channel int64) (channelMonitor, error) {
	return readMonitor(q.db.QueryRowContext(ctx, "SELECT "+monitorColumns+" FROM channel_monitors WHERE owner=? AND channel=?", owner, channel))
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

func (q *queue) putMonitor(ctx context.Context, m channelMonitor, expected string) (bool, error) {
	options, err := json.Marshal(m.monitorOptions)
	if err != nil {
		return false, err
	}
	var r sql.Result
	if expected == "" {
		r, err = q.db.ExecContext(ctx, `INSERT INTO channel_monitors(owner,channel,revision,options,cursor) VALUES(?,?,?,?,?)
			ON CONFLICT(owner,channel) DO NOTHING`, m.Owner, m.Peer.ID, m.Revision, string(options), m.Cursor)
	} else {
		r, err = q.db.ExecContext(ctx, `UPDATE channel_monitors SET revision=?,options=?,last_error=''
			WHERE owner=? AND channel=? AND revision=?`, m.Revision, string(options), m.Owner, m.Peer.ID, expected)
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
	r, err := tx.ExecContext(ctx, `UPDATE channel_monitors SET cursor=?,offset=?,highest=?,last_error=''
		WHERE owner=? AND channel=? AND revision=? AND cursor=? AND offset=?`,
		next.Cursor, next.Offset, next.Highest, old.Owner, old.Peer.ID, old.Revision, old.Cursor, old.Offset)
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

func (w *worker) monitorLoop(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if state := w.source.state(); state.Step == "ready" {
			rules, err := w.queue.monitors(ctx, state.ID)
			if err != nil && ctx.Err() == nil {
				log.Print("读取自动下载设置失败")
			}
			for _, rule := range rules {
				err := w.checkMonitor(ctx, rule)
				if ctx.Err() != nil {
					return
				}
				if err != nil && err.Error() != rule.LastError {
					if _, writeErr := w.queue.db.ExecContext(ctx, `UPDATE channel_monitors SET last_error=?
						WHERE owner=? AND channel=? AND revision=?`, err.Error(), rule.Owner, rule.Peer.ID, rule.Revision); writeErr != nil && ctx.Err() == nil {
						log.Print("无法保存自动下载状态")
					}
				}
				var flood floodError
				if errors.As(err, &flood) {
					break
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-w.monitorWake:
		}
	}
}

func (w *worker) checkMonitor(ctx context.Context, rule channelMonitor) error {
	for _, id := range rule.Targets {
		if _, ok := w.targets[id]; !ok {
			return errors.New("所选下载目录不存在")
		}
	}
	// Bound each pass so a busy channel does not delay checking all the others.
	for range 3 {
		op, cancel := context.WithTimeout(ctx, 15*time.Second)
		page, err := w.source.history(op, Task{
			Owner: rule.Owner, Peer: rule.Peer, Cursor: rule.Offset, MinID: rule.Cursor,
		}, monitorPageSize)
		cancel()
		if err != nil {
			return err
		}
		if page.Done && rule.Offset == 0 && rule.LastError == "" {
			return nil
		}
		next := rule
		next.Offset, next.Highest, next.LastError = page.Next, max(rule.Highest, page.Highest), ""
		if page.Done {
			next.Cursor, next.Offset, next.Highest = max(rule.Cursor, next.Highest), 0, 0
		}
		tasks := make([]Task, 0, len(page.Found))
		for _, media := range page.Found {
			task := Task{Kind: "download", Peer: rule.Peer, Post: media.Post, Name: media.Name,
				Size: media.Size, Targets: rule.Targets}
			if rule.DeleteAfter {
				task.DeleteRule = rule.Revision
			}
			task, err = w.prepareTask(task, rule.Owner)
			if err != nil {
				return err
			}
			tasks = append(tasks, task)
		}
		applied, err := w.queue.advanceMonitor(ctx, rule, next, tasks)
		if err != nil || !applied {
			return err
		}
		if len(tasks) != 0 {
			w.signal()
		}
		if page.Done {
			return nil
		}
		rule = next
	}
	return nil
}

type channelMessageDeleter interface {
	deleteChannelMessage(context.Context, int64, Peer, int) error
}

func (w *worker) cleanSourceMessage(ctx context.Context, owner int64) {
	source, ok := w.source.(channelMessageDeleter)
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
	rule, err := w.queue.monitor(ctx, owner, task.Peer.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return
	}
	status := "自动删除已取消"
	var ready int64
	if err == nil && rule.DeleteAfter && rule.Revision == task.DeleteRule && task.Peer == rule.Peer &&
		task.Peer.Kind == "channel" && task.Peer.Broadcast && task.Post > 0 && w.savedToAllTargets(task) {
		op, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = source.deleteChannelMessage(op, owner, task.Peer, task.Post)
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

func monitorChannelID(ref string) int64 {
	raw, ok := strings.CutPrefix(ref, "channel:")
	if !ok {
		return 0
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

func (d *dashboard) listMonitors(w http.ResponseWriter, r *http.Request) {
	type view struct {
		Key, Title, Error string
		Targets           []string
		DeleteAfter       bool
	}
	result := make([]view, 0)
	state := d.worker.source.state()
	if state.Step == "ready" && !d.demo {
		rules, err := d.worker.queue.monitors(r.Context(), state.ID)
		if err != nil {
			problem(w, 500, errors.New("读取自动下载设置失败"))
			return
		}
		for _, rule := range rules {
			result = append(result, view{rule.Peer.key(), rule.Peer.Title, rule.LastError, rule.Targets, rule.DeleteAfter})
		}
	}
	respond(w, 200, result)
}

func (d *dashboard) putMonitor(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Key         string
		Targets     []string
		DeleteAfter bool
	}
	if !readJSON(w, r, &input) {
		return
	}
	state := d.worker.source.state()
	if state.Step != "ready" || d.demo {
		problem(w, 409, errLogin)
		return
	}
	id := monitorChannelID(input.Key)
	if id == 0 || !d.targetsAllowed(input.Targets) {
		problem(w, 400, errors.New("请选择频道和至少一个保存目录"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	q := d.worker.queue
	rule, err := q.monitor(ctx, state.ID, id)
	if errors.Is(err, sql.ErrNoRows) {
		p, err := d.worker.source.resolve(ctx, input.Key)
		if err != nil {
			problem(w, 400, err)
			return
		}
		if p.Kind != "channel" || p.ID != id || !p.Broadcast {
			problem(w, 400, errors.New("请选择已加入的频道"))
			return
		}
		page, err := d.worker.source.history(ctx, Task{Owner: state.ID, Peer: p}, 1)
		if err != nil {
			problem(w, 400, err)
			return
		}
		rule = channelMonitor{monitorOptions: monitorOptions{Peer: p}, Owner: state.ID, Cursor: page.Highest}
	} else if err != nil {
		problem(w, 500, errors.New("读取自动下载设置失败"))
		return
	} else if slices.Equal(rule.Targets, input.Targets) && rule.DeleteAfter == input.DeleteAfter {
		respond(w, 200, map[string]bool{"ok": true})
		return
	}
	d.worker.monitorMu.Lock()
	defer d.worker.monitorMu.Unlock()
	if current := d.worker.source.state(); current.Step != "ready" || current.ID != state.ID {
		problem(w, 409, errLogin)
		return
	}
	expected := rule.Revision
	rule.Targets, rule.DeleteAfter, rule.Revision = input.Targets, input.DeleteAfter, newID()
	saved, err := q.putMonitor(ctx, rule, expected)
	if err != nil {
		problem(w, 500, errors.New("无法保存自动下载设置"))
		return
	}
	if !saved {
		problem(w, 409, errors.New("频道设置已变化，请重新打开账号页"))
		return
	}
	d.worker.wakeMonitors()
	respond(w, 200, map[string]bool{"ok": true})
}

func (d *dashboard) removeMonitor(w http.ResponseWriter, r *http.Request) {
	var input struct{ Key string }
	if !readJSON(w, r, &input) {
		return
	}
	state := d.worker.source.state()
	if state.Step != "ready" || d.demo {
		problem(w, 409, errLogin)
		return
	}
	id := monitorChannelID(input.Key)
	if id == 0 {
		problem(w, 400, errors.New("请选择已加入的频道"))
		return
	}
	d.worker.monitorMu.Lock()
	defer d.worker.monitorMu.Unlock()
	if _, err := d.worker.queue.db.ExecContext(r.Context(), "DELETE FROM channel_monitors WHERE owner=? AND channel=?", state.ID, id); err != nil {
		problem(w, 500, errors.New("无法保存自动下载设置"))
		return
	}
	d.worker.wakeMonitors()
	respond(w, 200, map[string]bool{"ok": true})
}
