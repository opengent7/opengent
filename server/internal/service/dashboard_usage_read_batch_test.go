package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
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

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errDashboardBatchQueued = errors.New("test: sqlc query queued into dashboard usage read batch")

type dashboardCapturedQuery struct {
	sql  string
	args []any
}

type dashboardCaptureDBTX struct {
	queries []dashboardCapturedQuery
}

func (c *dashboardCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, dashboardCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errDashboardBatchQueued
}

func (c *dashboardCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, dashboardCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errDashboardBatchQueued
}

func (c *dashboardCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, dashboardCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return dashboardCaptureRow{}
}

type dashboardCaptureRow struct{}

func (dashboardCaptureRow) Scan(_ ...any) error { return errDashboardBatchQueued }

type dashboardReplayDBTX struct {
	db       *dashboardUsageFakeDB
	captured []dashboardCapturedQuery
	used     int
}

func (r *dashboardReplayDBTX) nextCaptured() (dashboardCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return dashboardCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *dashboardReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *dashboardReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *dashboardReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return dashboardRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type dashboardCountingDBTX struct {
	db     *dashboardUsageFakeDB
	onCall func()
}

func (c *dashboardCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *dashboardCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *dashboardCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type dashboardRow struct {
	val    any
	scalar *string
	err    error
}

func (r dashboardRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if r.scalar != nil {
		if len(dest) != 1 {
			return fmt.Errorf("scalar row dest len=%d, want 1", len(dest))
		}
		ptr, ok := dest[0].(*string)
		if !ok {
			return fmt.Errorf("scalar row dest[0] is %T, want *string", dest[0])
		}
		*ptr = *r.scalar
		return nil
	}
	return scanStructFields(r.val, dest...)
}

type dashboardUsageFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	projectsByID      map[string]sqlc.Project
	getProjectErr     error
	projectRolesByKey map[string]string
	getProjectRoleErr error
	myProjectRoles    []sqlc.ListMyProjectRolesRow
	listMyProjectErr  error

	llmRows          []sqlc.ListLLMUsageRequestsRow
	llmListErr       error
	projectLabels    []sqlc.UsageProjectLabelsRow
	projectLabelErr  error
	memberLabels     []sqlc.UsageMemberLabelsRow
	memberLabelErr   error
	providerLabels   []sqlc.LLMUsageProviderLabelsRow
	providerLabelErr error
	routeGroupLabels []sqlc.LLMUsageRouteGroupLabelsRow
	routeGroupErr    error

	dailyUsageRows []sqlc.DailyUsageRow
	dailyUsageErr  error
	dailyWakeRows  []sqlc.DailyWakeDurationRow
	dailyWakeErr   error

	tenantOpsRows []sqlc.ListTenantOperationsPageRow
	tenantOpsErr  error

	events               []string
	lastLLMParams        *sqlc.ListLLMUsageRequestsParams
	lastProjectLabelIDs  []string
	lastMemberLabelIDs   []string
	lastProviderLabelIDs []string
	lastRouteGroupIDs    []string
	lastDailyUsageParams *sqlc.DailyUsageParams
	lastDailyWakeParams  *sqlc.DailyWakeDurationParams
	lastTenantOpsParams  *sqlc.ListTenantOperationsPageParams

	queries            atomic.Int64
	getProjectCalls    atomic.Int64
	getRoleCalls       atomic.Int64
	listRolesCalls     atomic.Int64
	llmListCalls       atomic.Int64
	projectLabelCalls  atomic.Int64
	memberLabelCalls   atomic.Int64
	providerLabelCalls atomic.Int64
	routeLabelCalls    atomic.Int64
	dailyUsageCalls    atomic.Int64
	dailyWakeCalls     atomic.Int64
	tenantOpsCalls     atomic.Int64
}

func (d *dashboardUsageFakeDB) recordEvent(ev string) {
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.events = append(d.events, ev)
	d.mu.Unlock()
}

func (d *dashboardUsageFakeDB) eventSnapshot() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.events...)
}

