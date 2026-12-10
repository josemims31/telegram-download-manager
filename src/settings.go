package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
)

type savedSettings struct {
	Telegram            TelegramConfig
	Destinations        []Destination
	UpdateMode          string
	DownloadThreads     int
	ConcurrentDownloads int
}

type destinationSetting struct {
	Destination
	HasPassword bool
	Protected   bool
}

func loadWebSettings(cfg *Config) error {
	raw, err := os.ReadFile(filepath.Join(cfg.StateDir, "web-settings.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var settings savedSettings
	if err := json.Unmarshal(raw, &settings); err != nil {
		return errors.New("后台设置文件无法读取")
	}
	cfg.Telegram, cfg.Destinations, cfg.Updates.Mode = settings.Telegram, settings.Destinations, settings.UpdateMode
	if settings.DownloadThreads != 0 {
		cfg.DownloadThreads = settings.DownloadThreads
	}
	if settings.ConcurrentDownloads != 0 {
		cfg.ConcurrentDownloads = settings.ConcurrentDownloads
	}
	return nil
}

func (d *dashboard) getSettings(w http.ResponseWriter, r *http.Request) {
	destinations := make([]destinationSetting, 0, len(d.cfg.Destinations))
	for _, item := range d.cfg.Destinations {
		has := item.Password != ""
		item.Password = ""
		destinations = append(destinations, destinationSetting{
			Destination: item, HasPassword: has, Protected: item.ID == d.cfg.defaultDestinationID,
		})
	}
	prerequisites := installPrerequisites(d.cfg)
	respond(w, 200, map[string]any{"apiID": d.cfg.Telegram.APIID, "hasAPIHash": d.cfg.Telegram.APIHash != "",
		"destinations": destinations, "localRoots": d.cfg.LocalRoots, "updateMode": d.cfg.Updates.Mode,
		"downloadThreads": d.cfg.DownloadThreads, "concurrentDownloads": d.cfg.ConcurrentDownloads,
		"canInstall":           len(prerequisites) == 0 && !d.demo,
		"installPrerequisites": prerequisites,
		"repository":           d.cfg.Updates.Repository, "demo": d.demo})
}

func validLocalDir(roots []string, value string) (string, error) {
	if !filepath.IsAbs(value) {
		return "", errors.New("请输入本地目录的绝对路径")
	}
	value = filepath.Clean(value)
	resolved, err := filepath.EvalSymlinks(value)
	if errors.Is(err, os.ErrPermission) && slices.ContainsFunc(roots, func(root string) bool { return within(root, value) }) {
		return "", err
	}
	if err == nil {
		for _, root := range roots {
			real, err := filepath.EvalSymlinks(root)
			if err == nil && within(real, resolved) {
				info, err := os.Stat(resolved)
				if errors.Is(err, os.ErrPermission) {
					return "", err
				}
				if err == nil && info.IsDir() {
					return resolved, nil
				}
			}
		}
	}
	return "", errors.New("本地目录必须存在且位于允许的路径内")
}

func (d *dashboard) localFolders(w http.ResponseWriter, r *http.Request) {
	value := r.URL.Query().Get("path")
	if value == "" {
		respond(w, 200, d.cfg.LocalRoots)
		return
	}
	dir, err := validLocalDir(d.cfg.LocalRoots, value)
	if errors.Is(err, os.ErrPermission) {
		problem(w, 403, errors.New("没有读取本地目录的权限"))
		return
	}
	if err != nil {
		problem(w, 400, err)
		return
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		problem(w, 403, errors.New("没有读取本地目录的权限"))
		return
	}
	out := make([]string, 0)
	for _, f := range files {
		if f.IsDir() && !strings.HasPrefix(f.Name(), ".") {
			out = append(out, filepath.Join(dir, f.Name()))
		}
	}
	respond(w, 200, out)
}

func (d *dashboard) putSettings(w http.ResponseWriter, r *http.Request) {
	var form struct {
		Telegram            *TelegramConfig
		Destinations        *[]Destination
		UpdateMode          string
		DownloadThreads     *int
		ConcurrentDownloads *int
	}
	if !readJSON(w, r, &form) {
		return
	}
	d.changeMu.Lock()
	defer d.changeMu.Unlock()
	if d.applying {
		problem(w, 409, errors.New("正在应用其他设置，请刷新后再试"))
		return
	}
	cfg := d.cfg
	if form.Telegram != nil {
		if d.demo {
			problem(w, 400, errors.New("演示环境不会连接 Telegram"))
			return
		}
		cfg.Telegram = *form.Telegram
		cfg.Telegram.APIHash = strings.TrimSpace(cfg.Telegram.APIHash)
		if cfg.Telegram.APIHash == "" && cfg.Telegram.APIID != 0 && cfg.Telegram.APIID == d.cfg.Telegram.APIID {
			cfg.Telegram.APIHash = d.cfg.Telegram.APIHash
		}
		if cfg.Telegram != d.cfg.Telegram && d.worker.source.state().Label != "" {
			problem(w, 409, errors.New("请先退出 Telegram 账号，再更换 API 配置"))
			return
		}
	}
	var newLocal []*Destination
	if form.Destinations != nil {
		dests := slices.Clone(*form.Destinations)
		if id := cfg.defaultDestinationID; id != "" && !slices.ContainsFunc(dests, func(item Destination) bool {
			return item.ID == id
		}) {
			problem(w, 400, errors.New("默认保存目录不可移除"))
			return
		}
		for i := range dests {
			t := &dests[i]
			t.Path, t.Name = strings.TrimSpace(t.Path), strings.TrimSpace(t.Name)
			if t.Type == "local" {
				t.Username, t.Password = "", ""
				if i := slices.IndexFunc(cfg.Destinations, func(old Destination) bool {
					return old.ID == t.ID && old.Type == t.Type && old.Path == t.Path
				}); i >= 0 {
					t.RequireNetworkMount = t.RequireNetworkMount || cfg.Destinations[i].RequireNetworkMount
					continue
				}
				path, err := validLocalDir(cfg.LocalRoots, t.Path)
				if errors.Is(err, os.ErrPermission) {
					respond(w, 403, localWriteProblem(t.Path, t.RequireNetworkMount, err))
					return
				}
				if err != nil {
					problem(w, 400, err)
					return
				}
				t.Path = path
				newLocal = append(newLocal, t)
			} else {
				if d.demo {
					problem(w, 400, errors.New("演示只使用隔离的本地目录"))
					return
				}
				if t.Password == "" {
					for _, old := range cfg.Destinations {
						if t.ID == old.ID && t.Type == old.Type && t.Path == old.Path && t.Username == old.Username {
							t.Password = old.Password
							break
						}
					}
				}
			}
		}
		cfg.Destinations = dests
	}
	if form.UpdateMode != "" {
		cfg.Updates.Mode = form.UpdateMode
	}
	if form.DownloadThreads != nil {
		cfg.DownloadThreads = *form.DownloadThreads
	}
	if form.ConcurrentDownloads != nil {
		cfg.ConcurrentDownloads = *form.ConcurrentDownloads
	}
	if err := validateConfig(cfg); err != nil {
		problem(w, 400, err)
		return
	}
	for _, dst := range newLocal {
		if err := testLocalDestination(dst); err != nil {
			respond(w, 400, localWriteProblem(dst.Path, dst.RequireNetworkMount, err))
			return
		}
	}
	if cfg.Telegram == d.cfg.Telegram && cfg.Updates.Mode == d.cfg.Updates.Mode && cfg.DownloadThreads == d.cfg.DownloadThreads &&
		cfg.ConcurrentDownloads == d.cfg.ConcurrentDownloads && reflect.DeepEqual(cfg.Destinations, d.cfg.Destinations) {
		respond(w, 200, map[string]bool{"reloading": false})
		return
	}
	raw, err := json.MarshalIndent(savedSettings{
		Telegram: cfg.Telegram, Destinations: cfg.Destinations, UpdateMode: cfg.Updates.Mode,
		DownloadThreads: cfg.DownloadThreads, ConcurrentDownloads: cfg.ConcurrentDownloads,
	}, "", "  ")
	if err == nil {
		err = atomicFile(filepath.Join(cfg.StateDir, "web-settings.json"), raw, 0600)
	}
	if err != nil {
		problem(w, 500, errors.New("无法保存后台设置"))
		return
	}
	d.applying = true
	respond(w, 200, map[string]bool{"reloading": true})
	time.AfterFunc(250*time.Millisecond, func() {
		select {
		case d.reload <- struct{}{}:
		default:
		}
	})
}
