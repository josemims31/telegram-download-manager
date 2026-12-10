package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

var version = "v0.1.16"

const updateExit = 75
const maxBinarySize = 128 << 20

var releaseTag = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type updateManifest struct {
	Version, OS, Arch, SHA256 string
	Size                      int64
}

type signedUpdate struct {
	Manifest  []byte
	Signature []byte
}

type updateState struct {
	Checked, Latest, Message string
	Available                bool
	Staged                   bool
}

type updater struct {
	cfg     Config
	mu      sync.Mutex
	checkMu sync.Mutex
	state   updateState
	restart chan struct{}
}

var githubHTTP = &http.Client{
	Transport: &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 25 * time.Second, IdleConnTimeout: 30 * time.Second,
	},
	CheckRedirect: func(req *http.Request, prev []*http.Request) error {
		if req.URL.Host != "api.github.com" {
			req.Header.Del("Authorization")
		}
		if len(prev) >= 4 || req.URL.Scheme != "https" || req.URL.User != nil {
			return http.ErrUseLastResponse
		}
		switch req.URL.Host {
		case "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
			return nil
		default:
			return http.ErrUseLastResponse
		}
	},
}

func validUpdateKey(encoded string) bool {
	key, err := base64.StdEncoding.DecodeString(encoded)
	return err == nil && len(key) == ed25519.PublicKeySize
}

func installPrerequisites(cfg Config) []string {
	var missing []string
	if runtime.GOOS != "linux" {
		missing = append(missing, "安装更新仅支持 Linux。")
	}
	if cfg.Updates.Repository == "" {
		missing = append(missing, "请配置 GitHub 更新仓库。")
	}
	if !validUpdateKey(cfg.Updates.PublicKey) {
		missing = append(missing, "请配置更新签名公钥 updates.publicKey。")
	}
	return missing
}

func platformAsset() string { return "tdm-" + runtime.GOOS + "-" + runtime.GOARCH }

func verifyManifest(cfg Config, s signedUpdate) (updateManifest, error) {
	var m updateManifest
	key, err := base64.StdEncoding.DecodeString(cfg.Updates.PublicKey)
	if err != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, s.Manifest, s.Signature) {
		return m, errors.New("更新签名校验失败")
	}
	if err := json.Unmarshal(s.Manifest, &m); err != nil || !releaseTag.MatchString(m.Version) ||
		!digestPattern.MatchString(m.SHA256) || m.OS != runtime.GOOS || m.Arch != runtime.GOARCH || m.Size < 1 || m.Size > maxBinarySize {
		return m, errors.New("更新清单与当前系统不匹配")
	}
	return m, nil
}

func newer(tag, installed string) bool {
	a, b := releaseTag.FindStringSubmatch(tag), releaseTag.FindStringSubmatch(installed)
	if len(a) != 4 || len(b) != 4 {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, xe := strconv.ParseUint(a[i], 10, 64)
		y, ye := strconv.ParseUint(b[i], 10, 64)
		if xe != nil || ye != nil {
			return false
		}
		if x != y {
			return x > y
		}
	}
	return false
}

func githubGet(ctx context.Context, address string, token ...string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "telegram-download-manager")
	req.Header.Set("Accept", "application/vnd.github+json, application/octet-stream")
	if req.URL.Host == "api.github.com" && len(token) > 0 && token[0] != "" {
		req.Header.Set("Authorization", "Bearer "+token[0])
		if strings.Contains(req.URL.Path, "/releases/assets/") {
			req.Header.Set("Accept", "application/octet-stream")
		}
	}
	res, err := githubHTTP.Do(req)
	if err != nil {
		return nil, errors.New("无法连接 GitHub")
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		if res.StatusCode == http.StatusNotFound && req.URL.Host == "api.github.com" &&
			strings.HasSuffix(req.URL.Path, "/releases/latest") {
			if req.Header.Get("Authorization") == "" {
				return nil, errors.New("仓库尚无稳定发布，或私有仓库需要只读令牌。")
			}
			return nil, errors.New("找不到稳定发布，请检查仓库和令牌权限。")
		}
		return nil, fmt.Errorf("GitHub 返回 HTTP %d", res.StatusCode)
	}
	return res.Body, nil
}

func githubRead(ctx context.Context, address string, limit int64, token ...string) ([]byte, error) {
	r, err := githubGet(ctx, address, token...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, errors.New("GitHub 更新响应不完整或过大")
	}
	return raw, nil
}

func (u *updater) status() updateState {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.state
}

func (u *updater) check(ctx context.Context, install bool, expected string) error {
	if u.cfg.Updates.Repository == "" {
		return errors.New("请先在配置文件中填写 GitHub 仓库")
	}
	if install {
		if missing := installPrerequisites(u.cfg); len(missing) > 0 {
			return errors.New(strings.Join(missing, " "))
		}
	}
	u.checkMu.Lock()
	defer u.checkMu.Unlock()
	if u.status().Staged {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Minute)
	defer cancel()
	tag, err := u.latest(ctx)
	state := updateState{Checked: time.Now().Local().Format("01-02 15:04"), Latest: tag, Available: newer(tag, version)}
	if err == nil {
		switch {
		case expected != "" && tag != expected:
			err = errors.New("可用版本已变化，请重新检查并确认。")
		case !state.Available:
			state.Message = "当前已是最新版本"
		case !install:
			state.Message = "找到新版本 {version}"
		default:
			err = u.stage(ctx, tag)
			if err == nil {
				state.Message = "签名验证通过，正在安全重启"
				state.Staged = true
			}
		}
	}
	if err != nil {
		state.Message = err.Error()
	}
	u.mu.Lock()
	u.state = state
	u.mu.Unlock()
	if state.Staged {
		time.AfterFunc(500*time.Millisecond, func() {
			select {
			case u.restart <- struct{}{}:
			default:
			}
		})
	}
	return err
}