func (d *dashboardUsageFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *dashboardUsageFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: ListMyProjectRoles :many"):
		d.listRolesCalls.Add(1)
		d.recordEvent("list_my_project_roles")
		if len(args) != 2 {
			return nil, fmt.Errorf("ListMyProjectRoles args len=%d, want 2", len(args))
		}
		d.mu.Lock()
		err := d.listMyProjectErr
		rows := append([]sqlc.ListMyProjectRolesRow(nil), d.myProjectRoles...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListMyProjectRolesRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListLLMUsageRequests :many"):
		d.llmListCalls.Add(1)
		d.recordEvent("list_llm_usage_requests")
		if len(args) != 17 {
			return nil, fmt.Errorf("ListLLMUsageRequests args len=%d, want 17", len(args))
		}
		d.mu.Lock()
		if !d.skipHistory {
			var projectIDs []string
			if raw, ok := args[5].([]string); ok && raw != nil {
				projectIDs = append([]string(nil), raw...)
			}
			p := sqlc.ListLLMUsageRequestsParams{
				RetriedOnly:      args[0].(pgtype.Bool),
				TenantID:         args[1].(string),
				Since:            args[2].(pgtype.Timestamptz),
				Until:            args[3].(pgtype.Timestamptz),
				ProjectID:        args[4].(pgtype.Text),
				ProjectIds:       projectIDs,
				UserID:           args[6].(pgtype.Text),
				Model:            args[7].(pgtype.Text),
				Status:           args[8].(pgtype.Text),
				ProviderID:       args[9].(pgtype.Text),
				RouteGroupID:     args[10].(pgtype.Text),
				VirtualKeyID:     args[11].(pgtype.Text),
				ErrorClass:       args[12].(pgtype.Text),
				StatusCode:       args[13].(pgtype.Int4),
				BeforeOccurredAt: args[14].(pgtype.Timestamptz),
				BeforeID:         args[15].(pgtype.Text),
				PageLimit:        args[16].(int32),
			}
			d.lastLLMParams = &p
		}
		err := d.llmListErr
		rows := append([]sqlc.ListLLMUsageRequestsRow(nil), d.llmRows...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListLLMUsageRequestsRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: UsageProjectLabels :many"):
		d.projectLabelCalls.Add(1)
		d.recordEvent("usage_project_labels")
		if len(args) != 2 {
			return nil, fmt.Errorf("UsageProjectLabels args len=%d, want 2", len(args))
		}
		reqIDs, _ := args[1].([]string)
		d.mu.Lock()
		if !d.skipHistory {
			d.lastProjectLabelIDs = append([]string(nil), reqIDs...)
		}
		err := d.projectLabelErr
		var filtered []sqlc.UsageProjectLabelsRow
		for _, r := range d.projectLabels {
			if slices.Contains(reqIDs, r.ID) {
				filtered = append(filtered, r)
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.UsageProjectLabelsRow]{rows: filtered, idx: -1}, nil

	case strings.Contains(sql, "name: UsageMemberLabels :many"):
		d.memberLabelCalls.Add(1)
		d.recordEvent("usage_member_labels")
		if len(args) != 2 {
			return nil, fmt.Errorf("UsageMemberLabels args len=%d, want 2", len(args))
		}
		reqIDs, _ := args[1].([]string)
		d.mu.Lock()
		if !d.skipHistory {
			d.lastMemberLabelIDs = append([]string(nil), reqIDs...)
		}
		err := d.memberLabelErr
		var filtered []sqlc.UsageMemberLabelsRow
		for _, r := range d.memberLabels {
			if slices.Contains(reqIDs, r.ID) {
				filtered = append(filtered, r)
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.UsageMemberLabelsRow]{rows: filtered, idx: -1}, nil

	case strings.Contains(sql, "name: LLMUsageProviderLabels :many"):
		d.providerLabelCalls.Add(1)
		d.recordEvent("llm_usage_provider_labels")
		if len(args) != 2 {
			return nil, fmt.Errorf("LLMUsageProviderLabels args len=%d, want 2", len(args))
		}
		reqIDs, _ := args[1].([]string)
		d.mu.Lock()
		if !d.skipHistory {
			d.lastProviderLabelIDs = append([]string(nil), reqIDs...)
		}
		err := d.providerLabelErr
		var filtered []sqlc.LLMUsageProviderLabelsRow
		for _, r := range d.providerLabels {
			if slices.Contains(reqIDs, r.ID) {
				filtered = append(filtered, r)
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.LLMUsageProviderLabelsRow]{rows: filtered, idx: -1}, nil

	case strings.Contains(sql, "name: LLMUsageRouteGroupLabels :many"):
		d.routeLabelCalls.Add(1)
		d.recordEvent("llm_usage_route_group_labels")
		if len(args) != 2 {
			return nil, fmt.Errorf("LLMUsageRouteGroupLabels args len=%d, want 2", len(args))
		}
		reqIDs, _ := args[1].([]string)
		d.mu.Lock()
		if !d.skipHistory {
			d.lastRouteGroupIDs = append([]string(nil), reqIDs...)
		}
		err := d.routeGroupErr
		var filtered []sqlc.LLMUsageRouteGroupLabelsRow
		for _, r := range d.routeGroupLabels {
			if slices.Contains(reqIDs, r.ID) {
				filtered = append(filtered, r)
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.LLMUsageRouteGroupLabelsRow]{rows: filtered, idx: -1}, nil

	case strings.Contains(sql, "name: DailyUsage :many"):
		d.dailyUsageCalls.Add(1)
		d.recordEvent("daily_usage")
		if len(args) != 4 {
			return nil, fmt.Errorf("DailyUsage args len=%d, want 4", len(args))
		}
		d.mu.Lock()
		if !d.skipHistory {
			p := sqlc.DailyUsageParams{
				Tz:        args[0].(string),
				TenantID:  args[1].(string),
				Since:     args[2].(pgtype.Timestamptz),
				ProjectID: args[3].(pgtype.Text),
			}
			d.lastDailyUsageParams = &p
		}
		err := d.dailyUsageErr
		rows := append([]sqlc.DailyUsageRow(nil), d.dailyUsageRows...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.DailyUsageRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: DailyWakeDuration :many"):
		d.dailyWakeCalls.Add(1)
		d.recordEvent("daily_wake_duration")
		if len(args) != 4 {
			return nil, fmt.Errorf("DailyWakeDuration args len=%d, want 4", len(args))
		}
		d.mu.Lock()
		if !d.skipHistory {
			p := sqlc.DailyWakeDurationParams{
				Tz:        args[0].(string),
				TenantID:  args[1].(string),
				Since:     args[2].(pgtype.Timestamptz),
				ProjectID: args[3].(pgtype.Text),
			}
			d.lastDailyWakeParams = &p
		}
		err := d.dailyWakeErr
		rows := append([]sqlc.DailyWakeDurationRow(nil), d.dailyWakeRows...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.DailyWakeDurationRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListTenantOperationsPage :many"):
		d.tenantOpsCalls.Add(1)
		d.recordEvent("list_tenant_operations_page")
		if len(args) != 8 {
			return nil, fmt.Errorf("ListTenantOperationsPage args len=%d, want 8", len(args))
		}
		d.mu.Lock()
		if !d.skipHistory {
			var projectIDs []string
			if raw, ok := args[3].([]string); ok && raw != nil {
				projectIDs = append([]string(nil), raw...)
			}
			p := sqlc.ListTenantOperationsPageParams{
				TenantID:        args[0].(string),
				Status:          args[1].(pgtype.Text),
				ProjectID:       args[2].(pgtype.Text),
				ProjectIds:      projectIDs,
				ActorType:       args[4].(pgtype.Text),
				BeforeCreatedAt: args[5].(pgtype.Timestamptz),
				BeforeID:        args[6].(pgtype.Text),
				PageLimit:       args[7].(int32),
			}
			d.lastTenantOpsParams = &p
		}
		err := d.tenantOpsErr
		rows := append([]sqlc.ListTenantOperationsPageRow(nil), d.tenantOpsRows...)
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListTenantOperationsPageRow]{rows: rows, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *dashboardUsageFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: GetProject :one"):
		d.getProjectCalls.Add(1)
		d.recordEvent("get_project")
		if len(args) != 2 {
			return dashboardRow{err: fmt.Errorf("GetProject args len=%d, want 2", len(args))}
		}
		projectID, _ := args[1].(string)
		d.mu.Lock()
		err := d.getProjectErr
		proj, ok := d.projectsByID[projectID]
		d.mu.Unlock()
		if err != nil {
			return dashboardRow{err: err}
		}
		if !ok {
			return dashboardRow{err: pgx.ErrNoRows}
		}
		return dashboardRow{val: proj}

	case strings.Contains(sql, "name: GetProjectMemberRole :one"):
		d.getRoleCalls.Add(1)
		d.recordEvent("get_project_member_role")
		if len(args) != 3 {
			return dashboardRow{err: fmt.Errorf("GetProjectMemberRole args len=%d, want 3", len(args))}
		}
		projectID, _ := args[1].(string)
		d.mu.Lock()
		err := d.getProjectRoleErr
		role, ok := d.projectRolesByKey[projectID]
		d.mu.Unlock()
		if err != nil {
			return dashboardRow{err: err}
		}
		if !ok {
			return dashboardRow{err: pgx.ErrNoRows}
		}
		return dashboardRow{scalar: &role}

	default:
		return dashboardRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type dashboardBaseStore struct {
	db          *dashboardUsageFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *dashboardBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *dashboardBaseStore) txs() int64 {
	return s.batchCalls.Load() + s.withScopeCalls.Load()
}

func (s *dashboardBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *dashboardBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.addRTT(1)
	err := fn(sqlc.New(&dashboardCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *dashboardBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&dashboardCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *dashboardBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

type dashboardFallbackStore struct {
	dashboardBaseStore
}

type dashboardBatchStore struct {
	dashboardBaseStore
}

func (s *dashboardBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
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

	capDB := &dashboardCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errDashboardBatchQueued) {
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

	s.addRTT(1)

	repDB := &dashboardReplayDBTX{db: s.db, captured: capDB.queries}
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

type dashboardStoreMode struct {
	name  string
	batch bool
	make  func(db *dashboardUsageFakeDB) (Store, *dashboardBaseStore)
}

func dashboardStoreModes() []dashboardStoreMode {
	return []dashboardStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *dashboardUsageFakeDB) (Store, *dashboardBaseStore) {
				st := &dashboardBatchStore{dashboardBaseStore: dashboardBaseStore{db: db}}
				return st, &st.dashboardBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *dashboardUsageFakeDB) (Store, *dashboardBaseStore) {
				st := &dashboardFallbackStore{dashboardBaseStore: dashboardBaseStore{db: db}}
				return st, &st.dashboardBaseStore
			},
		},
	}
}

func dashboardCtx(tenantID, userID, role string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID, IsSuperAdmin: superAdmin})
	return tenant.With(ctx, tenant.Scope{TenantID: tenantID, Role: role, SuperAdmin: superAdmin})
}

func dashboardHasErrCode(err error, code errs.Code) bool {
	return err != nil && errs.From(err).Code == code
}

func sampleLLMUsageRequestRow(eventID string, at time.Time, projectID, userID, providerID, routeGroupID string) sqlc.ListLLMUsageRequestsRow {
	cost := pgtype.Numeric{Int: big.NewInt(150000), Exp: -7, Valid: true}
	return sqlc.ListLLMUsageRequestsRow{
		EventID:         eventID,
		OccurredAt:      pgtype.Timestamptz{Time: at, Valid: true},
		ProjectID:       projectID,
		UserID:          userID,
		RequestedModel:  text("claude-sonnet"),
		ServedModel:     text("claude-sonnet-4-5"),
		InputTokens:     pgtype.Int8{Int64: 1000, Valid: true},
		OutputTokens:    pgtype.Int8{Int64: 250, Valid: true},
		CacheReadTokens: pgtype.Int8{Int64: 500, Valid: true},
		ProviderID:      optText(providerID),
		RouteGroupID:    optText(routeGroupID),
		VirtualKeyID:    text("mvk_1"),
		BytesIn:         512,
		BytesOut:        1024,
		UsageStatus:     "complete",
		Status:          domain.LLMStatusSucceeded,
		ErrorClass:      "none",
		StatusCode:      200,
		ProtocolPath:    "model_gateway",
		ClientProtocol:  text("anthropic"),
		LatencyMs:       1200,
		FirstByteMs:     pgtype.Int8{Int64: 200, Valid: true},
		CostAmount:      cost,
		CostCurrency:    text("USD"),
		CostStatus:      text(domain.LLMCostEstimated),
		AttemptCount:    1,
	}
}

func sampleTenantOpRow(id string, at time.Time, projectID, instID, instName, instState string) sqlc.ListTenantOperationsPageRow {
	return sqlc.ListTenantOperationsPageRow{
		ID:            id,
		TenantID:      "tnt_1",
		ProjectID:     projectID,
		InstanceID:    instID,
		Type:          lifecycle.OpWake,
		Status:        lifecycle.OpStatusSucceeded,
		Phase:         "done",
		ActorType:     "user",
		RequestedBy:   text("usr_admin"),
		CreatedAt:     pgtype.Timestamptz{Time: at, Valid: true},
		StartedAt:     pgtype.Timestamptz{Time: at.Add(time.Second), Valid: true},
		FinishedAt:    pgtype.Timestamptz{Time: at.Add(3 * time.Second), Valid: true},
		UpdatedAt:     pgtype.Timestamptz{Time: at.Add(3 * time.Second), Valid: true},
		InstanceName:  instName,
		InstanceState: instState,
	}
}

func TestDashboardUsageReadBatch_LLMRequests_AdminUnfilteredAndPagination(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	makeDB := func() *dashboardUsageFakeDB {
		return &dashboardUsageFakeDB{
			llmRows: []sqlc.ListLLMUsageRequestsRow{
				sampleLLMUsageRequestRow("lrq_3", now.Add(-1*time.Minute), "prj_1", "usr_1", "mgw_1", "mrg_1"),
				sampleLLMUsageRequestRow("lrq_2", now.Add(-2*time.Minute), "prj_1", "usr_2", "mp_legacy", "mrg_missing"),
				sampleLLMUsageRequestRow("lrq_1", now.Add(-3*time.Minute), "prj_extra", "usr_extra", "mgw_extra", "mrg_extra"),
			},
			projectLabels: []sqlc.UsageProjectLabelsRow{
				{ID: "prj_1", Name: "Core Platform"},
				{ID: "prj_extra", Name: "Should Not Be Queried"},
			},
			memberLabels: []sqlc.UsageMemberLabelsRow{
				{ID: "usr_1", Name: "Alice", Email: "alice@example.com"},
				{ID: "usr_2", Name: "", Email: "bob@example.com"},
			},
			providerLabels: []sqlc.LLMUsageProviderLabelsRow{
				{ID: "mgw_1", Name: "Anthropic Gateway"},
				{ID: "mp_legacy", Name: "Legacy Direct Provider"},
			},
			routeGroupLabels: []sqlc.LLMUsageRouteGroupLabelsRow{
				{ID: "mrg_1", Name: "Primary Claude", ModelSlug: "claude-sonnet"},
			},
		}
	}

	var results [2]*LLMUsageRequests
	for idx, mode := range dashboardStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := makeDB()
			st, base := mode.make(db)
			svc := NewLLMUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

			got, err := svc.ListRequests(ctx, LLMUsageRequestsInput{PageSize: 2}, now)
			if err != nil {
				t.Fatalf("ListRequests: %v", err)
			}
			results[idx] = got

			if len(got.Items) != 2 {
				t.Fatalf("len(Items) = %d, want 2", len(got.Items))
			}
			if got.NextPageToken == "" {
				t.Fatalf("expected non-empty NextPageToken for 3 rows with PageSize=2")
			}

			if got.Items[0].ProjectLabel != "Core Platform" {
				t.Fatalf("item[0].ProjectLabel = %q, want Core Platform", got.Items[0].ProjectLabel)
			}
			if got.Items[0].MemberLabel != "Alice <alice@example.com>" {
				t.Fatalf("item[0].MemberLabel = %q", got.Items[0].MemberLabel)
			}
			if got.Items[0].ProviderLabel != "Anthropic Gateway" {
				t.Fatalf("item[0].ProviderLabel = %q", got.Items[0].ProviderLabel)
			}
			if got.Items[0].RouteGroupLabel != "Primary Claude (claude-sonnet)" {
				t.Fatalf("item[0].RouteGroupLabel = %q", got.Items[0].RouteGroupLabel)
			}
			if got.Items[1].MemberLabel != "bob@example.com" {
				t.Fatalf("item[1].MemberLabel = %q, want bob@example.com", got.Items[1].MemberLabel)
			}
			if got.Items[1].ProviderLabel != "Legacy Direct Provider" {
				t.Fatalf("item[1].ProviderLabel = %q, want Legacy Direct Provider", got.Items[1].ProviderLabel)
			}
			if got.Items[1].RouteGroupLabel != "mrg_missing" {
				t.Fatalf("item[1].RouteGroupLabel = %q, want fallback mrg_missing", got.Items[1].RouteGroupLabel)
			}

			if !reflect.DeepEqual(db.lastProjectLabelIDs, []string{"prj_1"}) {
				t.Fatalf("project label IDs = %v, want [prj_1]", db.lastProjectLabelIDs)
			}
			if !reflect.DeepEqual(db.lastMemberLabelIDs, []string{"usr_1", "usr_2"}) {
				t.Fatalf("member label IDs = %v, want [usr_1 usr_2]", db.lastMemberLabelIDs)
			}
			if !reflect.DeepEqual(db.lastProviderLabelIDs, []string{"mgw_1", "mp_legacy"}) {
				t.Fatalf("provider label IDs = %v, want [mgw_1 mp_legacy]", db.lastProviderLabelIDs)
			}
			if !reflect.DeepEqual(db.lastRouteGroupIDs, []string{"mrg_1", "mrg_missing"}) {
				t.Fatalf("route group label IDs = %v, want [mrg_1 mrg_missing]", db.lastRouteGroupIDs)
			}

			if db.queries.Load() != 5 {
				t.Fatalf("queries = %d, want 5", db.queries.Load())
			}
			wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true}
			if mode.batch {
				if base.rtts.Load() != 2 {
					t.Fatalf("rtts = %d, want 2 (Stage 1 = 1 RTT + Stage 2 = 1 RTT)", base.rtts.Load())
				}
				if base.batchCalls.Load() != 2 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("batchCalls=%d withScopeCalls=%d, want 2 and 0", base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if !reflect.DeepEqual(base.batchStepCounts, []int{1, 4}) {
					t.Fatalf("batchStepCounts = %v, want [1 4]", base.batchStepCounts)
				}
				if !reflect.DeepEqual(base.batchScopes, []store.Scope{wantScope, wantScope}) {
					t.Fatalf("batchScopes = %+v, want 2x %+v", base.batchScopes, wantScope)
				}
			} else {
				if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 2 {
					t.Fatalf("fallback batchCalls=%d withScopeCalls=%d, want 0 and 2", base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if !reflect.DeepEqual(base.withScopeScopes, []store.Scope{wantScope, wantScope}) {
					t.Fatalf("fallback scopes = %+v, want 2x %+v", base.withScopeScopes, wantScope)
				}
			}
		})
	}
	if !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("batch vs fallback parity mismatch:\nbatch:    %+v\nfallback: %+v", results[0], results[1])
	}
}

func TestDashboardUsageReadBatch_LLMRequests_EmptyPageSkipsStage2(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, mode := range dashboardStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &dashboardUsageFakeDB{}
			st, base := mode.make(db)
			svc := NewLLMUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

			got, err := svc.ListRequests(ctx, LLMUsageRequestsInput{}, now)
			if err != nil {
				t.Fatalf("ListRequests: %v", err)
			}
			if got.Items == nil || len(got.Items) != 0 {
				t.Fatalf("Items = %#v, want empty non-nil slice", got.Items)
			}
			if db.projectLabelCalls.Load() != 0 || db.memberLabelCalls.Load() != 0 ||
				db.providerLabelCalls.Load() != 0 || db.routeLabelCalls.Load() != 0 {
				t.Fatalf("expected 0 Stage 2 label queries on empty page")
			}
			if db.queries.Load() != 1 {
				t.Fatalf("queries = %d, want 1", db.queries.Load())
			}
			if mode.batch {
				if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("empty page batch metrics: rtts=%d batch=%d withScope=%d, want 1/1/0",
						base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
				}
			} else if base.rtts.Load() != 3 || base.withScopeCalls.Load() != 1 {
				t.Fatalf("empty page fallback metrics: rtts=%d withScope=%d, want 3/1",
					base.rtts.Load(), base.withScopeCalls.Load())
			}
		})
	}
}

func TestDashboardUsageReadBatch_LLMRequests_PartialIDsSkipEmptyLabelQueries(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	var results [2]*LLMUsageRequests
	for idx, mode := range dashboardStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &dashboardUsageFakeDB{
				llmRows: []sqlc.ListLLMUsageRequestsRow{
					sampleLLMUsageRequestRow("lrq_1", now, "prj_1", "usr_1", "", ""),
				},
				projectLabels: []sqlc.UsageProjectLabelsRow{{ID: "prj_1", Name: "Alpha"}},
				memberLabels:  []sqlc.UsageMemberLabelsRow{{ID: "usr_1", Name: "Alice", Email: "alice@example.com"}},
			}
			st, base := mode.make(db)
			svc := NewLLMUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

			got, err := svc.ListRequests(ctx, LLMUsageRequestsInput{}, now)
			if err != nil {
				t.Fatalf("ListRequests: %v", err)
			}
			results[idx] = got
			if db.projectLabelCalls.Load() != 1 || db.memberLabelCalls.Load() != 1 {
				t.Fatalf("expected project+member label calls=1/1, got %d/%d",
					db.projectLabelCalls.Load(), db.memberLabelCalls.Load())
			}
			if db.providerLabelCalls.Load() != 0 || db.routeLabelCalls.Load() != 0 {
				t.Fatalf("expected 0 provider/route_group calls when IDs empty, got %d/%d",
					db.providerLabelCalls.Load(), db.routeLabelCalls.Load())
			}
			if got.Items[0].ProviderLabel != "" || got.Items[0].RouteGroupLabel != "" {
				t.Fatalf("unexpected non-empty optional labels: provider=%q routeGroup=%q",
					got.Items[0].ProviderLabel, got.Items[0].RouteGroupLabel)
			}
			if mode.batch && !reflect.DeepEqual(base.batchStepCounts, []int{1, 2}) {
				t.Fatalf("batchStepCounts = %v, want [1 2]", base.batchStepCounts)
			}
		})
	}
	if !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("batch vs fallback mismatch: %+v vs %+v", results[0], results[1])
	}
}

