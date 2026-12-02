package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type demoSource struct{}

var demoChats = []Peer{{Kind: "channel", Title: "测试频道", ID: 15220}, {Kind: "chat", Title: "资料交流群", ID: 10086}}

func (demoSource) state() AccountState {
	return AccountState{Label: "演示账号", Step: "ready", ID: 1}
}
func (demoSource) login(context.Context, string, string) error {
	return errors.New("演示环境不连接 Telegram")
}
func (demoSource) dialogs(context.Context) ([]Peer, error) { return demoChats, nil }
func (demoSource) resolve(_ context.Context, ref string) (Peer, error) {
	for _, p := range demoChats {
		if p.key() == ref {
			return p, nil
		}
	}
	if strings.HasPrefix(ref, "@") {
		return demoChats[0], nil
	}
	return Peer{}, errors.New("演示中请选择测试频道或资料交流群")
}
func (demoSource) history(_ context.Context, t Task, limit int) (HistoryPage, error) {
	cursor := t.Cursor
	if cursor == 0 {
		cursor = 418
	}
	const earliest = 405
	result := HistoryPage{Done: cursor <= earliest+1}
	for id := cursor - 1; id >= earliest && id > t.MinID && result.Scanned < limit; id-- {
		result.Next = id
		result.Highest = max(result.Highest, id)
		result.Scanned++
		if id%2 == 0 {
			name := fmt.Sprintf("示例资料 %d.csv", id)
			result.Found = append(result.Found, Discovered{Post: id, Name: name, Size: int64(len(demoCSV(id))), MediaType: "file"})
		}
	}
	if result.Next == earliest || result.Next == 0 || result.Next == t.MinID+1 {
		result.Done = true
	}
	return result, nil
}
func (demoSource) media(_ context.Context, _ int64, _ Peer, id int) (Media, error) {
	data := demoCSV(id)
	return Media{Name: fmt.Sprintf("示例资料 %d.csv", id), Size: int64(len(data)), MediaType: "file", Stream: func(ctx context.Context, w io.Writer) error {
		for start := 0; start < len(data); start += 8192 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(15 * time.Millisecond):
			}
			if _, err := w.Write(data[start:min(len(data), start+8192)]); err != nil {
				return err
			}
		}
		return nil
	}}, nil
}

func demoCSV(id int) []byte {
	var buf bytes.Buffer
	writer := csv.NewWriter(&buf)
	_ = writer.Write([]string{"消息编号", "行号", "来源"})
	for i := 1; i <= 2500; i++ {
		_ = writer.Write([]string{fmt.Sprint(id), fmt.Sprint(i), "本地演示数据"})
	}
	writer.Flush()
	return buf.Bytes()
}

func setupDemo(cfg Config, q *queue) (telegramSource, error) {
	for _, dst := range cfg.Destinations {
		if dst.Type != "local" {
			continue
		}
		root, err := os.OpenRoot(dst.Path)
		if err != nil {
			return nil, err
		}
		err = seedDemoDirectory(root)
		root.Close()
		if err != nil {
			return nil, err
		}
	}
	var count int
	if err := q.db.QueryRow("SELECT COUNT(*) FROM tasks").Scan(&count); err != nil {
		return nil, err
	}
	if count == 0 {
		now := time.Now().UnixMilli()
		for _, task := range []Task{
			{ID: newID(), Kind: "download", State: "done", Name: "交付记录.csv", Peer: demoChats[0], Created: now - 239000,
				Targets: []string{cfg.Destinations[0].ID}, Completed: map[string]string{cfg.Destinations[0].ID: "交付记录.csv"}, Size: 48},
			{ID: newID(), Kind: "history", State: "done", Name: demoChats[1].Title, Peer: demoChats[1], Scanned: 48, Found: 12, Created: now - 570000,
				Targets: []string{cfg.Destinations[0].ID}},
		} {
			if err := q.add(context.Background(), task); err != nil {
				return nil, err
			}
		}
	}
	return demoSource{}, nil
}
func seedDemoDirectory(root *os.Root) error {
	marker, err := root.OpenFile(".tdm-demo-seeded", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	marker.Close()
	if err := root.MkdirAll("示例文件夹", 0700); err != nil {
		return err
	}
	for _, item := range []struct{ Name, Data string }{
		{"交付记录.csv", "项目,状态\n演示文件,已完成\n"},
		{"示例文件夹/我手动放入的文件.txt", "模拟管理员手动放在下载目录中的文件。\n"},
	} {
		f, err := root.OpenFile(filepath.FromSlash(item.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		_, err = f.WriteString(item.Data)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	img := image.NewRGBA(image.Rect(0, 0, 280, 160))
	for y := range 160 {
		for x := range 280 {
			img.SetRGBA(x, y, color.RGBA{uint8(36 + x/4), uint8(116 + y/2), uint8(170 + x/5), 255})
		}
	}
	f, err := root.OpenFile("示例图片.jpg", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.Join(jpeg.Encode(f, img, nil), f.Close())
}
