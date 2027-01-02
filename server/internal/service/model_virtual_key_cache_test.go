package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pubsub"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type vkTestBus struct {
	mu       sync.Mutex
	subs     []chan []byte
	failNext bool
}

func (b *vkTestBus) Subscribe(ctx context.Context, _ string) (<-chan []byte, error) {
	b.mu.Lock()
	if b.failNext {
		b.failNext = false
		b.mu.Unlock()
		return nil, errors.New("pubsub unavailable")
	}
	ch := make(chan []byte, 64)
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

func (b *vkTestBus) publish(payload string) {
	b.mu.Lock()
	subs := append([]chan []byte(nil), b.subs...)
	b.mu.Unlock()
	for _, ch := range subs {
		ch <- []byte(payload)
	}
}

func (b *vkTestBus) dropAll() {
	b.mu.Lock()
	subs := b.subs
	b.subs = nil
	b.mu.Unlock()
	for _, ch := range subs {
		close(ch)
	}
}

type vkAuthRowData struct {
	row sqlc.GetModelVirtualKeyAuthByIDRow
}

type vkMockStore struct {
	mu            sync.RWMutex
	rows          map[string]vkAuthRowData
	auditGlobal   bool
	rawMGSettings []byte
	poolSem       chan struct{}

	onBeforeRow func(keyID string)

	dbAuthReads  atomic.Int64
	auditInserts atomic.Int64
	scopeCalls   atomic.Int64
	batchCalls   atomic.Int64
}

func newVKMockStore(poolSize int) *vkMockStore {
	var sem chan struct{}
	if poolSize > 0 {
		sem = make(chan struct{}, poolSize)
	}
	return &vkMockStore{
		rows:    make(map[string]vkAuthRowData),
		poolSem: sem,
	}
}

func (m *vkMockStore) addKey(tenantID, projectID, userID string, now time.Time) (keyID, token string) {
	keyID = ids.New(ids.ModelVirtualKey)
	tok, hash, _, err := auth.NewVirtualKeyToken(keyID)
	if err != nil {
		panic(err)
	}
	secPolicy, _ := json.Marshal(map[string]any{"allow_model_virtual_keys": true})
	m.mu.Lock()
	m.rows[keyID] = vkAuthRowData{
		row: sqlc.GetModelVirtualKeyAuthByIDRow{
			ID:               keyID,
			TenantID:         tenantID,
			UserID:           userID,
			ProjectID:        projectID,
			RouteGroupIds:    []string{"rg_1"},
			ModelPatterns:    []string{"claude-*"},
			SecretHash:       hash,
			ExpiresAt:        pgtype.Timestamptz{Time: now.Add(24 * time.Hour), Valid: true},
			TenantStatus:     domain.TenantActive,
			SecurityPolicy:   secPolicy,
			ProjectStatus:    domain.ProjectActive,
			UserStatus:       "active",
			MembershipStatus: "active",
			InProject:        true,
		},
	}
	m.mu.Unlock()
	return keyID, tok
}

func (m *vkMockStore) mutateKey(keyID string, fn func(*sqlc.GetModelVirtualKeyAuthByIDRow)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.rows[keyID]
	fn(&d.row)
	m.rows[keyID] = d
}

func (m *vkMockStore) withPool(ctx context.Context, fn func() error) error {
	if m.poolSem != nil {
		select {
		case m.poolSem <- struct{}{}:
			defer func() { <-m.poolSem }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fn()
}

func (m *vkMockStore) queries() *sqlc.Queries {
	return sqlc.New(mockExecQueryDB{
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			if strings.Contains(query, "-- name: InsertAuditLog ") {
				m.auditInserts.Add(1)
			}
			return pgconn.CommandTag{}, nil
		},
		queryRow: func(query string, args ...any) pgx.Row {
			if strings.Contains(query, "-- name: GetModelVirtualKeyAuthByID ") {
				keyID := args[0].(string)
				m.dbAuthReads.Add(1)
				m.mu.RLock()
				hook := m.onBeforeRow
				m.mu.RUnlock()
				if hook != nil {
					hook(keyID)
				}
				m.mu.RLock()
				d, ok := m.rows[keyID]
				auditOn := m.auditGlobal
				rawMG := m.rawMGSettings
				m.mu.RUnlock()
				if !ok {
					return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
				}
				mgBytes := []byte(`{}`)
				if len(rawMG) > 0 {
					mgBytes = rawMG
				} else if auditOn {
					mgBytes = []byte(`{"audit_virtual_key_requests":true}`)
				}
				row := d.row
				row.ModelGatewaySettings = mgBytes
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = row.ID
					*dest[1].(*string) = row.TenantID
					*dest[2].(*string) = row.UserID
					*dest[3].(*string) = row.ProjectID
					*dest[4].(*string) = row.InstanceID
					*dest[5].(*[]string) = append([]string(nil), row.RouteGroupIds...)
					*dest[6].(*[]string) = append([]string(nil), row.ModelPatterns...)
					*dest[7].(*string) = row.SecretHash
					*dest[8].(*pgtype.Timestamptz) = row.ExpiresAt
					*dest[9].(*pgtype.Timestamptz) = row.RevokedAt
					*dest[10].(*pgtype.Timestamptz) = row.LastUsedAt
					*dest[11].(*pgtype.Numeric) = row.BudgetUsdDaily
					*dest[12].(*pgtype.Numeric) = row.BudgetUsdMonthly
					*dest[13].(*pgtype.Int8) = row.BudgetTokensDaily
					*dest[14].(*pgtype.Int4) = row.MaxConcurrency
					*dest[15].(*string) = row.TenantStatus
					*dest[16].(*[]byte) = append([]byte(nil), row.SecurityPolicy...)
					*dest[17].(*string) = row.ProjectStatus
					*dest[18].(*string) = row.UserStatus
					*dest[19].(*string) = row.MembershipStatus
					*dest[20].(*bool) = row.InProject
					*dest[21].(*bool) = row.InstanceFound
					*dest[22].(*string) = row.InstanceState
					*dest[23].(*string) = row.InstanceOwnerID
					*dest[24].(*string) = row.InstanceProjectID
					*dest[25].(*[]byte) = append([]byte(nil), row.ModelGatewaySettings...)
					return nil
				}}
			}
			return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
		},
	})
}

