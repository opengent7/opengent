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

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errBackendCostBatchQueued = errors.New("test: sqlc query queued into backend cost read batch")

type backendCostCapturedQuery struct {
	sql  string
	args []any
}

type backendCostCaptureDBTX struct {
	queries []backendCostCapturedQuery
}

func (c *backendCostCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, backendCostCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errBackendCostBatchQueued
}

func (c *backendCostCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, backendCostCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errBackendCostBatchQueued
}

func (c *backendCostCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, backendCostCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return backendCostCaptureRow{}
}

type backendCostCaptureRow struct{}

func (backendCostCaptureRow) Scan(_ ...any) error { return errBackendCostBatchQueued }

type backendCostReplayDBTX struct {
	db       *backendCostFakeDB
	captured []backendCostCapturedQuery
	used     int
}

func (r *backendCostReplayDBTX) nextCaptured() (backendCostCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return backendCostCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *backendCostReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *backendCostReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *backendCostReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return backendCostErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type backendCostErrorRow struct{ err error }

func (r backendCostErrorRow) Scan(_ ...any) error { return r.err }

type backendCostFnRow struct {
	scan func(dest ...any) error
}

func (r backendCostFnRow) Scan(dest ...any) error { return r.scan(dest...) }

type backendCostRows struct {
	pgx.Rows
	count int
	idx   int
	scan  func(i int, dest ...any) error
	done  bool
}

func (r *backendCostRows) Close()                                       { r.done = true }
func (r *backendCostRows) Err() error                                   { return nil }
func (r *backendCostRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("SELECT") }
func (r *backendCostRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *backendCostRows) RawValues() [][]byte                          { return nil }
func (r *backendCostRows) Conn() *pgx.Conn                              { return nil }
func (r *backendCostRows) Values() ([]any, error)                       { return nil, nil }

func (r *backendCostRows) Next() bool {
	if r.done || r.idx >= r.count {
		return false
	}
	r.idx++
	return true
}

func (r *backendCostRows) Scan(dest ...any) error {
	return r.scan(r.idx-1, dest...)
}

type backendCostUpsertBatchCall struct {
	IDs             []string
	TenantID        string
	ProviderID      string
	RequestIDs      []string
	AttemptIDs      []string
	BackendTraceIDs []string
	StartedAts      []pgtype.Timestamptz
	RawUnits        []string
	CostCurrencies  []string
	ActualAmounts   []pgtype.Numeric
	StandardAmounts []pgtype.Numeric
	ActualUsds      []pgtype.Numeric
	QuotaPerUnits   []string
	EstimateAmounts []pgtype.Numeric
	SyncedAt        pgtype.Timestamptz
}

type backendCostAuditCall struct {
	Action       string
	ResourceType string
	ResourceID   string
	Params       map[string]any
}

type backendCostListCall struct {
	TenantID   string
	Since      pgtype.Timestamptz
	Until      pgtype.Timestamptz
	ProviderID pgtype.Text
	CursorAt   pgtype.Timestamptz
	CursorID   pgtype.Text
	RowLimit   int32
}

type backendCostSumCall struct {
	TenantID   string
	Since      pgtype.Timestamptz
	Until      pgtype.Timestamptz
	ProviderID pgtype.Text
}

type backendCostFakeDB struct {
	provider       sqlc.ModelGatewayProvider
	securityPolicy []byte
	pluginStates   []sqlc.ListTenantModelGatewayPluginStatesRow
	attempts       []sqlc.ListBackendCostAttemptsRow
	listRows       []sqlc.ListLLMBackendCostsRow
	sumRows        []sqlc.SumLLMBackendCostsRow

	failListErr       error
	failSumErr        error
	failBatchOnCall   int
	failBatchErr      error
	onBatchCall       func(callNum int)
	skipRecording     bool
	perQueryRTT       time.Duration
	onPerQueryRTTCall func()

	mu            sync.Mutex
	queries       atomic.Int64
	ops           []string
	batchCalls    []backendCostUpsertBatchCall
	singleUpserts int
	touchCalls    int
	auditCalls    []backendCostAuditCall
	listCalls     []backendCostListCall
	sumCalls      []backendCostSumCall
}

func sleepOrCancel(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func queryOpName(sql string) string {
	const prefix = "-- name: "
	if idx := strings.Index(sql, prefix); idx >= 0 {
		rest := sql[idx+len(prefix):]
		if sp := strings.IndexAny(rest, " \t\r\n"); sp > 0 {
			return rest[:sp]
		}
	}
	return "unknown"
}

func (db *backendCostFakeDB) recordOp(op string) {
	db.queries.Add(1)
	if db.skipRecording {
		return
	}
	db.mu.Lock()
	db.ops = append(db.ops, op)
	db.mu.Unlock()
}

func (db *backendCostFakeDB) maybeWaitPerQuery(ctx context.Context) error {
	if db.onPerQueryRTTCall != nil {
		db.onPerQueryRTTCall()
	}
	return sleepOrCancel(ctx, db.perQueryRTT)
}

func (db *backendCostFakeDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := db.maybeWaitPerQuery(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	op := queryOpName(sql)
	db.recordOp(op)
	switch op {
	case "UpsertLLMBackendCostsBatch":
		callNum := 0
		db.mu.Lock()
		callNum = len(db.batchCalls) + 1
		if !db.skipRecording {
			db.batchCalls = append(db.batchCalls, backendCostUpsertBatchCall{
				IDs:             slices.Clone(args[0].([]string)),
				TenantID:        args[1].(string),
				ProviderID:      args[2].(string),
				RequestIDs:      slices.Clone(args[3].([]string)),
				AttemptIDs:      slices.Clone(args[4].([]string)),
				BackendTraceIDs: slices.Clone(args[5].([]string)),
				StartedAts:      slices.Clone(args[6].([]pgtype.Timestamptz)),
				RawUnits:        slices.Clone(args[7].([]string)),
				CostCurrencies:  slices.Clone(args[8].([]string)),
				ActualAmounts:   slices.Clone(args[9].([]pgtype.Numeric)),
				StandardAmounts: slices.Clone(args[10].([]pgtype.Numeric)),
				ActualUsds:      slices.Clone(args[11].([]pgtype.Numeric)),
				QuotaPerUnits:   slices.Clone(args[12].([]string)),
				EstimateAmounts: slices.Clone(args[13].([]pgtype.Numeric)),
				SyncedAt:        args[14].(pgtype.Timestamptz),
			})
		}
		db.mu.Unlock()
		if db.onBatchCall != nil {
			db.onBatchCall(callNum)
		}
		if db.failBatchOnCall > 0 && callNum == db.failBatchOnCall {
			return pgconn.CommandTag{}, db.failBatchErr
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case "UpsertLLMBackendCost":
		if !db.skipRecording {
			db.mu.Lock()
			db.singleUpserts++
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case "TouchModelGatewayBackendCostsSynced":
		if !db.skipRecording {
			db.mu.Lock()
			db.touchCalls++
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case "InsertAuditLog":
		if !db.skipRecording {
			var params map[string]any
			if raw, ok := args[10].([]byte); ok && len(raw) > 0 {
				_ = json.Unmarshal(raw, &params)
			}
			db.mu.Lock()
			db.auditCalls = append(db.auditCalls, backendCostAuditCall{
				Action:       args[7].(string),
				ResourceType: args[8].(string),
				ResourceID:   args[9].(string),
				Params:       params,
			})
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec %s", op)
	}
}

func (db *backendCostFakeDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := db.maybeWaitPerQuery(ctx); err != nil {
		return nil, err
	}
	op := queryOpName(sql)
	db.recordOp(op)
	switch op {
	case "ListTenantModelGatewayPluginStates":
		rows := db.pluginStates
		return &backendCostRows{
			count: len(rows),
			scan: func(i int, dest ...any) error {
				r := rows[i]
				*dest[0].(*string) = r.PluginKey
				*dest[1].(*string) = r.PlatformStatus
				*dest[2].(*string) = r.TenantDefaultStatus
				*dest[3].(*bool) = r.AllowDedicatedManagement
				*dest[4].(*pgtype.Text) = r.TenantStatus
				return nil
			},
		}, nil
	case "ListBackendCostAttempts":
		rows := db.attempts
		return &backendCostRows{
			count: len(rows),
			scan: func(i int, dest ...any) error {
				r := rows[i]
				*dest[0].(*string) = r.AttemptID
				*dest[1].(*string) = r.RequestID
				*dest[2].(*string) = r.BackendTraceID
				*dest[3].(*pgtype.Timestamptz) = r.StartedAt
				*dest[4].(*pgtype.Text) = r.FinalCostStatus
				*dest[5].(*pgtype.Text) = r.FinalCostCurrency
				*dest[6].(*pgtype.Numeric) = r.FinalCostAmount
				*dest[7].(*pgtype.Text) = r.ReplacedCostStatus
				*dest[8].(*pgtype.Text) = r.ReplacedCostCurrency
				*dest[9].(*pgtype.Numeric) = r.ReplacedCostAmount
				return nil
			},
		}, nil
	case "ListLLMBackendCosts":
		call := backendCostListCall{
			TenantID:   args[0].(string),
			Since:      args[1].(pgtype.Timestamptz),
			Until:      args[2].(pgtype.Timestamptz),
			ProviderID: args[3].(pgtype.Text),
			CursorAt:   args[4].(pgtype.Timestamptz),
			CursorID:   args[5].(pgtype.Text),
			RowLimit:   args[6].(int32),
		}
		if !db.skipRecording {
			db.mu.Lock()
			db.listCalls = append(db.listCalls, call)
			db.mu.Unlock()
		}
		if db.failListErr != nil {
			return nil, db.failListErr
		}
		filtered := make([]sqlc.ListLLMBackendCostsRow, 0, len(db.listRows))
		for _, r := range db.listRows {
			if call.ProviderID.Valid && r.ProviderID != call.ProviderID.String {
				continue
			}
			if call.CursorAt.Valid {
				if r.StartedAt.Time.After(call.CursorAt.Time) ||
					(r.StartedAt.Time.Equal(call.CursorAt.Time) && r.ID >= call.CursorID.String) {
					continue
				}
			}
			filtered = append(filtered, r)
			if len(filtered) >= int(call.RowLimit) {
				break
			}
		}
		return &backendCostRows{
			count: len(filtered),
			scan: func(i int, dest ...any) error {
				r := filtered[i]
				*dest[0].(*string) = r.ID
				*dest[1].(*string) = r.ProviderID
				*dest[2].(*string) = r.ProviderName
				*dest[3].(*string) = r.RequestID
				*dest[4].(*string) = r.AttemptID
				*dest[5].(*string) = r.BackendTraceID
				*dest[6].(*pgtype.Timestamptz) = r.StartedAt
				*dest[7].(*string) = r.RawUnit
				*dest[8].(*pgtype.Text) = r.CostCurrency
				*dest[9].(*pgtype.Numeric) = r.ActualAmount
				*dest[10].(*pgtype.Numeric) = r.StandardAmount
				*dest[11].(*pgtype.Numeric) = r.ActualUsd
				*dest[12].(*pgtype.Text) = r.QuotaPerUnit
				*dest[13].(*pgtype.Numeric) = r.EstimateAmount
				*dest[14].(*pgtype.Timestamptz) = r.SyncedAt
				return nil
			},
		}, nil
	case "SumLLMBackendCosts":
		call := backendCostSumCall{
			TenantID:   args[0].(string),
			Since:      args[1].(pgtype.Timestamptz),
			Until:      args[2].(pgtype.Timestamptz),
			ProviderID: args[3].(pgtype.Text),
		}
		if !db.skipRecording {
			db.mu.Lock()
			db.sumCalls = append(db.sumCalls, call)
			db.mu.Unlock()
		}
		if db.failSumErr != nil {
			return nil, db.failSumErr
		}
		filtered := make([]sqlc.SumLLMBackendCostsRow, 0, len(db.sumRows))
		for _, r := range db.sumRows {
			if call.ProviderID.Valid && r.ProviderID != call.ProviderID.String {
				continue
			}
			filtered = append(filtered, r)
		}
		return &backendCostRows{
			count: len(filtered),
			scan: func(i int, dest ...any) error {
				r := filtered[i]
				*dest[0].(*string) = r.ProviderID
				*dest[1].(*string) = r.ProviderName
				*dest[2].(*string) = r.RawUnit
				*dest[3].(*int64) = r.RecordCount
				*dest[4].(*pgtype.Numeric) = r.ActualAmount
				*dest[5].(*pgtype.Numeric) = r.StandardAmount
				*dest[6].(*pgtype.Numeric) = r.ActualUsd
				*dest[7].(*pgtype.Numeric) = r.EstimateAmount
				return nil
			},
		}, nil
	default:
		return nil, fmt.Errorf("unexpected Query %s", op)
	}
}

func (db *backendCostFakeDB) QueryRow(ctx context.Context, sql string, _ ...any) pgx.Row {
	if err := db.maybeWaitPerQuery(ctx); err != nil {
		return backendCostErrorRow{err: err}
	}
	op := queryOpName(sql)
	db.recordOp(op)
	switch op {
	case "GetModelGatewayProvider":
		return backendCostFnRow{scan: func(dest ...any) error {
			return scanProviderRow(db.provider, dest...)
		}}
	case "GetTenantSecurityPolicy":
		return backendCostFnRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = append([]byte(nil), db.securityPolicy...)
			return nil
		}}
	default:
		return backendCostErrorRow{err: fmt.Errorf("unexpected QueryRow %s", op)}
	}
}

type backendCostBaseStore struct {
	db            *backendCostFakeDB
	rttDelay      time.Duration
	skipRecording bool

	mu             sync.Mutex
	withScopeCalls atomic.Int64
	txCalls        atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
	scopes         []store.Scope
	txScopes       []store.Scope
	batchScopes    []store.Scope
}

func (s *backendCostBaseStore) waitRTT(ctx context.Context) error {
	s.rtts.Add(1)
	return sleepOrCancel(ctx, s.rttDelay)
}

func (s *backendCostBaseStore) runWithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipRecording {
		s.mu.Lock()
		s.scopes = append(s.scopes, scope)
		s.mu.Unlock()
	}
	if err := s.waitRTT(ctx); err != nil {
		return err
	}
	prevDelay := s.db.perQueryRTT
	prevHook := s.db.onPerQueryRTTCall
	s.db.perQueryRTT = s.rttDelay
	s.db.onPerQueryRTTCall = func() { s.rtts.Add(1) }
	defer func() {
		s.db.perQueryRTT = prevDelay
		s.db.onPerQueryRTTCall = prevHook
	}()
	if err := fn(sqlc.New(s.db)); err != nil {
		return err
	}
	return s.waitRTT(ctx)
}

func (s *backendCostBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *backendCostBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.runWithScope(ctx, store.Scope{}, fn)
}

func (s *backendCostBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	return s.runWithScope(ctx, scope, fn)
}

func (s *backendCostBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.txCalls.Add(1)
	if !s.skipRecording {
		s.mu.Lock()
		s.txScopes = append(s.txScopes, scope)
		s.mu.Unlock()
	}
	if err := s.waitRTT(ctx); err != nil {
		return err
	}
	if err := s.waitRTT(ctx); err != nil {
		return err
	}
	prevDelay := s.db.perQueryRTT
	prevHook := s.db.onPerQueryRTTCall
	s.db.perQueryRTT = s.rttDelay
	s.db.onPerQueryRTTCall = func() { s.rtts.Add(1) }
	defer func() {
		s.db.perQueryRTT = prevDelay
		s.db.onPerQueryRTTCall = prevHook
	}()
	if err := fn(sqlc.New(s.db), nil); err != nil {
		return err
	}
	return s.waitRTT(ctx)
}

type backendCostFallbackStore struct {
	backendCostBaseStore
}

type backendCostBatchStore struct {
	backendCostBaseStore
}

func (s *backendCostBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	if !s.skipRecording {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.mu.Unlock()
	}
	if len(steps) == 0 {
		return nil
	}
	capDB := &backendCostCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errBackendCostBatchQueued) {
			return err
		}
		after := len(capDB.queries)
		if after-before > 1 {
			return fmt.Errorf("store.WithScopeReadBatch: step %d queued %d queries (max 1)", i, after-before)
		}
		capturedCounts[i] = after - before
	}
	if len(capDB.queries) == 0 {
		return nil
	}
	if err := s.waitRTT(ctx); err != nil {
		return err
	}
	prevDelay := s.db.perQueryRTT
	prevHook := s.db.onPerQueryRTTCall
	s.db.perQueryRTT = 0
	s.db.onPerQueryRTTCall = nil
	defer func() {
		s.db.perQueryRTT = prevDelay
		s.db.onPerQueryRTTCall = prevHook
	}()
	repDB := &backendCostReplayDBTX{db: s.db, captured: capDB.queries}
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
	return nil
}

type fakeBackendCostManager struct {
	res gateway.ManagementResult
	err error
}

func (f *fakeBackendCostManager) ManageModelConnection(context.Context, gateway.ManagementRequest) (gateway.ManagementResult, error) {
	return f.res, f.err
}

func newBackendCostTestService(st Store, mgr ModelManagementReader, now time.Time) *ModelGatewayService {
	clk := clocktest.New(now)
	svc := NewModelGatewayService(st, audit.NewRecorder(clk), nil).
		WithManagementReader(mgr).
		WithPluginCatalog([]catalog.Entry{{
			Integrity: catalog.IntegrityVerified,
			Manifest: modelgateway.Manifest{
				PluginKey:    "new-api",
				Version:      "1.0.0",
				Capabilities: []string{domain.GatewayManageUsageReconcile},
				CapabilityTiers: map[string]modelgateway.ManagementTier{
					domain.GatewayManageUsageReconcile: modelgateway.TierSelf,
				},
			},
			Compatibility: catalog.Compatibility{
				VerifiedCapabilities: []string{domain.GatewayManageUsageReconcile},
			},
		}})
	svc.clock = clk
	return svc
}

func sampleBackendCostProvider(tenantID, providerID string, reconcileQPU bool) sqlc.ModelGatewayProvider {
	return sqlc.ModelGatewayProvider{
		ID:                    providerID,
		TenantID:              tenantID,
		PluginKey:             "new-api",
		PluginVersion:         "1.0.0",
		ProviderKind:          domain.GatewayKindExternal,
		Name:                  "napi-prod",
		Status:                domain.GatewayStatusActive,
		ManagementScope:       domain.GatewayManagementScopeSelf,
		ManagementResult:      domain.GatewayManagementProbeOK,
		ManagementSecretID:    pgtype.Text{String: "sec_mgmt", Valid: true},
		ReconcileQuotaPerUnit: reconcileQPU,
	}
}

func sampleBackendCostPluginStates() []sqlc.ListTenantModelGatewayPluginStatesRow {
	return []sqlc.ListTenantModelGatewayPluginStatesRow{{
		PluginKey:                "new-api",
		PlatformStatus:           domain.GatewayPluginAllowed,
		TenantDefaultStatus:      domain.GatewayPluginEnabled,
		AllowDedicatedManagement: false,
		TenantStatus:             pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true},
	}}
}

func mustNumeric(t testing.TB, s string) pgtype.Numeric {
	t.Helper()
	var n pgtype.Numeric
	if err := n.Scan(s); err != nil {
		t.Fatalf("scan numeric %q: %v", s, err)
	}
	return n
}

func backendCostAdminCtx(tenantID, userID string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID})
	return tenant.With(ctx, tenant.Scope{TenantID: tenantID, Slug: "acme", Role: authz.TenantAdmin})
}