func TestDashboardUsageReadBatch_LLMRequests_MyRequestsUnfilteredAndAuth(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, mode := range dashboardStoreModes() {
		t.Run(mode.name+"/MemberUnfiltered", func(t *testing.T) {
			db := &dashboardUsageFakeDB{
				llmRows: []sqlc.ListLLMUsageRequestsRow{
					sampleLLMUsageRequestRow("lrq_me", now, "prj_1", "usr_member", "mgw_1", "mrg_1"),
				},
				projectLabels:    []sqlc.UsageProjectLabelsRow{{ID: "prj_1", Name: "Alpha"}},
				memberLabels:     []sqlc.UsageMemberLabelsRow{{ID: "usr_member", Name: "Member", Email: "m@example.com"}},
				providerLabels:   []sqlc.LLMUsageProviderLabelsRow{{ID: "mgw_1", Name: "GW"}},
				routeGroupLabels: []sqlc.LLMUsageRouteGroupLabelsRow{{ID: "mrg_1", Name: "RG", ModelSlug: "m1"}},
			}
			st, base := mode.make(db)
			svc := NewLLMUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_member", authz.Member, false)

			got, err := svc.MyRequests(ctx, LLMUsageRequestsInput{UserID: "usr_other"}, now)
			if err != nil {
				t.Fatalf("MyRequests: %v", err)
			}
			if len(got.Items) != 1 || got.Items[0].RequestID != "lrq_me" {
				t.Fatalf("unexpected items: %+v", got.Items)
			}
			if db.lastLLMParams == nil || db.lastLLMParams.UserID.String != "usr_member" || !db.lastLLMParams.UserID.Valid {
				t.Fatalf("MyRequests must force UserID=usr_member, got %+v", db.lastLLMParams)
			}
			if db.lastLLMParams.ProjectIds != nil {
				t.Fatalf("MyRequests unfiltered ProjectIds = %v, want nil", db.lastLLMParams.ProjectIds)
			}
			if mode.batch {
				if base.rtts.Load() != 2 || base.batchCalls.Load() != 2 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("MyRequests batch metrics: rtts=%d batch=%d withScope=%d, want 2/2/0",
						base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
				}
			}
		})

		t.Run(mode.name+"/NoTenantRoleRejectedBeforeDB", func(t *testing.T) {
			db := &dashboardUsageFakeDB{}
			st, base := mode.make(db)
			svc := NewLLMUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_stranger", "", false)

			_, err := svc.MyRequests(ctx, LLMUsageRequestsInput{}, now)
			if !dashboardHasErrCode(err, errs.CodeNotFound) {
				t.Fatalf("err = %v, want CodeNotFound", err)
			}
			if db.queries.Load() != 0 || base.rtts.Load() != 0 {
				t.Fatalf("expected 0 DB calls on unauthorized MyRequests, got queries=%d rtts=%d", db.queries.Load(), base.rtts.Load())
			}
		})

		t.Run(mode.name+"/MyRequestsWithProjectIDVisibleAndNotFound", func(t *testing.T) {
			db := &dashboardUsageFakeDB{
				projectsByID:      map[string]sqlc.Project{"prj_1": {ID: "prj_1", TenantID: "tnt_1"}},
				projectRolesByKey: map[string]string{"prj_1": authz.ProjectMember},
				llmRows: []sqlc.ListLLMUsageRequestsRow{
					sampleLLMUsageRequestRow("lrq_me_p", now, "prj_1", "usr_member", "", ""),
				},
				projectLabels: []sqlc.UsageProjectLabelsRow{{ID: "prj_1", Name: "Alpha"}},
				memberLabels:  []sqlc.UsageMemberLabelsRow{{ID: "usr_member", Name: "Member", Email: "m@example.com"}},
			}
			st, base := mode.make(db)
			svc := NewLLMUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_member", authz.Member, false)

			got, err := svc.MyRequests(ctx, LLMUsageRequestsInput{ProjectID: "prj_1"}, now)
			if err != nil {
				t.Fatalf("MyRequests filtered: %v", err)
			}
			if len(got.Items) != 1 {
				t.Fatalf("len(Items) = %d, want 1", len(got.Items))
			}
			if mode.batch && (base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 1) {
				t.Fatalf("expected 1 WithScope + 1 batch, got %d / %d", base.withScopeCalls.Load(), base.batchCalls.Load())
			}

			dbMissing := &dashboardUsageFakeDB{projectsByID: map[string]sqlc.Project{}}
			stMissing, baseMissing := mode.make(dbMissing)
			svcMissing := NewLLMUsageService(stMissing, discard)
			_, err = svcMissing.MyRequests(ctx, LLMUsageRequestsInput{ProjectID: "prj_missing"}, now)
			if !dashboardHasErrCode(err, errs.CodeNotFound) {
				t.Fatalf("err = %v, want CodeNotFound", err)
			}
			if dbMissing.llmListCalls.Load() != 0 || baseMissing.batchCalls.Load() != 0 {
				t.Fatalf("missing project must skip data/label queries: llm=%d batch=%d",
					dbMissing.llmListCalls.Load(), baseMissing.batchCalls.Load())
			}
		})
	}
}