func (m *vkMockStore) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return m.WithScope(ctx, store.Scope{}, fn)
}

func (m *vkMockStore) WithScope(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	m.scopeCalls.Add(1)
	return m.withPool(ctx, func() error { return fn(m.queries()) })
}

func (m *vkMockStore) WithScopeTx(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	m.scopeCalls.Add(1)
	return m.withPool(ctx, func() error { return fn(m.queries(), nil) })
}

func (m *vkMockStore) WithScopeReadBatch(ctx context.Context, _ store.Scope, steps ...func(*sqlc.Queries) error) error {
	m.batchCalls.Add(1)
	return m.withPool(ctx, func() error {
		q := m.queries()
		for _, step := range steps {
			if err := step(q); err != nil {
				return err
			}
		}
		return nil
	})
}

func (m *vkMockStore) Queries() *sqlc.Queries {
	return m.queries()
}

type vkMutableClock struct {
	mu  sync.RWMutex
	now time.Time
}

func (c *vkMutableClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

func (c *vkMutableClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestModelVirtualKeyAuthFailClosedWithoutPubSub(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	st := newVKMockStore(0)
	_, tok := st.addKey("tnt_1", "prj_1", "usr_1", now)

	svc := NewModelVirtualKeyAuthService(st, fixedClock(now), slog.New(slog.DiscardHandler))
	defer func() { _ = svc.Close() }()

	for i := range 3 {
		if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); err != nil {
			t.Fatalf("call %d failed: %v", i, err)
		}
	}
	if got := st.dbAuthReads.Load(); got != 3 {
		t.Fatalf("without pubsub, expected 3 DB reads (fail-closed bypass), got %d", got)
	}

	svc.AttachPubSub(nil, slog.New(slog.DiscardHandler))
	if svc.PubSubLive() {
		t.Fatal("nil bus must never mark PubSubLive")
	}
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); err != nil {
		t.Fatalf("call after nil bus failed: %v", err)
	}
	if got := st.dbAuthReads.Load(); got != 4 {
		t.Fatalf("expected 4 DB reads after nil bus, got %d", got)
	}
}