func TestSyncBackendCostsBatchDedupAcrossChunksAndAudit(t *testing.T) {
	const (
		tenantID   = "tnt_bcost_dedup"
		userID     = "usr_admin"
		providerID = "mgw_dedup"
	)
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	base := now.Add(-2 * time.Hour)

	const (
		uniqueMatched = 600
		unmatchedCnt  = 5
	)
	reqs := make([]modelgateway.UsageRequest, 0, uniqueMatched+unmatchedCnt+2)
	reqs = append(reqs, modelgateway.UsageRequest{RequestID: "", Quota: "999"})
	for i := range uniqueMatched + unmatchedCnt {
		reqs = append(reqs, modelgateway.UsageRequest{
			RequestID: fmt.Sprintf("trace-%04d", i),
			Quota:     fmt.Sprintf("%d", (i+1)*100),
		})
	}
	reqs = append(reqs, modelgateway.UsageRequest{RequestID: "trace-0000", Quota: "999999"})

	attempts := make([]sqlc.ListBackendCostAttemptsRow, 0, uniqueMatched+3)
	for i := range uniqueMatched {
		trace := fmt.Sprintf("trace-%04d", i)
		attempts = append(attempts, sqlc.ListBackendCostAttemptsRow{
			AttemptID:       fmt.Sprintf("lat_first_%04d", i),
			RequestID:       fmt.Sprintf("lrq_first_%04d", i),
			BackendTraceID:  trace,
			StartedAt:       ts(base.Add(time.Duration(i) * time.Second)),
			FinalCostStatus: pgtype.Text{String: domain.LLMCostEstimated, Valid: true},
			FinalCostCurrency: pgtype.Text{
				String: "USD",
				Valid:  true,
			},
			FinalCostAmount: mustNumeric(t, "0.01"),
		})
		if i == 0 {
			attempts = append(attempts, sqlc.ListBackendCostAttemptsRow{
				AttemptID:      "lat_dup_within_chunk",
				RequestID:      "lrq_dup_within_chunk",
				BackendTraceID: "trace-0000",
				StartedAt:      ts(base.Add(500 * time.Millisecond)),
			})
		}
		if i == 520 {
			attempts = append(attempts,
				sqlc.ListBackendCostAttemptsRow{
					AttemptID:      "lat_dup_cross_chunk",
					RequestID:      "lrq_dup_cross_chunk",
					BackendTraceID: "trace-0000",
					StartedAt:      ts(base.Add(520*time.Second + 100*time.Millisecond)),
				},
				sqlc.ListBackendCostAttemptsRow{
					AttemptID:      "lat_dup_chunk2",
					RequestID:      "lrq_dup_chunk2",
					BackendTraceID: "trace-0520",
					StartedAt:      ts(base.Add(520*time.Second + 200*time.Millisecond)),
				},
			)
		}
	}

	db := &backendCostFakeDB{
		provider:       sampleBackendCostProvider(tenantID, providerID, true),
		securityPolicy: []byte(`{"record_backend_cost":true}`),
		pluginStates:   sampleBackendCostPluginStates(),
		attempts:       attempts,
	}
	st := &backendCostBatchStore{backendCostBaseStore: backendCostBaseStore{db: db}}
	mgr := &fakeBackendCostManager{
		res: gateway.ManagementResult{
			OK: true,
			Reconciliation: &modelgateway.BackendRequests{
				Unit:         modelgateway.UnitQuotaPoints,
				QuotaPerUnit: "500000",
				Requests:     reqs,
			},
		},
	}
	svc := newBackendCostTestService(st, mgr, now)

	from := now.AddDate(0, 0, -1)
	out, err := svc.SyncBackendCosts(backendCostAdminCtx(tenantID, userID), providerID, &from, &now)
	if err != nil {
		t.Fatalf("SyncBackendCosts: %v", err)
	}
	if out.BackendRecords != uniqueMatched+unmatchedCnt || out.Recorded != uniqueMatched || out.Unmatched != unmatchedCnt {
		t.Fatalf("counts = (backend=%d recorded=%d unmatched=%d), want (%d, %d, %d)",
			out.BackendRecords, out.Recorded, out.Unmatched, uniqueMatched+unmatchedCnt, uniqueMatched, unmatchedCnt)
	}
	if st.txCalls.Load() != 1 {
		t.Fatalf("WithScopeTx calls = %d, want 1", st.txCalls.Load())
	}
	if db.singleUpserts != 0 {
		t.Fatalf("legacy UpsertLLMBackendCost calls = %d, want 0", db.singleUpserts)
	}
	if db.touchCalls != 1 {
		t.Fatalf("TouchModelGatewayBackendCostsSynced calls = %d, want 1", db.touchCalls)
	}
	if len(db.batchCalls) != 2 {
		t.Fatalf("UpsertLLMBackendCostsBatch calls = %d, want 2 (500 + 100)", len(db.batchCalls))
	}
	if len(db.batchCalls[0].IDs) != 500 || len(db.batchCalls[1].IDs) != 100 {
		t.Fatalf("chunk sizes = [%d, %d], want [500, 100]", len(db.batchCalls[0].IDs), len(db.batchCalls[1].IDs))
	}

	seen := make(map[string]string, uniqueMatched)
	for ci, c := range db.batchCalls {
		if c.TenantID != tenantID || c.ProviderID != providerID {
			t.Fatalf("chunk %d tenant/provider = (%q, %q), want (%q, %q)", ci, c.TenantID, c.ProviderID, tenantID, providerID)
		}
		if !c.SyncedAt.Valid || !c.SyncedAt.Time.Equal(now) {
			t.Fatalf("chunk %d synced_at = %+v, want %v", ci, c.SyncedAt, now)
		}
		chunkSeen := make(map[string]bool, len(c.BackendTraceIDs))
		for i, trace := range c.BackendTraceIDs {
			if chunkSeen[trace] {
				t.Fatalf("chunk %d contains duplicate backend_trace_id %q (would trigger SQLSTATE 21000)", ci, trace)
			}
			chunkSeen[trace] = true
			if prev, dup := seen[trace]; dup {
				t.Fatalf("cross-chunk duplicate backend_trace_id %q (first=%q, second=%q)", trace, prev, c.AttemptIDs[i])
			}
			seen[trace] = c.AttemptIDs[i]
		}
	}
	if len(seen) != uniqueMatched {
		t.Fatalf("unique traces upserted = %d, want %d", len(seen), uniqueMatched)
	}
	if got := seen["trace-0000"]; got != "lat_first_0000" {
		t.Fatalf("trace-0000 attempt = %q, want lat_first_0000 (first match must win)", got)
	}
	if got := seen["trace-0520"]; got != "lat_first_0520" {
		t.Fatalf("trace-0520 attempt = %q, want lat_first_0520 (first match must win)", got)
	}

	txStart := slices.Index(db.ops, "ListBackendCostAttempts")
	if txStart < 0 {
		t.Fatalf("ListBackendCostAttempts missing from ops: %v", db.ops)
	}
	wantTxOps := []string{
		"ListBackendCostAttempts",
		"UpsertLLMBackendCostsBatch",
		"UpsertLLMBackendCostsBatch",
		"TouchModelGatewayBackendCostsSynced",
		"InsertAuditLog",
	}
	if got := db.ops[txStart:]; !reflect.DeepEqual(got, wantTxOps) {
		t.Fatalf("tail ops = %v, want %v", got, wantTxOps)
	}
	if len(db.auditCalls) != 1 {
		t.Fatalf("audit calls = %d, want 1", len(db.auditCalls))
	}
	ac := db.auditCalls[0]
	if ac.Action != "syncModelGatewayProviderBackendCosts" || ac.ResourceType != "model_gateway_provider" || ac.ResourceID != providerID {
		t.Fatalf("audit entry = %+v", ac)
	}
	if ac.Params["recorded"] != float64(uniqueMatched) || ac.Params["unmatched"] != float64(unmatchedCnt) || ac.Params["backend_records"] != float64(uniqueMatched+unmatchedCnt) {
		t.Fatalf("audit params = %+v", ac.Params)
	}
}

