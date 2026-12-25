package service

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"reflect"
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
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pubsub"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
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
	beforeProvLoad  func(ctx context.Context)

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
	callerProjects    map[string]string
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

func (m *mockCredStore) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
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
		instID := "ins_1"
		if len(args) > 0 {
			if id, ok := args[0].(string); ok && id != "" {
				instID = id
				if p, exists := m.callerProjects[id]; exists {
					proj = p
				}
			}
		}
		if proj == "" {
			proj = "prj_1"
		}
		state := string(domain.StateRunning)
		if m.callerRevoked {
			state = string(domain.StateStopping)
		}
		return genericSingleRow{vals: []any{
			instID, "tnt_1", proj, "usr_1",
			pgtype.Text{String: "tgt_1", Valid: true},
			state, serial,
			m.callerRevoked, "active", "active", "active", "active", true, false,
		}}

	case strings.Contains(query, "-- name: GetModelProviderWithKey"):
		m.provLoads.Add(1)
		m.mu.Lock()
		hook := m.beforeProvLoad
		m.mu.Unlock()
		if hook != nil {
			hook(ctx)
		}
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
	creds.EnableSingleProcessCache()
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
	notifyModelGatewayConfigChanged(context.Background(), nil, "tnt_1")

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

	notifyModelGatewayConfigChanged(context.Background(), nil, "")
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
	creds.EnableSingleProcessCache()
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
	notifyModelGatewayConfigChanged(context.Background(), nil, "tnt_1")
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
	creds.EnableSingleProcessCache()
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
	notifyModelGatewayConfigChanged(context.Background(), nil, "tnt_1")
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
	creds.EnableSingleProcessCache()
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
		creds.EnableSingleProcessCache()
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

type fakeModelGatewayPubSub struct {
	mu        sync.Mutex
	subCh     chan []byte
	published []publishedCacheEvent
	blockSub  chan struct{}
	subErr    error
	subCount  atomic.Int64
	lastSubCh string
}

type publishedCacheEvent struct {
	channel string
	payload string
}

var _ pubsub.PubSub = (*fakeModelGatewayPubSub)(nil)

func (f *fakeModelGatewayPubSub) Subscribe(ctx context.Context, channel string) (<-chan []byte, error) {
	f.subCount.Add(1)
	f.mu.Lock()
	f.lastSubCh = channel
	block := f.blockSub
	err := f.subErr
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err != nil {
		return nil, err
	}
	ch := make(chan []byte, 32)
	f.mu.Lock()
	f.subCh = ch
	f.mu.Unlock()
	go func() {
		<-ctx.Done()
		f.mu.Lock()
		if f.subCh == ch {
			f.subCh = nil
			close(ch)
		}
		f.mu.Unlock()
	}()
	return ch, nil
}

func (f *fakeModelGatewayPubSub) Publish(_ context.Context, channel, payload string) error {
	f.mu.Lock()
	f.published = append(f.published, publishedCacheEvent{channel: channel, payload: payload})
	ch := f.subCh
	f.mu.Unlock()
	if ch != nil {
		ch <- []byte(payload)
	}
	return nil
}

func (f *fakeModelGatewayPubSub) deliver(payload string) {
	f.mu.Lock()
	ch := f.subCh
	f.mu.Unlock()
	if ch != nil {
		ch <- []byte(payload)
	}
}

func (f *fakeModelGatewayPubSub) disconnect(blockReconnect chan struct{}) {
	f.mu.Lock()
	f.blockSub = blockReconnect
	ch := f.subCh
	f.subCh = nil
	f.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

func (f *fakeModelGatewayPubSub) events() []publishedCacheEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]publishedCacheEvent, len(f.published))
	copy(out, f.published)
	return out
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func assertAllBytesZero(t *testing.T, label string, b []byte) {
	t.Helper()
	for i, v := range b {
		if v != 0 {
			t.Fatalf("%s: byte[%d] = 0x%02x, want 0x00", label, i, v)
		}
	}
}

func TestModelGatewayCacheFailClosedWithoutPubSubOrSingleProcessFlag(t *testing.T) {
	box := testSecretBox(t)
	st := newSealedCredStore(t, box)
	st.legacyProvAllowed = []string{"prj_1"}
	creds := NewCredentialService(st, box)
	creds.SetCacheTTL(5 * time.Second)
	defer func() { _ = creds.Close() }()

	caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
	for i := 1; i <= 2; i++ {
		if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
			t.Fatal(err)
		}
		if st.routeLoads.Load() != int64(i) || st.credLoads.Load() != int64(i) || st.provLoads.Load() != int64(i) {
			t.Fatalf("call %d without single-process or pubsub must bypass cache: route=%d cred=%d prov=%d",
				i, st.routeLoads.Load(), st.credLoads.Load(), st.provLoads.Load())
		}
	}

	creds.EnableSingleProcessCache()
	creds.AttachPubSub(nil, slog.New(slog.DiscardHandler))
	if creds.PubSubLive() {
		t.Fatal("AttachPubSub(nil) must not mark pubsub live")
	}
	if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if st.routeLoads.Load() != 4 {
		t.Fatalf("AttachPubSub(nil) must bypass cache, routeLoads=%d want 4", st.routeLoads.Load())
	}
}

func TestModelGatewayCachePubSubCrossProcessInvalidationAndFailClosedDisconnect(t *testing.T) {
	box := testSecretBox(t)
	st := newSealedCredStore(t, box)
	st.legacyProvAllowed = []string{"prj_1"}
	clk := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))

	pub := &fakeModelGatewayPubSub{blockSub: make(chan struct{})}
	SetModelGatewayCachePublisher(pub)
	t.Cleanup(func() { SetModelGatewayCachePublisher(nil) })

	notifyModelGatewayConfigChanged(context.Background(), nil, "tnt_pub")
	notifyModelGatewayConfigChanged(context.Background(), nil, "")
	evs := pub.events()
	if len(evs) != 2 || evs[0] != (publishedCacheEvent{ModelGatewayCacheChannel, "tnt_pub"}) || evs[1] != (publishedCacheEvent{ModelGatewayCacheChannel, "*"}) {
		t.Fatalf("unexpected published events: %+v", evs)
	}

	creds := NewCredentialService(st, box)
	creds.SetClock(clk)
	creds.SetCacheTTL(5 * time.Second)
	creds.AttachPubSub(pub, slog.New(slog.DiscardHandler))
	defer func() { _ = creds.Close() }()

	callerA := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
	callerB := gateway.Upstream{TenantID: "tnt_2", ProjectID: "prj_2"}

	if creds.PubSubLive() {
		t.Fatal("expected PubSubLive() == false while Subscribe is blocked")
	}
	if _, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if st.routeLoads.Load() != 2 {
		t.Fatalf("expected bypass before LISTEN connected, routeLoads=%d want 2", st.routeLoads.Load())
	}

	close(pub.blockSub)
	waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := creds.WaitPubSubReady(waitCtx); err != nil {
		t.Fatalf("WaitPubSubReady: %v", err)
	}
	if !creds.PubSubLive() {
		t.Fatal("expected PubSubLive() == true after Subscribe")
	}

	if _, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveModelRoute(context.Background(), callerB, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
		t.Fatal(err)
	}
	if st.routeLoads.Load() != 4 || st.credLoads.Load() != 1 || st.provLoads.Load() != 1 {
		t.Fatalf("expected cache hits when pubsub live: route=%d cred=%d prov=%d",
			st.routeLoads.Load(), st.credLoads.Load(), st.provLoads.Load())
	}

	ck := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "mga_1", hasExpectedTime: true, expectedUnixNS: st.providerUpdatedAt.UTC().UnixNano()}
	pk := providerCredCacheKey{tenantID: "tnt_1", providerID: "mdp_1"}
	creds.credMu.Lock()
	credBuf := creds.credCache[ck].secretBytes
	creds.credMu.Unlock()
	creds.provCredMu.Lock()
	provBuf := creds.provCredCache[pk].keyBytes
	creds.provCredMu.Unlock()

	st.mu.Lock()
	st.routeRevisionID = "mrr_remote_v2"
	st.mu.Unlock()
	pub.deliver("tnt_1")

	waitUntil(t, 2*time.Second, "tnt_1 cache purge on remote pubsub message", func() bool {
		creds.credMu.Lock()
		nCred := len(creds.credCache)
		creds.credMu.Unlock()
		return nCred == 0
	})
	assertAllBytesZero(t, "remote pubsub tenant invalidation credBuf", credBuf)
	assertAllBytesZero(t, "remote pubsub tenant invalidation provBuf", provBuf)

	rtB, err := creds.ResolveModelRoute(context.Background(), callerB, "gpt-4o")
	if err != nil || rtB.RevisionID != "mrr_v1" {
		t.Fatalf("tnt_2 should remain cached on mrr_v1, got (%+v, %v)", rtB, err)
	}
	rtA, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o")
	if err != nil || rtA.RevisionID != "mrr_remote_v2" {
		t.Fatalf("tnt_1 should reload mrr_remote_v2, got (%+v, %v)", rtA, err)
	}

	pub.deliver("*")
	waitUntil(t, 2*time.Second, "global cache purge on remote * message", func() bool {
		creds.routeMu.Lock()
		n := len(creds.routeCache)
		creds.routeMu.Unlock()
		return n == 0
	})

	if _, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
		t.Fatal(err)
	}
	creds.credMu.Lock()
	credBuf2 := creds.credCache[ck].secretBytes
	creds.credMu.Unlock()
	creds.provCredMu.Lock()
	provBuf2 := creds.provCredCache[pk].keyBytes
	creds.provCredMu.Unlock()

	blockReconnect := make(chan struct{})
	pub.disconnect(blockReconnect)

	waitUntil(t, 2*time.Second, "fail-closed PubSubLive=false on LISTEN disconnect", func() bool {
		return !creds.PubSubLive()
	})
	assertAllBytesZero(t, "LISTEN disconnect credBuf2", credBuf2)
	assertAllBytesZero(t, "LISTEN disconnect provBuf2", provBuf2)
	creds.routeMu.Lock()
	routeLen := len(creds.routeCache)
	creds.routeMu.Unlock()
	if routeLen != 0 {
		t.Fatalf("routeCache not purged on LISTEN disconnect (len=%d)", routeLen)
	}

	beforeR, beforeC, beforeP := st.routeLoads.Load(), st.credLoads.Load(), st.provLoads.Load()
	for i := int64(1); i <= 2; i++ {
		if _, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
			t.Fatal(err)
		}
		if st.routeLoads.Load() != beforeR+i || st.credLoads.Load() != beforeC+i || st.provLoads.Load() != beforeP+i {
			t.Fatalf("disconnected call %d did not bypass cache", i)
		}
	}

	close(blockReconnect)
	waitCtx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	if err := creds.WaitPubSubReady(waitCtx2); err != nil {
		t.Fatalf("WaitPubSubReady after reconnect: %v", err)
	}
	beforeR = st.routeLoads.Load()
	if _, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveModelRoute(context.Background(), callerA, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if st.routeLoads.Load() != beforeR+1 {
		t.Fatalf("expected cache hit after reconnect, got %d loads (want +1)", st.routeLoads.Load()-beforeR)
	}
}

