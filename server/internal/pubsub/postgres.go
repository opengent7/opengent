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

const subscriberBuffer = 256

type Postgres struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
	ctx    context.Context //nolint:containedctx // lifecycle context created in NewPostgres and cancelled in Close
	cancel context.CancelFunc

	mu        sync.Mutex
	listening map[string]bool
	ready     map[string]chan struct{}
	subs      map[string]map[chan []byte]struct{}
	wg        sync.WaitGroup
}

func NewPostgres(pool *pgxpool.Pool, logger *slog.Logger) *Postgres {
	ctx, cancel := context.WithCancel(context.Background())
	return &Postgres{
		pool: pool, logger: logger, ctx: ctx, cancel: cancel,
		listening: map[string]bool{}, ready: map[string]chan struct{}{}, subs: map[string]map[chan []byte]struct{}{},
	}
}

var _ PubSub = (*Postgres)(nil)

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

func (p *Postgres) drop(channel string, ch chan []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.subs[channel][ch]; ok {
		delete(p.subs[channel], ch)
		close(ch)
	}
}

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
