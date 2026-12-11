package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Peer struct {
	Kind, Title    string
	ID, AccessHash int64
	Broadcast      bool `json:",omitempty"`
	migratedTo     int64
}

type Task struct {
	ID, Kind, State, Input, Name, Error                               string
	Peer                                                              Peer
	Post, Cursor, MinID, Limit, Scanned, Found, From, Before, Highest int
	Created, Ready                                                    int64
	Size                                                              int64
	Owner                                                             int64
	Accounts                                                          []int64         `json:",omitempty"`
	Helpers                                                           []monitorHelper `json:",omitempty"`
	Targets                                                           []string
	Locations                                                         map[string]string
	Completed                                                         map[string]string
	Planned                                                           map[string]Publication
	Staged                                                            *Publication `json:",omitempty"`
	DeleteRule                                                        string       `json:",omitempty"`
	Cleanup                                                           string       `json:",omitempty"`
	CleanupReady                                                      int64        `json:",omitempty"`
	MediaTypes                                                        []string     `json:",omitempty"`
	monitorCheck                                                      bool
}

type Publication struct {
	Name, SHA256 string
	Size         int64
}
type HistoryPosition struct{ Oldest, Newest int }

type queue struct{ db *sql.DB }

func newID() string {
	var data [16]byte
	if _, err := rand.Read(data[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(data[:])
}

func openQueue(state string) (*queue, error) {
	path := filepath.ToSlash(filepath.Join(state, "queue.sqlite"))
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		PRAGMA journal_mode=WAL;
		PRAGMA synchronous=FULL;
		CREATE TABLE IF NOT EXISTS tasks (
			id TEXT PRIMARY KEY, state TEXT NOT NULL, ready INTEGER NOT NULL,
			created INTEGER NOT NULL, kind TEXT NOT NULL, payload TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS task_order ON tasks(state,kind,ready,created);
		CREATE INDEX IF NOT EXISTS task_staged_file ON tasks(json_extract(payload,'$.Staged.Name'))
			WHERE json_extract(payload,'$.Staged.Name') IS NOT NULL;
		CREATE TABLE IF NOT EXISTS history_seen(scope TEXT NOT NULL, post INTEGER NOT NULL, task_id TEXT NOT NULL, PRIMARY KEY(scope,post));
		CREATE TABLE IF NOT EXISTS preferences(key TEXT PRIMARY KEY, value TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS history_positions(scope TEXT PRIMARY KEY, oldest INTEGER NOT NULL, newest INTEGER NOT NULL);
		CREATE TABLE IF NOT EXISTS temporary(target TEXT NOT NULL, name TEXT NOT NULL, PRIMARY KEY(target,name));
		CREATE TABLE IF NOT EXISTS channel_monitors (
			owner INTEGER NOT NULL, channel INTEGER NOT NULL, revision TEXT NOT NULL, options TEXT NOT NULL,
			cursor INTEGER NOT NULL, offset INTEGER NOT NULL DEFAULT 0, highest INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '', PRIMARY KEY(owner,channel)
		);
		CREATE INDEX IF NOT EXISTS pending_source_deletes ON tasks(created,id)
		WHERE state='done' AND json_extract(payload,'$.DeleteRule') IS NOT NULL AND json_extract(payload,'$.Cleanup') IS NULL;
	`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &queue{db: db}, nil
}

type executor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func saveTask(ctx context.Context, exec executor, task Task) error {
	raw, err := json.Marshal(task)
	if err != nil {
		return err
	}
	_, err = exec.ExecContext(ctx, `INSERT INTO tasks(id,state,ready,created,kind,payload) VALUES(?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET state=excluded.state,ready=excluded.ready,payload=excluded.payload`,
		task.ID, task.State, task.Ready, task.Created, task.Kind, string(raw))
	return err
}

func (q *queue) add(ctx context.Context, task Task) error {
	return saveTask(ctx, q.db, task)
}

type scanner interface{ Scan(...any) error }

func readTask(row scanner) (Task, error) {
	var task Task
	var raw []byte
	if err := row.Scan(&raw); err != nil {
		return task, err
	}
	err := json.Unmarshal(raw, &task)
	return task, err
}

func (q *queue) get(ctx context.Context, id string) (Task, error) {
	return readTask(q.db.QueryRowContext(ctx, "SELECT payload FROM tasks WHERE id=?", id))
}

func (q *queue) next(ctx context.Context, owners []int64, kind string) (Task, error) {
	allowed, _ := json.Marshal(owners)
	return readTask(q.db.QueryRowContext(ctx, `SELECT payload FROM tasks WHERE state='waiting' AND ready<=?
		AND json_extract(payload,'$.Owner') IN (SELECT value FROM json_each(?)) AND kind=?
		AND NOT EXISTS (SELECT 1 FROM json_each(tasks.payload,'$.Accounts')
			WHERE value NOT IN (SELECT value FROM json_each(?)))
		ORDER BY created, id LIMIT 1`, time.Now().Unix(), string(allowed), kind, string(allowed)))
}

func (q *queue) snapshot(ctx context.Context) ([]Task, error) {
	rows, err := q.db.QueryContext(ctx, `SELECT payload FROM tasks
		ORDER BY CASE state WHEN 'running' THEN 0 WHEN 'waiting' THEN 1 ELSE 2 END, created DESC LIMIT 250`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Task, 0)
	for rows.Next() {
		task, err := readTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, task)
	}
	return out, rows.Err()
}

func (q *queue) recover(ctx context.Context) error {
	_, err := q.db.ExecContext(ctx, `UPDATE tasks SET state='waiting',ready=0,
		payload=json_set(payload,'$.State','waiting','$.Ready',0) WHERE state='running'`)
	return err
}

func (q *queue) remove(ctx context.Context, id string) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM history_seen WHERE task_id=? AND EXISTS
		(SELECT 1 FROM tasks WHERE id=? AND state<>'done')`, id, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM tasks WHERE id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}

func scopeOf(owner int64, p Peer, targets []string) string {
	targets = slices.Clone(targets)
	slices.Sort(targets)
	data, _ := json.Marshal([]any{owner, p.Kind, p.ID, targets})
	return string(data)
}

func (q *queue) position(ctx context.Context, scope string) (HistoryPosition, error) {
	var p HistoryPosition
	err := q.db.QueryRowContext(ctx, "SELECT oldest,newest FROM history_positions WHERE scope=?", scope).Scan(&p.Oldest, &p.Newest)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return p, err
}

type Discovered struct {
	Post            int
	Name, MediaType string
	Size            int64
}

func (q *queue) saveHistoryPage(ctx context.Context, task Task, matches []Discovered) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	scope := scopeOf(task.Owner, task.Peer, task.Targets)
	for _, match := range matches {
		id := newID()
		r, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO history_seen(scope,post,task_id) VALUES(?,?,?)", scope, match.Post, id)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		child := Task{ID: id, Kind: "download", State: "waiting", Peer: task.Peer, Post: match.Post,
			Name: match.Name, Size: match.Size, Targets: task.Targets, Locations: task.Locations, Owner: task.Owner, Created: time.Now().UnixMilli()}
		if err := saveTask(ctx, tx, child); err != nil {
			return err
		}
		task.Found++
	}
	if task.State == "done" && task.Cursor > 0 && task.Highest > 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO history_positions(scope,oldest,newest) VALUES(?,?,?)
			ON CONFLICT(scope) DO UPDATE SET oldest=MIN(oldest,excluded.oldest),newest=MAX(newest,excluded.newest)`,
			scope, task.Cursor, task.Highest)
		if err != nil {
			return err
		}
	}
	if err := saveTask(ctx, tx, task); err != nil {
		return err
	}
	return tx.Commit()
}

type temporary struct{ target, name string }

func (q *queue) track(ctx context.Context, target, name string) error {
	_, err := q.db.ExecContext(ctx, "INSERT OR IGNORE INTO temporary(target,name) VALUES(?,?)", target, name)
	return err
}

func (q *queue) untrack(ctx context.Context, target, name string) error {
	_, err := q.db.ExecContext(ctx, "DELETE FROM temporary WHERE target=? AND name=?", target, name)
	return err
}

func (q *queue) stageRetained(ctx context.Context, name string) (bool, error) {
	var retained bool
	err := q.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks
		WHERE json_extract(payload,'$.Staged.Name')=?)`, name).Scan(&retained)
	return retained, err
}

func (q *queue) temps(ctx context.Context) ([]temporary, error) {
	rows, err := q.db.QueryContext(ctx, "SELECT target,name FROM temporary ORDER BY target,name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []temporary
	for rows.Next() {
		var item temporary
		if err := rows.Scan(&item.target, &item.name); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
