package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestNewLocalDestinationProbesAndCleans(t *testing.T) {
	cfg, _ := fixture(t)
	base := t.TempDir()
	path := filepath.Join(base, "additional")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	test := dashboard{cfg: cfg}
	dests := append(cfg.Destinations, Destination{ID: "new", Name: "New", Type: "local", Path: path})
	body, err := json.Marshal(map[string]any{"Destinations": dests})
	if err != nil {
		t.Fatal(err)
	}
	save := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("PUT", "/manage/settings", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		test.putSettings(w, r)
		return w
	}
	if runtime.GOOS == "linux" && os.Geteuid() != 0 {
		if err := os.Chmod(path, 0500); err != nil {
			t.Fatal(err)
		}
		response := save()
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "chmod u+rwx") {
			t.Fatalf("expected permission guidance: %d %s", response.Code, response.Body.String())
		}
		if _, err := os.Stat(filepath.Join(cfg.StateDir, "web-settings.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("invalid destination was saved", err)
		}
		if err := os.Chmod(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(base, 0100); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(base, 0700) })
	}
	response := save()
	if response.Code != http.StatusOK {
		t.Fatalf("writable destination was rejected: %d %s", response.Code, response.Body.String())
	}
	status := httptest.NewRecorder()
	test.getSettings(status, httptest.NewRequest("GET", "/manage/settings", nil))
	var settings struct {
		Applying     bool
		Destinations []Destination
	}
	if err := json.Unmarshal(status.Body.Bytes(), &settings); err != nil || !settings.Applying || len(settings.Destinations) != len(cfg.Destinations) {
		t.Fatalf("expected pending reload with original destinations: %s (%v)", status.Body, err)
	}
	if files, err := os.ReadDir(path); err != nil || len(files) != 0 {
		t.Fatalf("test file remained: %v %v", files, err)
	}
}

func TestLocalStorageRootRejectsSymlinkComponents(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "directory")
	child := filepath.Join(dir, "subfolder")
	if err := os.MkdirAll(child, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := openLocalRoot(child)
	if err != nil {
		t.Fatal(err)
	}
	root.Close()
	link := filepath.Join(base, "link")
	if err := os.Symlink(dir, link); err != nil {
		if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314)) {
			t.Skip("Test account cannot create symlinks")
		}
		t.Fatal(err)
	}
	for _, path := range []string{link, filepath.Join(link, "subfolder")} {
		if root, err := openLocalRoot(path); err == nil {
			root.Close()
			t.Fatalf("accepted a symbolic link in %q", path)
		}
	}
}

func TestDirectoryRecheck(t *testing.T) {
	cfg, _ := fixture(t)
	d := dashboard{cfg: cfg}
	check := func(body string, code int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/manage/settings/check-directory", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		d.checkDirectory(w, r)
		if w.Code != code {
			t.Fatalf("got %d: %s", w.Code, w.Body.String())
		}
	}
	check(`{"ID":"local"}`, 200)
	check(`{"ID":"unknown"}`, 404)
	check(`{"ID":"local","Path":"/etc"}`, 400)
	dst := &cfg.Destinations[0]
	dst.RequireNetworkMount = true
	check(`{"ID":"local"}`, 400)
	dst.RequireNetworkMount = false
	w := httptest.NewRecorder()
	if checkLocalDirectory(w, dst, func() ([]string, error) { return []string{}, nil }) ||
		!strings.Contains(w.Body.String(), "当前可写") {
		t.Fatalf("missing restart warning: %s", w.Body.String())
	}
	if files, err := os.ReadDir(dst.Path); err != nil || len(files) != 0 || d.applying.Load() {
		t.Fatal("probe changed directory or settings", files, err)
	}
}

