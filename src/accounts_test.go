package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

func TestAccountRulesAndLinkSelectionsRemainIndependent(t *testing.T) {
	cfg, q := fixture(t)
	ctx := t.Context()
	primary := &account{client: &gotd.Client{}, profile: AccountState{Step: "ready", Label: "primary", ID: 1}}
	other := &account{client: &gotd.Client{}, profile: AccountState{Step: "ready", Label: "second", ID: 2}}
	w := newWorker(cfg, q, primary)
	w.accounts = &telegramAccounts{items: map[string]*account{primaryAccount: primary, "second": other}}
	d := newDashboard(cfg, w, false)
	for owner, title := range []string{"rule for first", "rule for second"} {
		rule := channelMonitor{Owner: int64(owner + 1), Revision: newID(),
			monitorOptions: monitorOptions{Peer: Peer{Kind: "channel", ID: 19, Title: title}, Targets: []string{"local"}}}
		if saved, err := q.putMonitor(ctx, rule, "", false); err != nil || !saved {
			t.Fatal(saved, err)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/manage/monitors?account=second", nil)
	reply := httptest.NewRecorder()
	d.listMonitors(reply, req)
	if reply.Code != http.StatusOK || !strings.Contains(reply.Body.String(), "rule for second") ||
		strings.Contains(reply.Body.String(), "rule for first") {
		t.Fatalf("wrong account's rules: %d %s", reply.Code, reply.Body.String())
	}

	post := strings.NewReader(`{"links":["https://t.me/public_chat/12"],"accounts":["second","primary"],"targets":["local"]}`)
	req = httptest.NewRequest(http.MethodPost, "/manage/link", post)
	req.Header.Set("Content-Type", "application/json")
	reply = httptest.NewRecorder()
	d.enqueueLink(reply, req)
	if reply.Code != http.StatusCreated {
		t.Fatalf("enqueue failed: %d %s", reply.Code, reply.Body.String())
	}
	if err := q.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openQueue(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	saved, err := reopened.linkPreferences(ctx)
	if err != nil || saved == nil || !slices.Equal(saved.Accounts, []string{"second", "primary"}) ||
		!slices.Equal(saved.Targets, []string{"local"}) {
		t.Fatalf("incorrect restored preferences: %+v %v", saved, err)
	}
	if _, err := reopened.next(ctx, []int64{2}, "download"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a shared task was available before all its accounts were ready: %v", err)
	}
	task, err := reopened.next(ctx, []int64{1, 2}, "download")
	if err != nil || task.Owner != 2 || !slices.Equal(task.Accounts, []int64{2, 1}) {
		t.Fatalf("incorrect restored task: %+v %v", task, err)
	}

	if err := saveLinkPreferences(ctx, reopened.db, linkPreferences{}); err != nil {
		t.Fatal(err)
	}
	saved, err = reopened.linkPreferences(ctx)
	raw, _ := json.Marshal(saved)
	if err != nil || string(raw) != `{"accounts":[],"targets":[]}` {
		t.Fatalf("cleared selection did not persist: %s %v", raw, err)
	}
}

func TestAllMonitorRulesShowOwnersAfterLogout(t *testing.T) {
	cfg, q := fixture(t)
	ctx := t.Context()
	identityFile := filepath.Join(cfg.StateDir, "telegram.profile.json")
	first := &account{identityPath: identityFile}
	first.rememberIdentity(accountIdentity{ID: 10, Name: "@first_user"})
	reopened, err := newAccount(ctx, cfg, newMonitorUpdates())
	if err != nil {
		t.Fatal(err)
	}
	if view := reopened.view(primaryAccount); view.ID != 0 || view.DisplayName != "@first_user" || view.monitorOwner != 10 {
		t.Fatalf("cached identity changed login state or was lost: %+v", view)
	}
	second := &account{client: &gotd.Client{}, profile: AccountState{Step: "ready", Label: "Second", ID: 20}}
	w := newWorker(cfg, q, reopened)
	w.accounts = &telegramAccounts{items: map[string]*account{primaryAccount: reopened, "second": second}}
	d := newDashboard(cfg, w, false)
	for _, id := range []int64{10, 20} {
		rule := channelMonitor{Owner: id, Revision: newID(),
			monitorOptions: monitorOptions{Peer: Peer{Kind: "channel", ID: 19, Title: "收藏2"}, Targets: []string{"local"}}}
		if saved, err := q.putMonitor(ctx, rule, "", false); err != nil || !saved {
			t.Fatal(saved, err)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/manage/monitors?all=1", nil)
	reply := httptest.NewRecorder()
	d.listMonitors(reply, req)
	var rules []struct{ Account, AccountName, Key string }
	if err := json.Unmarshal(reply.Body.Bytes(), &rules); err != nil {
		t.Fatal(err)
	}
	if reply.Code != http.StatusOK || len(rules) != 2 ||
		rules[0].Account != primaryAccount || rules[0].AccountName != "@first_user" ||
		rules[1].Account != "second" || rules[1].AccountName != "Second" || rules[0].Key != rules[1].Key {
		t.Fatalf("incorrect aggregate rules: %d %s", reply.Code, reply.Body.String())
	}
}

func TestTwoAccountsConcurrentlyReadDistinctPartsOfOneFile(t *testing.T) {
	var firstReads atomic.Int32
	bothReading := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	data := bytes.Repeat([]byte{1}, downloadPartSize)
	data = append(data, bytes.Repeat([]byte{2}, downloadPartSize)...)
	data = append(data, 3, 4, 5)
	reader := func(ref byte) accountFileReader {
		loc := &tg.InputDocumentFileLocation{ID: 10, FileReference: []byte{ref}}
		var calls atomic.Int32
		api := tg.NewClient(gotd.InvokeFunc(func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
			req := in.(*tg.UploadGetFileRequest)
			if req.Location != loc {
				t.Error("file reference was used by the wrong account")
			}
			if calls.Add(1) == 1 {
				if firstReads.Add(1) == 2 {
					close(bothReading)
				}
				select {
				case <-bothReading:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: data[req.Offset:min(int64(len(data)), req.Offset+downloadPartSize)]}
			return nil
		}))
		return accountFileReader{api: api, loc: loc}
	}
	var out bytes.Buffer
	if err := streamAccountParts(ctx, int64(len(data)), []accountFileReader{reader(1), reader(2)}, &out); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, out.Bytes()) {
		t.Fatal("assembled bytes do not match the attachment")
	}
	first := preparedTelegramMedia{Media: Media{Size: int64(len(data))}, location: &tg.InputDocumentFileLocation{ID: 10}}
	second := first
	second.location = &tg.InputDocumentFileLocation{ID: 11}
	if sameAttachment(first, second) {
		t.Fatal("attachments of the same size but different identities matched")
	}
}

func TestAutomaticDownloadContinuesWhenHelperLosesAttachmentAccess(t *testing.T) {
	data := bytes.Repeat([]byte{42}, 2*downloadPartSize+1)
	loc := &tg.InputDocumentFileLocation{ID: 10}
	var calls atomic.Int32
	helper := tg.NewClient(gotd.InvokeFunc(func(context.Context, bin.Encoder, bin.Decoder) error {
		calls.Add(1)
		return tgerr.New(400, "FILE_REFERENCE_EXPIRED")
	}))
	owner := tg.NewClient(gotd.InvokeFunc(func(_ context.Context, input bin.Encoder, output bin.Decoder) error {
		req := input.(*tg.UploadGetFileRequest)
		output.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: data[req.Offset:min(req.Offset+downloadPartSize, int64(len(data)))]}
		return nil
	}))
	var out bytes.Buffer
	err := streamAccountParts(t.Context(), int64(len(data)), []accountFileReader{
		{api: helper, loc: loc, optional: true}, {api: owner, loc: loc},
	}, &out)
	if err != nil || calls.Load() != 1 || !bytes.Equal(data, out.Bytes()) {
		t.Fatalf("expected owner to finish the file after one helper access error: %d calls, %d bytes, %v",
			calls.Load(), out.Len(), err)
	}
}
