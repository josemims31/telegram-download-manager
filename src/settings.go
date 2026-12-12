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
	"sync"
	"time"
)

type savedSettings struct {
	Telegram            TelegramConfig
	Destinations        []Destination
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
	cfg.Telegram, cfg.Destinations = settings.Telegram, settings.Destinations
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
	respond(w, 200, map[string]any{"apiID": d.cfg.Telegram.APIID, "hasAPIHash": d.cfg.Telegram.APIHash != "",
		"destinations":        destinations,
		"concurrentDownloads": d.cfg.ConcurrentDownloads,
		"demo":                d.demo, "applying": d.applying.Load()})
}

func validLocalDir(value string) (string, error) {
	if !filepath.IsAbs(value) {
		return "", errors.New("请输入本地目录的绝对路径")
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(value))
	if errors.Is(err, os.ErrPermission) {
		return "", err
	}
	if err == nil {
		info, err := os.Stat(resolved)
		if errors.Is(err, os.ErrPermission) {
			return "", err
		}
		if err == nil && info.IsDir() {
			return resolved, nil
		}
	}
	return "", errors.New("本地保存路径必须是已存在的目录")
}

func checkLocalDirectory(w http.ResponseWriter, dst *Destination, policy func() ([]string, error)) bool {
	if err := testLocalDestination(dst); err != nil {
		respond(w, 400, localWriteProblem(dst.Path, dst.RequireNetworkMount, err))
		return false
	}
	paths, err := policy()
	if p := restartProblem(dst.Path, paths, err); p != nil {
		respond(w, 400, p)
		return false
	}
	return true
}

// Probe a copy of a saved destination only. Never apply other form changes.
func (d *dashboard) checkDirectory(w http.ResponseWriter, r *http.Request) {
	var form struct{ ID string }
	if !readJSON(w, r, &form) {
		return
	}
	for _, dst := range d.cfg.Destinations {
		if dst.ID != form.ID || dst.Type != "local" {
			continue
		}
		if dst.localPath != "" {
			dst.Path = dst.localPath
		}
		if checkLocalDirectory(w, &dst, serviceWritePaths) {
			respond(w, 200, map[string]string{"path": dst.Path})
		}
		return
	}
	problem(w, 404, errors.New("所选下载目录不存在"))
}

func (d *dashboard) putSettings(w http.ResponseWriter, r *http.Request) {
	var form struct {
		Telegram            *TelegramConfig
		Destinations        *[]Destination
		ConcurrentDownloads *int
	}
	if !readJSON(w, r, &form) {
		return
	}
	d.changeMu.Lock()
	defer d.changeMu.Unlock()
	if d.applying.Load() {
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
		if cfg.Telegram != d.cfg.Telegram && slices.ContainsFunc(d.accountViews(), func(a accountView) bool { return a.Label != "" }) {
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
			problem(w, 400, errors.New("默认下载目录不可移除"))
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
					t.localPath = cfg.Destinations[i].localPath
					continue
				}
				path, err := validLocalDir(t.Path)
				if errors.Is(err, os.ErrPermission) {
					respond(w, 403, directoryProblem{Error: "无法进入上级目录", Path: t.Path,
						Hint: "请检查上级目录的进入权限和挂载状态。"})
					return
				}
				if err != nil {
					problem(w, 400, err)
					return
				}
				if d.demo && !slices.ContainsFunc(cfg.demoRoots, func(root string) bool {
					real, err := filepath.EvalSymlinks(root)
					return err == nil && within(real, path)
				}) {
					problem(w, 400, errors.New("演示只使用隔离的本地目录"))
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
	if form.ConcurrentDownloads != nil {
		cfg.ConcurrentDownloads = *form.ConcurrentDownloads
	}
	if err := validateConfig(cfg); err != nil {
		problem(w, 400, err)
		return
	}
	policy := sync.OnceValues(serviceWritePaths)
	for _, dst := range newLocal {
		if !checkLocalDirectory(w, dst, policy) {
			return
		}
	}
	if cfg.Telegram == d.cfg.Telegram &&
		cfg.ConcurrentDownloads == d.cfg.ConcurrentDownloads && reflect.DeepEqual(cfg.Destinations, d.cfg.Destinations) {
		respond(w, 200, map[string]bool{"reloading": false})
		return
	}
	raw, err := json.MarshalIndent(savedSettings{
		Telegram: cfg.Telegram, Destinations: cfg.Destinations,
		ConcurrentDownloads: cfg.ConcurrentDownloads,
	}, "", "  ")
	if err == nil {
		err = atomicFile(filepath.Join(cfg.StateDir, "web-settings.json"), raw, 0600)
	}
	if err != nil {
		problem(w, 500, errors.New("无法保存后台设置"))
		return
	}
	d.applying.Store(true)
	respond(w, 200, map[string]bool{"reloading": true})
	time.AfterFunc(250*time.Millisecond, func() {
		select {
		case d.reload <- struct{}{}:
		default:
		}
	})
}