func TestModelVirtualKeyAuthPubSubCacheHitSecretCheckAndDisconnectFailClosed(t *testing.T) {
	clk := &vkMutableClock{now: time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)}
	st := newVKMockStore(0)
	keyID, tok := st.addKey("tnt_1", "prj_1", "usr_1", clk.Now())

	bus := &vkTestBus{}
	svc := NewModelVirtualKeyAuthService(st, clk, slog.New(slog.DiscardHandler)).WithAudit(audit.NewRecorder(clk))
	defer func() { _ = svc.Close() }()
	svc.AttachPubSub(bus, slog.New(slog.DiscardHandler))
	if err := svc.WaitPubSubReady(context.Background()); err != nil {
		t.Fatalf("WaitPubSubReady: %v", err)
	}

	caller, err := svc.AuthenticateVirtualKey(context.Background(), tok)
	if err != nil {
		t.Fatalf("cold auth failed: %v", err)
	}
	if st.dbAuthReads.Load() != 1 || st.batchCalls.Load() != 1 {
		t.Fatalf("expected 1 DB read via batch, got reads=%d batch=%d", st.dbAuthReads.Load(), st.batchCalls.Load())
	}

	svc.cacheMu.Lock()
	entry := svc.cache[keyID]
	if entry == nil {
		svc.cacheMu.Unlock()
		t.Fatal("expected cache entry to be populated")
	}
	if entry.secretHash == tok || strings.Contains(entry.secretHash, tok) {
		svc.cacheMu.Unlock()
		t.Fatal("plaintext virtual key token must NEVER be stored in cache")
	}
	svc.cacheMu.Unlock()

	caller.RouteGroupIDs[0] = "mutated"
	caller.ModelPatterns[0] = "mutated"

	caller2, err := svc.AuthenticateVirtualKey(context.Background(), tok)
	if err != nil {
		t.Fatalf("warm auth failed: %v", err)
	}
	if st.dbAuthReads.Load() != 1 {
		t.Fatalf("warm cache hit must not hit DB, got reads=%d", st.dbAuthReads.Load())
	}
	if caller2.RouteGroupIDs[0] != "rg_1" || caller2.ModelPatterns[0] != "claude-*" {
		t.Fatalf("cache entry was mutated via returned slice: %+v", caller2)
	}

	badTok, _, _, err := auth.NewVirtualKeyToken(keyID)
	if err != nil {
		t.Fatalf("NewVirtualKeyToken wrong secret: %v", err)
	}
	if _, ok := auth.ParseVirtualKeyToken(badTok); !ok {
		t.Fatalf("expected format-valid bad token")
	}
	denyScopesBefore := st.scopeCalls.Load()
	if _, err := svc.AuthenticateVirtualKey(context.Background(), badTok); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("wrong secret on cached key: got %v, want ErrVirtualKeyDenied", err)
	}
	if st.scopeCalls.Load() != denyScopesBefore+1 {
		t.Fatalf("format-valid wrong secret must reach constant-time VirtualKeyMatches + recordDeny, scopeCalls=%d want %d", st.scopeCalls.Load(), denyScopesBefore+1)
	}
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); err != nil {
		t.Fatalf("valid token after bad secret probe failed: %v", err)
	}
	if st.dbAuthReads.Load() != 1 {
		t.Fatalf("bad secret probe must not evict valid cache entry, got reads=%d", st.dbAuthReads.Load())
	}

	st.mutateKey(keyID, func(r *sqlc.GetModelVirtualKeyAuthByIDRow) {
		r.RevokedAt = pgtype.Timestamptz{Time: clk.Now(), Valid: true}
	})
	bus.publish("tnt_1")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		svc.cacheMu.Lock()
		_, stillThere := svc.cache[keyID]
		svc.cacheMu.Unlock()
		if !stillThere {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("revoked key after pubsub notify: got %v, want ErrVirtualKeyDenied", err)
	}
	if st.dbAuthReads.Load() != 2 {
		t.Fatalf("expected 2 DB reads after invalidation, got %d", st.dbAuthReads.Load())
	}

	st.mutateKey(keyID, func(r *sqlc.GetModelVirtualKeyAuthByIDRow) {
		r.RevokedAt = pgtype.Timestamptz{}
	})
	st.mu.Lock()
	st.auditGlobal = true
	st.mu.Unlock()
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); err != nil {
		t.Fatalf("re-enabled auth failed: %v", err)
	}
	scopeBefore := st.scopeCalls.Load()
	auditsBefore := st.auditInserts.Load()
	if auditsBefore != 1 {
		t.Fatalf("expected 1 audit insert on miss, got %d", auditsBefore)
	}
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); err != nil {
		t.Fatalf("audited cache hit failed: %v", err)
	}
	if st.auditInserts.Load() != auditsBefore+1 {
		t.Fatalf("expected direct audit insert on cache hit, got %d", st.auditInserts.Load())
	}
	if st.scopeCalls.Load() != scopeBefore {
		t.Fatalf("direct audit must not open WithScope tx: before=%d after=%d", scopeBefore, st.scopeCalls.Load())
	}

	st.mutateKey(keyID, func(r *sqlc.GetModelVirtualKeyAuthByIDRow) {
		r.TenantStatus = domain.TenantSuspended
	})
	bus.mu.Lock()
	bus.failNext = true
	bus.mu.Unlock()
	bus.dropAll()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && svc.PubSubLive() {
		time.Sleep(5 * time.Millisecond)
	}
	if svc.PubSubLive() {
		t.Fatal("expected PubSubLive()==false after disconnect")
	}
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("suspended tenant during pubsub disconnect must be denied immediately, got %v", err)
	}
}

func TestModelVirtualKeyAuthEpochFencePreventsStaleWriteback(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	st := newVKMockStore(0)
	keyA, tokA := st.addKey("tnt_a", "prj_a", "usr_a", now)
	keyB, tokB := st.addKey("tnt_b", "prj_b", "usr_b", now)

	svc := NewModelVirtualKeyAuthService(st, fixedClock(now), slog.New(slog.DiscardHandler))
	defer func() { _ = svc.Close() }()
	svc.EnableSingleProcessCache()

	if _, err := svc.AuthenticateVirtualKey(context.Background(), tokB); err != nil {
		t.Fatal(err)
	}

	st.mu.Lock()
	st.onBeforeRow = func(k string) {
		if k == keyA {
			svc.InvalidateTenant("tnt_a")
		}
	}
	st.mu.Unlock()

	if _, err := svc.AuthenticateVirtualKey(context.Background(), tokA); err != nil {
		t.Fatal(err)
	}
	svc.cacheMu.Lock()
	_, cachedA := svc.cache[keyA]
	_, cachedB := svc.cache[keyB]
	svc.cacheMu.Unlock()
	if cachedA {
		t.Fatal("in-flight DB read raced with InvalidateTenant(tnt_a) and MUST NOT populate cache")
	}
	if !cachedB {
		t.Fatal("InvalidateTenant(tnt_a) must NOT evict unrelated tenant tnt_b")
	}
}