func TestModelGatewayCacheSlowQueryTTLClampedToLoadStartTime(t *testing.T) {
	box := testSecretBox(t)
	st := newSealedCredStore(t, box)
	st.legacyProvAllowed = []string{"prj_1"}
	clk := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	creds := NewCredentialService(st, box)
	creds.SetClock(clk)
	creds.SetCacheTTL(5 * time.Second)
	creds.EnableSingleProcessCache()
	defer func() { _ = creds.Close() }()

	caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}

	st.mu.Lock()
	st.beforeRouteLoad = func(context.Context) { clk.Advance(3 * time.Second) }
	st.beforeCredLoad = func(context.Context) { clk.Advance(3 * time.Second) }
	st.beforeProvLoad = func(context.Context) { clk.Advance(3 * time.Second) }
	st.mu.Unlock()

	if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if st.routeLoads.Load() != 1 {
		t.Fatalf("expected cache hit at t=4s, routeLoads=%d", st.routeLoads.Load())
	}
	st.mu.Lock()
	st.beforeRouteLoad = nil
	st.mu.Unlock()
	clk.Advance(time.Second)
	if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if st.routeLoads.Load() != 2 {
		t.Fatalf("expected cache miss at t=5s (startedAt+5s), routeLoads=%d", st.routeLoads.Load())
	}

	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	if st.credLoads.Load() != 1 {
		t.Fatalf("expected cred cache hit at +4s from start, credLoads=%d", st.credLoads.Load())
	}
	st.mu.Lock()
	st.beforeCredLoad = nil
	st.mu.Unlock()
	clk.Advance(time.Second)
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	if st.credLoads.Load() != 2 {
		t.Fatalf("expected cred cache miss at +5s from start, credLoads=%d", st.credLoads.Load())
	}

	if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
		t.Fatal(err)
	}
	if st.provLoads.Load() != 1 {
		t.Fatalf("expected prov cache hit at +4s from start, provLoads=%d", st.provLoads.Load())
	}
	st.mu.Lock()
	st.beforeProvLoad = nil
	st.mu.Unlock()
	clk.Advance(time.Second)
	if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
		t.Fatal(err)
	}
	if st.provLoads.Load() != 2 {
		t.Fatalf("expected prov cache miss at +5s from start, provLoads=%d", st.provLoads.Load())
	}

	creds.InvalidateAll()
	st.mu.Lock()
	st.beforeRouteLoad = func(context.Context) { clk.Advance(6 * time.Second) }
	st.beforeCredLoad = func(context.Context) { clk.Advance(6 * time.Second) }
	st.beforeProvLoad = func(context.Context) { clk.Advance(6 * time.Second) }
	st.mu.Unlock()
	if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
		t.Fatal(err)
	}
	creds.routeMu.Lock()
	rLen := len(creds.routeCache)
	creds.routeMu.Unlock()
	creds.credMu.Lock()
	cLen := len(creds.credCache)
	creds.credMu.Unlock()
	creds.provCredMu.Lock()
	pLen := len(creds.provCredCache)
	creds.provCredMu.Unlock()
	if rLen != 0 || cLen != 0 || pLen != 0 {
		t.Fatalf("queries slower than TTL must not be cached: route=%d cred=%d prov=%d", rLen, cLen, pLen)
	}
}

