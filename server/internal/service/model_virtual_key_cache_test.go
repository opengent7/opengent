package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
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
	mu          sync.RWMutex
	rows        map[string]vkAuthRowData
	auditGlobal bool
	poolSem     chan struct{}

	simDelay    time.Duration
	onBeforeRow func(keyID string)

	dbAuthReads  atomic.Int64
	auditInserts atomic.Int64
	scopeCalls   atomic.Int64
	batchCalls   atomic.Int64
}

func newVKMockStore(poolSize int, simDelay time.Duration) *vkMockStore {
	var sem chan struct{}
	if poolSize > 0 {
		sem = make(chan struct{}, poolSize)
	}
	return &vkMockStore{
		rows:     make(map[string]vkAuthRowData),
		poolSem:  sem,
		simDelay: simDelay,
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
	if m.simDelay > 0 {
		select {
		case <-time.After(m.simDelay):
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
				m.mu.RUnlock()
				if !ok {
					return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
				}
				mgBytes := []byte(`{}`)
				if auditOn {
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
	st := newVKMockStore(0, 0)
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
	st := newVKMockStore(0, 0)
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

	badTok := "ogvk." + keyID + ".wrongsecretvalue0000000000000000"
	if _, err := svc.AuthenticateVirtualKey(context.Background(), badTok); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
		t.Fatalf("wrong secret on cached key: got %v, want ErrVirtualKeyDenied", err)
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
	st := newVKMockStore(0, 0)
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
	st := newVKMockStore(9, 0)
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
	st := newVKMockStore(9, 0)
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

	for range 50_000 {
		kid := ids.New(ids.ModelVirtualKey)
		tok := "ogvk." + kid + ".unknownsecretvalue00000000000000"
		if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); !errors.Is(err, gateway.ErrVirtualKeyDenied) {
			t.Fatalf("unknown key: got %v", err)
		}
	}

	svc.mu.Lock()
	unknownLen := len(svc.unknown)
	svc.mu.Unlock()
	svc.cacheMu.Lock()
	cacheLen := len(svc.cache)
	svc.cacheMu.Unlock()

	if unknownLen > maxUnknownKeys {
		t.Fatalf("unknown negative cache grew unbounded: %d > %d", unknownLen, maxUnknownKeys)
	}
	if cacheLen != 0 {
		t.Fatalf("unknown keys must never populate positive auth cache, got %d", cacheLen)
	}
}

func BenchmarkModelVirtualKeyAuthSimulated1msRTT(b *testing.B) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	const rtt = 1 * time.Millisecond

	b.Run("Legacy_9RTT_10ConnPool", func(b *testing.B) {
		st := newVKMockStore(9, 9*rtt)
		_, tok := st.addKey("tnt_1", "prj_1", "usr_1", now)
		svc := NewModelVirtualKeyAuthService(st, fixedClock(now), slog.New(slog.DiscardHandler))
		defer func() { _ = svc.Close() }()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); err != nil {
					b.Fatal(err)
				}
			}
		})
	})

	b.Run("New_Miss_1RTT_10ConnPool", func(b *testing.B) {
		st := newVKMockStore(9, 1*rtt)
		_, tok := st.addKey("tnt_1", "prj_1", "usr_1", now)
		svc := NewModelVirtualKeyAuthService(st, fixedClock(now), slog.New(slog.DiscardHandler))
		defer func() { _ = svc.Close() }()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); err != nil {
					b.Fatal(err)
				}
			}
		})
	})

	b.Run("New_CachedHit_0RTT_10ConnPool", func(b *testing.B) {
		st := newVKMockStore(9, 1*rtt)
		_, tok := st.addKey("tnt_1", "prj_1", "usr_1", now)
		svc := NewModelVirtualKeyAuthService(st, fixedClock(now), slog.New(slog.DiscardHandler))
		defer func() { _ = svc.Close() }()
		svc.EnableSingleProcessCache()
		if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, err := svc.AuthenticateVirtualKey(context.Background(), tok); err != nil {
					b.Fatal(err)
				}
			}
		})
	})
}