func TestModelVirtualKeyAuthBadCondition10kKeys1kTenants200Goroutines(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	st := newVKMockStore(9)
	bus := &vkTestBus{}
	svc := NewModelVirtualKeyAuthService(st, fixedClock(now), slog.New(slog.DiscardHandler))
	defer func() { _ = svc.Close() }()
	svc.AttachPubSub(bus, slog.New(slog.DiscardHandler))
	if err := svc.WaitPubSubReady(context.Background()); err != nil {
		t.Fatalf("WaitPubSubReady: %v", err)
	}

	const (
		numTenants = 1000
		numKeys    = 10_000
	)
	tokens := make([]string, numKeys)
	keyIDs := make([]string, numKeys)
	for i := range numKeys {
		tid := fmt.Sprintf("tnt_%04d", i%numTenants)
		kid, tok := st.addKey(tid, "prj_1", "usr_1", now)
		keyIDs[i] = kid
		tokens[i] = tok
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 200)
	for g := range 200 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for round := range 2 {
				for idx := worker; idx < numKeys; idx += 200 {
					c, err := svc.AuthenticateVirtualKey(context.Background(), tokens[idx])
					if err != nil {
						errCh <- fmt.Errorf("worker %d round %d idx %d: %w", worker, round, idx, err)
						return
					}
					if c.VirtualKeyID != keyIDs[idx] {
						errCh <- fmt.Errorf("wrong key id: got %s want %s", c.VirtualKeyID, keyIDs[idx])
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	if got := st.dbAuthReads.Load(); got != numKeys {
		t.Fatalf("expected exactly %d DB reads for 20k auths across 10k keys, got %d", numKeys, got)
	}

	for i := 42; i < numKeys; i += numTenants {
		st.mutateKey(keyIDs[i], func(r *sqlc.GetModelVirtualKeyAuthByIDRow) {
			r.RevokedAt = pgtype.Timestamptz{Time: now, Valid: true}
		})
	}
	bus.publish("tnt_0042")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		svc.cacheMu.Lock()
		n := len(svc.cacheByTenant["tnt_0042"])
		svc.cacheMu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for i := 42; i < numKeys; i += numTenants {
		if _, err := svc.AuthenticateVirtualKey(context.Background(), tokens[i]); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
			t.Fatalf("revoked key %s in tnt_0042 was not immediately denied: %v", keyIDs[i], err)
		}
	}
}

func TestModelVirtualKeyAuthBadCondition100kUnknownAndMalformedKeys(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	st := newVKMockStore(9)
	svc := NewModelVirtualKeyAuthService(st, fixedClock(now), slog.New(slog.DiscardHandler))
	defer func() { _ = svc.Close() }()
	svc.EnableSingleProcessCache()

	for i := range 50_000 {
		if _, err := svc.AuthenticateVirtualKey(context.Background(), fmt.Sprintf("ogvk.bad_%d.secret", i)); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
			t.Fatalf("malformed key %d: got %v", i, err)
		}
	}
	if st.dbAuthReads.Load() != 0 {
		t.Fatalf("malformed keys must not hit DB, got %d reads", st.dbAuthReads.Load())
	}

	var lastTok string
	for range 50_000 {
		kid := ids.New(ids.ModelVirtualKey)
		tok, _, _, err := auth.NewVirtualKeyToken(kid)
		if err != nil {
			t.Fatalf("NewVirtualKeyToken: %v", err)
		}
		lastTok = tok
		if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
			t.Fatalf("unknown key: got %v", err)
		}
	}

	if got := st.dbAuthReads.Load(); got != 50_000 {
		t.Fatalf("format-valid unknown tokens must exercise DB miss path, got reads=%d want 50000", got)
	}

	svc.mu.Lock()
	unknownLen := len(svc.unknown)
	svc.mu.Unlock()
	svc.cacheMu.Lock()
	cacheLen := len(svc.cache)
	svc.cacheMu.Unlock()

	if unknownLen == 0 || unknownLen > maxUnknownKeys {
		t.Fatalf("unknown negative cache out of bounds: %d (want 1..%d)", unknownLen, maxUnknownKeys)
	}
	if cacheLen != 0 {
		t.Fatalf("unknown keys must never populate positive auth cache, got %d", cacheLen)
	}
	if _, err := svc.AuthenticateVirtualKey(context.Background(), lastTok); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("re-probe of cached unknown key: got %v", err)
	}
	if got := st.dbAuthReads.Load(); got != 50_000 {
		t.Fatalf("cached unknown key re-probe must not hit DB, got reads=%d", got)
	}
}

type liveBacklogSub struct {
	ch    chan []byte
	alive atomic.Bool
}