func TestModelGatewayCacheSingleflightEpochIsolationAndNoStaleReturn(t *testing.T) {
	t.Run("ResolveModelRoute", func(t *testing.T) {
		box := testSecretBox(t)
		st := newSealedCredStore(t, box)
		creds := NewCredentialService(st, box)
		creds.SetCacheTTL(5 * time.Second)
		creds.EnableSingleProcessCache()
		defer func() { _ = creds.Close() }()

		caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
		flight1Entered := make(chan struct{})
		flight1Release := make(chan struct{})
		var flight1Started atomic.Bool

		st.mu.Lock()
		st.routeRevisionID = "mrr_v1"
		st.beforeRouteLoad = func(context.Context) {
			if flight1Started.CompareAndSwap(false, true) {
				close(flight1Entered)
				<-flight1Release
			}
		}
		st.mu.Unlock()

		type res struct {
			rt  gateway.ModelRoute
			err error
		}
		res1Ch := make(chan res, 1)
		go func() {
			rt, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o")
			res1Ch <- res{rt, err}
		}()

		<-flight1Entered

		st.mu.Lock()
		st.routeRevisionID = "mrr_v2"
		st.mu.Unlock()
		creds.InvalidateTenant("tnt_1")

		res2Ch := make(chan res, 1)
		go func() {
			rt, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o")
			res2Ch <- res{rt, err}
		}()

		select {
		case r2 := <-res2Ch:
			if r2.err != nil || r2.rt.RevisionID != "mrr_v2" {
				t.Fatalf("concurrent request 2 got (%+v, %v), want mrr_v2", r2.rt, r2.err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("request 2 coalesced onto stale flight 1 instead of running under new epoch")
		}

		close(flight1Release)
		r1 := <-res1Ch
		if r1.err != nil || r1.rt.RevisionID != "mrr_v2" {
			t.Fatalf("request 1 after mid-flight invalidation got (%+v, %v), want fresh mrr_v2", r1.rt, r1.err)
		}
	})

	t.Run("ModelCredentialAtVersion", func(t *testing.T) {
		box := testSecretBox(t)
		st := newSealedCredStore(t, box)
		creds := NewCredentialService(st, box)
		creds.SetCacheTTL(5 * time.Second)
		creds.EnableSingleProcessCache()
		defer func() { _ = creds.Close() }()

		flight1Entered := make(chan struct{})
		flight1Release := make(chan struct{})
		var flight1Started atomic.Bool

		st.mu.Lock()
		st.beforeCredLoad = func(context.Context) {
			if flight1Started.CompareAndSwap(false, true) {
				close(flight1Entered)
				<-flight1Release
			}
		}
		st.mu.Unlock()

		type res struct {
			val string
			err error
		}
		res1Ch := make(chan res, 1)
		go func() {
			c, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt)
			res1Ch <- res{c.Value, err}
		}()

		<-flight1Entered

		enc2, aad2, err := sealSecretForDestination(box, "tnt_1", st.secretID, "sk-rotated-v2", st.boundDest)
		if err != nil {
			t.Fatal(err)
		}
		st.mu.Lock()
		st.secretEnc = enc2
		st.aadVersion = aad2
		st.mu.Unlock()
		creds.InvalidateTenant("tnt_1")

		res2Ch := make(chan res, 1)
		go func() {
			c, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt)
			res2Ch <- res{c.Value, err}
		}()

		select {
		case r2 := <-res2Ch:
			if r2.err != nil || r2.val != "sk-rotated-v2" {
				t.Fatalf("concurrent request 2 got (%q, %v), want sk-rotated-v2", r2.val, r2.err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("request 2 coalesced onto stale credential flight 1")
		}

		close(flight1Release)
		r1 := <-res1Ch
		if r1.err != nil || r1.val != "sk-rotated-v2" {
			t.Fatalf("request 1 after mid-flight rotation got (%q, %v), want sk-rotated-v2", r1.val, r1.err)
		}
	})

	t.Run("ResolveCredential_LegacyProviderAuthRevocation", func(t *testing.T) {
		box := testSecretBox(t)
		st := newSealedCredStore(t, box)
		st.legacyProvAllowed = []string{"prj_1"}
		creds := NewCredentialService(st, box)
		creds.SetCacheTTL(5 * time.Second)
		creds.EnableSingleProcessCache()
		defer func() { _ = creds.Close() }()

		flight1Entered := make(chan struct{})
		flight1Release := make(chan struct{})
		var flight1Started atomic.Bool

		st.mu.Lock()
		st.beforeProvLoad = func(context.Context) {
			if flight1Started.CompareAndSwap(false, true) {
				close(flight1Entered)
				<-flight1Release
			}
		}
		st.mu.Unlock()

		res1Ch := make(chan error, 1)
		go func() {
			_, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1")
			res1Ch <- err
		}()

		<-flight1Entered

		st.mu.Lock()
		st.legacyProvAllowed = []string{"prj_other"}
		st.mu.Unlock()
		creds.InvalidateTenant("tnt_1")

		res2Ch := make(chan error, 1)
		go func() {
			_, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1")
			res2Ch <- err
		}()

		select {
		case err2 := <-res2Ch:
			if !errors.Is(err2, gateway.ErrCredentialDenied) {
				t.Fatalf("concurrent request 2 after project revocation got %v, want ErrCredentialDenied", err2)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("request 2 coalesced onto stale /p/ credential flight 1")
		}

		close(flight1Release)
		if err1 := <-res1Ch; !errors.Is(err1, gateway.ErrCredentialDenied) {
			t.Fatalf("request 1 after mid-flight revocation got %v, want ErrCredentialDenied", err1)
		}
	})
}

func TestModelRouteDeepCloneMutationIsolation(t *testing.T) {
	bTrue, bFalse := true, false
	i32A, i32B := int32(4), int32(60)
	i64Val := int64(4096)
	iMin, iMax, iCap := 100, 5000, 2048
	expTime := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	baseURL, _ := url.Parse("https://user:pass@api.openai.com/v1")
	protoURL, _ := url.Parse("https://proto.example.com/v1")
	decURL, _ := url.Parse("https://decision.example.com/v1")

	makeOriginal := func() gateway.ModelRoute {
		return gateway.ModelRoute{
			RouteGroupID: "mrg_deep",
			ModelSlug:    "gpt-4o",
			RevisionID:   "mrr_deep",
			Strategy:     domain.RouteStrategyOrder,
			Members: []route.Member{{
				ProviderID:    "mgw_1",
				Accounts:      []string{"mga_1", "mga_2"},
				AccountLimits: map[string]route.Limits{"mga_1": {MaxConcurrency: 2, MaxRPM: 30}},
				AccountQuotas: map[string]route.AccountQuota{"mga_1": {Known: true, UsedPercent: 12.5}},
			}},
			MemberIndexes: []int{0, 1},
			BaseURLs:      map[string]*url.URL{"mgw_1": cloneURL(baseURL)},
			ProviderURLs: map[string]map[wire.Protocol]gateway.ResolvedUpstreamURL{
				"mgw_1": {
					wire.Chat: {
						URL:         cloneURL(protoURL),
						AuthHeader:  "Authorization",
						CloudConfig: domain.UpstreamCloudConfig{PluginOptions: map[string]bool{"opt_a": true}},
					},
				},
			},
			ProviderUpdatedAt: map[string]time.Time{"mgw_1": expTime},
			AccountLimits:     map[string]domain.AccountLimits{"mga_1": {MaxConcurrency: clonePtr(&i32A), MaxRPM: clonePtr(&i32B)}},
			AccountMeta:       map[string]gateway.AccountRouteMeta{"mga_1": {PlanType: "pro", TokenExpiresAt: clonePtr(&expTime)}},
			Prices:            []*gateway.ModelPriceSnapshot{{CatalogEntryID: "mce_1", Price: domain.ModelPrice{Currency: "USD", InputPerMTok: "2.5"}}},
			Skipped:           []gateway.SkippedMember{{ProviderID: "mgw_skip", Reason: "disabled"}},
			PIIMasking:        true,
			PIIConfig: &domain.PIIMaskingConfig{
				Emails:         clonePtr(&bTrue),
				Phones:         clonePtr(&bTrue),
				IPs:            clonePtr(&bFalse),
				Secrets:        clonePtr(&bTrue),
				CreditCards:    clonePtr(&bTrue),
				NationalIDs:    clonePtr(&bFalse),
				CustomTerms:    []string{"ACME-SECRET", "PROJECT-X"},
				AllowlistTerms: []string{"public@example.com"},
			},
			ContentRoutingEnabled: true,
			ContentRouting: &domain.ContentRoutingPolicy{
				Rules: []domain.ContentRoutingRule{{
					ID:                "crr_1",
					Name:              "code",
					HasTools:          clonePtr(&bTrue),
					HasImages:         clonePtr(&bFalse),
					MinMessageChars:   clonePtr(&iMin),
					MaxMessageChars:   clonePtr(&iMax),
					Keywords:          []string{"refactor", "sql"},
					TargetMemberIndex: 0,
				}},
				DecisionModel: &domain.DecisionModelConfig{
					ProviderID:   "mgw_1",
					BackendModel: "gpt-4o-mini",
					Protocol:     domain.GatewayProtocolChat,
					TimeoutMS:    1500,
					Hints:        []string{"prefer-fast"},
				},
			},
			DecisionTarget: &gateway.DecisionTarget{
				ProviderID:  "mgw_1",
				BaseURL:     cloneURL(decURL),
				CloudConfig: domain.UpstreamCloudConfig{PluginOptions: map[string]bool{"dec_opt": true}},
				Accounts:    []string{"mga_1"},
				Hints:       []string{"hint_1"},
				Price:       &gateway.ModelPriceSnapshot{CatalogEntryID: "mce_dec", Price: domain.ModelPrice{Currency: "USD", InputPerMTok: "0.1"}},
			},
			Policies: []domain.ModelGatewayPolicy{{
				ID:       "mgp_1",
				TenantID: "tnt_1",
				Name:     "strict-policy",
				Enabled:  true,
				Priority: 10,
				Mode:     domain.PolicyModeEnforce,
				Conditions: domain.ModelGatewayPolicyConditions{
					CallerKinds:     []string{domain.LLMCallerInstance},
					ProjectIDs:      []string{"prj_1"},
					RouteGroupIDs:   []string{"mrg_deep"},
					ModelSlugs:      []string{"gpt-4o"},
					Protocols:       []string{domain.GatewayProtocolChat},
					Stream:          clonePtr(&bTrue),
					RequestBytesGT:  clonePtr(&i64Val),
					TimeWindowUTC:   &domain.PolicyTimeWindowUTC{StartHour: 9, EndHour: 17},
					HasTools:        clonePtr(&bTrue),
					HasImages:       clonePtr(&bFalse),
					MinMessageChars: clonePtr(&iMin),
					MaxMessageChars: clonePtr(&iMax),
					PromptRegexes:   []string{"secret-[0-9]+"},
				},
				Actions: domain.ModelGatewayPolicyActions{
					CapMaxTokens:      clonePtr(&iCap),
					PreferProviderIDs: []string{"mgw_1"},
					InjectSystemPrompt: &domain.PolicySystemPromptAction{
						Mode:    domain.PolicySystemPromptPrepend,
						Content: "Follow corporate policy.",
					},
				},
			}},
		}
	}

	box := testSecretBox(t)
	st := newSealedCredStore(t, box)
	clk := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	creds := NewCredentialService(st, box)
	creds.SetClock(clk)
	creds.SetCacheTTL(5 * time.Second)
	creds.EnableSingleProcessCache()
	defer func() { _ = creds.Close() }()

	orig := makeOriginal()
	rk := modelRouteCacheKey{tenantID: "tnt_1", projectID: "prj_1", model: "gpt-4o"}
	g, te := creds.epochs("tnt_1")
	creds.putCachedRoute(rk, orig, clk.Now().Add(5*time.Second), clk.Now(), g, te)

	got1, _, ok := creds.getCachedRoute(rk, clk.Now())
	if !ok {
		t.Fatal("expected cached route hit")
	}

	got1.Members[0].Accounts[0] = "MUTATED"
	got1.Members[0].AccountLimits["mga_1"] = route.Limits{MaxConcurrency: 999}
	got1.Members[0].AccountQuotas["mga_1"] = route.AccountQuota{UsedPercent: 99.9}
	got1.MemberIndexes[0] = 999
	got1.BaseURLs["mgw_1"].Host = "evil.example"
	got1.BaseURLs["mgw_1"].User = url.User("evil")
	got1.ProviderURLs["mgw_1"][wire.Chat].URL.Host = "evil.example"
	got1.ProviderURLs["mgw_1"][wire.Chat].CloudConfig.PluginOptions["opt_a"] = false
	got1.ProviderUpdatedAt["mgw_1"] = time.Time{}
	*got1.AccountLimits["mga_1"].MaxConcurrency = 999
	*got1.AccountLimits["mga_1"].MaxRPM = 999
	*got1.AccountMeta["mga_1"].TokenExpiresAt = time.Time{}
	got1.Prices[0].Price.InputPerMTok = "9999"
	got1.Skipped[0].Reason = "MUTATED"

	*got1.PIIConfig.Emails = false
	*got1.PIIConfig.Phones = false
	*got1.PIIConfig.IPs = true
	*got1.PIIConfig.Secrets = false
	*got1.PIIConfig.CreditCards = false
	*got1.PIIConfig.NationalIDs = true
	got1.PIIConfig.CustomTerms[0] = "MUTATED"
	got1.PIIConfig.AllowlistTerms[0] = "MUTATED"

	*got1.ContentRouting.Rules[0].HasTools = false
	*got1.ContentRouting.Rules[0].HasImages = true
	*got1.ContentRouting.Rules[0].MinMessageChars = 999
	*got1.ContentRouting.Rules[0].MaxMessageChars = 999
	got1.ContentRouting.Rules[0].Keywords[0] = "MUTATED"
	got1.ContentRouting.DecisionModel.BackendModel = "MUTATED"
	got1.ContentRouting.DecisionModel.Hints[0] = "MUTATED"

	got1.DecisionTarget.BaseURL.Host = "evil.example"
	got1.DecisionTarget.CloudConfig.PluginOptions["dec_opt"] = false
	got1.DecisionTarget.Accounts[0] = "MUTATED"
	got1.DecisionTarget.Hints[0] = "MUTATED"
	got1.DecisionTarget.Price.Price.InputPerMTok = "9999"

	got1.Policies[0].Conditions.CallerKinds[0] = "MUTATED"
	got1.Policies[0].Conditions.ProjectIDs[0] = "MUTATED"
	got1.Policies[0].Conditions.RouteGroupIDs[0] = "MUTATED"
	got1.Policies[0].Conditions.ModelSlugs[0] = "MUTATED"
	got1.Policies[0].Conditions.Protocols[0] = "MUTATED"
	*got1.Policies[0].Conditions.Stream = false
	*got1.Policies[0].Conditions.RequestBytesGT = 999999
	got1.Policies[0].Conditions.TimeWindowUTC.StartHour = 23
	*got1.Policies[0].Conditions.HasTools = false
	*got1.Policies[0].Conditions.HasImages = true
	*got1.Policies[0].Conditions.MinMessageChars = 999
	*got1.Policies[0].Conditions.MaxMessageChars = 999
	got1.Policies[0].Conditions.PromptRegexes[0] = "MUTATED"
	*got1.Policies[0].Actions.CapMaxTokens = 1
	got1.Policies[0].Actions.PreferProviderIDs[0] = "MUTATED"
	got1.Policies[0].Actions.InjectSystemPrompt.Content = "MUTATED"

	got2, _, ok := creds.getCachedRoute(rk, clk.Now())
	if !ok {
		t.Fatal("expected second cached route hit")
	}
	if !reflect.DeepEqual(got2, makeOriginal()) {
		t.Fatalf("cached ModelRoute was mutated through returned copy!\ngot:  %+v\nwant: %+v", got2, makeOriginal())
	}

	pk := providerCredCacheKey{tenantID: "tnt_1", providerID: "mdp_1"}
	creds.putCachedProviderCred(pk, []string{"prj_1"}, []string{"prj_key_1"}, baseURL, true, []byte("sk-p"), clk.Now().Add(5*time.Second), clk.Now(), g, te)
	a1, ka1, u1, _, _, _, ok := creds.getCachedProviderCred(pk, clk.Now())
	if !ok {
		t.Fatal("expected cached provider cred hit")
	}
	a1[0] = "MUTATED"
	ka1[0] = "MUTATED"
	u1.Host = "evil.example"

	a2, ka2, u2, _, _, _, ok := creds.getCachedProviderCred(pk, clk.Now())
	if !ok {
		t.Fatal("expected second cached provider cred hit")
	}
	if !reflect.DeepEqual(a2, []string{"prj_1"}) || !reflect.DeepEqual(ka2, []string{"prj_key_1"}) || u2.Host != "api.openai.com" {
		t.Fatalf("/p/ cached provider cred was mutated: allowed=%v keyAllowed=%v host=%q", a2, ka2, u2.Host)
	}
}

func TestModelGatewayCacheSweeperZeroizesIdleExpiredCredentials(t *testing.T) {
	box := testSecretBox(t)
	st := newSealedCredStore(t, box)
	st.legacyProvAllowed = []string{"prj_1"}
	clk := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	creds := NewCredentialService(st, box)
	creds.SetClock(clk)
	creds.SetCacheTTL(5 * time.Second)
	creds.SetCacheSweepInterval(10 * time.Millisecond)
	creds.EnableSingleProcessCache()
	defer func() { _ = creds.Close() }()

	caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
	if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
		t.Fatal(err)
	}

	ck := modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "mga_1", hasExpectedTime: true, expectedUnixNS: st.providerUpdatedAt.UTC().UnixNano()}
	pk := providerCredCacheKey{tenantID: "tnt_1", providerID: "mdp_1"}
	creds.credMu.Lock()
	credSlice := creds.credCache[ck].secretBytes
	creds.credMu.Unlock()
	creds.provCredMu.Lock()
	provSlice := creds.provCredCache[pk].keyBytes
	creds.provCredMu.Unlock()

	clk.Advance(6 * time.Second)

	waitUntil(t, 2*time.Second, "sweeper to purge expired idle caches", func() bool {
		creds.routeMu.Lock()
		rLen := len(creds.routeCache)
		creds.routeMu.Unlock()
		creds.credMu.Lock()
		cLen := len(creds.credCache)
		creds.credMu.Unlock()
		creds.provCredMu.Lock()
		pLen := len(creds.provCredCache)
		creds.provCredMu.Unlock()
		return rLen == 0 && cLen == 0 && pLen == 0
	})
	assertAllBytesZero(t, "sweeper idle credSlice", credSlice)
	assertAllBytesZero(t, "sweeper idle provSlice", provSlice)
}

func TestModelGatewayCacheCloseBlocksInFlightRepopulation(t *testing.T) {
	box := testSecretBox(t)
	st := newSealedCredStore(t, box)
	st.legacyProvAllowed = []string{"prj_1"}
	clk := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	creds := NewCredentialService(st, box)
	creds.SetClock(clk)
	creds.SetCacheTTL(5 * time.Second)
	creds.EnableSingleProcessCache()

	credEntered := make(chan struct{})
	credRelease := make(chan struct{})
	provEntered := make(chan struct{})
	provRelease := make(chan struct{})
	var credOnce, provOnce sync.Once
	st.mu.Lock()
	st.beforeCredLoad = func(context.Context) {
		credOnce.Do(func() {
			close(credEntered)
			<-credRelease
		})
	}
	st.beforeProvLoad = func(context.Context) {
		provOnce.Do(func() {
			close(provEntered)
			<-provRelease
		})
	}
	st.mu.Unlock()

	credDone := make(chan error, 1)
	go func() {
		_, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt)
		credDone <- err
	}()
	provDone := make(chan error, 1)
	go func() {
		_, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1")
		provDone <- err
	}()

	<-credEntered
	<-provEntered

	if err := creds.Close(); err != nil {
		t.Fatal(err)
	}
	close(credRelease)
	close(provRelease)
	if err := <-credDone; err != nil {
		t.Fatal(err)
	}
	if err := <-provDone; err != nil {
		t.Fatal(err)
	}

	g, te := creds.epochs("tnt_1")
	creds.putCachedCred(modelCredCacheKey{tenantID: "tnt_1", providerID: "mgw_1", accountID: "mga_1"}, []byte("sk-late"), st.boundDest, st.secretID, st.secretUpdatedAt, st.providerUpdatedAt, clk.Now().Add(5*time.Second), clk.Now(), g, te)
	creds.putCachedProviderCred(providerCredCacheKey{tenantID: "tnt_1", providerID: "mdp_1"}, []string{"prj_1"}, nil, nil, true, []byte("sk-late-p"), clk.Now().Add(5*time.Second), clk.Now(), g, te)

	creds.credMu.Lock()
	cLen := len(creds.credCache)
	creds.credMu.Unlock()
	creds.provCredMu.Lock()
	pLen := len(creds.provCredCache)
	creds.provCredMu.Unlock()
	if cLen != 0 || pLen != 0 {
		t.Fatalf("closed cache must never be repopulated by in-flight or late loads: cred=%d prov=%d", cLen, pLen)
	}
}

