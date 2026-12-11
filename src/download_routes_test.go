package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/proto/codec"
	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type downloadRouteFixture struct {
	regular    tg.Invoker
	regularErr error
	media      func(context.Context, int, int64) (gotd.CloseInvoker, error)
	options    []tg.DCOption
}

func (f downloadRouteFixture) Config() tg.Config { return tg.Config{DCOptions: f.options} }
func (f downloadRouteFixture) ordinary(context.Context, int) (tg.Invoker, error) {
	return f.regular, f.regularErr
}
func (f downloadRouteFixture) MediaOnly(ctx context.Context, dc int, max int64) (gotd.CloseInvoker, error) {
	return f.media(ctx, dc, max)
}

type routeConnection struct {
	gotd.InvokeFunc
	closed chan struct{}
}

func (c *routeConnection) Close() error {
	close(c.closed)
	return nil
}

func routeTestGuard(next tg.Invoker) gotd.InvokeFunc { return next.Invoke }

func TestDownloadUsesOneConnectionPerRoute(t *testing.T) {
	const size = 3*downloadPartSize + 7
	want := bytes.Repeat([]byte("b"), size)
	var active [2]atomic.Int32
	var calls [2]atomic.Int32
	var overlapped atomic.Bool
	invoke := func(route int) gotd.InvokeFunc {
		return func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
			if active[route].Add(1) != 1 {
				t.Error("a route received two simultaneous part requests")
			}
			defer active[route].Add(-1)
			delay := 40 * time.Millisecond
			if calls[route].Add(1) == 1 && route == 0 {
				delay = 1050 * time.Millisecond
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
			if active[1-route].Load() > 0 {
				overlapped.Store(true)
			}
			offset := in.(*tg.UploadGetFileRequest).Offset
			out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: want[offset:min(size, offset+downloadPartSize)]}
			return nil
		}
	}
	media := &routeConnection{InvokeFunc: invoke(1), closed: make(chan struct{})}
	client := downloadRouteFixture{
		regular: invoke(0), options: []tg.DCOption{{ID: 5, MediaOnly: true}},
		media: func(_ context.Context, dc int, max int64) (gotd.CloseInvoker, error) {
			if dc != 5 || max != 1 {
				t.Errorf("media pool opened for DC %d with limit %d", dc, max)
			}
			return media, nil
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	var out bytes.Buffer
	err := streamDownloadDC(ctx, client, routeTestGuard, 5, &tg.InputDocumentFileLocation{ID: 1}, size, &out)
	if err != nil || !bytes.Equal(out.Bytes(), want) || !overlapped.Load() {
		t.Fatalf("routes did not complete the file in parallel: %d and %d requests, %v", calls[0].Load(), calls[1].Load(), err)
	}
	select {
	case <-media.closed:
	case <-ctx.Done():
		t.Fatal("media connection did not close")
	}
}

func TestDownloadContinuesWhileMediaCannotConnect(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "network failure", err: io.ErrUnexpectedEOF},
		{name: "wrong DC handshake", err: &codec.ProtocolErr{Code: codec.CodeWrongDC}},
		{name: "connection stalls"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const size = 2*downloadPartSize + 5
			opened, closed := make(chan struct{}), make(chan struct{})
			var active atomic.Int32
			client := downloadRouteFixture{
				options: []tg.DCOption{{ID: 1, MediaOnly: true}},
				regular: gotd.InvokeFunc(func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
					if active.Add(1) != 1 {
						t.Error("fallback opened a second ordinary route")
					}
					defer active.Add(-1)
					select {
					case <-opened:
					case <-ctx.Done():
						return ctx.Err()
					}
					offset := in.(*tg.UploadGetFileRequest).Offset
					out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: make([]byte, min(downloadPartSize, size-offset))}
					return nil
				}),
				media: func(ctx context.Context, _ int, _ int64) (gotd.CloseInvoker, error) {
					close(opened)
					defer close(closed)
					if tc.err != nil {
						return nil, tc.err
					}
					<-ctx.Done()
					return nil, ctx.Err()
				},
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			var out bytes.Buffer
			if err := streamDownloadDC(ctx, client, routeTestGuard, 1, &tg.InputDocumentFileLocation{ID: 1}, size, &out); err != nil || out.Len() != size {
				t.Fatalf("ordinary route did not finish: %d bytes, %v", out.Len(), err)
			}
			select {
			case <-closed:
			case <-ctx.Done():
				t.Fatal("media setup did not stop")
			}
		})
	}
}

