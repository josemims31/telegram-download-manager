package main

import (
	"bytes"
	"context"
	"errors"
	"sync"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/crypto"
	"github.com/gotd/td/mtproto"
	"github.com/gotd/td/pool"
	"github.com/gotd/td/session"
	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/transport"
)

type mediaDownloadClient struct {
	*gotd.Client
	account  *account
	lifetime context.Context
	config   tg.Config
}

func (c mediaDownloadClient) Config() tg.Config { return c.config }

func (c mediaDownloadClient) MediaOnly(ctx context.Context, dc int, threads int64) (gotd.CloseInvoker, error) {
	list := dcs.List{Test: c.config.TestMode}
	for _, option := range c.config.DCOptions {
		if option.ID == dc && option.MediaOnly && !option.CDN {
			list.Options = append(list.Options, option)
		}
	}
	resolver := dcs.DefaultResolver()
	dial := func(ctx context.Context) (transport.Conn, error) {
		return resolver.MediaOnly(ctx, dc, list)
	}

	state := pool.Session{DC: dc}
	var exported *tg.AuthExportedAuthorization
	if dc == c.config.ThisDC {
		loader := session.Loader{Storage: c.account.sessionStore}
		data, err := loader.Load(ctx)
		if err != nil {
			return nil, err
		}
		var key crypto.Key
		if data.DC != dc || len(data.AuthKey) != len(key) {
			return nil, errors.New("invalid Telegram session for the account data center")
		}
		copy(key[:], data.AuthKey)
		state.AuthKey = key.WithID()
		if !bytes.Equal(state.AuthKey.ID[:], data.AuthKeyID) {
			return nil, errors.New("invalid Telegram authorization key")
		}
		state.Salt = data.Salt
	} else {
		var err error
		exported, err = c.API().AuthExportAuthorization(ctx, dc)
		if err != nil {
			return nil, err
		}
	}

	shared := &mediaKeySession{session: pool.NewSyncSession(state), ready: make(chan struct{})}
	device := gotd.DeviceConfig{}
	device.SetDefaults()
	connections := pool.NewDC(c.lifetime, dc, func() pool.Conn {
		options, _ := shared.session.Options(mtproto.Options{Handler: shared})
		return newMediaWire(dc, list.Test, dial, options, c.account.apiID, device)
	}, pool.DCOptions{MaxOpenConnections: threads})

	api := tg.NewClient(c.account.guard(connections))
	if exported != nil {
		request := &tg.AuthImportAuthorizationRequest{}
		request.FillFrom(exported)
		if _, err := api.AuthImportAuthorization(ctx, request); err != nil {
			_ = connections.Close()
			return nil, err
		}
		// The first RPC creates a server session. Wait for its key before
		// other pool connections start issuing authorized file requests.
		select {
		case <-shared.ready:
		case <-ctx.Done():
			_ = connections.Close()
			return nil, ctx.Err()
		}
	} else if _, err := api.HelpGetConfig(ctx); err != nil {
		_ = connections.Close()
		return nil, err
	}
	return connections, nil
}

func mediaHandshakeDC(dc int, test bool) int {
	if test {
		dc += 10000
	}
	return -dc
}

type mediaKeySession struct {
	session *pool.SyncSession
	ready   chan struct{}
	once    sync.Once
}

func (s *mediaKeySession) OnMessage(*bin.Buffer) error { return nil }

func (s *mediaKeySession) OnSession(value mtproto.Session) error {
	state := s.session.Load()
	state.AuthKey, state.Salt = value.Key, value.Salt
	s.session.Store(state)
	s.once.Do(func() { close(s.ready) })
	return nil
}

type mediaWire struct {
	*mtproto.Conn
	ready       chan struct{}
	apiID       int
	device      gotd.DeviceConfig
	initialized bool
}

func newMediaWire(dc int, test bool, dial mtproto.Dialer, options mtproto.Options, apiID int, device gotd.DeviceConfig) *mediaWire {
	// Address lookup and authorization still use the positive DC ID.
	options.DC = mediaHandshakeDC(dc, test)
	return &mediaWire{Conn: mtproto.New(dial, options), ready: make(chan struct{}), apiID: apiID, device: device}
}

func (c *mediaWire) Ready() <-chan struct{} { return c.ready }

func (c *mediaWire) Run(ctx context.Context) error {
	return c.Conn.Run(ctx, func(ctx context.Context) error {
		close(c.ready)
		<-ctx.Done()
		return ctx.Err()
	})
}

func (c *mediaWire) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	query := &tg.InvokeWithoutUpdatesRequest{Query: mediaQuery{input}}
	if c.initialized {
		return c.Conn.Invoke(ctx, query, output)
	}
	err := c.Conn.Invoke(ctx, &tg.InvokeWithLayerRequest{Layer: tg.Layer, Query: &tg.InitConnectionRequest{
		APIID: c.apiID, DeviceModel: c.device.DeviceModel, SystemVersion: c.device.SystemVersion,
		AppVersion: c.device.AppVersion, SystemLangCode: c.device.SystemLangCode,
		LangCode: c.device.LangCode, LangPack: c.device.LangPack, Query: query,
	}}, output)
	c.initialized = err == nil
	return err
}

type mediaQuery struct{ bin.Encoder }

func (mediaQuery) Decode(*bin.Buffer) error { return errors.New("outbound-only MTProto query") }