func TestDashboardUsageReadBatch_LLMRequests_NonAdminAndProjectFilterAuth(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, mode := range dashboardStoreModes() {
		t.Run(mode.name+"/ProjectAdminAllowed", func(t *testing.T) {
			db := &dashboardUsageFakeDB{
				myProjectRoles: []sqlc.ListMyProjectRolesRow{
					{ProjectID: "prj_admin", Role: authz.ProjectAdmin},
					{ProjectID: "prj_member", Role: authz.ProjectMember},
				},
				llmRows: []sqlc.ListLLMUsageRequestsRow{
					sampleLLMUsageRequestRow("lrq_pa", now, "prj_admin", "usr_1", "mgw_1", ""),
				},
				projectLabels:  []sqlc.UsageProjectLabelsRow{{ID: "prj_admin", Name: "Admin Proj"}},
				memberLabels:   []sqlc.UsageMemberLabelsRow{{ID: "usr_1", Name: "Alice", Email: "a@example.com"}},
				providerLabels: []sqlc.LLMUsageProviderLabelsRow{{ID: "mgw_1", Name: "GW"}},
			}
			st, base := mode.make(db)
			svc := NewLLMUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_pa", authz.Member, false)

			got, err := svc.ListRequests(ctx, LLMUsageRequestsInput{}, now)
			if err != nil {
				t.Fatalf("ListRequests: %v", err)
			}
			if len(got.Items) != 1 || got.Items[0].ProjectLabel != "Admin Proj" {
				t.Fatalf("unexpected items: %+v", got.Items)
			}
			if db.lastLLMParams == nil || !reflect.DeepEqual(db.lastLLMParams.ProjectIds, []string{"prj_admin"}) {
				t.Fatalf("ProjectIds = %v, want [prj_admin]", db.lastLLMParams.ProjectIds)
			}
			if base.withScopeCalls.Load() < 1 || !base.withScopeScopes[0].ReadOnly {
				t.Fatalf("Stage 1 must run in ReadOnly WithScope, scopes=%+v", base.withScopeScopes)
			}
			if mode.batch && (base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 1) {
				t.Fatalf("expected 1 WithScope (Stage 1) + 1 batch (Stage 2), got %d / %d",
					base.withScopeCalls.Load(), base.batchCalls.Load())
			}
		})

		t.Run(mode.name+"/NonAdminNoAllowedProjectsDeniedZeroDataQueries", func(t *testing.T) {
			db := &dashboardUsageFakeDB{
				myProjectRoles: []sqlc.ListMyProjectRolesRow{
					{ProjectID: "prj_member", Role: authz.ProjectMember},
				},
			}
			st, base := mode.make(db)
			svc := NewLLMUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_member", authz.Member, false)

			_, err := svc.ListRequests(ctx, LLMUsageRequestsInput{}, now)
			if !dashboardHasErrCode(err, errs.CodePermissionDenied) {
				t.Fatalf("err = %v, want CodePermissionDenied", err)
			}
			if db.llmListCalls.Load() != 0 || base.batchCalls.Load() != 0 {
				t.Fatalf("unauthorized caller must issue 0 ListLLMUsageRequests and 0 Stage 2 batches, got %d / %d",
					db.llmListCalls.Load(), base.batchCalls.Load())
			}
		})

		t.Run(mode.name+"/NonAdminProjectFilterNotAllowedDeniedZeroDataQueries", func(t *testing.T) {
			db := &dashboardUsageFakeDB{
				myProjectRoles: []sqlc.ListMyProjectRolesRow{
					{ProjectID: "prj_admin", Role: authz.ProjectAdmin},
					{ProjectID: "prj_member", Role: authz.ProjectMember},
				},
				projectsByID:      map[string]sqlc.Project{"prj_member": {ID: "prj_member", TenantID: "tnt_1"}},
				projectRolesByKey: map[string]string{"prj_member": authz.ProjectMember},
			}
			st, base := mode.make(db)
			svc := NewLLMUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_pa", authz.Member, false)

			_, err := svc.ListRequests(ctx, LLMUsageRequestsInput{ProjectID: "prj_member"}, now)
			if !dashboardHasErrCode(err, errs.CodePermissionDenied) {
				t.Fatalf("err = %v, want CodePermissionDenied", err)
			}
			if db.llmListCalls.Load() != 0 || base.batchCalls.Load() != 0 {
				t.Fatalf("disallowed project must skip data/label queries: llm=%d batch=%d",
					db.llmListCalls.Load(), base.batchCalls.Load())
			}
		})

		t.Run(mode.name+"/NonAdminProjectFilterNotFoundPrecedence", func(t *testing.T) {
			db := &dashboardUsageFakeDB{
				myProjectRoles: []sqlc.ListMyProjectRolesRow{
					{ProjectID: "prj_admin", Role: authz.ProjectAdmin},
				},
				projectsByID: map[string]sqlc.Project{},
			}
			st, base := mode.make(db)
			svc := NewLLMUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_pa", authz.Member, false)

			_, err := svc.ListRequests(ctx, LLMUsageRequestsInput{ProjectID: "prj_missing"}, now)
			if !dashboardHasErrCode(err, errs.CodeNotFound) {
				t.Fatalf("err = %v, want CodeNotFound", err)
			}
			if db.llmListCalls.Load() != 0 || base.batchCalls.Load() != 0 {
				t.Fatalf("missing project must issue 0 data/label queries, got llm=%d batch=%d",
					db.llmListCalls.Load(), base.batchCalls.Load())
			}
		})

		t.Run(mode.name+"/Stage2LabelErrorWrapped", func(t *testing.T) {
			wantErr := errors.New("provider label timeout")
			db := &dashboardUsageFakeDB{
				llmRows: []sqlc.ListLLMUsageRequestsRow{
					sampleLLMUsageRequestRow("lrq_1", now, "prj_1", "usr_1", "mgw_1", "mrg_1"),
				},
				providerLabelErr: wantErr,
			}
			st, _ := mode.make(db)
			svc := NewLLMUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

			_, err := svc.ListRequests(ctx, LLMUsageRequestsInput{}, now)
			if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "list llm usage requests:") {
				t.Fatalf("err = %v, want wrapped %v", err, wantErr)
			}
		})
	}
}

