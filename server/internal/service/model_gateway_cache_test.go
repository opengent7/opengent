package service

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func testSecretBox(t testing.TB) *secret.Box {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := secret.New(key)
	if err != nil {
		t.Fatal(err)
	}
	return box
}

type genericSliceRows struct {
	pgx.Rows
	rows   [][]any
	idx    int
	closed bool
}

func (r *genericSliceRows) Close()     { r.closed = true }
func (r *genericSliceRows) Err() error { return nil }
func (r *genericSliceRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *genericSliceRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	for i := range dest {
		if err := assignScan(dest[i], row[i]); err != nil {
			return err
		}
	}
	return nil
}

type genericSingleRow struct {
	vals []any
	err  error
}

func (r genericSingleRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i := range dest {
		if err := assignScan(dest[i], r.vals[i]); err != nil {
			return err
		}
	}
	return nil
}

func assignScan(dst, src any) error {
	switch d := dst.(type) {
	case *string:
		*d = src.(string)
	case *[]string:
		if src == nil {
			*d = nil
		} else {
			*d = src.([]string)
		}
	case *[]byte:
		if src == nil {
			*d = nil
		} else {
			*d = src.([]byte)
		}
	case *bool:
		*d = src.(bool)
	case *int16:
		*d = src.(int16)
	case *int32:
		*d = src.(int32)
	case *int64:
		*d = src.(int64)
	case *pgtype.Text:
		*d = src.(pgtype.Text)
	case *pgtype.Int2:
		*d = src.(pgtype.Int2)
	case *pgtype.Int4:
		*d = src.(pgtype.Int4)
	case *pgtype.Int8:
		*d = src.(pgtype.Int8)
	case *pgtype.Bool:
		*d = src.(pgtype.Bool)
	case *pgtype.Numeric:
		*d = src.(pgtype.Numeric)
	case *pgtype.Timestamptz:
		*d = src.(pgtype.Timestamptz)
	default:
		return errors.New("unsupported scan destination type")
	}
	return nil
}

type mockCredStore struct {
	mu sync.Mutex

	rttLatency time.Duration
	routeErr   error
	credErr    error
	callerErr  error
	provErr    error

	beforeRouteLoad func(ctx context.Context)
	beforeCredLoad  func(ctx context.Context)

	routeLoads  atomic.Int64
	credLoads   atomic.Int64
	callerLoads atomic.Int64
	provLoads   atomic.Int64

	providerUpdatedAt time.Time
	secretUpdatedAt   time.Time
	secretID          string
	secretEnc         []byte
	boundDest         string
	aadVersion        int16

	legacyProvKeyEnc  []byte
	legacyProvAllowed []string
	legacyKeyAllowed  []string
	legacyBoundDest   string
	legacySecretID    string
	legacyAadVersion  int16
	callerRevoked     bool
	callerSerial      string
	callerProjectID   string
	routeRevisionID   string
	routeStrategyRaw  []byte
	routeMembersRaw   []byte
	routeAllowedProjs []string
	providerStatus    string
	providerAllowed   []string
}

func (m *mockCredStore) sleepRTT(ctx context.Context) error {
	m.mu.Lock()
	d := m.rttLatency
	m.mu.Unlock()
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (m *mockCredStore) Queries() *sqlc.Queries { return sqlc.New(m) }
func (m *mockCredStore) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return m.WithScope(ctx, store.Scope{}, fn)
}

func (m *mockCredStore) WithScope(ctx context.Context, sc store.Scope, fn func(*sqlc.Queries) error) error {
	return m.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

func (m *mockCredStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(m), nil)
}

