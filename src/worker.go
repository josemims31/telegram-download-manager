package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gotd/td/tgerr"
)

type worker struct {
	cfg         Config
	queue       *queue
	source      telegramSource
	accounts    *telegramAccounts
	targets     map[string]Destination
	stage       Destination
	wake        chan struct{}
	monitorWake chan struct{}
	monitorMu   sync.Mutex
	mu          sync.Mutex
	active      map[string]*activeTask
	tempMu      sync.Mutex
	activeTemps map[string]bool
	publishLock map[string]*sync.Mutex
}

type activeTask struct {
	cancel context.CancelFunc
	action string
	bytes  atomic.Int64
	phase  atomic.Value
}

func location(d Destination) string {
	sum := sha256.Sum256([]byte(d.Type + "\x00" + d.Path))
	return hex.EncodeToString(sum[:])
}

func newWorker(cfg Config, q *queue, src telegramSource) *worker {
	w := &worker{
		cfg: cfg, queue: q, source: src, targets: map[string]Destination{},
		wake: make(chan struct{}, 1), monitorWake: make(chan struct{}, 1),
		stage:  Destination{ID: "@tmp", Type: "local", Path: cfg.stagingDir()},
		active: map[string]*activeTask{}, activeTemps: map[string]bool{}, publishLock: map[string]*sync.Mutex{},
	}
	for _, d := range cfg.Destinations {
		w.targets[d.ID] = d
		w.publishLock[d.ID] = new(sync.Mutex)
	}
	return w
}

func (w *worker) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *worker) add(ctx context.Context, t Task) error {
	return w.addMany(ctx, []Task{t})
}

func (w *worker) addMany(ctx context.Context, tasks []Task) error {
	return w.addFor(ctx, w.source.state().ID, tasks, nil)
}

func (w *worker) sourceForOwner(owner int64) telegramSource {
	if w.accounts != nil {
		if a := w.accounts.byOwner(owner); a != nil {
			return a
		}
		return nil
	}
	if w.source.state().ID == owner {
		return w.source
	}
	return nil
}

func (w *worker) readyOwners() []int64 {
	if w.accounts == nil {
		if state := w.source.state(); state.Step == "ready" {
			return []int64{state.ID}
		}
		return nil
	}
	var ids []int64
	for _, state := range w.accounts.views() {
		if state.Step == "ready" && state.ID != 0 {
			ids = append(ids, state.ID)
		}
	}
	return ids
}

func (w *worker) addFor(ctx context.Context, owner int64, tasks []Task, preferences *linkPreferences) error {
	if owner == 0 {
		return errLogin
	}
	tx, err := w.queue.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range tasks {
		t, err = w.prepareTask(t, owner)
		if err != nil {
			return err
		}
		if err := saveTask(ctx, tx, t); err != nil {
			return err
		}
	}
	if preferences != nil {
		if err := saveLinkPreferences(ctx, tx, *preferences); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	w.signal()
	return nil
}

func (w *worker) prepareTask(t Task, owner int64) (Task, error) {
	t.ID, t.State, t.Created, t.Owner = newID(), "waiting", time.Now().UnixMilli(), owner
	t.Locations = make(map[string]string, len(t.Targets))
	for _, id := range t.Targets {
		dst, ok := w.targets[id]
		if !ok {
			return Task{}, errors.New("所选下载目录不存在")
		}
		t.Locations[id] = location(dst)
	}
	return t, nil
}

func (w *worker) manipulate(ctx context.Context, id, op string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	t, err := w.queue.get(ctx, id)
	if err != nil {
		return err
	}
	switch op {
	case "pause", "cancel", "delete":
		if active := w.active[id]; t.State == "running" && active != nil {
			active.action = op
			active.cancel()
			return nil
		}
		if op == "delete" {
			return w.queue.remove(ctx, id)
		}
		if t.State != "waiting" && t.State != "paused" {
			return errors.New("当前任务状态无法执行此操作")
		}
		t.State = "paused"
		if op == "cancel" {
			t.State, t.Staged = "canceled", nil
		}
	case "retry", "resume":
		if t.State != "failed" && t.State != "paused" && t.State != "canceled" {
			return errors.New("此任务不能重试或继续")
		}
		t.State, t.Error, t.Ready = "waiting", "", 0
	default:
		return os.ErrInvalid
	}
	if err := w.queue.add(ctx, t); err != nil {
		return err
	}
	w.signal()
	return nil
}

func (w *worker) claim(ctx context.Context, owners []int64, kind string) (Task, context.Context, *activeTask, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	t, err := w.queue.next(ctx, owners, kind)
	if err != nil {
		return t, nil, nil, err
	}
	t.State, t.Error = "running", ""
	if err := w.queue.add(ctx, t); err != nil {
		return t, nil, nil, err
	}
	op, cancel := context.WithCancel(ctx)
	active := &activeTask{cancel: cancel}
	active.phase.Store("")
	w.active[t.ID] = active
	return t, op, active, nil
}

func (w *worker) loop(ctx context.Context) {
	var group sync.WaitGroup
	group.Go(func() { w.runQueue(ctx, "download", w.cfg.ConcurrentDownloads, w.wake) })
	group.Go(func() { w.runQueue(ctx, "history", 1, nil) })
	group.Go(func() { w.maintain(ctx) })
	group.Wait()
}

func (w *worker) runQueue(ctx context.Context, kind string, limit int, wake <-chan struct{}) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var jobs sync.WaitGroup
	defer jobs.Wait()
	done := make(chan struct{}, limit)
	running := 0
	for ctx.Err() == nil {
		if owners := w.readyOwners(); running < limit && len(owners) != 0 {
			t, op, active, err := w.claim(ctx, owners, kind)
			if err == nil {
				running++
				jobs.Go(func() {
					checkpoint := t
					var page []Discovered
					var cause error
					if kind == "history" {
						page, cause = w.scanHistory(op, &t)
					} else {
						cause = w.transfer(op, &t, active)
					}
					w.finish(ctx, t, checkpoint, page, cause, active)
					if len(page) > 0 && cause == nil {
						w.signal()
					}
					done <- struct{}{}
				})
				continue
			}
			if !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
				log.Print("读取队列失败")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-done:
			running--
		case <-ticker.C:
		case <-wake:
		}
	}
}

