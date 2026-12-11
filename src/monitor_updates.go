package main

import (
	"context"
	"sync"

	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
)

// Push and recovery only schedule checks. The worker commits tasks together
// with the persisted history cursor, regardless of what triggered the check.
type monitorUpdates struct {
	mu    sync.Mutex
	wake  chan struct{}
	peers map[string]int
	all   bool
}

func newMonitorUpdates() *monitorUpdates {
	return &monitorUpdates{wake: make(chan struct{}, 1)}
}

func (u *monitorUpdates) notify(key string, messageID int) {
	u.mu.Lock()
	if key == "" {
		u.all = true
	} else {
		if u.peers == nil {
			u.peers = make(map[string]int)
		}
		old, present := u.peers[key]
		if !present || old != 0 && (messageID == 0 || messageID > old) {
			u.peers[key] = messageID
		}
	}
	u.mu.Unlock()
	select {
	case u.wake <- struct{}{}:
	default:
	}
}

func (u *monitorUpdates) take() (map[string]int, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	peers, all := u.peers, u.all
	u.peers, u.all = nil, false
	return peers, all
}

func (a *account) monitorConnectionState(state gotd.ConnectionState) {
	if state == gotd.ConnectionStateReady {
		a.monitorUpdates.notify("", 0)
	}
}

func (a *account) monitorUpdateHandler() gotd.UpdateHandler {
	dispatcher := tg.NewUpdateDispatcher()
	message := func(raw tg.MessageClass) {
		msg, ok := raw.(*tg.Message)
		if !ok || msg.ID <= 0 {
			return
		}
		if media, _, _ := describeMedia(msg); media.Name == "" {
			return
		}
		var peer Peer
		switch target := msg.PeerID.(type) {
		case *tg.PeerChannel:
			peer = Peer{Kind: "channel", ID: target.ChannelID}
		case *tg.PeerChat:
			peer = Peer{Kind: "chat", ID: target.ChatID}
		case *tg.PeerUser:
			peer = Peer{Kind: "user", ID: target.UserID}
			if target.UserID == a.state().ID {
				peer = Peer{Kind: "self", ID: 1}
			}
		default:
			return
		}
		// Outgoing messages from the account's other clients also qualify.
		a.monitorUpdates.notify(peer.key(), msg.ID)
	}
	dispatcher.OnNewMessage(func(_ context.Context, _ tg.Entities, u *tg.UpdateNewMessage) error {
		message(u.Message)
		return nil
	})
	dispatcher.OnNewChannelMessage(func(_ context.Context, _ tg.Entities, u *tg.UpdateNewChannelMessage) error {
		message(u.Message)
		return nil
	})
	dispatcher.OnChannelTooLong(func(_ context.Context, _ tg.Entities, u *tg.UpdateChannelTooLong) error {
		a.monitorUpdates.notify((Peer{Kind: "channel", ID: u.ChannelID}).key(), 0)
		return nil
	})
	dispatcher.OnChannel(func(_ context.Context, _ tg.Entities, u *tg.UpdateChannel) error {
		a.monitorUpdates.notify((Peer{Kind: "channel", ID: u.ChannelID}).key(), 0)
		return nil
	})
	return gotd.UpdateHandlerFunc(func(ctx context.Context, u tg.UpdatesClass) error {
		if _, ok := u.(*tg.UpdatesTooLong); ok {
			a.monitorUpdates.notify("", 0)
		}
		return dispatcher.Handle(ctx, u)
	})
}
