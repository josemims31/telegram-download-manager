package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/session"
	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/telegram/query"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

var (
	errLogin   = errors.New("请先登录 Telegram 账号")
	errNoMedia = errors.New("这条消息没有可下载的附件，或受到 Telegram 内容保护")
	userRE     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{2,31}$`)
	phoneRE    = regexp.MustCompile(`^\+[1-9][0-9]{5,14}$`)
	codeRE     = regexp.MustCompile(`^[0-9]{1,8}$`)
)

type Media struct {
	Name, MediaType string
	Size            int64
	Stream          func(context.Context, io.Writer) error
}

type HistoryPage struct {
	Next, Highest, Scanned int
	Found                  []Discovered
	Done                   bool
	Protected              bool
	ChannelJoined          *bool
}

type AccountState struct {
	Label, Step  string
	PasswordHint string `json:",omitempty"`
	ID           int64  `json:"-"`
}

type telegramSource interface {
	state() AccountState
	login(context.Context, string, string) error
	resolve(context.Context, string) (Peer, error)
	dialogs(context.Context) ([]Peer, error)
	history(context.Context, Task, int) (HistoryPage, error)
	media(context.Context, int64, Peer, int) (Media, error)
}

func parseLink(raw string) (string, int, error) {
	raw = strings.TrimSpace(raw)
	bad := errors.New("请输入 Telegram 消息链接，如 https://t.me/channel/123")
	if !strings.Contains(raw, "://") && strings.HasPrefix(raw, "t.me/") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Port() != "" {
		return "", 0, bad
	}
	params, err := url.ParseQuery(u.RawQuery)
	if err != nil || params.Has("comment") {
		return "", 0, errors.New("请使用消息本身的链接，讨论区评论链接不能直接下载")
	}
	var ref, post string
	switch {
	case u.Scheme == "tg" && u.Host == "resolve":
		ref, post = params.Get("domain"), params.Get("post")
	case u.Scheme == "tg" && u.Host == "privatepost":
		ref, post = "channel:"+params.Get("channel"), params.Get("post")
	case u.Scheme == "http" || u.Scheme == "https":
		switch strings.ToLower(u.Host) {
		case "t.me", "telegram.me", "telegram.dog":
		default:
			return "", 0, bad
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) > 0 && parts[0] == "s" {
			parts = parts[1:]
		}
		if len(parts) >= 3 && parts[0] == "c" {
			ref, parts = "channel:"+parts[1], parts[2:]
		} else if len(parts) >= 2 {
			ref, parts = parts[0], parts[1:]
		} else {
			return "", 0, bad
		}
		if len(parts) < 1 || len(parts) > 2 {
			return "", 0, bad
		}
		if len(parts) == 2 {
			if _, err := positive(parts[0], 32); err != nil {
				return "", 0, bad
			}
		}
		post = parts[len(parts)-1]
	default:
		return "", 0, bad
	}
	if a, ok := strings.CutPrefix(ref, "channel:"); ok {
		if _, err := positive(a, 64); err != nil {
			return "", 0, bad
		}
	} else if !userRE.MatchString(ref) {
		return "", 0, bad
	} else {
		ref = "@" + ref
	}
	value, err := positive(post, 32)
	if err != nil {
		return "", 0, bad
	}
	return ref, int(value), nil
}

func positive(s string, bits int) (int64, error) {
	if s == "" || strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' }) {
		return 0, os.ErrInvalid
	}
	v, err := strconv.ParseInt(s, 10, bits)
	if v <= 0 || err != nil {
		return 0, os.ErrInvalid
	}
	return v, nil
}

func (p Peer) key() string { return p.Kind + ":" + strconv.FormatInt(p.ID, 10) }
func (p Peer) input() tg.InputPeerClass {
	switch p.Kind {
	case "channel":
		return &tg.InputPeerChannel{ChannelID: p.ID, AccessHash: p.AccessHash}
	case "chat":
		return &tg.InputPeerChat{ChatID: p.ID}
	case "user":
		return &tg.InputPeerUser{UserID: p.ID, AccessHash: p.AccessHash}
	case "self":
		return &tg.InputPeerSelf{}
	}
	return &tg.InputPeerEmpty{}
}

func makePeer(input tg.InputPeerClass, title string) Peer {
	switch p := input.(type) {
	case *tg.InputPeerChannel:
		return Peer{Kind: "channel", Title: title, ID: p.ChannelID, AccessHash: p.AccessHash}
	case *tg.InputPeerChat:
		return Peer{Kind: "chat", Title: title, ID: p.ChatID}
	case *tg.InputPeerUser:
		return Peer{Kind: "user", Title: title, ID: p.UserID, AccessHash: p.AccessHash}
	case *tg.InputPeerSelf:
		return Peer{Kind: "self", Title: title, ID: 1}
	default:
		return Peer{}
	}
}

func samePeer(p Peer, value tg.PeerClass, owner int64) bool {
	switch v := value.(type) {
	case *tg.PeerChannel:
		return p.Kind == "channel" && v.ChannelID == p.ID
	case *tg.PeerChat:
		return p.Kind == "chat" && v.ChatID == p.ID
	case *tg.PeerUser:
		return p.Kind == "self" && v.UserID == owner || p.Kind == "user" && v.UserID == p.ID
	}
	return false
}

type privateSession struct {
	filename string
	cipher   cipher.AEAD
	mu       sync.Mutex
}

func makeSession(dir string) (*privateSession, error) {
	keyFile := filepath.Join(dir, "telegram.key")
	key, err := os.ReadFile(keyFile)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, 32)
		if _, err = rand.Read(key); err == nil {
			err = atomicFile(keyFile, key, 0600)
		}
	}
	if err != nil {
		return nil, err
	}
	defer clear(key)
	if len(key) != 32 {
		return nil, errors.New("Telegram 会话密钥无效")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	return &privateSession{filename: filepath.Join(dir, "telegram.session"), cipher: box}, err
}

func (s *privateSession) LoadSession(_ context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(s.filename)
	if errors.Is(err, os.ErrNotExist) {
		return nil, session.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.cipher.Open(nil, nil, data, []byte("tdm-telegram-session-v1"))
}
func (s *privateSession) StoreSession(_ context.Context, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return atomicFile(s.filename, s.cipher.Seal(nil, nil, data, []byte("tdm-telegram-session-v1")), 0600)
}

type floodError struct{ Until int64 }

func (f floodError) Error() string {
	return fmt.Sprintf("Telegram 要求等待，%s 后可重试", time.Unix(f.Until, 0).Local().Format("01-02 15:04:05"))
}

type account struct {
	mu              sync.RWMutex
	client          *gotd.Client
	profile         AccountState
	identity        accountIdentity
	identityPath    string
	phone, codeHash string
	expires         time.Time
	known           map[string]Peer
	gate            chan struct{}
	flood           atomic.Int64
	floodPath       string
	apiID           int
	sessionStore    *privateSession
	monitorUpdates  *monitorUpdates
	// File limits and slots are populated while gate is held.
	downloadLimits [2]int
	downloadSlots  map[downloadClass]chan struct{}
	// The registry belongs to the active client and is protected by mu.
	ordinaryDownloads map[int]*ordinaryDownloadPool
}

type downloadClass struct {
	dc, size int
}

const largeDownloadSize = 20 << 20

func readDownloadLimits(cfg tg.HelpAppConfigClass) [2]int {
	// Use one file per size class if the server does not provide a limit.
	limits := [2]int{1, 1}
	app, ok := cfg.(*tg.HelpAppConfig)
	if !ok {
		return limits
	}
	options, ok := app.Config.(*tg.JSONObject)
	if !ok {
		return limits
	}
	for _, field := range options.Value {
		var class int
		switch field.Key {
		case "small_queue_max_active_operations_count":
			class = 0
		case "large_queue_max_active_operations_count":
			class = 1
		default:
			continue
		}
		if number, ok := field.Value.(*tg.JSONNumber); ok && number.Value >= 1 {
			limits[class] = int(min(number.Value, maxConcurrentDownloads))
		}
	}
	return limits
}

func (a *account) transferSlots(ctx context.Context, c *gotd.Client, dc int, size int64) (chan struct{}, error) {
	if a.downloadSlots == nil {
		op, cancel := context.WithTimeout(ctx, 5*time.Second)
		config, err := c.API().HelpGetAppConfig(op, 0)
		cancel()
		var flood floodError
		if errors.As(err, &flood) {
			return nil, flood
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		a.downloadLimits = readDownloadLimits(config)
		a.downloadSlots = make(map[downloadClass]chan struct{})
	}
	if dc <= 0 {
		dc = c.Config().ThisDC
	}
	class := downloadClass{dc: dc}
	if size <= 0 || size >= largeDownloadSize {
		class.size = 1
	}
	slots := a.downloadSlots[class]
	if slots == nil {
		slots = make(chan struct{}, a.downloadLimits[class.size])
		a.downloadSlots[class] = slots
	}
	return slots, nil
}

func newAccount(ctx context.Context, cfg Config, changes *monitorUpdates) (*account, error) {
	a := &account{known: map[string]Peer{}, gate: make(chan struct{}, 1), floodPath: filepath.Join(cfg.StateDir, "telegram.wait"),
		apiID: int(cfg.Telegram.APIID), monitorUpdates: changes, identityPath: filepath.Join(cfg.StateDir, "telegram.profile.json")}
	if raw, err := os.ReadFile(a.identityPath); err == nil {
		var identity accountIdentity
		if json.Unmarshal(raw, &identity) == nil {
			a.identity = identity
		}
	}
	if cfg.Telegram.APIID == 0 {
		a.profile.Step = "config"
		return a, nil
	}
	s, err := makeSession(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	a.sessionStore = s
	if raw, err := os.ReadFile(a.floodPath); err == nil {
		deadline, _ := strconv.ParseInt(string(raw), 10, 64)
		a.flood.Store(deadline)
	}
	go a.run(ctx, cfg, s)
	return a, nil
}

func (a *account) guard(next tg.Invoker) gotd.InvokeFunc {
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		if t := a.flood.Load(); t > time.Now().Unix() {
			return floodError{t}
		}
		err := next.Invoke(ctx, input, output)
		if delay, ok := tgerr.AsFloodWait(err); ok {
			return a.rememberFlood(delay + time.Second)
		}
		return err
	}
}

func (a *account) rememberFlood(delay time.Duration) floodError {
	until := time.Now().Add(delay).Unix()
	for last := a.flood.Load(); until > last; last = a.flood.Load() {
		if a.flood.CompareAndSwap(last, until) {
			_ = atomicFile(a.floodPath, []byte(strconv.FormatInt(until, 10)), 0600)
			break
		}
	}
	return floodError{a.flood.Load()}
}

func (a *account) run(ctx context.Context, cfg Config, s *privateSession) {
	updates := a.monitorUpdateHandler()
	for ctx.Err() == nil {
		client := gotd.NewClient(int(cfg.Telegram.APIID), cfg.Telegram.APIHash, gotd.Options{
			SessionStorage: s, UpdateHandler: updates, Middlewares: []gotd.Middleware{gotd.MiddlewareFunc(a.guard)},
			OnConnectionState: a.monitorConnectionState,
		})
		_ = client.Run(ctx, func(c context.Context) error {
			a.mu.Lock()
			a.client = client
			a.ordinaryDownloads = make(map[int]*ordinaryDownloadPool)
			a.mu.Unlock()
			a.refreshAuth(c, client)
			<-c.Done()
			return c.Err()
		})
		a.mu.Lock()
		a.client = nil
		a.ordinaryDownloads = nil
		a.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (a *account) state() AccountState {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.stateLocked()
}

func (a *account) stateLocked() AccountState {
	if a.client == nil && a.profile.Step == "ready" {
		return AccountState{Label: a.profile.Label, Step: "offline", ID: a.profile.ID}
	}
	profile := a.profile
	if profile.Step == "password" && time.Now().After(a.expires) {
		profile.PasswordHint = ""
	}
	return profile
}
func (a *account) acquire(ctx context.Context) (*gotd.Client, func(), error) {
	select {
	case a.gate <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	release := func() { <-a.gate }
	a.mu.RLock()
	c, p := a.client, a.profile
	a.mu.RUnlock()
	if c == nil {
		release()
		if p.Step == "config" {
			return nil, nil, errors.New("请在配置中填写 Telegram API ID 和 API Hash")
		}
		return nil, nil, errors.New("Telegram 暂未连接")
	}
	return c, release, nil
}

func (a *account) refreshAuth(ctx context.Context, c *gotd.Client) {
	op, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	s, err := c.Auth().Status(op)
	if err != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if s.Authorized && s.User != nil {
		a.profile = AccountState{Label: strings.TrimSpace(s.User.FirstName + " " + s.User.LastName), Step: "ready", ID: s.User.ID}
		if a.profile.Label == "" {
			a.profile.Label = "Telegram 账号"
		}
		name := a.profile.Label
		if s.User.Username != "" {
			name = "@" + s.User.Username
		}
		a.rememberIdentity(accountIdentity{a.profile.ID, name})
		// This also covers an account signed in after the connection became ready.
		a.monitorUpdates.notify("", 0)
	} else if a.profile.Step == "ready" {
		a.profile = AccountState{}
	}
}

func (a *account) login(ctx context.Context, step, value string) error {
	c, done, err := a.acquire(ctx)
	if err != nil {
		return err
	}
	defer done()
	a.mu.RLock()
	current, phone, hash, expires := a.profile.Step, a.phone, a.codeHash, a.expires
	a.mu.RUnlock()
	setStep := func(step, hint string) {
		a.mu.Lock()
		a.profile.Step, a.profile.PasswordHint = step, hint
		a.mu.Unlock()
	}
	switch step {
	case "phone":
		if current == "ready" {
			return errors.New("请先退出当前 Telegram 账号")
		}
		if !phoneRE.MatchString(value) {
			return errors.New("请输入带国家码的手机号")
		}
		response, err := c.Auth().SendCode(ctx, value, auth.SendCodeOptions{})
		if err != nil {
			return err
		}
		switch response := response.(type) {
		case *tg.AuthSentCode:
			a.mu.Lock()
			a.phone, a.codeHash, a.expires = value, response.PhoneCodeHash, time.Now().Add(5*time.Minute)
			a.profile.Step, a.profile.PasswordHint = "code", ""
			a.mu.Unlock()
		case *tg.AuthSentCodeSuccess:
			a.refreshAuth(ctx, c)
		default:
			return errors.New("Telegram 返回了当前版本不支持的登录方式")
		}
	case "code":
		if current != "code" || time.Now().After(expires) {
			setStep("", "")
			return errors.New("验证码已过期，请重新发送")
		}
		if !codeRE.MatchString(value) {
			return errors.New("请输入 Telegram 验证码")
		}
		_, err := c.Auth().SignIn(ctx, phone, value, hash)
		if errors.Is(err, auth.ErrPasswordAuthNeeded) {
			hintCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			password, hintErr := c.API().AccountGetPassword(hintCtx)
			cancel()
			var hint string
			if hintErr == nil {
				hint, _ = password.GetHint()
			}
			setStep("password", hint)
			return nil
		}
		if err != nil {
			return err
		}
		a.refreshAuth(ctx, c)
	case "password":
		if current != "password" || time.Now().After(expires) {
			setStep("", "")
			return errors.New("登录流程已过期")
		}
		if _, err := c.Auth().Password(ctx, value); err != nil {
			return err
		}
		a.refreshAuth(ctx, c)
	case "logout":
		if _, err := c.API().AuthLogOut(ctx); err != nil {
			return err
		}
		a.mu.Lock()
		a.profile = AccountState{}
		clear(a.known)
		a.mu.Unlock()
	case "reset":
		if current == "ready" {
			return nil
		}
		setStep("", "")
	default:
		return os.ErrInvalid
	}
	if a.state().Step == "ready" || step == "reset" || step == "logout" {
		a.mu.Lock()
		a.phone, a.codeHash = "", ""
		a.mu.Unlock()
	}
	return nil
}

func (a *account) dialogs(ctx context.Context) ([]Peer, error) {
	c, done, err := a.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	return a.readDialogs(ctx, c)
}

func (a *account) readDialogs(ctx context.Context, c *gotd.Client) ([]Peer, error) {
	if a.state().Step != "ready" {
		return nil, errLogin
	}
	saved := Peer{Kind: "self", ID: 1, Title: "收藏夹"}
	cache := map[string]Peer{saved.key(): saved}
	for _, folder := range []int{0, 1} {
		iter := query.GetDialogs(c.API()).FolderID(folder).BatchSize(80).Iter()
		for iter.Next(ctx) {
			elem := iter.Value()
			p := makePeer(elem.Peer, "")
			switch p.Kind {
			case "chat":
				if ch := elem.Entities.Chats()[p.ID]; ch != nil {
					p.Title = ch.Title
					target, _ := ch.GetMigratedTo()
					if channel, ok := target.(interface{ GetChannelID() int64 }); ok {
						p.migratedTo = channel.GetChannelID()
					}
				}
			case "channel":
				if ch := elem.Entities.Channels()[p.ID]; ch != nil {
					p.Title = ch.Title
					p.Broadcast = ch.Broadcast
				}
			case "user":
				if u := elem.Entities.Users()[p.ID]; u != nil {
					p.Title = strings.TrimSpace(u.FirstName + " " + u.LastName)
					if u.Self {
						p = saved
					}
				}
			case "self":
				p.Title = "收藏夹"
			default:
				continue
			}
			if p.Title == "" {
				p.Title = p.key()
			}
			cache[p.key()] = p
		}
		if err := iter.Err(); err != nil {
			return nil, err
		}
	}
	a.mu.Lock()
	a.known = cache
	a.mu.Unlock()
	result := make([]Peer, 0, len(cache))
	for _, p := range cache {
		result = append(result, p)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Title < result[j].Title })
	return result, nil
}

var errUnknownDialog = errors.New("当前账号无法访问该聊天，请确认已加入并复制消息链接")

func (a *account) resolve(ctx context.Context, ref string) (Peer, error) {
	c, done, err := a.acquire(ctx)
	if err != nil {
		return Peer{}, err
	}
	defer done()
	state := a.state()
	if state.Step != "ready" {
		return Peer{}, errLogin
	}
	if userRE.MatchString(strings.TrimPrefix(ref, "@")) {
		p, err := (peers.Options{}).Build(c.API()).ResolveDomain(ctx, strings.TrimPrefix(ref, "@"))
		if err != nil {
			return Peer{}, err
		}
		res := makePeer(p.InputPeer(), p.VisibleName())
		if res.Kind == "" {
			return Peer{}, errors.New("不支持这个 Telegram 会话")
		}
		if res.Kind == "user" && res.ID == state.ID {
			return Peer{Kind: "self", ID: 1, Title: "收藏夹"}, nil
		}
		if channel, ok := p.(peers.Channel); ok {
			res.Broadcast = channel.IsBroadcast()
		}
		return res, nil
	}
	a.mu.RLock()
	p, ok := a.known[ref]
	a.mu.RUnlock()
	if ok {
		return p, nil
	}
	items, err := a.readDialogs(ctx, c)
	if err != nil {
		return Peer{}, err
	}
	for _, item := range items {
		if item.key() == ref {
			return item, nil
		}
	}
	return Peer{}, errUnknownDialog
}

func protected(chats []tg.ChatClass, p Peer) bool {
	for _, chat := range chats {
		switch value := chat.(type) {
		case *tg.Chat:
			if p.Kind == "chat" && p.ID == value.ID && value.Noforwards {
				return true
			}
		case *tg.Channel:
			if p.Kind == "channel" && p.ID == value.ID && value.Noforwards {
				return true
			}
		}
	}
	return false
}

func channelMembership(chats []tg.ChatClass, id int64) *bool {
	for _, chat := range chats {
		if channel, ok := chat.(*tg.Channel); ok && channel.ID == id && !channel.Min {
			joined := !channel.Left
			return &joined
		}
	}
	return nil
}

func (a *account) monitorChannelMembership(ctx context.Context, rule channelMonitor) *bool {
	c, done, err := a.acquire(ctx)
	if err != nil {
		return nil
	}
	defer done()
	if state := a.state(); state.Step != "ready" || state.ID != rule.Owner {
		return nil
	}
	result, err := c.API().ChannelsGetChannels(ctx, []tg.InputChannelClass{
		&tg.InputChannel{ChannelID: rule.Peer.ID, AccessHash: rule.Peer.AccessHash},
	})
	if err != nil {
		return nil
	}
	return channelMembership(result.GetChats(), rule.Peer.ID)
}

func (a *account) history(ctx context.Context, task Task, limit int) (HistoryPage, error) {
	c, done, err := a.acquire(ctx)
	if err != nil {
		return HistoryPage{}, err
	}
	defer done()
	state := a.state()
	if state.Step != "ready" || task.Owner != 0 && state.ID != task.Owner {
		return HistoryPage{}, errLogin
	}
	req := &tg.MessagesGetHistoryRequest{Peer: task.Peer.input(), OffsetID: task.Cursor, MinID: task.MinID, Limit: limit}
	if task.Cursor == 0 {
		req.OffsetDate = task.Before
	}
	answer, err := c.API().MessagesGetHistory(ctx, req)
	if err != nil {
		return HistoryPage{}, err
	}
	result, ok := answer.AsModified()
	if !ok {
		return HistoryPage{}, errors.New("Telegram 返回了无效的历史消息响应")
	}
	protectedPeer := protected(result.GetChats(), task.Peer)
	if protectedPeer && !task.monitorCheck {
		return HistoryPage{}, errNoMedia
	}
	raw := result.GetMessages()
	page := HistoryPage{Done: len(raw) == 0, Protected: protectedPeer}
	if task.monitorCheck && task.Peer.Kind == "channel" {
		page.ChannelJoined = channelMembership(result.GetChats(), task.Peer.ID)
	}
	for _, item := range raw {
		id := item.GetID()
		if id <= 0 || task.Cursor > 0 && id >= task.Cursor || id <= task.MinID {
			continue
		}
		if page.Next == 0 || id < page.Next {
			page.Next = id
		}
		page.Highest = max(id, page.Highest)
		msg, ok := item.AsNotEmpty()
		if ok && task.From > 0 && msg.GetDate() < task.From {
			page.Done = true
			continue
		}
		if ok && task.Before > 0 && msg.GetDate() >= task.Before {
			continue
		}
		page.Scanned++
		if m, ok := item.(*tg.Message); ok && !protectedPeer && samePeer(task.Peer, m.PeerID, state.ID) {
			media, _, _ := describeMedia(m)
			if media.Name != "" {
				page.Found = append(page.Found, Discovered{Post: m.ID, Name: media.Name, Size: media.Size, MediaType: media.MediaType})
			}
		}
	}
	if len(raw) > 0 && page.Next == 0 {
		return HistoryPage{}, errors.New("历史消息游标没有向前推进")
	}
	return page, nil
}

func (a *account) deleteSourceMessage(ctx context.Context, owner int64, p Peer, id int) error {
	c, release, err := a.acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	if state := a.state(); state.Step != "ready" || state.ID != owner {
		return errLogin
	}
	if id <= 0 {
		return os.ErrInvalid
	}
	switch p.Kind {
	case "channel":
		_, err = c.API().ChannelsDeleteMessages(ctx, &tg.ChannelsDeleteMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: p.ID, AccessHash: p.AccessHash}, ID: []int{id},
		})
		return err
	case "chat", "user", "self":
		// This RPC has no peer parameter. Verify the message and peer in this account's message box first.
		msg, err := getAttachmentMessage(ctx, c, owner, p, id)
		if err != nil {
			return err
		}
		if _, loc, _ := describeMedia(msg); loc == nil {
			return errNoMedia
		}
		_, err = c.API().MessagesDeleteMessages(ctx, &tg.MessagesDeleteMessagesRequest{ID: []int{id}})
		return err
	default:
		return os.ErrInvalid
	}
}

func documentMediaType(doc *tg.Document, name string) string {
	mimeType := strings.ToLower(doc.MimeType)
	kind, _, _ := strings.Cut(mimeType, "/")
	if kind == "image" || kind == "video" || kind == "audio" {
		return kind
	}
	for _, attr := range doc.Attributes {
		switch attr.(type) {
		case *tg.DocumentAttributeVideo:
			return "video"
		case *tg.DocumentAttributeAudio:
			return "audio"
		case *tg.DocumentAttributeImageSize:
			return "image"
		}
	}
	if mimeType == "" || mimeType == "application/octet-stream" {
		kind, _, _ = strings.Cut(mime.TypeByExtension(strings.ToLower(filepath.Ext(name))), "/")
		if kind == "image" || kind == "video" || kind == "audio" {
			return kind
		}
	}
	return "file"
}

func describeMedia(m *tg.Message) (Media, tg.InputFileLocationClass, int) {
	if m.Noforwards || m.TTLPeriod > 0 {
		return Media{}, nil, 0
	}
	switch raw := m.Media.(type) {
	case *tg.MessageMediaDocument:
		doc, ok := raw.Document.(*tg.Document)
		if !ok || raw.TTLSeconds > 0 {
			return Media{}, nil, 0
		}
		var name string
		for _, attr := range doc.Attributes {
			if f, ok := attr.(*tg.DocumentAttributeFilename); ok {
				name = f.FileName
				break
			}
		}
		if name == "" {
			name = fmt.Sprintf("telegram-%d", m.ID)
			if types, _ := mime.ExtensionsByType(doc.MimeType); len(types) > 0 {
				name += types[0]
			}
		}
		kind := documentMediaType(doc, name)
		name = assetName(name, m.ID)
		if kind == "video" {
			line := m.Message
			if end := strings.IndexAny(line, "\r\n"); end >= 0 {
				line = line[:end]
			}
			if start := strings.IndexByte(line, '#'); start >= 0 {
				title := strings.Join(strings.Fields(line[start:]), " ")
				name = assetName(title+filepath.Ext(name), m.ID)
			}
		}
		return Media{Name: name, Size: doc.Size, MediaType: kind}, doc.AsInputDocumentFileLocation(""), doc.DCID
	case *tg.MessageMediaPhoto:
		photo, ok := raw.Photo.(*tg.Photo)
		if !ok || raw.TTLSeconds > 0 {
			return Media{}, nil, 0
		}
		var variant string
		var size int64
		for _, item := range photo.Sizes {
			switch value := item.(type) {
			case *tg.PhotoSize:
				if int64(value.Size) > size {
					variant, size = value.Type, int64(value.Size)
				}
			case *tg.PhotoSizeProgressive:
				for _, length := range value.Sizes {
					if int64(length) > size {
						variant, size = value.Type, int64(length)
					}
				}
			}
		}
		if variant != "" {
			return Media{Name: fmt.Sprintf("telegram-%d.jpg", m.ID), Size: size, MediaType: "image"}, photo.AsInputPhotoFileLocation(variant), photo.DCID
		}
	}
	return Media{}, nil, 0
}

func getAttachmentMessage(ctx context.Context, c *gotd.Client, owner int64, p Peer, id int) (*tg.Message, error) {
	ids := []tg.InputMessageClass{&tg.InputMessageID{ID: id}}
	var answer tg.MessagesMessagesClass
	var err error
	if p.Kind == "channel" {
		answer, err = c.API().ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{Channel: &tg.InputChannel{ChannelID: p.ID, AccessHash: p.AccessHash}, ID: ids})
	} else {
		answer, err = c.API().MessagesGetMessages(ctx, ids)
	}
	if err != nil {
		return nil, err
	}
	result, ok := answer.AsModified()
	if !ok || protected(result.GetChats(), p) {
		return nil, errNoMedia
	}
	for _, item := range result.GetMessages() {
		msg, ok := item.(*tg.Message)
		if ok && msg.ID == id && samePeer(p, msg.PeerID, owner) {
			return msg, nil
		}
	}
	return nil, errNoMedia
}

type preparedTelegramMedia struct {
	Media
	account  *account
	client   *gotd.Client
	owner    int64
	dc       int
	location tg.InputFileLocationClass
	slots    chan struct{}
}

func (a *account) prepareMedia(ctx context.Context, owner int64, p Peer, id int) (preparedTelegramMedia, error) {
	c, done, err := a.acquire(ctx)
	if err != nil {
		return preparedTelegramMedia{}, err
	}
	defer done()
	state := a.state()
	if state.Step != "ready" || state.ID != owner {
		return preparedTelegramMedia{}, errLogin
	}
	msg, err := getAttachmentMessage(ctx, c, state.ID, p, id)
	if err != nil {
		return preparedTelegramMedia{}, err
	}
	data, loc, dc := describeMedia(msg)
	if loc == nil {
		return preparedTelegramMedia{}, errNoMedia
	}
	slots, err := a.transferSlots(ctx, c, dc, data.Size)
	if err != nil {
		return preparedTelegramMedia{}, err
	}
	return preparedTelegramMedia{Media: data, account: a, client: c, owner: owner, dc: dc, location: loc, slots: slots}, nil
}

func (p preparedTelegramMedia) reserve(ctx context.Context) (func(), error) {
	select {
	case p.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	release := func() { <-p.slots }
	if current := p.account.state(); current.Step != "ready" || current.ID != p.owner {
		release()
		return nil, errLogin
	}
	if until := p.account.flood.Load(); until > time.Now().Unix() {
		release()
		return nil, floodError{until}
	}
	return release, nil
}

func (p preparedTelegramMedia) stream(ctx context.Context, w io.Writer) error {
	release, err := p.reserve(ctx)
	if err != nil {
		return err
	}
	defer release()
	if p.dc <= 0 {
		_, err := p.client.Download(p.location).Stream(ctx, w)
		return err
	}
	client := mediaDownloadClient{Client: p.client, account: p.account, lifetime: ctx, config: p.client.Config()}
	return streamDownloadDC(ctx, client, gotd.MiddlewareFunc(p.account.guard), p.dc, p.location, p.Size, w)
}

func (a *account) media(ctx context.Context, owner int64, p Peer, id int) (Media, error) {
	prepared, err := a.prepareMedia(ctx, owner, p, id)
	if err != nil {
		return Media{}, err
	}
	data := prepared.Media
	data.Stream = prepared.stream
	return data, nil
}
