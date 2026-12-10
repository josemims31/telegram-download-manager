package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"golang.org/x/net/webdav"
)

func fixture(t *testing.T, extras ...Destination) (Config, *queue) {
	t.Helper()
	root := t.TempDir()
	cfg := Config{Listen: "127.0.0.1:10007", WebPassword: "long-fixture-password", StateDir: filepath.Join(root, "state"),
		DownloadThreads: defaultDownloadThreads, ConcurrentDownloads: maxConcurrentDownloads}
	cfg.Destinations = append([]Destination{{ID: "local", Name: "本地目录", Type: "local", Path: filepath.Join(root, "downloads")}}, extras...)
	if err := prepareStorage(cfg); err != nil {
		t.Fatal(err)
	}
	q, err := openQueue(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { q.db.Close() })
	return cfg, q
}

func untilTask(t *testing.T, q *queue, id, state string) Task {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		task, err := q.get(context.Background(), id)
		if err == nil && task.State == state {
			return task
		}
		time.Sleep(20 * time.Millisecond)
	}
	task, _ := q.get(context.Background(), id)
	t.Fatalf("wanted state %s, got %s (%s)", state, task.State, task.Error)
	return Task{}
}

func launchWorker(t *testing.T, w *worker) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.loop(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

func TestConfigListenAddress(t *testing.T) {
	for _, test := range []struct {
		name, listen, want string
		demo               bool
	}{
		{name: "default", want: "0.0.0.0:10007"},
		{name: "demo default", demo: true, want: "127.0.0.1:10007"},
		{name: "custom port", listen: "0.0.0.0:12007", want: "0.0.0.0:12007"},
		{name: "explicit loopback", listen: "127.0.0.1:10007", want: "127.0.0.1:10007"},
	} {
		t.Run(test.name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "config.json")
			config := fmt.Sprintf(`{"listen":%q,"webPassword":"long-fixture-password","destinations":[{"id":"local","name":"Downloads","type":"local","path":"./downloads"}]}`, test.listen)
			if err := os.WriteFile(filename, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := loadConfig(filename, test.demo)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Listen != test.want {
				t.Fatalf("listen = %q, want %q", cfg.Listen, test.want)
			}
		})
	}
}

