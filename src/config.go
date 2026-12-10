package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

const defaultDownloadThreads = 8
const maxConcurrentDownloads = 5

type Config struct {
	Listen              string
	WebPassword         string
	SecureCookies       bool
	StateDir            string
	Telegram            TelegramConfig
	LocalRoots          []string
	AllowedClients      []string
	Destinations        []Destination
	Updates             UpdateConfig
	DownloadThreads     int
	ConcurrentDownloads int

	defaultDestinationID string
	tmpDir               string
}

type TelegramConfig struct {
	APIID   telegramAPIID
	APIHash string
}

type telegramAPIID int

func (id *telegramAPIID) UnmarshalJSON(data []byte) error {
	if len(data) == 0 || data[0] != '"' {
		return json.Unmarshal(data, (*int)(id))
	}
	var quoted string
	if err := json.Unmarshal(data, &quoted); err != nil {
		return err
	}
	value, err := strconv.Atoi(quoted)
	if err != nil {
		return errors.New("telegram.apiID 必须是整数或表示整数的字符串")
	}
	*id = telegramAPIID(value)
	return nil
}

type Destination struct {
	ID, Name, Type, Path, Username, Password string
	AllowPlainHTTP                           bool
	StageBeforeSaving                        bool
	RequireNetworkMount                      bool
}

func (d Destination) usesStaging() bool {
	return d.StageBeforeSaving || d.Type == "webdav"
}

func (cfg Config) stagingDir() string {
	if cfg.tmpDir != "" {
		return cfg.tmpDir
	}
	return filepath.Join(filepath.Dir(cfg.StateDir), "tmp")
}

type UpdateConfig struct {
	Mode, Repository, PublicKey string
	GitHubToken                 string
}

var shortID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,40}$`)
var repoID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,38}/[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}$`)

func readConfig(filename string, dest any, strict bool) error {
	f, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return errors.New("配置文件必须是普通 JSON 文件，大小不能超过 64 KiB")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return errors.New("配置含密码，请将其权限设为 0600")
	}
	reader := json.NewDecoder(io.LimitReader(f, 64<<10))
	if strict {
		reader.DisallowUnknownFields()
	}
	if err := reader.Decode(dest); err != nil {
		return fmt.Errorf("配置解析失败：%w", err)
	}
	if reader.Decode(new(any)) != io.EOF {
		return errors.New("配置只能包含一个 JSON 对象")
	}
	return nil
}

func resolveConfigPath(base, name string) string {
	if filepath.IsAbs(name) {
		return filepath.Clean(name)
	}
	return filepath.Join(base, name)
}

func resolveStateDir(base, name string) string {
	if name == "" {
		name = "state"
	}
	return resolveConfigPath(base, name)
}

// The launcher uses only these fields to locate and verify signed releases.
// The selected application validates the rest with its own config schema.
func loadLauncherConfig(filename string) (Config, error) {
	var launch struct {
		StateDir string
		Updates  struct{ PublicKey string }
	}
	if err := readConfig(filename, &launch, false); err != nil {
		return Config{}, err
	}
	base, err := filepath.Abs(filepath.Dir(filename))
	if err != nil {
		return Config{}, err
	}
	return Config{
		StateDir: resolveStateDir(base, launch.StateDir),
		Updates:  UpdateConfig{PublicKey: launch.Updates.PublicKey},
	}, nil
}