type mockDeviceSigninStore struct {
	box        *secret.Box
	tenantID   string
	signinID   string
	providerID string
	stateEnc   []byte
	now        time.Time
	tx         *fakeNotifyTx
}

func (m *mockDeviceSigninStore) Queries() *sqlc.Queries { return sqlc.New(m) }
func (m *mockDeviceSigninStore) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return m.WithScope(ctx, store.Scope{}, fn)
}

func (m *mockDeviceSigninStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(m))
}

func (m *mockDeviceSigninStore) WithScopeTx(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	if m.tx == nil {
		return fn(sqlc.New(m), nil)
	}
	if err := fn(sqlc.New(m), m.tx); err != nil {
		_ = m.tx.Rollback(ctx)
		return err
	}
	return m.tx.Commit(ctx)
}

func (m *mockDeviceSigninStore) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (m *mockDeviceSigninStore) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &genericSliceRows{}, nil
}

func (m *mockDeviceSigninStore) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetModelGatewaySubscriptionSignin"):
		return genericSingleRow{vals: []any{
			m.signinID, m.tenantID, m.providerID,
			pgtype.Text{},
			domain.UpstreamCopilot, domain.SigninFlowDeviceCode, "", "copilot-acct",
			"ABCD-1234", "https://github.com/login/device", "", m.stateEnc,
			int32(5), int32(0), domain.SigninStatusWaiting, "",
			pgtype.Text{String: "usr_1", Valid: true},
			ts(m.now),
			ts(m.now.Add(10 * time.Minute)),
			pgtype.Text{String: "usr_1", Valid: true},
			ts(m.now), ts(m.now),
		}}
	case strings.Contains(query, "-- name: GetModelGatewaySettings"):
		return genericSingleRow{vals: []any{[]byte(`{"allow_subscription_providers":true}`)}}
	case strings.Contains(query, "-- name: GetTenantSecurityPolicy"):
		return genericSingleRow{vals: []any{[]byte(`{"model_gateway_subscription_providers":true}`)}}
	case strings.Contains(query, "-- name: FindSubscriptionAccountByExternalRef"):
		return genericSingleRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "-- name: CreateModelGatewaySecret"):
		return genericSingleRow{vals: []any{
			args[0].(string), m.tenantID, domain.SecretScopeTenant, "", "",
			args[2].(string), domain.SecretTypeAPIKey, "", "", args[3].(string),
			args[4].([]byte), args[5].(string), []string(nil), args[6].(pgtype.Text),
			ts(m.now), ts(m.now), args[7].(string), int64(1),
			pgtype.Text{},
			args[8].(string), args[9].(int16),
		}}
	case strings.Contains(query, "-- name: CreateSubscriptionGatewayAccountIfLabelFree"):
		return genericSingleRow{vals: []any{
			args[0].(string), m.tenantID, m.providerID, args[3].(pgtype.Text),
			args[4].(string), args[5].(string), args[6].(string), args[7].(string),
			args[11].(pgtype.Timestamptz), args[10].([]byte), args[14].(pgtype.Text),
			ts(m.now), ts(m.now),
			pgtype.Int4{},
			pgtype.Int4{},
			args[8].(string), args[9].(pgtype.Timestamptz), int64(1), "",
			args[12].(pgtype.Text), args[13].(pgtype.Timestamptz),
		}}
	case strings.Contains(query, "-- name: CompleteModelGatewaySubscriptionSignin"):
		return genericSingleRow{vals: []any{
			m.signinID, m.tenantID, m.providerID, args[0].(pgtype.Text),
			domain.UpstreamCopilot, domain.SigninFlowDeviceCode, "", "copilot-acct",
			"ABCD-1234", "https://github.com/login/device", "", m.stateEnc,
			int32(5), int32(0), domain.SigninStatusCompleted, "",
			pgtype.Text{String: "usr_1", Valid: true},
			ts(m.now),
			ts(m.now.Add(10 * time.Minute)),
			pgtype.Text{String: "usr_1", Valid: true},
			ts(m.now), ts(m.now),
		}}
	}
	return genericSingleRow{err: pgx.ErrNoRows}
}