func TestSyncBackendCostsBatchMultiChunkAndNullPreservation(t *testing.T) {
	const (
		tenantID   = "tnt_bcost_chunks"
		providerID = "mgw_chunks"
	)
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	base := now.Add(-time.Hour)

	t.Run("1250 unique records flush in 3 chunks of 500+500+250", func(t *testing.T) {
		const total = 1250
		reqs := make([]modelgateway.UsageRequest, total)
		attempts := make([]sqlc.ListBackendCostAttemptsRow, total)
		for i := range total {
			trace := fmt.Sprintf("tr-%04d", i)
			reqs[i] = modelgateway.UsageRequest{
				RequestID: trace,
				Costs: []modelgateway.BackendCost{
					{Basis: modelgateway.CostBasisActual, Amount: "0.0155"},
					{Basis: modelgateway.CostBasisStandard, Amount: "0.013"},
				},
			}
			attempts[i] = sqlc.ListBackendCostAttemptsRow{
				AttemptID:      fmt.Sprintf("lat_%04d", i),
				RequestID:      fmt.Sprintf("lrq_%04d", i),
				BackendTraceID: trace,
				StartedAt:      ts(base.Add(time.Duration(i) * time.Second)),
			}
		}

		db := &backendCostFakeDB{
			provider:     sampleBackendCostProvider(tenantID, providerID, false),
			pluginStates: sampleBackendCostPluginStates(),
			attempts:     attempts,
		}
		st := &backendCostBatchStore{backendCostBaseStore: backendCostBaseStore{db: db}}
		mgr := &fakeBackendCostManager{
			res: gateway.ManagementResult{
				OK: true,
				Reconciliation: &modelgateway.BackendRequests{
					Unit:     modelgateway.UnitUSD,
					Requests: reqs,
				},
			},
		}
		svc := newBackendCostTestService(st, mgr, now)

		out, err := svc.syncBackendCosts(context.Background(), store.Scope{TenantID: tenantID}, providerID, now.AddDate(0, 0, -1), now, now)
		if err != nil {
			t.Fatalf("syncBackendCosts: %v", err)
		}
		if out.Recorded != total || out.Unmatched != 0 || out.BackendRecords != total {
			t.Fatalf("counts = %+v, want recorded=%d unmatched=0", out, total)
		}
		wantSizes := []int{500, 500, 250}
		if len(db.batchCalls) != len(wantSizes) {
			t.Fatalf("batch calls = %d, want %d", len(db.batchCalls), len(wantSizes))
		}
		for i, want := range wantSizes {
			c := db.batchCalls[i]
			for name, n := range map[string]int{
				"IDs": len(c.IDs), "RequestIDs": len(c.RequestIDs), "AttemptIDs": len(c.AttemptIDs),
				"BackendTraceIDs": len(c.BackendTraceIDs), "StartedAts": len(c.StartedAts),
				"RawUnits": len(c.RawUnits), "CostCurrencies": len(c.CostCurrencies),
				"ActualAmounts": len(c.ActualAmounts), "StandardAmounts": len(c.StandardAmounts),
				"ActualUsds": len(c.ActualUsds), "QuotaPerUnits": len(c.QuotaPerUnits),
				"EstimateAmounts": len(c.EstimateAmounts),
			} {
				if n != want {
					t.Fatalf("chunk %d %s len = %d, want %d", i, name, n, want)
				}
			}
		}
		if db.touchCalls != 1 {
			t.Fatalf("touchCalls = %d, want 1", db.touchCalls)
		}
	})

	t.Run("nullable numeric text timestamptz and final-over-replaced USD estimate matrix", func(t *testing.T) {
		for _, mode := range []struct {
			name         string
			unit         string
			reconcileQPU bool
			qpu          string
		}{
			{name: "usd", unit: modelgateway.UnitUSD, reconcileQPU: false, qpu: ""},
			{name: "quota_points_with_qpu", unit: modelgateway.UnitQuotaPoints, reconcileQPU: true, qpu: "500000"},
			{name: "quota_points_no_qpu", unit: modelgateway.UnitQuotaPoints, reconcileQPU: false, qpu: "500000"},
		} {
			t.Run(mode.name, func(t *testing.T) {
				reqs := []modelgateway.UsageRequest{
					{
						RequestID: "tr-0",
						Quota:     "500000",
						Costs: []modelgateway.BackendCost{
							{Basis: modelgateway.CostBasisActual, Amount: "0.0155"},
							{Basis: modelgateway.CostBasisStandard, Amount: "0.013"},
						},
					},
					{
						RequestID: "tr-1",
						Quota:     "250000",
						Costs: []modelgateway.BackendCost{
							{Basis: modelgateway.CostBasisActual, Amount: "0.005"},
						},
					},
					{
						RequestID: "tr-2",
						Quota:     "100000",
						Costs: []modelgateway.BackendCost{
							{Basis: modelgateway.CostBasisActual, Amount: "0.002"},
						},
					},
					{
						RequestID: "tr-3",
					},
				}
				attempts := []sqlc.ListBackendCostAttemptsRow{
					{
						AttemptID:            "lat_0",
						RequestID:            "lrq_0",
						BackendTraceID:       "tr-0",
						StartedAt:            ts(base),
						FinalCostStatus:      pgtype.Text{String: domain.LLMCostEstimated, Valid: true},
						FinalCostCurrency:    pgtype.Text{String: "USD", Valid: true},
						FinalCostAmount:      mustNumeric(t, "0.09"),
						ReplacedCostStatus:   pgtype.Text{String: domain.LLMCostEstimated, Valid: true},
						ReplacedCostCurrency: pgtype.Text{String: "USD", Valid: true},
						ReplacedCostAmount:   mustNumeric(t, "0.04"),
					},
					{
						AttemptID:            "lat_1",
						RequestID:            "lrq_1",
						BackendTraceID:       "tr-1",
						StartedAt:            ts(base.Add(time.Minute)),
						FinalCostStatus:      pgtype.Text{String: "unpriced", Valid: true},
						FinalCostCurrency:    pgtype.Text{String: "USD", Valid: true},
						FinalCostAmount:      mustNumeric(t, "0.08"),
						ReplacedCostStatus:   pgtype.Text{String: domain.LLMCostEstimated, Valid: true},
						ReplacedCostCurrency: pgtype.Text{String: "USD", Valid: true},
						ReplacedCostAmount:   mustNumeric(t, "0.03"),
					},
					{
						AttemptID:            "lat_2",
						RequestID:            "lrq_2",
						BackendTraceID:       "tr-2",
						StartedAt:            ts(base.Add(2 * time.Minute)),
						FinalCostStatus:      pgtype.Text{String: domain.LLMCostEstimated, Valid: true},
						FinalCostCurrency:    pgtype.Text{String: "EUR", Valid: true},
						FinalCostAmount:      mustNumeric(t, "0.07"),
						ReplacedCostStatus:   pgtype.Text{String: domain.LLMCostEstimated, Valid: true},
						ReplacedCostCurrency: pgtype.Text{String: "USD", Valid: true},
						ReplacedCostAmount:   mustNumeric(t, "0.02"),
					},
					{
						AttemptID:      "lat_3",
						RequestID:      "lrq_3",
						BackendTraceID: "tr-3",
						StartedAt:      pgtype.Timestamptz{Valid: false},
					},
				}

				db := &backendCostFakeDB{
					provider:     sampleBackendCostProvider(tenantID, providerID, mode.reconcileQPU),
					pluginStates: sampleBackendCostPluginStates(),
					attempts:     attempts,
				}
				st := &backendCostBatchStore{backendCostBaseStore: backendCostBaseStore{db: db}}
				mgr := &fakeBackendCostManager{
					res: gateway.ManagementResult{
						OK: true,
						Reconciliation: &modelgateway.BackendRequests{
							Unit:         mode.unit,
							QuotaPerUnit: mode.qpu,
							Requests:     reqs,
						},
					},
				}
				svc := newBackendCostTestService(st, mgr, now)

				out, err := svc.syncBackendCosts(context.Background(), store.Scope{TenantID: tenantID}, providerID, now.AddDate(0, 0, -1), now, now)
				if err != nil {
					t.Fatalf("syncBackendCosts: %v", err)
				}
				if out.Recorded != 4 || out.Unmatched != 0 {
					t.Fatalf("counts = %+v", out)
				}
				if len(db.batchCalls) != 1 {
					t.Fatalf("batch calls = %d, want 1", len(db.batchCalls))
				}
				c := db.batchCalls[0]

				if got := decimalString(c.EstimateAmounts[0]); got != "0.09" {
					t.Fatalf("row 0 estimate = %q, want 0.09 (final over replaced)", got)
				}
				if got := decimalString(c.EstimateAmounts[1]); got != "0.03" {
					t.Fatalf("row 1 estimate = %q, want 0.03 (replaced fallback)", got)
				}
				if got := decimalString(c.EstimateAmounts[2]); got != "0.02" {
					t.Fatalf("row 2 estimate = %q, want 0.02 (replaced when final non-USD)", got)
				}
				if c.EstimateAmounts[3].Valid {
					t.Fatalf("row 3 estimate valid = true, want NULL")
				}

				if !c.StartedAts[0].Valid || c.StartedAts[3].Valid {
					t.Fatalf("started_ats validity = (%v, %v), want (true, false)", c.StartedAts[0].Valid, c.StartedAts[3].Valid)
				}

				if c.ActualAmounts[3].Valid || c.StandardAmounts[3].Valid || c.ActualUsds[3].Valid || c.EstimateAmounts[3].Valid {
					t.Fatalf("row 3 numerics must all be NULL: actual=%v std=%v usd=%v est=%v",
						c.ActualAmounts[3].Valid, c.StandardAmounts[3].Valid, c.ActualUsds[3].Valid, c.EstimateAmounts[3].Valid)
				}

				switch mode.name {
				case "usd":
					if c.CostCurrencies[0] != "USD" || c.CostCurrencies[3] != "USD" {
						t.Fatalf("usd cost_currencies = %v, want USD", c.CostCurrencies)
					}
					if c.QuotaPerUnits[0] != "" || c.QuotaPerUnits[3] != "" {
						t.Fatalf("usd quota_per_units = %v, want empty (NULL via array_replace)", c.QuotaPerUnits)
					}
					if decimalString(c.ActualAmounts[0]) != "0.0155" || decimalString(c.StandardAmounts[0]) != "0.013" || decimalString(c.ActualUsds[0]) != "0.0155" {
						t.Fatalf("row 0 usd amounts = (%s, %s, %s)", decimalString(c.ActualAmounts[0]), decimalString(c.StandardAmounts[0]), decimalString(c.ActualUsds[0]))
					}
					if c.StandardAmounts[1].Valid {
						t.Fatalf("row 1 missing standard_amount must be NULL")
					}
				case "quota_points_with_qpu":
					if c.CostCurrencies[0] != "" || c.CostCurrencies[3] != "" {
						t.Fatalf("quota_points cost_currencies = %v, want empty (NULL via array_replace)", c.CostCurrencies)
					}
					if c.StandardAmounts[0].Valid {
						t.Fatalf("quota_points standard_amount must be NULL")
					}
					if c.QuotaPerUnits[0] != "500000" || c.QuotaPerUnits[3] != "" {
						t.Fatalf("quota_per_units = %v, want [500000, ..., '']", c.QuotaPerUnits)
					}
					if !c.ActualUsds[0].Valid {
						t.Fatalf("row 0 actual_usd should be valid when qpu is enabled")
					}
				case "quota_points_no_qpu":
					if c.CostCurrencies[0] != "" || c.QuotaPerUnits[0] != "" {
						t.Fatalf("quota_points no-qpu nullable texts = (%q, %q), want empty (NULL)", c.CostCurrencies[0], c.QuotaPerUnits[0])
					}
					if c.StandardAmounts[0].Valid || c.ActualUsds[0].Valid {
						t.Fatalf("quota_points no-qpu standard/actual_usd must be NULL: std=%v usd=%v", c.StandardAmounts[0].Valid, c.ActualUsds[0].Valid)
					}
				}

				m := pgtype.NewMap()
				numBuf, err := m.Encode(pgtype.NumericArrayOID, pgtype.TextFormatCode, c.EstimateAmounts, nil)
				if err != nil {
					t.Fatalf("encode numeric[]: %v", err)
				}
				if !strings.HasSuffix(string(numBuf), ",NULL}") {
					t.Fatalf("encoded numeric[] = %q, want trailing NULL element", string(numBuf))
				}
				tsBuf, err := m.Encode(pgtype.TimestamptzArrayOID, pgtype.TextFormatCode, c.StartedAts, nil)
				if err != nil {
					t.Fatalf("encode timestamptz[]: %v", err)
				}
				if !strings.HasSuffix(string(tsBuf), ",NULL}") {
					t.Fatalf("encoded timestamptz[] = %q, want trailing NULL element", string(tsBuf))
				}
			})
		}
	})
}

