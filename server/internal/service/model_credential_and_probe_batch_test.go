package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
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
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errCredProbeBatchQueued = errors.New("test: sqlc query queued into credential/probe read batch")

type credProbeCapturedQuery struct {
	sql  string
	args []any
}

type credProbeCaptureDBTX struct {
	queries []credProbeCapturedQuery
}

func (c *credProbeCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, credProbeCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errCredProbeBatchQueued
}

func (c *credProbeCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, credProbeCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errCredProbeBatchQueued
}

func (c *credProbeCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, credProbeCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return credProbeCaptureRow{}
}

type credProbeCaptureRow struct{}

func (credProbeCaptureRow) Scan(_ ...any) error { return errCredProbeBatchQueued }

type credProbeReplayDBTX struct {
	db       *credProbeFakeDB
	captured []credProbeCapturedQuery
	used     int
}

func (r *credProbeReplayDBTX) nextCaptured() (credProbeCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return credProbeCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *credProbeReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *credProbeReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *credProbeReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return errRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type credProbeCountingDBTX struct {
	db     *credProbeFakeDB
	onCall func()
}

func (c *credProbeCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *credProbeCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *credProbeCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type credProbeStructRow[T any] struct {
	val T
}

func (r credProbeStructRow[T]) Scan(dest ...any) error {
	rv := reflect.ValueOf(r.val)
	if rv.Kind() != reflect.Struct {
		if len(dest) != 1 {
			return fmt.Errorf("scalar row scan dest len %d != 1", len(dest))
		}
		reflect.ValueOf(dest[0]).Elem().Set(rv)
		return nil
	}
	if len(dest) != rv.NumField() {
		return fmt.Errorf("struct row %T scan dest len %d != field count %d", r.val, len(dest), rv.NumField())
	}
	for i := range rv.NumField() {
		reflect.ValueOf(dest[i]).Elem().Set(rv.Field(i))
	}
	return nil
}

type credProbeFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	connCreds    map[string]sqlc.GetModelGatewayConnectionCredentialRow
	accountCreds map[string]sqlc.GetModelGatewayAccountCredentialRow

	providers        []sqlc.ListModelRouteProvidersRow
	accounts         []sqlc.ListModelRouteAccountsRow
	pluginStates     []sqlc.ListTenantModelGatewayPluginStatesRow
	tenantPlugins    map[string]sqlc.ModelGatewayProviderPlugin
	gatewaySettings  []byte
	securityPolicies map[string][]byte

	connCredErr       error
	accountCredErr    error
	listProvidersErr  error
	listAccountsErr   error
	pluginStatesErr   error
	settingsErr       error
	securityPolicyErr error
	tenantPluginErr   error

	queryOrder []string
	queries    atomic.Int64
}

func (d *credProbeFakeDB) recordQuery(name string) {
	d.queries.Add(1)
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.queryOrder = append(d.queryOrder, name)
	d.mu.Unlock()
}

func (d *credProbeFakeDB) history() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.queryOrder)
}

func (d *credProbeFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *credProbeFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "name: GetModelGatewayConnectionCredential :one"):
		d.recordQuery("GetModelGatewayConnectionCredential")
		if len(args) != 2 {
			return errRow{err: fmt.Errorf("GetModelGatewayConnectionCredential args=%d want 2", len(args))}
		}
		tenantID, _ := args[0].(string)
		providerID, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.connCredErr
		row, ok := d.connCreds[tenantID+"|"+providerID]
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return credProbeStructRow[sqlc.GetModelGatewayConnectionCredentialRow]{val: row}

	case strings.Contains(sql, "name: GetModelGatewayAccountCredential :one"):
		d.recordQuery("GetModelGatewayAccountCredential")
		if len(args) != 3 {
			return errRow{err: fmt.Errorf("GetModelGatewayAccountCredential args=%d want 3", len(args))}
		}
		tenantID, _ := args[0].(string)
		providerID, _ := args[1].(string)
		accountID, _ := args[2].(string)
		d.mu.Lock()
		qErr := d.accountCredErr
		row, ok := d.accountCreds[tenantID+"|"+providerID+"|"+accountID]
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return credProbeStructRow[sqlc.GetModelGatewayAccountCredentialRow]{val: row}

	case strings.Contains(sql, "name: GetModelGatewaySettings :one"):
		d.recordQuery("GetModelGatewaySettings")
		d.mu.Lock()
		qErr := d.settingsErr
		raw := slices.Clone(d.gatewaySettings)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		return credProbeStructRow[[]byte]{val: raw}

	case strings.Contains(sql, "name: GetTenantSecurityPolicy :one"):
		d.recordQuery("GetTenantSecurityPolicy")
		tenantID, _ := args[0].(string)
		d.mu.Lock()
		qErr := d.securityPolicyErr
		raw, ok := d.securityPolicies[tenantID]
		rawCopy := slices.Clone(raw)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return credProbeStructRow[[]byte]{val: rawCopy}

	case strings.Contains(sql, "name: GetTenantProviderPlugin :one"):
		d.recordQuery("GetTenantProviderPlugin")
		if len(args) != 2 {
			return errRow{err: fmt.Errorf("GetTenantProviderPlugin args=%d want 2", len(args))}
		}
		tenantID, _ := args[0].(string)
		pluginID, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.tenantPluginErr
		row, ok := d.tenantPlugins[tenantID+"|"+pluginID]
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return credProbeStructRow[sqlc.ModelGatewayProviderPlugin]{val: row}

	default:
		d.queries.Add(1)
		return errRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

func (d *credProbeFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "name: ListModelRouteProviders :many"):
		d.recordQuery("ListModelRouteProviders")
		pids, _ := args[1].([]string)
		d.mu.Lock()
		qErr := d.listProvidersErr
		providers := slices.Clone(d.providers)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ListModelRouteProvidersRow
		for _, p := range providers {
			if slices.Contains(pids, p.ID) {
				out = append(out, p)
			}
		}
		return &structRows[sqlc.ListModelRouteProvidersRow]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListModelRouteAccounts :many"):
		d.recordQuery("ListModelRouteAccounts")
		pids, _ := args[1].([]string)
		d.mu.Lock()
		qErr := d.listAccountsErr
		accounts := slices.Clone(d.accounts)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ListModelRouteAccountsRow
		for _, a := range accounts {
			if slices.Contains(pids, a.ProviderID) {
				out = append(out, a)
			}
		}
		return &structRows[sqlc.ListModelRouteAccountsRow]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListTenantModelGatewayPluginStates :many"):
		d.recordQuery("ListTenantModelGatewayPluginStates")
		d.mu.Lock()
		qErr := d.pluginStatesErr
		states := slices.Clone(d.pluginStates)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		return &structRows[sqlc.ListTenantModelGatewayPluginStatesRow]{rows: states, idx: -1}, nil

	default:
		d.queries.Add(1)
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

type credProbeBaseStore struct {
	db          *credProbeFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	txs            atomic.Int64
	rtts           atomic.Int64
}