func (w *worker) maintain(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var swept time.Time
	for ctx.Err() == nil {
		if time.Since(swept) >= time.Minute {
			w.cleanTemps(ctx)
			swept = time.Now()
		}
		for _, owner := range w.readyOwners() {
			w.cleanSourceMessage(ctx, owner)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *worker) finish(parent context.Context, t, checkpoint Task, page []Discovered, cause error, active *activeTask) {
	w.mu.Lock()
	defer w.mu.Unlock()
	active.cancel()
	defer delete(w.active, t.ID)
	ctx, stop := context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
	defer stop()
	var err error
	switch active.action {
	case "delete":
		err = w.queue.remove(ctx, t.ID)
	case "pause", "cancel":
		if t.Kind == "history" {
			t = checkpoint
		}
		t.State = "paused"
		if active.action == "cancel" {
			t.State, t.Staged = "canceled", nil
		}
		err = w.queue.add(ctx, t)
	default:
		var flood floodError
		if errors.As(cause, &flood) {
			t.State, t.Ready, t.Error = "waiting", flood.Until, flood.Error()
		} else if wait, ok := tgerr.AsFloodWait(cause); ok {
			flood = floodError{time.Now().Add(wait + time.Second).Unix()}
			t.State, t.Ready, t.Error = "waiting", flood.Until, flood.Error()
		} else if parent.Err() != nil {
			t.State, t.Ready = "waiting", 0
		} else if cause != nil {
			t.State, t.Error = "failed", cause.Error()
		} else if t.Kind != "history" {
			t.State = "done"
		}
		if t.Kind == "history" && cause == nil {
			err = w.queue.saveHistoryPage(ctx, t, page)
		} else {
			err = w.queue.add(ctx, t)
		}
	}
	if err != nil {
		log.Println("无法更新队列记录：", err)
	}
}

func (w *worker) scanHistory(ctx context.Context, t *Task) ([]Discovered, error) {
	source := w.sourceForOwner(t.Owner)
	if source == nil {
		return nil, errLogin
	}
	if t.Peer.Kind == "" {
		p, err := source.resolve(ctx, t.Input)
		if err != nil {
			return nil, err
		}
		t.Peer, t.Name = p, p.Title
	}
	pageSize := 40
	if t.Limit > 0 {
		pageSize = min(pageSize, t.Limit-t.Scanned)
	}
	if pageSize <= 0 {
		t.State = "done"
		return nil, nil
	}
	page, err := source.history(ctx, *t, pageSize)
	if err != nil {
		return nil, err
	}
	if page.Next > 0 {
		t.Cursor = page.Next
	}
	t.Highest = max(t.Highest, page.Highest)
	t.Scanned += page.Scanned
	t.State = "waiting"
	if page.Done || t.Limit > 0 && t.Scanned >= t.Limit {
		t.State = "done"
	}
	return page.Found, nil
}

func (w *worker) cleanTemps(ctx context.Context) {
	items, err := w.queue.temps(ctx)
	if err != nil {
		return
	}
	buckets := map[string]Destination{
		w.stage.ID: w.stage,
		"@stage":   {Type: "local", Path: filepath.Join(w.cfg.StateDir, "staging")},
	}
	for _, d := range w.targets {
		buckets[d.ID+"@"+location(d)] = d
	}
	for _, item := range items {
		cfg, ok := buckets[item.target]
		if !ok || !tempName.MatchString(item.name) {
			continue
		}
		w.tempMu.Lock()
		inUse := w.activeTemps[item.name]
		w.tempMu.Unlock()
		if inUse {
			continue
		}
		if item.target == w.stage.ID {
			retained, err := w.queue.stageRetained(ctx, item.name)
			if retained || err != nil {
				continue
			}
		}
		op, cancel := context.WithTimeout(ctx, 25*time.Second)
		v, err := openVolume(op, cfg)
		if err == nil {
			w.dropTemp(op, v, item.target, item.name)
			v.Close()
		}
		cancel()
		if ctx.Err() != nil {
			return
		}
	}
}

func (w *worker) trackTemp(ctx context.Context, key, name string) error {
	w.tempMu.Lock()
	w.activeTemps[name] = true
	w.tempMu.Unlock()
	if err := w.queue.track(ctx, key, name); err != nil {
		w.releaseTemp(name)
		return err
	}
	return nil
}

func (w *worker) releaseTemp(name string) {
	w.tempMu.Lock()
	delete(w.activeTemps, name)
	w.tempMu.Unlock()
}

func (w *worker) dropTemp(ctx context.Context, v volume, key, name string) {
	defer w.releaseTemp(name)
	err := v.remove(ctx, name)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		_ = w.queue.untrack(ctx, key, name)
	}
}

var errStageCopy = errors.New("暂存文件需要复制")

type targetWrite struct {
	dst       Destination
	v         volume
	key, name string
	file      fileWriter
	err       error
	staged    bool
}

func (w *worker) makeTemp(ctx context.Context, v volume, key string) (fileWriter, string, error) {
	name := ".tdm-" + newID() + ".part"
	if err := w.trackTemp(ctx, key, name); err != nil {
		return nil, "", err
	}
	f, err := v.create(ctx, name)
	return f, name, err
}

type fanout struct {
	targets []*targetWrite
	digest  hash.Hash
	count   *atomic.Int64
}

func (f fanout) Write(p []byte) (int, error) {
	succeeded := false
	for _, target := range f.targets {
		if target.err != nil {
			continue
		}
		n, err := target.file.Write(p)
		if err == nil && n != len(p) {
			err = io.ErrShortWrite
		}
		target.err = err
		if err == nil {
			succeeded = true
		}
	}
	if !succeeded {
		return 0, errors.New("所有下载目标都停止写入")
	}
	f.count.Add(int64(len(p)))
	return f.digest.Write(p)
}

func (w *worker) transfer(ctx context.Context, t *Task, active *activeTask) error {
	targets := make([]*targetWrite, 0, len(t.Targets))
	var stage *targetWrite
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		for _, target := range append(targets, stage) {
			if target == nil || target.v == nil {
				continue
			}
			if target.file != nil {
				target.file.Close()
			}
			if target.name != "" {
				if target == stage && t.Staged != nil && t.Staged.Name == stage.name {
					w.releaseTemp(stage.name)
				} else {
					w.dropTemp(cleanup, target.v, target.key, target.name)
				}
			}
			target.v.Close()
		}
	}()
	if t.Completed == nil {
		t.Completed = map[string]string{}
	}
	if t.Planned == nil {
		t.Planned = map[string]Publication{}
	}
	var stageNeeded bool
	for _, id := range t.Targets {
		if t.Completed[id] != "" {
			continue
		}
		d, ok := w.targets[id]
		target := &targetWrite{dst: d, key: id + "@" + location(d), staged: d.usesStaging()}
		targets = append(targets, target)
		if !ok || location(d) != t.Locations[id] {
			target.dst.ID = id
			target.err = errors.New("目录配置已改变，请重新添加任务")
			continue
		}
		target.v, target.err = openVolume(ctx, d)
		if target.err == nil {
			if plan, ok := t.Planned[id]; ok {
				published, err := checkPublication(ctx, target.v, plan)
				target.err = err
				if published {
					t.Completed[id] = plan.Name
					delete(t.Planned, id)
					if err := w.queue.add(ctx, *t); err != nil {
						return err
					}
					continue
				}
			}
		}
		stageNeeded = stageNeeded || target.staged
	}
	if len(t.Completed) == len(t.Targets) {
		t.Staged = nil
		return nil
	}
	if stageNeeded || t.Staged != nil {
		stage = &targetWrite{dst: w.stage, key: w.stage.ID}
		stage.v, stage.err = openVolume(ctx, w.stage)
		if stage.err != nil {
			stage.err = fmt.Errorf("无法打开暂存目录 %s：%w", w.stage.Path, stage.err)
			if t.Staged != nil {
				return stage.err
			}
		} else if t.Staged != nil {
			staged := *t.Staged
			if !tempName.MatchString(staged.Name) {
				return errors.New("暂存文件记录无效")
			}
			stage.name = staged.Name
			complete, err := checkPublication(ctx, stage.v, staged)
			if err != nil {
				return err
			}
			if !complete {
				w.dropTemp(ctx, stage.v, stage.key, stage.name)
				t.Staged, stage.name = nil, ""
			}
		}
	}
	if t.Staged == nil {
		pipes := make([]*targetWrite, 0, len(targets)+1)
		if stageNeeded && stage.err == nil {
			stage.file, stage.name, stage.err = w.makeTemp(ctx, stage.v, stage.key)
			if stage.err != nil {
				stage.err = fmt.Errorf("无法写入暂存目录 %s：%w", w.stage.Path, stage.err)
			} else {
				pipes = append(pipes, stage)
			}
		}
		for _, target := range targets {
			if target.staged || target.err != nil || t.Completed[target.dst.ID] != "" {
				continue
			}
			target.file, target.name, target.err = w.makeTemp(ctx, target.v, target.key)
			if target.err == nil {
				pipes = append(pipes, target)
			}
		}
		if len(pipes) == 0 {
			if stage != nil && stage.err != nil {
				return stage.err
			}
			return transferErrors(targets)
		}
		size, digest, err := w.fetchMedia(ctx, t, active, pipes)
		if err != nil {
			return err
		}
		if stageNeeded && stage.err == nil {
			t.Staged = &Publication{Name: stage.name, Size: size, SHA256: digest}
			if err := w.queue.add(context.WithoutCancel(ctx), *t); err != nil {
				return err
			}
		}
		for _, target := range targets {
			if !target.staged && target.err == nil && t.Completed[target.dst.ID] == "" {
				target.err = w.publishTemp(ctx, t, target, size, digest)
			}
		}
	}
	active.phase.Store("保存")
	for _, target := range targets {
		if t.Completed[target.dst.ID] != "" || target.err != nil {
			continue
		}
		if t.Staged == nil {
			target.err = stage.err
			continue
		}
		target.err = w.saveStaged(ctx, t, stage, target)
	}
	if len(t.Completed) == len(t.Targets) {
		// The queue already records each publication. A crash before this
		// cleanup can recover those completed targets without downloading again.
		t.Staged = nil
	}
	return transferErrors(targets)
}