func (s *liveBacklogSub) Events() <-chan []byte { return s.ch }
func (s *liveBacklogSub) Alive() bool           { return s.alive.Load() }

type liveBacklogBus struct {
	mu  sync.Mutex
	sub *liveBacklogSub
}

func (b *liveBacklogBus) Subscribe(_ context.Context, _ string) (<-chan []byte, error) {
	return nil, errors.New("unexpected non-live Subscribe")
}

func (b *liveBacklogBus) SubscribeLive(_ context.Context, _ string) (pubsub.Subscription, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sub != nil {
		return nil, pubsub.ErrBusClosed
	}
	s := &liveBacklogSub{ch: make(chan []byte, 4096)}
	s.alive.Store(true)
	b.sub = s
	return s, nil
}

func TestModelVirtualKeyAuthFailClosedImmediatelyOnBufferedBacklogDisconnect(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	st := newVKMockStore(0)
	keyID, tok := st.addKey("tnt_1", "prj_1", "usr_1", now)

	consumerPaused := make(chan struct{})
	releaseConsumer := make(chan struct{})
	var pauseOnce sync.Once

	bus := &liveBacklogBus{}
	svc := NewModelVirtualKeyAuthService(st, fixedClock(now), slog.New(slog.DiscardHandler))
	svc.testBeforeHandlePubSub = func() {
		pauseOnce.Do(func() {
			close(consumerPaused)
			<-releaseConsumer
		})
	}
	defer func() {
		close(releaseConsumer)
		_ = svc.Close()
	}()
	svc.AttachPubSub(bus, slog.New(slog.DiscardHandler))
	if err := svc.WaitPubSubReady(context.Background()); err != nil {
		t.Fatalf("WaitPubSubReady: %v", err)
	}

	if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); err != nil {
		t.Fatalf("warm auth: %v", err)
	}
	if st.dbAuthReads.Load() != 1 {
		t.Fatalf("want 1 DB read, got %d", st.dbAuthReads.Load())
	}

	st.mutateKey(keyID, func(r *sqlc.GetModelVirtualKeyAuthByIDRow) {
		r.RevokedAt = pgtype.Timestamptz{Time: now, Valid: true}
	})

	bus.mu.Lock()
	sub := bus.sub
	bus.mu.Unlock()

	sub.ch <- []byte("tnt_pause_trigger")
	select {
	case <-consumerPaused:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pubsub consumer to pause")
	}

	for range cap(sub.ch) {
		sub.ch <- []byte("tnt_unrelated")
	}
	if got := len(sub.ch); got != cap(sub.ch) {
		t.Fatalf("expected full unread backlog (%d), got %d", cap(sub.ch), got)
	}

	sub.alive.Store(false)
	close(sub.ch)

	if got := len(sub.ch); got != cap(sub.ch) {
		t.Fatalf("expected unread backlog (%d) before consumer resumes, got %d", cap(sub.ch), got)
	}
	if svc.PubSubLive() {
		t.Fatal("PubSubLive must immediately return false when live sub health drops, even with 4096 unread messages")
	}
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("VERY NEXT auth after alive=false + close(ch) must immediately bypass cache and see revocation, got %v", err)
	}
	if st.dbAuthReads.Load() != 2 {
		t.Fatalf("expected immediate DB bypass read, got %d", st.dbAuthReads.Load())
	}
}

func TestModelVirtualKeyAuthPubSubLoopExitsCleanlyOnErrBusClosed(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	st := newVKMockStore(0)

	bus := &liveBacklogBus{}
	svc := NewModelVirtualKeyAuthService(st, fixedClock(now), slog.New(slog.DiscardHandler))
	svc.AttachPubSub(bus, slog.New(slog.DiscardHandler))
	if err := svc.WaitPubSubReady(context.Background()); err != nil {
		t.Fatalf("WaitPubSubReady: %v", err)
	}

	svc.pubsubMu.Lock()
	done := svc.pubsubDone
	svc.pubsubMu.Unlock()
	if done == nil {
		t.Fatal("expected non-nil pubsubDone channel")
	}

	bus.mu.Lock()
	sub := bus.sub
	bus.mu.Unlock()
	sub.alive.Store(false)
	close(sub.ch)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("runPubSubLoop did not exit cleanly after ErrBusClosed without Close()")
	}
	if svc.PubSubLive() {
		t.Fatal("expected PubSubLive() == false after bus closed")
	}
}

type structValsRow struct {
	vals []any
	err  error
}

func (r structValsRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(r.vals[i]))
	}
	return nil
}

func structFieldValues(v any) []any {
	rv := reflect.ValueOf(v)
	out := make([]any, rv.NumField())
	for i := range rv.NumField() {
		out[i] = rv.Field(i).Interface()
	}
	return out
}

type nodeEphemeralReclaimMockStore struct {
	Store
	mu         sync.Mutex
	inst       sqlc.AgentInstance
	lease      sqlc.EphemeralInstanceLease
	pgNotified bool
}

func (m *nodeEphemeralReclaimMockStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	q := sqlc.New(mockExecQueryDB{
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			if strings.Contains(query, "pg_notify") {
				m.mu.Lock()
				m.pgNotified = true
				m.mu.Unlock()
			}
			return pgconn.CommandTag{}, nil
		},
		queryRow: func(query string, _ ...any) pgx.Row {
			m.mu.Lock()
			defer m.mu.Unlock()
			switch {
			case strings.Contains(query, "-- name: GetActivePurgeOperation "):
				return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
			case strings.Contains(query, "-- name: LockInstance "):
				return structValsRow{vals: structFieldValues(m.inst)}
			case strings.Contains(query, "-- name: LockEphemeralLeaseByInstance "):
				return structValsRow{vals: structFieldValues(m.lease)}
			case strings.Contains(query, "-- name: MarkEphemeralLeasePurgedVerified "):
				m.lease.State = domain.EphemeralLeasePurged
				return structValsRow{vals: structFieldValues(m.lease)}
			case strings.Contains(query, "-- name: UpdateInstanceState "):
				m.inst.State = string(domain.StatePurged)
				return structValsRow{vals: structFieldValues(m.inst)}
			default:
				return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
			}
		},
	})
	return fn(q, nil)
}

func TestEphemeralLeaseNodeSideReclaimInvalidatesSingleProcessVirtualKeyCache(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	vkStore := newVKMockStore(0)
	keyID, tok := vkStore.addKey("tnt_node_eph", "prj_1", "usr_1", now)
	vkStore.mutateKey(keyID, func(r *sqlc.GetModelVirtualKeyAuthByIDRow) {
		r.InstanceID = "ins_node_eph"
		r.InstanceFound = true
		r.InstanceState = string(domain.StateRunning)
		r.InstanceOwnerID = "usr_1"
		r.InstanceProjectID = "prj_1"
	})

	authSvc := NewModelVirtualKeyAuthService(vkStore, fixedClock(now), slog.New(slog.DiscardHandler))
	defer func() { _ = authSvc.Close() }()
	authSvc.EnableSingleProcessCache()

	if _, err := authSvc.AuthenticateVirtualKey(context.Background(), tok); err != nil {
		t.Fatalf("warm auth failed: %v", err)
	}
	if vkStore.dbAuthReads.Load() != 1 {
		t.Fatalf("expected 1 DB read, got %d", vkStore.dbAuthReads.Load())
	}

	reclaimStore := &nodeEphemeralReclaimMockStore{
		inst: sqlc.AgentInstance{
			ID:             "ins_node_eph",
			TenantID:       "tnt_node_eph",
			ProjectID:      "prj_1",
			OwnerID:        "usr_1",
			State:          string(domain.StateDeleting),
			NodeID:         pgtype.Text{String: "nod_1", Valid: true},
			TargetID:       pgtype.Text{String: "tgt_1", Valid: true},
			DataGeneration: 1,
		},
		lease: sqlc.EphemeralInstanceLease{
			ID:                      "epl_node_1",
			TenantID:                "tnt_node_eph",
			InstanceID:              "ins_node_eph",
			OwnerKind:               domain.EphemeralOwnerRuntimeVerification,
			OwnerRefID:              "ver_1",
			State:                   domain.EphemeralLeaseDeleting,
			ProviderHandle:          "sbx_node_1",
			TargetID:                "tgt_1",
			DataGeneration:          1,
			CurrentDeleteAttemptID:  "op_node.1",
			VerifiedDeleteAttemptID: "op_node.1",
		},
	}

	sweeper := NewEphemeralLeaseSweeper(reclaimStore, nil, nil, slog.New(slog.DiscardHandler))
	vkStore.mutateKey(keyID, func(r *sqlc.GetModelVirtualKeyAuthByIDRow) {
		r.InstanceState = string(domain.StatePurged)
	})
	if _, err := sweeper.ReclaimLease(context.Background(), "tnt_node_eph", "ins_node_eph", "sbx_node_1"); err != nil {
		t.Fatalf("ReclaimLease node-side commit: %v", err)
	}
	if !reclaimStore.pgNotified {
		t.Fatal("expected CommitVerifiedEphemeralPurgeInTx to emit pg_notify")
	}

	authSvc.cacheMu.Lock()
	_, stillCached := authSvc.cache[keyID]
	authSvc.cacheMu.Unlock()
	if stillCached {
		t.Fatal("expected single-process virtual key cache to be invalidated immediately after node-side ReclaimLease")
	}
	if _, err := authSvc.AuthenticateVirtualKey(context.Background(), tok); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("expected purged bound instance key to be denied immediately, got %v", err)
	}
	if vkStore.dbAuthReads.Load() != 2 {
		t.Fatalf("expected second DB read after invalidation, got %d", vkStore.dbAuthReads.Load())
	}
}

