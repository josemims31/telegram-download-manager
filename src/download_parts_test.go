package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/proto/codec"
	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

func TestParallelDownloadWritesOrderedParts(t *testing.T) {
	file := bytes.Repeat([]byte{1}, downloadPartSize)
	file = append(file, bytes.Repeat([]byte{2}, downloadPartSize)...)
	file = append(file, 3, 4, 5)
	loc := &tg.InputDocumentFileLocation{ID: 1}
	secondStarted := make(chan struct{})
	api := tg.NewClient(gotd.InvokeFunc(func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		req := input.(*tg.UploadGetFileRequest)
		if req.Location != loc || req.Limit != downloadPartSize || req.CDNSupported {
			return errors.New("unexpected file request")
		}
		if req.Offset == downloadPartSize {
			select {
			case <-secondStarted:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if req.Offset == 2*downloadPartSize {
			close(secondStarted)
		}
		end := min(int64(len(file)), req.Offset+downloadPartSize)
		output.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: file[req.Offset:end]}
		return nil
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var out bytes.Buffer
	now := time.Time{}
	clock := func() time.Time { now = now.Add(time.Second); return now }
	if err := streamDownloadParts(ctx, api, loc, int64(len(file)), 0, 2, &out, clock, slowDownloadPartAfter); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(file, out.Bytes()) {
		t.Fatal("parts landed out of order")
	}
}

func TestParallelDownloadRejectsShortChunkBeforeWritingBatch(t *testing.T) {
	api := tg.NewClient(gotd.InvokeFunc(func(_ context.Context, _ bin.Encoder, output bin.Decoder) error {
		output.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: []byte{1}}
		return nil
	}))
	var out bytes.Buffer
	if err := streamDownloadParts(context.Background(), api, &tg.InputDocumentFileLocation{ID: 1}, 2*downloadPartSize, 0, 2, &out, time.Now, slowDownloadPartAfter); err == nil || out.Len() != 0 {
		t.Fatal("invalid batch was accepted", err, out.Len())
	}
}

func TestParallelDownloadReusesSlotsWhileWaitingForEarlierPart(t *testing.T) {
	const slowPart = 1
	const releasesSlowPart = 3
	const lastPart = 5
	released := make(chan struct{})
	api := tg.NewClient(gotd.InvokeFunc(func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		part := int(input.(*tg.UploadGetFileRequest).Offset / downloadPartSize)
		switch part {
		case slowPart:
			select {
			case <-released:
			case <-ctx.Done():
				return ctx.Err()
			}
		case releasesSlowPart:
			close(released)
		}
		output.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: bytes.Repeat([]byte{byte(part)}, downloadPartSize)}
		return nil
	}))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var out bytes.Buffer
	now := time.Time{}
	clock := func() time.Time { now = now.Add(time.Second); return now }
	if err := streamDownloadParts(ctx, api, &tg.InputDocumentFileLocation{ID: 1}, (lastPart+1)*downloadPartSize, 0, 2, &out, clock, slowDownloadPartAfter); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= lastPart; i++ {
		part := out.Bytes()[i*downloadPartSize : (i+1)*downloadPartSize]
		if !bytes.Equal(part, bytes.Repeat([]byte{byte(i)}, downloadPartSize)) {
			t.Fatalf("part %d landed out of order", i)
		}
	}
}

