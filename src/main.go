package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

const reloadExit = 76

var version = "v0.1.45"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 1 && args[0] == "version" {
		fmt.Println(version)
		return 0
	}
	if len(args) > 0 && args[0] == "serve" {
		args = args[1:]
	}
	flags := flag.NewFlagSet("tdm serve", flag.ContinueOnError)
	configFile := flags.String("config", "config/config.json", "配置文件")
	demo := flags.Bool("demo", false, "仅监听本机的演示数据")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		return 2
	}
	configPath, err := filepath.Abs(*configFile)
	if err != nil {
		log.Print(err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := loadConfig(configPath, *demo)
	if err != nil {
		log.Print(err)
		return 2
	}
	if *demo {
		host, _, _ := net.SplitHostPort(cfg.Listen)
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			log.Print("演示模式只允许监听回环地址")
			return 2
		}
		if cfg.Telegram.APIID != 0 {
			log.Print("演示模式请使用独立配置，保留 Telegram 配置为空")
			return 2
		}
	}
	sessions := &sessionStore{sessions: map[string]webSession{}}
	for {
		code := serve(ctx, cfg, *demo, sessions)
		if code != reloadExit || ctx.Err() != nil {
			return code
		}
		cfg, err = loadConfig(configPath, *demo)
		if err != nil {
			log.Print(err)
			return 1
		}
	}
}

func serve(parent context.Context, cfg Config, demo bool, sessions *sessionStore) int {
	ctx, stop := context.WithCancel(parent)
	defer stop()
	if err := prepareStorage(cfg); err != nil {
		log.Print(err)
		return 1
	}
	lock, err := lockState(filepath.Join(cfg.StateDir, "service.lock"))
	if err != nil {
		log.Print("同一个数据目录已有进程在使用：", err)
		return 1
	}
	defer lock.Close()
	q, err := openQueue(cfg.StateDir)
	if err != nil {
		log.Print(err)
		return 1
	}
	defer q.db.Close()
	if err := q.recover(ctx); err != nil {
		log.Print(err)
		return 1
	}
	updates := newMonitorUpdates()
	var source telegramSource
	var accounts *telegramAccounts
	if demo {
		source, err = setupDemo(cfg, q)
	} else {
		accounts, err = openTelegramAccounts(ctx, cfg)
		if err == nil {
			source = accounts.get(primaryAccount)
		}
	}
	if err != nil {
		log.Print(err)
		return 1
	}
	w := newWorker(cfg, q, source)
	w.accounts = accounts
	dashboard := newDashboard(cfg, w, demo)
	dashboard.sessionStore = sessions
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		log.Print(err)
		return 1
	}
	defer listener.Close()
	server := &http.Server{Handler: dashboard.routes(), ReadHeaderTimeout: 8 * time.Second, IdleTimeout: 75 * time.Second,
		ReadTimeout: 25 * time.Second, MaxHeaderBytes: 32 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan error, 1)
	workerDone := make(chan struct{})
	monitorDone := make(chan struct{})
	go func() { defer close(workerDone); w.loop(ctx) }()
	if accounts != nil {
		for _, source := range accounts.items {
			accounts.startMonitor(w, source)
		}
	} else {
		go func() {
			defer close(monitorDone)
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			w.monitorLoop(ctx, updates, ticker.C)
		}()
	}
	go func() { done <- server.Serve(listener) }()
	log.Printf("Telegram 下载管理器 %s 监听 %s", version, listener.Addr())
	exit := 0
	select {
	case <-parent.Done():
	case <-dashboard.reload:
		exit = reloadExit
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Print(err)
			exit = 1
		}
	}
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdown)
	if accounts != nil {
		go func() {
			// Account creation is rejected after the service context is canceled.
			accounts.mu.Lock()
			accounts.mu.Unlock()
			accounts.rules.Wait()
			close(monitorDone)
		}()
	}
	select {
	case <-workerDone:
	case <-shutdown.Done():
	}
	select {
	case <-monitorDone:
	case <-shutdown.Done():
	}
	return exit
}

func prepareStorage(cfg Config) error {
	if err := os.MkdirAll(cfg.StateDir, 0700); err != nil {
		return err
	}
	state, err := filepath.EvalSymlinks(cfg.StateDir)
	if err != nil {
		return err
	}
	// An existing systemd service may need its installer rerun to grant
	// access to the new staging directory. Direct downloads can still start.
	stage := cfg.stagingDir()
	if err := os.MkdirAll(stage, 0700); err != nil && !errors.Is(err, os.ErrPermission) && !errors.Is(err, syscall.EROFS) {
		return err
	}
	if real, err := filepath.EvalSymlinks(stage); err == nil && real != stage {
		return errors.New("暂存目录不能是符号链接")
	}
	for i := range cfg.Destinations {
		d := &cfg.Destinations[i]
		if d.Type != "local" {
			continue
		}
		if !d.RequireNetworkMount {
			if err := os.MkdirAll(d.Path, 0700); err != nil {
				return err
			}
		}
		real, err := filepath.EvalSymlinks(d.Path)
		if d.RequireNetworkMount && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if cfg.configFile != "" && within(real, cfg.configFile) {
			return errors.New("下载目录不能包含项目配置文件")
		}
		for _, pair := range [][2]string{{state, real}, {real, state}, {stage, real}, {real, stage}} {
			rel, err := filepath.Rel(pair[0], pair[1])
			if err == nil && filepath.IsLocal(rel) {
				return errors.New("下载目录不能包含项目数据，也不能放在项目数据目录内")
			}
		}
		d.localPath = real
	}
	return nil
}
