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
		if req.Offset == 0 {
			select {
			case <-secondStarted:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if req.Offset == downloadPartSize {
			close(secondStarted)
		}
		end := min(int64(len(file)), req.Offset+downloadPartSize)
		output.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: file[req.Offset:end]}
		return nil
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := streamDownloadParts(ctx, api, loc, int64(len(file)), 2, &out); err != nil {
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
	if err := streamDownloadParts(context.Background(), api, &tg.InputDocumentFileLocation{ID: 1}, 2*downloadPartSize, 2, &out); err == nil || out.Len() != 0 {
		t.Fatal("invalid batch was accepted", err, out.Len())
	}
}
