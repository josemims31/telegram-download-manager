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
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

const reloadExit = 76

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
	child := flags.Bool("internal-child", false, "")
	trial := flags.String("internal-trial", "", "")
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
	if runtime.GOOS == "linux" && !*child && !*demo {
		launch, err := loadLauncherConfig(configPath)
		if err != nil {
			log.Print(err)
			return 2
		}
		if validUpdateKey(launch.Updates.PublicKey) {
			return supervise(ctx, launch, configPath)
		}
	}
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
		if cfg.Telegram.APIID != 0 || cfg.Updates.Repository != "" {
			log.Print("演示模式请使用独立配置，保留 Telegram 和 GitHub 配置为空")
			return 2
		}
	}
	sessions := &sessionStore{sessions: map[string]webSession{}}
	for {
		code := serve(ctx, cfg, *demo, *trial, sessions)
		if code != reloadExit || ctx.Err() != nil {
			return code
		}
		cfg, err = loadConfig(configPath, *demo)
		if err != nil {
			log.Print(err)
			return 1
		}
		*trial = ""
	}
}

func supervise(ctx context.Context, cfg Config, configPath string) int {
	path, err := os.Executable()
	if err != nil {
		log.Print(err)
		return 1
	}
	updateDir := filepath.Join(cfg.StateDir, "updates")
relaunch:
	for ctx.Err() == nil {
		current, currentManifest, err := installedRelease(cfg, "active")
		if err != nil || !newer(currentManifest.Version, version) {
			current, currentManifest = path, updateManifest{Version: version}
		}
		try, trialManifest, err := installedRelease(cfg, "pending")
		trial := err == nil && newer(trialManifest.Version, currentManifest.Version)
		exe := current
		args := []string{"serve", "--config", configPath, "--internal-child"}
		if trial {
			exe = try
			args = append(args, "--internal-trial", trialManifest.SHA256)
		}
		cmd := exec.Command(exe, args...)
		cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
		if err := cmd.Start(); err != nil {
			log.Print(err)
			if trial {
				rejectUpdate(updateDir, trialManifest.SHA256)
				continue
			}
			return 1
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		var result error
		var startup <-chan time.Time
		if trial {
			startup = time.After(45 * time.Second)
		}
	wait:
		for {
			select {
			case result = <-done:
				break wait
			case <-startup:
				startup = nil
				_, active, err := installedRelease(cfg, "active")
				if err != nil || active.SHA256 != trialManifest.SHA256 {
					_ = cmd.Process.Kill()
					<-done
					rejectUpdate(updateDir, trialManifest.SHA256)
					log.Print("新版启动超时，回退到上一版本")
					continue relaunch
				}
			case <-ctx.Done():
				_ = cmd.Process.Signal(syscall.SIGTERM)
				select {
				case <-done:
				case <-time.After(40 * time.Second):
					_ = cmd.Process.Kill()
					<-done
				}
				return 0
			}
		}
		if trial {
			_, active, err := installedRelease(cfg, "active")
			if err != nil || active.SHA256 != trialManifest.SHA256 {
				rejectUpdate(updateDir, trialManifest.SHA256)
				log.Print("新版未能通过启动检查，回退到上一版本")
				continue
			}
		}
		var failure *exec.ExitError
		if errors.As(result, &failure) && failure.ExitCode() == updateExit {
			continue
		}
		if result != nil {
			log.Print(result)
			return 1
		}
		return 0
	}
	return 0
}

func rejectUpdate(dir, digest string) {
	_ = atomicFile(filepath.Join(dir, "rejected"), []byte(digest), 0600)
	_ = os.Remove(filepath.Join(dir, "pending.json"))
}

func confirmRelease(cfg Config, digest string) error {
	_, m, err := installedRelease(cfg, "pending")
	if err != nil || m.SHA256 != digest || m.Version != version {
		return errors.New("新版启动校验未通过")
	}
	dir := filepath.Join(cfg.StateDir, "updates")
	if err := os.Rename(filepath.Join(dir, "pending.json"), filepath.Join(dir, "active.json")); err != nil {
		return err
	}
	return nil
}

func serve(parent context.Context, cfg Config, demo bool, trial string, sessions *sessionStore) int {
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
	var source telegramSource
	if demo {
		source, err = setupDemo(cfg, q)
	} else {
		source, err = newAccount(ctx, cfg)
	}
	if err != nil {
		log.Print(err)
		return 1
	}
	w := newWorker(cfg, q, source)
	u := &updater{cfg: cfg, restart: make(chan struct{}, 1)}
	dashboard := newDashboard(cfg, w, u, demo)
	dashboard.sessionStore = sessions
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		log.Print(err)
		return 1
	}
	defer listener.Close()
	server := &http.Server{Handler: dashboard.routes(), ReadHeaderTimeout: 8 * time.Second, IdleTimeout: 75 * time.Second,
		ReadTimeout: 25 * time.Second, MaxHeaderBytes: 32 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	if trial != "" {
		if err := confirmRelease(cfg, trial); err != nil {
			log.Print(err)
			return 1
		}
	}
	done := make(chan error, 1)
	workerDone := make(chan struct{})
	monitorDone := make(chan struct{})
	go func() { defer close(workerDone); w.loop(ctx) }()
	go func() { defer close(monitorDone); w.monitorLoop(ctx) }()
	go u.daily(ctx)
	go func() { done <- server.Serve(listener) }()
	log.Printf("Telegram 下载管理器 %s 监听 %s", version, listener.Addr())
	exit := 0
	select {
	case <-parent.Done():
	case <-u.restart:
		exit = updateExit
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
	for _, d := range cfg.Destinations {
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
		for _, pair := range [][2]string{{state, real}, {real, state}, {stage, real}, {real, stage}} {
			rel, err := filepath.Rel(pair[0], pair[1])
			if err == nil && filepath.IsLocal(rel) {
				return errors.New("下载目录不能包含项目数据，也不能放在项目数据目录内")
			}
		}
	}
	return nil
}