type stubReadySubscriptionTransport struct {
	SubscriptionTransport
	resp gateway.SubscriptionPollDeviceResponse
}

func (s *stubReadySubscriptionTransport) PollSubscriptionDevice(context.Context, gateway.SubscriptionPollDeviceRequest) (gateway.SubscriptionPollDeviceResponse, error) {
	return s.resp, nil
}

func TestPollSingleDeviceSigninExplicitlyInvalidatesTenantCache(t *testing.T) {
	box := testSecretBox(t)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	clk := clocktest.New(now)

	pub := &fakeModelGatewayPubSub{}
	SetModelGatewayCachePublisher(pub)
	t.Cleanup(func() { SetModelGatewayCachePublisher(nil) })

	credStore := newSealedCredStore(t, box)
	creds := NewCredentialService(credStore, box)
	creds.SetClock(clk)
	creds.SetCacheTTL(5 * time.Second)
	creds.EnableSingleProcessCache()
	defer func() { _ = creds.Close() }()

	if _, err := creds.ResolveModelRoute(context.Background(), gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}, "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.ResolveModelRoute(context.Background(), gateway.Upstream{TenantID: "tnt_2", ProjectID: "prj_2"}, "gpt-4o"); err != nil {
		t.Fatal(err)
	}

	rawState, _ := json.Marshal(signinEncryptedState{DeviceID: "dev_1", UserCode: "ABCD-1234"})
	stateEnc, err := box.Seal(rawState, signinStatePurpose("tnt_1", "mgs_1"))
	if err != nil {
		t.Fatal(err)
	}
	signinStore := &mockDeviceSigninStore{
		box:        box,
		tenantID:   "tnt_1",
		signinID:   "mgs_1",
		providerID: "mgw_1",
		stateEnc:   stateEnc,
		now:        now,
	}
	tr := &stubReadySubscriptionTransport{
		resp: gateway.SubscriptionPollDeviceResponse{
			OK:                true,
			Status:            "ready",
			CredentialJSON:    `{"access_token":"ghu_test_token_1234"}`,
			ExternalAccountID: "ext_acct_1",
			DisplayIdentity:   "dev@example.com",
			PlanType:          "pro",
		},
	}
	svc := NewModelGatewayService(signinStore, audit.NewRecorder(clk), box).
		WithSubscriptionTransport(tr)

	svc.pollSingleDeviceSignin(context.Background(), tr, "tnt_1", "mgs_1", now)

	evs := pub.events()
	if len(evs) != 1 || evs[0] != (publishedCacheEvent{ModelGatewayCacheChannel, "tnt_1"}) {
		t.Fatalf("expected explicit pubsub invalidation for tnt_1, got %+v", evs)
	}
	creds.routeMu.Lock()
	_, hasTnt1 := creds.routeCache[modelRouteCacheKey{tenantID: "tnt_1", projectID: "prj_1", model: "gpt-4o"}]
	_, hasTnt2 := creds.routeCache[modelRouteCacheKey{tenantID: "tnt_2", projectID: "prj_2", model: "gpt-4o"}]
	creds.routeMu.Unlock()
	if hasTnt1 {
		t.Fatal("tnt_1 route cache was NOT invalidated after pollSingleDeviceSignin completed")
	}
	if !hasTnt2 {
		t.Fatal("tnt_2 route cache should remain intact after tnt_1 device signin")
	}
}

type spyAutoGroupReconciler struct {
	mu          sync.Mutex
	tenantCalls []string
}

func (s *spyAutoGroupReconciler) ReconcileAutoGroupsIfEnabled(context.Context) (*AutoGroupReconcileResult, error) {
	return &AutoGroupReconcileResult{}, nil
}

func (s *spyAutoGroupReconciler) ReconcileAutoGroupsForTenant(_ context.Context, tenantID string) (*AutoGroupReconcileResult, error) {
	s.mu.Lock()
	s.tenantCalls = append(s.tenantCalls, tenantID)
	s.mu.Unlock()
	return &AutoGroupReconcileResult{}, nil
}

func (s *spyAutoGroupReconciler) calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.tenantCalls))
	copy(out, s.tenantCalls)
	return out
}

func TestPollSingleDeviceSigninCommitFailureSkipsInvalidationAndReconcile(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	setup := func(t *testing.T, tx *fakeNotifyTx) (*ModelGatewayService, *CredentialService, *spyAutoGroupReconciler, *stubReadySubscriptionTransport) {
		t.Helper()
		box := testSecretBox(t)
		clk := clocktest.New(now)

		credStore := newSealedCredStore(t, box)
		creds := NewCredentialService(credStore, box)
		creds.SetClock(clk)
		creds.SetCacheTTL(5 * time.Second)
		creds.EnableSingleProcessCache()
		t.Cleanup(func() { _ = creds.Close() })

		if _, err := creds.ResolveModelRoute(context.Background(), gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		if _, err := creds.ResolveModelRoute(context.Background(), gateway.Upstream{TenantID: "tnt_2", ProjectID: "prj_2"}, "gpt-4o"); err != nil {
			t.Fatal(err)
		}

		rawState, _ := json.Marshal(signinEncryptedState{DeviceID: "dev_1", UserCode: "ABCD-1234"})
		stateEnc, err := box.Seal(rawState, signinStatePurpose("tnt_1", "mgs_1"))
		if err != nil {
			t.Fatal(err)
		}
		signinStore := &mockDeviceSigninStore{
			box:        box,
			tenantID:   "tnt_1",
			signinID:   "mgs_1",
			providerID: "mgw_1",
			stateEnc:   stateEnc,
			now:        now,
			tx:         tx,
		}
		tr := &stubReadySubscriptionTransport{
			resp: gateway.SubscriptionPollDeviceResponse{
				OK:                true,
				Status:            "ready",
				CredentialJSON:    `{"access_token":"ghu_test_token_1234"}`,
				ExternalAccountID: "ext_acct_1",
				DisplayIdentity:   "dev@example.com",
				PlanType:          "pro",
			},
		}
		reconciler := &spyAutoGroupReconciler{}
		svc := NewModelGatewayService(signinStore, audit.NewRecorder(clk), box).
			WithSubscriptionTransport(tr)
		svc.SetAutoGroupReconciler(reconciler)
		return svc, creds, reconciler, tr
	}

	hasRoute := func(creds *CredentialService, tenantID, projectID string) bool {
		creds.routeMu.Lock()
		defer creds.routeMu.Unlock()
		_, ok := creds.routeCache[modelRouteCacheKey{tenantID: tenantID, projectID: projectID, model: "gpt-4o"}]
		return ok
	}

	t.Run("commit error after callback succeeds skips local invalidation and auto-group reconcile", func(t *testing.T) {
		tx := &fakeNotifyTx{commitErr: errors.New("tx commit failed")}
		svc, creds, reconciler, tr := setup(t, tx)

		svc.pollSingleDeviceSignin(context.Background(), tr, "tnt_1", "mgs_1", now)

		if !tx.commitCalled || tx.committed {
			t.Fatalf("expected commit attempt to fail, commitCalled=%v committed=%v", tx.commitCalled, tx.committed)
		}
		if len(tx.notifies) != 1 || tx.notifies[0] != (publishedCacheEvent{ModelGatewayCacheChannel, "tnt_1"}) {
			t.Fatalf("expected transactional pg_notify to have executed prior to commit failure, got %+v", tx.notifies)
		}
		if !hasRoute(creds, "tnt_1", "prj_1") {
			t.Fatal("tnt_1 route cache must NOT be invalidated when WithScopeTx commit fails")
		}
		if calls := reconciler.calls(); len(calls) != 0 {
			t.Fatalf("auto-group reconciliation must NOT fire when WithScopeTx commit fails, got %v", calls)
		}
	})

	t.Run("pg_notify error rolls back tx and skips local invalidation and auto-group reconcile", func(t *testing.T) {
		tx := &fakeNotifyTx{notifyErr: errors.New("pg_notify failed")}
		svc, creds, reconciler, tr := setup(t, tx)

		svc.pollSingleDeviceSignin(context.Background(), tr, "tnt_1", "mgs_1", now)

		if tx.committed || !tx.rolledBack {
			t.Fatalf("expected rollback on pg_notify error, committed=%v rolledBack=%v", tx.committed, tx.rolledBack)
		}
		if !hasRoute(creds, "tnt_1", "prj_1") {
			t.Fatal("tnt_1 route cache must NOT be invalidated when pg_notify fails")
		}
		if calls := reconciler.calls(); len(calls) != 0 {
			t.Fatalf("auto-group reconciliation must NOT fire when pg_notify fails, got %v", calls)
		}
	})

	t.Run("commit success invalidates tenant cache and triggers auto-group reconcile", func(t *testing.T) {
		tx := &fakeNotifyTx{}
		svc, creds, reconciler, tr := setup(t, tx)

		svc.pollSingleDeviceSignin(context.Background(), tr, "tnt_1", "mgs_1", now)

		if !tx.committed || tx.rolledBack {
			t.Fatalf("expected tx commit, committed=%v rolledBack=%v", tx.committed, tx.rolledBack)
		}
		if len(tx.notifies) != 1 || tx.notifies[0] != (publishedCacheEvent{ModelGatewayCacheChannel, "tnt_1"}) {
			t.Fatalf("expected transactional pg_notify for tnt_1, got %+v", tx.notifies)
		}
		if hasRoute(creds, "tnt_1", "prj_1") {
			t.Fatal("tnt_1 route cache should be invalidated after commit")
		}
		if !hasRoute(creds, "tnt_2", "prj_2") {
			t.Fatal("tnt_2 route cache should remain intact after tnt_1 commit")
		}
		calls := reconciler.calls()
		if len(calls) != 1 || calls[0] != "tnt_1" {
			t.Fatalf("expected auto-group reconciliation for tnt_1 after commit, got %v", calls)
		}
	})
}

type fakeNotifyTx struct {
	pgx.Tx
	mu           sync.Mutex
	notifyErr    error
	commitErr    error
	notifies     []publishedCacheEvent
	commitCalled bool
	committed    bool
	rolledBack   bool
}

func (tx *fakeNotifyTx) Exec(_ context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if strings.Contains(sql, "pg_notify") {
		if tx.notifyErr != nil {
			return pgconn.CommandTag{}, tx.notifyErr
		}
		ch, _ := arguments[0].(string)
		payload, _ := arguments[1].(string)
		tx.notifies = append(tx.notifies, publishedCacheEvent{channel: ch, payload: payload})
	}
	return pgconn.NewCommandTag("SELECT 1"), nil
}

func (tx *fakeNotifyTx) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return genericSingleRow{vals: []any{
		"mga_1", "tnt_1", "mgw_1",
		pgtype.Text{},
		"acct", domain.AccountAuthAPIKey, "", "active",
		pgtype.Timestamptz{},
		[]byte(nil),
		pgtype.Text{},
		ts(time.Now()), ts(time.Now()),
		pgtype.Int4{},
		pgtype.Int4{},
		"",
		pgtype.Timestamptz{},
		int64(1), "",
		pgtype.Text{},
		pgtype.Timestamptz{},
	}}
}