func (m *mockCredStore) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (m *mockCredStore) Query(ctx context.Context, query string, _ ...any) (pgx.Rows, error) {
	if err := m.sleepRTT(ctx); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case strings.Contains(query, "-- name: ListModelRouteProviders"):
		status := m.providerStatus
		if status == "" {
			status = domain.GatewayStatusActive
		}
		var pr pgtype.Numeric
		_ = pr.Scan("1")
		return &genericSliceRows{rows: [][]any{{
			"mgw_1", "OpenAI", domain.GatewayPluginOpenGent, domain.GatewayKindNative, domain.GatewayConversionOpenGent,
			"openai", "https://api.openai.com/v1", []byte("{}"), domain.GatewayProtocolChat,
			"", "", "", "", "", "", false, "", status, ts(m.providerUpdatedAt),
			pr, false, false, false, m.providerAllowed, domain.EffortRoundInherit, false,
			domain.GatewayManagementScopeNone, "", false, false,
		}}}, nil
	case strings.Contains(query, "-- name: ListModelRouteCatalogEntries"):
		return &genericSliceRows{rows: [][]any{{
			"mce_1", "mgw_1", "gpt-4o", "",
			[]string{domain.GatewayProtocolChat},
			pgtype.Int4{Int32: 128000, Valid: true},
			[]byte(`{"currency":"USD","input_per_mtok":"2.5","output_per_mtok":"10.0"}`),
		}}}, nil
	case strings.Contains(query, "-- name: ListModelRouteAccounts"):
		return &genericSliceRows{rows: [][]any{{
			"mga_1", "mgw_1", domain.AccountAuthAPIKey, "", "", []byte(nil), int64(1),
			pgtype.Timestamptz{},
			pgtype.Int4{},
			pgtype.Int4{},
		}}}, nil
	case strings.Contains(query, "-- name: ListTenantModelGatewayPluginStates"):
		return &genericSliceRows{rows: [][]any{{
			domain.GatewayPluginOpenGent, domain.GatewayPluginAllowed, domain.GatewayPluginEnabled,
			false,
			pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true},
		}}}, nil
	case strings.Contains(query, "-- name: ListEnabledModelGatewayPolicies"):
		return &genericSliceRows{rows: nil}, nil
	default:
		return &genericSliceRows{rows: nil}, nil
	}
}

