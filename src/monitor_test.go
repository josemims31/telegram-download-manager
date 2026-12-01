package main

import (
	"context"
	"slices"
	"testing"

	"github.com/gotd/td/bin"
	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
)

type monitorFixture struct {
	demoSource
	pages   map[int]HistoryPage
	deleted []int
}

func (s *monitorFixture) history(_ context.Context, task Task, _ int) (HistoryPage, error) {
	if page, ok := s.pages[task.Cursor]; ok && task.MinID == 100 {
		return page, nil
	}
	return HistoryPage{Done: true}, nil
}

func (s *monitorFixture) deleteChannelMessage(_ context.Context, _ int64, _ Peer, id int) error {
	s.deleted = append(s.deleted, id)
	return nil
}

func TestChannelMonitorResumesOnlyNewMessages(t *testing.T) {
	cfg, q := fixture(t)
	ctx := context.Background()
	source := &monitorFixture{pages: map[int]HistoryPage{
		0:   {Next: 103, Highest: 104, Found: []Discovered{{Post: 104, Name: "new.mp4", Size: 10}}},
		103: {Next: 101, Highest: 102, Found: []Discovered{{Post: 101, Name: "next.mp4", Size: 20}}},
	}}
	w := newWorker(cfg, q, source)
	rule := channelMonitor{
		monitorOptions: monitorOptions{Peer: Peer{Kind: "channel", ID: 12, Broadcast: true}, Targets: []string{"local"}},
		Owner:          1,
		Revision:       newID(),
		Cursor:         100,
	}
	if saved, err := q.putMonitor(ctx, rule, ""); err != nil || !saved {
		t.Fatal(saved, err)
	}
	if err := w.checkMonitor(ctx, rule); err != nil {
		t.Fatal(err)
	}
	persisted, err := q.monitor(ctx, rule.Owner, rule.Peer.ID)
	if err != nil || persisted.Cursor != 104 || persisted.Offset != 0 {
		t.Fatalf("unexpected saved cursor: %+v, %v", persisted, err)
	}
	if err := w.checkMonitor(ctx, persisted); err != nil {
		t.Fatal(err)
	}
	tasks, err := q.snapshot(ctx)
	if err != nil || len(tasks) != 2 {
		t.Fatalf("unexpected queue size: %d, %v", len(tasks), err)
	}
	for _, task := range tasks {
		if (task.Post != 101 && task.Post != 104) || task.Peer.ID != 12 || task.DeleteRule != "" {
			t.Fatalf("unexpected task: %+v", task)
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
	if saved, err := q.putMonitor(ctx, rule, ""); err != nil || !saved {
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
	if err := a.deleteChannelMessage(context.Background(), 2, peer, 99); err == nil {
		t.Fatal("deletion used another account")
	}
	if err := a.deleteChannelMessage(context.Background(), 1, peer, 99); err != nil || called != 1 {
		t.Fatal(called, err)
	}
}
