package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type monitorHelper struct {
	Owner int64
	Peer  Peer
}

func checkMonitorHelpers(ctx context.Context, owner telegramSource, rule channelMonitor, publicRef string, ids []int64,
	find func(int64) telegramSource) ([]monitorHelper, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if rule.Peer.Kind != "channel" {
		return nil, errors.New("只有频道和超级群组支持协同下载")
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	for i, id := range ids {
		if id <= 0 || id == rule.Owner || i > 0 && id == ids[i-1] {
			return nil, errors.New("请选择不同于监听账号的协作账号")
		}
	}
	helpers := make([]monitorHelper, 0, len(ids))
	for _, id := range ids {
		old := slices.IndexFunc(rule.Helpers, func(h monitorHelper) bool { return h.Owner == id })
		if old >= 0 && rule.Helpers[old].Peer.key() == rule.Peer.key() {
			helpers = append(helpers, rule.Helpers[old])
			continue
		}
		source := find(id)
		if source == nil {
			return nil, errors.New("请选择已登录且在线的 Telegram 账号")
		}
		state := source.state()
		if state.Step != "ready" || state.ID != id {
			return nil, errors.New("请选择已登录且在线的 Telegram 账号")
		}
		peer, err := source.resolve(ctx, cmp.Or(publicRef, rule.Peer.key()))
		if errors.Is(err, errUnknownDialog) && publicRef == "" {
			if a, ok := owner.(*account); ok {
				publicRef, err = a.publicChannelRef(ctx, rule.Owner, rule.Peer)
				if err == nil && publicRef != "" {
					peer, err = source.resolve(ctx, publicRef)
				}
			}
		}
		if err == nil && peer.key() != rule.Peer.key() {
			err = errors.New("请选择可访问的会话")
		}
		if err == nil {
			var page HistoryPage
			page, err = source.history(ctx, Task{Owner: id, Peer: peer, monitorCheck: true}, 1)
			if err == nil && page.Protected {
				err = errors.New(monitorProtected)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("协作账号 %s 无法读取此会话（%w）", state.Label, err)
		}
		helpers = append(helpers, monitorHelper{Owner: id, Peer: peer})
	}
	return helpers, nil
}

func (a *account) publicChannelRef(ctx context.Context, owner int64, p Peer) (string, error) {
	c, release, err := a.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	if state := a.state(); state.Step != "ready" || state.ID != owner {
		return "", errLogin
	}
	result, err := c.API().ChannelsGetChannels(ctx, []tg.InputChannelClass{
		&tg.InputChannel{ChannelID: p.ID, AccessHash: p.AccessHash},
	})
	if err != nil {
		return "", err
	}
	for _, chat := range result.GetChats() {
		if ch, ok := chat.(*tg.Channel); ok && ch.ID == p.ID {
			if userRE.MatchString(ch.Username) {
				return "@" + ch.Username, nil
			}
			for _, name := range ch.Usernames {
				if name.Active && userRE.MatchString(name.Username) {
					return "@" + name.Username, nil
				}
			}
		}
	}
	return "", errUnknownDialog
}

func unavailableMonitorHelper(err error) bool {
	return errors.Is(err, errLogin) || errors.Is(err, errNoMedia) ||
		tgerr.Is(err, "AUTH_KEY_UNREGISTERED", "SESSION_REVOKED", "CHANNEL_PRIVATE", "CHANNEL_INVALID",
			"CHAT_ID_INVALID", "USER_BANNED_IN_CHANNEL", "PEER_ID_INVALID", "MSG_ID_INVALID",
			"FILE_REFERENCE_EXPIRED", "FILE_REFERENCE_INVALID")
}
