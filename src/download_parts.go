package main

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/gotd/td/tdsync"
	"github.com/gotd/td/tg"
)

const downloadPartSize = 512 * 1024

type downloadRamp struct {
	threads, limit int
	started        time.Time
	bytes          int64
	rate           float64
}

func (r *downloadRamp) observe(now time.Time, n int64) {
	r.bytes += n
	elapsed := now.Sub(r.started)
	if elapsed < time.Second {
		return
	}
	rate := float64(r.bytes) / elapsed.Seconds()
	switch {
	case rate < r.rate*0.75:
		r.threads = max(1, r.threads/2)
	case rate > 0:
		r.threads = min(r.limit, r.threads*2)
	}
	r.bytes, r.rate, r.started = 0, rate, now
}

func streamDownloadParts(ctx context.Context, api *tg.Client, loc tg.InputFileLocationClass, size int64, threads int, out io.Writer, now func() time.Time) error {
	ramp := downloadRamp{threads: 1, limit: threads, started: now()}
	for offset := int64(0); offset < size; {
		startOffset := offset
		batch := min(ramp.threads, int((size-offset-1)/downloadPartSize+1))
		parts := make([][]byte, batch)
		requests := tdsync.NewCancellableGroup(ctx)
		for i := range parts {
			start := offset + int64(i)*downloadPartSize
			requests.Go(func(ctx context.Context) error {
				response, err := api.UploadGetFile(ctx, &tg.UploadGetFileRequest{
					Location: loc, Offset: start, Limit: downloadPartSize,
				})
				if err != nil {
					return err
				}
				part, ok := response.(*tg.UploadFile)
				if !ok || int64(len(part.Bytes)) != min(int64(downloadPartSize), size-start) {
					return errors.New("Telegram 返回的文件长度与附件信息不匹配")
				}
				parts[i] = part.Bytes
				return nil
			})
		}
		err := requests.Wait()
		requests.Cancel()
		if err != nil {
			return err
		}
		for _, part := range parts {
			if err := ctx.Err(); err != nil {
				return err
			}
			n, err := out.Write(part)
			if err != nil {
				return err
			}
			if n != len(part) {
				return io.ErrShortWrite
			}
			offset += int64(n)
		}
		ramp.observe(now(), offset-startOffset)
	}
	return nil
}