func (m *mockCredStore) QueryRow(ctx context.Context, query string, _ ...any) pgx.Row {
	if err := m.sleepRTT(ctx); err != nil {
		return genericSingleRow{err: err}
	}
	switch {
	case strings.Contains(query, "-- name: GetPublishedModelRoute"):
		m.routeLoads.Add(1)
		m.mu.Lock()
		hook := m.beforeRouteLoad
		m.mu.Unlock()
		if hook != nil {
			hook(ctx)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.routeErr != nil {
			return genericSingleRow{err: m.routeErr}
		}
		rev := m.routeRevisionID
		if rev == "" {
			rev = "mrr_v1"
		}
		strategyBytes := m.routeStrategyRaw
		if len(strategyBytes) == 0 {
			strategyBytes, _ = json.Marshal(domain.RouteStrategySnapshot{Strategy: domain.RouteStrategyOrder})
		}
		members := m.routeMembersRaw
		if len(members) == 0 {
			members, _ = json.Marshal([]domain.RouteMember{{
				ProviderID: "mgw_1", BackendModel: "gpt-4o", Protocol: domain.GatewayProtocolChat, Priority: 1, Weight: 1,
			}})
		}
		return genericSingleRow{vals: []any{
			"mrg_1", m.routeAllowedProjs, "inherit", rev, strategyBytes, members,
		}}

	case strings.Contains(query, "-- name: GetModelGatewaySettings"):
		return genericSingleRow{vals: []any{[]byte("{}")}}

	case strings.Contains(query, "-- name: GetTenantSecurityPolicy"):
		return genericSingleRow{vals: []any{[]byte("{}")}}

	case strings.Contains(query, "-- name: GetModelGatewayAccountCredential"):
		m.credLoads.Add(1)
		m.mu.Lock()
		hook := m.beforeCredLoad
		m.mu.Unlock()
		if hook != nil {
			hook(ctx)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.credErr != nil {
			return genericSingleRow{err: m.credErr}
		}
		return genericSingleRow{vals: []any{
			m.secretID, m.secretEnc, m.boundDest, m.aadVersion,
			ts(m.secretUpdatedAt), ts(m.providerUpdatedAt),
			domain.AccountAuthAPIKey, "", int64(1),
			pgtype.Timestamptz{},
			"openai",
		}}

	case strings.Contains(query, "-- name: GetInstanceCredentialIdentity"):
		m.callerLoads.Add(1)
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.callerErr != nil {
			return genericSingleRow{err: m.callerErr}
		}
		serial := m.callerSerial
		if serial == "" {
			serial = "abc123"
		}
		proj := m.callerProjectID
		if proj == "" {
			proj = "prj_1"
		}
		state := string(domain.StateRunning)
		if m.callerRevoked {
			state = string(domain.StateStopping)
		}
		return genericSingleRow{vals: []any{
			"ins_1", "tnt_1", proj, "usr_1",
			pgtype.Text{String: "tgt_1", Valid: true},
			state, serial,
			m.callerRevoked, "active", "active", "active", "active", true, false,
		}}

	case strings.Contains(query, "-- name: GetModelProviderWithKey"):
		m.provLoads.Add(1)
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.provErr != nil {
			return genericSingleRow{err: m.provErr}
		}
		now := ts(m.providerUpdatedAt)
		return genericSingleRow{vals: []any{
			"mdp_1", "tnt_1", domain.ModelProviderOpenAI, "OpenAI", "https://api.openai.com/v1",
			[]byte(nil), "9999", []byte("[]"),
			pgtype.Text{},
			now, now,
			pgtype.Text{String: m.legacySecretID, Valid: true},
			m.legacyProvAllowed, "secret",
			pgtype.Bool{},
			"", int64(0), false,
			pgtype.Timestamptz{},
			m.legacyProvKeyEnc, m.legacyKeyAllowed, m.legacyBoundDest, m.legacyAadVersion,
		}}
	}
	return genericSingleRow{err: pgx.ErrNoRows}
}

func newSealedCredStore(t testing.TB, box *secret.Box) *mockCredStore {
	t.Helper()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	secID := "sec_mgw_1"
	bound := "https://api.openai.com"
	enc, aadVer, err := sealSecretForDestination(box, "tnt_1", secID, "sk-live-super-secret-0001", bound)
	if err != nil {
		t.Fatal(err)
	}
	legSecID := "sec_leg_1"
	legEnc, legAadVer, err := sealSecretForDestination(box, "tnt_1", legSecID, "sk-legacy-secret-9999", bound)
	if err != nil {
		t.Fatal(err)
	}
	return &mockCredStore{
		providerUpdatedAt: now,
		secretUpdatedAt:   now,
		secretID:          secID,
		secretEnc:         enc,
		boundDest:         bound,
		aadVersion:        aadVer,
		legacySecretID:    legSecID,
		legacyProvKeyEnc:  legEnc,
		legacyBoundDest:   bound,
		legacyAadVersion:  legAadVer,
		callerSerial:      "abc123",
		callerProjectID:   "prj_1",
	}
}

func TestModelRouteCacheHitTTLMutationIsolationAndInvalidation(t *testing.T) {
	box := testSecretBox(t)
	st := newSealedCredStore(t, box)
	clk := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	creds := NewCredentialService(st, box)
	creds.SetClock(clk)
	creds.SetCacheTTL(5 * time.Second)
	defer func() { _ = creds.Close() }()

	callerA := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
	callerB := gateway.Upstream{TenantID: "tnt_2", ProjectID: "prj_2"}

	rt1, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o")
	if err != nil || rt1.RevisionID != "mrr_v1" || len(rt1.Members) != 1 {
		t.Fatalf("first resolve = (%+v, %v)", rt1, err)
	}
	if got := st.routeLoads.Load(); got != 1 {
		t.Fatalf("routeLoads = %d, want 1", got)
	}

	rt1.Members[0].Accounts[0] = "tampered"
	rt1.ProviderUpdatedAt["mgw_1"] = time.Time{}

	rt2, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o")
	if err != nil || rt2.Members[0].Accounts[0] != "mga_1" || rt2.ProviderUpdatedAt["mgw_1"].IsZero() {
		t.Fatalf("cached route was mutated or stale: %+v %v", rt2, err)
	}
	if got := st.routeLoads.Load(); got != 1 {
		t.Fatalf("expected cache hit (routeLoads=1), got %d", got)
	}

	if _, err := creds.ResolveModelRoute(context.Background(), callerB, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if got := st.routeLoads.Load(); got != 2 {
		t.Fatalf("routeLoads after tnt_2 = %d, want 2", got)
	}

	st.mu.Lock()
	st.routeRevisionID = "mrr_v2"
	st.mu.Unlock()
	notifyModelGatewayConfigChanged("tnt_1")

	rtB, err := creds.ResolveModelRoute(context.Background(), callerB, "gpt-4o")
	if err != nil || rtB.RevisionID != "mrr_v1" {
		t.Fatalf("tnt_2 should remain cached on mrr_v1, got (%+v, %v)", rtB, err)
	}
	rtA, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o")
	if err != nil || rtA.RevisionID != "mrr_v2" {
		t.Fatalf("tnt_1 should see mrr_v2 immediately after invalidation, got (%+v, %v)", rtA, err)
	}
	if got := st.routeLoads.Load(); got != 3 {
		t.Fatalf("routeLoads = %d, want 3", got)
	}

	notifyModelGatewayConfigChanged("")
	rtB2, err := creds.ResolveModelRoute(context.Background(), callerB, "gpt-4o")
	if err != nil || rtB2.RevisionID != "mrr_v2" {
		t.Fatalf("tnt_2 should reload after global invalidation, got (%+v, %v)", rtB2, err)
	}

	clk.Advance(5 * time.Second)
	st.mu.Lock()
	st.routeRevisionID = "mrr_v3"
	st.mu.Unlock()
	rtA3, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o")
	if err != nil || rtA3.RevisionID != "mrr_v3" {
		t.Fatalf("expected reload after TTL expiry, got (%+v, %v)", rtA3, err)
	}

	creds.SetPluginIntegrityFailures([]string{domain.GatewayPluginOpenGent})
	rtSkipped, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o")
	if err != nil || len(rtSkipped.Members) != 0 || len(rtSkipped.Skipped) != 1 {
		t.Fatalf("expected plugin failure reflected immediately, got (%+v, %v)", rtSkipped, err)
	}

	creds.SetPluginIntegrityFailures(nil)
	st.mu.Lock()
	st.routeErr = pgx.ErrNoRows
	st.mu.Unlock()
	if _, err := creds.ResolveModelRoute(context.Background(), callerA, "missing-slug"); !errors.Is(err, gateway.ErrModelRouteNotFound) {
		t.Fatalf("expected ErrModelRouteNotFound, got %v", err)
	}
	st.mu.Lock()
	st.routeErr = nil
	st.mu.Unlock()
	if rt, err := creds.ResolveModelRoute(context.Background(), callerA, "missing-slug"); err != nil || rt.RevisionID != "mrr_v3" {
		t.Fatalf("negative result must not be cached, got (%+v, %v)", rt, err)
	}
}

func TestModelCredentialCacheZeroizationVersionAndRaceSafety(t *testing.T) {
	box := testSecretBox(t)
	st := newSealedCredStore(t, box)
	clk := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	creds := NewCredentialService(st, box)
	creds.SetClock(clk)
	creds.SetCacheTTL(5 * time.Second)
	creds.cacheMaxEntries = 2
	defer func() { _ = creds.Close() }()

	c1, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt)
	if err != nil || c1.Value != "sk-live-super-secret-0001" || c1.BoundDestination != st.boundDest || c1.SecretID != st.secretID || !c1.SecretUpdatedAt.Equal(st.secretUpdatedAt) {
		t.Fatalf("first cred = (%+v, %v)", c1, err)
	}
	c2, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt)
	if err != nil || c2 != c1 {
		t.Fatalf("cached cred mismatch: got %+v want %+v (err=%v)", c2, c1, err)
	}
	if got := st.credLoads.Load(); got != 1 {
		t.Fatalf("credLoads = %d, want 1", got)
	}

	staleVer := st.providerUpdatedAt.Add(-time.Second)
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", staleVer); !errors.Is(err, gateway.ErrCredentialDenied) {
		t.Fatalf("mismatched expectedUpdatedAt err = %v, want ErrCredentialDenied", err)
	}

	assertAllZero := func(label string, b []byte) {
		t.Helper()
		for i, v := range b {
			if v != 0 {
				t.Fatalf("%s: secret byte[%d] = 0x%02x, want 0x00 (not zeroized!)", label, i, v)
			}
		}
	}

	key := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "mga_1", hasExpectedTime: true, expectedUnixNS: st.providerUpdatedAt.UTC().UnixNano()}
	creds.credMu.Lock()
	rawSlice := creds.credCache[key].secretBytes
	creds.credMu.Unlock()
	if string(rawSlice) != "sk-live-super-secret-0001" {
		t.Fatalf("unexpected cached bytes before zeroize")
	}
	creds.InvalidateCredential("tnt_1", "mgw_1", "mga_1")
	assertAllZero("InvalidateCredential", rawSlice)

	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	creds.credMu.Lock()
	rawSlice = creds.credCache[key].secretBytes
	creds.credMu.Unlock()
	clk.Advance(5 * time.Second)
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	assertAllZero("TTL expiry", rawSlice)

	creds.credMu.Lock()
	oldestSlice := creds.credCache[key].secretBytes
	creds.credMu.Unlock()
	clk.Advance(time.Second)
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_2", st.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_3", st.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	assertAllZero("capacity eviction", oldestSlice)

	creds.credMu.Lock()
	var remaining [][]byte
	for _, e := range creds.credCache {
		remaining = append(remaining, e.secretBytes)
	}
	creds.credMu.Unlock()
	if len(remaining) == 0 {
		t.Fatal("expected cached entries before Close")
	}
	if err := creds.Close(); err != nil {
		t.Fatal(err)
	}
	for _, s := range remaining {
		assertAllZero("Close()", s)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	st.mu.Lock()
	st.beforeCredLoad = func(context.Context) {
		close(entered)
		<-release
	}
	st.mu.Unlock()

	done := make(chan error, 1)
	go func() {
		_, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt)
		done <- err
	}()
	<-entered
	enc2, aad2, err := sealSecretForDestination(box, "tnt_1", st.secretID, "sk-live-rotated-0002", st.boundDest)
	if err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	st.secretEnc = enc2
	st.aadVersion = aad2
	st.beforeCredLoad = nil
	st.mu.Unlock()
	notifyModelGatewayConfigChanged("tnt_1")
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	creds.credMu.Lock()
	cachedLen := len(creds.credCache)
	creds.credMu.Unlock()
	if cachedLen != 0 {
		t.Fatalf("stale in-flight load poisoned credCache (len=%d)", cachedLen)
	}
	fresh, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt)
	if err != nil || fresh.Value != "sk-live-rotated-0002" {
		t.Fatalf("expected rotated key after race, got (%q, %v)", fresh.Value, err)
	}
}