func (s *credProbeBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *credProbeBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *credProbeBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.txs.Add(1)
	s.addRTT(1)
	err := fn(sqlc.New(&credProbeCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *credProbeBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.txs.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&credProbeCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *credProbeBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

type credProbeFallbackStore struct {
	credProbeBaseStore
}

type credProbeBatchStore struct {
	credProbeBaseStore
}

func (s *credProbeBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}

	capDB := &credProbeCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errCredProbeBatchQueued) {
			return err
		}
		delta := len(capDB.queries) - before
		if delta > 1 {
			return fmt.Errorf("store.WithScopeReadBatch: step %d queued %d queries (max 1)", i, delta)
		}
		capturedCounts[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	s.txs.Add(1)
	s.addRTT(1)

	repDB := &credProbeReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("store.WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	if repDB.used != totalQueued {
		return fmt.Errorf("store.WithScopeReadBatch: consumed %d queries on replay, want %d", repDB.used, totalQueued)
	}
	return nil
}

type credProbeStoreMode struct {
	name  string
	batch bool
	make  func(db *credProbeFakeDB) (Store, *credProbeBaseStore)
}

func credProbeStoreModes() []credProbeStoreMode {
	return []credProbeStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *credProbeFakeDB) (Store, *credProbeBaseStore) {
				st := &credProbeBatchStore{credProbeBaseStore: credProbeBaseStore{db: db}}
				return st, &st.credProbeBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *credProbeFakeDB) (Store, *credProbeBaseStore) {
				st := &credProbeFallbackStore{credProbeBaseStore: credProbeBaseStore{db: db}}
				return st, &st.credProbeBaseStore
			},
		},
	}
}

func assertCredEqualSafe(t *testing.T, label string, got, want modelgateway.Credential) {
	t.Helper()
	if got.Value != want.Value {
		t.Fatalf("%s: decrypted value mismatch (gotLen=%d wantLen=%d)", label, len(got.Value), len(want.Value))
	}
	if got.BoundDestination != want.BoundDestination {
		t.Fatalf("%s: BoundDestination=%q want %q", label, got.BoundDestination, want.BoundDestination)
	}
	if got.SecretID != want.SecretID {
		t.Fatalf("%s: SecretID=%q want %q", label, got.SecretID, want.SecretID)
	}
	if !got.SecretUpdatedAt.Equal(want.SecretUpdatedAt) {
		t.Fatalf("%s: SecretUpdatedAt=%v want %v", label, got.SecretUpdatedAt, want.SecretUpdatedAt)
	}
}

func mustCredProbeJSON(t testing.TB, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return b
}

func makeCredFixture(t testing.TB) (*credProbeFakeDB, *CredentialService, func(Store) *CredentialService, time.Time, time.Time, string, string) {
	t.Helper()
	box := testSecretBox(t)
	now := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)
	providerUpdated := now.Add(-10 * time.Minute)
	secretUpdated := now.Add(-5 * time.Minute)

	const (
		tenantID   = "tnt_1"
		providerID = "mgw_1"
		accountID  = "mga_1"
		connPlain  = "synthetic-conn-material-v1"
		acctPlain  = "synthetic-acct-material-v1"
	)

	connEnc, connAAD, err := sealSecretForDestination(box, tenantID, "sec_conn_1", connPlain, "https://ext.example.com")
	if err != nil {
		t.Fatalf("seal connection material: %v", err)
	}
	acctEnc, acctAAD, err := sealSecretForDestination(box, tenantID, "sec_acct_1", acctPlain, "https://api.openai.com")
	if err != nil {
		t.Fatalf("seal account material: %v", err)
	}

	db := &credProbeFakeDB{
		connCreds: map[string]sqlc.GetModelGatewayConnectionCredentialRow{
			tenantID + "|" + providerID: {
				SecretID:         "sec_conn_1",
				ValueEnc:         connEnc,
				BoundDestination: "https://ext.example.com",
				AadVersion:       connAAD,
				UpdatedAt:        pgtype.Timestamptz{Time: providerUpdated, Valid: true},
			},
		},
		accountCreds: map[string]sqlc.GetModelGatewayAccountCredentialRow{
			tenantID + "|" + providerID + "|" + accountID: {
				SecretID:           "sec_acct_1",
				ValueEnc:           acctEnc,
				BoundDestination:   "https://api.openai.com",
				AadVersion:         acctAAD,
				SecretUpdatedAt:    pgtype.Timestamptz{Time: secretUpdated, Valid: true},
				UpdatedAt:          pgtype.Timestamptz{Time: providerUpdated, Valid: true},
				AuthKind:           domain.AccountAuthAPIKey,
				ExternalAccountRef: "acct-ref-1",
				TokenVersion:       3,
				UpstreamProvider:   domain.UpstreamOpenAI,
			},
		},
	}
	newSvc := func(st Store) *CredentialService {
		svc := NewCredentialService(st, box)
		svc.SetClock(clocktest.New(now))
		svc.SetCacheTTL(0)
		return svc
	}
	return db, newSvc(&credProbeBatchStore{credProbeBaseStore: credProbeBaseStore{db: db}}), newSvc, providerUpdated, secretUpdated, connPlain, acctPlain
}

func TestModelCredentialAtVersionConnectionAndAccountBatchParity(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name         string
		accountID    string
		wantQuery    string
		wantSecretID string
		wantDest     string
	}{
		{
			name:         "ConnectionCredential_EmptyAccountID",
			accountID:    "",
			wantQuery:    "GetModelGatewayConnectionCredential",
			wantSecretID: "sec_conn_1",
			wantDest:     "https://ext.example.com",
		},
		{
			name:         "AccountCredential_NonEmptyAccountID",
			accountID:    "mga_1",
			wantQuery:    "GetModelGatewayAccountCredential",
			wantSecretID: "sec_acct_1",
			wantDest:     "https://api.openai.com",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			results := make(map[string]modelgateway.Credential, 2)
			for _, mode := range credProbeStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db, _, newSvc, providerUpdated, secretUpdated, connPlain, acctPlain := makeCredFixture(t)
					st, base := mode.make(db)
					svc := newSvc(st)

					got, err := svc.ModelCredentialAtVersion(ctx, "tnt_1", "mgw_1", tc.accountID, providerUpdated)
					if err != nil {
						t.Fatalf("ModelCredentialAtVersion: %v", err)
					}

					wantPlain := connPlain
					wantSecUpdated := time.Time{}
					if tc.accountID != "" {
						wantPlain = acctPlain
						wantSecUpdated = secretUpdated
					}
					assertCredEqualSafe(t, mode.name, got, modelgateway.Credential{
						Value:            wantPlain,
						BoundDestination: tc.wantDest,
						SecretID:         tc.wantSecretID,
						SecretUpdatedAt:  wantSecUpdated,
					})

					if hist := db.history(); !slices.Equal(hist, []string{tc.wantQuery}) {
						t.Fatalf("query order = %v, want [%s]", hist, tc.wantQuery)
					}
					wantScope := store.Scope{TenantID: "tnt_1", ReadOnly: true}
					if mode.batch {
						if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
						}
						if base.rtts.Load() != 1 {
							t.Fatalf("rtts=%d, want 1", base.rtts.Load())
						}
						if !slices.Equal(base.batchStepCounts, []int{1}) {
							t.Fatalf("batchStepCounts=%v, want [1]", base.batchStepCounts)
						}
						if !slices.Equal(base.batchScopes, []store.Scope{wantScope}) {
							t.Fatalf("batchScopes=%+v, want [%+v]", base.batchScopes, wantScope)
						}
					} else {
						if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
							t.Fatalf("withScopeCalls=%d batchCalls=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
						}
						if base.rtts.Load() != 3 {
							t.Fatalf("rtts=%d, want 3", base.rtts.Load())
						}
						if !slices.Equal(base.withScopeScopes, []store.Scope{wantScope}) {
							t.Fatalf("withScopeScopes=%+v, want [%+v]", base.withScopeScopes, wantScope)
						}
					}
					results[mode.name] = got
				})
			}
			if len(results) == 2 {
				assertCredEqualSafe(t, "cross-mode parity", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		})
	}
}