func (w *worker) fetchMedia(ctx context.Context, t *Task, active *activeTask, pipes []*targetWrite) (int64, string, error) {
	source := w.sourceForOwner(t.Owner)
	if source == nil {
		return 0, "", errLogin
	}
	if t.Peer.Kind == "" {
		p, err := source.resolve(ctx, t.Input)
		if err != nil {
			return 0, "", err
		}
		t.Peer = p
	}
	var data Media
	var err error
	if account, ok := source.(*account); len(t.Helpers) != 0 && ok {
		data, err = w.monitoredMedia(ctx, account, *t)
	} else if len(t.Accounts) > 1 {
		data, err = w.sharedMedia(ctx, *t)
	} else {
		data, err = source.media(ctx, t.Owner, t.Peer, t.Post)
	}
	if err != nil {
		return 0, "", err
	}
	if !acceptsMediaType(t.MediaTypes, data.MediaType) {
		return 0, "", errors.New("附件类型已变化，不符合自动下载规则")
	}
	t.Name, t.Size = data.Name, data.Size
	if err := w.queue.add(ctx, *t); err != nil {
		return 0, "", err
	}
	active.phase.Store("下载")
	h := sha256.New()
	if err := data.Stream(ctx, fanout{pipes, h, &active.bytes}); err != nil {
		return 0, "", err
	}
	size := active.bytes.Load()
	if data.Size > 0 && size != data.Size {
		return 0, "", errors.New("Telegram 返回的文件长度与附件信息不匹配")
	}
	for _, target := range pipes {
		if target.err == nil {
			target.err = target.file.Sync()
		}
		target.err = errors.Join(target.err, target.file.Close())
		target.file = nil
	}
	active.phase.Store("保存")
	return size, hex.EncodeToString(h.Sum(nil)), nil
}