func TestModelVirtualKeyAuthSingleflightClonesSlicesPerCaller(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	st := newVKMockStore(0)
	_, tok := st.addKey("tnt_sf", "prj_sf", "usr_sf", now)

	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	st.mu.Lock()
	st.onBeforeRow = func(string) {
		once.Do(func() { close(started) })
		<-release
	}
	st.mu.Unlock()

	svc := NewModelVirtualKeyAuthService(st, fixedClock(now), slog.New(slog.DiscardHandler))
	defer func() { _ = svc.Close() }()
	svc.EnableSingleProcessCache()

	const workers = 8
	results := make([]gateway.ModelCaller, workers)
	errsCh := make(chan error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			c, err := svc.AuthenticateVirtualKey(context.Background(), tok)
			if err != nil {
				errsCh <- err
				return
			}
			c.RouteGroupIDs[0] = fmt.Sprintf("worker_rg_%d", idx)
			c.ModelPatterns[0] = fmt.Sprintf("worker_pat_%d", idx)
			results[idx] = c
		}(i)
	}
	<-started
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errsCh)
	for err := range errsCh {
		t.Fatal(err)
	}
	if st.dbAuthReads.Load() != 1 {
		t.Fatalf("expected 1 coalesced singleflight DB read, got %d", st.dbAuthReads.Load())
	}
	for i := range workers {
		wantRG := fmt.Sprintf("worker_rg_%d", i)
		wantPat := fmt.Sprintf("worker_pat_%d", i)
		if results[i].RouteGroupIDs[0] != wantRG || results[i].ModelPatterns[0] != wantPat {
			t.Fatalf("worker %d slice corrupted by sibling singleflight caller: got (%q, %q) want (%q, %q)",
				i, results[i].RouteGroupIDs[0], results[i].ModelPatterns[0], wantRG, wantPat)
		}
	}
	after, err := svc.AuthenticateVirtualKey(context.Background(), tok)
	if err != nil {
		t.Fatalf("post-singleflight cache hit: %v", err)
	}
	if after.RouteGroupIDs[0] != "rg_1" || after.ModelPatterns[0] != "claude-*" {
		t.Fatalf("cached entry corrupted by singleflight caller mutation: %+v", after)
	}
}

func TestModelVirtualKeyAuthNegativeCacheGatingEpochFenceAndClone(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	st := newVKMockStore(0)
	svc := NewModelVirtualKeyAuthService(st, fixedClock(now), slog.New(slog.DiscardHandler))
	defer func() { _ = svc.Close() }()

	kid1 := ids.New(ids.ModelVirtualKey)
	tok1, _, _, err := auth.NewVirtualKeyToken(kid1)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := svc.AuthenticateVirtualKey(context.Background(), tok1); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
			t.Fatalf("expected ErrVirtualKeyDenied, got %v", err)
		}
	}
	if st.dbAuthReads.Load() != 2 {
		t.Fatalf("when cache is inactive (pubsub down), unknown cache must be bypassed: reads=%d want 2", st.dbAuthReads.Load())
	}
	svc.mu.Lock()
	if len(svc.unknown) != 0 {
		svc.mu.Unlock()
		t.Fatalf("when cache is inactive, unknown map must remain empty, got %d", len(svc.unknown))
	}
	svc.mu.Unlock()

	svc.EnableSingleProcessCache()

	kid2 := ids.New(ids.ModelVirtualKey)
	tok2, _, _, err := auth.NewVirtualKeyToken(kid2)
	if err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	st.onBeforeRow = func(k string) {
		if k == kid2 {
			svc.InvalidateTenant("tnt_any")
		}
	}
	st.mu.Unlock()
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tok2); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("expected ErrVirtualKeyDenied for kid2, got %v", err)
	}
	svc.mu.Lock()
	_, poisoned := svc.unknown[kid2]
	svc.mu.Unlock()
	if poisoned {
		t.Fatal("in-flight ErrNoRows after epoch bump must NOT poison unknown cache")
	}
	st.mu.Lock()
	st.onBeforeRow = nil
	st.mu.Unlock()

	kid3 := ids.New(ids.ModelVirtualKey)
	tok3, hash3, _, err := auth.NewVirtualKeyToken(kid3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tok3); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("expected ErrVirtualKeyDenied for absent kid3, got %v", err)
	}
	svc.mu.Lock()
	var storedKey string
	for k := range svc.unknown {
		if k == kid3 {
			storedKey = k
			break
		}
	}
	svc.mu.Unlock()
	if storedKey == "" {
		t.Fatal("expected kid3 to be stored in unknown cache")
	}
	tokStart := uintptr(unsafe.Pointer(unsafe.StringData(tok3))) //nolint:gosec // test verifies strings.Clone detached backing array
	tokEnd := tokStart + uintptr(len(tok3))
	keyPtr := uintptr(unsafe.Pointer(unsafe.StringData(storedKey))) //nolint:gosec // test verifies strings.Clone detached backing array
	if keyPtr >= tokStart && keyPtr < tokEnd {
		t.Fatal("stored unknown keyID must be strings.Clone'd and must not alias raw bearer token backing memory")
	}

	secPolicy, _ := json.Marshal(map[string]any{"allow_model_virtual_keys": true})
	st.mu.Lock()
	st.rows[kid3] = vkAuthRowData{
		row: sqlc.GetModelVirtualKeyAuthByIDRow{
			ID:               kid3,
			TenantID:         "tnt_new",
			UserID:           "usr_1",
			ProjectID:        "prj_1",
			SecretHash:       hash3,
			ExpiresAt:        pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true},
			TenantStatus:     domain.TenantActive,
			SecurityPolicy:   secPolicy,
			ProjectStatus:    domain.ProjectActive,
			UserStatus:       "active",
			MembershipStatus: "active",
			InProject:        true,
		},
	}
	st.mu.Unlock()
	svc.InvalidateTenant("tnt_new")
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tok3); err != nil {
		t.Fatalf("creating key + invalidating must immediately allow previously unknown keyID, got %v", err)
	}
}