func TestResolveCredentialCachesProviderOnlyAndKeepsRevocationLive(t *testing.T) {
	box := testSecretBox(t)
	st := newSealedCredStore(t, box)
	st.legacyProvAllowed = []string{"prj_1"}
	clk := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	creds := NewCredentialService(st, box)
	creds.SetClock(clk)
	creds.SetCacheTTL(5 * time.Second)
	defer func() { _ = creds.Close() }()

	up1, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1")
	if err != nil || up1.Key != "sk-legacy-secret-9999" || up1.ProviderID != "mdp_1" {
		t.Fatalf("first ResolveCredential = (%+v, %v)", up1, err)
	}
	if st.callerLoads.Load() != 1 || st.provLoads.Load() != 1 {
		t.Fatalf("loads after call 1: caller=%d prov=%d", st.callerLoads.Load(), st.provLoads.Load())
	}

	up2, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1")
	if err != nil || up2.Key != "sk-legacy-secret-9999" {
		t.Fatalf("second ResolveCredential = (%+v, %v)", up2, err)
	}
	if st.callerLoads.Load() != 2 || st.provLoads.Load() != 1 {
		t.Fatalf("expected caller=2 prov=1, got caller=%d prov=%d", st.callerLoads.Load(), st.provLoads.Load())
	}

	st.mu.Lock()
	st.callerProjectID = "prj_forbidden"
	st.mu.Unlock()
	if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); !errors.Is(err, gateway.ErrCredentialDenied) {
		t.Fatalf("forbidden project on cached provider err = %v, want ErrCredentialDenied", err)
	}
	if st.provLoads.Load() != 1 {
		t.Fatalf("expected project allowlist check to reuse cached provider entry, provLoads=%d", st.provLoads.Load())
	}

	st.mu.Lock()
	st.callerProjectID = "prj_1"
	st.callerRevoked = true
	st.mu.Unlock()
	if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); !errors.Is(err, gateway.ErrCredentialDenied) {
		t.Fatalf("revoked instance err = %v, want ErrCredentialDenied", err)
	}

	pk := providerCredCacheKey{tenantID: "tnt_1", providerID: "mdp_1"}
	creds.provCredMu.Lock()
	rawKey := creds.provCredCache[pk].keyBytes
	creds.provCredMu.Unlock()
	notifyModelGatewayConfigChanged("tnt_1")
	for i, b := range rawKey {
		if b != 0 {
			t.Fatalf("provider key byte[%d] = 0x%02x, want 0x00", i, b)
		}
	}
}