func (w *worker) saveStaged(ctx context.Context, t *Task, stage, target *targetWrite) error {
	staged := *t.Staged
	if local, ok := target.v.(localVolume); ok {
		err := w.publish(ctx, t, target, staged.Size, staged.SHA256, func(name string) error {
			return linkStaged(stage.v.(localVolume), staged.Name, local, name)
		})
		if !errors.Is(err, errStageCopy) {
			return err
		}
	}
	source, _, err := stage.v.open(ctx, staged.Name)
	if err != nil {
		return err
	}
	defer source.Close()
	if dav, ok := target.v.(*davVolume); ok {
		target.name = ".tdm-" + newID() + ".part"
		if err := w.trackTemp(ctx, target.key, target.name); err != nil {
			return err
		}
		if err := dav.put(ctx, target.name, source, staged.Size); err != nil {
			return err
		}
	} else {
		file, name, err := w.makeTemp(ctx, target.v, target.key)
		target.name = name
		if err != nil {
			return err
		}
		size, err := io.Copy(file, cancelableReader{ctx, source})
		if err == nil && size != staged.Size {
			err = io.ErrUnexpectedEOF
		}
		if err == nil {
			err = file.Sync()
		}
		if err := errors.Join(err, file.Close()); err != nil {
			return err
		}
	}
	return w.publishTemp(ctx, t, target, staged.Size, staged.SHA256)
}

