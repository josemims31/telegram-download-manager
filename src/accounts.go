package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const primaryAccount = "primary"

type accountView struct {
	Key, DisplayName string
	UserID           int64 `json:",omitempty"`
	AccountState
	monitorOwner int64
}

// Keep the last verified identity for display and read-only rule listing while
// signed out. Request authorization and task execution still use AccountState.
type accountIdentity struct {
	ID   int64
	Name string
}

func (a *account) view(key string) accountView {
	a.mu.RLock()
	defer a.mu.RUnlock()
	state := a.stateLocked()
	identity := a.identity
	if state.ID != 0 && (state.ID != identity.ID || identity.Name == "") {
		identity = accountIdentity{state.ID, state.Label}
	}
	return accountView{Key: key, DisplayName: identity.Name, UserID: state.ID, AccountState: state, monitorOwner: identity.ID}
}

// The caller holds the account lock.
func (a *account) rememberIdentity(identity accountIdentity) {
	if a.identity == identity {
		return
	}
	a.identity = identity
	if a.identityPath != "" {
		data, _ := json.Marshal(identity)
		if err := atomicFile(a.identityPath, data, 0600); err != nil {
			log.Print("无法保存 Telegram 账号显示信息")
		}
	}
}

// The primary account keeps its original files so upgrades preserve its login.
// Additional accounts each have their own private session and rate state.
type telegramAccounts struct {
	ctx     context.Context
	cfg     Config
	mu      sync.RWMutex
	loginMu sync.Mutex
	items   map[string]*account
	rules   sync.WaitGroup
}

func openTelegramAccounts(ctx context.Context, cfg Config) (*telegramAccounts, error) {
	a := &telegramAccounts{ctx: ctx, cfg: cfg, items: make(map[string]*account)}
	if err := a.open(primaryAccount, cfg.StateDir); err != nil {
		return nil, err
	}
	root := filepath.Join(cfg.StateDir, "accounts")
	if err := os.Mkdir(root, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return nil, errors.New("Telegram 账号目录不可用")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() && shortID.MatchString(entry.Name()) && entry.Name() != primaryAccount {
			if err := a.open(entry.Name(), filepath.Join(root, entry.Name())); err != nil {
				return nil, err
			}
		}
	}
	return a, nil
}

func (a *telegramAccounts) open(key, dir string) error {
	cfg := a.cfg
	cfg.StateDir = dir
	source, err := newAccount(a.ctx, cfg, newMonitorUpdates())
	if err == nil {
		a.items[key] = source
	}
	return err
}

func (a *telegramAccounts) get(key string) *account {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.items[key]
}

func (a *telegramAccounts) views() []accountView {
	a.mu.RLock()
	defer a.mu.RUnlock()
	views := make([]accountView, 0, len(a.items))
	for key, source := range a.items {
		views = append(views, source.view(key))
	}
	slices.SortFunc(views, func(l, r accountView) int {
		if l.Key == r.Key {
			return 0
		}
		if l.Key == primaryAccount {
			return -1
		}
		if r.Key == primaryAccount {
			return 1
		}
		return strings.Compare(l.Key, r.Key)
	})
	return views
}

func (a *telegramAccounts) byOwner(owner int64) *account {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, source := range a.items {
		if state := source.state(); state.ID == owner && owner != 0 && state.Step == "ready" {
			return source
		}
	}
	return nil
}

func (a *telegramAccounts) add(w *worker) (accountView, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.ctx.Err(); err != nil {
		return accountView{}, err
	}
	if a.cfg.Telegram.APIID == 0 {
		return accountView{}, errors.New("请先配置 Telegram API ID 和 API Hash")
	}
	key := strconv.FormatInt(time.Now().UnixNano(), 16) + "-" + newID()[:12]
	dir := filepath.Join(a.cfg.StateDir, "accounts", key)
	if err := os.Mkdir(dir, 0700); err != nil {
		return accountView{}, err
	}
	if err := a.open(key, dir); err != nil {
		return accountView{}, err
	}
	source := a.items[key]
	a.startMonitor(w, source)
	return source.view(key), nil
}

func (a *telegramAccounts) login(ctx context.Context, source *account, step, value string) error {
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	if err := source.login(ctx, step, value); err != nil {
		return err
	}
	state := source.state()
	if state.Step != "ready" {
		return nil
	}
	a.mu.RLock()
	for _, other := range a.items {
		if other != source && other.state().ID == state.ID {
			a.mu.RUnlock()
			if err := source.login(ctx, "logout", ""); err != nil {
				return err
			}
			return errors.New("此 Telegram 账号已经登录")
		}
	}
	a.mu.RUnlock()
	return nil
}

func (a *telegramAccounts) startMonitor(w *worker, source *account) {
	a.rules.Go(func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		w.monitorAccount(a.ctx, source, source.monitorUpdates, ticker.C, nil)
	})
}
