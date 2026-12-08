package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"qmediasync/internal/notification"
	notificationmanager "qmediasync/internal/notification/manager"
)

// Runtime 按 Token 拥有唯一接收器；渠道只提供授权与发送快照。
type Runtime struct {
	mu         sync.Mutex
	sessions   map[string]*session
	known      map[uint]string
	sequence   uint64
	endpoint   string
	operations Operations
	closed     bool
}
type session struct {
	token             string
	channels          map[*Channel]struct{}
	offset            atomic.Int64
	current           *generation
	rebuilding, reset bool
	menuReady         bool
	settled           chan struct{}
	// 面板仅由串行接收器维护，重配等待旧接收器退出后再复用。
	panels []*panel
}
type generation struct {
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	proxy     string
	retired   bool
	usernames []string
}

// NewRuntime 在应用启动恢复完成后才通过 manager.StartAll 开放接收。
func NewRuntime(operations Operations) *Runtime {
	return &Runtime{sessions: make(map[string]*session), known: make(map[uint]string), operations: operations}
}

// Factory 将协议实现注入通用通知登记模块。
func (r *Runtime) Factory() notificationmanager.ChannelFactory {
	return notificationmanager.ChannelFactory{Telegram: r.prepare, Remove: r.forget, StopControl: r.Stop}
}
func (r *Runtime) prepare(config *notification.TelegramChannelConfig, proxy string) (notificationmanager.ChannelHandler, error) {
	if config.ChatID == "" {
		return nil, fmt.Errorf("Telegram Chat ID 为空")
	}
	sender, err := newClient(config.BotToken, proxy, r.endpoint)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.sequence++
	order := r.sequence
	r.mu.Unlock()
	return &Channel{runtime: r, config: *config, proxy: proxy, sender: sender, order: order, done: make(chan struct{})}, nil
}

// Channel 同步消费通知文件，发送不借用接收器的 context。
type Channel struct {
	runtime          *Runtime
	config           notification.TelegramChannelConfig
	proxy            string
	order            uint64
	sender           *client
	mu               sync.Mutex
	started, stopped bool
	sends            int
	retired          bool
	// 在 runtime.mu 下登记命令准入和退役，网络在锁外。
	inflight     int
	detached     bool
	done         chan struct{}
	receiverDone <-chan struct{}
	owner        context.Context
}