func loadConfig(filename string, demo bool) (Config, error) {
	var cfg Config
	if err := readConfig(filename, &cfg, true); err != nil {
		return cfg, err
	}
	if cfg.Listen == "" {
		cfg.Listen = "0.0.0.0:10007"
		if demo {
			cfg.Listen = "127.0.0.1:10007"
		}
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil || host == "" || port == "" {
		return cfg, errors.New("listen 必须包含明确的地址和端口")
	}
	if len(cfg.WebPassword) < 12 || len(cfg.WebPassword) > 256 || cfg.WebPassword == "替换为专用的长密码" {
		return cfg, errors.New("webPassword 请换成专用密码，长度须为 12 到 256 字节")
	}
	base, err := filepath.Abs(filepath.Dir(filename))
	if err != nil {
		return cfg, err
	}
	cfg.StateDir = resolveStateDir(base, cfg.StateDir)
	for i, name := range cfg.LocalRoots {
		cfg.LocalRoots[i] = resolveConfigPath(base, name)
	}
	project := base
	if filepath.Base(base) == "config" {
		project = filepath.Dir(base)
	}
	cfg.tmpDir = filepath.Join(project, "tmp")
	defaultPath := filepath.Join(base, "..", "data", "downloads")
	var configuredDefaultID string
	for i := range cfg.Destinations {
		d := &cfg.Destinations[i]
		if d.Type == "local" && d.Path != "" {
			d.Path = resolveConfigPath(base, d.Path)
			if d.Path == defaultPath {
				configuredDefaultID = d.ID
			}
		}
	}
	if len(cfg.LocalRoots) == 0 {
		for _, d := range cfg.Destinations {
			if d.Type == "local" && d.Path != "" {
				cfg.LocalRoots = append(cfg.LocalRoots, d.Path)
			}
		}
	}
	for _, network := range cfg.AllowedClients {
		if _, _, err := net.ParseCIDR(network); err != nil {
			return cfg, errors.New("allowedClients 需要使用 CIDR 网段")
		}
	}
	if cfg.Updates.Mode == "" {
		cfg.Updates.Mode = "manual"
	}
	if err := loadWebSettings(&cfg); err != nil {
		return cfg, err
	}
	if cfg.DownloadThreads == 0 {
		cfg.DownloadThreads = defaultDownloadThreads
	}
	if cfg.ConcurrentDownloads == 0 {
		cfg.ConcurrentDownloads = maxConcurrentDownloads
	}
	for _, d := range cfg.Destinations {
		if d.Type == "local" && d.Path == defaultPath {
			cfg.defaultDestinationID = d.ID
			break
		}
		if d.ID == configuredDefaultID {
			cfg.defaultDestinationID = d.ID
		}
	}
	return cfg, validateConfig(cfg)
}

func validateConfig(cfg Config) error {
	if !validDownloadThreads(cfg.DownloadThreads) {
		return errors.New("单文件下载线程上限须为 1、2、4 或 8")
	}
	if cfg.ConcurrentDownloads < 1 || cfg.ConcurrentDownloads > maxConcurrentDownloads {
		return errors.New("同时下载文件数须为 1 至 5")
	}
	if (cfg.Telegram.APIID > 0) != (cfg.Telegram.APIHash != "") || cfg.Telegram.APIID < 0 {
		return errors.New("Telegram API ID 与 API Hash 必须同时填写")
	}
	if len(cfg.Destinations) == 0 {
		return errors.New("至少需要配置一个下载目录")
	}
	ids := map[string]bool{}
	locations := map[string]bool{}
	for i := range cfg.Destinations {
		d := &cfg.Destinations[i]
		if !shortID.MatchString(d.ID) || ids[d.ID] || strings.TrimSpace(d.Name) == "" {
			return errors.New("下载目录须有不同的 id 和名称")
		}
		if d.Path == "" {
			return fmt.Errorf("目录 %s 缺少 path", d.ID)
		}
		switch d.Type {
		case "local":
			if !filepath.IsAbs(d.Path) || within(d.Path, cfg.StateDir) || within(cfg.StateDir, d.Path) {
				return fmt.Errorf("目录 %s 与项目数据目录不能互相包含", d.ID)
			}
			if within(d.Path, cfg.stagingDir()) || within(cfg.stagingDir(), d.Path) {
				return fmt.Errorf("目录 %s 与暂存目录不能互相包含", d.ID)
			}
		case "smb":
			if _, _, _, err := splitSMB(d.Path); err != nil {
				return fmt.Errorf("目录 %s 的 SMB 地址无效", d.ID)
			}
			if d.Username == "" || d.Password == "" {
				return fmt.Errorf("目录 %s 缺少 SMB 账号密码", d.ID)
			}
		case "webdav":
			u, err := url.Parse(d.Path)
			if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
				(u.Scheme != "https" && !(d.AllowPlainHTTP && u.Scheme == "http")) {
				return fmt.Errorf("目录 %s 需要有效的 WebDAV 地址，默认要求 HTTPS", d.ID)
			}
		default:
			return fmt.Errorf("目录 %s 的类型必须为 local、smb 或 webdav", d.ID)
		}
		loc := d.Type + ":" + strings.TrimRight(d.Path, "/")
		if locations[loc] {
			return fmt.Errorf("下载目录 %s 的位置重复", d.ID)
		}
		locations[loc], ids[d.ID] = true, true
	}
	if cfg.Updates.Mode != "manual" && cfg.Updates.Mode != "check" && cfg.Updates.Mode != "install" {
		return errors.New("updates.mode 必须为 manual、check 或 install")
	}
	if cfg.Updates.Repository != "" && !repoID.MatchString(cfg.Updates.Repository) {
		return errors.New("updates.repository 应填写 GitHub owner/repo")
	}
	if cfg.Updates.Mode == "install" {
		if cfg.Updates.Repository == "" || !validUpdateKey(cfg.Updates.PublicKey) {
			return errors.New("自动安装需要配置 GitHub 仓库和 Ed25519 公钥")
		}
		if runtime.GOOS != "linux" {
			return errors.New("自动安装仅支持 Linux")
		}
	}
	return nil
}

func validDownloadThreads(n int) bool {
	return n == 1 || n == 2 || n == 4 || n == 8
}

func within(base, child string) bool {
	rel, err := filepath.Rel(base, child)
	return err == nil && filepath.IsLocal(rel)
}
