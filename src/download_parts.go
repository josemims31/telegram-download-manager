package main

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

const downloadPartSize = 512 * 1024
const slowDownloadPartAfter = 3 * time.Second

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

func streamDownloadParts(ctx context.Context, api *tg.Client, loc tg.InputFileLocationClass, size int64, threads int, out io.Writer, now func() time.Time, slowAfter time.Duration) error {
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
		took  time.Duration
		retry bool
	}
	type part struct {
		data          []byte
		started       time.Time
		cancel, retry context.CancelFunc
	}
	results := make(chan result, threads)
	// Keep a second set of parts in reserve so a slow response does not idle
	// the other connections. The window still bounds memory and read-ahead.
	window := int64(2 * threads)
	parts := make([]part, window)
	total := (size-1)/downloadPartSize + 1
	ramp := downloadRamp{threads: 1, limit: threads, started: now()}
	check := time.NewTicker(min(slowAfter/4, 250*time.Millisecond))
	defer check.Stop()
	var nextRequest, nextWrite int64
	var inFlight, samples int
	var typical time.Duration
	var lastRetry time.Time
	var retryInFlight bool

	start := func(index int64, retry bool) {
		op, stop := context.WithCancel(ctx)
		p := &parts[index%window]
		began := time.Now()
		if retry {
			p.retry = stop
			retryInFlight, lastRetry = true, began
		} else {
			p.cancel, p.started = stop, began
		}
		inFlight++
		requests.Go(func() {
			defer stop()
			data, err := fetchDownloadPart(op, api, loc, size, index*downloadPartSize)
			select {
			case results <- result{index: index, data: data, err: err, took: time.Since(began), retry: retry}:
			case <-ctx.Done():
			}
		})
	}

	for nextWrite < total || inFlight > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		for inFlight < ramp.threads && nextRequest < total && nextRequest-nextWrite < window {
			start(nextRequest, false)
			nextRequest++
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-check.C:
			if nextWrite == total || inFlight >= ramp.threads || retryInFlight || samples < 2 || len(results) != 0 {
				continue
			}
			head := &parts[nextWrite%window]
			if head.retry == nil && time.Since(head.started) >= max(slowAfter, 3*typical) &&
				time.Since(lastRetry) >= slowAfter {
				// The first request is still using its connection. The pool
				// takes a different connection for this request within the cap.
				start(nextWrite, true)
			}
			continue
		case result := <-results:
			inFlight--
			if result.retry {
				retryInFlight = false
			}
			p := &parts[result.index%window]
			redundant := result.index < nextWrite || p.data != nil
			if result.err != nil {
				// RPC errors, including account-wide rate limits, still stop
				// the download even if they came from the redundant request.
				var flood floodError
				_, rpcError := tgerr.As(result.err)
				if (result.retry || redundant) && !rpcError && !errors.As(result.err, &flood) {
					continue
				}
				return result.err
			}
			if redundant {
				continue
			}
			p.data = result.data
			if result.retry {
				p.cancel()
			} else if p.retry != nil {
				p.retry()
			}
			if len(result.data) == downloadPartSize {
				if samples == 0 {
					typical = result.took
				} else {
					typical += (result.took - typical) / 4
				}
				samples++
			}
			ramp.observe(now(), int64(len(result.data)))
		}
		for nextWrite < total {
			p := &parts[nextWrite%window]
			if p.data == nil {
				break
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			n, err := out.Write(p.data)
			if err != nil {
				return err
			}
			if n != len(p.data) {
				return io.ErrShortWrite
			}
			*p = part{}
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