func TestDashboardUsageReadBatch_UsageDaily_Unfiltered(t *testing.T) {
	now := time.Date(2026, 10, 23, 15, 0, 0, 0, time.UTC)
	day1 := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	makeDB := func() *dashboardUsageFakeDB {
		return &dashboardUsageFakeDB{
			dailyUsageRows: []sqlc.DailyUsageRow{
				{Day: pgtype.Date{Time: day1, Valid: true}, Metric: "instance_running_seconds", Total: 3600},
				{Day: pgtype.Date{Time: day1, Valid: true}, Metric: "vcpu_seconds", Total: 7200},
				{Day: pgtype.Date{Time: day2, Valid: true}, Metric: "memory_gib_seconds", Total: 14400},
				{Day: pgtype.Date{Time: day2, Valid: true}, Metric: "storage_gib_hours", Total: 12.5},
				{Day: pgtype.Date{Time: day2, Valid: true}, Metric: "wake_count", Total: 4},
			},
			dailyWakeRows: []sqlc.DailyWakeDurationRow{
				{Day: pgtype.Date{Time: day2, Valid: true}, DurationMs: 8500, SampleCount: 4, FailedCount: 1},
			},
		}
	}

	var results [2][]DailyUsage
	for idx, mode := range dashboardStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := makeDB()
			st, base := mode.make(db)
			svc := NewUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

			got, err := svc.Daily(ctx, 2, "UTC", "", now)
			if err != nil {
				t.Fatalf("Daily: %v", err)
			}
			results[idx] = got

			if len(got) != 2 {
				t.Fatalf("len(got) = %d, want 2", len(got))
			}
			if got[0].InstanceRunningSeconds != 3600 || got[0].VCPUSeconds != 7200 {
				t.Fatalf("day[0] = %+v", got[0])
			}
			if got[1].MemoryGiBSeconds != 14400 || got[1].StorageGiBHours != 12.5 || got[1].WakeCount != 4 ||
				got[1].WakeDurationMS != 8500 || got[1].WakeDurationCount != 4 || got[1].WakeFailedCount != 1 {
				t.Fatalf("day[1] = %+v", got[1])
			}
			if db.getProjectCalls.Load() != 0 || db.getRoleCalls.Load() != 0 {
				t.Fatalf("unfiltered Daily must not run project visibility queries")
			}
			if db.queries.Load() != 2 {
				t.Fatalf("queries = %d, want 2", db.queries.Load())
			}

			wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true, RepeatableRead: true}
			if mode.batch {
				if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("batch metrics: rtts=%d batch=%d withScope=%d, want 1/1/0",
						base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if !reflect.DeepEqual(base.batchStepCounts, []int{2}) {
					t.Fatalf("batchStepCounts = %v, want [2]", base.batchStepCounts)
				}
				if !reflect.DeepEqual(base.batchScopes, []store.Scope{wantScope}) {
					t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
				}
			} else {
				if base.rtts.Load() != 4 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 1 {
					t.Fatalf("fallback metrics: rtts=%d batch=%d withScope=%d, want 4/0/1",
						base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if !reflect.DeepEqual(base.withScopeScopes, []store.Scope{wantScope}) {
					t.Fatalf("fallback scopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
				}
			}
		})
	}
	if !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("batch vs fallback parity mismatch: %+v vs %+v", results[0], results[1])
	}
}