func TestModelCredentialAtVersionErrorsAndVersionBeforeDecrypt(t *testing.T) {
	ctx := context.Background()

	t.Run("ErrNoRowsMapsToErrCredentialDenied", func(t *testing.T) {
		for _, accountID := range []string{"", "mga_missing"} {
			for _, mode := range credProbeStoreModes() {
				t.Run(mode.name+"/acct="+accountID, func(t *testing.T) {
					db, _, newSvc, providerUpdated, _, _, _ := makeCredFixture(t)
					st, base := mode.make(db)
					svc := newSvc(st)

					_, err := svc.ModelCredentialAtVersion(ctx, "tnt_1", "mgw_missing", accountID, providerUpdated)
					if !errors.Is(err, gateway.ErrCredentialDenied) {
						t.Fatalf("err=%v, want %v", err, gateway.ErrCredentialDenied)
					}
					if mode.batch && base.rtts.Load() != 1 {
						t.Fatalf("rtts=%d, want 1", base.rtts.Load())
					}
				})
			}
		}
	})

	t.Run("NonErrNoRowsPropagatesError", func(t *testing.T) {
		dbBoom := errors.New("db connection reset")
		for _, accountID := range []string{"", "mga_1"} {
			for _, mode := range credProbeStoreModes() {
				t.Run(mode.name+"/acct="+accountID, func(t *testing.T) {
					db, _, newSvc, providerUpdated, _, _, _ := makeCredFixture(t)
					if accountID == "" {
						db.connCredErr = dbBoom
					} else {
						db.accountCredErr = dbBoom
					}
					st, _ := mode.make(db)
					svc := newSvc(st)

					_, err := svc.ModelCredentialAtVersion(ctx, "tnt_1", "mgw_1", accountID, providerUpdated)
					if !errors.Is(err, dbBoom) {
						t.Fatalf("err=%v, want %v", err, dbBoom)
					}
					if errors.Is(err, gateway.ErrCredentialDenied) {
						t.Fatalf("real DB error must not map to ErrCredentialDenied: %v", err)
					}
				})
			}
		}
	})

	t.Run("ExpectedUpdatedAtCheckedBeforeDecryption", func(t *testing.T) {
		// Corrupt ciphertext and unsupported AadVersion + nil box guarantee decryption would fail loudly if reached.
		for _, tc := range []struct {
			name      string
			accountID string
			updatedAt pgtype.Timestamptz
		}{
			{
				name:      "MismatchTime_Connection",
				accountID: "",
				updatedAt: pgtype.Timestamptz{Time: time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC), Valid: true},
			},
			{
				name:      "MismatchTime_Account",
				accountID: "mga_1",
				updatedAt: pgtype.Timestamptz{Time: time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC), Valid: true},
			},
			{
				name:      "NullUpdatedAt_Account",
				accountID: "mga_1",
				updatedAt: pgtype.Timestamptz{Valid: false},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				expected := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)
				for _, mode := range credProbeStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := &credProbeFakeDB{
							connCreds: map[string]sqlc.GetModelGatewayConnectionCredentialRow{
								"tnt_1|mgw_1": {
									SecretID:         "sec_corrupt",
									ValueEnc:         []byte("not-valid-ciphertext"),
									BoundDestination: "https://ext.example.com",
									AadVersion:       99,
									UpdatedAt:        tc.updatedAt,
								},
							},
							accountCreds: map[string]sqlc.GetModelGatewayAccountCredentialRow{
								"tnt_1|mgw_1|mga_1": {
									SecretID:         "sec_corrupt",
									ValueEnc:         []byte("not-valid-ciphertext"),
									BoundDestination: "https://api.openai.com",
									AadVersion:       99,
									UpdatedAt:        tc.updatedAt,
								},
							},
						}
						st, _ := mode.make(db)
						svc := NewCredentialService(st, nil)
						svc.SetCacheTTL(0)

						_, err := svc.ModelCredentialAtVersion(ctx, "tnt_1", "mgw_1", tc.accountID, expected)
						if !errors.Is(err, gateway.ErrCredentialDenied) {
							t.Fatalf("err=%v, want %v (version check must happen before decryption)", err, gateway.ErrCredentialDenied)
						}
					})
				}
			})
		}
	})
}

func TestModelCredentialAtVersionCacheHitMissAndInvalidation(t *testing.T) {
	ctx := context.Background()
	results := make(map[string]modelgateway.Credential, 2)

	for _, mode := range credProbeStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db, _, newSvc, providerUpdated, secretUpdated, _, acctPlain := makeCredFixture(t)
			st, base := mode.make(db)
			svc := newSvc(st)
			svc.SetCacheTTL(5 * time.Minute)
			svc.EnableSingleProcessCache()

			// 1. Cold miss -> 1 DB call.
			c1, err := svc.ModelCredentialAtVersion(ctx, "tnt_1", "mgw_1", "mga_1", providerUpdated)
			if err != nil {
				t.Fatalf("first ModelCredentialAtVersion: %v", err)
			}
			assertCredEqualSafe(t, "cold miss", c1, modelgateway.Credential{
				Value:            acctPlain,
				BoundDestination: "https://api.openai.com",
				SecretID:         "sec_acct_1",
				SecretUpdatedAt:  secretUpdated,
			})
			if db.queries.Load() != 1 {
				t.Fatalf("queries after cold miss=%d, want 1", db.queries.Load())
			}

			// 2. Warm hit -> 0 additional DB calls.
			c2, err := svc.ModelCredentialAtVersion(ctx, "tnt_1", "mgw_1", "mga_1", providerUpdated)
			if err != nil {
				t.Fatalf("cached ModelCredentialAtVersion: %v", err)
			}
			assertCredEqualSafe(t, "warm hit", c2, c1)
			if db.queries.Load() != 1 {
				t.Fatalf("queries after warm hit=%d, want 1", db.queries.Load())
			}

			// 3. Invalidate -> forces 1 more DB call.
			svc.InvalidateCredential("tnt_1", "mgw_1", "mga_1")
			c3, err := svc.ModelCredentialAtVersion(ctx, "tnt_1", "mgw_1", "mga_1", providerUpdated)
			if err != nil {
				t.Fatalf("reloaded ModelCredentialAtVersion: %v", err)
			}
			assertCredEqualSafe(t, "reloaded", c3, c1)
			if db.queries.Load() != 2 {
				t.Fatalf("queries after reload=%d, want 2", db.queries.Load())
			}
			if mode.batch && base.rtts.Load() != 2 {
				t.Fatalf("rtts=%d, want 2", base.rtts.Load())
			}
			results[mode.name] = c3
		})
	}
	if len(results) == 2 {
		assertCredEqualSafe(t, "cache cross-mode parity", results["WithScopeReadBatch"], results["FallbackWithScope"])
	}
}