func TestModelGatewayCacheStampedeCancelledCallerAndDroppedConn(t *testing.T) {
	box := testSecretBox(t)
	st := newSealedCredStore(t, box)
	st.rttLatency = 15 * time.Millisecond
	creds := NewCredentialService(st, box)
	creds.SetCacheTTL(5 * time.Second)
	defer func() { _ = creds.Close() }()

	caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}

	const workers = 32
	var wg sync.WaitGroup
	errsCh := make(chan error, workers*2)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rt, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o")
			if err != nil {
				errsCh <- err
				return
			}
			if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", rt.ProviderUpdatedAt["mgw_1"]); err != nil {
				errsCh <- err
			}
		}()
	}
	wg.Wait()
	close(errsCh)
	for err := range errsCh {
		t.Fatalf("stampede worker failed: %v", err)
	}
	if got := st.routeLoads.Load(); got != 1 {
		t.Fatalf("route stampede coalescing failed: routeLoads=%d, want 1", got)
	}
	if got := st.credLoads.Load(); got != 1 {
		t.Fatalf("cred stampede coalescing failed: credLoads=%d, want 1", got)
	}

	creds.InvalidateAll()
	entered := make(chan struct{})
	release := make(chan struct{})
	st.mu.Lock()
	st.rttLatency = 0
	st.beforeRouteLoad = func(context.Context) {
		close(entered)
		<-release
	}
	st.mu.Unlock()

	cancelCtx, cancel := context.WithCancel(context.Background())
	errA := make(chan error, 1)
	go func() {
		_, err := creds.ResolveModelRoute(cancelCtx, caller, "gpt-4o")
		errA <- err
	}()
	<-entered
	errB := make(chan error, 1)
	go func() {
		_, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o")
		errB <- err
	}()
	time.Sleep(5 * time.Millisecond)
	cancel()
	if err := <-errA; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller err = %v, want context.Canceled", err)
	}
	close(release)
	if err := <-errB; err != nil {
		t.Fatalf("concurrent non-cancelled caller failed: %v", err)
	}

	creds.InvalidateAll()
	st.mu.Lock()
	st.beforeRouteLoad = nil
	st.routeErr = errors.New("unexpected EOF: connection reset by peer")
	st.credErr = errors.New("unexpected EOF: connection reset by peer")
	st.mu.Unlock()

	if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err == nil {
		t.Fatal("expected dropped connection error on ResolveModelRoute")
	}
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err == nil {
		t.Fatal("expected dropped connection error on ModelCredentialAtVersion")
	}
	st.mu.Lock()
	st.routeErr = nil
	st.credErr = nil
	st.mu.Unlock()
	if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
		t.Fatalf("expected clean recovery after dropped connection: %v", err)
	}
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
		t.Fatalf("expected clean cred recovery after dropped connection: %v", err)
	}
}

