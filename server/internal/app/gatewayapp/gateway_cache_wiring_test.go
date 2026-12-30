package gatewayapp

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/pubsub"
	"github.com/opengent7/opengent/server/internal/service"
)

type stubGatewayBus struct {
	mu     sync.Mutex
	closed bool
	subs   []chan []byte
}

func (b *stubGatewayBus) Subscribe(ctx context.Context, _ string) (<-chan []byte, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, pubsub.ErrBusClosed
	}
	ch := make(chan []byte, 16)
	b.subs = append(b.subs, ch)
	b.mu.Unlock()
	go func() {
		<-ctx.Done()
		b.mu.Lock()
		for i, c := range b.subs {
			if c == ch {
				b.subs = append(b.subs[:i], b.subs[i+1:]...)
				close(c)
				break
			}
		}
		b.mu.Unlock()
	}()
	return ch, nil
}

func (b *stubGatewayBus) closeBus() {
	b.mu.Lock()
	b.closed = true
	subs := b.subs
	b.subs = nil
	b.mu.Unlock()
	for _, ch := range subs {
		close(ch)
	}
}

func (b *stubGatewayBus) dropAll() {
	b.mu.Lock()
	subs := b.subs
	b.subs = nil
	b.mu.Unlock()
	for _, ch := range subs {
		close(ch)
	}
}

func testGatewayConfigAndCA(t *testing.T) (*config.Gateway, *pki.CA) {
	t.Helper()
	ca, _, _, err := pki.GenerateCA("test-ca", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	rawKey := make([]byte, 32)
	if _, err := rand.Read(rawKey); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Gateway{
		Tunnel:  config.Tunnel{ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: base64.StdEncoding.EncodeToString(rawKey)},
	}
	return cfg, ca
}

func TestNewCredentialProxyFailClosedWithoutPubSub(t *testing.T) {
	cfg, ca := testGatewayConfigAndCA(t)
	proxy, err := NewCredentialProxy(cfg, nil, ca, clock.Real{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewCredentialProxy: %v", err)
	}
	defer func() { _ = proxy.Close(context.Background()) }()

	creds, ok := proxy.Resolver.(*service.CredentialService)
	if !ok {
		t.Fatalf("expected *service.CredentialService, got %T", proxy.Resolver)
	}
	if creds.PubSubLive() {
		t.Fatal("NewCredentialProxy without pubsub must not mark pubsub live")
	}
}

func TestNewCredentialProxyWithPubSubLifecycle(t *testing.T) {
	cfg, ca := testGatewayConfigAndCA(t)
	bus := &stubGatewayBus{}
	proxy, err := NewCredentialProxyWithPubSub(cfg, nil, ca, clock.Real{}, bus, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewCredentialProxyWithPubSub: %v", err)
	}
	creds := proxy.Resolver.(*service.CredentialService)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := creds.WaitPubSubReady(ctx); err != nil {
		t.Fatalf("WaitPubSubReady: %v", err)
	}
	if !creds.PubSubLive() {
		t.Fatal("expected PubSubLive() == true after Subscribe")
	}

	bus.dropAll()
	if err := proxy.Close(context.Background()); err != nil {
		t.Fatalf("proxy.Close: %v", err)
	}
	if creds.PubSubLive() {
		t.Fatal("expected PubSubLive() == false after Close")
	}
}

func TestNewModelKeyEntryFailClosedAndPubSubLifecycle(t *testing.T) {
	cfg, ca := testGatewayConfigAndCA(t)
	cfg.ModelGateway.Enabled = true
	bus := &stubGatewayBus{}
	proxy, err := NewCredentialProxyWithPubSub(cfg, nil, ca, clock.Real{}, bus, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewCredentialProxyWithPubSub: %v", err)
	}
	defer func() { _ = proxy.Close(context.Background()) }()

	hNoPub, err := NewModelKeyEntry(cfg.ModelGateway, proxy, nil, clock.Real{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewModelKeyEntry: %v", err)
	}
	entryNoPub, ok := hNoPub.(*gateway.ModelKeyEntry)
	if !ok {
		t.Fatalf("expected *gateway.ModelKeyEntry, got %T", hNoPub)
	}
	vkNoPub, ok := entryNoPub.Keys.(*service.ModelVirtualKeyAuthService)
	if !ok {
		t.Fatalf("expected *service.ModelVirtualKeyAuthService, got %T", entryNoPub.Keys)
	}
	if vkNoPub.PubSubLive() {
		t.Fatal("NewModelKeyEntry without pubsub must remain fail-closed")
	}

	var closers []func()
	hWithPub, err := newModelKeyEntryWithLimiters(cfg.ModelGateway, proxy, nil, clock.Real{}, nil, bus, func(fn func()) {
		closers = append(closers, fn)
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewModelKeyEntryWithPubSub: %v", err)
	}
	vkWithPub := hWithPub.(*gateway.ModelKeyEntry).Keys.(*service.ModelVirtualKeyAuthService)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := vkWithPub.WaitPubSubReady(ctx); err != nil {
		t.Fatalf("WaitPubSubReady: %v", err)
	}
	if !vkWithPub.PubSubLive() {
		t.Fatal("expected virtual key cache PubSubLive() == true")
	}
	if len(closers) != 1 {
		t.Fatalf("expected 1 registered closer, got %d", len(closers))
	}
	closers[0]()
	if vkWithPub.PubSubLive() {
		t.Fatal("expected virtual key cache PubSubLive() == false after close")
	}

	bus2 := &stubGatewayBus{}
	hNoCloser, err := newModelKeyEntryWithLimiters(cfg.ModelGateway, proxy, nil, clock.Real{}, nil, bus2, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewModelKeyEntryWithPubSub nil closer: %v", err)
	}
	vkNoCloser := hNoCloser.(*gateway.ModelKeyEntry).Keys.(*service.ModelVirtualKeyAuthService)
	if err := vkNoCloser.WaitPubSubReady(ctx); err != nil {
		t.Fatalf("WaitPubSubReady bus2: %v", err)
	}
	bus2.closeBus()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && vkNoCloser.PubSubLive() {
		time.Sleep(5 * time.Millisecond)
	}
	if vkNoCloser.PubSubLive() {
		t.Fatal("expected virtual key cache to exit cleanly when bus closes without onClose")
	}
}