func makeProbeBaseDB(t testing.TB) *credProbeFakeDB {
	t.Helper()
	now := time.Date(2026, 12, 26, 16, 0, 0, 0, time.UTC)
	var priceRate pgtype.Numeric
	_ = priceRate.Scan("1")

	enabledSettings := domain.DefaultModelGatewaySettings()
	enabledSettings.AllowSubscriptionProviders = true
	enabledSettings.AllowProviderPlugins = true
	enabledSettings.ProviderPluginAllowedSpecs = []string{"@magpie-community/*"}

	enabledPolicy := domain.DefaultSecurityPolicy()
	enabledPolicy.ModelGatewaySubscriptionProviders = true
	enabledPolicy.ModelGatewayProviderPlugins = true

	magpieWithPluginCfg := mustCredProbeJSON(t, domain.UpstreamCloudConfig{
		PluginID: "mpp_1",
		PluginOptions: map[string]bool{
			"override_flag": true,
		},
	})
	magpieNoPluginIDCfg := mustCredProbeJSON(t, domain.UpstreamCloudConfig{
		PluginSpec: "@magpie-community/custom-adapter@1.0.0",
	})

	return &credProbeFakeDB{
		providers: []sqlc.ListModelRouteProvidersRow{
			{
				ID:                "mgw_ext",
				Name:              "External Relay",
				PluginKey:         domain.GatewayPluginNewAPI,
				ProviderKind:      domain.GatewayKindExternal,
				Conversion:        domain.GatewayConversionOpenGent,
				UpstreamProvider:  domain.UpstreamOpenAICompatible,
				InferenceBaseUrl:  "https://relay.example.com/v1",
				UpstreamConfig:    []byte("{}"),
				BaseApi:           domain.GatewayProtocolChat,
				FetchModels:       true,
				Status:            domain.GatewayStatusActive,
				UpdatedAt:         pgtype.Timestamptz{Time: now, Valid: true},
				PriceRate:         priceRate,
				EffortRounding:    domain.EffortRoundInherit,
				ManagementScope:   domain.GatewayManagementScopeDedicated,
				ManagementResult:  domain.GatewayManagementProbeOK,
				DedicatedAllowed:  true,
				DedicatedAttested: true,
			},
			{
				ID:               "mgw_native",
				Name:             "OpenAI Native",
				PluginKey:        domain.GatewayPluginOpenGent,
				ProviderKind:     domain.GatewayKindNative,
				Conversion:       domain.GatewayConversionOpenGent,
				UpstreamProvider: domain.UpstreamOpenAI,
				UpstreamBaseUrl:  "https://api.openai.com/v1",
				UpstreamConfig:   []byte("{}"),
				BaseApi:          domain.GatewayProtocolResponses,
				AuthHeader:       "Authorization",
				ModelsUrl:        "https://api.openai.com/v1/models",
				FetchModels:      true,
				Status:           domain.GatewayStatusActive,
				UpdatedAt:        pgtype.Timestamptz{Time: now, Valid: true},
				PriceRate:        priceRate,
				EffortRounding:   domain.EffortRoundInherit,
				ManagementScope:  domain.GatewayManagementScopeNone,
			},
			{
				ID:               "mgw_sub",
				Name:             "ChatGPT Sub",
				PluginKey:        domain.GatewayPluginOpenGent,
				ProviderKind:     domain.GatewayKindNative,
				Conversion:       domain.GatewayConversionOpenGent,
				UpstreamProvider: domain.UpstreamChatGPT,
				UpstreamConfig:   []byte("{}"),
				BaseApi:          domain.GatewayProtocolResponses,
				FetchModels:      false,
				Status:           domain.GatewayStatusActive,
				UpdatedAt:        pgtype.Timestamptz{Time: now, Valid: true},
				PriceRate:        priceRate,
				EffortRounding:   domain.EffortRoundInherit,
				ManagementScope:  domain.GatewayManagementScopeNone,
			},
			{
				ID:               "mgw_magpie",
				Name:             "Magpie Plugin",
				PluginKey:        domain.GatewayPluginOpenGent,
				ProviderKind:     domain.GatewayKindNative,
				Conversion:       domain.GatewayConversionOpenGent,
				UpstreamProvider: domain.UpstreamMagpiePlugin,
				UpstreamConfig:   magpieWithPluginCfg,
				BaseApi:          domain.GatewayProtocolChat,
				FetchModels:      true,
				Status:           domain.GatewayStatusActive,
				UpdatedAt:        pgtype.Timestamptz{Time: now, Valid: true},
				PriceRate:        priceRate,
				EffortRounding:   domain.EffortRoundInherit,
				ManagementScope:  domain.GatewayManagementScopeNone,
			},
			{
				ID:               "mgw_magpie_no_id",
				Name:             "Magpie Inline Spec",
				PluginKey:        domain.GatewayPluginOpenGent,
				ProviderKind:     domain.GatewayKindNative,
				Conversion:       domain.GatewayConversionOpenGent,
				UpstreamProvider: domain.UpstreamMagpiePlugin,
				UpstreamBaseUrl:  "https://magpie-inline.example.com/v1",
				UpstreamConfig:   magpieNoPluginIDCfg,
				BaseApi:          domain.GatewayProtocolChat,
				FetchModels:      true,
				Status:           domain.GatewayStatusActive,
				UpdatedAt:        pgtype.Timestamptz{Time: now, Valid: true},
				PriceRate:        priceRate,
				EffortRounding:   domain.EffortRoundInherit,
				ManagementScope:  domain.GatewayManagementScopeNone,
			},
		},
		accounts: []sqlc.ListModelRouteAccountsRow{
			{
				ID:                 "mga_native_1",
				ProviderID:         "mgw_native",
				AuthKind:           domain.AccountAuthAPIKey,
				ExternalAccountRef: "ext_native_1",
				PlanType:           "tier4",
				TokenVersion:       2,
			},
			{
				ID:                 "mga_sub_1",
				ProviderID:         "mgw_sub",
				AuthKind:           domain.AccountAuthOAuthSubscription,
				ExternalAccountRef: "ext_sub_1",
				PlanType:           "plus",
				TokenVersion:       5,
			},
			{
				ID:                 "mga_magpie_1",
				ProviderID:         "mgw_magpie",
				AuthKind:           domain.AccountAuthAPIKey,
				ExternalAccountRef: "ext_magpie_1",
				PlanType:           "pro",
				TokenVersion:       7,
			},
			{
				ID:                 "mga_magpie_no_id_1",
				ProviderID:         "mgw_magpie_no_id",
				AuthKind:           domain.AccountAuthAPIKey,
				ExternalAccountRef: "ext_magpie_inline_1",
				PlanType:           "team",
				TokenVersion:       9,
			},
		},
		pluginStates: []sqlc.ListTenantModelGatewayPluginStatesRow{
			{
				PluginKey:           domain.GatewayPluginOpenGent,
				PlatformStatus:      domain.GatewayPluginAllowed,
				TenantDefaultStatus: domain.GatewayPluginEnabled,
				TenantStatus:        pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true},
			},
			{
				PluginKey:           domain.GatewayPluginNewAPI,
				PlatformStatus:      domain.GatewayPluginAllowed,
				TenantDefaultStatus: domain.GatewayPluginEnabled,
				TenantStatus:        pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true},
			},
		},
		tenantPlugins: map[string]sqlc.ModelGatewayProviderPlugin{
			"tnt_1|mpp_1": {
				ID:              "mpp_1",
				TenantID:        "tnt_1",
				Spec:            "@magpie-community/opencode-adapter@1.2.3",
				ProviderID:      "magpie-prov",
				DefaultNpm:      "@magpie-community/opencode-adapter",
				ResolvedVersion: "1.2.3",
				PackageDigest:   "sha256:abcdef",
				DefaultApiUrl:   "https://plugin-default.example.com/v1",
				Status:          domain.ProviderPluginStatusReady,
				PluginOptions:   []byte(`{"base_flag":true,"override_flag":false}`),
			},
		},
		gatewaySettings: mustCredProbeJSON(t, enabledSettings),
		securityPolicies: map[string][]byte{
			"tnt_1": mustCredProbeJSON(t, enabledPolicy),
		},
	}
}