func TestDashboardUsageReadBatch_UsageDaily_FilteredAndErrors(t *testing.T) {
	now := time.Date(2026, 10, 23, 15, 0, 0, 0, time.UTC)
	day := time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, mode := range dashboardStoreModes() {
		t.Run(mode.name+"/FilteredVisible", func(t *testing.T) {
			db := &dashboardUsageFakeDB{
				projectsByID:      map[string]sqlc.Project{"prj_1": {ID: "prj_1", TenantID: "tnt_1"}},
				projectRolesByKey: map[string]string{},
				dailyUsageRows: []sqlc.DailyUsageRow{
					{Day: pgtype.Date{Time: day, Valid: true}, Metric: "wake_count", Total: 7},
				},
				dailyWakeRows: []sqlc.DailyWakeDurationRow{
					{Day: pgtype.Date{Time: day, Valid: true}, DurationMs: 3200, SampleCount: 7, FailedCount: 0},
				},
			}
			st, base := mode.make(db)
			svc := NewUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

			got, err := svc.Daily(ctx, 1, "UTC", "prj_1", now)
			if err != nil {
				t.Fatalf("Daily filtered: %v", err)
			}
			if len(got) != 1 || got[0].WakeCount != 7 || got[0].WakeDurationMS != 3200 {
				t.Fatalf("got = %+v", got)
			}
			wantEvents := []string{"get_project", "get_project_member_role", "daily_usage", "daily_wake_duration"}
			if !reflect.DeepEqual(db.eventSnapshot(), wantEvents) {
				t.Fatalf("events = %v, want %v", db.eventSnapshot(), wantEvents)
			}
			if db.lastDailyUsageParams == nil || db.lastDailyUsageParams.ProjectID.String != "prj_1" ||
				db.lastDailyWakeParams == nil || db.lastDailyWakeParams.ProjectID.String != "prj_1" {
				t.Fatalf("ProjectID filter not forwarded to usage queries: %+v / %+v",
					db.lastDailyUsageParams, db.lastDailyWakeParams)
			}
			wantVisScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true}
			wantBatchScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true, RepeatableRead: true}
			if mode.batch {
				if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 1 {
					t.Fatalf("filtered calls: withScope=%d batch=%d, want 1/1", base.withScopeCalls.Load(), base.batchCalls.Load())
				}
				if !reflect.DeepEqual(base.withScopeScopes, []store.Scope{wantVisScope}) {
					t.Fatalf("visibility scope = %+v, want [%+v]", base.withScopeScopes, wantVisScope)
				}
				if !reflect.DeepEqual(base.batchScopes, []store.Scope{wantBatchScope}) {
					t.Fatalf("batch scope = %+v, want [%+v]", base.batchScopes, wantBatchScope)
				}
			}
		})

		t.Run(mode.name+"/FilteredNotFoundZeroUsageQueries", func(t *testing.T) {
			db := &dashboardUsageFakeDB{
				projectsByID: map[string]sqlc.Project{},
			}
			st, base := mode.make(db)
			svc := NewUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

			_, err := svc.Daily(ctx, 7, "UTC", "prj_missing", now)
			if !dashboardHasErrCode(err, errs.CodeNotFound) || !strings.Contains(err.Error(), "daily usage in tnt_1:") {
				t.Fatalf("err = %v, want wrapped CodeNotFound", err)
			}
			if db.getRoleCalls.Load() != 0 || db.dailyUsageCalls.Load() != 0 || db.dailyWakeCalls.Load() != 0 || base.batchCalls.Load() != 0 {
				t.Fatalf("missing project must skip role and usage queries: role=%d usage=%d wake=%d batch=%d",
					db.getRoleCalls.Load(), db.dailyUsageCalls.Load(), db.dailyWakeCalls.Load(), base.batchCalls.Load())
			}
		})

		t.Run(mode.name+"/FilteredRoleQueryErrorZeroUsageQueries", func(t *testing.T) {
			roleErr := errors.New("role lookup failed")
			db := &dashboardUsageFakeDB{
				projectsByID:      map[string]sqlc.Project{"prj_1": {ID: "prj_1", TenantID: "tnt_1"}},
				getProjectRoleErr: roleErr,
			}
			st, base := mode.make(db)
			svc := NewUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

			_, err := svc.Daily(ctx, 7, "UTC", "prj_1", now)
			if !errors.Is(err, roleErr) || !strings.Contains(err.Error(), "daily usage in tnt_1:") {
				t.Fatalf("err = %v, want wrapped %v", err, roleErr)
			}
			if db.dailyUsageCalls.Load() != 0 || db.dailyWakeCalls.Load() != 0 || base.batchCalls.Load() != 0 {
				t.Fatalf("role query error must skip usage batch: usage=%d wake=%d batch=%d",
					db.dailyUsageCalls.Load(), db.dailyWakeCalls.Load(), base.batchCalls.Load())
			}
		})

		t.Run(mode.name+"/AuthCheckBeforeDB", func(t *testing.T) {
			db := &dashboardUsageFakeDB{}
			st, base := mode.make(db)
			svc := NewUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_member", authz.Member, false)

			_, err := svc.Daily(ctx, 7, "UTC", "prj_1", now)
			if !dashboardHasErrCode(err, errs.CodePermissionDenied) {
				t.Fatalf("err = %v, want CodePermissionDenied", err)
			}
			if db.queries.Load() != 0 || base.rtts.Load() != 0 {
				t.Fatalf("unauthorized Daily must not touch DB: queries=%d rtts=%d", db.queries.Load(), base.rtts.Load())
			}
		})

		t.Run(mode.name+"/BatchQueryErrorWrapped", func(t *testing.T) {
			wakeErr := errors.New("wake query failed")
			db := &dashboardUsageFakeDB{dailyWakeErr: wakeErr}
			st, _ := mode.make(db)
			svc := NewUsageService(st, discard)
			ctx := dashboardCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

			_, err := svc.Daily(ctx, 7, "UTC", "", now)
			if !errors.Is(err, wakeErr) || !strings.Contains(err.Error(), "daily usage in tnt_1:") {
				t.Fatalf("err = %v, want wrapped %v", err, wakeErr)
			}
		})
	}
}

func TestDashboardUsageReadBatch_TenantOperations_AdminUnfiltered(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)

	makeDB := func() *dashboardUsageFakeDB {
		return &dashboardUsageFakeDB{
			tenantOpsRows: []sqlc.ListTenantOperationsPageRow{
				sampleTenantOpRow("op_3", now.Add(-1*time.Minute), "prj_1", "ins_1", "dev-1", string(domain.StateRunning)),
				sampleTenantOpRow("op_2", now.Add(-2*time.Minute), "prj_2", "ins_2", "dev-2", string(domain.StatePurged)),
				sampleTenantOpRow("op_1", now.Add(-3*time.Minute), "prj_2", "ins_3", "dev-3", string(domain.StateStopped)),
			},
		}
	}

	var results [2]*OperationPage
	for idx, mode := range dashboardStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := makeDB()
			st, base := mode.make(db)
			svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})
			ctx := dashboardCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

			got, err := svc.ListTenantOperations(ctx, OperationFilter{Status: lifecycle.OpStatusSucceeded, ActorType: "user"}, 2, "")
			if err != nil {
				t.Fatalf("ListTenantOperations: %v", err)
			}
			results[idx] = got

			if len(got.Items) != 2 || got.NextPageToken == "" {
				t.Fatalf("got items=%d next=%q, want 2 and non-empty", len(got.Items), got.NextPageToken)
			}
			if got.Items[0].InstanceName != "dev-1" || got.Items[0].InstancePurged {
				t.Fatalf("item[0] = %+v", got.Items[0])
			}
			if got.Items[1].InstanceName != "dev-2" || !got.Items[1].InstancePurged {
				t.Fatalf("item[1] = %+v", got.Items[1])
			}
			if db.lastTenantOpsParams == nil || db.lastTenantOpsParams.ProjectIds != nil || db.lastTenantOpsParams.ProjectID.Valid {
				t.Fatalf("admin unfiltered params = %+v, want nil ProjectIds and invalid ProjectID", db.lastTenantOpsParams)
			}
			if db.queries.Load() != 1 {
				t.Fatalf("queries = %d, want 1", db.queries.Load())
			}

			wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true}
			if mode.batch {
				if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("batch metrics: rtts=%d batch=%d withScope=%d, want 1/1/0",
						base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if !reflect.DeepEqual(base.batchStepCounts, []int{1}) {
					t.Fatalf("batchStepCounts = %v, want [1]", base.batchStepCounts)
				}
				if !reflect.DeepEqual(base.batchScopes, []store.Scope{wantScope}) {
					t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
				}
			} else {
				if base.rtts.Load() != 3 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 1 {
					t.Fatalf("fallback metrics: rtts=%d batch=%d withScope=%d, want 3/0/1",
						base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if !reflect.DeepEqual(base.withScopeScopes, []store.Scope{wantScope}) {
					t.Fatalf("fallback scopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
				}
			}
		})
	}
	if !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("batch vs fallback parity mismatch: %+v vs %+v", results[0], results[1])
	}
}