func TestSyncBackendCostsBatchErrorsAndEmpty(t *testing.T) {
	const (
		tenantID   = "tnt_bcost_err"
		providerID = "mgw_err"
	)
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)

	t.Run("zero backend records still touches synced_at without batch upsert", func(t *testing.T) {
		db := &backendCostFakeDB{
			provider:     sampleBackendCostProvider(tenantID, providerID, false),
			pluginStates: sampleBackendCostPluginStates(),
		}
		st := &backendCostBatchStore{backendCostBaseStore: backendCostBaseStore{db: db}}
		mgr := &fakeBackendCostManager{
			res: gateway.ManagementResult{
				OK:             true,
				Reconciliation: &modelgateway.BackendRequests{Unit: modelgateway.UnitUSD},
			},
		}
		svc := newBackendCostTestService(st, mgr, now)
		out, err := svc.syncBackendCosts(context.Background(), store.Scope{TenantID: tenantID}, providerID, now.AddDate(0, 0, -1), now, now)
		if err != nil {
			t.Fatalf("syncBackendCosts: %v", err)
		}
		if out.BackendRecords != 0 || out.Recorded != 0 || out.Unmatched != 0 {
			t.Fatalf("counts = %+v", out)
		}
		if len(db.batchCalls) != 0 || db.touchCalls != 1 {
			t.Fatalf("batchCalls=%d touchCalls=%d, want 0, 1", len(db.batchCalls), db.touchCalls)
		}
	})

	t.Run("non-empty backend records with 0 matched attempts skips batch upsert", func(t *testing.T) {
		db := &backendCostFakeDB{
			provider:     sampleBackendCostProvider(tenantID, providerID, false),
			pluginStates: sampleBackendCostPluginStates(),
		}
		st := &backendCostBatchStore{backendCostBaseStore: backendCostBaseStore{db: db}}
		mgr := &fakeBackendCostManager{
			res: gateway.ManagementResult{
				OK: true,
				Reconciliation: &modelgateway.BackendRequests{
					Unit: modelgateway.UnitUSD,
					Requests: []modelgateway.UsageRequest{
						{RequestID: "unmatched-1", Costs: []modelgateway.BackendCost{{Basis: modelgateway.CostBasisActual, Amount: "0.01"}}},
						{RequestID: "unmatched-2", Costs: []modelgateway.BackendCost{{Basis: modelgateway.CostBasisActual, Amount: "0.02"}}},
					},
				},
			},
		}
		svc := newBackendCostTestService(st, mgr, now)
		out, err := svc.syncBackendCosts(context.Background(), store.Scope{TenantID: tenantID}, providerID, now.AddDate(0, 0, -1), now, now)
		if err != nil {
			t.Fatalf("syncBackendCosts: %v", err)
		}
		if out.BackendRecords != 2 || out.Recorded != 0 || out.Unmatched != 2 {
			t.Fatalf("counts = %+v, want backend=2 recorded=0 unmatched=2", out)
		}
		if len(db.batchCalls) != 0 || db.touchCalls != 1 {
			t.Fatalf("batchCalls=%d touchCalls=%d, want 0, 1", len(db.batchCalls), db.touchCalls)
		}
	})

	t.Run("chunk 2 failure aborts tx before TouchModelGatewayBackendCostsSynced", func(t *testing.T) {
		const total = 650
		reqs := make([]modelgateway.UsageRequest, total)
		attempts := make([]sqlc.ListBackendCostAttemptsRow, total)
		for i := range total {
			trace := fmt.Sprintf("tr-%04d", i)
			reqs[i] = modelgateway.UsageRequest{RequestID: trace, Quota: "10"}
			attempts[i] = sqlc.ListBackendCostAttemptsRow{
				AttemptID: fmt.Sprintf("lat_%04d", i), RequestID: fmt.Sprintf("lrq_%04d", i),
				BackendTraceID: trace, StartedAt: ts(now.Add(-time.Minute)),
			}
		}
		boom := errors.New("db write failed on chunk 2")
		db := &backendCostFakeDB{
			provider:        sampleBackendCostProvider(tenantID, providerID, false),
			pluginStates:    sampleBackendCostPluginStates(),
			attempts:        attempts,
			failBatchOnCall: 2,
			failBatchErr:    boom,
		}
		st := &backendCostBatchStore{backendCostBaseStore: backendCostBaseStore{db: db}}
		mgr := &fakeBackendCostManager{
			res: gateway.ManagementResult{
				OK:             true,
				Reconciliation: &modelgateway.BackendRequests{Unit: modelgateway.UnitQuotaPoints, Requests: reqs},
			},
		}
		svc := newBackendCostTestService(st, mgr, now)
		_, err := svc.syncBackendCosts(context.Background(), store.Scope{TenantID: tenantID}, providerID, now.AddDate(0, 0, -1), now, now)
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "record backend costs:") {
			t.Fatalf("err = %v, want wrapped %v", err, boom)
		}
		if len(db.batchCalls) != 2 || db.touchCalls != 0 {
			t.Fatalf("batchCalls=%d touchCalls=%d, want 2, 0", len(db.batchCalls), db.touchCalls)
		}
	})

	t.Run("context canceled between chunks stops before chunk 2 and touch", func(t *testing.T) {
		const total = 650
		reqs := make([]modelgateway.UsageRequest, total)
		attempts := make([]sqlc.ListBackendCostAttemptsRow, total)
		for i := range total {
			trace := fmt.Sprintf("tr-%04d", i)
			reqs[i] = modelgateway.UsageRequest{RequestID: trace, Quota: "10"}
			attempts[i] = sqlc.ListBackendCostAttemptsRow{
				AttemptID: fmt.Sprintf("lat_%04d", i), RequestID: fmt.Sprintf("lrq_%04d", i),
				BackendTraceID: trace, StartedAt: ts(now.Add(-time.Minute)),
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		db := &backendCostFakeDB{
			provider:     sampleBackendCostProvider(tenantID, providerID, false),
			pluginStates: sampleBackendCostPluginStates(),
			attempts:     attempts,
			onBatchCall: func(callNum int) {
				if callNum == 1 {
					cancel()
				}
			},
		}
		st := &backendCostBatchStore{backendCostBaseStore: backendCostBaseStore{db: db}}
		mgr := &fakeBackendCostManager{
			res: gateway.ManagementResult{
				OK:             true,
				Reconciliation: &modelgateway.BackendRequests{Unit: modelgateway.UnitQuotaPoints, Requests: reqs},
			},
		}
		svc := newBackendCostTestService(st, mgr, now)
		_, err := svc.syncBackendCosts(ctx, store.Scope{TenantID: tenantID}, providerID, now.AddDate(0, 0, -1), now, now)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if len(db.batchCalls) != 1 || db.touchCalls != 0 {
			t.Fatalf("batchCalls=%d touchCalls=%d, want 1, 0", len(db.batchCalls), db.touchCalls)
		}
	})
}

func TestListBackendCostsBatchAndFallbackParity(t *testing.T) {
	const (
		tenantID = "tnt_bcost_list"
		userID   = "usr_bcost_admin"
	)
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	from := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)
	ctx := backendCostAdminCtx(tenantID, userID)

	sampleListRows := []sqlc.ListLLMBackendCostsRow{
		{
			ID:             "lbc_03",
			ProviderID:     "mgw_a",
			ProviderName:   "napi-a",
			RequestID:      "lrq_3",
			AttemptID:      "lat_3",
			BackendTraceID: "tr-3",
			StartedAt:      ts(now.Add(-10 * time.Minute)),
			RawUnit:        modelgateway.UnitQuotaPoints,
			ActualAmount:   mustNumeric(t, "60"),
			ActualUsd:      mustNumeric(t, "0.00012"),
			QuotaPerUnit:   pgtype.Text{String: "500000", Valid: true},
			EstimateAmount: mustNumeric(t, "0.01"),
			SyncedAt:       ts(now),
		},
		{
			ID:             "lbc_02",
			ProviderID:     "mgw_a",
			ProviderName:   "napi-a",
			RequestID:      "lrq_2",
			AttemptID:      "lat_2",
			BackendTraceID: "tr-2",
			StartedAt:      ts(now.Add(-20 * time.Minute)),
			RawUnit:        modelgateway.UnitQuotaPoints,
			ActualAmount:   mustNumeric(t, "40"),
			ActualUsd:      mustNumeric(t, "0.00008"),
			QuotaPerUnit:   pgtype.Text{String: "500000", Valid: true},
			SyncedAt:       ts(now),
		},
		{
			ID:             "lbc_01",
			ProviderID:     "mgw_b",
			ProviderName:   "sub2-b",
			RequestID:      "lrq_1",
			AttemptID:      "lat_1",
			BackendTraceID: "tr-1",
			StartedAt:      ts(now.Add(-30 * time.Minute)),
			RawUnit:        modelgateway.UnitUSD,
			CostCurrency:   pgtype.Text{String: "USD", Valid: true},
			ActualAmount:   mustNumeric(t, "0.025"),
			StandardAmount: mustNumeric(t, "0.03"),
			ActualUsd:      mustNumeric(t, "0.025"),
			EstimateAmount: mustNumeric(t, "0.02"),
			SyncedAt:       ts(now),
		},
	}
	sampleSumRows := []sqlc.SumLLMBackendCostsRow{
		{
			ProviderID:     "mgw_a",
			ProviderName:   "napi-a",
			RawUnit:        modelgateway.UnitQuotaPoints,
			RecordCount:    2,
			ActualAmount:   mustNumeric(t, "100"),
			ActualUsd:      mustNumeric(t, "0.0002"),
			EstimateAmount: mustNumeric(t, "0.01"),
		},
		{
			ProviderID:     "mgw_b",
			ProviderName:   "sub2-b",
			RawUnit:        modelgateway.UnitUSD,
			RecordCount:    1,
			ActualAmount:   mustNumeric(t, "0.025"),
			StandardAmount: mustNumeric(t, "0.03"),
			ActualUsd:      mustNumeric(t, "0.025"),
			EstimateAmount: mustNumeric(t, "0.02"),
		},
	}

	wantScope := store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true, RepeatableRead: true}

	t.Run("batched 1-RTT vs fallback parity with cursor pagination and provider filter", func(t *testing.T) {
		batchDB := &backendCostFakeDB{listRows: sampleListRows, sumRows: sampleSumRows}
		batchSt := &backendCostBatchStore{backendCostBaseStore: backendCostBaseStore{db: batchDB}}
		batchSvc := newBackendCostTestService(batchSt, nil, now)

		fbDB := &backendCostFakeDB{listRows: sampleListRows, sumRows: sampleSumRows}
		fbSt := &backendCostFallbackStore{backendCostBaseStore: backendCostBaseStore{db: fbDB}}
		fbSvc := newBackendCostTestService(fbSt, nil, now)

		bPage1, err := batchSvc.ListBackendCosts(ctx, &from, &to, "", 2, "")
		if err != nil {
			t.Fatalf("batch ListBackendCosts page 1: %v", err)
		}
		fPage1, err := fbSvc.ListBackendCosts(ctx, &from, &to, "", 2, "")
		if err != nil {
			t.Fatalf("fallback ListBackendCosts page 1: %v", err)
		}
		if !reflect.DeepEqual(bPage1, fPage1) {
			t.Fatalf("page 1 mismatch:\nbatch:    %+v\nfallback: %+v", bPage1, fPage1)
		}
		if len(bPage1.Items) != 2 || len(bPage1.Totals) != 2 || bPage1.NextPageToken == "" {
			t.Fatalf("page 1 shape = items:%d totals:%d next:%q", len(bPage1.Items), len(bPage1.Totals), bPage1.NextPageToken)
		}
		if batchSt.batchCalls.Load() != 1 || batchSt.withScopeCalls.Load() != 0 || batchSt.rtts.Load() != 1 {
			t.Fatalf("batch store stats: batch=%d withScope=%d rtts=%d, want 1, 0, 1",
				batchSt.batchCalls.Load(), batchSt.withScopeCalls.Load(), batchSt.rtts.Load())
		}
		if !reflect.DeepEqual(batchSt.batchScopes, []store.Scope{wantScope}) {
			t.Fatalf("batch scope = %+v, want [%+v]", batchSt.batchScopes, wantScope)
		}
		if fbSt.withScopeCalls.Load() != 1 || fbSt.rtts.Load() != 4 {
			t.Fatalf("fallback store stats: withScope=%d rtts=%d, want 1, 4", fbSt.withScopeCalls.Load(), fbSt.rtts.Load())
		}
		if !reflect.DeepEqual(fbSt.scopes, []store.Scope{wantScope}) {
			t.Fatalf("fallback scope = %+v, want [%+v]", fbSt.scopes, wantScope)
		}

		bPage2, err := batchSvc.ListBackendCosts(ctx, &from, &to, "", 2, bPage1.NextPageToken)
		if err != nil {
			t.Fatalf("batch ListBackendCosts page 2: %v", err)
		}
		fPage2, err := fbSvc.ListBackendCosts(ctx, &from, &to, "", 2, fPage1.NextPageToken)
		if err != nil {
			t.Fatalf("fallback ListBackendCosts page 2: %v", err)
		}
		if !reflect.DeepEqual(bPage2, fPage2) {
			t.Fatalf("page 2 mismatch:\nbatch:    %+v\nfallback: %+v", bPage2, fPage2)
		}
		if len(bPage2.Items) != 1 || bPage2.Items[0].BackendRequestID != "tr-1" || bPage2.NextPageToken != "" {
			t.Fatalf("page 2 items = %+v, next=%q", bPage2.Items, bPage2.NextPageToken)
		}
		if len(bPage2.Totals) != 2 {
			t.Fatalf("page 2 totals len = %d, want 2 (summary must ignore cursor)", len(bPage2.Totals))
		}
		lastList := batchDB.listCalls[len(batchDB.listCalls)-1]
		lastSum := batchDB.sumCalls[len(batchDB.sumCalls)-1]
		if !lastList.CursorAt.Valid || lastList.CursorID.String != "lbc_02" || lastList.RowLimit != 3 {
			t.Fatalf("page 2 list params = %+v, want cursor=(lbc_02), rowLimit=3", lastList)
		}
		if lastSum.TenantID != tenantID || lastSum.ProviderID.Valid || !lastSum.Since.Time.Equal(from) || !lastSum.Until.Time.Equal(to.AddDate(0, 0, 1)) {
			t.Fatalf("page 2 sum params = %+v", lastSum)
		}

		bFiltered, err := batchSvc.ListBackendCosts(ctx, &from, &to, "mgw_a", 1, "")
		if err != nil {
			t.Fatalf("batch filtered: %v", err)
		}
		fFiltered, err := fbSvc.ListBackendCosts(ctx, &from, &to, "mgw_a", 1, "")
		if err != nil {
			t.Fatalf("fallback filtered: %v", err)
		}
		if !reflect.DeepEqual(bFiltered, fFiltered) {
			t.Fatalf("filtered mismatch:\nbatch:    %+v\nfallback: %+v", bFiltered, fFiltered)
		}
		if len(bFiltered.Items) != 1 || len(bFiltered.Totals) != 1 || bFiltered.Totals[0].ProviderID != "mgw_a" || bFiltered.NextPageToken == "" {
			t.Fatalf("filtered result = %+v", bFiltered)
		}
		if !batchDB.sumCalls[len(batchDB.sumCalls)-1].ProviderID.Valid || batchDB.sumCalls[len(batchDB.sumCalls)-1].ProviderID.String != "mgw_a" {
			t.Fatalf("sum query missed provider filter: %+v", batchDB.sumCalls[len(batchDB.sumCalls)-1])
		}
	})

	t.Run("empty result returns non-nil empty slices", func(t *testing.T) {
		db := &backendCostFakeDB{}
		st := &backendCostBatchStore{backendCostBaseStore: backendCostBaseStore{db: db}}
		svc := newBackendCostTestService(st, nil, now)
		out, err := svc.ListBackendCosts(ctx, &from, &to, "", 50, "")
		if err != nil {
			t.Fatalf("ListBackendCosts empty: %v", err)
		}
		if out.Items == nil || len(out.Items) != 0 || out.Totals == nil || len(out.Totals) != 0 || out.NextPageToken != "" {
			t.Fatalf("empty result = %+v", out)
		}
	})

	t.Run("auth and input validation fail before DB access (0 DB calls)", func(t *testing.T) {
		future := now.AddDate(0, 0, 2)
		for _, tc := range []struct {
			name      string
			ctx       context.Context
			to        *time.Time
			pageToken string
			wantCode  errs.Code
		}{
			{name: "missing tenant scope", ctx: context.Background(), wantCode: ""},
			{name: "missing identity", ctx: tenant.With(context.Background(), tenant.Scope{TenantID: tenantID, Role: authz.TenantAdmin}), wantCode: ""},
			{name: "member forbidden", ctx: gatewayCtx(authz.ProjectMember), wantCode: errs.CodePermissionDenied},
			{name: "auditor forbidden", ctx: gatewayCtx(authz.Auditor), wantCode: errs.CodePermissionDenied},
			{name: "outsider not found", ctx: gatewayCtx(""), wantCode: errs.CodeNotFound},
			{name: "future date invalid", ctx: ctx, to: &future, wantCode: errs.CodeInvalidArgument},
			{name: "malformed page token", ctx: ctx, pageToken: "!!!not-base64!!!", wantCode: errs.CodeInvalidArgument},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db := &backendCostFakeDB{}
				st := &backendCostBatchStore{backendCostBaseStore: backendCostBaseStore{db: db}}
				svc := newBackendCostTestService(st, nil, now)
				_, err := svc.ListBackendCosts(tc.ctx, nil, tc.to, "", 50, tc.pageToken)
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if tc.wantCode != "" {
					if got := errCode(err); got != tc.wantCode {
						t.Fatalf("errCode(%v) = %s, want %s", err, got, tc.wantCode)
					}
				}
				if st.batchCalls.Load() != 0 || st.withScopeCalls.Load() != 0 || db.queries.Load() != 0 {
					t.Fatalf("failed pre-check touched DB: batch=%d withScope=%d queries=%d",
						st.batchCalls.Load(), st.withScopeCalls.Load(), db.queries.Load())
				}
			})
		}
	})

	t.Run("query error propagation on both batched and fallback stores", func(t *testing.T) {
		listBoom := errors.New("list backend costs boom")
		sumBoom := errors.New("sum backend costs boom")
		for _, tc := range []struct {
			name    string
			listErr error
			sumErr  error
			want    error
		}{
			{name: "list query error", listErr: listBoom, want: listBoom},
			{name: "sum query error", sumErr: sumBoom, want: sumBoom},
		} {
			for _, batched := range []bool{true, false} {
				mode := "fallback"
				if batched {
					mode = "batched"
				}
				t.Run(tc.name+"/"+mode, func(t *testing.T) {
					db := &backendCostFakeDB{
						listRows:    sampleListRows,
						sumRows:     sampleSumRows,
						failListErr: tc.listErr,
						failSumErr:  tc.sumErr,
					}
					var st Store
					if batched {
						st = &backendCostBatchStore{backendCostBaseStore: backendCostBaseStore{db: db}}
					} else {
						st = &backendCostFallbackStore{backendCostBaseStore: backendCostBaseStore{db: db}}
					}
					svc := newBackendCostTestService(st, nil, now)
					_, err := svc.ListBackendCosts(ctx, &from, &to, "", 50, "")
					if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), "backend costs:") {
						t.Fatalf("err = %v, want wrapped %v", err, tc.want)
					}
				})
			}
		}
	})
}