func TestModelVirtualKeyAuthCorruptModelGatewaySettingsFallsBackToDefault(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	st := newVKMockStore(0)
	st.rawMGSettings = []byte("{corrupt-json")
	_, tok := st.addKey("tnt_1", "prj_1", "usr_1", now)

	svc := NewModelVirtualKeyAuthService(st, fixedClock(now), slog.New(slog.DiscardHandler)).WithAudit(audit.NewRecorder(fixedClock(now)))
	defer func() { _ = svc.Close() }()
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); err != nil {
		t.Fatalf("corrupt platform_settings.model_gateway JSON must fall back to defaults instead of failing auth: %v", err)
	}
	if st.auditInserts.Load() != 0 {
		t.Fatalf("default settings must not audit requests, got %d", st.auditInserts.Load())
	}
}

func TestModelVirtualKeyAuthIgnoresRouteOnlyPubSubPayloads(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	st := newVKMockStore(0)
	keyA, tokA := st.addKey("tnt_a", "prj_a", "usr_a", now)
	keyB, tokB := st.addKey("tnt_b", "prj_b", "usr_b", now)

	bus := &vkTestBus{}
	svc := NewModelVirtualKeyAuthService(st, fixedClock(now), slog.New(slog.DiscardHandler))
	defer func() { _ = svc.Close() }()

	var handled atomic.Int64
	svc.testBeforeHandlePubSub = func() {
		handled.Add(1)
	}
	svc.AttachPubSub(bus, slog.New(slog.DiscardHandler))
	if err := svc.WaitPubSubReady(context.Background()); err != nil {
		t.Fatalf("WaitPubSubReady: %v", err)
	}

	if _, err := svc.AuthenticateVirtualKey(context.Background(), tokA); err != nil {
		t.Fatalf("cold auth A: %v", err)
	}
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tokB); err != nil {
		t.Fatalf("cold auth B: %v", err)
	}
	if got := st.dbAuthReads.Load(); got != 2 {
		t.Fatalf("dbAuthReads = %d, want 2", got)
	}

	routePayloads := []string{"route:tnt_a", " route: tnt_a ", "route:", "route:*", "route: * "}
	for _, payload := range routePayloads {
		bus.publish(payload)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && handled.Load() < int64(len(routePayloads)) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := handled.Load(); got != int64(len(routePayloads)) {
		t.Fatalf("handled = %d, want %d", got, len(routePayloads))
	}

	svc.cacheMu.Lock()
	_, hasA := svc.cache[keyA]
	_, hasB := svc.cache[keyB]
	svc.cacheMu.Unlock()
	if !hasA || !hasB {
		t.Fatalf("route-only payloads must NOT evict vkCache: hasA=%v hasB=%v", hasA, hasB)
	}
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tokA); err != nil {
		t.Fatalf("warm auth A after route-only pubsub: %v", err)
	}
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tokB); err != nil {
		t.Fatalf("warm auth B after route-only pubsub: %v", err)
	}
	if got := st.dbAuthReads.Load(); got != 2 {
		t.Fatalf("expected 0 DB reloads after route-only pubsub payloads, got reads=%d", got)
	}

	invalidateModelGatewayRouteCache("tnt_a")
	invalidateModelGatewayRouteCache("")
	if _, err := svc.AuthenticateVirtualKey(context.Background(), tokA); err != nil {
		t.Fatalf("warm auth A after local route-only bus: %v", err)
	}
	if got := st.dbAuthReads.Load(); got != 2 {
		t.Fatalf("expected 0 DB reloads after local route-only bus, got reads=%d", got)
	}

	bus.publish("tnt_a")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		svc.cacheMu.Lock()
		_, stillA := svc.cache[keyA]
		svc.cacheMu.Unlock()
		if !stillA {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	svc.cacheMu.Lock()
	_, hasA = svc.cache[keyA]
	_, hasB = svc.cache[keyB]
	svc.cacheMu.Unlock()
	if hasA || !hasB {
		t.Fatalf("plain tenant payload must evict tnt_a only: hasA=%v hasB=%v", hasA, hasB)
	}

	bus.publish("*")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		svc.cacheMu.Lock()
		n := len(svc.cache)
		svc.cacheMu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	svc.cacheMu.Lock()
	remaining := len(svc.cache)
	svc.cacheMu.Unlock()
	if remaining != 0 {
		t.Fatalf("wildcard payload must evict all vkCache entries, remaining=%d", remaining)
	}
}