func TestDirectoryRestartPolicy(t *testing.T) {
	if runtime.GOOS != "linux" {
		return
	}
	const path = "/mnt/huang/media files"
	for _, paths := range [][]string{nil, {"-/mnt/huang"}, {path}, {"/mnt"}} {
		if p := restartProblem(path, paths, nil); p != nil {
			t.Fatal(p)
		}
	}
	for _, paths := range [][]string{{}, {"/mnt/hua"}, {"/mnt/huang/media files/sub"}} {
		p := restartProblem(path, paths, nil)
		if p == nil || len(p.Commands) != 1 || strings.ContainsAny(p.Commands[0], "\r\n") ||
			!strings.Contains(p.Commands[0], `ReadWritePaths="-/mnt/huang/media files"`) ||
			strings.Contains(p.Commands[0], "setfacl") {
			t.Fatal(p)
		}
	}
	if p := restartProblem(path, nil, os.ErrPermission); p == nil || len(p.Commands) != 0 {
		t.Fatal(p)
	}
	if os.Getenv("TDM_TEST_READONLY_DIR") != "" {
		paths, err := serviceWritePaths()
		if err != nil || paths == nil || restartProblem("/tmp/test", paths, err) != nil || restartProblem(path, paths, err) == nil {
			t.Fatal("unexpected live policy", paths, err)
		}
	}
}

func TestMountReadOnlySource(t *testing.T) {
	mounts := "1 2 8:1 / / ro - ext4 /dev/root rw,relatime\n" +
		"2 1 8:2 / /mnt/my\\040disk rw - ext4 /dev/disk rw\n" +
		"3 2 8:3 / /mnt/my\\040disk/backup ro - ext4 /dev/disk ro,relatime\n"
	if writableMount("/mnt/dir", mounts, true) || !writableMount("/mnt/dir", mounts, false) ||
		!writableMount("/mnt/my disk/dir", mounts, true) || writableMount("/mnt/my disk2", mounts, true) ||
		writableMount("/mnt/my disk/backup/photos", mounts, false) || writableMount("/a", "", false) {
		t.Fatal("did not distinguish host, service and filesystem read-only flags")
	}
}

func TestDirectoryAdvice(t *testing.T) {
	path := "/mnt/it's 50% $test"
	for _, tc := range []struct {
		info accessInfo
		err  error
	}{
		{accessInfo{known: true, readOnly: true}, syscall.EROFS},
		{accessInfo{known: true, nfs: true}, syscall.EACCES},
		{accessInfo{}, syscall.EACCES},
		{accessInfo{known: true}, syscall.EPERM},
	} {
		if problem := permissionAdvice(path, false, tc.err, tc.info); len(problem.Commands) != 0 {
			t.Fatalf("unexpected authorization advice: %+v", problem)
		}
	}
	if result := localWriteProblem(path, true, errNetworkMount); len(result.Commands) != 0 {
		t.Fatal(result)
	}
	if runtime.GOOS != "linux" {
		return
	}
	info := accessInfo{known: true, readOnly: true, sandbox: true}
	result := permissionAdvice(path, false, syscall.EROFS, info)
	if len(result.Commands) != 1 || strings.Contains(result.Commands[0], "\n") ||
		!strings.Contains(result.Commands[0], "ReadWritePaths=\"-/mnt/it'\"'\"'s 50%% $test\"") ||
		!strings.HasSuffix(result.Commands[0], "systemctl daemon-reload && systemctl restart tdm") {
		t.Fatal(result)
	}
	for _, bad := range []string{"/mnt/a\nb", "/mnt/../etc", "/", "relative"} {
		if result := permissionAdvice(bad, false, syscall.EROFS, info); len(result.Commands) > 0 {
			t.Fatal(result)
		}
	}
	command := localGrant(path, "999", false)
	for _, line := range []string{result.Commands[0], writableHostPath(path) + command} {
		if out, err := exec.Command("sh", "-n", "-c", line).CombinedOutput(); err != nil {
			t.Fatalf("invalid shell syntax: %v %s", err, out)
		}
	}
	if !strings.Contains(command, "apt-get install -y acl") || !strings.HasSuffix(command, "u:999:rwx -- '/mnt/it'\"'\"'s 50% $test'") {
		t.Fatal(command)
	}
	if dir := os.Getenv("TDM_TEST_READONLY_DIR"); dir != "" {
		err := testLocalDestination(&Destination{Type: "local", Path: dir})
		if !errors.Is(err, syscall.EROFS) || len(localWriteProblem(dir, false, err).Commands) != 1 {
			t.Fatalf("service sandbox not detected: %v %+v", err, directoryAccess(dir))
		}
	}
}
