package main

import (
	"context"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/proto/codec"
	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"
)

const mediaDCConnectTimeout = 12 * time.Second

type ordinaryDownloadPool struct {
	gate chan struct{}
	conn gotd.CloseInvoker
}

func (c mediaDownloadClient) ordinary(ctx context.Context, dc int) (tg.Invoker, error) {
	if dc == c.config.ThisDC {
		return c.API().Invoker(), nil
	}
	a := c.account
	a.mu.Lock()
	if a.client != c.Client {
		a.mu.Unlock()
		return nil, errLogin
	}
	p := a.ordinaryDownloads[dc]
	if p == nil {
		p = &ordinaryDownloadPool{gate: make(chan struct{}, 1)}
		a.ordinaryDownloads[dc] = p
	}
	a.mu.Unlock()
	return p.get(ctx, func(ctx context.Context) (gotd.CloseInvoker, error) {
		return c.Client.DC(ctx, dc, 1)
	})
}

func (p *ordinaryDownloadPool) get(ctx context.Context, open func(context.Context) (gotd.CloseInvoker, error)) (tg.Invoker, error) {
	select {
	case p.gate <- struct{}{}:
		defer func() { <-p.gate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if p.conn == nil {
		// The SDK ties this pool to the active client. All tasks for this
		// DC use its single ordinary connection until the client exits.
		conn, err := open(ctx)
		if err != nil {
			return nil, err
		}
		p.conn = conn
	}
	return p.conn, nil
}

type downloadDCClient interface {
	Config() tg.Config
	ordinary(context.Context, int) (tg.Invoker, error)
	MediaOnly(context.Context, int, int64) (gotd.CloseInvoker, error)
}

type downloadRoute struct {
	invoker tg.Invoker
	media   *mediaRoute
}

type mediaRoute struct {
	retired     chan struct{}
	disconnects int
}

// A route is borrowed by at most one part request at a time.
func (r *mediaRoute) retireOnDisconnect(ctx context.Context, err error) bool {
	if r == nil || ctx.Err() != nil || !isDownloadDisconnect(err) || isDownloadProtocolError(err) {
		return false
	}
	r.disconnects++
	if r.disconnects < 2 {
		return false
	}
	close(r.retired)
	return true
}

type downloadRoutes struct {
	ctx   context.Context
	slots chan *downloadRoute
}

func (r downloadRoutes) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	var route *downloadRoute
	select {
	case route = <-r.slots:
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		r.slots <- route
		return err
	}
	err := route.invoker.Invoke(ctx, input, output)
	if !route.media.retireOnDisconnect(ctx, err) {
		r.slots <- route
	}
	return err
}

func hasDownloadMedia(client downloadDCClient, dc int) bool {
	return slices.ContainsFunc(client.Config().DCOptions, func(option tg.DCOption) bool {
		return option.ID == dc && option.MediaOnly && !option.CDN
	})
}

func connectDownloadMedia(ctx context.Context, client downloadDCClient, dc int) (gotd.CloseInvoker, bool, error) {
	connect, cancel := context.WithTimeout(ctx, mediaDCConnectTimeout)
	defer cancel()
	session, err := client.MediaOnly(connect, dc, 1)
	return session, errors.Is(connect.Err(), context.DeadlineExceeded), err
}

func unavailableMediaConnection(err error, timedOut bool) bool {
	var protocol *codec.ProtocolErr
	wrongDC := errors.As(err, &protocol) && protocol.Code == codec.CodeWrongDC
	return wrongDC || !isDownloadProtocolError(err) && (timedOut || isDownloadDisconnect(err))
}

func (r downloadRoutes) startMedia(client downloadDCClient, guard gotd.MiddlewareFunc, dc int, stop context.CancelCauseFunc) {
	session, timedOut, err := connectDownloadMedia(r.ctx, client, dc)
	if err != nil {
		// Keep using the main connection while the media path starts up.
		// Only an unavailable connection can be dropped. Preserve Telegram
		// errors, including waits, even if the ordinary path is working.
		if r.ctx.Err() == nil && !unavailableMediaConnection(err, timedOut) {
			stop(err)
		}
		return
	}
	defer session.Close()
	route := &downloadRoute{invoker: guard.Handle(session), media: &mediaRoute{retired: make(chan struct{})}}
	select {
	case r.slots <- route:
	case <-r.ctx.Done():
		return
	}
	select {
	case <-r.ctx.Done():
	case <-route.media.retired:
	}
}

func streamDownloadDC(ctx context.Context, client downloadDCClient, guard gotd.MiddlewareFunc, dc int, loc tg.InputFileLocationClass, size int64, w io.Writer) error {
	hasMedia := hasDownloadMedia(client, dc)
	ordinary, err := client.ordinary(ctx, dc)
	if err != nil {
		// A remote ordinary pool may be unavailable while its dedicated
		// endpoint still works. Keep the same DC and respect RPC errors.
		if !hasMedia || ctx.Err() != nil || isDownloadProtocolError(err) || !isDownloadDisconnect(err) {
			return err
		}
		media, _, err := connectDownloadMedia(ctx, client, dc)
		if err != nil {
			return err
		}
		defer media.Close()
		return streamSingleDownload(ctx, tg.NewClient(guard.Handle(media)), loc, size, w)
	}
	ordinary = guard.Handle(ordinary)
	if size <= downloadPartSize || !hasMedia {
		return streamSingleDownload(ctx, tg.NewClient(ordinary), loc, size, w)
	}

	transfer, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	routes := downloadRoutes{ctx: transfer, slots: make(chan *downloadRoute, maxDownloadConnections)}
	routes.slots <- &downloadRoute{invoker: ordinary}
	go routes.startMedia(client, guard, dc, stop)
	err = streamDownloadParts(transfer, tg.NewClient(routes), loc, size, maxDownloadConnections, w, time.Now, slowDownloadPartAfter)
	if cause := context.Cause(transfer); cause != nil {
		return cause
	}
	return err
}

func streamSingleDownload(ctx context.Context, api *tg.Client, loc tg.InputFileLocationClass, size int64, w io.Writer) error {
	if size <= 0 {
		_, err := downloader.NewDownloader().WithAllowCDN(false).Download(api, loc).Stream(ctx, w)
		return err
	}
	return streamDownloadParts(ctx, api, loc, size, 1, w, time.Now, slowDownloadPartAfter)
}