func TestParallelDownloadSlowPartHandoff(t *testing.T) {
	for _, tc := range []struct {
		name        string
		threads     int
		retryError  error
		originalWin bool
	}{
		{name: "default limit", threads: 4},
		{name: "maximum limit", threads: 8},
		{name: "original wins", threads: 4, originalWin: true},
		{name: "retry transport failure", threads: 4, retryError: io.ErrUnexpectedEOF, originalWin: true},
		{name: "Telegram rate limit", threads: 8, retryError: tgerr.New(420, "FLOOD_WAIT_19")},
		{name: "Telegram premium rate limit", threads: 4, retryError: tgerr.New(420, "FLOOD_PREMIUM_WAIT_19")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			size := int64(2*tc.threads+3)*downloadPartSize + 3
			loc := &tg.InputDocumentFileLocation{ID: 1}
			retryStarted := make(chan struct{})
			var inFlight, attempts, calls atomic.Int32
			var canceled atomic.Bool
			acct := account{floodPath: filepath.Join(t.TempDir(), "telegram.wait")}
			api := tg.NewClient(acct.guard(gotd.InvokeFunc(func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
				calls.Add(1)
				active := inFlight.Add(1)
				defer inFlight.Add(-1)
				if active > int32(tc.threads) {
					t.Errorf("exceeded connection limit: %d", active)
				}
				req := input.(*tg.UploadGetFileRequest)
				if req.Offset == downloadPartSize {
					switch attempts.Add(1) {
					case 1:
						if tc.originalWin {
							select {
							case <-retryStarted:
							case <-ctx.Done():
								return ctx.Err()
							}
						} else {
							<-ctx.Done()
							canceled.Store(true)
							return ctx.Err()
						}
					case 2:
						if active < 2 || canceled.Load() {
							t.Error("retry did not use a spare connection while the original was active")
						}
						close(retryStarted)
						if tc.retryError != nil {
							return tc.retryError
						}
						if tc.originalWin {
							<-ctx.Done()
							canceled.Store(true)
							return ctx.Err()
						}
					default:
						return errors.New("more than one retry for the same part")
					}
				}
				n := min(int64(downloadPartSize), size-req.Offset)
				output.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: bytes.Repeat([]byte{byte(req.Offset/downloadPartSize + 1)}, int(n))}
				return nil
			})))

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			var out bytes.Buffer
			now := time.Time{}
			clock := func() time.Time { now = now.Add(time.Second); return now }
			err := streamDownloadParts(ctx, api, loc, size, 0, tc.threads, &out, clock, 40*time.Millisecond)
			if attempts.Load() != 2 || inFlight.Load() != 0 {
				t.Fatalf("expected one handoff and cleanup, attempts %d, active %d: %v", attempts.Load(), inFlight.Load(), err)
			}
			if _, limited := tgerr.AsFloodWait(tc.retryError); limited {
				var flood floodError
				if !errors.As(err, &flood) || flood.Until != acct.flood.Load() || !canceled.Load() {
					t.Fatalf("rate limit did not stop and cancel the transfer: %v", err)
				}
				before := calls.Load()
				if _, err := api.UploadGetFile(ctx, &tg.UploadGetFileRequest{Location: loc}); !errors.As(err, &flood) || calls.Load() != before {
					t.Fatalf("sent another request during Telegram's wait: %v", err)
				}
				return
			}
			if err != nil || int64(out.Len()) != size || (tc.retryError == nil && !canceled.Load()) {
				t.Fatalf("incorrect download result: %d bytes, cancellation %v, error %v", out.Len(), canceled.Load(), err)
			}
			for i, value := range out.Bytes() {
				if value != byte(i/downloadPartSize+1) {
					t.Fatalf("wrong byte at offset %d", i)
				}
			}
		})
	}
}

func TestDownloadRampStartsAtOneAndSlowsOnThroughputDrop(t *testing.T) {
	start := time.Now()
	ramp := downloadRamp{threads: 1, limit: 8, started: start}
	ramp.observe(start.Add(500*time.Millisecond), 50)
	if ramp.threads != 1 {
		t.Fatalf("starting rate: %d", ramp.threads)
	}
	for i, step := range []struct {
		bytes   int64
		threads int
	}{
		{50, 2}, {200, 4}, {400, 8}, {500, 8}, {100, 4}, {120, 8},
	} {
		ramp.observe(start.Add(time.Duration(i+1)*time.Second), step.bytes)
		if ramp.threads != step.threads {
			t.Fatalf("after %d seconds: got %d, want %d", i+1, ramp.threads, step.threads)
		}
	}
}

func TestDownloadRampLowersCeilingAfterRepeatedDisconnects(t *testing.T) {
	start := time.Now()
	ramp := downloadRamp{threads: maxDownloadConnections, limit: maxDownloadConnections, started: start}
	for i, want := range []int{2, 1, 1, 1} {
		ramp.disconnected()
		ramp.observe(start.Add(time.Duration(i+1)*time.Second), int64((i+1)*downloadPartSize))
		if ramp.threads != want || ramp.limit != want {
			t.Fatalf("after disconnect %d: got %d/%d, want %d", i+1, ramp.threads, ramp.limit, want)
		}
	}
}