func TestModelConnectionProbeValidationAndMissingShortCircuit(t *testing.T) {
	ctx := context.Background()

	t.Run("EmptyTenantOrProviderZeroDBCalls", func(t *testing.T) {
		for _, tc := range []struct {
			name, tenantID, providerID string
		}{
			{"EmptyTenant", "", "mgw_native"},
			{"EmptyProvider", "tnt_1", ""},
			{"BothEmpty", "", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for _, mode := range credProbeStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := makeProbeBaseDB(t)
						st, base := mode.make(db)
						svc := NewCredentialService(st, nil)

						_, err := svc.ModelConnectionProbe(ctx, tc.tenantID, tc.providerID)
						if !errors.Is(err, gateway.ErrModelConnectionNotFound) {
							t.Fatalf("err=%v, want %v", err, gateway.ErrModelConnectionNotFound)
						}
						if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("expected 0 DB calls, got queries=%d batch=%d withScope=%d",
								db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
						}
					})
				}
			})
		}
	})

	t.Run("MissingProviderShortCircuitsBeforeStage2", func(t *testing.T) {
		for _, injectNoRows := range []bool{false, true} {
			name := "EmptyRows"
			if injectNoRows {
				name = "PgxErrNoRows"
			}
			t.Run(name, func(t *testing.T) {
				for _, mode := range credProbeStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := makeProbeBaseDB(t)
						if injectNoRows {
							db.listProvidersErr = pgx.ErrNoRows
						}
						st, base := mode.make(db)
						svc := NewCredentialService(st, nil)

						_, err := svc.ModelConnectionProbe(ctx, "tnt_1", "mgw_missing")
						if !errors.Is(err, gateway.ErrModelConnectionNotFound) {
							t.Fatalf("err=%v, want %v", err, gateway.ErrModelConnectionNotFound)
						}
						if hist := db.history(); !slices.Equal(hist, []string{"ListModelRouteProviders"}) {
							t.Fatalf("queries=%v, want [ListModelRouteProviders] (0 Stage 2 queries)", hist)
						}
						if mode.batch {
							if base.batchCalls.Load() != 1 || base.rtts.Load() != 1 {
								t.Fatalf("batchCalls=%d rtts=%d, want 1/1", base.batchCalls.Load(), base.rtts.Load())
							}
							if !slices.Equal(base.batchStepCounts, []int{1}) {
								t.Fatalf("batchStepCounts=%v, want [1]", base.batchStepCounts)
							}
						}
					})
				}
			})
		}
	})
}