func (u *updater) latest(ctx context.Context) (string, error) {
	raw, err := githubRead(ctx, "https://api.github.com/repos/"+u.cfg.Updates.Repository+"/releases/latest", 1<<20, u.cfg.Updates.GitHubToken)
	if err != nil {
		return "", err
	}
	var release struct {
		Tag               string `json:"tag_name"`
		Draft, Prerelease bool
	}
	if err := json.Unmarshal(raw, &release); err != nil || release.Draft || release.Prerelease || !releaseTag.MatchString(release.Tag) {
		return "", errors.New("没有可用的稳定版本")
	}
	return release.Tag, nil
}

func (u *updater) stage(ctx context.Context, tag string) error {
	addresses, err := u.assetAddresses(ctx, tag)
	if err != nil {
		return err
	}
	token := u.cfg.Updates.GitHubToken
	manifest, err := githubRead(ctx, addresses[0], 16<<10, token)
	if err != nil {
		return err
	}
	sigData, err := githubRead(ctx, addresses[1], 200, token)
	if err != nil {
		return err
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigData)))
	if err != nil {
		return errors.New("更新签名格式有误")
	}
	record := signedUpdate{manifest, sig}
	m, err := verifyManifest(u.cfg, record)
	if err != nil {
		return err
	}
	if m.Version != tag {
		return errors.New("更新清单的版本与发布标签不符")
	}
	failed, err := os.ReadFile(filepath.Join(u.cfg.StateDir, "updates", "rejected"))
	if err == nil && strings.TrimSpace(string(failed)) == m.SHA256 {
		return errors.New("该更新启动失败，已回退到可用版本")
	}
	dir := filepath.Join(u.cfg.StateDir, "updates")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	r, err := githubGet(ctx, addresses[2], token)
	if err != nil {
		return err
	}
	defer r.Close()
	file, err := os.CreateTemp(dir, ".incoming-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(r, m.Size+1))
	if err == nil && n == m.Size && hex.EncodeToString(hash.Sum(nil)) == m.SHA256 {
		err = errors.Join(file.Chmod(0700), file.Sync(), file.Close())
	} else {
		file.Close()
		return errors.New("更新文件大小或 SHA-256 不符")
	}
	if err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(dir, m.SHA256)); err != nil {
		return err
	}
	recordJSON, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return atomicFile(filepath.Join(dir, "pending.json"), recordJSON, 0600)
}

func (u *updater) assetAddresses(ctx context.Context, tag string) ([3]string, error) {
	var out [3]string
	names := [3]string{platformAsset() + ".json", platformAsset() + ".sig", platformAsset()}
	if u.cfg.Updates.GitHubToken == "" {
		for i, name := range names {
			out[i] = "https://github.com/" + u.cfg.Updates.Repository + "/releases/download/" + tag + "/" + name
		}
		return out, nil
	}
	base := "https://api.github.com/repos/" + u.cfg.Updates.Repository + "/releases/"
	raw, err := githubRead(ctx, base+"tags/"+tag, 1<<20, u.cfg.Updates.GitHubToken)
	if err != nil {
		return out, err
	}
	var release struct {
		Assets []struct {
			ID   int64
			Name string
		}
	}
	if err := json.Unmarshal(raw, &release); err != nil {
		return out, err
	}
	for _, asset := range release.Assets {
		for i, name := range names {
			if name == asset.Name && asset.ID > 0 {
				out[i] = base + "assets/" + strconv.FormatInt(asset.ID, 10)
			}
		}
	}
	for _, address := range out {
		if address == "" {
			return out, errors.New("GitHub 发布缺少更新附件")
		}
	}
	return out, nil
}

func (u *updater) daily(ctx context.Context) {
	if u.cfg.Updates.Mode == "manual" || u.cfg.Updates.Repository == "" {
		return
	}
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	filename := filepath.Join(u.cfg.StateDir, "update-last-check")
	for {
		raw, _ := os.ReadFile(filename)
		last, _ := strconv.ParseInt(string(raw), 10, 64)
		if time.Since(time.Unix(last, 0)) >= 24*time.Hour {
			if err := atomicFile(filename, []byte(strconv.FormatInt(time.Now().Unix(), 10)), 0600); err == nil {
				if err := u.check(ctx, u.cfg.Updates.Mode == "install", ""); err != nil && ctx.Err() == nil {
					log.Println("自动检查更新：", err)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func installedRelease(cfg Config, key string) (string, updateManifest, error) {
	var empty updateManifest
	if !validUpdateKey(cfg.Updates.PublicKey) {
		return "", empty, os.ErrNotExist
	}
	dir := filepath.Join(cfg.StateDir, "updates")
	raw, err := os.ReadFile(filepath.Join(dir, key+".json"))
	if err != nil {
		return "", empty, err
	}
	var s signedUpdate
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", empty, err
	}
	m, err := verifyManifest(cfg, s)
	if err != nil {
		return "", empty, err
	}
	filename := filepath.Join(dir, m.SHA256)
	f, err := os.Open(filename)
	if err != nil {
		return "", empty, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != m.Size {
		return "", empty, errors.New("更新文件大小不符")
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil || hex.EncodeToString(sum.Sum(nil)) != m.SHA256 {
		return "", empty, errors.New("更新文件 SHA-256 不符")
	}
	return filename, m, nil
}

func atomicFile(name string, data []byte, perm os.FileMode) error {
	file, err := os.CreateTemp(filepath.Dir(name), ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(perm); err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close())
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), name)
}
