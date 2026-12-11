package main

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gotd/td/bin"
	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type monitorFixture struct {
	demoSource
	pages        map[int]HistoryPage
	deleted      []int
	reads        int
	latest       int
	baselinePeer Peer
}

func (s *monitorFixture) history(_ context.Context, task Task, limit int) (HistoryPage, error) {
	s.reads++
	if limit == 1 && task.MinID == 0 {
		if s.baselinePeer.ID != 0 && task.Peer != s.baselinePeer {
			return HistoryPage{}, tgerr.New(400, "CHANNEL_INVALID")
		}
		return HistoryPage{Highest: s.latest}, nil
	}
	if page, ok := s.pages[task.Cursor]; ok && task.MinID == 100 {
		return page, nil
	}
	return HistoryPage{Done: true}, nil
}

func TestMonitorCanSaveAnEmptySelectionAndResumeFromLatestMessage(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"no destinations", `{"Targets":[],"MediaTypes":["video"]}`},
		{"no types", `{"Targets":["local"],"MediaTypes":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, q := fixture(t)
			ctx := context.Background()
			peer := demoChats[0]
			peer.AccessHash = 12345
			source := &monitorFixture{latest: 150, baselinePeer: peer}
			w := newWorker(cfg, q, source)
			d := &dashboard{cfg: cfg, worker: w}
			put := func(body string) {
				t.Helper()
				req := httptest.NewRequest("PUT", "/manage/monitors",
					strings.NewReader(`{"Key":"channel:15220","DeleteAfter":true,`+body[1:]))
				req.Header.Set("Content-Type", "application/json")
				reply := httptest.NewRecorder()
				d.putMonitor(reply, req)
				if reply.Code != 200 {
					t.Fatalf("save returned %d: %s", reply.Code, reply.Body.String())
				}
			}
			old := channelMonitor{monitorOptions: monitorOptions{Peer: peer, Targets: []string{"local"}},
				Owner: 1, Revision: newID(), Cursor: 100}
			if saved, err := q.putMonitor(ctx, old, "", false); err != nil || !saved {
				t.Fatal(saved, err)
			}
			put(tc.body)
			rule, err := q.monitor(ctx, 1, peer)
			if err != nil || rule.enabled() || rule.Revision == old.Revision {
				t.Fatalf("expected disabled rule, got %+v: %v", rule, err)
			}
			if err := w.checkMonitor(ctx, rule); err != nil || source.reads != 0 {
				t.Fatalf("disabled rule requested history: %d reads, %v", source.reads, err)
			}
			put(`{"Targets":["local"],"MediaTypes":["video"]}`)
			rule, err = q.monitor(ctx, 1, peer)
			if err != nil || !rule.enabled() || rule.Cursor != 150 || source.reads != 1 || rule.Peer != peer {
				t.Fatalf("expected re-enabled rule starting at the current message: %+v, %d reads, %v", rule, source.reads, err)
			}
		})
	}
}

func (s *monitorFixture) deleteSourceMessage(_ context.Context, _ int64, _ Peer, id int) error {
	s.deleted = append(s.deleted, id)
	return nil
}

func TestChannelMonitorResumesOnlyNewMessages(t *testing.T) {
	cfg, q := fixture(t)
	ctx := context.Background()
	source := &monitorFixture{pages: map[int]HistoryPage{
		0: {Next: 103, Highest: 105, Found: []Discovered{
			{Post: 105, Name: "new.jpg", Size: 10, MediaType: "image"},
			{Post: 104, Name: "new.mp4", Size: 10, MediaType: "video"},
		}},
		103: {Next: 101, Highest: 102, Found: []Discovered{{Post: 101, Name: "next.mp4", Size: 20}}},
	}}
	w := newWorker(cfg, q, source)
	rule := channelMonitor{
		monitorOptions: monitorOptions{Peer: Peer{Kind: "channel", ID: 12, Broadcast: true}, Targets: []string{"local"}},
		Owner:          1,
		Revision:       newID(),
		Cursor:         100,
	}
	if saved, err := q.putMonitor(ctx, rule, "", false); err != nil || !saved {
		t.Fatal(saved, err)
	}
	if err := w.checkMonitor(ctx, rule); err != nil {
		t.Fatal(err)
	}
	persisted, err := q.monitor(ctx, rule.Owner, rule.Peer)
	if err != nil || persisted.Cursor != 105 || persisted.Offset != 0 {
		t.Fatalf("unexpected saved cursor: %+v, %v", persisted, err)
	}
	if err := w.checkMonitor(ctx, persisted); err != nil {
		t.Fatal(err)
	}
	tasks, err := q.snapshot(ctx)
	if err != nil || len(tasks) != 3 {
		t.Fatalf("unexpected queue size: %d, %v", len(tasks), err)
	}
	for _, task := range tasks {
		if (task.Post != 101 && task.Post != 104 && task.Post != 105) || task.Peer.ID != 12 || task.DeleteRule != "" {
			t.Fatalf("unexpected task: %+v", task)
		}
	}
}

func TestMonitorQueuesOnlySelectedMediaAndAdvancesCursor(t *testing.T) {
	cfg, q := fixture(t)
	ctx := context.Background()
	source := &monitorFixture{pages: map[int]HistoryPage{
		0: {Next: 101, Highest: 102, Found: []Discovered{
			{Post: 102, Name: "new.jpg", Size: 10, MediaType: "image"},
			{Post: 101, Name: "new.mp4", Size: 20, MediaType: "video"},
		}},
	}}
	w := newWorker(cfg, q, source)
	rule := channelMonitor{
		monitorOptions: monitorOptions{Peer: Peer{Kind: "channel", ID: 12}, Targets: []string{"local"},
			MediaTypes: []string{"video"}, DeleteAfter: true},
		Owner: 1, Revision: newID(), Cursor: 100,
	}
	if saved, err := q.putMonitor(ctx, rule, "", false); !saved || err != nil {
		t.Fatal(saved, err)
	}
	if err := w.checkMonitor(ctx, rule); err != nil {
		t.Fatal(err)
	}
	persisted, err := q.monitor(ctx, rule.Owner, rule.Peer)
	if err != nil || persisted.Cursor != 102 {
		t.Fatalf("filtered message did not advance cursor: %+v %v", persisted, err)
	}
	tasks, err := q.snapshot(ctx)
	if err != nil || len(tasks) != 1 || tasks[0].Post != 101 || tasks[0].DeleteRule != rule.Revision ||
		!slices.Equal(tasks[0].MediaTypes, []string{"video"}) {
		t.Fatalf("unexpected tasks: %v %v", tasks, err)
	}
}

func TestDocumentMediaType(t *testing.T) {
	for _, test := range []struct {
		mime, filename, want string
		attr                 tg.DocumentAttributeClass
	}{
		{mime: "image/jpeg", want: "image"},
		{mime: "video/mp4", want: "video"},
		{mime: "application/ogg", attr: &tg.DocumentAttributeAudio{Voice: true}, want: "audio"},
		{mime: "application/octet-stream", filename: "photo.png", want: "image"},
		{mime: "application/pdf", filename: "example.pdf", want: "file"},
	} {
		doc := &tg.Document{MimeType: test.mime}
		if test.attr != nil {
			doc.Attributes = []tg.DocumentAttributeClass{test.attr}
		}
		if got := documentMediaType(doc, test.filename); got != test.want {
			t.Fatalf("type of %q %q = %q, want %q", test.mime, test.filename, got, test.want)
		}
	}
}

func TestChannelMonitorDeletesOnlyCompletedMessage(t *testing.T) {
	cfg, q := fixture(t, Destination{ID: "second", Name: "Second", Type: "local", Path: t.TempDir()})
	ctx := context.Background()
	source := &monitorFixture{}
	w := newWorker(cfg, q, source)
	peer := Peer{Kind: "channel", ID: 12, Broadcast: true}
	rule := channelMonitor{monitorOptions: monitorOptions{Peer: peer, Targets: []string{"local", "second"}, DeleteAfter: true},
		Owner: 1, Revision: newID()}
	if saved, err := q.putMonitor(ctx, rule, "", false); err != nil || !saved {
		t.Fatal(saved, err)
	}
	for _, entry := range []struct {
		post       int
		rule       string
		everywhere bool
	}{
		{post: 40, rule: rule.Revision},
		{post: 41, rule: newID(), everywhere: true},
		{post: 42, rule: rule.Revision, everywhere: true},
	} {
		task, err := w.prepareTask(Task{Kind: "download", Peer: peer, Post: entry.post, Targets: rule.Targets, DeleteRule: entry.rule}, rule.Owner)
		if err != nil {
			t.Fatal(err)
		}
		task.State = "done"
		task.Completed = map[string]string{"local": "media.mp4"}
		if entry.everywhere {
			task.Completed["second"] = "media.mp4"
		}
		if err := q.add(ctx, task); err != nil {
			t.Fatal(err)
		}
		w.cleanSourceMessage(ctx, rule.Owner)
	}
	w.cleanSourceMessage(ctx, rule.Owner)
	if !slices.Equal(source.deleted, []int{42}) {
		t.Fatalf("unexpected deletions: %v", source.deleted)
	}
}

func TestChannelDeleteRequestContainsOneMessageID(t *testing.T) {
	called := 0
	invoke := gotd.MiddlewareFunc(func(tg.Invoker) gotd.InvokeFunc {
		return func(_ context.Context, input bin.Encoder, _ bin.Decoder) error {
			req, ok := input.(*tg.ChannelsDeleteMessagesRequest)
			if !ok || !slices.Equal(req.ID, []int{99}) {
				t.Fatalf("unexpected delete request: %#v", input)
			}
			channel := req.Channel.(*tg.InputChannel)
			if channel.ChannelID != 12 || channel.AccessHash != 123 {
				t.Fatalf("unexpected channel: %v", channel)
			}
			called++
			return nil
		}
	})
	a := &account{
		client:  gotd.NewClient(1, "fixture", gotd.Options{Middlewares: []gotd.Middleware{invoke}}),
		gate:    make(chan struct{}, 1),
		profile: AccountState{Step: "ready", ID: 1},
	}
	peer := Peer{Kind: "channel", ID: 12, AccessHash: 123, Broadcast: true}
	if err := a.deleteSourceMessage(context.Background(), 2, peer, 99); err == nil {
		t.Fatal("deletion used another account")
	}
	if err := a.deleteSourceMessage(context.Background(), 1, peer, 99); err != nil || called != 1 {
		t.Fatal(called, err)
	}
}

func TestMonitorPeerKeysAndPublicLinks(t *testing.T) {
	_, q := fixture(t)
	ctx := context.Background()
	for _, kind := range []string{"channel", "chat", "user", "self"} {
		rule := channelMonitor{monitorOptions: monitorOptions{Peer: Peer{Kind: kind, ID: 1}, Targets: []string{"local"}},
			Owner: 42, Revision: newID(), Cursor: 7}
		if saved, err := q.putMonitor(ctx, rule, "", false); !saved || err != nil {
			t.Fatal(kind, saved, err)
		}
	}
	rules, err := q.monitors(ctx, 42)
	if err != nil || len(rules) != 4 {
		t.Fatal(rules, err)
	}
	for _, rule := range rules {
		key, ok := monitorPeerKey(rule.Peer.key())
		got, err := q.monitor(ctx, rule.Owner, key)
		if !ok || err != nil || got.Peer != rule.Peer || got.Cursor != 7 {
			t.Fatal(got, ok, err)
		}
	}
	for _, ref := range []string{"@public_name", "t.me/public_name", "https://t.me/public_name/19", "https://t.me/s/public_name"} {
		if got := publicMonitorRef(ref); got != "@public_name" {
			t.Fatalf("%q produced %q", ref, got)
		}
	}
	for _, ref := range []string{"https://t.me/+private", "https://t.me/c/123/4", "https://other.test/public_name"} {
		if got := publicMonitorRef(ref); got != "" {
			t.Fatalf("unexpected public reference %q for %q", got, ref)
		}
	}
}

func TestPrivateDeleteChecksMessagePeer(t *testing.T) {
	var expectedUserID int64 = 20
	calls := 0
	invoke := gotd.MiddlewareFunc(func(tg.Invoker) gotd.InvokeFunc {
		return func(_ context.Context, input bin.Encoder, result bin.Decoder) error {
			switch req := input.(type) {
			case *tg.MessagesGetMessagesRequest:
				result.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{Messages: []tg.MessageClass{
					&tg.Message{ID: 99, PeerID: &tg.PeerUser{UserID: expectedUserID}, Media: &tg.MessageMediaDocument{
						Document: &tg.Document{ID: 1, Size: 10, MimeType: "video/mp4"},
					}},
				}}
			case *tg.MessagesDeleteMessagesRequest:
				if !slices.Equal(req.ID, []int{99}) || req.Revoke {
					t.Fatalf("unexpected private deletion: %v", req)
				}
				calls++
			default:
				t.Fatalf("unexpected request %T", input)
			}
			return nil
		}
	})
	a := &account{
		client:  gotd.NewClient(1, "fixture", gotd.Options{Middlewares: []gotd.Middleware{invoke}}),
		gate:    make(chan struct{}, 1),
		profile: AccountState{Step: "ready", ID: 1},
	}
	ctx := context.Background()
	if err := a.deleteSourceMessage(ctx, 1, Peer{Kind: "self", ID: 1}, 99); err == nil || calls != 0 {
		t.Fatal("a private message was mistaken for Saved Messages", calls, err)
	}
	if err := a.deleteSourceMessage(ctx, 1, Peer{Kind: "user", ID: 20}, 99); err != nil || calls != 1 {
		t.Fatal(calls, err)
	}
}

func TestProtectedChatCanBeTrackedWithoutQueuingAttachments(t *testing.T) {
	invoke := gotd.MiddlewareFunc(func(tg.Invoker) gotd.InvokeFunc {
		return func(_ context.Context, input bin.Encoder, result bin.Decoder) error {
			if _, ok := input.(*tg.MessagesGetHistoryRequest); !ok {
				t.Fatalf("unexpected request %T", input)
			}
			result.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{
				Chats: []tg.ChatClass{&tg.Channel{ID: 20, Noforwards: true}},
				Messages: []tg.MessageClass{&tg.Message{ID: 99, PeerID: &tg.PeerChannel{ChannelID: 20},
					Media: &tg.MessageMediaDocument{Document: &tg.Document{ID: 2, Size: 10, MimeType: "video/mp4"}}}},
			}
			return nil
		}
	})
	a := &account{
		client:  gotd.NewClient(1, "fixture", gotd.Options{Middlewares: []gotd.Middleware{invoke}}),
		gate:    make(chan struct{}, 1),
		profile: AccountState{Step: "ready", ID: 1},
	}
	ctx := context.Background()
	task := Task{Peer: Peer{Kind: "channel", ID: 20}, Owner: 1}
	if _, err := a.history(ctx, task, 1); err != errNoMedia {
		t.Fatal("expected the protected chat error for a manual download", err)
	}
	task.monitorCheck = true
	page, err := a.history(ctx, task, 1)
	if err != nil || !page.Protected || page.Highest != 99 || len(page.Found) != 0 {
		t.Fatal(page, err)
	}
}