func TestModelConnectionProbeProviderMatrixParity(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name           string
		providerID     string
		mutate         func(*credProbeFakeDB)
		wantStage2Step int
		wantQueries    []string
		verify         func(t *testing.T, got gateway.ModelConnectionProbe)
	}{
		{
			name:           "ExternalSkipsAccounts",
			providerID:     "mgw_ext",
			wantStage2Step: 1,
			wantQueries:    []string{"ListModelRouteProviders", "ListTenantModelGatewayPluginStates"},
			verify: func(t *testing.T, got gateway.ModelConnectionProbe) {
				if !got.External || !got.Active {
					t.Fatalf("External=%v Active=%v, want true/true", got.External, got.Active)
				}
				if got.AccountID != "" {
					t.Fatalf("External probe must not populate AccountID, got %q", got.AccountID)
				}
				if got.BaseURL == nil || got.BaseURL.String() != "https://relay.example.com/v1" {
					t.Fatalf("BaseURL=%v, want https://relay.example.com/v1", got.BaseURL)
				}
				if got.RequestedManagementScope != domain.GatewayManagementScopeDedicated {
					t.Fatalf("RequestedManagementScope=%q, want %q", got.RequestedManagementScope, domain.GatewayManagementScopeDedicated)
				}
			},
		},
		{
			name:           "StandardNative",
			providerID:     "mgw_native",
			wantStage2Step: 2,
			wantQueries:    []string{"ListModelRouteProviders", "ListTenantModelGatewayPluginStates", "ListModelRouteAccounts"},
			verify: func(t *testing.T, got gateway.ModelConnectionProbe) {
				if got.External || !got.Active {
					t.Fatalf("External=%v Active=%v, want false/true", got.External, got.Active)
				}
				if got.AccountID != "mga_native_1" || got.ExternalAccountRef != "ext_native_1" || got.TokenVersion != 2 || got.PlanType != "tier4" {
					t.Fatalf("account fields mismatch: id=%q ref=%q ver=%d plan=%q", got.AccountID, got.ExternalAccountRef, got.TokenVersion, got.PlanType)
				}
				if got.BaseURL == nil || got.BaseURL.String() != "https://api.openai.com/v1" {
					t.Fatalf("BaseURL=%v, want https://api.openai.com/v1", got.BaseURL)
				}
			},
		},
		{
			name:           "SubscriptionEnabled",
			providerID:     "mgw_sub",
			wantStage2Step: 4,
			wantQueries: []string{
				"ListModelRouteProviders",
				"ListTenantModelGatewayPluginStates",
				"GetModelGatewaySettings",
				"GetTenantSecurityPolicy",
				"ListModelRouteAccounts",
			},
			verify: func(t *testing.T, got gateway.ModelConnectionProbe) {
				if !got.Active {
					t.Fatalf("expected Active=true for enabled subscription provider")
				}
				if !got.FetchModelsDisabled {
					t.Fatalf("expected FetchModelsDisabled=true")
				}
				if got.AccountID != "mga_sub_1" || got.PlanType != "plus" || got.TokenVersion != 5 {
					t.Fatalf("account mismatch: id=%q plan=%q ver=%d", got.AccountID, got.PlanType, got.TokenVersion)
				}
			},
		},
		{
			name:           "SubscriptionDisabledByMissingPolicyRow",
			providerID:     "mgw_sub",
			mutate:         func(db *credProbeFakeDB) { delete(db.securityPolicies, "tnt_1") },
			wantStage2Step: 4,
			wantQueries: []string{
				"ListModelRouteProviders",
				"ListTenantModelGatewayPluginStates",
				"GetModelGatewaySettings",
				"GetTenantSecurityPolicy",
				"ListModelRouteAccounts",
			},
			verify: func(t *testing.T, got gateway.ModelConnectionProbe) {
				if got.Active {
					t.Fatalf("expected Active=false when tenant security policy row is missing")
				}
				if got.AccountID != "mga_sub_1" {
					t.Fatalf("expected accounts still loaded despite ErrNoRows on policy, got %q", got.AccountID)
				}
			},
		},
		{
			name:           "SubscriptionDisabledByMissingSettingsRow",
			providerID:     "mgw_sub",
			mutate:         func(db *credProbeFakeDB) { db.settingsErr = pgx.ErrNoRows },
			wantStage2Step: 4,
			wantQueries: []string{
				"ListModelRouteProviders",
				"ListTenantModelGatewayPluginStates",
				"GetModelGatewaySettings",
				"GetTenantSecurityPolicy",
				"ListModelRouteAccounts",
			},
			verify: func(t *testing.T, got gateway.ModelConnectionProbe) {
				if got.Active {
					t.Fatalf("expected Active=false when model gateway settings row is missing")
				}
				if got.AccountID != "mga_sub_1" {
					t.Fatalf("expected accounts still loaded despite ErrNoRows on settings, got %q", got.AccountID)
				}
			},
		},
		{
			name:           "MagpieWithActivePlugin",
			providerID:     "mgw_magpie",
			wantStage2Step: 5,
			wantQueries: []string{
				"ListModelRouteProviders",
				"ListTenantModelGatewayPluginStates",
				"GetModelGatewaySettings",
				"GetTenantSecurityPolicy",
				"GetTenantProviderPlugin",
				"ListModelRouteAccounts",
			},
			verify: func(t *testing.T, got gateway.ModelConnectionProbe) {
				if !got.Active {
					t.Fatalf("expected Active=true for allowed active magpie plugin")
				}
				if got.CloudConfig.PluginSpec != "@magpie-community/opencode-adapter@1.2.3" {
					t.Fatalf("PluginSpec=%q, want merged plugin spec", got.CloudConfig.PluginSpec)
				}
				if got.CloudConfig.PluginProviderID != "magpie-prov" || got.CloudConfig.PluginVersion != "1.2.3" {
					t.Fatalf("merged plugin metadata mismatch: %+v", got.CloudConfig)
				}
				if !got.CloudConfig.PluginOptions["base_flag"] || !got.CloudConfig.PluginOptions["override_flag"] {
					t.Fatalf("merged PluginOptions=%+v, want both base_flag and override_flag true", got.CloudConfig.PluginOptions)
				}
				if got.BaseURL == nil || got.BaseURL.String() != "https://plugin-default.example.com/v1" || !got.PluginDefaultURL {
					t.Fatalf("BaseURL=%v PluginDefaultURL=%v, want https://plugin-default.example.com/v1 true", got.BaseURL, got.PluginDefaultURL)
				}
				if got.AccountID != "mga_magpie_1" || got.TokenVersion != 7 {
					t.Fatalf("account mismatch: id=%q ver=%d", got.AccountID, got.TokenVersion)
				}
			},
		},
		{
			name:       "MagpieWithDisabledPlugin",
			providerID: "mgw_magpie",
			mutate: func(db *credProbeFakeDB) {
				pp := db.tenantPlugins["tnt_1|mpp_1"]
				pp.Status = domain.ProviderPluginStatusDisabled
				db.tenantPlugins["tnt_1|mpp_1"] = pp
			},
			wantStage2Step: 5,
			wantQueries: []string{
				"ListModelRouteProviders",
				"ListTenantModelGatewayPluginStates",
				"GetModelGatewaySettings",
				"GetTenantSecurityPolicy",
				"GetTenantProviderPlugin",
				"ListModelRouteAccounts",
			},
			verify: func(t *testing.T, got gateway.ModelConnectionProbe) {
				if got.Active {
					t.Fatalf("expected Active=false when tenant plugin is disabled")
				}
				if got.CloudConfig.PluginSpec != "" {
					t.Fatalf("disabled plugin config must not be merged, got PluginSpec=%q", got.CloudConfig.PluginSpec)
				}
				if got.AccountID != "mga_magpie_1" {
					t.Fatalf("expected accounts populated for disabled plugin, got %q", got.AccountID)
				}
			},
		},
		{
			name:       "MagpieWithMissingPluginRow",
			providerID: "mgw_magpie",
			mutate: func(db *credProbeFakeDB) {
				delete(db.tenantPlugins, "tnt_1|mpp_1")
			},
			wantStage2Step: 5,
			wantQueries: []string{
				"ListModelRouteProviders",
				"ListTenantModelGatewayPluginStates",
				"GetModelGatewaySettings",
				"GetTenantSecurityPolicy",
				"GetTenantProviderPlugin",
				"ListModelRouteAccounts",
			},
			verify: func(t *testing.T, got gateway.ModelConnectionProbe) {
				if got.Active {
					t.Fatalf("expected Active=false when tenant plugin row is missing")
				}
				if got.CloudConfig.PluginSpec != "" {
					t.Fatalf("missing plugin config must not be merged, got PluginSpec=%q", got.CloudConfig.PluginSpec)
				}
				if got.AccountID != "mga_magpie_1" {
					t.Fatalf("expected accounts populated despite missing plugin row, got %q", got.AccountID)
				}
			},
		},
		{
			name:       "MagpieDisallowedSpec",
			providerID: "mgw_magpie",
			mutate: func(db *credProbeFakeDB) {
				s := domain.DefaultModelGatewaySettings()
				s.AllowProviderPlugins = true
				s.ProviderPluginAllowedSpecs = []string{"@other-org/*"}
				db.gatewaySettings = mustCredProbeJSON(t, s)
			},
			wantStage2Step: 5,
			wantQueries: []string{
				"ListModelRouteProviders",
				"ListTenantModelGatewayPluginStates",
				"GetModelGatewaySettings",
				"GetTenantSecurityPolicy",
				"GetTenantProviderPlugin",
				"ListModelRouteAccounts",
			},
			verify: func(t *testing.T, got gateway.ModelConnectionProbe) {
				if got.Active {
					t.Fatalf("expected Active=false when plugin spec is not in allowlist")
				}
			},
		},
		{
			name:           "MagpieWithoutPluginIDSkipsPluginQuery",
			providerID:     "mgw_magpie_no_id",
			wantStage2Step: 4,
			wantQueries: []string{
				"ListModelRouteProviders",
				"ListTenantModelGatewayPluginStates",
				"GetModelGatewaySettings",
				"GetTenantSecurityPolicy",
				"ListModelRouteAccounts",
			},
			verify: func(t *testing.T, got gateway.ModelConnectionProbe) {
				if !got.Active {
					t.Fatalf("expected Active=true for magpie provider without PluginID and allowed spec")
				}
				if got.AccountID != "mga_magpie_no_id_1" {
					t.Fatalf("AccountID=%q, want mga_magpie_no_id_1", got.AccountID)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			results := make(map[string]gateway.ModelConnectionProbe, 2)
			for _, mode := range credProbeStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := makeProbeBaseDB(t)
					if tc.mutate != nil {
						tc.mutate(db)
					}
					st, base := mode.make(db)
					svc := NewCredentialService(st, nil)

					got, err := svc.ModelConnectionProbe(ctx, "tnt_1", tc.providerID)
					if err != nil {
						t.Fatalf("ModelConnectionProbe: %v", err)
					}
					tc.verify(t, got)

					if hist := db.history(); !slices.Equal(hist, tc.wantQueries) {
						t.Fatalf("queries=%v, want %v", hist, tc.wantQueries)
					}
					wantScopes := []store.Scope{
						{TenantID: "tnt_1", ReadOnly: true},
						{TenantID: "tnt_1", ReadOnly: true},
					}
					if mode.batch {
						if base.batchCalls.Load() != 2 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("batchCalls=%d withScopeCalls=%d, want 2/0", base.batchCalls.Load(), base.withScopeCalls.Load())
						}
						if base.rtts.Load() != 2 {
							t.Fatalf("rtts=%d, want 2", base.rtts.Load())
						}
						if !slices.Equal(base.batchStepCounts, []int{1, tc.wantStage2Step}) {
							t.Fatalf("batchStepCounts=%v, want [1 %d]", base.batchStepCounts, tc.wantStage2Step)
						}
						if !slices.Equal(base.batchScopes, wantScopes) {
							t.Fatalf("batchScopes=%+v, want %+v", base.batchScopes, wantScopes)
						}
					} else {
						if base.withScopeCalls.Load() != 2 || base.batchCalls.Load() != 0 {
							t.Fatalf("withScopeCalls=%d batchCalls=%d, want 2/0", base.withScopeCalls.Load(), base.batchCalls.Load())
						}
						if !slices.Equal(base.withScopeScopes, wantScopes) {
							t.Fatalf("withScopeScopes=%+v, want %+v", base.withScopeScopes, wantScopes)
						}
					}
					results[mode.name] = got
				})
			}
			if len(results) == 2 {
				if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
					t.Fatalf("cross-mode parity mismatch:\nbatch:    %+v\nfallback: %+v",
						results["WithScopeReadBatch"], results["FallbackWithScope"])
				}
			}
		})
	}
}