func (tx *fakeNotifyTx) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return &genericSliceRows{}, nil
}

func (tx *fakeNotifyTx) Commit(_ context.Context) error {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	tx.commitCalled = true
	if tx.commitErr != nil {
		return tx.commitErr
	}
	tx.committed = true
	return nil
}

func (tx *fakeNotifyTx) Rollback(_ context.Context) error {
	tx.mu.Lock()
	tx.rolledBack = true
	tx.mu.Unlock()
	return nil
}

type fakeTransactionalStore struct {
	mu        sync.Mutex
	notifyErr error
	lastTx    *fakeNotifyTx
}

func (s *fakeTransactionalStore) Queries() *sqlc.Queries { return sqlc.New(s.lastTx) }
func (s *fakeTransactionalStore) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *fakeTransactionalStore) WithScope(ctx context.Context, sc store.Scope, fn func(*sqlc.Queries) error) error {
	return s.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

func (s *fakeTransactionalStore) WithScopeTx(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.mu.Lock()
	tx := &fakeNotifyTx{notifyErr: s.notifyErr}
	s.lastTx = tx
	s.mu.Unlock()
	if err := fn(sqlc.New(tx), tx); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}

func TestTransactionalPgNotifyRollbackOnFailureAndCommitInvalidation(t *testing.T) {
	box := testSecretBox(t)
	credStore := newSealedCredStore(t, box)
	creds := NewCredentialService(credStore, box)
	creds.SetCacheTTL(5 * time.Second)
	creds.EnableSingleProcessCache()
	defer func() { _ = creds.Close() }()

	warmRoute := func() {
		t.Helper()
		if _, err := creds.ResolveModelRoute(context.Background(), gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
	}
	hasCachedRoute := func() bool {
		creds.routeMu.Lock()
		defer creds.routeMu.Unlock()
		_, ok := creds.routeCache[modelRouteCacheKey{tenantID: "tnt_1", projectID: "prj_1", model: "gpt-4o"}]
		return ok
	}

	adminCtx := tenant.With(
		auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"}),
		tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin},
	)

	t.Run("withGatewayChange rolls back when pg_notify fails", func(t *testing.T) {
		warmRoute()
		if !hasCachedRoute() {
			t.Fatal("expected route cache to be warm")
		}
		txStore := &fakeTransactionalStore{notifyErr: errors.New("pg_notify failed")}
		err := withGatewayChange(adminCtx, txStore, nil, authz.ModelGatewayManage, func(*sqlc.Queries, string, string) error {
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "pg_notify failed") {
			t.Fatalf("expected pg_notify error, got %v", err)
		}
		if txStore.lastTx.committed || !txStore.lastTx.rolledBack {
			t.Fatalf("expected transaction rollback on pg_notify failure, committed=%v rolledBack=%v", txStore.lastTx.committed, txStore.lastTx.rolledBack)
		}
		if !hasCachedRoute() {
			t.Fatal("failed/rolled-back transaction must not invalidate local cache")
		}
	})

	t.Run("withGatewayChange emits pg_notify in tx and invalidates locally on commit", func(t *testing.T) {
		warmRoute()
		txStore := &fakeTransactionalStore{}
		if err := withGatewayChange(adminCtx, txStore, nil, authz.ModelGatewayManage, func(*sqlc.Queries, string, string) error {
			return nil
		}); err != nil {
			t.Fatalf("withGatewayChange: %v", err)
		}
		if !txStore.lastTx.committed || txStore.lastTx.rolledBack {
			t.Fatalf("expected committed tx, committed=%v rolledBack=%v", txStore.lastTx.committed, txStore.lastTx.rolledBack)
		}
		if len(txStore.lastTx.notifies) != 1 || txStore.lastTx.notifies[0] != (publishedCacheEvent{ModelGatewayCacheChannel, "tnt_1"}) {
			t.Fatalf("expected single transactional pg_notify for tnt_1, got %+v", txStore.lastTx.notifies)
		}
		if hasCachedRoute() {
			t.Fatal("expected local cache invalidation after commit")
		}
	})

	t.Run("MarkSubscriptionAccountRevoked uses WithScopeTx and rolls back on pg_notify failure", func(t *testing.T) {
		warmRoute()
		txStore := &fakeTransactionalStore{notifyErr: errors.New("notify boom")}
		svc := NewCredentialService(txStore, box)
		defer func() { _ = svc.Close() }()
		if err := svc.MarkSubscriptionAccountRevoked(context.Background(), "tnt_1", "mgw_1", "mga_1", "UPSTREAM_ACCOUNT_REVOKED"); err == nil {
			t.Fatal("expected error when pg_notify fails inside MarkSubscriptionAccountRevoked")
		}
		if txStore.lastTx.committed || !txStore.lastTx.rolledBack {
			t.Fatalf("expected rollback, committed=%v rolledBack=%v", txStore.lastTx.committed, txStore.lastTx.rolledBack)
		}

		txStore.notifyErr = nil
		if err := svc.MarkSubscriptionAccountRevoked(context.Background(), "tnt_1", "mgw_1", "mga_1", "UPSTREAM_ACCOUNT_REVOKED"); err != nil {
			t.Fatalf("MarkSubscriptionAccountRevoked: %v", err)
		}
		if !txStore.lastTx.committed || len(txStore.lastTx.notifies) != 1 || txStore.lastTx.notifies[0] != (publishedCacheEvent{ModelGatewayCacheChannel, "tnt_1"}) {
			t.Fatalf("expected committed tx with pg_notify for tnt_1, committed=%v notifies=%+v", txStore.lastTx.committed, txStore.lastTx.notifies)
		}
		if hasCachedRoute() {
			t.Fatal("expected local cache invalidation after MarkSubscriptionAccountRevoked commit")
		}
	})

	t.Run("wildcard payload emitted for platform-wide config change", func(t *testing.T) {
		tx := &fakeNotifyTx{}
		if err := notifyModelGatewayConfigChangedTx(context.Background(), tx, ""); err != nil {
			t.Fatalf("notifyModelGatewayConfigChangedTx: %v", err)
		}
		if len(tx.notifies) != 1 || tx.notifies[0] != (publishedCacheEvent{ModelGatewayCacheChannel, "*"}) {
			t.Fatalf("expected wildcard pg_notify, got %+v", tx.notifies)
		}
	})
}

func TestSingleflightRejectsExpiredResultForConcurrentCallers(t *testing.T) {
	t.Run("ResolveModelRoute", func(t *testing.T) {
		box := testSecretBox(t)
		st := newSealedCredStore(t, box)
		st.routeRevisionID = "mrr_expired_v1"
		clk := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
		creds := NewCredentialService(st, box)
		creds.SetClock(clk)
		creds.SetCacheTTL(5 * time.Second)
		creds.EnableSingleProcessCache()
		defer func() { _ = creds.Close() }()

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		st.mu.Lock()
		st.beforeRouteLoad = func(context.Context) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		st.mu.Unlock()

		caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
		res1Ch := make(chan gateway.ModelRoute, 1)
		err1Ch := make(chan error, 1)
		go func() {
			rt, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o")
			res1Ch <- rt
			err1Ch <- err
		}()
		<-entered

		// Caller 2 joins mid-flight before TTL expires.
		clk.Advance(2 * time.Second)
		res2Ch := make(chan gateway.ModelRoute, 1)
		err2Ch := make(chan error, 1)
		go func() {
			rt, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o")
			res2Ch <- rt
			err2Ch <- err
		}()
		// Give caller 2 time to coalesce into the active singleflight.
		time.Sleep(25 * time.Millisecond)

		// Flight exceeds TTL (total 6s > 5s) and underlying state updates to v2.
		clk.Advance(4 * time.Second)
		st.mu.Lock()
		st.routeRevisionID = "mrr_fresh_v2"
		st.mu.Unlock()
		close(release)

		if err := <-err1Ch; err != nil {
			t.Fatalf("caller 1 error: %v", err)
		}
		if err := <-err2Ch; err != nil {
			t.Fatalf("caller 2 error: %v", err)
		}
		rt1, rt2 := <-res1Ch, <-res2Ch
		if rt1.RevisionID != "mrr_fresh_v2" {
			t.Fatalf("caller 1 received expired snapshot %q, want mrr_fresh_v2", rt1.RevisionID)
		}
		if rt2.RevisionID != "mrr_fresh_v2" {
			t.Fatalf("caller 2 received expired snapshot %q, want mrr_fresh_v2", rt2.RevisionID)
		}
	})

	t.Run("ModelCredentialAtVersion", func(t *testing.T) {
		box := testSecretBox(t)
		st := newSealedCredStore(t, box)
		clk := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
		creds := NewCredentialService(st, box)
		creds.SetClock(clk)
		creds.SetCacheTTL(5 * time.Second)
		creds.EnableSingleProcessCache()
		defer func() { _ = creds.Close() }()

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		st.mu.Lock()
		st.beforeCredLoad = func(context.Context) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		st.mu.Unlock()

		res1Ch := make(chan string, 1)
		err1Ch := make(chan error, 1)
		go func() {
			c, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt)
			res1Ch <- c.Value
			err1Ch <- err
		}()
		<-entered

		clk.Advance(2 * time.Second)
		res2Ch := make(chan string, 1)
		err2Ch := make(chan error, 1)
		go func() {
			c, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt)
			res2Ch <- c.Value
			err2Ch <- err
		}()
		time.Sleep(25 * time.Millisecond)

		clk.Advance(4 * time.Second)
		freshEnc, aadVer, err := sealSecretForDestination(box, "tnt_1", st.secretID, "sk-fresh-v2", st.boundDest)
		if err != nil {
			t.Fatal(err)
		}
		st.mu.Lock()
		st.secretEnc = freshEnc
		st.aadVersion = aadVer
		st.mu.Unlock()
		close(release)

		if err := <-err1Ch; err != nil {
			t.Fatalf("caller 1 error: %v", err)
		}
		if err := <-err2Ch; err != nil {
			t.Fatalf("caller 2 error: %v", err)
		}
		v1, v2 := <-res1Ch, <-res2Ch
		if v1 != "sk-fresh-v2" {
			t.Fatalf("caller 1 received expired credential %q, want sk-fresh-v2", v1)
		}
		if v2 != "sk-fresh-v2" {
			t.Fatalf("caller 2 received expired credential %q, want sk-fresh-v2", v2)
		}
	})

	t.Run("ResolveCredential", func(t *testing.T) {
		box := testSecretBox(t)
		st := newSealedCredStore(t, box)
		st.legacyProvAllowed = []string{"prj_1"}
		clk := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
		creds := NewCredentialService(st, box)
		creds.SetClock(clk)
		creds.SetCacheTTL(5 * time.Second)
		creds.EnableSingleProcessCache()
		defer func() { _ = creds.Close() }()

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		st.mu.Lock()
		st.beforeProvLoad = func(context.Context) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		st.mu.Unlock()

		res1Ch := make(chan string, 1)
		err1Ch := make(chan error, 1)
		go func() {
			up, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1")
			res1Ch <- up.Key
			err1Ch <- err
		}()
		<-entered

		clk.Advance(2 * time.Second)
		res2Ch := make(chan string, 1)
		err2Ch := make(chan error, 1)
		go func() {
			up, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1")
			res2Ch <- up.Key
			err2Ch <- err
		}()
		time.Sleep(25 * time.Millisecond)

		clk.Advance(4 * time.Second)
		freshEnc, aadVer, err := sealSecretForDestination(box, "tnt_1", st.legacySecretID, "sk-legacy-fresh-v2", st.legacyBoundDest)
		if err != nil {
			t.Fatal(err)
		}
		st.mu.Lock()
		st.legacyProvKeyEnc = freshEnc
		st.legacyAadVersion = aadVer
		st.mu.Unlock()
		close(release)

		if err := <-err1Ch; err != nil {
			t.Fatalf("caller 1 error: %v", err)
		}
		if err := <-err2Ch; err != nil {
			t.Fatalf("caller 2 error: %v", err)
		}
		k1, k2 := <-res1Ch, <-res2Ch
		if k1 != "sk-legacy-fresh-v2" {
			t.Fatalf("caller 1 received expired /p/ key %q, want sk-legacy-fresh-v2", k1)
		}
		if k2 != "sk-legacy-fresh-v2" {
			t.Fatalf("caller 2 received expired /p/ key %q, want sk-legacy-fresh-v2", k2)
		}
	})
}

