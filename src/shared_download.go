package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
)

func sameAttachment(a, b preparedTelegramMedia) bool {
	if a.Size != b.Size {
		return false
	}
	switch loc := a.location.(type) {
	case *tg.InputDocumentFileLocation:
		other, ok := b.location.(*tg.InputDocumentFileLocation)
		return ok && loc.ID == other.ID && loc.ThumbSize == other.ThumbSize
	case *tg.InputPhotoFileLocation:
		other, ok := b.location.(*tg.InputPhotoFileLocation)
		return ok && loc.ID == other.ID && loc.ThumbSize == other.ThumbSize
	default:
		return false
	}
}

func (w *worker) sharedMedia(ctx context.Context, task Task) (Media, error) {
	files := make([]preparedTelegramMedia, 0, len(task.Accounts))
	for _, owner := range task.Accounts {
		source, ok := w.sourceForOwner(owner).(*account)
		if !ok {
			return Media{}, errLogin
		}
		peer := task.Peer
		if owner != task.Owner {
			// Access hashes and file references come from this session.
			resolved, err := source.resolve(ctx, task.Input)
			if err != nil {
				return Media{}, fmt.Errorf("账号 %s 无法打开该消息（%w）", source.state().Label, err)
			}
			peer = resolved
		}
		file, err := source.prepareMedia(ctx, owner, peer, task.Post)
		if err != nil {
			return Media{}, fmt.Errorf("账号 %s 无法读取该附件（%w）", source.state().Label, err)
		}
		if len(files) != 0 && !sameAttachment(files[0], file) {
			return Media{}, errors.New("所选账号读取到的附件不同，无法协作下载")
		}
		files = append(files, file)
	}
	return sharedAttachment(files, 0), nil
}

func (w *worker) monitoredMedia(ctx context.Context, source *account, task Task) (Media, error) {
	original, err := source.prepareMedia(ctx, task.Owner, task.Peer, task.Post)
	if err != nil {
		return Media{}, err
	}
	files := []preparedTelegramMedia{original}
	if task.Peer.Kind == "channel" && original.Size > downloadPartSize && acceptsMediaType(task.MediaTypes, original.MediaType) {
		for _, helper := range task.Helpers {
			if helper.Owner == task.Owner || helper.Peer.key() != task.Peer.key() {
				continue
			}
			account, ok := w.sourceForOwner(helper.Owner).(*account)
			if !ok {
				continue
			}
			file, err := account.prepareMedia(ctx, helper.Owner, helper.Peer, task.Post)
			if err != nil {
				if unavailableMonitorHelper(err) || w.sourceForOwner(helper.Owner) == nil {
					continue
				}
				return Media{}, fmt.Errorf("协作账号 %s 无法读取该附件（%w）", account.state().Label, err)
			}
			if sameAttachment(original, file) {
				files = append(files, file)
			}
		}
	}
	return sharedAttachment(files, task.Owner), nil
}

func sharedAttachment(files []preparedTelegramMedia, monitorOwner int64) Media {
	data := files[0].Media
	data.Stream = files[0].stream
	if len(files) > 1 && data.Size > downloadPartSize {
		data.Stream = func(ctx context.Context, out io.Writer) error {
			return streamSharedMedia(ctx, files, monitorOwner, out)
		}
	}
	return data
}

type accountFileReader struct {
	api      *tg.Client
	loc      tg.InputFileLocationClass
	optional bool
}

func streamSharedMedia(ctx context.Context, files []preparedTelegramMedia, monitorOwner int64, out io.Writer) error {
	size := files[0].Size
	// Tasks may select the same accounts in different orders. Reserve in one
	// order so they cannot each hold a slot that the other is waiting for.
	files = slices.Clone(files)
	slices.SortFunc(files, func(a, b preparedTelegramMedia) int {
		return cmp.Compare(a.owner, b.owner)
	})
	readers := make([]accountFileReader, 0, len(files))
	for _, file := range files {
		optional := monitorOwner != 0 && file.owner != monitorOwner
		release, err := file.reserve(ctx)
		if err != nil {
			if optional && unavailableMonitorHelper(err) {
				continue
			}
			return err
		}
		defer release()
		if file.dc <= 0 {
			readers = append(readers, accountFileReader{file.client.API(), file.location, optional})
			continue
		}
		client := mediaDownloadClient{Client: file.client, account: file.account, lifetime: ctx, config: file.client.Config()}
		conn, err := client.ordinary(ctx, file.dc)
		if err != nil {
			if optional && unavailableMonitorHelper(err) {
				continue
			}
			return err
		}
		api := tg.NewClient(gotd.MiddlewareFunc(file.account.guard).Handle(conn))
		readers = append(readers, accountFileReader{api, file.location, optional})
	}
	return streamAccountParts(ctx, size, readers, out)
}

func streamAccountParts(ctx context.Context, size int64, readers []accountFileReader, out io.Writer) error {
	available := make(chan accountFileReader, len(readers))
	for _, reader := range readers {
		available <- reader
	}
	// Keep one request in flight per account. Reuse the existing ordered
	// writer and recovery logic so the destination sees a single file.
	return streamFileParts(ctx, size, len(readers), len(readers), out, time.Now, slowDownloadPartAfter,
		func(ctx context.Context, offset int64) ([]byte, error) {
			for {
				select {
				case reader := <-available:
					data, err := fetchDownloadPart(ctx, reader.api, reader.loc, size, offset)
					if reader.optional && unavailableMonitorHelper(err) {
						continue
					}
					available <- reader
					return data, err
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
		})
}