func TestModelConnectionProbeFailClosedSQLErrors(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("simulated sql failure")

	cases := []struct {
		name              string
		providerID        string
		inject            func(*credProbeFakeDB)
		expectStage2Calls int64
	}{
		{
			name:              "Stage1_ListProviders",
			providerID:        "mgw_magpie",
			inject:            func(db *credProbeFakeDB) { db.listProvidersErr = boom },
			expectStage2Calls: 0,
		},
		{
			name:              "Stage2_PluginStates",
			providerID:        "mgw_magpie",
			inject:            func(db *credProbeFakeDB) { db.pluginStatesErr = boom },
			expectStage2Calls: 1,
		},
		{
			name:              "Stage2_GatewaySettings",
			providerID:        "mgw_magpie",
			inject:            func(db *credProbeFakeDB) { db.settingsErr = boom },
			expectStage2Calls: 1,
		},
		{
			name:              "Stage2_SecurityPolicy",
			providerID:        "mgw_magpie",
			inject:            func(db *credProbeFakeDB) { db.securityPolicyErr = boom },
			expectStage2Calls: 1,
		},
		{
			name:              "Stage2_TenantProviderPlugin",
			providerID:        "mgw_magpie",
			inject:            func(db *credProbeFakeDB) { db.tenantPluginErr = boom },
			expectStage2Calls: 1,
		},
		{
			name:              "Stage2_Accounts",
			providerID:        "mgw_magpie",
			inject:            func(db *credProbeFakeDB) { db.listAccountsErr = boom },
			expectStage2Calls: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range credProbeStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := makeProbeBaseDB(t)
					tc.inject(db)
					st, base := mode.make(db)
					svc := NewCredentialService(st, nil)

					_, err := svc.ModelConnectionProbe(ctx, "tnt_1", tc.providerID)
					if !errors.Is(err, boom) {
						t.Fatalf("err=%v, want %v", err, boom)
					}
					if errors.Is(err, gateway.ErrModelConnectionNotFound) {
						t.Fatalf("real SQL error must not map to ErrModelConnectionNotFound: %v", err)
					}
					wantCalls := int64(1) + tc.expectStage2Calls
					if mode.batch && base.batchCalls.Load() != wantCalls {
						t.Fatalf("batchCalls=%d, want %d", base.batchCalls.Load(), wantCalls)
					}
					if !mode.batch && base.withScopeCalls.Load() != wantCalls {
						t.Fatalf("withScopeCalls=%d, want %d", base.withScopeCalls.Load(), wantCalls)
					}
				})
			}
		})
	}
}

