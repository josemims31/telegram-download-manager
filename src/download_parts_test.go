package main

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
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
	if err := streamDownloadParts(ctx, api, loc, int64(len(file)), 2, &out, clock); err != nil {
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
	if err := streamDownloadParts(context.Background(), api, &tg.InputDocumentFileLocation{ID: 1}, 2*downloadPartSize, 2, &out, time.Now); err == nil || out.Len() != 0 {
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
	if err := streamDownloadParts(ctx, api, &tg.InputDocumentFileLocation{ID: 1}, (lastPart+1)*downloadPartSize, 2, &out, clock); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= lastPart; i++ {
		part := out.Bytes()[i*downloadPartSize : (i+1)*downloadPartSize]
		if !bytes.Equal(part, bytes.Repeat([]byte{byte(i)}, downloadPartSize)) {
			t.Fatalf("part %d landed out of order", i)
		}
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