type cancelableReader struct {
	ctx context.Context
	io.Reader
}

func (r cancelableReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func transferErrors(targets []*targetWrite) error {
	var notes []string
	for _, target := range targets {
		if target.err == nil {
			continue
		}
		title := target.dst.Name
		if title == "" {
			title = target.dst.ID
		}
		notes = append(notes, title+"："+target.err.Error())
	}
	if len(notes) == 0 {
		return nil
	}
	return errors.New(strings.Join(notes, "；"))
}

func checkPublication(ctx context.Context, v volume, p Publication) (bool, error) {
	r, entry, err := v.open(ctx, p.Name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer r.Close()
	if entry.Size >= 0 && entry.Size != p.Size {
		return false, nil
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(cancelableReader{ctx, r}, p.Size+1))
	if err != nil {
		return false, err
	}
	return n == p.Size && hex.EncodeToString(h.Sum(nil)) == p.SHA256, nil
}

func (w *worker) publishTemp(ctx context.Context, t *Task, d *targetWrite, size int64, digest string) error {
	return w.publish(ctx, t, d, size, digest, func(name string) error {
		return d.v.publish(ctx, d.name, name)
	})
}

func (w *worker) publish(ctx context.Context, t *Task, d *targetWrite, size int64, digest string, commit func(string) error) error {
	id := d.dst.ID
	lock := w.publishLock[id]
	lock.Lock()
	defer lock.Unlock()
	ext := path.Ext(t.Name)
	stem := strings.TrimSuffix(t.Name, ext)
	for i := 1; i <= 9999; i++ {
		name := t.Name
		if i > 1 {
			name = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		exists, err := d.v.exists(ctx, name)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		t.Planned[id] = Publication{Name: name, Size: size, SHA256: digest}
		if err := w.queue.add(ctx, *t); err != nil {
			return err
		}
		if err := commit(name); err != nil {
			if errors.Is(err, errCollision) {
				continue
			}
			return err
		}
		t.Completed[id] = name
		delete(t.Planned, id)
		return w.queue.add(context.WithoutCancel(ctx), *t)
	}
	return errors.New("同名文件过多，无法分配文件名")
}