func BenchmarkLLMBackendCosts(b *testing.B) {
	const (
		tenantID   = "tnt_bench"
		userID     = "usr_bench"
		providerID = "mgw_bench"
	)
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	base := now.Add(-time.Hour)
	from := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)

	const nAttempts = 500
	reqs := make([]modelgateway.UsageRequest, nAttempts)
	attempts := make([]sqlc.ListBackendCostAttemptsRow, nAttempts)
	records := make(map[string]modelgateway.UsageRequest, nAttempts)
	traceIDs := make([]string, nAttempts)
	for i := range nAttempts {
		trace := fmt.Sprintf("bench-tr-%04d", i)
		req := modelgateway.UsageRequest{
			RequestID: trace,
			Costs: []modelgateway.BackendCost{
				{Basis: modelgateway.CostBasisActual, Amount: "0.0155"},
				{Basis: modelgateway.CostBasisStandard, Amount: "0.013"},
			},
		}
		reqs[i] = req
		records[trace] = req
		traceIDs[i] = trace
		attempts[i] = sqlc.ListBackendCostAttemptsRow{
			AttemptID:         fmt.Sprintf("lat_%04d", i),
			RequestID:         fmt.Sprintf("lrq_%04d", i),
			BackendTraceID:    trace,
			StartedAt:         ts(base.Add(time.Duration(i) * time.Second)),
			FinalCostStatus:   pgtype.Text{String: domain.LLMCostEstimated, Valid: true},
			FinalCostCurrency: pgtype.Text{String: "USD", Valid: true},
			FinalCostAmount:   mustNumeric(b, "0.01"),
		}
	}

	b.Run("syncBackendCosts_500Attempts/1msRTT", func(b *testing.B) {
		const rtt = time.Millisecond
		scope := store.Scope{TenantID: tenantID}
		since, until, _ := reconcileWindow(now.AddDate(0, 0, -1), now, now)

		b.Run("Before_Sequential500Upserts", func(b *testing.B) {
			db := &backendCostFakeDB{
				provider:      sampleBackendCostProvider(tenantID, providerID, false),
				pluginStates:  sampleBackendCostPluginStates(),
				attempts:      attempts,
				skipRecording: true,
			}
			st := &backendCostBatchStore{backendCostBaseStore: backendCostBaseStore{db: db, rttDelay: rtt, skipRecording: true}}
			ctx := context.Background()

			b.ResetTimer()
			for range b.N {
				err := st.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
					rows, err := q.ListBackendCostAttempts(ctx, sqlc.ListBackendCostAttemptsParams{
						TenantID: tenantID, ProviderID: providerID, TraceIds: traceIDs, Since: ts(since), Until: ts(until),
					})
					if err != nil {
						return err
					}
					done := make(map[string]bool, len(rows))
					for _, a := range rows {
						if done[a.BackendTraceID] {
							continue
						}
						done[a.BackendTraceID] = true
						p, err := buildBackendCostParams(tenantID, providerID, a, records[a.BackendTraceID], modelgateway.UnitUSD, "", now)
						if err != nil {
							return err
						}
						if err := q.UpsertLLMBackendCost(ctx, p); err != nil {
							return err
						}
					}
					return q.TouchModelGatewayBackendCostsSynced(ctx, sqlc.TouchModelGatewayBackendCostsSyncedParams{
						TenantID: tenantID, ID: providerID, SyncedAt: ts(now),
					})
				})
				if err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.txCalls.Load())/float64(b.N), "txs/op")
		})

		b.Run("After_ChunkedBatchUpsert", func(b *testing.B) {
			db := &backendCostFakeDB{
				provider:      sampleBackendCostProvider(tenantID, providerID, false),
				pluginStates:  sampleBackendCostPluginStates(),
				attempts:      attempts,
				skipRecording: true,
			}
			st := &backendCostBatchStore{backendCostBaseStore: backendCostBaseStore{db: db, rttDelay: rtt, skipRecording: true}}
			ctx := context.Background()

			b.ResetTimer()
			for range b.N {
				err := st.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
					rows, err := q.ListBackendCostAttempts(ctx, sqlc.ListBackendCostAttemptsParams{
						TenantID: tenantID, ProviderID: providerID, TraceIds: traceIDs, Since: ts(since), Until: ts(until),
					})
					if err != nil {
						return err
					}
					if _, err := upsertBackendCostsBatch(ctx, q, tenantID, providerID, rows, records, modelgateway.UnitUSD, "", now); err != nil {
						return err
					}
					return q.TouchModelGatewayBackendCostsSynced(ctx, sqlc.TouchModelGatewayBackendCostsSyncedParams{
						TenantID: tenantID, ID: providerID, SyncedAt: ts(now),
					})
				})
				if err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.txCalls.Load())/float64(b.N), "txs/op")
		})
	})

	listRows := make([]sqlc.ListLLMBackendCostsRow, 51)
	for i := range listRows {
		listRows[i] = sqlc.ListLLMBackendCostsRow{
			ID:             fmt.Sprintf("lbc_%03d", 51-i),
			ProviderID:     providerID,
			ProviderName:   "napi-prod",
			RequestID:      fmt.Sprintf("lrq_%03d", i),
			AttemptID:      fmt.Sprintf("lat_%03d", i),
			BackendTraceID: fmt.Sprintf("tr_%03d", i),
			StartedAt:      ts(now.Add(-time.Duration(i+1) * time.Minute)),
			RawUnit:        modelgateway.UnitUSD,
			CostCurrency:   pgtype.Text{String: "USD", Valid: true},
			ActualAmount:   mustNumeric(b, "0.0155"),
			StandardAmount: mustNumeric(b, "0.013"),
			ActualUsd:      mustNumeric(b, "0.0155"),
			EstimateAmount: mustNumeric(b, "0.01"),
			SyncedAt:       ts(now),
		}
	}
	sumRows := []sqlc.SumLLMBackendCostsRow{{
		ProviderID:     providerID,
		ProviderName:   "napi-prod",
		RawUnit:        modelgateway.UnitUSD,
		RecordCount:    500,
		ActualAmount:   mustNumeric(b, "7.75"),
		StandardAmount: mustNumeric(b, "6.50"),
		ActualUsd:      mustNumeric(b, "7.75"),
		EstimateAmount: mustNumeric(b, "5.00"),
	}}
	adminCtx := backendCostAdminCtx(tenantID, userID)

	b.Run("ListBackendCosts/1msRTT", func(b *testing.B) {
		const rtt = time.Millisecond

		b.Run("Before_WithScope_4RTTs", func(b *testing.B) {
			db := &backendCostFakeDB{listRows: listRows, sumRows: sumRows, skipRecording: true}
			st := &backendCostFallbackStore{backendCostBaseStore: backendCostBaseStore{db: db, rttDelay: rtt, skipRecording: true}}
			svc := newBackendCostTestService(st, nil, now)

			b.ResetTimer()
			for range b.N {
				if _, err := svc.ListBackendCosts(adminCtx, &from, &to, "", 50, ""); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "txs/op")
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := &backendCostFakeDB{listRows: listRows, sumRows: sumRows, skipRecording: true}
			st := &backendCostBatchStore{backendCostBaseStore: backendCostBaseStore{db: db, rttDelay: rtt, skipRecording: true}}
			svc := newBackendCostTestService(st, nil, now)

			b.ResetTimer()
			for range b.N {
				if _, err := svc.ListBackendCosts(adminCtx, &from, &to, "", 50, ""); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "txs/op")
		})
	})
}