func TestConfigTelegramAPIID(t *testing.T) {
	for _, test := range []struct {
		name, telegram string
		want           int
		invalid        bool
	}{
		{name: "number", telegram: `{"apiID":12345678,"apiHash":"fixture"}`, want: 12345678},
		{name: "quoted number", telegram: `{"apiID":"12345678","apiHash":"fixture"}`, want: 12345678},
		{name: "legacy zero", telegram: `{"apiID":0,"apiHash":""}`},
		{name: "quoted zero", telegram: `{"apiID":"0","apiHash":""}`},
		{name: "invalid text", telegram: `{"apiID":"abc","apiHash":"fixture"}`, invalid: true},
		{name: "overflow", telegram: `{"apiID":"999999999999999999999","apiHash":"fixture"}`, invalid: true},
		{name: "fraction", telegram: `{"apiID":"1.5","apiHash":"fixture"}`, invalid: true},
		{name: "boolean", telegram: `{"apiID":true,"apiHash":"fixture"}`, invalid: true},
		{name: "missing hash", telegram: `{"apiID":"12345678"}`, invalid: true},
		{name: "unknown field", telegram: `{"apiID":"12345678","apiHash":"fixture","unexpected":true}`, invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "config.json")
			config := fmt.Sprintf(`{"webPassword":"long-fixture-password","telegram":%s,"destinations":[{"id":"local","name":"Downloads","type":"local","path":"./downloads"}]}`, test.telegram)
			if err := os.WriteFile(filename, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := loadConfig(filename, false)
			if test.invalid {
				if err == nil {
					t.Fatal("expected configuration error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := int(cfg.Telegram.APIID); got != test.want {
				t.Fatalf("apiID = %d, want %d", got, test.want)
			}
			encoded, err := json.Marshal(cfg.Telegram.APIID)
			if err != nil || string(encoded) != fmt.Sprint(test.want) {
				t.Fatalf("expected numeric API ID in JSON, got %s (%v)", encoded, err)
			}
		})
	}
}

func TestLauncherConfigLeavesNewFieldsToApp(t *testing.T) {
	root := t.TempDir()
	filename := filepath.Join(root, "config.json")
	base := `{"webPassword":"long-fixture-password","stateDir":"custom/state","telegram":{"apiID":"0"},` +
		`"destinations":[{"id":"local","name":"Downloads","type":"local","path":"downloads"}],`
	const publicKey = "dqBBeCTFk4hiH8kUYc/Bgfm609x0JGJmiils4NvmTpA="
	for _, test := range []struct {
		name, tail string
		wantStrict bool
	}{
		{name: "existing config", tail: `"updates":{"publicKey":"` + publicKey + `"}}`, wantStrict: true},
		{name: "new top-level field", tail: `"updates":{"publicKey":"` + publicKey + `"},"futureSetting":true}`},
		{name: "new update field", tail: `"updates":{"publicKey":"` + publicKey + `","futureSetting":true}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(filename, []byte(base+test.tail), 0600); err != nil {
				t.Fatal(err)
			}
			launch, err := loadLauncherConfig(filename)
			if err != nil {
				t.Fatal(err)
			}
			if launch.StateDir != filepath.Join(root, "custom", "state") || launch.Updates.PublicKey != publicKey {
				t.Fatalf("unexpected launcher configuration: %+v", launch)
			}
			app, err := loadConfig(filename, false)
			if test.wantStrict {
				if err != nil || app.StateDir != launch.StateDir || app.Updates.PublicKey != launch.Updates.PublicKey {
					t.Fatalf("application and launcher config disagree: %+v (%v)", app, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), `unknown field "futureSetting"`) {
				t.Fatalf("expected unknown field error from application, got %v", err)
			}
		})
	}
}

func TestTelegramPasswordHint(t *testing.T) {
	for _, test := range []struct {
		name, hint string
		err        error
	}{
		{name: "configured", hint: "Remember the pet name"},
		{name: "unavailable", err: context.DeadlineExceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			invoke := gotd.MiddlewareFunc(func(tg.Invoker) gotd.InvokeFunc {
				return func(_ context.Context, input bin.Encoder, result bin.Decoder) error {
					switch input.(type) {
					case *tg.AuthSignInRequest:
						return tgerr.New(401, "SESSION_PASSWORD_NEEDED")
					case *tg.AccountGetPasswordRequest:
						if test.err != nil {
							return test.err
						}
						result.(*tg.AccountPassword).SetHint(test.hint)
						return nil
					default:
						t.Fatalf("unexpected Telegram request %T", input)
						return nil
					}
				}
			})
			a := &account{
				client:  gotd.NewClient(1, "fixture", gotd.Options{Middlewares: []gotd.Middleware{invoke}}),
				gate:    make(chan struct{}, 1),
				profile: AccountState{Step: "code"},
				expires: time.Now().Add(time.Minute),
			}
			if err := a.login(context.Background(), "code", "12345"); err != nil {
				t.Fatal(err)
			}
			if state := a.state(); state.Step != "password" || state.PasswordHint != test.hint {
				t.Fatalf("unexpected password challenge: %+v", state)
			}
			if err := a.login(context.Background(), "reset", ""); err != nil {
				t.Fatal(err)
			}
			if state := a.state(); state.Step != "" || state.PasswordHint != "" {
				t.Fatalf("challenge was not cleared: %+v", state)
			}
		})
	}
}

func TestDefaultDestinationCannotBeRemoved(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	if err := os.Mkdir(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(configDir, "config.json")
	if err := os.WriteFile(filename, []byte(`{"webPassword":"long-fixture-password","destinations":[
		{"id":"local","name":"Default","type":"local","path":"../data/downloads"},
		{"id":"extra","name":"Extra","type":"local","path":"../extra"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(filename, false)
	if err != nil {
		t.Fatal(err)
	}
	d := dashboard{cfg: cfg}
	list := httptest.NewRecorder()
	d.getSettings(list, httptest.NewRequest("GET", "/manage/settings", nil))
	var settings struct{ Destinations []destinationSetting }
	if err := json.Unmarshal(list.Body.Bytes(), &settings); err != nil {
		t.Fatal(err)
	}
	if len(settings.Destinations) != 2 || !settings.Destinations[0].Protected || settings.Destinations[1].Protected {
		t.Fatalf("unexpected destination protections: %+v", settings.Destinations)
	}
	remove := httptest.NewRequest("PUT", "/manage/settings", strings.NewReader(`{"Destinations":[]}`))
	remove.Header.Set("Content-Type", "application/json")
	reply := httptest.NewRecorder()
	d.putSettings(reply, remove)
	if reply.Code != http.StatusBadRequest || !strings.Contains(reply.Body.String(), "默认保存目录不可移除") {
		t.Fatalf("expected protected destination error: %d %s", reply.Code, reply.Body.String())
	}
}

type migratedDialogSource struct {
	demoSource
	peers []Peer
}

func (s migratedDialogSource) dialogs(context.Context) ([]Peer, error) { return s.peers, nil }

func TestMigratedDialogsStayAvailableForHistory(t *testing.T) {
	source := migratedDialogSource{peers: []Peer{
		{Kind: "chat", ID: 10, Title: "收藏2", migratedTo: 20},
		{Kind: "channel", ID: 20, Title: "收藏2"},
		{Kind: "chat", ID: 11, Title: "收藏2"},
		{Kind: "chat", ID: 12, Title: "Old group", migratedTo: 30},
	}}
	d := dashboard{worker: &worker{source: source}}
	list := func(path string) map[string]bool {
		t.Helper()
		reply := httptest.NewRecorder()
		d.dialogs(reply, httptest.NewRequest("GET", path, nil))
		var rows []struct {
			Key      string
			Migrated bool
		}
		if reply.Code != http.StatusOK {
			t.Fatalf("unexpected status: %d", reply.Code)
		}
		if err := json.Unmarshal(reply.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		got := make(map[string]bool, len(rows))
		for _, row := range rows {
			got[row.Key] = row.Migrated
		}
		return got
	}
	history := list("/manage/dialogs")
	if len(history) != 4 || !history["chat:10"] || history["chat:11"] {
		t.Fatalf("unexpected history picker: %v", history)
	}
	auto := list("/manage/dialogs?picker=monitor")
	if _, found := auto["chat:10"]; found || len(auto) != 3 {
		t.Fatalf("unexpected automatic-download picker: %v", auto)
	}
	if _, found := auto["chat:11"]; !found || !auto["chat:12"] {
		t.Fatalf("same-name or unresolved group disappeared: %v", auto)
	}
}

func TestLinkParsing(t *testing.T) {
	tests := []struct {
		Raw, Ref string
		Post     int
	}{
		{"https://t.me/public_group/123", "@public_group", 123},
		{"https://t.me/c/918/17/55", "channel:918", 55},
		{"tg://privatepost?channel=718&post=80", "channel:718", 80},
		{"https://t.me/s/public_group/53", "@public_group", 53},
	}
	for _, test := range tests {
		ref, post, err := parseLink(test.Raw)
		if err != nil || ref != test.Ref || post != test.Post {
			t.Fatalf("%s => %s %d %v", test.Raw, ref, post, err)
		}
	}
	for _, bad := range []string{"https://example.net/t.me/publicgroup/1", "https://t.me/public_group/123?comment=7", "https://t.me/c/918", "https://t.me/public_group/0"} {
		if _, _, err := parseLink(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestWebDAVRetryPreservesLocalPublication(t *testing.T) {
	ctx := context.Background()
	mount := t.TempDir()
	if err := os.Mkdir(filepath.Join(mount, "telegram"), 0700); err != nil {
		t.Fatal(err)
	}
	handler := &webdav.Handler{FileSystem: webdav.Dir(mount), LockSystem: webdav.NewMemLS()}
	var reject atomic.Bool
	reject.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && reject.Load() {
			w.WriteHeader(507)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	d := Destination{ID: "dav", Name: "WebDAV 夹", Type: "webdav", Path: server.URL + "/telegram/", AllowPlainHTTP: true}
	cfg, q := fixture(t, d)
	source := &countedSource{}
	w := newWorker(cfg, q, source)
	name := "示例资料 77.csv"
	original := filepath.Join(cfg.Destinations[0].Path, name)
	if err := os.WriteFile(original, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := w.add(ctx, Task{Kind: "download", Input: "@test", Post: 77, Targets: []string{"local", "dav"}}); err != nil {
		t.Fatal(err)
	}
	tasks, err := q.snapshot(ctx)
	if err != nil || len(tasks) != 1 {
		t.Fatal(tasks, err)
	}
	id := tasks[0].ID
	launchWorker(t, w)
	task := untilTask(t, q, id, "failed")
	if task.Completed["local"] != "示例资料 77 (2).csv" || task.Completed["dav"] != "" {
		t.Fatalf("unexpected publication %#v", task.Completed)
	}
	stage := cfg.stagingDir()
	w.cleanTemps(ctx)
	if files, err := os.ReadDir(stage); err != nil || len(files) != 1 || task.Staged == nil || files[0].Name() != task.Staged.Name {
		t.Fatalf("complete staged file was not retained: %v %v", files, err)
	}
	reject.Store(false)
	if err := w.manipulate(ctx, id, "retry"); err != nil {
		t.Fatal(err)
	}
	task = untilTask(t, q, id, "done")
	if source.streams.Load() != 1 || task.Staged != nil {
		t.Fatalf("retry downloaded the file again or retained the staging record: %#v", task.Staged)
	}
	if task.Completed["dav"] != name {
		t.Fatalf("missing WebDAV output %#v", task.Completed)
	}
	lfile := filepath.Join(cfg.Destinations[0].Path, task.Completed["local"])
	rfile := filepath.Join(mount, "telegram", task.Completed["dav"])
	for _, local := range []string{lfile, rfile} {
		b, err := os.ReadFile(local)
		if err != nil || !bytes.Equal(b, demoCSV(77)) {
			t.Fatalf("content mismatch for %s %v", local, err)
		}
	}
	if b, err := os.ReadFile(original); err != nil || string(b) != "existing" {
		t.Fatal("existing file was overwritten")
	}
	if err := w.manipulate(ctx, id, "delete"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{lfile, rfile} {
		if _, err := os.Stat(name); err != nil {
			t.Fatal("queue deletion removed file", err)
		}
	}
	for _, name := range []string{stage, filepath.Join(mount, "telegram")} {
		items, err := os.ReadDir(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if tempName.MatchString(item.Name()) {
				t.Fatal("left a partial file", item.Name())
			}
		}
	}
	dav, err := makeDAV(d)
	if err != nil {
		t.Fatal(err)
	}
	results, err := dav.list(ctx, "")
	if err != nil || len(results) != 1 || results[0].Name != task.Completed["dav"] {
		t.Fatalf("dav listing: %+v %v", results, err)
	}
}

type halfwaySource struct {
	demoSource
	open chan struct{}
}

func (s halfwaySource) media(context.Context, int64, Peer, int) (Media, error) {
	return Media{Name: "unfinished.txt", Size: 100, Stream: func(ctx context.Context, w io.Writer) error {
		if _, err := io.WriteString(w, "temporary"); err != nil {
			return err
		}
		close(s.open)
		<-ctx.Done()
		return ctx.Err()
	}}, nil
}

func TestCancelActiveCleansTemporaryFiles(t *testing.T) {
	cfg, q := fixture(t)
	ready := make(chan struct{})
	w := newWorker(cfg, q, halfwaySource{open: ready})
	ctx := context.Background()
	if err := w.add(ctx, Task{Kind: "download", Input: "@test", Post: 12, Targets: []string{"local"}}); err != nil {
		t.Fatal(err)
	}
	tasks, _ := q.snapshot(ctx)
	id := tasks[0].ID
	launchWorker(t, w)
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not start")
	}
	if err := w.manipulate(ctx, id, "cancel"); err != nil {
		t.Fatal(err)
	}
	untilTask(t, q, id, "canceled")
	files, err := os.ReadDir(cfg.Destinations[0].Path)
	if err != nil || len(files) != 0 {
		t.Fatalf("unexpected file left: %v %v", files, err)
	}
	items, err := q.temps(ctx)
	if err != nil || len(items) != 0 {
		t.Fatalf("unexpected journal state: %v %v", items, err)
	}
}

func TestHistoryCheckpointsAndDedup(t *testing.T) {
	cfg, q := fixture(t)
	ctx := context.Background()
	w := newWorker(cfg, q, demoSource{})
	p := demoChats[0]
	if err := w.add(ctx, Task{Kind: "history", Peer: p, Targets: []string{"local"}, Limit: 5}); err != nil {
		t.Fatal(err)
	}
	tasks, _ := q.snapshot(ctx)
	original := tasks[0].ID
	launchWorker(t, w)
	result := untilTask(t, q, original, "done")
	if result.Scanned != 5 || result.Found != 2 {
		t.Fatalf("unexpected progress: %+v", result)
	}
	pos, err := q.position(ctx, scopeOf(1, p, []string{"local"}))
	if err != nil || pos.Newest != 417 || pos.Oldest != 413 {
		t.Fatalf("position %+v %v", pos, err)
	}
	if err := w.add(ctx, Task{Kind: "history", Peer: p, Targets: []string{"local"}, Limit: 5}); err != nil {
		t.Fatal(err)
	}
	tasks, _ = q.snapshot(ctx)
	for _, t2 := range tasks {
		if t2.Kind == "history" && t2.ID != original {
			if result := untilTask(t, q, t2.ID, "done"); result.Found != 0 {
				t.Fatal("history dedup failed", result)
			}
			return
		}
	}
	t.Fatal("second history job not found")
}

func TestDownloadRoutesSecurity(t *testing.T) {
	cfg, q := fixture(t)
	w := newWorker(cfg, q, demoSource{})
	d := newDashboard(cfg, w, &updater{cfg: cfg}, false)
	req := func(method, route, origin, token, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, route, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("X-CSRF-Token", token)
		r.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		out := httptest.NewRecorder()
		d.routes().ServeHTTP(out, r)
		return out
	}
	const origin = "http://example.com"
	if got := req("GET", "/manage/queue", "", "", "", nil); got.Code != 401 {
		t.Fatal(got.Code)
	}
	if got := req("POST", "/login", "http://elsewhere.test", "", "{}", nil); got.Code != 403 {
		t.Fatal(got.Code)
	}
	raw, _ := json.Marshal(map[string]string{"password": cfg.WebPassword})
	login := req("POST", "/login", origin, "", string(raw), nil)
	if login.Code != 200 || len(login.Result().Cookies()) != 1 {
		t.Fatal(login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("session cookie flags")
	}
	if got := req("POST", "/manage/queue", origin, "", "{}", cookie); got.Code != 403 {
		t.Fatal(got.Code)
	}
	if got := req("POST", "/manage/update/install", origin, "", "{}", cookie); got.Code != 403 {
		t.Fatal(got.Code)
	}
	if got := req("GET", "/manage/download?target=local&path=../queue.sqlite", "", "", "", cookie); got.Code != 400 {
		t.Fatal(got.Code)
	}
}

func TestSignedUpdateMetadata(t *testing.T) {
	var cfg Config
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := updateManifest{Version: "v1.22.1", OS: runtime.GOOS, Arch: runtime.GOARCH, SHA256: strings.Repeat("a", 64), Size: 5}
	cfg.Updates.PublicKey = base64.StdEncoding.EncodeToString(pub)
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	record := signedUpdate{Manifest: raw, Signature: ed25519.Sign(key, raw)}
	if verified, err := verifyManifest(cfg, record); err != nil || verified != m {
		t.Fatal(verified, err)
	}
	record.Manifest = bytes.Replace(raw, []byte("v1.22.1"), []byte("v4.22.1"), 1)
	if _, err := verifyManifest(cfg, record); err == nil {
		t.Fatal("tampered manifest accepted")
	}
	if newer("v2.1.0", "v12.0.0") || !newer("v1.40.0", "v1.9.0") {
		t.Fatal("numeric tags are not ordered")
	}
}

type updateRoundTrip func(*http.Request) (*http.Response, error)

func (rt updateRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return rt(r) }

func TestUpdateCheckReportsAvailableVersion(t *testing.T) {
	var cfg Config
	cfg.Updates.Repository = "fixture/updates"
	original := githubHTTP
	t.Cleanup(func() { githubHTTP = original })
	githubHTTP = &http.Client{Transport: updateRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != "https://api.github.com/repos/fixture/updates/releases/latest" || req.Header.Get("Authorization") != "" {
			t.Fatal("expected an anonymous request for the latest release")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"tag_name":"v1.8.0"}`))}, nil
	})}
	u := &updater{cfg: cfg}
	if err := u.check(context.Background(), false, ""); err != nil {
		t.Fatal(err)
	}
	if got := u.status(); !got.Available || got.Staged || got.Latest != "v1.8.0" {
		t.Fatal(got)
	}
}

func TestGitHubStageVerifiesBinary(t *testing.T) {
	var cfg Config
	cfg.StateDir = t.TempDir()
	cfg.Updates.Repository = "fixture/updates"
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Updates.PublicKey = base64.StdEncoding.EncodeToString(pub)
	contents := []byte("fixture signed binary contents")
	sum := sha256.Sum256(contents)
	m := updateManifest{Version: "v1.8.0", OS: runtime.GOOS, Arch: runtime.GOARCH, SHA256: fmt.Sprintf("%x", sum), Size: int64(len(contents))}
	raw, _ := json.Marshal(m)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, raw))
	original := githubHTTP
	t.Cleanup(func() { githubHTTP = original })
	githubHTTP = &http.Client{Transport: updateRoundTrip(func(req *http.Request) (*http.Response, error) {
		var body []byte
		switch {
		case strings.HasSuffix(req.URL.Path, ".json"):
			body = raw
		case strings.HasSuffix(req.URL.Path, ".sig"):
			body = []byte(sig)
		default:
			body = contents
		}
		if req.URL.Host != "github.com" {
			return nil, errors.New("unexpected host")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
	})}
	u := &updater{cfg: cfg}
	if err := u.stage(context.Background(), m.Version); err != nil {
		t.Fatal(err)
	}
	filename, installed, err := installedRelease(cfg, "pending")
	if err != nil || installed != m {
		t.Fatal(installed, err)
	}
	tampered := bytes.Clone(contents)
	tampered[0] ^= 1
	if err := os.WriteFile(filename, tampered, 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := installedRelease(cfg, "pending"); err == nil {
		t.Fatal("modified binary accepted")
	}
}

func TestSMBDirectNoLocalStage(t *testing.T) {
	share := os.Getenv("TDM_TEST_SMB")
	if share == "" {
		t.Skip("requires an isolated SMB directory")
	}
	d := Destination{ID: "nas", Name: "测试 NAS", Type: "smb", Path: share, Username: "tgdl-fixture", Password: "test-only"}
	cfg, q := fixture(t, d)
	ctx := context.Background()
	w := newWorker(cfg, q, demoSource{})
	if err := w.add(ctx, Task{Kind: "download", Input: "@test", Post: 37, Targets: []string{"nas"}}); err != nil {
		t.Fatal(err)
	}
	tasks, _ := q.snapshot(ctx)
	launchWorker(t, w)
	task := untilTask(t, q, tasks[0].ID, "done")
	if len(task.Completed) != 1 {
		t.Fatal(task.Completed)
	}
	for _, name := range []string{cfg.Destinations[0].Path, cfg.stagingDir()} {
		files, err := os.ReadDir(name)
		if err != nil || len(files) != 0 {
			t.Fatalf("SMB was not direct: %v %v", files, err)
		}
	}
	v, err := openVolume(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	name := task.Completed["nas"]
	f, _, err := v.open(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	f.Close()
	if err != nil || !bytes.Equal(data, demoCSV(37)) {
		t.Fatal("SMB object differs", err)
	}
	if err := w.manipulate(ctx, task.ID, "delete"); err != nil {
		t.Fatal(err)
	}
	if have, err := v.exists(ctx, name); err != nil || !have {
		t.Fatal("queue deletion affected SMB", err)
	}
	if err := v.remove(ctx, name); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestOneTaskWritesLocalSMBAndWebDAV(t *testing.T) {
	share := os.Getenv("TDM_TEST_SMB")
	if share == "" {
		t.Skip("requires an isolated SMB directory")
	}
	davRoot := t.TempDir()
	server := httptest.NewServer(&webdav.Handler{FileSystem: webdav.Dir(davRoot), LockSystem: webdav.NewMemLS()})
	defer server.Close()
	smb := Destination{ID: "nas", Name: "测试 NAS", Type: "smb", Path: share, Username: "tgdl-fixture", Password: "test-only", StageBeforeSaving: true}
	dav := Destination{ID: "dav", Name: "WebDAV", Type: "webdav", Path: server.URL, AllowPlainHTTP: true}
	cfg, q := fixture(t, smb, dav)
	ctx := context.Background()
	src := &countedSource{}
	w := newWorker(cfg, q, src)
	if err := w.add(ctx, Task{Kind: "download", Input: "@test", Post: 57, Targets: []string{"local", "nas", "dav"}}); err != nil {
		t.Fatal(err)
	}
	rows, _ := q.snapshot(ctx)
	launchWorker(t, w)
	result := untilTask(t, q, rows[0].ID, "done")
	if len(result.Completed) != 3 || src.streams.Load() != 1 {
		t.Fatal("expected one Telegram stream and three completed writes", result.Completed, src.streams.Load())
	}
	for _, target := range cfg.Destinations {
		v, err := openVolume(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		f, _, err := v.open(ctx, result.Completed[target.ID])
		if err != nil {
			v.Close()
			t.Fatal(err)
		}
		data, err := io.ReadAll(f)
		f.Close()
		if err != nil || !bytes.Equal(data, demoCSV(57)) {
			v.Close()
			t.Fatal(target.ID, "contents differ", err)
		}
		if err := v.remove(ctx, result.Completed[target.ID]); err != nil {
			v.Close()
			t.Fatal(err)
		}
		v.Close()
	}
	if files, err := os.ReadDir(cfg.stagingDir()); err != nil || len(files) != 0 {
		t.Fatal("webdav staging not cleared", files, err)
	}
}

type countedSource struct {
	demoSource
	streams atomic.Int64
}

func (s *countedSource) media(ctx context.Context, owner int64, peer Peer, post int) (Media, error) {
	media, err := s.demoSource.media(ctx, owner, peer, post)
	if err != nil {
		return media, err
	}
	stream := media.Stream
	media.Stream = func(ctx context.Context, w io.Writer) error { s.streams.Add(1); return stream(ctx, w) }
	return media, nil
}

type simultaneousSource struct {
	demoSource
	started chan int
	release chan struct{}
}

func (s simultaneousSource) media(_ context.Context, _ int64, _ Peer, post int) (Media, error) {
	return Media{Name: "same.bin", Size: int64(post), Stream: func(ctx context.Context, out io.Writer) error {
		if _, err := out.Write(bytes.Repeat([]byte{byte(post)}, post)); err != nil {
			return err
		}
		s.started <- post
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.release:
			return nil
		}
	}}, nil
}

func TestConcurrentDownloadsKeepProgressActionsAndFilesSeparate(t *testing.T) {
	ctx := context.Background()
	cfg, q := fixture(t)
	source := simultaneousSource{started: make(chan int, 6), release: make(chan struct{})}
	w := newWorker(cfg, q, source)
	for post := 1; post <= 6; post++ {
		if err := w.add(ctx, Task{Kind: "download", Peer: demoChats[0], Post: post, Targets: []string{"local"}}); err != nil {
			t.Fatal(err)
		}
	}
	launchWorker(t, w)
	waitForStream := func() int {
		t.Helper()
		select {
		case post := <-source.started:
			return post
		case <-time.After(5 * time.Second):
			t.Fatal("download did not start")
			return 0
		}
	}
	paused := waitForStream()
	for range 4 {
		waitForStream()
	}
	tasks, err := q.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	running, waiting := 0, 0
	byID := map[string]Task{}
	for _, task := range tasks {
		byID[task.ID] = task
		switch task.State {
		case "running":
			running++
		case "waiting":
			waiting++
		}
	}
	if running != 5 || waiting != 1 {
		t.Fatalf("queue states: %d running, %d waiting", running, waiting)
	}
	resp := httptest.NewRecorder()
	(&dashboard{worker: w}).queue(resp, httptest.NewRequest(http.MethodGet, "/", nil))
	var views []taskView
	if err := json.Unmarshal(resp.Body.Bytes(), &views); err != nil {
		t.Fatal(err)
	}
	for _, view := range views {
		if view.State == "running" && view.Received != int64(byID[view.ID].Post) {
			t.Fatalf("wrong per-file progress: %+v", view)
		}
	}

	dir := cfg.Destinations[0].Path
	orphan := ".tdm-" + newID() + ".part"
	if err := os.WriteFile(filepath.Join(dir, orphan), []byte("orphan"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := q.track(ctx, "local@"+location(cfg.Destinations[0]), orphan); err != nil {
		t.Fatal(err)
	}
	w.cleanTemps(ctx)
	pending, err := filepath.Glob(filepath.Join(dir, ".tdm-*.part"))
	if err != nil || len(pending) != 5 {
		t.Fatalf("temporary files after cleanup: %v (%v)", pending, err)
	}
	if _, err := os.Stat(filepath.Join(dir, orphan)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("orphan temporary file was not cleaned", err)
	}

	for _, task := range tasks {
		if task.Post == paused {
			if err := w.manipulate(ctx, task.ID, "pause"); err != nil {
				t.Fatal(err)
			}
			untilTask(t, q, task.ID, "paused")
			break
		}
	}
	if post := waitForStream(); post == paused {
		t.Fatal("paused download restarted")
	}
	close(source.release)
	filenames := map[string]bool{}
	for _, task := range tasks {
		if task.Post == paused {
			continue
		}
		done := untilTask(t, q, task.ID, "done")
		filename := done.Completed["local"]
		if filenames[filename] {
			t.Fatalf("two tasks published to %s", filename)
		}
		filenames[filename] = true
		content, err := os.ReadFile(filepath.Join(dir, filename))
		if err != nil || !bytes.Equal(content, bytes.Repeat([]byte{byte(task.Post)}, task.Post)) {
			t.Fatalf("unexpected final file %s: %v (%v)", filename, content, err)
		}
	}
	pending, err = filepath.Glob(filepath.Join(dir, ".tdm-*.part"))
	if err != nil || len(pending) != 0 {
		t.Fatalf("temporary files after all tasks stopped: %v (%v)", pending, err)
	}
}

func TestStagingIsPerDestinationAndPreservesNames(t *testing.T) {
	ctx := context.Background()
	staged := Destination{ID: "second", Name: "Staged", Type: "local", Path: t.TempDir(), StageBeforeSaving: true}
	cfg, q := fixture(t, staged)
	original := filepath.Join(staged.Path, "same.bin")
	if err := os.WriteFile(original, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	source := simultaneousSource{started: make(chan int, 1), release: make(chan struct{})}
	w := newWorker(cfg, q, source)
	if err := w.add(ctx, Task{Kind: "download", Peer: demoChats[0], Post: 12, Targets: []string{"local", "second"}}); err != nil {
		t.Fatal(err)
	}
	tasks, err := q.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	launchWorker(t, w)
	select {
	case <-source.started:
	case <-time.After(5 * time.Second):
		t.Fatal("download did not start")
	}
	w.cleanTemps(ctx)
	for dir, expected := range map[string]int{cfg.stagingDir(): 1, cfg.Destinations[0].Path: 1, staged.Path: 0} {
		parts, err := filepath.Glob(filepath.Join(dir, ".tdm-*.part"))
		if err != nil || len(parts) != expected {
			t.Fatalf("%s: got %v (%v), expected %d temporary files", dir, parts, err, expected)
		}
	}
	close(source.release)
	task := untilTask(t, q, tasks[0].ID, "done")
	if task.Completed["second"] != "same (2).bin" || task.Completed["local"] != "same.bin" {
		t.Fatalf("wrong publication names: %v", task.Completed)
	}
	for _, d := range cfg.Destinations {
		name := filepath.Join(d.Path, task.Completed[d.ID])
		got, err := os.ReadFile(name)
		if err != nil || !bytes.Equal(got, bytes.Repeat([]byte{12}, 12)) {
			t.Fatalf("invalid file %s: %v %v", name, got, err)
		}
	}
	if got, err := os.ReadFile(original); err != nil || string(got) != "existing" {
		t.Fatalf("original file changed: %v %v", got, err)
	}
	if files, err := os.ReadDir(cfg.stagingDir()); err != nil || len(files) != 0 {
		t.Fatalf("staging not clean %v %v", files, err)
	}
}

func TestMissingNetworkMountDoesNotWriteToLocalDirectory(t *testing.T) {
	d := Destination{Type: "local", Path: t.TempDir(), RequireNetworkMount: true}
	if v, err := openVolume(context.Background(), d); err == nil {
		v.Close()
		t.Fatal("ordinary local directory accepted as a network mount")
	}
}