type recordingUsageStore struct {
	mu          sync.Mutex
	batchCalls  int
	batchSizes  []int
	directExecs []string
	batchExecs  []string

	insertReqRowsAffected     int64
	insertAttemptRowsAffected int64
}

func (s *recordingUsageStore) Queries() *sqlc.Queries { return sqlc.New(s) }
func (s *recordingUsageStore) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *recordingUsageStore) WithScope(ctx context.Context, sc store.Scope, fn func(*sqlc.Queries) error) error {
	return s.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

func (s *recordingUsageStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	tx := &recordingUsageTx{parent: s}
	return fn(sqlc.New(s), tx)
}

func (s *recordingUsageStore) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.directExecs = append(s.directExecs, firstLine(query))
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (s *recordingUsageStore) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &genericSliceRows{}, nil
}

func (s *recordingUsageStore) QueryRow(context.Context, string, ...any) pgx.Row {
	return genericSingleRow{err: pgx.ErrNoRows}
}

type recordingUsageTx struct {
	pgx.Tx
	parent *recordingUsageStore
}

func (tx *recordingUsageTx) SendBatch(_ context.Context, b *pgx.Batch) pgx.BatchResults {
	tx.parent.mu.Lock()
	tx.parent.batchCalls++
	tx.parent.batchSizes = append(tx.parent.batchSizes, b.Len())
	queries := make([]string, 0, len(b.QueuedQueries))
	for _, qq := range b.QueuedQueries {
		line := firstLine(qq.SQL)
		queries = append(queries, line)
		tx.parent.batchExecs = append(tx.parent.batchExecs, line)
	}
	tx.parent.mu.Unlock()
	return &recordingBatchResults{parent: tx.parent, queries: queries}
}

type recordingBatchResults struct {
	pgx.BatchResults
	parent  *recordingUsageStore
	queries []string
	idx     int
}

