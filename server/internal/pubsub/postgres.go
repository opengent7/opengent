package pubsub

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// subscriberBuffer 是每个订阅者的缓冲；写满时关闭该订阅者，避免拖慢广播。
const subscriberBuffer = 256

// Postgres 为每个频道使用一个专用连接 LISTEN，并把通知分发给进程内的订阅者。
type Postgres struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
	ctx    context.Context //nolint:containedctx // lifecycle context created in NewPostgres and cancelled in Close
	cancel context.CancelFunc

	mu        sync.Mutex
	listening map[string]bool
	// ready 在频道的 LISTEN 生效时关闭；监听中断后换成新的未关闭通道。
	ready map[string]chan struct{}
	subs  map[string]map[chan []byte]struct{}
	wg    sync.WaitGroup
}

// NewPostgres 创建基于 LISTEN/NOTIFY 的 Bus。监听在第一次订阅某频道时开始，Close 时结束。
func NewPostgres(pool *pgxpool.Pool, logger *slog.Logger) *Postgres {
	ctx, cancel := context.WithCancel(context.Background())
	return &Postgres{
		pool: pool, logger: logger, ctx: ctx, cancel: cancel,
		listening: map[string]bool{}, ready: map[string]chan struct{}{}, subs: map[string]map[chan []byte]struct{}{},
	}
}

// Close 停止监听并关闭全部订阅。
func (p *Postgres) Close() {
	// 与 Subscribe 的检查和 wg.Add 串行化，避免 Wait 在首次监听注册前返回。
	p.mu.Lock()
	p.cancel()
	p.mu.Unlock()
	p.wg.Wait()
}

// Subscribe 实现 Bus。channel 必须是合法的 PostgreSQL 标识符（由调用方使用常量）。返回前等待该频道的 LISTEN 生效：
// 调用方先订阅、再读取持久化的积压，LISTEN 未生效期间提交的事件既不在积压中也收不到通知。
func (p *Postgres) Subscribe(ctx context.Context, channel string) (<-chan []byte, error) {
	if !validChannel(channel) {
		return nil, fmt.Errorf("invalid channel name %q", channel)
	}
	ch := make(chan []byte, subscriberBuffer)
	p.mu.Lock()
	if p.ctx.Err() != nil {
		p.mu.Unlock()
		return nil, errors.New("bus is closed")
	}
	if p.subs[channel] == nil {
		p.subs[channel] = map[chan []byte]struct{}{}
	}
	p.subs[channel][ch] = struct{}{}
	if p.ready[channel] == nil {
		p.ready[channel] = make(chan struct{})
	}
	ready := p.ready[channel]
	if !p.listening[channel] {
		p.listening[channel] = true
		p.wg.Add(1)
		go p.listen(channel)
	}
	p.mu.Unlock()
	go func() {
		select {
		case <-ctx.Done():
		case <-p.ctx.Done():
		}
		p.drop(channel, ch)
	}()
	select {
	case <-ready:
		return ch, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.ctx.Done():
		return nil, errors.New("bus is closed")
	}
}

// drop 移除并关闭订阅者（可重复调用）。
func (p *Postgres) drop(channel string, ch chan []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.subs[channel][ch]; ok {
		delete(p.subs[channel], ch)
		close(ch)
	}
}

// dropAll 关闭频道的全部订阅者：连接中断期间可能漏掉通知，订阅者需要重新连接并从持久化的事件续传。
func (p *Postgres) dropAll(channel string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for ch := range p.subs[channel] {
		delete(p.subs[channel], ch)
		close(ch)
	}
}

func (p *Postgres) dispatch(channel string, payload []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for ch := range p.subs[channel] {
		select {
		case ch <- payload:
		default:
			delete(p.subs[channel], ch)
			close(ch)
		}
	}
}

// listen 持续监听频道，连接失败时退避重连。
func (p *Postgres) listen(channel string) {
	defer p.wg.Done()
	backoff := time.Second
	for p.ctx.Err() == nil {
		err := p.listenOnce(channel)
		p.listenerDown(channel)
		if p.ctx.Err() != nil {
			break
		}
		p.logger.Warn("event listener disconnected", "channel", channel, "error", err, "retry_in", backoff)
		select {
		case <-time.After(backoff):
		case <-p.ctx.Done():
		}
		backoff = min(backoff*2, 30*time.Second)
	}
	p.dropAll(channel)
}

// listenerDown 在 LISTEN 中断后调用。中断前已返回的订阅者可能漏掉通知，关闭它们以便重新订阅并从积压续传；还在等待 LISTEN
// 生效的订阅者尚未读取积压，保留并继续等待下一次 LISTEN。
func (p *Postgres) listenerDown(channel string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.ready[channel]:
	default:
		return
	}
	p.ready[channel] = make(chan struct{})
	for ch := range p.subs[channel] {
		delete(p.subs[channel], ch)
		close(ch)
	}
}

func (p *Postgres) listenOnce(channel string) error {
	pc, err := p.pool.Acquire(p.ctx)
	if err != nil {
		return fmt.Errorf("acquire listener connection: %w", err)
	}
	conn := pc.Hijack() // 该连接只用于 LISTEN，结束时关闭，不归还连接池
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	if _, err := conn.Exec(p.ctx, "LISTEN "+pgx.Identifier{channel}.Sanitize()); err != nil {
		return fmt.Errorf("listen %s: %w", channel, err)
	}
	p.mu.Lock()
	close(p.ready[channel])
	p.mu.Unlock()
	for {
		n, err := conn.WaitForNotification(p.ctx)
		if err != nil {
			return err
		}
		p.dispatch(channel, []byte(n.Payload))
	}
}

func validChannel(s string) bool {
	if s == "" || len(s) > 63 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}