// legacyWithScopeModelCredential reproduces the pre-batch single-query WithScope path
// with strictly symmetric post-processing for reproducible before/after benchmarking.
func legacyWithScopeModelCredential(ctx context.Context, s *CredentialService, tenantID, providerID, accountID string, expectedUpdatedAt time.Time) (modelgateway.Credential, error) {
	if err := ctx.Err(); err != nil {
		return modelgateway.Credential{}, err
	}
	var row sqlc.GetModelGatewayAccountCredentialRow
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		if accountID == "" {
			c, err := q.GetModelGatewayConnectionCredential(ctx, sqlc.GetModelGatewayConnectionCredentialParams{
				TenantID: tenantID, ProviderID: providerID,
			})
			row.SecretID = c.SecretID
			row.ValueEnc = c.ValueEnc
			row.BoundDestination = c.BoundDestination
			row.AadVersion = c.AadVersion
			row.UpdatedAt = c.UpdatedAt
			return err
		}
		var err error
		row, err = q.GetModelGatewayAccountCredential(ctx, sqlc.GetModelGatewayAccountCredentialParams{
			TenantID: tenantID, ProviderID: providerID, AccountID: accountID,
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return modelgateway.Credential{}, gateway.ErrCredentialDenied
	}
	if err != nil {
		return modelgateway.Credential{}, fmt.Errorf("load credential of %s/%s: %w", providerID, accountID, err)
	}
	if !expectedUpdatedAt.IsZero() && (!row.UpdatedAt.Valid || !row.UpdatedAt.Time.Equal(expectedUpdatedAt)) {
		return modelgateway.Credential{}, gateway.ErrCredentialDenied
	}
	key, err := openSecretValue(s.box, tenantID, row.SecretID, row.ValueEnc, row.BoundDestination, row.AadVersion)
	if err != nil {
		return modelgateway.Credential{}, fmt.Errorf("decrypt credential of %s/%s: %w", providerID, accountID, err)
	}
	defer clear(key)
	return modelgateway.Credential{
		Value:            string(key),
		BoundDestination: row.BoundDestination,
		SecretID:         row.SecretID,
		SecretUpdatedAt:  row.SecretUpdatedAt.Time,
	}, nil
}

// legacyWithScopeModelConnectionProbe reproduces the pre-batch sequential WithScope path
// with strictly symmetric post-processing for reproducible before/after benchmarking.
func legacyWithScopeModelConnectionProbe(ctx context.Context, s *CredentialService, tenantID, providerID string) (gateway.ModelConnectionProbe, error) {
	var out gateway.ModelConnectionProbe
	if tenantID == "" || providerID == "" {
		return out, gateway.ErrModelConnectionNotFound
	}
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		rows, err := q.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: tenantID, ProviderIds: []string{providerID}})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return gateway.ErrModelConnectionNotFound
		}
		p := rows[0]
		plugins, err := gatewayPluginStates(ctx, q, tenantID, s.failedPlugins)
		if err != nil {
			return err
		}
		proto := probeProtocol(p)
		cloudCfg, _ := domain.ParseUpstreamCloudConfig(p.UpstreamConfig)
		active := p.Status == domain.GatewayStatusActive && gatewayPluginReason(plugins, p.PluginKey) == ""
		if domain.IsSubscriptionUpstreamProvider(p.UpstreamProvider) {
			plat, _ := modelGatewaySettings(ctx, q)
			secPol, _ := loadSecurityPolicy(ctx, q, tenantID)
			d129 := domain.ComputeEffectiveModelGatewayD129(plat, secPol.ModelGatewayD129Switches)
			if !d129.SubscriptionProviders {
				active = false
			}
		}
		var pluginOverride *sqlc.ModelGatewayProviderPlugin
		if domain.IsMagpiePluginProvider(p.UpstreamProvider) {
			plat, _ := modelGatewaySettings(ctx, q)
			secPol, _ := loadSecurityPolicy(ctx, q, tenantID)
			d129 := domain.ComputeEffectiveModelGatewayD129(plat, secPol.ModelGatewayD129Switches)
			if !d129.ProviderPlugins {
				active = false
			}
			if cloudCfg.PluginID != "" {
				pp, perr := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{TenantID: tenantID, ID: cloudCfg.PluginID})
				if perr != nil || pp.Status == domain.ProviderPluginStatusDisabled {
					active = false
				} else {
					pluginOverride = &pp
					cloudCfg = mergeMagpiePluginConfig(cloudCfg, &pp)
				}
			}
			if !domain.MagpiePluginSpecAllowed(cloudCfg.PluginSpec, plat.ProviderPluginAllowedSpecs) {
				active = false
			}
		}
		out = gateway.ModelConnectionProbe{
			PluginKey: p.PluginKey, External: p.ProviderKind == domain.GatewayKindExternal,
			Active:              active,
			ProviderUpdatedAt:   p.UpdatedAt.Time,
			Protocol:            proto,
			AuthHeader:          p.AuthHeader,
			ModelsURL:           p.ModelsUrl,
			BaseAPI:             p.BaseApi,
			UpstreamProvider:    p.UpstreamProvider,
			CloudConfig:         cloudCfg,
			ChatBaseURL:         p.ChatBaseUrl,
			ResponsesBaseURL:    p.ResponsesBaseUrl,
			AnthropicBaseURL:    p.AnthropicBaseUrl,
			GeminiBaseURL:       p.GeminiBaseUrl,
			FetchModelsDisabled: !p.FetchModels,
			ManagementScope: domain.ManagementScopeState{
				Scope: p.ManagementScope, Result: p.ManagementResult, DedicatedAllowed: p.DedicatedAllowed, Attested: p.DedicatedAttested,
			}.Effective(),
		}
		if p.ManagementScope != domain.GatewayManagementScopeNone {
			out.RequestedManagementScope = p.ManagementScope
		}
		hasPerProto := p.ProviderKind == domain.GatewayKindNative &&
			(strings.TrimSpace(p.ChatBaseUrl) != "" || strings.TrimSpace(p.ResponsesBaseUrl) != "" || strings.TrimSpace(p.AnthropicBaseUrl) != "" || strings.TrimSpace(p.GeminiBaseUrl) != "")
		if res, ok := gatewayProtocolURLWithPlugin(p, string(proto), pluginOverride); ok {
			out.BaseURL, out.PathStyle, out.PluginDefaultURL = res.URL, res.PathStyle, res.PluginDefaultURL
		} else if !hasPerProto {
			if base, ok := gatewayBaseURL(p); ok {
				out.BaseURL = base
			}
		}
		if out.External {
			return nil
		}
		accounts, err := q.ListModelRouteAccounts(ctx, sqlc.ListModelRouteAccountsParams{TenantID: tenantID, ProviderIds: []string{providerID}})
		if err != nil {
			return err
		}
		if len(accounts) > 0 {
			out.AccountID = accounts[0].ID
			out.ExternalAccountRef = accounts[0].ExternalAccountRef
			out.TokenVersion = accounts[0].TokenVersion
			out.PlanType = accounts[0].PlanType
		}
		return nil
	})
	if err != nil && !errors.Is(err, gateway.ErrModelConnectionNotFound) {
		return gateway.ModelConnectionProbe{}, fmt.Errorf("load model gateway connection %s: %w", providerID, err)
	}
	return out, err
}

func BenchmarkModelCredentialAtVersion(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	ctx := context.Background()

	cases := []struct {
		name      string
		accountID string
	}{
		{"ConnectionCredential", ""},
		{"AccountCredential", "mga_1"},
	}

	for _, tc := range cases {
		b.Run(tc.name+"/Before_WithScope_3RTTs", func(b *testing.B) {
			db, _, newSvc, providerUpdated, _, _, _ := makeCredFixture(b)
			db.skipHistory = true
			st := &credProbeFallbackStore{
				credProbeBaseStore: credProbeBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
			}
			svc := newSvc(st)

			b.ResetTimer()
			for range b.N {
				if _, err := legacyWithScopeModelCredential(ctx, svc, "tnt_1", "mgw_1", tc.accountID, providerUpdated); err != nil {
					b.Fatalf("legacyWithScopeModelCredential: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
		})

		b.Run(tc.name+"/After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db, _, newSvc, providerUpdated, _, _, _ := makeCredFixture(b)
			db.skipHistory = true
			st := &credProbeBatchStore{
				credProbeBaseStore: credProbeBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
			}
			svc := newSvc(st)

			b.ResetTimer()
			for range b.N {
				if _, err := svc.ModelCredentialAtVersion(ctx, "tnt_1", "mgw_1", tc.accountID, providerUpdated); err != nil {
					b.Fatalf("ModelCredentialAtVersion: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
		})
	}
}

func BenchmarkModelConnectionProbe(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	ctx := context.Background()

	cases := []struct {
		name       string
		providerID string
		beforeRTTs string
	}{
		{"Native", "mgw_native", "5RTTs"},
		{"Subscription", "mgw_sub", "7RTTs"},
		{"MagpieWithPlugin", "mgw_magpie", "8RTTs"},
	}

	for _, tc := range cases {
		b.Run(tc.name+"/Before_WithScope_"+tc.beforeRTTs, func(b *testing.B) {
			db := makeProbeBaseDB(b)
			db.skipHistory = true
			st := &credProbeFallbackStore{
				credProbeBaseStore: credProbeBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
			}
			svc := NewCredentialService(st, nil)

			b.ResetTimer()
			for range b.N {
				if _, err := legacyWithScopeModelConnectionProbe(ctx, svc, "tnt_1", tc.providerID); err != nil {
					b.Fatalf("legacyWithScopeModelConnectionProbe: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
		})

		b.Run(tc.name+"/After_WithScopeReadBatch_2RTTs", func(b *testing.B) {
			db := makeProbeBaseDB(b)
			db.skipHistory = true
			st := &credProbeBatchStore{
				credProbeBaseStore: credProbeBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
			}
			svc := NewCredentialService(st, nil)

			b.ResetTimer()
			for range b.N {
				if _, err := svc.ModelConnectionProbe(ctx, "tnt_1", tc.providerID); err != nil {
					b.Fatalf("ModelConnectionProbe: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
		})
	}
}
