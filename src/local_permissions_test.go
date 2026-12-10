package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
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
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "setfacl") {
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

func TestReadOnlyLocalDestinationSuggestsServiceOverride(t *testing.T) {
	result := localWriteProblem("/mnt/it's 50%", false, syscall.EROFS)
	wantError := "/mnt/it's 50%对本软件是只读的"
	if runtime.GOOS == "linux" {
		wantError += "，请在ssh执行以下命令授权"
		if result.Hint != "" || len(result.Commands) != 1 ||
			!strings.Contains(result.Commands[0], `echo '[Service]' && printf '%s\n' 'ReadWritePaths="-/mnt/it'"'"'s 50%%"'`) ||
			!strings.HasSuffix(result.Commands[0], ">> /etc/systemd/system/tdm.service.d/override.conf && systemctl daemon-reload && systemctl restart tdm") {
			t.Fatalf("unexpected systemd guidance: %+v", result)
		}
		fixture := os.Getenv("TDM_TEST_READONLY_DIR")
		if fixture != "" {
			err := testLocalDestination(&Destination{Type: "local", Path: fixture})
			if !errors.Is(err, syscall.EROFS) {
				t.Fatalf("read-only systemd path returned %v", err)
			}
		}
	}
	if result.Error != wantError || result.Path != "" {
		t.Fatal(result)
	}
}

func TestLocalPermissionCommandQuotesPath(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux ACL command")
	}
	p := localWriteProblem("/opt/it's $test", false, os.ErrPermission)
	if len(p.Commands) != 1 || !strings.HasSuffix(p.Commands[0], `-- '/opt/it'"'"'s $test'`) {
		t.Fatalf("unquoted path: %v", p.Commands)
	}
}

func TestNFSWriteProblem(t *testing.T) {
	problem := nfsWriteProblem(directoryProblem{Path: "/mnt/o13"}, "65534")
	if !strings.HasSuffix(problem.Detail, " / GID 65534") || len(problem.Commands) != 1 ||
		!strings.Contains(problem.Commands[0], `test "$tdm_gid" = 65534`) ||
		!strings.Contains(problem.Commands[0], `"SupplementaryGroups=$tdm_gid"`) {
		t.Fatalf("missing local NFS group guidance: %+v", problem)
	}
	if problem := nfsWriteProblem(directoryProblem{Path: "/mnt/o13"}, ""); len(problem.Commands) != 0 {
		t.Fatalf("suggested a group without write access: %+v", problem)
	}
	if path := os.Getenv("TDM_TEST_NFS_PATH"); path != "" {
		if problem := localWriteProblem(path, false, os.ErrPermission); problem.Error != "下载服务无法写入这个 NFS 目录" {
			t.Fatalf("failed to detect the NFS mount: %+v", problem)
		}
	}
}
