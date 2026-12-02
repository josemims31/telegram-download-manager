package main

import (
	"context"
	"errors"
	"io"

	"github.com/gotd/td/tdsync"
	"github.com/gotd/td/tg"
)

const downloadPartSize = 512 * 1024

func streamDownloadParts(ctx context.Context, api *tg.Client, loc tg.InputFileLocationClass, size int64, threads int, out io.Writer) error {
	for offset := int64(0); offset < size; {
		batch := min(threads, int((size-offset-1)/downloadPartSize+1))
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
	}
	return nil
}
