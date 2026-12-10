package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/bin"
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
	if err := streamDownloadParts(ctx, api, loc, int64(len(file)), 2, &out, clock, slowDownloadPartAfter); err != nil {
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
	if err := streamDownloadParts(context.Background(), api, &tg.InputDocumentFileLocation{ID: 1}, 2*downloadPartSize, 2, &out, time.Now, slowDownloadPartAfter); err == nil || out.Len() != 0 {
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
	if err := streamDownloadParts(ctx, api, &tg.InputDocumentFileLocation{ID: 1}, (lastPart+1)*downloadPartSize, 2, &out, clock, slowDownloadPartAfter); err != nil {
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
			err := streamDownloadParts(ctx, api, loc, size, tc.threads, &out, clock, 40*time.Millisecond)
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
	options []tg.DCOption
	method  string
	dc      int
	threads int64
	calls   int
	err     error
}

func (d *recordedDownloadDC) Config() tg.Config {
	return tg.Config{ThisDC: 1, DCOptions: d.options}
}

func (d *recordedDownloadDC) DC(_ context.Context, dc int, threads int64) (gotd.CloseInvoker, error) {
	d.method, d.dc, d.threads = "regular", dc, threads
	d.calls++
	return nil, d.err
}

func (d *recordedDownloadDC) MediaOnly(_ context.Context, dc int, threads int64) (gotd.CloseInvoker, error) {
	d.method, d.dc, d.threads = "media", dc, threads
	d.calls++
	return nil, d.err
}

func TestOpenDownloadDCChoosesEndpointForFileDC(t *testing.T) {
	options := []tg.DCOption{
		{ID: 1, MediaOnly: true},
		{ID: 3},
		{ID: 5},
		{ID: 5, MediaOnly: true},
		{ID: 6, MediaOnly: true, CDN: true},
	}
	for _, tc := range []struct {
		name string
		dc   int
		want string
		err  error
	}{
		{name: "uses media for the file DC", dc: 5, want: "media"},
		{name: "uses regular for the same DC without media", dc: 3, want: "regular"},
		{name: "CDN is not a media endpoint", dc: 6, want: "regular"},
		{name: "does not fall back during a rate limit", dc: 5, want: "media", err: floodError{Until: 123456}},
		{name: "reports failure on a listed media endpoint", dc: 5, want: "media", err: io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &recordedDownloadDC{options: options, err: tc.err}
			_, err := openDownloadDC(context.Background(), client, tc.dc, defaultDownloadThreads)
			if !errors.Is(err, tc.err) || client.calls != 1 || client.method != tc.want ||
				client.dc != tc.dc || client.threads != 4 {
				t.Fatalf("unexpected dial result: method %s, DC %d, threads %d, calls %d, error %v",
					client.method, client.dc, client.threads, client.calls, err)
			}
		})
	}
}