func TestDownloadStopsOrdinaryRouteOnExplicitMediaError(t *testing.T) {
	for _, want := range []error{
		floodError{Until: 123456},
		tgerr.New(420, "FLOOD_PREMIUM_WAIT_19"),
		&codec.ProtocolErr{Code: codec.CodeTransportFlood},
		tgerr.New(401, "AUTH_KEY_UNREGISTERED"),
	} {
		client := downloadRouteFixture{
			options: []tg.DCOption{{ID: 1, MediaOnly: true}},
			regular: gotd.InvokeFunc(func(ctx context.Context, _ bin.Encoder, _ bin.Decoder) error {
				<-ctx.Done()
				return ctx.Err()
			}),
			media: func(context.Context, int, int64) (gotd.CloseInvoker, error) { return nil, want },
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := streamDownloadDC(ctx, client, routeTestGuard, 1, &tg.InputDocumentFileLocation{ID: 1}, 2*downloadPartSize, io.Discard)
		cancel()
		if !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
}

func TestDownloadCanStillUseMediaWhenOrdinarySetupFails(t *testing.T) {
	const size = 19
	media := &routeConnection{
		closed: make(chan struct{}),
		InvokeFunc: func(_ context.Context, _ bin.Encoder, out bin.Decoder) error {
			out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: make([]byte, size)}
			return nil
		},
	}
	client := downloadRouteFixture{
		regularErr: io.ErrUnexpectedEOF,
		options:    []tg.DCOption{{ID: 5, MediaOnly: true}},
		media: func(_ context.Context, dc int, max int64) (gotd.CloseInvoker, error) {
			if dc != 5 || max != 1 {
				t.Fatalf("unexpected media connection: DC %d, limit %d", dc, max)
			}
			return media, nil
		},
	}
	var out bytes.Buffer
	if err := streamDownloadDC(context.Background(), client, routeTestGuard, 5, &tg.InputDocumentFileLocation{ID: 1}, size, &out); err != nil || out.Len() != size {
		t.Fatalf("could not use the dedicated endpoint: %d bytes, %v", out.Len(), err)
	}
}

func TestDownloadRetiresDisconnectedMediaRoute(t *testing.T) {
	const size = 7*downloadPartSize + 11
	var failures atomic.Int32
	returnedMedia := make(chan struct{})
	media := &routeConnection{
		closed: make(chan struct{}),
		InvokeFunc: func(context.Context, bin.Encoder, bin.Decoder) error {
			failures.Add(1)
			return io.ErrUnexpectedEOF
		},
	}
	client := downloadRouteFixture{
		options: []tg.DCOption{{ID: 1, MediaOnly: true}},
		regular: gotd.InvokeFunc(func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
			select {
			case <-returnedMedia:
			case <-ctx.Done():
				return ctx.Err()
			}
			offset := in.(*tg.UploadGetFileRequest).Offset
			n := min(downloadPartSize, size-offset)
			out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: bytes.Repeat([]byte{byte(offset / downloadPartSize)}, int(n))}
			return nil
		}),
		media: func(context.Context, int, int64) (gotd.CloseInvoker, error) {
			close(returnedMedia)
			return media, nil
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	var out bytes.Buffer
	err := streamDownloadDC(ctx, client, routeTestGuard, 1, &tg.InputDocumentFileLocation{ID: 1}, size, &out)
	if err != nil || out.Len() != size || failures.Load() != 2 {
		t.Fatalf("did not continue after two media disconnects: %d failures, %d bytes, %v", failures.Load(), out.Len(), err)
	}
	for index, v := range out.Bytes() {
		if v != byte(index/downloadPartSize) {
			t.Fatalf("wrong file contents at offset %d", index)
		}
	}
}

func TestConcurrentTasksShareOrdinaryPool(t *testing.T) {
	p := ordinaryDownloadPool{gate: make(chan struct{}, 1)}
	want := &routeConnection{}
	var opens atomic.Int32
	var tasks sync.WaitGroup
	for range 5 {
		tasks.Go(func() {
			got, err := p.get(context.Background(), func(context.Context) (gotd.CloseInvoker, error) {
				opens.Add(1)
				return want, nil
			})
			if err != nil || got != want {
				t.Errorf("wrong shared connection: %v, %v", got, err)
			}
		})
	}
	tasks.Wait()
	if opens.Load() != 1 {
		t.Fatalf("opened %d ordinary pools", opens.Load())
	}
}

func TestSharedDownloadUsesTwoRoutesPerAccount(t *testing.T) {
	const accounts = 3
	const size = 20*downloadPartSize + 7
	want := make([]byte, size)
	for i := range want {
		want[i] = byte(i / downloadPartSize)
	}
	var started, simultaneous atomic.Int32
	var reached sync.Once
	warm, full := make(chan struct{}), make(chan struct{})
	readers := make([]accountFileReader, 0, accounts)
	var connections []*routeConnection
	for i := range accounts {
		location := &tg.InputDocumentFileLocation{ID: 1, FileReference: []byte{byte(i)}}
		newInvoker := func() gotd.InvokeFunc {
			var inFlight atomic.Int32
			return func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
				if inFlight.Add(1) != 1 {
					t.Error("a connection received two simultaneous part requests")
				}
				defer inFlight.Add(-1)
				req := in.(*tg.UploadGetFileRequest)
				if req.Location != location {
					t.Error("a connection used another account's file reference")
				}
				call := started.Add(1)
				if call <= accounts {
					if call == 1 {
						time.AfterFunc(1100*time.Millisecond, func() { close(warm) })
					}
					select {
					case <-warm:
					case <-ctx.Done():
						return ctx.Err()
					}
				} else {
					if simultaneous.Add(1) == 2*accounts {
						reached.Do(func() { close(full) })
					}
					defer simultaneous.Add(-1)
					select {
					case <-full:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: want[req.Offset:min(size, req.Offset+downloadPartSize)]}
				return nil
			}
		}
		media := &routeConnection{InvokeFunc: newInvoker(), closed: make(chan struct{})}
		connections = append(connections, media)
		client := downloadRouteFixture{media: func(_ context.Context, dc int, connections int64) (gotd.CloseInvoker, error) {
			if dc != 5 || connections != 1 {
				t.Errorf("dedicated route opened for DC %d with %d connections", dc, connections)
			}
			return media, nil
		}}
		readers = append(readers, accountFileReader{api: tg.NewClient(newInvoker()), loc: location,
			media: &accountMediaConnection{client, routeTestGuard, 5}})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := streamAccountParts(ctx, size, readers, &out); err != nil || !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("six connections did not assemble the file: %d bytes, %v", out.Len(), err)
	}
	for _, media := range connections {
		select {
		case <-media.closed:
		default:
			t.Fatal("a dedicated connection remained open after the transfer")
		}
	}
}

func TestSharedDownloadFinishesOnOrdinaryConnectionsWhenMediaFails(t *testing.T) {
	const size = 20*downloadPartSize + 7
	want := make([]byte, size)
	for i := range want {
		want[i] = byte(i / downloadPartSize)
	}
	var ordinary [2]atomic.Int32
	var dropped atomic.Int32
	media := &routeConnection{
		closed: make(chan struct{}),
		InvokeFunc: func(context.Context, bin.Encoder, bin.Decoder) error {
			dropped.Add(1)
			return io.ErrUnexpectedEOF
		},
	}
	opening := make(chan struct{})
	stopped := make(chan struct{})
	clients := []downloadRouteFixture{
		{media: func(context.Context, int, int64) (gotd.CloseInvoker, error) { return media, nil }},
		{media: func(ctx context.Context, _ int, _ int64) (gotd.CloseInvoker, error) {
			close(opening)
			defer close(stopped)
			<-ctx.Done()
			return nil, ctx.Err()
		}},
	}
	readers := make([]accountFileReader, 0, len(clients))
	for i, client := range clients {
		api := tg.NewClient(gotd.InvokeFunc(func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
			select {
			case <-opening:
			case <-ctx.Done():
				return ctx.Err()
			}
			ordinary[i].Add(1)
			offset := in.(*tg.UploadGetFileRequest).Offset
			out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: want[offset:min(size, offset+downloadPartSize)]}
			return nil
		}))
		readers = append(readers, accountFileReader{api: api, loc: &tg.InputDocumentFileLocation{ID: 1},
			media: &accountMediaConnection{client, routeTestGuard, 5}})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := streamAccountParts(ctx, size, readers, &out); err != nil || !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("ordinary routes did not assemble the complete file: %d bytes, %v", out.Len(), err)
	}
	if dropped.Load() != 2 || ordinary[0].Load() == 0 || ordinary[1].Load() == 0 {
		t.Fatalf("expected both ordinary routes and retirement after two media disconnects: %d, %d, %d",
			ordinary[0].Load(), ordinary[1].Load(), dropped.Load())
	}
	select {
	case <-media.closed:
	default:
		t.Fatal("the disconnected media connection remained open")
	}
	select {
	case <-stopped:
	default:
		t.Fatal("the stalled media setup remained open")
	}
}

