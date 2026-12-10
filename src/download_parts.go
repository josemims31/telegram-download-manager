package main

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/gotd/td/pool"
	"github.com/gotd/td/proto/codec"
	"github.com/gotd/td/rpc"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

const downloadPartSize = 512 * 1024
const maxDownloadConnections = 2
const slowDownloadPartAfter = 3 * time.Second
const maxDownloadPartRetries = 7

type downloadRamp struct {
	threads, limit int
	disconnects    int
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

func (r *downloadRamp) disconnected() {
	r.disconnects++
	if r.disconnects == 2 && r.limit > 1 {
		r.limit = (r.limit + 1) / 2
		r.threads = min(r.threads, r.limit)
		r.disconnects = 0
	}
}

func isDownloadProtocolError(err error) bool {
	var flood floodError
	var transportError *codec.ProtocolErr
	_, rpcError := tgerr.As(err)
	return rpcError || errors.As(err, &flood) || errors.As(err, &transportError)
}

func isDownloadDisconnect(err error) bool {
	var networkError net.Error
	return errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, rpc.ErrEngineClosed) || errors.Is(err, pool.ErrConnDead) ||
		errors.Is(err, net.ErrClosed) || errors.As(err, &networkError)
}

type downloadInterrupted struct {
	offset int64
	err    error
}

func (e *downloadInterrupted) Error() string { return e.err.Error() }
func (e *downloadInterrupted) Unwrap() error { return e.err }

func streamDownloadParts(ctx context.Context, api *tg.Client, loc tg.InputFileLocationClass, size, offset int64, threads int, out io.Writer, now func() time.Time, slowAfter time.Duration) error {
	if size <= offset {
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
		data           []byte
		started        time.Time
		cancel, retry  context.CancelFunc
		failures       int
		hedged         bool
		lastDisconnect error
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
	nextRequest, nextWrite := offset/downloadPartSize, offset/downloadPartSize
	var inFlight, samples int
	var typical time.Duration
	var lastRetry time.Time
	var reconnectAfter time.Time
	var retryInFlight bool

	start := func(index int64, retry bool) {
		op, stop := context.WithCancel(ctx)
		p := &parts[index%window]
		began := time.Now()
		if retry {
			p.retry = stop
			p.hedged = true
			retryInFlight, lastRetry = true, began
		} else {
			p.cancel, p.started, p.hedged = stop, began, false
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
		if !time.Now().Before(reconnectAfter) {
			// Prefer missing parts over new reads. The pool can reuse a
			// surviving connection, and the write cursor stays on the gap.
			for index := nextWrite; index < nextRequest && inFlight < ramp.threads; index++ {
				p := &parts[index%window]
				if p.data == nil && p.cancel == nil && p.retry == nil {
					start(index, false)
				}
			}
			for inFlight < ramp.threads && nextRequest < total && nextRequest-nextWrite < window {
				start(nextRequest, false)
				nextRequest++
			}
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-check.C:
			if nextWrite == total || inFlight >= ramp.threads || retryInFlight || samples < 2 ||
				len(results) != 0 || time.Now().Before(reconnectAfter) {
				continue
			}
			head := &parts[nextWrite%window]
			if head.cancel != nil && !head.hedged && time.Since(head.started) >= max(slowAfter, 3*typical) &&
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
			// An explicit Telegram error still applies if a redundant
			// request returned it after another connection won the race.
			if result.err != nil && isDownloadProtocolError(result.err) {
				return result.err
			}
			if result.index < nextWrite {
				continue
			}
			p := &parts[result.index%window]
			if result.retry {
				p.retry = nil
			} else {
				p.cancel = nil
			}
			if p.data != nil {
				continue
			}
			if result.err != nil {
				if err := ctx.Err(); err != nil {
					return err
				}
				if !isDownloadDisconnect(result.err) {
					if !result.retry {
						return result.err
					}
					if p.failures > maxDownloadPartRetries {
						return &downloadInterrupted{offset: nextWrite * downloadPartSize, err: p.lastDisconnect}
					}
					continue
				}
				p.failures++
				p.lastDisconnect = result.err
				if p.failures > maxDownloadPartRetries && p.cancel == nil && p.retry == nil {
					return &downloadInterrupted{offset: nextWrite * downloadPartSize, err: result.err}
				}
				ramp.disconnected()
				retryAt := time.Now().Add(250 * time.Millisecond << min(p.failures-1, 5))
				if retryAt.After(reconnectAfter) {
					reconnectAfter = retryAt
				}
				continue
			}
			p.data = result.data
			if p.cancel != nil {
				p.cancel()
			}
			if p.retry != nil {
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
