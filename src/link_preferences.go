package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
)

type linkPreferences struct {
	Accounts []string `json:"accounts"`
	Targets  []string `json:"targets"`
}

func (q *queue) linkPreferences(ctx context.Context) (*linkPreferences, error) {
	var raw []byte
	err := q.db.QueryRowContext(ctx, "SELECT value FROM preferences WHERE key='link'").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var options linkPreferences
	return &options, json.Unmarshal(raw, &options)
}

func saveLinkPreferences(ctx context.Context, db executor, options linkPreferences) error {
	if options.Accounts == nil {
		options.Accounts = []string{}
	}
	if options.Targets == nil {
		options.Targets = []string{}
	}
	raw, err := json.Marshal(options)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO preferences(key, value) VALUES('link', ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(raw))
	return err
}

func (d *dashboard) linkOwners(keys []string, requireReady bool) ([]int64, error) {
	seen := make(map[string]bool, len(keys))
	owners := make(map[int64]bool, len(keys))
	ids := make([]int64, 0, len(keys))
	for _, key := range keys {
		source := d.telegramAccount(key)
		if key == "" || source == nil || seen[key] {
			return nil, errors.New("请选择有效的 Telegram 账号")
		}
		seen[key] = true
		state := source.state()
		if requireReady && (state.Step != "ready" || state.ID == 0 || owners[state.ID]) {
			return nil, errors.New("请选择已登录且在线的 Telegram 账号")
		}
		owners[state.ID] = true
		ids = append(ids, state.ID)
	}
	return ids, nil
}

func (d *dashboard) putLinkPreferences(w http.ResponseWriter, r *http.Request) {
	var input linkPreferences
	if !readJSON(w, r, &input) {
		return
	}
	if _, err := d.linkOwners(input.Accounts, false); err != nil {
		problem(w, 400, err)
		return
	}
	if len(input.Targets) != 0 && !d.targetsAllowed(input.Targets) {
		problem(w, 400, errors.New("请检查所选下载目录"))
		return
	}
	if err := saveLinkPreferences(r.Context(), d.worker.queue.db, input); err != nil {
		problem(w, 500, err)
		return
	}
	respond(w, 200, map[string]bool{"ok": true})
}