func TestResolveCredentialAuthBeforeDecryptOnCacheMiss(t *testing.T) {
	t.Run("unauthorized project against corrupted ciphertext returns ErrCredentialDenied and skips cache", func(t *testing.T) {
		for _, cacheEnabled := range []bool{true, false} {
			name := "cache_disabled"
			if cacheEnabled {
				name = "cache_enabled"
			}
			t.Run(name, func(t *testing.T) {
				box := testSecretBox(t)
				st := newSealedCredStore(t, box)
				st.callerProjects = map[string]string{
					"ins_auth":   "prj_auth",
					"ins_unauth": "prj_unauth",
				}
				st.legacyProvAllowed = []string{"prj_auth"}
				st.legacyProvKeyEnc = []byte("corrupted-ciphertext-must-not-be-decrypted")
				creds := NewCredentialService(st, box)
				if cacheEnabled {
					creds.SetCacheTTL(5 * time.Second)
					creds.EnableSingleProcessCache()
				} else {
					creds.SetCacheTTL(-1)
				}
				defer func() { _ = creds.Close() }()

				meta, err := creds.ResolveCredential(context.Background(), "ins_unauth", "abc123", "mdp_1")
				if !errors.Is(err, gateway.ErrCredentialDenied) {
					t.Fatalf("unauthorized project against corrupted ciphertext got err=%v, want gateway.ErrCredentialDenied (403)", err)
				}
				if meta.ProviderID != "mdp_1" {
					t.Fatalf("expected meta.ProviderID=mdp_1 on ErrCredentialDenied, got %q", meta.ProviderID)
				}
				creds.provCredMu.Lock()
				cacheLen := len(creds.provCredCache)
				creds.provCredMu.Unlock()
				if cacheLen != 0 {
					t.Fatalf("unauthorized miss must not populate provCredCache, len=%d", cacheLen)
				}

				// Also verify key-level project restriction denies before decryption.
				st.mu.Lock()
				st.legacyProvAllowed = []string{"prj_auth", "prj_unauth"}
				st.legacyKeyAllowed = []string{"prj_auth"}
				st.mu.Unlock()
				if _, err := creds.ResolveCredential(context.Background(), "ins_unauth", "abc123", "mdp_1"); !errors.Is(err, gateway.ErrCredentialDenied) {
					t.Fatalf("key-denied project against corrupted ciphertext got err=%v, want gateway.ErrCredentialDenied", err)
				}

				// Authorized project against corrupted ciphertext still hits decryption error (503).
				_, err = creds.ResolveCredential(context.Background(), "ins_auth", "abc123", "mdp_1")
				if err == nil || errors.Is(err, gateway.ErrCredentialDenied) {
					t.Fatalf("authorized project against corrupted ciphertext should receive decrypt error, got %v", err)
				}
			})
		}
	})

	t.Run("concurrent authorized leader and unauthorized follower do not bypass auth", func(t *testing.T) {
		box := testSecretBox(t)
		st := newSealedCredStore(t, box)
		st.callerProjects = map[string]string{
			"ins_auth":   "prj_auth",
			"ins_unauth": "prj_unauth",
		}
		st.legacyProvAllowed = []string{"prj_auth"}
		creds := NewCredentialService(st, box)
		creds.SetCacheTTL(5 * time.Second)
		creds.EnableSingleProcessCache()
		defer func() { _ = creds.Close() }()

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		st.mu.Lock()
		st.beforeProvLoad = func(context.Context) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		st.mu.Unlock()

		authErrCh := make(chan error, 1)
		authUpCh := make(chan gateway.Upstream, 1)
		go func() {
			up, err := creds.ResolveCredential(context.Background(), "ins_auth", "abc123", "mdp_1")
			authUpCh <- up
			authErrCh <- err
		}()
		<-entered

		unauthErrCh := make(chan error, 1)
		go func() {
			_, err := creds.ResolveCredential(context.Background(), "ins_unauth", "abc123", "mdp_1")
			unauthErrCh <- err
		}()
		time.Sleep(25 * time.Millisecond)
		close(release)

		if err := <-authErrCh; err != nil {
			t.Fatalf("authorized caller failed: %v", err)
		}
		if up := <-authUpCh; up.Key != "sk-legacy-secret-9999" {
			t.Fatalf("authorized caller key = %q, want sk-legacy-secret-9999", up.Key)
		}
		if err := <-unauthErrCh; !errors.Is(err, gateway.ErrCredentialDenied) {
			t.Fatalf("unauthorized follower got err=%v, want gateway.ErrCredentialDenied", err)
		}
	})

	t.Run("concurrent unauthorized leader and authorized follower both get exact outcomes", func(t *testing.T) {
		box := testSecretBox(t)
		st := newSealedCredStore(t, box)
		st.callerProjects = map[string]string{
			"ins_auth":   "prj_auth",
			"ins_unauth": "prj_unauth",
		}
		st.legacyProvAllowed = []string{"prj_auth"}
		creds := NewCredentialService(st, box)
		creds.SetCacheTTL(5 * time.Second)
		creds.EnableSingleProcessCache()
		defer func() { _ = creds.Close() }()

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		st.mu.Lock()
		st.beforeProvLoad = func(context.Context) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		st.mu.Unlock()

		unauthErrCh := make(chan error, 1)
		go func() {
			_, err := creds.ResolveCredential(context.Background(), "ins_unauth", "abc123", "mdp_1")
			unauthErrCh <- err
		}()
		<-entered

		authErrCh := make(chan error, 1)
		authUpCh := make(chan gateway.Upstream, 1)
		go func() {
			up, err := creds.ResolveCredential(context.Background(), "ins_auth", "abc123", "mdp_1")
			authUpCh <- up
			authErrCh <- err
		}()
		time.Sleep(25 * time.Millisecond)
		close(release)

		if err := <-unauthErrCh; !errors.Is(err, gateway.ErrCredentialDenied) {
			t.Fatalf("unauthorized leader got err=%v, want gateway.ErrCredentialDenied", err)
		}
		if err := <-authErrCh; err != nil {
			t.Fatalf("authorized follower failed when unauthorized caller led flight: %v", err)
		}
		if up := <-authUpCh; up.Key != "sk-legacy-secret-9999" {
			t.Fatalf("authorized follower key = %q, want sk-legacy-secret-9999", up.Key)
		}
	})

	t.Run("concurrent authorized leader on corrupted ciphertext still returns 403 to unauthorized follower", func(t *testing.T) {
		box := testSecretBox(t)
		st := newSealedCredStore(t, box)
		st.callerProjects = map[string]string{
			"ins_auth":   "prj_auth",
			"ins_unauth": "prj_unauth",
		}
		st.legacyProvAllowed = []string{"prj_auth"}
		st.legacyProvKeyEnc = []byte("corrupted-ciphertext")
		creds := NewCredentialService(st, box)
		creds.SetCacheTTL(5 * time.Second)
		creds.EnableSingleProcessCache()
		defer func() { _ = creds.Close() }()

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		st.mu.Lock()
		st.beforeProvLoad = func(context.Context) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		st.mu.Unlock()

		authErrCh := make(chan error, 1)
		go func() {
			_, err := creds.ResolveCredential(context.Background(), "ins_auth", "abc123", "mdp_1")
			authErrCh <- err
		}()
		<-entered

		unauthErrCh := make(chan error, 1)
		go func() {
			_, err := creds.ResolveCredential(context.Background(), "ins_unauth", "abc123", "mdp_1")
			unauthErrCh <- err
		}()
		time.Sleep(25 * time.Millisecond)
		close(release)

		if err := <-unauthErrCh; !errors.Is(err, gateway.ErrCredentialDenied) {
			t.Fatalf("unauthorized follower got err=%v, want gateway.ErrCredentialDenied (403)", err)
		}
		if err := <-authErrCh; err == nil || errors.Is(err, gateway.ErrCredentialDenied) {
			t.Fatalf("authorized leader should get decrypt error, got %v", err)
		}
	})

	t.Run("multiple authorized projects coalesce in singleflight and verify independently", func(t *testing.T) {
		box := testSecretBox(t)
		st := newSealedCredStore(t, box)
		st.callerProjects = map[string]string{
			"ins_p1": "prj_1",
			"ins_p2": "prj_2",
		}
		st.legacyProvAllowed = []string{"prj_1", "prj_2"}
		creds := NewCredentialService(st, box)
		creds.SetCacheTTL(5 * time.Second)
		creds.EnableSingleProcessCache()
		defer func() { _ = creds.Close() }()

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		st.mu.Lock()
		st.beforeProvLoad = func(context.Context) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		st.mu.Unlock()

		err1 := make(chan error, 1)
		err2 := make(chan error, 1)
		go func() {
			_, err := creds.ResolveCredential(context.Background(), "ins_p1", "abc123", "mdp_1")
			err1 <- err
		}()
		<-entered
		go func() {
			_, err := creds.ResolveCredential(context.Background(), "ins_p2", "abc123", "mdp_1")
			err2 <- err
		}()
		time.Sleep(25 * time.Millisecond)
		close(release)

		if err := <-err1; err != nil {
			t.Fatalf("prj_1 failed: %v", err)
		}
		if err := <-err2; err != nil {
			t.Fatalf("prj_2 failed: %v", err)
		}
		if got := st.provLoads.Load(); got != 1 {
			t.Fatalf("expected 1 coalesced DB load for two authorized projects, got %d", got)
		}
	})
}