func TestDownloadResumesAtMissingPartAfterConnectionCloses(t *testing.T) {
	const missing = int64(2 * downloadPartSize)
	const size = 6*downloadPartSize + 17
	var calls [7]atomic.Int32
	var failure atomic.Bool
	api := tg.NewClient(gotd.InvokeFunc(func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		offset := input.(*tg.UploadGetFileRequest).Offset
		index := offset / downloadPartSize
		calls[index].Add(1)
		if offset == missing && failure.CompareAndSwap(false, true) {
			if ctx.Err() != nil {
				t.Error("request was canceled before the simulated connection failure")
			}
			return fmt.Errorf("invoke pool: rpcDoRequest: engine forcibly closed: %w", context.Canceled)
		}
		output.(*tg.UploadFileBox).File = &tg.UploadFile{
			Bytes: bytes.Repeat([]byte{byte(index + 1)}, int(min(downloadPartSize, size-offset))),
		}
		return nil
	}))
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	clock := time.Time{}
	now := func() time.Time { clock = clock.Add(time.Second); return clock }
	err := streamDownloadParts(ctx, api, &tg.InputDocumentFileLocation{ID: 1}, size, 0, maxDownloadConnections, &out, now, slowDownloadPartAfter)
	if err != nil || out.Len() != size {
		t.Fatalf("got %d of %d bytes: %v", out.Len(), size, err)
	}
	for index := range calls {
		want := int32(1)
		if index == int(missing/downloadPartSize) {
			want++
		}
		if calls[index].Load() != want {
			t.Fatalf("part %d requested %d times, want %d", index, calls[index].Load(), want)
		}
		begin := index * downloadPartSize
		n := min(downloadPartSize, size-begin)
		if !bytes.Equal(out.Bytes()[begin:begin+n], bytes.Repeat([]byte{byte(index + 1)}, n)) {
			t.Fatalf("corrupt data in part %d", index)
		}
	}
}

func TestDownloadLimitsUseTelegramConfigUpToLocalMaximum(t *testing.T) {
	app := &tg.HelpAppConfig{Config: &tg.JSONObject{Value: []tg.JSONObjectValue{
		{Key: "small_queue_max_active_operations_count", Value: &tg.JSONNumber{Value: 7}},
		{Key: "large_queue_max_active_operations_count", Value: &tg.JSONNumber{Value: 2}},
	}}}
	if limits := readDownloadLimits(app); limits != [2]int{5, 2} {
		t.Fatalf("unexpected limits: %v", limits)
	}
	if fallback := readDownloadLimits(nil); fallback != [2]int{1, 1} {
		t.Fatalf("unexpected fallback: %v", fallback)
	}
}

type recordedDownloadDC struct {
	options  []tg.DCOption
	methods  []string
	dc       int
	threads  int64
	mediaErr error
	wait     bool
	media    gotd.CloseInvoker
	regular  gotd.CloseInvoker
}

func (d *recordedDownloadDC) Config() tg.Config {
	return tg.Config{ThisDC: 1, DCOptions: d.options}
}

func (d *recordedDownloadDC) DC(_ context.Context, dc int, threads int64) (gotd.CloseInvoker, error) {
	d.methods = append(d.methods, "regular")
	d.dc, d.threads = dc, threads
	return d.regular, nil
}