func TestDashboardUsageReadBatch_TenantOperations_FilteredAndProjectAdminAuth(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)

	for _, mode := range dashboardStoreModes() {
		t.Run(mode.name+"/AdminWithProjectIDNotFoundPrecedence", func(t *testing.T) {
			db := &dashboardUsageFakeDB{
				projectsByID: map[string]sqlc.Project{},
			}
			st, base := mode.make(db)
			svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})
			ctx := dashboardCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

			_, err := svc.ListTenantOperations(ctx, OperationFilter{ProjectID: "prj_missing"}, 10, "")
			if !dashboardHasErrCode(err, errs.CodeNotFound) {
				t.Fatalf("err = %v, want CodeNotFound", err)
			}
			if db.getRoleCalls.Load() != 0 || db.tenantOpsCalls.Load() != 0 || base.batchCalls.Load() != 0 {
				t.Fatalf("missing project must skip role and ops queries: role=%d ops=%d batch=%d",
					db.getRoleCalls.Load(), db.tenantOpsCalls.Load(), base.batchCalls.Load())
			}
			if len(base.withScopeScopes) != 1 || !base.withScopeScopes[0].ReadOnly {
				t.Fatalf("expected ReadOnly WithScope, got %+v", base.withScopeScopes)
			}
		})

		t.Run(mode.name+"/ProjectAdminWithoutProjectIDNeverSendsNilProjectIDs", func(t *testing.T) {
			db := &dashboardUsageFakeDB{
				myProjectRoles: []sqlc.ListMyProjectRolesRow{
					{ProjectID: "prj_pa", Role: authz.ProjectAdmin},
					{ProjectID: "prj_pm", Role: authz.ProjectMember},
				},
				tenantOpsRows: []sqlc.ListTenantOperationsPageRow{
					sampleTenantOpRow("op_pa", now, "prj_pa", "ins_1", "dev-pa", string(domain.StateRunning)),
				},
			}
			st, base := mode.make(db)
			svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})
			ctx := dashboardCtx("tnt_1", "usr_pa", authz.Member, false)

			got, err := svc.ListTenantOperations(ctx, OperationFilter{}, 10, "")
			if err != nil {
				t.Fatalf("ListTenantOperations: %v", err)
			}
			if len(got.Items) != 1 || got.Items[0].ID != "op_pa" {
				t.Fatalf("got = %+v", got)
			}
			if db.lastTenantOpsParams == nil || db.lastTenantOpsParams.ProjectIds == nil ||
				!reflect.DeepEqual(db.lastTenantOpsParams.ProjectIds, []string{"prj_pa"}) {
				t.Fatalf("project-admin must pass non-nil ProjectIds=[prj_pa], got %#v", db.lastTenantOpsParams)
			}
			if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 1 || !base.withScopeScopes[0].ReadOnly {
				t.Fatalf("project-admin must run inside single ReadOnly WithScope: batch=%d withScope=%d scopes=%+v",
					base.batchCalls.Load(), base.withScopeCalls.Load(), base.withScopeScopes)
			}
		})

		t.Run(mode.name+"/ProjectAdminWithNonManagedProjectDeniedBeforeOpsQuery", func(t *testing.T) {
			db := &dashboardUsageFakeDB{
				myProjectRoles: []sqlc.ListMyProjectRolesRow{
					{ProjectID: "prj_pa", Role: authz.ProjectAdmin},
					{ProjectID: "prj_pm", Role: authz.ProjectMember},
				},
				projectsByID:      map[string]sqlc.Project{"prj_pm": {ID: "prj_pm", TenantID: "tnt_1"}},
				projectRolesByKey: map[string]string{"prj_pm": authz.ProjectMember},
			}
			st, base := mode.make(db)
			svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})
			ctx := dashboardCtx("tnt_1", "usr_pa", authz.Member, false)

			_, err := svc.ListTenantOperations(ctx, OperationFilter{ProjectID: "prj_pm"}, 10, "")
			if !dashboardHasErrCode(err, errs.CodePermissionDenied) || !strings.Contains(err.Error(), "project admin role required") {
				t.Fatalf("err = %v, want project admin role required", err)
			}
			if db.tenantOpsCalls.Load() != 0 || base.batchCalls.Load() != 0 {
				t.Fatalf("denied project filter must skip ListTenantOperationsPage: ops=%d batch=%d",
					db.tenantOpsCalls.Load(), base.batchCalls.Load())
			}
		})

		t.Run(mode.name+"/ProjectAdminWithManagedProjectAllowed", func(t *testing.T) {
			db := &dashboardUsageFakeDB{
				myProjectRoles: []sqlc.ListMyProjectRolesRow{
					{ProjectID: "prj_pa", Role: authz.ProjectAdmin},
				},
				projectsByID:      map[string]sqlc.Project{"prj_pa": {ID: "prj_pa", TenantID: "tnt_1"}},
				projectRolesByKey: map[string]string{"prj_pa": authz.ProjectAdmin},
				tenantOpsRows: []sqlc.ListTenantOperationsPageRow{
					sampleTenantOpRow("op_pa_filtered", now, "prj_pa", "ins_1", "dev-pa", string(domain.StateRunning)),
				},
			}
			st, base := mode.make(db)
			svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})
			ctx := dashboardCtx("tnt_1", "usr_pa", authz.Member, false)

			got, err := svc.ListTenantOperations(ctx, OperationFilter{ProjectID: "prj_pa"}, 10, "")
			if err != nil {
				t.Fatalf("ListTenantOperations: %v", err)
			}
			if len(got.Items) != 1 || got.Items[0].ID != "op_pa_filtered" {
				t.Fatalf("got = %+v", got)
			}
			if db.lastTenantOpsParams == nil || !reflect.DeepEqual(db.lastTenantOpsParams.ProjectIds, []string{"prj_pa"}) {
				t.Fatalf("ProjectIds = %#v, want [prj_pa]", db.lastTenantOpsParams)
			}
			if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 1 {
				t.Fatalf("expected 0 batch / 1 WithScope, got %d / %d", base.batchCalls.Load(), base.withScopeCalls.Load())
			}
		})

		t.Run(mode.name+"/MemberWithNoProjectAdminRolesDeniedBeforeOpsQuery", func(t *testing.T) {
			db := &dashboardUsageFakeDB{
				myProjectRoles: []sqlc.ListMyProjectRolesRow{
					{ProjectID: "prj_pm", Role: authz.ProjectMember},
				},
			}
			st, base := mode.make(db)
			svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})
			ctx := dashboardCtx("tnt_1", "usr_member", authz.Member, false)

			_, err := svc.ListTenantOperations(ctx, OperationFilter{ProjectID: "prj_pm"}, 10, "")
			if !dashboardHasErrCode(err, errs.CodePermissionDenied) {
				t.Fatalf("err = %v, want CodePermissionDenied", err)
			}
			if db.getProjectCalls.Load() != 0 || db.getRoleCalls.Load() != 0 ||
				db.tenantOpsCalls.Load() != 0 || base.batchCalls.Load() != 0 {
				t.Fatalf("empty managed projects must deny before projectVisible & ops query: getProj=%d getRole=%d ops=%d batch=%d",
					db.getProjectCalls.Load(), db.getRoleCalls.Load(), db.tenantOpsCalls.Load(), base.batchCalls.Load())
			}
		})

		t.Run(mode.name+"/InvalidFilterRejectedBeforeDB", func(t *testing.T) {
			db := &dashboardUsageFakeDB{}
			st, base := mode.make(db)
			svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})
			ctx := dashboardCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

			_, err := svc.ListTenantOperations(ctx, OperationFilter{Status: "bogus"}, 10, "")
			if !dashboardHasErrCode(err, errs.CodeInvalidArgument) {
				t.Fatalf("err = %v, want CodeInvalidArgument", err)
			}
			if db.queries.Load() != 0 || base.rtts.Load() != 0 {
				t.Fatalf("invalid filter must not touch DB: queries=%d rtts=%d", db.queries.Load(), base.rtts.Load())
			}
		})
	}
}