func TestSetCacheTTLConcurrentRaceWithResolvers(t *testing.T) {
	box := testSecretBox(t)
	st := newSealedCredStore(t, box)
	st.legacyProvAllowed = []string{"prj_1"}
	creds := NewCredentialService(st, box)
	creds.EnableSingleProcessCache()
	defer func() { _ = creds.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ttls := []time.Duration{5 * time.Second, -1, 100 * time.Millisecond, 0, time.Second}
		for i := range 200 {
			creds.SetCacheTTL(ttls[i%len(ttls)])
		}
		cancel()
	}()

	caller := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}
	for range 4 {
		wg.Add(3)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				if _, err := creds.ResolveModelRoute(context.Background(), caller, "gpt-4o"); err != nil {
					t.Errorf("ResolveModelRoute: %v", err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				if _, err := creds.ModelCredentialAtVersion(context.Background(), "tnt_1", "mgw_1", "mga_1", st.providerUpdatedAt); err != nil {
					t.Errorf("ModelCredentialAtVersion: %v", err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				if _, err := creds.ResolveCredential(context.Background(), "ins_1", "abc123", "mdp_1"); err != nil {
					t.Errorf("ResolveCredential: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestResolveCredentialProviderIDMetaSemantics(t *testing.T) {
	for _, cacheEnabled := range []bool{true, false} {
		name := "cache_disabled"
		if cacheEnabled {
			name = "cache_enabled"
		}
		t.Run(name, func(t *testing.T) {
			newSvc := func(t *testing.T) (*CredentialService, *mockCredStore) {
				t.Helper()
				box := testSecretBox(t)
				st := newSealedCredStore(t, box)
				st.callerProjects = map[string]string{
					"ins_auth":   "prj_auth",
					"ins_unauth": "prj_unauth",
				}
				st.legacyProvAllowed = []string{"prj_auth"}
				creds := NewCredentialService(st, box)
				if cacheEnabled {
					creds.SetCacheTTL(5 * time.Second)
					creds.EnableSingleProcessCache()
				} else {
					creds.SetCacheTTL(-1)
				}
				t.Cleanup(func() { _ = creds.Close() })
				return creds, st
			}

			t.Run("unknown provider leaves meta.ProviderID empty", func(t *testing.T) {
				creds, st := newSvc(t)
				st.mu.Lock()
				st.provErr = pgx.ErrNoRows
				st.mu.Unlock()

				meta, err := creds.ResolveCredential(context.Background(), "ins_auth", "abc123", "mdp_unknown_caller_supplied")
				if !errors.Is(err, gateway.ErrCredentialDenied) {
					t.Fatalf("unknown provider err = %v, want gateway.ErrCredentialDenied", err)
				}
				if meta.ProviderID != "" {
					t.Fatalf("unknown provider meta.ProviderID = %q, want empty", meta.ProviderID)
				}
				creds.provCredMu.Lock()
				cacheLen := len(creds.provCredCache)
				creds.provCredMu.Unlock()
				if cacheLen != 0 {
					t.Fatalf("unknown provider must not be cached, len=%d", cacheLen)
				}
			})

			t.Run("db error leaves meta.ProviderID empty", func(t *testing.T) {
				creds, st := newSvc(t)
				st.mu.Lock()
				st.provErr = errors.New("connection reset")
				st.mu.Unlock()

				meta, err := creds.ResolveCredential(context.Background(), "ins_auth", "abc123", "mdp_1")
				if err == nil || errors.Is(err, gateway.ErrCredentialDenied) {
					t.Fatalf("db error got %v, want non-denied error", err)
				}
				if meta.ProviderID != "" {
					t.Fatalf("db error meta.ProviderID = %q, want empty", meta.ProviderID)
				}
			})

			t.Run("existing project-denied provider preserves meta.ProviderID", func(t *testing.T) {
				creds, _ := newSvc(t)
				meta, err := creds.ResolveCredential(context.Background(), "ins_unauth", "abc123", "mdp_1")
				if !errors.Is(err, gateway.ErrCredentialDenied) {
					t.Fatalf("project-denied err = %v, want gateway.ErrCredentialDenied", err)
				}
				if meta.ProviderID != "mdp_1" {
					t.Fatalf("project-denied meta.ProviderID = %q, want mdp_1", meta.ProviderID)
				}
			})

			t.Run("existing bound-destination-denied provider preserves meta.ProviderID", func(t *testing.T) {
				creds, st := newSvc(t)
				st.mu.Lock()
				st.legacyBoundDest = "https://other.example.com"
				st.mu.Unlock()

				meta, err := creds.ResolveCredential(context.Background(), "ins_auth", "abc123", "mdp_1")
				if !errors.Is(err, gateway.ErrCredentialDenied) {
					t.Fatalf("bound-destination-denied err = %v, want gateway.ErrCredentialDenied", err)
				}
				if meta.ProviderID != "mdp_1" {
					t.Fatalf("bound-destination-denied meta.ProviderID = %q, want mdp_1", meta.ProviderID)
				}
			})

			t.Run("existing decrypt-error provider preserves meta.ProviderID", func(t *testing.T) {
				creds, st := newSvc(t)
				st.mu.Lock()
				st.legacyProvKeyEnc = []byte("corrupted-ciphertext")
				st.mu.Unlock()

				meta, err := creds.ResolveCredential(context.Background(), "ins_auth", "abc123", "mdp_1")
				if err == nil || errors.Is(err, gateway.ErrCredentialDenied) {
					t.Fatalf("decrypt error got %v, want non-denied error", err)
				}
				if meta.ProviderID != "mdp_1" {
					t.Fatalf("decrypt error meta.ProviderID = %q, want mdp_1", meta.ProviderID)
				}
			})

			t.Run("existing allowed then cached project-denied preserves meta.ProviderID", func(t *testing.T) {
				creds, _ := newSvc(t)
				up, err := creds.ResolveCredential(context.Background(), "ins_auth", "abc123", "mdp_1")
				if err != nil {
					t.Fatalf("allowed provider err = %v", err)
				}
				if up.ProviderID != "mdp_1" {
					t.Fatalf("allowed provider meta.ProviderID = %q, want mdp_1", up.ProviderID)
				}
				meta, err := creds.ResolveCredential(context.Background(), "ins_unauth", "abc123", "mdp_1")
				if !errors.Is(err, gateway.ErrCredentialDenied) {
					t.Fatalf("project-denied after cache warm err = %v, want gateway.ErrCredentialDenied", err)
				}
				if meta.ProviderID != "mdp_1" {
					t.Fatalf("project-denied after cache warm meta.ProviderID = %q, want mdp_1", meta.ProviderID)
				}
			})
		})
	}
}
