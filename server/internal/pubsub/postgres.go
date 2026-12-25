package pubsub

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const subscriberBuffer = 4096

type postgresSub struct {
	ch    chan []byte
	alive atomic.Bool
	stop  func() bool
}

func (s *postgresSub) Events() <-chan []byte { return s.ch }

func (s *postgresSub) Alive() bool { return s.alive.Load() }

func (s *postgresSub) close() func() bool {
	s.alive.Store(false)
	close(s.ch)
	return s.stop
}

type Postgres struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
	ctx    context.Context //nolint:containedctx // lifecycle context created in NewPostgres and cancelled in Close
	cancel context.CancelFunc

	mu        sync.RWMutex
	listening map[string]bool
	ready     map[string]chan struct{}
	subs      map[string]map[chan []byte]*postgresSub
	wg        sync.WaitGroup
}

func NewPostgres(pool *pgxpool.Pool, logger *slog.Logger) *Postgres {
	ctx, cancel := context.WithCancel(context.Background())
	return &Postgres{
		pool: pool, logger: logger, ctx: ctx, cancel: cancel,
		listening: map[string]bool{}, ready: map[string]chan struct{}{}, subs: map[string]map[chan []byte]*postgresSub{},
	}
}

var (
	_ PubSub  = (*Postgres)(nil)
	_ LiveBus = (*Postgres)(nil)
)

func (p *Postgres) Close() {
	p.mu.Lock()
	p.cancel()
	p.mu.Unlock()
	p.wg.Wait()
}

func (p *Postgres) Publish(ctx context.Context, channel, payload string) error {
	if !validChannel(channel) {
		return fmt.Errorf("invalid channel name %q", channel)
	}
	if _, err := p.pool.Exec(ctx, "SELECT pg_notify($1, $2)", channel, payload); err != nil {
		return fmt.Errorf("notify %s: %w", channel, err)
	}
	return nil
}

func (p *Postgres) Subscribe(ctx context.Context, channel string) (<-chan []byte, error) {
	sub, err := p.SubscribeLive(ctx, channel)
	if err != nil {
		return nil, err
	}
	return sub.Events(), nil
}

func (p *Postgres) SubscribeLive(ctx context.Context, channel string) (Subscription, error) {
	if !validChannel(channel) {
		return nil, fmt.Errorf("invalid channel name %q", channel)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ch := make(chan []byte, subscriberBuffer)
	sub := &postgresSub{ch: ch}
	sub.alive.Store(true)

	p.mu.Lock()
	if p.ctx.Err() != nil {
		p.mu.Unlock()
		sub.alive.Store(false)
		return nil, ErrBusClosed
	}
	if p.subs[channel] == nil {
		p.subs[channel] = map[chan []byte]*postgresSub{}
	}
	stopCtx := context.AfterFunc(ctx, func() {
		p.drop(channel, ch)
	})
	stopBus := context.AfterFunc(p.ctx, func() {
		p.drop(channel, ch)
	})
	sub.stop = func() bool {
		stoppedCtx := stopCtx()
		stoppedBus := stopBus()
		return stoppedCtx && stoppedBus
	}
	p.subs[channel][ch] = sub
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
	select {
	case <-ready:
		return sub, nil
	case <-ctx.Done():
		p.drop(channel, ch)
		return nil, ctx.Err()
	case <-p.ctx.Done():
		p.drop(channel, ch)
		return nil, ErrBusClosed
	}
}

func (p *Postgres) drop(channel string, ch chan []byte) {
	var stop func() bool
	p.mu.Lock()
	if sub, ok := p.subs[channel][ch]; ok {
		delete(p.subs[channel], ch)
		stop = sub.close()
	}
	p.mu.Unlock()
	if stop != nil {
		stop()
	}
}

func (p *Postgres) dropAll(channel string) {
	var stops []func() bool
	p.mu.Lock()
	for ch, sub := range p.subs[channel] {
		delete(p.subs[channel], ch)
		if stop := sub.close(); stop != nil {
			stops = append(stops, stop)
		}
	}
	p.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
}

func (p *Postgres) dispatch(channel string, payload []byte) {
	var overflow []chan []byte
	p.mu.RLock()
	for ch, sub := range p.subs[channel] {
		select {
		case ch <- payload:
		default:
			sub.alive.Store(false)
			overflow = append(overflow, ch)
		}
	}
	p.mu.RUnlock()
	if len(overflow) == 0 {
		return
	}
	var stops []func() bool
	p.mu.Lock()
	for _, ch := range overflow {
		if sub, ok := p.subs[channel][ch]; ok {
			delete(p.subs[channel], ch)
			if stop := sub.close(); stop != nil {
				stops = append(stops, stop)
			}
		}
	}
	p.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
}

func (p *Postgres) listen(channel string) {
	defer p.wg.Done()
	backoff := time.Second
	for p.ctx.Err() == nil {
		established, err := p.listenOnce(channel)
		p.listenerDown(channel)
		if p.ctx.Err() != nil {
			break
		}
		if established {
			backoff = time.Second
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

func (p *Postgres) listenerDown(channel string) {
	var stops []func() bool
	p.mu.Lock()
	select {
	case <-p.ready[channel]:
	default:
		p.mu.Unlock()
		return
	}
	p.ready[channel] = make(chan struct{})
	for ch, sub := range p.subs[channel] {
		delete(p.subs[channel], ch)
		if stop := sub.close(); stop != nil {
			stops = append(stops, stop)
		}
	}
	p.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
}

func (p *Postgres) listenOnce(channel string) (bool, error) {
	pc, err := p.pool.Acquire(p.ctx)
	if err != nil {
		return false, fmt.Errorf("acquire listener connection: %w", err)
	}
	conn := pc.Hijack()
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	if _, err := conn.Exec(p.ctx, "LISTEN "+pgx.Identifier{channel}.Sanitize()); err != nil {
		return false, fmt.Errorf("listen %s: %w", channel, err)
	}
	p.mu.Lock()
	close(p.ready[channel])
	p.mu.Unlock()
	for {
		n, err := conn.WaitForNotification(p.ctx)
		if err != nil {
			return true, err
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