func (d *recordedDownloadDC) MediaOnly(ctx context.Context, dc int, threads int64) (gotd.CloseInvoker, error) {
	d.methods = append(d.methods, "media")
	d.dc, d.threads = dc, threads
	if d.wait {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return d.media, d.mediaErr
}

type downloadDCFixture struct {
	gotd.InvokeFunc
	closed bool
}

func (c *downloadDCFixture) Close() error {
	c.closed = true
	return nil
}

func TestDedicatedDownloadResumesOnOrdinaryAddressWithoutRepeatingPrefix(t *testing.T) {
	const size = downloadPartSize + 11
	first := bytes.Repeat([]byte{1}, downloadPartSize)
	last := bytes.Repeat([]byte{2}, size-downloadPartSize)
	media := &downloadDCFixture{InvokeFunc: func(_ context.Context, input bin.Encoder, result bin.Decoder) error {
		if input.(*tg.UploadGetFileRequest).Offset == 0 {
			result.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: first}
			return nil
		}
		return io.ErrUnexpectedEOF
	}}
	ordinary := &downloadDCFixture{InvokeFunc: func(_ context.Context, input bin.Encoder, result bin.Decoder) error {
		if got := input.(*tg.UploadGetFileRequest).Offset; got != downloadPartSize || !media.closed {
			return fmt.Errorf("fallback requested offset %d with media closed = %v", got, media.closed)
		}
		result.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: last}
		return nil
	}}
	client := &recordedDownloadDC{
		options: []tg.DCOption{{ID: 5, MediaOnly: true}},
		media:   media, regular: ordinary,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	var out bytes.Buffer
	guard := gotd.MiddlewareFunc(func(next tg.Invoker) gotd.InvokeFunc { return next.Invoke })
	err := streamDownloadDC(ctx, client, guard, 5, &tg.InputDocumentFileLocation{ID: 1}, size, &out)
	if err != nil || !ordinary.closed || client.dc != 5 || client.threads != 1 ||
		!slices.Equal(client.methods, []string{"media", "regular"}) || !bytes.Equal(out.Bytes(), append(first, last...)) {
		t.Fatalf("fallback methods %v, DC %d, threads %d, bytes %d: %v", client.methods, client.dc, client.threads, out.Len(), err)
	}
}

func TestOpenDownloadDCChoosesEndpointForFileDC(t *testing.T) {
	options := []tg.DCOption{
		{ID: 1, MediaOnly: true},
		{ID: 3},
		{ID: 5},
		{ID: 5, MediaOnly: true},
		{ID: 6, MediaOnly: true, CDN: true},
	}
	flood := floodError{Until: 123456}
	rpcFlood := tgerr.New(420, "FLOOD_PREMIUM_WAIT_19")
	authError := tgerr.New(401, "AUTH_KEY_UNREGISTERED")
	transportFlood := &codec.ProtocolErr{Code: codec.CodeTransportFlood}
	for _, tc := range []struct {
		name     string
		dc       int
		mediaErr error
		wait     bool
		want     []string
		wantErr  error
	}{
		{name: "uses media for the file DC", dc: 5, want: []string{"media"}},
		{name: "uses regular for the same DC without media", dc: 3, want: []string{"regular"}},
		{name: "CDN is not a media endpoint", dc: 6, want: []string{"regular"}},
		{name: "falls back when media setup stalls", dc: 5, wait: true, want: []string{"media", "regular"}},
		{name: "falls back when the media connection closes", dc: 5, mediaErr: io.ErrUnexpectedEOF, want: []string{"media", "regular"}},
		{name: "does not fall back during a rate limit", dc: 5, mediaErr: flood, want: []string{"media"}, wantErr: flood},
		{name: "does not fall back on a Telegram RPC rate limit", dc: 5, mediaErr: rpcFlood, want: []string{"media"}, wantErr: rpcFlood},
		{name: "does not fall back on a transport rate limit", dc: 5, mediaErr: transportFlood, want: []string{"media"}, wantErr: transportFlood},
		{name: "reports an authorization error", dc: 5, mediaErr: authError, want: []string{"media"}, wantErr: authError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &recordedDownloadDC{options: options, mediaErr: tc.mediaErr, wait: tc.wait}
			_, dedicated, err := openDownloadDC(context.Background(), client, tc.dc, maxDownloadConnections, 20*time.Millisecond)
			if !errors.Is(err, tc.wantErr) || !slices.Equal(client.methods, tc.want) ||
				client.dc != tc.dc || client.threads != maxDownloadConnections ||
				dedicated != (tc.wantErr == nil && slices.Equal(tc.want, []string{"media"})) {
				t.Fatalf("unexpected dial result: methods %v, DC %d, threads %d, error %v",
					client.methods, client.dc, client.threads, err)
			}
		})
	}
}

func TestOpenDownloadDCDoesNotFallBackAfterTaskCancellation(t *testing.T) {
	client := &recordedDownloadDC{options: []tg.DCOption{{ID: 5, MediaOnly: true}}, wait: true}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, _, err := openDownloadDC(ctx, client, 5, maxDownloadConnections, time.Second)
	if !errors.Is(err, context.DeadlineExceeded) || !slices.Equal(client.methods, []string{"media"}) {
		t.Fatalf("canceled download retried the connection: %v, %v", client.methods, err)
	}
}