func legacyListLLMRequestsSingleTx(ctx context.Context, st Store, in LLMUsageRequestsInput, now time.Time) (*LLMUsageRequests, error) {
	win, err := newReportWindow(in.From, in.To, in.TZ, now)
	if err != nil {
		return nil, err
	}
	beforeAt, beforeID, size, err := pageArgs(in.PageToken, in.PageSize)
	if err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	out := &LLMUsageRequests{From: win.From, To: win.To, TZ: win.Loc.String(), Items: []LLMUsageRequest{}}
	err = st.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		v, err := llmUsageView(ctx, q, sc.TenantID, in.ProjectID, p, false)
		if err != nil {
			return err
		}
		rows, err := q.ListLLMUsageRequests(ctx, sqlc.ListLLMUsageRequestsParams{
			TenantID: sc.TenantID, Since: ts(win.Since), Until: ts(win.Until), ProjectID: optText(in.ProjectID),
			ProjectIds: v.projects, UserID: optText(in.UserID), Model: optText(in.Model), Status: optText(in.Status),
			ProviderID: optText(in.ProviderID), RouteGroupID: optText(in.RouteGroupID),
			VirtualKeyID: optText(in.VirtualKeyID), ErrorClass: optText(in.ErrorClass),
			StatusCode: optInt4(in.StatusCode), RetriedOnly: pgtype.Bool{Bool: in.RetriedOnly, Valid: in.RetriedOnly},
			BeforeOccurredAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
		})
		if err != nil {
			return err
		}
		rows, out.NextPageToken = paginate(rows, size, func(r sqlc.ListLLMUsageRequestsRow) (time.Time, string) { return r.OccurredAt.Time, r.EventID })
		var projectIDs, userIDs, providerIDs, routeGroupIDs []string
		for _, r := range rows {
			if !slices.Contains(projectIDs, r.ProjectID) {
				projectIDs = append(projectIDs, r.ProjectID)
			}
			if !slices.Contains(userIDs, r.UserID) {
				userIDs = append(userIDs, r.UserID)
			}
			if r.ProviderID.Valid && r.ProviderID.String != "" && !slices.Contains(providerIDs, r.ProviderID.String) {
				providerIDs = append(providerIDs, r.ProviderID.String)
			}
			if r.RouteGroupID.Valid && r.RouteGroupID.String != "" && !slices.Contains(routeGroupIDs, r.RouteGroupID.String) {
				routeGroupIDs = append(routeGroupIDs, r.RouteGroupID.String)
			}
		}
		projects, err := usageLabels(ctx, q, sc.TenantID, "project", projectIDs)
		if err != nil {
			return err
		}
		members, err := usageLabels(ctx, q, sc.TenantID, "member", userIDs)
		if err != nil {
			return err
		}
		providers, err := llmUsageLabels(ctx, q, sc.TenantID, LLMGroupProvider, providerIDs)
		if err != nil {
			return err
		}
		routeGroups, err := llmUsageLabels(ctx, q, sc.TenantID, LLMGroupRouteGroup, routeGroupIDs)
		if err != nil {
			return err
		}
		for _, r := range rows {
			item, err := llmUsageRequest(r)
			if err != nil {
				return err
			}
			item.ProjectLabel, item.MemberLabel = labelOr(projects, r.ProjectID), labelOr(members, r.UserID)
			if item.ProviderID != "" {
				item.ProviderLabel = labelOr(providers, item.ProviderID)
			}
			if item.RouteGroupID != "" {
				item.RouteGroupLabel = labelOr(routeGroups, item.RouteGroupID)
			}
			out.Items = append(out.Items, item)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func BenchmarkDashboardUsageReadBatch(b *testing.B) {
	const rttDelay = time.Millisecond
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC)
	ctx := dashboardCtx("tnt_bench", "usr_admin", authz.TenantAdmin, false)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	reportMetrics := func(b *testing.B, st *dashboardBaseStore, db *dashboardUsageFakeDB) {
		b.Helper()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs())/float64(b.N), "txs/op")
	}

	b.Run("LLMUsageService_ListRequests", func(b *testing.B) {
		makeBenchDB := func() *dashboardUsageFakeDB {
			return &dashboardUsageFakeDB{
				skipHistory: true,
				llmRows: []sqlc.ListLLMUsageRequestsRow{
					sampleLLMUsageRequestRow("lrq_1", now.Add(-1*time.Minute), "prj_1", "usr_1", "mgw_1", "mrg_1"),
					sampleLLMUsageRequestRow("lrq_2", now.Add(-2*time.Minute), "prj_2", "usr_2", "mgw_2", "mrg_2"),
				},
				projectLabels: []sqlc.UsageProjectLabelsRow{
					{ID: "prj_1", Name: "Core"},
					{ID: "prj_2", Name: "Infra"},
				},
				memberLabels: []sqlc.UsageMemberLabelsRow{
					{ID: "usr_1", Name: "Alice", Email: "alice@example.com"},
					{ID: "usr_2", Name: "Bob", Email: "bob@example.com"},
				},
				providerLabels: []sqlc.LLMUsageProviderLabelsRow{
					{ID: "mgw_1", Name: "Anthropic"},
					{ID: "mgw_2", Name: "OpenAI"},
				},
				routeGroupLabels: []sqlc.LLMUsageRouteGroupLabelsRow{
					{ID: "mrg_1", Name: "Primary", ModelSlug: "claude-sonnet"},
					{ID: "mrg_2", Name: "Fallback", ModelSlug: "gpt-5"},
				},
			}
		}

		b.Run("Before_WithScope_7RTTs", func(b *testing.B) {
			db := makeBenchDB()
			st := &dashboardFallbackStore{dashboardBaseStore: dashboardBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			in := LLMUsageRequestsInput{PageSize: 20}

			b.ResetTimer()
			for range b.N {
				if _, err := legacyListLLMRequestsSingleTx(ctx, st, in, now); err != nil {
					b.Fatalf("legacyListLLMRequestsSingleTx: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.dashboardBaseStore, db)
		})

		b.Run("After_WithScopeReadBatch_2RTTs", func(b *testing.B) {
			db := makeBenchDB()
			st := &dashboardBatchStore{dashboardBaseStore: dashboardBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewLLMUsageService(st, discard)
			in := LLMUsageRequestsInput{PageSize: 20}

			b.ResetTimer()
			for range b.N {
				if _, err := svc.ListRequests(ctx, in, now); err != nil {
					b.Fatalf("ListRequests: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.dashboardBaseStore, db)
		})
	})

	b.Run("UsageService_Daily", func(b *testing.B) {
		makeBenchDB := func() *dashboardUsageFakeDB {
			return &dashboardUsageFakeDB{
				skipHistory: true,
				dailyUsageRows: []sqlc.DailyUsageRow{
					{Day: pgtype.Date{Time: day, Valid: true}, Metric: "instance_running_seconds", Total: 7200},
					{Day: pgtype.Date{Time: day, Valid: true}, Metric: "vcpu_seconds", Total: 14400},
					{Day: pgtype.Date{Time: day, Valid: true}, Metric: "wake_count", Total: 12},
				},
				dailyWakeRows: []sqlc.DailyWakeDurationRow{
					{Day: pgtype.Date{Time: day, Valid: true}, DurationMs: 9600, SampleCount: 12, FailedCount: 0},
				},
			}
		}

		b.Run("Before_WithScope_4RTTs", func(b *testing.B) {
			db := makeBenchDB()
			st := &dashboardFallbackStore{dashboardBaseStore: dashboardBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewUsageService(st, discard)

			b.ResetTimer()
			for range b.N {
				if _, err := svc.Daily(ctx, 7, "UTC", "", now); err != nil {
					b.Fatalf("Daily: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.dashboardBaseStore, db)
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := makeBenchDB()
			st := &dashboardBatchStore{dashboardBaseStore: dashboardBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewUsageService(st, discard)

			b.ResetTimer()
			for range b.N {
				if _, err := svc.Daily(ctx, 7, "UTC", "", now); err != nil {
					b.Fatalf("Daily: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.dashboardBaseStore, db)
		})
	})

	b.Run("InstanceService_ListTenantOperations", func(b *testing.B) {
		makeBenchDB := func() *dashboardUsageFakeDB {
			return &dashboardUsageFakeDB{
				skipHistory: true,
				tenantOpsRows: []sqlc.ListTenantOperationsPageRow{
					sampleTenantOpRow("op_1", now.Add(-1*time.Minute), "prj_1", "ins_1", "dev-1", string(domain.StateRunning)),
					sampleTenantOpRow("op_2", now.Add(-2*time.Minute), "prj_2", "ins_2", "dev-2", string(domain.StateStopped)),
				},
			}
		}

		b.Run("Before_WithScope_3RTTs", func(b *testing.B) {
			db := makeBenchDB()
			st := &dashboardFallbackStore{dashboardBaseStore: dashboardBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})

			b.ResetTimer()
			for range b.N {
				if _, err := svc.ListTenantOperations(ctx, OperationFilter{}, 20, ""); err != nil {
					b.Fatalf("ListTenantOperations: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.dashboardBaseStore, db)
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := makeBenchDB()
			st := &dashboardBatchStore{dashboardBaseStore: dashboardBaseStore{db: db, rttDelay: rttDelay, skipHistory: true}}
			svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})

			b.ResetTimer()
			for range b.N {
				if _, err := svc.ListTenantOperations(ctx, OperationFilter{}, 20, ""); err != nil {
					b.Fatalf("ListTenantOperations: %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.dashboardBaseStore, db)
		})
	})
}