func (c *Channel) GetChannelType() string { return "telegram" }
func (c *Channel) IsHealthy() bool        { return c.config.BotToken != "" && c.config.ChatID != "" }
func (c *Channel) Send(ctx context.Context, n *notification.Notification) error {
	c.mu.Lock()
	c.sends++
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.sends--
		closeIdle := c.retired && c.sends == 0
		c.mu.Unlock()
		if closeIdle {
			c.sender.http.CloseIdleConnections()
		}
	}()
	return c.sender.send(ctx, c.config.ChatID, n)
}
func (c *Channel) Start(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started || c.stopped || ctx.Err() != nil {
		return
	}
	c.started = true
	c.owner = ctx
	r := c.runtime
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	if old := r.known[c.config.ChannelID]; old != "" && old != c.config.BotToken {
		delete(r.known, c.config.ChannelID)
		r.maybeResetLocked(old)
	}
	r.known[c.config.ChannelID] = c.config.BotToken
	s := r.sessions[c.config.BotToken]
	if s == nil {
		s = &session{token: c.config.BotToken, channels: make(map[*Channel]struct{})}
		r.sessions[s.token] = s
	}
	s.channels[c] = struct{}{}
	r.updateLocked(s)
	r.mu.Unlock()
}
func (c *Channel) Stop() {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	c.stopped = true
	c.retired = true
	closeIdle := c.sends == 0
	c.mu.Unlock()
	r := c.runtime
	r.mu.Lock()
	c.detached = true
	if s := r.sessions[c.config.BotToken]; s != nil {
		delete(s.channels, c)
		if len(s.channels) == 0 && s.current != nil {
			c.receiverDone = s.current.done
		}
		r.updateLocked(s)
	}
	if c.inflight == 0 {
		close(c.done)
	}
	r.mu.Unlock()
	if closeIdle {
		c.sender.http.CloseIdleConnections()
	}
}
func (c *Channel) Wait(ctx context.Context) error {
	select {
	case <-c.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	c.runtime.mu.Lock()
	done := c.receiverDone
	c.runtime.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
func (c *Channel) Finished() bool {
	select {
	case <-c.done:
	default:
		return false
	}
	c.runtime.mu.Lock()
	receiver := c.receiverDone
	c.runtime.mu.Unlock()
	if receiver != nil {
		select {
		case <-receiver:
		default:
			return false
		}
	}
	return true
}

func (r *Runtime) desiredLocked(s *session) (string, bool) {
	var latest *Channel
	for c := range s.channels {
		if latest == nil || c.order > latest.order {
			latest = c
		}
	}
	if latest == nil || r.closed {
		return "", false
	}
	return latest.proxy, true
}
func (r *Runtime) updateLocked(s *session) {
	proxy, wanted := r.desiredLocked(s)
	if g := s.current; g != nil && !g.retired && wanted && proxy == g.proxy {
		return
	}
	if s.current != nil {
		s.current.retired = true
		s.current.cancel()
	}
	if s.rebuilding {
		return
	}
	s.rebuilding = true
	s.settled = make(chan struct{})
	settled := s.settled
	old := s.current
	go func() {
		defer close(settled)
		if old != nil {
			<-old.done
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		s.current = nil
		s.rebuilding = false
		proxy, wanted := r.desiredLocked(s)
		if s.reset {
			s.offset.Store(0)
			s.reset = false
		}
		if !wanted {
			r.maybeResetLocked(s.token)
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		g := &generation{ctx: ctx, cancel: cancel, done: make(chan struct{}), proxy: proxy}
		s.current = g
		go r.run(s, g)
	}()
}
func (r *Runtime) maybeResetLocked(token string) {
	for _, known := range r.known {
		if known == token {
			return
		}
	}
	if s := r.sessions[token]; s != nil {
		s.reset = true
		if len(s.channels) == 0 && s.current == nil && !s.rebuilding {
			delete(r.sessions, token)
		}
	}
}
func (r *Runtime) forget(id uint) {
	r.mu.Lock()
	token := r.known[id]
	delete(r.known, id)
	r.maybeResetLocked(token)
	r.mu.Unlock()
}

func (r *Runtime) run(s *session, g *generation) {
	defer close(g.done)
	for g.ctx.Err() == nil {
		c, err := newClient(s.token, g.proxy, r.endpoint)
		if err == nil {
			initCtx, cancel := context.WithTimeout(g.ctx, 10*time.Second)
			var me *models.BotFullInfo
			me, err = c.api.GetMe(initCtx)
			if err == nil {
				_, err = c.api.DeleteWebhook(initCtx, &bot.DeleteWebhookParams{})
			}
			if err == nil && !s.menuReady {
				err = setMenu(initCtx, c.api)
				if err == nil {
					s.menuReady = true
				}
			}
			cancel()
			if err == nil && g.ctx.Err() == nil {
				g.usernames = append([]string{me.Username}, me.ActiveUsernames...)
				r.poll(c, s, g)
			}
			c.http.CloseIdleConnections()
		}
		if g.ctx.Err() != nil {
			return
		}
		logError(err, s.token)
		timer := time.NewTimer(3 * time.Second)
		select {
		case <-g.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (r *Runtime) poll(c *client, s *session, g *generation) {
	for g.ctx.Err() == nil {
		// 服务端确认只使用项目游标；本批处理完后才能请求下一批。
		updates, err := c.getUpdates(g.ctx, s.offset.Load())
		if err == nil {
			for _, raw := range updates {
				if g.ctx.Err() != nil {
					return
				}
				var update models.Update
				if decodeErr := json.Unmarshal(raw, &update); decodeErr != nil {
					var header struct {
						ID int64 `json:"update_id"`
					}
					_ = json.Unmarshal(raw, &header)
					update = models.Update{ID: header.ID}
					logError(fmt.Errorf("解码 Telegram 更新失败：%w", decodeErr), s.token)
				}
				if update.ID == 0 {
					err = fmt.Errorf("Telegram 更新缺少 update_id")
					break
				}
				r.handle(g.ctx, c.api, &update, s, g)
			}
			if err == nil {
				continue
			}
		}
		if g.ctx.Err() != nil {
			return
		}
		logError(err, s.token)
		delay := 3 * time.Second
		if limited, ok := errors.AsType[*bot.TooManyRequestsError](err); ok && limited.RetryAfter > 0 {
			delay = time.Duration(limited.RetryAfter) * time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-g.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (r *Runtime) admit(s *session, g *generation, chat int64) *Channel {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || s.current != g || g.retired || g.ctx.Err() != nil {
		return nil
	}
	for c := range s.channels {
		id, err := strconv.ParseInt(c.config.ChatID, 10, 64)
		if err == nil && id == chat && c.owner.Err() == nil {
			c.inflight++
			return c
		}
	}
	return nil
}
func (r *Runtime) release(c *Channel) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c.inflight--
	if c.detached && c.inflight == 0 {
		close(c.done)
	}
}

// Stop 关闭控制准入并在调用方的总预算内等待所有实际接收器。
func (r *Runtime) Stop(ctx context.Context) error {
	r.mu.Lock()
	r.closed = true
	done := make([]<-chan struct{}, 0, len(r.sessions))
	for _, s := range r.sessions {
		if s.rebuilding {
			done = append(done, s.settled)
		}
		if s.current != nil {
			s.current.retired = true
			s.current.cancel()
			done = append(done, s.current.done)
		}
	}
	r.mu.Unlock()
	for _, ch := range done {
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