func TestSharedDownloadPreservesTelegramWaitFromMediaRoute(t *testing.T) {
	for _, phase := range []string{"connect", "get part"} {
		t.Run(phase, func(t *testing.T) {
			const size = 6 * downloadPartSize
			want := tgerr.New(420, "FLOOD_PREMIUM_WAIT_19")
			ready := make(chan struct{})
			media := &routeConnection{
				closed: make(chan struct{}),
				InvokeFunc: func(context.Context, bin.Encoder, bin.Decoder) error {
					return want
				},
			}
			client := downloadRouteFixture{media: func(context.Context, int, int64) (gotd.CloseInvoker, error) {
				close(ready)
				if phase == "connect" {
					return nil, want
				}
				return media, nil
			}}
			ordinary := tg.NewClient(gotd.InvokeFunc(func(ctx context.Context, _ bin.Encoder, out bin.Decoder) error {
				select {
				case <-ready:
				case <-ctx.Done():
					return ctx.Err()
				}
				select {
				case <-time.After(10 * time.Millisecond):
					out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: make([]byte, downloadPartSize)}
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}))
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			err := streamAccountParts(ctx, size, []accountFileReader{
				{api: ordinary, loc: &tg.InputDocumentFileLocation{ID: 1}},
				{api: ordinary, loc: &tg.InputDocumentFileLocation{ID: 1}, optional: true,
					media: &accountMediaConnection{client, routeTestGuard, 5}},
			}, io.Discard)
			if !errors.Is(err, want) {
				t.Fatalf("shared download should wait after explicit Telegram error: got %v, want %v", err, want)
			}
		})
	}
}
