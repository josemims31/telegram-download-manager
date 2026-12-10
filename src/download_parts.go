package main

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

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
	if size <= 0 {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	var requests sync.WaitGroup
	defer func() {
		cancel()
		requests.Wait()
	}()

	type result struct {
		index int64
		data  []byte
		err   error
	}
	results := make(chan result, threads)
	// Keep a second set of parts in reserve so a slow response does not idle
	// the other connections. The window still bounds memory and read-ahead.
	window := int64(2 * threads)
	parts := make([][]byte, window)
	total := (size-1)/downloadPartSize + 1
	ramp := downloadRamp{threads: 1, limit: threads, started: now()}
	var nextRequest, nextWrite int64
	var inFlight int
	for nextWrite < total {
		if err := ctx.Err(); err != nil {
			return err
		}
		for inFlight < ramp.threads && nextRequest < total && nextRequest-nextWrite < window {
			index := nextRequest
			nextRequest++
			inFlight++
			requests.Go(func() {
				data, err := fetchDownloadPart(ctx, api, loc, size, index*downloadPartSize)
				select {
				case results <- result{index: index, data: data, err: err}:
				case <-ctx.Done():
				}
			})
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case result := <-results:
			inFlight--
			if result.err != nil {
				return result.err
			}
			parts[result.index%window] = result.data
			ramp.observe(now(), int64(len(result.data)))
		}
		for part := parts[nextWrite%window]; part != nil; part = parts[nextWrite%window] {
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
			parts[nextWrite%window] = nil
			nextWrite++
		}
	}
	return nil
}

func fetchDownloadPart(ctx context.Context, api *tg.Client, loc tg.InputFileLocationClass, size, offset int64) ([]byte, error) {
	response, err := api.UploadGetFile(ctx, &tg.UploadGetFileRequest{
		Location: loc, Offset: offset, Limit: downloadPartSize,
	})
	if err != nil {
		return nil, err
	}
	part, ok := response.(*tg.UploadFile)
	if !ok || int64(len(part.Bytes)) != min(int64(downloadPartSize), size-offset) {
		return nil, errors.New("Telegram 返回的文件长度与附件信息不匹配")
	}
	return part.Bytes, nil
}