func (r *recordingBatchResults) Exec() (pgconn.CommandTag, error) {
	q := r.queries[r.idx]
	r.idx++
	rows := int64(1)
	if strings.Contains(q, "InsertModelRequestWithLateMark") {
		rows = r.parent.insertReqRowsAffected
	} else if strings.Contains(q, "InsertLLMAttemptUsage") {
		rows = r.parent.insertAttemptRowsAffected
	}
	if rows == 0 {
		return pgconn.NewCommandTag("INSERT 0 0"), nil
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (r *recordingBatchResults) Close() error { return nil }

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}

func TestRecordModelRequestBatchesWritesAndDeduplicatesLateMark(t *testing.T) {
	baseEvent := func(occurredAt time.Time, attempt *gateway.ModelAttemptResult) gateway.ModelRequestEvent {
		return gateway.ModelRequestEvent{
			RequestID:    "req_1",
			TenantID:     "tnt_1",
			ProjectID:    "prj_1",
			UserID:       "usr_1",
			InstanceID:   "ins_1",
			CallerKind:   domain.LLMCallerInstance,
			TargetScope:  domain.LLMTargetTenant,
			Status:       domain.LLMStatusSucceeded,
			ErrorClass:   domain.LLMErrorNone,
			Method:       "POST",
			ProtocolPath: "chat_completions",
			StatusCode:   200,
			UsageStatus:  domain.LLMUsageComplete,
			InputTokens:  100,
			OutputTokens: 50,
			OccurredAt:   occurredAt,
			FinalAttempt: attempt,
		}
	}
	h1 := time.Date(2026, 12, 25, 10, 15, 0, 0, time.UTC)
	h2 := time.Date(2026, 12, 25, 11, 5, 0, 0, time.UTC)

	t.Run("final attempt without usage pipelines 2 writes in 1 batch and 0 extra late marks", func(t *testing.T) {
		st := &recordingUsageStore{insertReqRowsAffected: 1, insertAttemptRowsAffected: 1}
		svc := NewLLMUsageService(st, slog.New(slog.DiscardHandler))
		ev := baseEvent(h1, &gateway.ModelAttemptResult{
			TenantID: "tnt_1", RequestID: "req_1", AttemptID: "att_1",
			Status: domain.LLMStatusSucceeded, ErrorClass: domain.LLMErrorNone, StatusCode: 200, FinishedAt: h1,
		})
		if err := svc.RecordModelRequest(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
		if st.batchCalls != 1 || len(st.batchSizes) != 1 || st.batchSizes[0] != 2 {
			t.Fatalf("expected 1 batch of 2 writes, got calls=%d sizes=%v", st.batchCalls, st.batchSizes)
		}
		if len(st.directExecs) != 0 {
			t.Fatalf("expected 0 direct MarkLateModelUsageHour calls, got %v", st.directExecs)
		}
	})

	t.Run("final attempt with usage in same UTC hour deduplicates MarkLateModelUsageHour", func(t *testing.T) {
		st := &recordingUsageStore{insertReqRowsAffected: 1, insertAttemptRowsAffected: 1}
		svc := NewLLMUsageService(st, slog.New(slog.DiscardHandler))
		ev := baseEvent(h1.Add(10*time.Minute), &gateway.ModelAttemptResult{
			TenantID: "tnt_1", RequestID: "req_1", AttemptID: "att_1",
			Status: domain.LLMStatusSucceeded, ErrorClass: domain.LLMErrorNone, StatusCode: 200, FinishedAt: h1,
			Usage: &gateway.ModelAttemptUsage{UsageStatus: domain.LLMUsageComplete, InputTokens: 10, OutputTokens: 5},
		})
		if err := svc.RecordModelRequest(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
		if st.batchCalls != 1 || len(st.batchSizes) != 1 || st.batchSizes[0] != 3 {
			t.Fatalf("expected 1 batch of 3 writes, got calls=%d sizes=%v", st.batchCalls, st.batchSizes)
		}
		if len(st.directExecs) != 0 {
			t.Fatalf("same-hour MarkLateModelUsageHour was NOT deduplicated: directExecs=%v", st.directExecs)
		}
	})

	t.Run("final attempt with usage in different UTC hour marks attempt hour once", func(t *testing.T) {
		st := &recordingUsageStore{insertReqRowsAffected: 1, insertAttemptRowsAffected: 1}
		svc := NewLLMUsageService(st, slog.New(slog.DiscardHandler))
		ev := baseEvent(h2, &gateway.ModelAttemptResult{
			TenantID: "tnt_1", RequestID: "req_1", AttemptID: "att_1",
			Status: domain.LLMStatusSucceeded, ErrorClass: domain.LLMErrorNone, StatusCode: 200, FinishedAt: h1,
			Usage: &gateway.ModelAttemptUsage{UsageStatus: domain.LLMUsageComplete, InputTokens: 10, OutputTokens: 5},
		})
		if err := svc.RecordModelRequest(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
		if st.batchCalls != 1 || st.batchSizes[0] != 3 {
			t.Fatalf("expected 1 batch of 3 writes, got calls=%d sizes=%v", st.batchCalls, st.batchSizes)
		}
		if len(st.directExecs) != 1 || !strings.Contains(st.directExecs[0], "MarkLateModelUsageHour") {
			t.Fatalf("expected 1 cross-hour MarkLateModelUsageHour call, got %v", st.directExecs)
		}
	})

	t.Run("duplicate request_id with newly inserted attempt usage still marks attempt hour", func(t *testing.T) {
		st := &recordingUsageStore{insertReqRowsAffected: 0, insertAttemptRowsAffected: 1}
		svc := NewLLMUsageService(st, slog.New(slog.DiscardHandler))
		ev := baseEvent(h1, &gateway.ModelAttemptResult{
			TenantID: "tnt_1", RequestID: "req_1", AttemptID: "att_1",
			Status: domain.LLMStatusSucceeded, ErrorClass: domain.LLMErrorNone, StatusCode: 200, FinishedAt: h1,
			Usage: &gateway.ModelAttemptUsage{UsageStatus: domain.LLMUsageComplete, InputTokens: 10, OutputTokens: 5},
		})
		if err := svc.RecordModelRequest(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
		if len(st.directExecs) != 1 || !strings.Contains(st.directExecs[0], "MarkLateModelUsageHour") {
			t.Fatalf("expected 1 MarkLateModelUsageHour when request conflict skipped CTE mark, got %v", st.directExecs)
		}
	})

	t.Run("FinishAttempt with usage batches FinishLLMAttempt and InsertLLMAttemptUsage", func(t *testing.T) {
		st := &recordingUsageStore{insertAttemptRowsAffected: 1}
		svc := NewLLMUsageService(st, slog.New(slog.DiscardHandler))
		if err := svc.FinishAttempt(context.Background(), gateway.ModelAttemptResult{
			TenantID: "tnt_1", RequestID: "req_1", AttemptID: "att_1",
			Status: domain.LLMStatusFailed, ErrorClass: domain.LLMErrorUpstreamHTTP, StatusCode: 503, FinishedAt: h1,
			Usage: &gateway.ModelAttemptUsage{UsageStatus: domain.LLMUsagePartial, InputTokens: 10, OutputTokens: 2},
		}); err != nil {
			t.Fatal(err)
		}
		if st.batchCalls != 1 || st.batchSizes[0] != 2 {
			t.Fatalf("expected 1 batch of 2 writes in FinishAttempt, got calls=%d sizes=%v", st.batchCalls, st.batchSizes)
		}
	})
}

func BenchmarkModelGatewayRouteAndCredSlowRTT(b *testing.B) {
	box := testSecretBox(b)
	caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
	ctx := context.Background()

	b.Run("before-uncached-1ms-rtt", func(b *testing.B) {
		st := newSealedCredStore(b, box)
		st.rttLatency = time.Millisecond
		creds := NewCredentialService(st, box)
		creds.SetCacheTTL(-1)
		defer func() { _ = creds.Close() }()
		b.ResetTimer()
		for b.Loop() {
			rt, err := creds.ResolveModelRoute(ctx, caller, "gpt-4o")
			if err != nil {
				b.Fatal(err)
			}
			if _, err := creds.ModelCredentialAtVersion(ctx, "tnt_1", "mgw_1", "mga_1", rt.ProviderUpdatedAt["mgw_1"]); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("after-cached-1ms-rtt", func(b *testing.B) {
		st := newSealedCredStore(b, box)
		st.rttLatency = time.Millisecond
		creds := NewCredentialService(st, box)
		creds.SetCacheTTL(5 * time.Second)
		defer func() { _ = creds.Close() }()
		rt, err := creds.ResolveModelRoute(ctx, caller, "gpt-4o")
		if err != nil {
			b.Fatal(err)
		}
		if _, err := creds.ModelCredentialAtVersion(ctx, "tnt_1", "mgw_1", "mga_1", rt.ProviderUpdatedAt["mgw_1"]); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for b.Loop() {
			rt, err := creds.ResolveModelRoute(ctx, caller, "gpt-4o")
			if err != nil {
				b.Fatal(err)
			}
			if _, err := creds.ModelCredentialAtVersion(ctx, "tnt_1", "mgw_1", "mga_1", rt.ProviderUpdatedAt["mgw_1"]); err != nil {
				b.Fatal(err)
			}
		}
	})
}
