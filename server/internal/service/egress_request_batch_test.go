package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errEgressReqBatchQueued = errors.New("test: sqlc query queued into egress request read batch")

type egressReqCapturedQuery struct {
	sql  string
	args []any
}

type egressReqCaptureDBTX struct {
	queries []egressReqCapturedQuery
}

func (c *egressReqCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, egressReqCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errEgressReqBatchQueued
}

func (c *egressReqCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, egressReqCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errEgressReqBatchQueued
}

func (c *egressReqCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, egressReqCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return egressReqCaptureRow{}
}

type egressReqCaptureRow struct{}

func (egressReqCaptureRow) Scan(_ ...any) error { return errEgressReqBatchQueued }

type egressReqReplayDBTX struct {
	db       *egressReqBatchFakeDB
	captured []egressReqCapturedQuery
	used     int
}

func (r *egressReqReplayDBTX) nextCaptured() (egressReqCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return egressReqCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *egressReqReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *egressReqReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *egressReqReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return errRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type egressReqCountingDBTX struct {
	db     *egressReqBatchFakeDB
	onCall func()
}

func (c *egressReqCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *egressReqCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *egressReqCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type egressReqStructRow[T any] struct {
	val T
}

func (r egressReqStructRow[T]) Scan(dest ...any) error {
	return scanStructFields(r.val, dest...)
}

type egressReqStringRows struct {
	rows []string
	idx  int
}

func (*egressReqStringRows) Close()                                       {}
func (*egressReqStringRows) Err() error                                   { return nil }
func (*egressReqStringRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*egressReqStringRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*egressReqStringRows) RawValues() [][]byte                          { return nil }
func (*egressReqStringRows) Conn() *pgx.Conn                              { return nil }
func (*egressReqStringRows) TypeMap() *pgtype.Map                         { return nil }
func (r *egressReqStringRows) Next() bool                                 { r.idx++; return r.idx < len(r.rows) }

func (r *egressReqStringRows) Values() ([]any, error) { return []any{r.rows[r.idx]}, nil }

func (r *egressReqStringRows) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("expected 1 scan dest, got %d", len(dest))
	}
	*dest[0].(*string) = r.rows[r.idx]
	return nil
}

type recordedNotification struct {
	UserID   string
	TenantID string
	Type     string
	Title    string
	Body     string
	Data     map[string]string
}

type egressReqBatchFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	projects         map[string]sqlc.Project
	projectRoles     map[string]string
	requests         []sqlc.EgressRuleRequest
	totalCount       int64
	securityPolicy   []byte
	rules            map[string]sqlc.EgressRule
	tenants          map[string]sqlc.Tenant
	plans            map[string]sqlc.Plan
	requestersByRule map[string][]string
	users            map[string]sqlc.User
	reverseListUsers bool
	memberships      map[string]sqlc.Membership

	getProjectErr        error
	getProjectRoleErr    error
	listRequestsErr      error
	countRequestsErr     error
	getSecurityPolicyErr error
	getRuleErrByID       map[string]error
	listUsersByIDsErr    error
	getMembershipErrByID map[string]error
	createNotifErr       error

	queryOrder         []string
	queriedRuleIDs     []string
	listUsersByIDsArgs [][]string
	notifications      []recordedNotification

	queries             atomic.Int64
	getProjectCalls     atomic.Int64
	getProjectRoleCalls atomic.Int64
	listRequestsCalls   atomic.Int64
	countRequestsCalls  atomic.Int64
	getPolicyCalls      atomic.Int64
	getRuleCalls        atomic.Int64
	listRulesCalls      atomic.Int64
	getUserCalls        atomic.Int64
	listUsersByIDsCalls atomic.Int64
	getMembershipCalls  atomic.Int64
	createNotifCalls    atomic.Int64
}

func (d *egressReqBatchFakeDB) record(name string) {
	d.queries.Add(1)
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.queryOrder = append(d.queryOrder, name)
	d.mu.Unlock()
}

func (d *egressReqBatchFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "name: CreateNotification :exec") {
		d.record("CreateNotification")
		d.createNotifCalls.Add(1)
		if d.createNotifErr != nil {
			return pgconn.CommandTag{}, d.createNotifErr
		}
		if !d.skipHistory {
			var data map[string]string
			if raw, ok := args[6].([]byte); ok && len(raw) > 0 {
				_ = json.Unmarshal(raw, &data)
			}
			tid, _ := args[2].(pgtype.Text)
			d.mu.Lock()
			d.notifications = append(d.notifications, recordedNotification{
				UserID:   args[1].(string),
				TenantID: tid.String,
				Type:     args[3].(string),
				Title:    args[4].(string),
				Body:     args[5].(string),
				Data:     data,
			})
			d.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *egressReqBatchFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "name: ListEgressRequests :many"):
		d.record("ListEgressRequests")
		d.listRequestsCalls.Add(1)
		if d.listRequestsErr != nil {
			return nil, d.listRequestsErr
		}
		tenantID, _ := args[0].(string)
		projectID, _ := args[1].(pgtype.Text)
		status, _ := args[2].(pgtype.Text)
		limit, _ := args[5].(int32)
		out := make([]sqlc.EgressRuleRequest, 0, len(d.requests))
		for _, r := range d.requests {
			if r.TenantID != tenantID {
				continue
			}
			if projectID.Valid && r.ProjectID != projectID.String {
				continue
			}
			if status.Valid && r.Status != status.String {
				continue
			}
			out = append(out, r)
			if limit > 0 && len(out) >= int(limit) {
				break
			}
		}
		return &structRows[sqlc.EgressRuleRequest]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListEgressRules :many"):
		d.record("ListEgressRules")
		d.listRulesCalls.Add(1)
		return nil, errors.New("ListEgressRules must not be called in ListRequests redaction")

	case strings.Contains(sql, "name: ListEgressRuleRequesters :many"):
		d.record("ListEgressRuleRequesters")
		ruleID, _ := args[1].(pgtype.Text)
		rows := slices.Clone(d.requestersByRule[ruleID.String])
		return &egressReqStringRows{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "name: ListUsersByIDs :many"):
		d.record("ListUsersByIDs")
		d.listUsersByIDsCalls.Add(1)
		idsArg, _ := args[0].([]string)
		if !d.skipHistory {
			d.mu.Lock()
			d.listUsersByIDsArgs = append(d.listUsersByIDsArgs, slices.Clone(idsArg))
			d.mu.Unlock()
		}
		if d.listUsersByIDsErr != nil {
			return nil, d.listUsersByIDsErr
		}
		seen := make(map[string]struct{}, len(idsArg))
		out := make([]sqlc.User, 0, len(idsArg))
		for _, id := range idsArg {
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			if u, ok := d.users[id]; ok {
				out = append(out, u)
			}
		}
		if d.reverseListUsers {
			slices.Reverse(out)
		}
		return &structRows[sqlc.User]{rows: out, idx: -1}, nil

	default:
		d.queries.Add(1)
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *egressReqBatchFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "name: GetProject :one"):
		d.record("GetProject")
		d.getProjectCalls.Add(1)
		if d.getProjectErr != nil {
			return errRow{err: d.getProjectErr}
		}
		tenantID, _ := args[0].(string)
		projectID, _ := args[1].(string)
		if p, ok := d.projects[projectID]; ok && p.TenantID == tenantID {
			return egressReqStructRow[sqlc.Project]{val: p}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetProjectMemberRole :one"):
		d.record("GetProjectMemberRole")
		d.getProjectRoleCalls.Add(1)
		if d.getProjectRoleErr != nil {
			return errRow{err: d.getProjectRoleErr}
		}
		projectID, _ := args[1].(string)
		userID, _ := args[2].(string)
		if role, ok := d.projectRoles[projectID+":"+userID]; ok {
			return funcRow{scan: func(dest ...any) error {
				*dest[0].(*string) = role
				return nil
			}}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: CountEgressRequests :one"):
		d.record("CountEgressRequests")
		d.countRequestsCalls.Add(1)
		if d.countRequestsErr != nil {
			return errRow{err: d.countRequestsErr}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = d.totalCount
			return nil
		}}

	case strings.Contains(sql, "name: GetTenantSecurityPolicy :one"):
		d.record("GetTenantSecurityPolicy")
		d.getPolicyCalls.Add(1)
		if d.getSecurityPolicyErr != nil {
			return errRow{err: d.getSecurityPolicyErr}
		}
		raw := d.securityPolicy
		if raw == nil {
			raw = []byte("{}")
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = slices.Clone(raw)
			return nil
		}}

	case strings.Contains(sql, "name: GetEgressRule :one"):
		d.record("GetEgressRule")
		d.getRuleCalls.Add(1)
		tenantID, _ := args[0].(string)
		ruleID, _ := args[1].(string)
		if !d.skipHistory {
			d.mu.Lock()
			d.queriedRuleIDs = append(d.queriedRuleIDs, ruleID)
			d.mu.Unlock()
		}
		if err := d.getRuleErrByID[ruleID]; err != nil {
			return errRow{err: err}
		}
		if r, ok := d.rules[ruleID]; ok && r.TenantID == tenantID {
			return egressReqStructRow[sqlc.EgressRule]{val: r}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetTenant :one"):
		d.record("GetTenant")
		tenantID, _ := args[0].(string)
		if t, ok := d.tenants[tenantID]; ok {
			return egressReqStructRow[sqlc.Tenant]{val: t}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetPlan :one"):
		d.record("GetPlan")
		planID, _ := args[0].(string)
		if pl, ok := d.plans[planID]; ok {
			return egressReqStructRow[sqlc.Plan]{val: pl}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetUser :one"):
		d.record("GetUser")
		d.getUserCalls.Add(1)
		userID, _ := args[0].(string)
		if u, ok := d.users[userID]; ok {
			return egressReqStructRow[sqlc.User]{val: u}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetMembership :one"):
		d.record("GetMembership")
		d.getMembershipCalls.Add(1)
		tenantID, _ := args[0].(string)
		userID, _ := args[1].(string)
		if err := d.getMembershipErrByID[userID]; err != nil {
			return errRow{err: err}
		}
		if m, ok := d.memberships[tenantID+":"+userID]; ok {
			return egressReqStructRow[sqlc.Membership]{val: m}
		}
		return errRow{err: pgx.ErrNoRows}

	default:
		d.queries.Add(1)
		return errRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type egressReqBaseStore struct {
	db          *egressReqBatchFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int
	inTx            atomic.Bool

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *egressReqBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *egressReqBaseStore) totalTxs() int64 {
	return s.withScopeCalls.Load() + s.batchCalls.Load()
}

func (s *egressReqBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *egressReqBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *egressReqBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.inTx.Store(true)
	defer s.inTx.Store(false)
	s.addRTT(1)
	err := fn(sqlc.New(&egressReqCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *egressReqBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error { return fn(q, nil) })
}

type egressReqFallbackStore struct {
	egressReqBaseStore
}

type egressReqBatchStore struct {
	egressReqBaseStore
}

func (s *egressReqBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &egressReqCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errEgressReqBatchQueued) {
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

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}
	s.addRTT(1)

	repDB := &egressReqReplayDBTX{db: s.db, captured: capDB.queries}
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

type egressReqStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *egressReqBatchFakeDB) (Store, *egressReqBaseStore)
}

func egressReqStoreModes() []egressReqStoreMode {
	return []egressReqStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *egressReqBatchFakeDB) (Store, *egressReqBaseStore) {
				st := &egressReqBatchStore{egressReqBaseStore: egressReqBaseStore{db: db}}
				return st, &st.egressReqBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *egressReqBatchFakeDB) (Store, *egressReqBaseStore) {
				st := &egressReqFallbackStore{egressReqBaseStore: egressReqBaseStore{db: db}}
				return st, &st.egressReqBaseStore
			},
		},
	}
}

func egressReqCtx(tenantID, userID, role string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Role:       role,
		Status:     domain.TenantActive,
		SuperAdmin: superAdmin,
	})
}

type egressReqTestMailer struct {
	mu           sync.Mutex
	store        *egressReqBaseStore
	sent         []notify.Message
	sentDuringTx bool
}

func (m *egressReqTestMailer) Send(_ context.Context, msg notify.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store != nil && m.store.inTx.Load() {
		m.sentDuringTx = true
	}
	m.sent = append(m.sent, msg)
	return nil
}

func newEgressReqTestService(st Store, mailer notify.Mailer) *EgressService {
	var n *notify.Notifier
	if mailer != nil {
		n = notify.New(mailer, i18n.MustNew(), "https://console.example.com")
	}
	return NewEgressService(
		st,
		nil,
		clocktest.New(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)),
		nil,
		nil,
		n,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
}

func build50RuleFixture() (*egressReqBatchFakeDB, []string, map[string]bool) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	db := &egressReqBatchFakeDB{
		projects: map[string]sqlc.Project{
			"prj_1": {ID: "prj_1", TenantID: "tnt_1", Name: "Alpha", Status: domain.ProjectActive},
		},
		projectRoles: map[string]string{
			"prj_1:usr_member": authz.ProjectMember,
		},
		securityPolicy: []byte(`{"hide_tenant_egress_rules":true}`),
		rules:          make(map[string]sqlc.EgressRule, 50),
		totalCount:     75,
	}

	var wantUniqueOrder []string
	expectedKeep := make(map[string]bool, 50)
	reqs := make([]sqlc.EgressRuleRequest, 0, 62)

	for i := range 50 {
		ruleID := fmt.Sprintf("egr_%03d", i)
		wantUniqueOrder = append(wantUniqueOrder, ruleID)
		switch i % 3 {
		case 0:
			db.rules[ruleID] = sqlc.EgressRule{
				ID: ruleID, TenantID: "tnt_1", Domain: fmt.Sprintf("tenant-%d.example.com", i), Action: "allow",
			}
			expectedKeep[ruleID] = false
		case 1:
			db.rules[ruleID] = sqlc.EgressRule{
				ID: ruleID, TenantID: "tnt_1", ProjectID: text("prj_1"), Domain: fmt.Sprintf("proj-%d.example.com", i), Action: "allow",
			}
			expectedKeep[ruleID] = true
		case 2:
			expectedKeep[ruleID] = false
		}
		reqs = append(reqs, sqlc.EgressRuleRequest{
			ID:        fmt.Sprintf("erq_%03d", i),
			TenantID:  "tnt_1",
			ProjectID: "prj_1",
			Domain:    fmt.Sprintf("req-%d.example.com", i),
			Ports:     []int32{443},
			Status:    "approved",
			RuleID:    text(ruleID),
			CreatedAt: ts(base.Add(-time.Duration(i) * time.Minute)),
		})
	}

	for j, dupID := range []string{"egr_000", "egr_001", "egr_002", "egr_004", "egr_003"} {
		idx := 50 + j
		reqs = append(reqs, sqlc.EgressRuleRequest{
			ID:        fmt.Sprintf("erq_%03d", idx),
			TenantID:  "tnt_1",
			ProjectID: "prj_1",
			Domain:    fmt.Sprintf("dup-%d.example.com", j),
			Ports:     []int32{443},
			Status:    "approved",
			RuleID:    text(dupID),
			CreatedAt: ts(base.Add(-time.Duration(idx) * time.Minute)),
		})
	}

	reqs = append(reqs,
		sqlc.EgressRuleRequest{
			ID:        "erq_055",
			TenantID:  "tnt_1",
			ProjectID: "prj_1",
			Domain:    "pending.example.com",
			Ports:     []int32{443},
			Status:    "pending",
			RuleID:    pgtype.Text{},
			CreatedAt: ts(base.Add(-55 * time.Minute)),
		},
		sqlc.EgressRuleRequest{
			ID:        "erq_056",
			TenantID:  "tnt_1",
			ProjectID: "prj_1",
			Domain:    "empty-rule-id.example.com",
			Ports:     []int32{443},
			Status:    "approved",
			RuleID:    pgtype.Text{String: "", Valid: true},
			CreatedAt: ts(base.Add(-56 * time.Minute)),
		},
	)

	reqs = append(reqs, sqlc.EgressRuleRequest{
		ID:        "erq_057_next_page",
		TenantID:  "tnt_1",
		ProjectID: "prj_1",
		Domain:    "nextpage.example.com",
		Ports:     []int32{443},
		Status:    "approved",
		RuleID:    text("egr_must_not_be_queried"),
		CreatedAt: ts(base.Add(-57 * time.Minute)),
	})
	db.rules["egr_must_not_be_queried"] = sqlc.EgressRule{
		ID: "egr_must_not_be_queried", TenantID: "tnt_1", Domain: "nextpage.example.com", Action: "allow",
	}
	db.requests = reqs

	return db, wantUniqueOrder, expectedKeep
}

func TestEgressRequestsBatch_ListRequests_AdminUnfiltered(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	results := make(map[string]*EgressRequestPage, 2)

	for _, mode := range egressReqStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &egressReqBatchFakeDB{
				requests: []sqlc.EgressRuleRequest{
					{ID: "erq_1", TenantID: "tnt_1", ProjectID: "prj_1", Domain: "a.example.com", Ports: []int32{443}, Status: "approved", RuleID: text("egr_tenant_1"), CreatedAt: ts(base)},
					{ID: "erq_2", TenantID: "tnt_1", ProjectID: "prj_2", Domain: "b.example.com", Ports: []int32{443}, Status: "pending", CreatedAt: ts(base.Add(-time.Minute))},
				},
				totalCount:     12,
				securityPolicy: []byte(`{"hide_tenant_egress_rules":true}`),
			}
			st, baseStore := mode.make(db)
			svc := newEgressReqTestService(st, nil)

			page, err := svc.ListRequests(egressReqCtx("tnt_1", "usr_admin", authz.TenantAdmin, false), EgressRequestListInput{
				PageSize:     20,
				IncludeTotal: true,
			})
			if err != nil {
				t.Fatalf("ListRequests: %v", err)
			}
			results[mode.name] = page

			if len(page.Items) != 2 || page.Total == nil || *page.Total != 12 {
				t.Fatalf("unexpected page: items=%d total=%v", len(page.Items), page.Total)
			}
			if page.Items[0].RuleID != "egr_tenant_1" {
				t.Fatalf("admin must see tenant RuleID unredacted, got %q", page.Items[0].RuleID)
			}
			if db.getProjectCalls.Load() != 0 || db.getProjectRoleCalls.Load() != 0 {
				t.Fatalf("unfiltered admin must not query project auth: project=%d role=%d",
					db.getProjectCalls.Load(), db.getProjectRoleCalls.Load())
			}
			if db.getPolicyCalls.Load() != 0 || db.getRuleCalls.Load() != 0 {
				t.Fatalf("admin must not query security policy or rules: policy=%d rules=%d",
					db.getPolicyCalls.Load(), db.getRuleCalls.Load())
			}
			if db.listRequestsCalls.Load() != 1 || db.countRequestsCalls.Load() != 1 {
				t.Fatalf("want 1 list + 1 count, got list=%d count=%d",
					db.listRequestsCalls.Load(), db.countRequestsCalls.Load())
			}

			if mode.usesBatch {
				if baseStore.rtts.Load() != 1 || baseStore.batchCalls.Load() != 1 || baseStore.withScopeCalls.Load() != 0 {
					t.Fatalf("batch mode want 1 RTT / 1 batch / 0 withScope, got rtts=%d batch=%d withScope=%d",
						baseStore.rtts.Load(), baseStore.batchCalls.Load(), baseStore.withScopeCalls.Load())
				}
				sc := baseStore.batchScopes[0]
				if !sc.ReadOnly || !sc.RepeatableRead || sc.TenantID != "tnt_1" || sc.UserID != "usr_admin" {
					t.Fatalf("unexpected data batch scope: %+v", sc)
				}
				if baseStore.batchStepCounts[0] != 2 {
					t.Fatalf("want 2 steps (List+Count), got %d", baseStore.batchStepCounts[0])
				}
			} else {
				if baseStore.withScopeCalls.Load() != 1 {
					t.Fatalf("fallback mode want 1 WithScope, got %d", baseStore.withScopeCalls.Load())
				}
				sc := baseStore.withScopeScopes[0]
				if !sc.ReadOnly || !sc.RepeatableRead {
					t.Fatalf("fallback scope must preserve ReadOnly+RepeatableRead: %+v", sc)
				}
			}
		})
	}

	if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
		t.Fatalf("batch vs fallback mismatch:\n batch=%+v\nfallback=%+v",
			results["WithScopeReadBatch"], results["FallbackWithScope"])
	}
}

func TestEgressRequestsBatch_ListRequests_NonAdmin50RuleIDs(t *testing.T) {
	results := make(map[string]*EgressRequestPage, 2)

	for _, mode := range egressReqStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db, wantUniqueOrder, expectedKeep := build50RuleFixture()
			st, baseStore := mode.make(db)
			svc := newEgressReqTestService(st, nil)

			page, err := svc.ListRequests(egressReqCtx("tnt_1", "usr_member", authz.Member, false), EgressRequestListInput{
				ProjectID:    "prj_1",
				PageSize:     57,
				IncludeTotal: true,
			})
			if err != nil {
				t.Fatalf("ListRequests: %v", err)
			}
			results[mode.name] = page

			if len(page.Items) != 57 {
				t.Fatalf("len(Items) = %d, want 57", len(page.Items))
			}
			if page.NextPageToken == "" {
				t.Fatalf("expected non-empty NextPageToken for 58th row")
			}
			if page.Total == nil || *page.Total != 75 {
				t.Fatalf("Total = %v, want 75", page.Total)
			}
			if db.listRulesCalls.Load() != 0 {
				t.Fatalf("ListEgressRules must never be called, got %d", db.listRulesCalls.Load())
			}

			for i := range 50 {
				ruleID := fmt.Sprintf("egr_%03d", i)
				want := ""
				if expectedKeep[ruleID] {
					want = ruleID
				}
				if page.Items[i].RuleID != want {
					t.Fatalf("item[%d] (%s): RuleID=%q, want %q", i, page.Items[i].ID, page.Items[i].RuleID, want)
				}
			}
			wantDups := []string{"", "egr_001", "", "egr_004", ""}
			for j, want := range wantDups {
				if got := page.Items[50+j].RuleID; got != want {
					t.Fatalf("dup item[%d]: RuleID=%q, want %q", 50+j, got, want)
				}
			}
			if page.Items[55].RuleID != "" || page.Items[56].RuleID != "" {
				t.Fatalf("pending/empty RuleIDs must be empty, got %q and %q", page.Items[55].RuleID, page.Items[56].RuleID)
			}

			if db.getRuleCalls.Load() != 50 {
				t.Fatalf("GetEgressRule calls = %d, want 50", db.getRuleCalls.Load())
			}
			if !slices.Equal(db.queriedRuleIDs, wantUniqueOrder) {
				t.Fatalf("queried RuleIDs order mismatch:\n got=%v\nwant=%v", db.queriedRuleIDs, wantUniqueOrder)
			}

			if len(db.queryOrder) != 55 {
				t.Fatalf("total queries = %d, want 55 (2 auth + 3 data + 50 rules)", len(db.queryOrder))
			}
			wantPrefix := []string{"GetProject", "GetProjectMemberRole", "ListEgressRequests", "CountEgressRequests", "GetTenantSecurityPolicy"}
			if !slices.Equal(db.queryOrder[:5], wantPrefix) {
				t.Fatalf("query order prefix = %v, want %v", db.queryOrder[:5], wantPrefix)
			}

			if mode.usesBatch {
				if baseStore.rtts.Load() != 3 || baseStore.batchCalls.Load() != 3 || baseStore.withScopeCalls.Load() != 0 {
					t.Fatalf("batch mode want 3 RTTs / 3 batches / 0 withScope, got rtts=%d batches=%d withScope=%d",
						baseStore.rtts.Load(), baseStore.batchCalls.Load(), baseStore.withScopeCalls.Load())
				}
				if !slices.Equal(baseStore.batchStepCounts, []int{2, 3, 50}) {
					t.Fatalf("batch step counts = %v, want [2 3 50]", baseStore.batchStepCounts)
				}
				if !baseStore.batchScopes[0].ReadOnly || baseStore.batchScopes[0].RepeatableRead {
					t.Fatalf("auth stage scope = %+v, want ReadOnly=true RepeatableRead=false", baseStore.batchScopes[0])
				}
				if !baseStore.batchScopes[1].ReadOnly || !baseStore.batchScopes[1].RepeatableRead {
					t.Fatalf("data stage scope = %+v, want ReadOnly=true RepeatableRead=true", baseStore.batchScopes[1])
				}
				if !baseStore.batchScopes[2].ReadOnly || baseStore.batchScopes[2].RepeatableRead {
					t.Fatalf("redaction stage scope = %+v, want ReadOnly=true RepeatableRead=false", baseStore.batchScopes[2])
				}
			}
		})
	}

	if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
		t.Fatalf("batch vs fallback parity mismatch")
	}
}

func TestEgressRequestsBatch_ListRequests_AuthBeforeData(t *testing.T) {
	roleErr := errors.New("db: role lookup failed")
	projErr := errors.New("db: project lookup failed")

	cases := []struct {
		name         string
		ctx          context.Context
		in           EgressRequestListInput
		setupDB      func(db *egressReqBatchFakeDB)
		wantErrCode  errs.Code
		wantErrIs    error
		wantAuthQ    int64
		wantZeroData bool
	}{
		{
			name:         "invalid page token before DB",
			ctx:          egressReqCtx("tnt_1", "usr_admin", authz.TenantAdmin, false),
			in:           EgressRequestListInput{PageToken: "!!!not-base64!!!"},
			wantErrCode:  errs.CodeInvalidArgument,
			wantAuthQ:    0,
			wantZeroData: true,
		},
		{
			name:         "non-admin unfiltered fails pre-DB",
			ctx:          egressReqCtx("tnt_1", "usr_member", authz.Member, false),
			in:           EgressRequestListInput{},
			wantErrCode:  errs.CodePermissionDenied,
			wantAuthQ:    0,
			wantZeroData: true,
		},
		{
			name:         "non-admin missing project returns NotFound before data",
			ctx:          egressReqCtx("tnt_1", "usr_member", authz.Member, false),
			in:           EgressRequestListInput{ProjectID: "prj_missing", IncludeTotal: true},
			wantErrCode:  errs.CodeNotFound,
			wantAuthQ:    1,
			wantZeroData: true,
		},
		{
			name:         "admin missing project returns NotFound before data",
			ctx:          egressReqCtx("tnt_1", "usr_admin", authz.TenantAdmin, false),
			in:           EgressRequestListInput{ProjectID: "prj_missing", IncludeTotal: true},
			wantErrCode:  errs.CodeNotFound,
			wantAuthQ:    1,
			wantZeroData: true,
		},
		{
			name: "project DB error propagates before data",
			ctx:  egressReqCtx("tnt_1", "usr_member", authz.Member, false),
			in:   EgressRequestListInput{ProjectID: "prj_1", IncludeTotal: true},
			setupDB: func(db *egressReqBatchFakeDB) {
				db.getProjectErr = projErr
			},
			wantErrIs:    projErr,
			wantAuthQ:    1,
			wantZeroData: true,
		},
		{
			name: "role DB error propagates directly for admin before data",
			ctx:  egressReqCtx("tnt_1", "usr_admin", authz.TenantAdmin, false),
			in:   EgressRequestListInput{ProjectID: "prj_1", IncludeTotal: true},
			setupDB: func(db *egressReqBatchFakeDB) {
				db.projects = map[string]sqlc.Project{"prj_1": {ID: "prj_1", TenantID: "tnt_1"}}
				db.getProjectRoleErr = roleErr
			},
			wantErrIs:    roleErr,
			wantAuthQ:    2,
			wantZeroData: true,
		},
		{
			name: "non-admin missing project membership returns NotFound before data",
			ctx:  egressReqCtx("tnt_1", "usr_outsider", authz.Member, false),
			in:   EgressRequestListInput{ProjectID: "prj_1", IncludeTotal: true},
			setupDB: func(db *egressReqBatchFakeDB) {
				db.projects = map[string]sqlc.Project{"prj_1": {ID: "prj_1", TenantID: "tnt_1"}}
			},
			wantErrCode:  errs.CodeNotFound,
			wantAuthQ:    2,
			wantZeroData: true,
		},
		{
			name: "non-admin unknown project role returns PermissionDenied before data",
			ctx:  egressReqCtx("tnt_1", "usr_limited", authz.Member, false),
			in:   EgressRequestListInput{ProjectID: "prj_1", IncludeTotal: true},
			setupDB: func(db *egressReqBatchFakeDB) {
				db.projects = map[string]sqlc.Project{"prj_1": {ID: "prj_1", TenantID: "tnt_1"}}
				db.projectRoles = map[string]string{"prj_1:usr_limited": "unknown_role"}
			},
			wantErrCode:  errs.CodePermissionDenied,
			wantAuthQ:    2,
			wantZeroData: true,
		},
	}

	for _, tc := range cases {
		for _, mode := range egressReqStoreModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				db := &egressReqBatchFakeDB{}
				if tc.setupDB != nil {
					tc.setupDB(db)
				}
				st, _ := mode.make(db)
				svc := newEgressReqTestService(st, nil)

				_, err := svc.ListRequests(tc.ctx, tc.in)
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if tc.wantErrCode != "" {
					var e *errs.Error
					if !errors.As(err, &e) || e.Code != tc.wantErrCode {
						t.Fatalf("err = %v, want errs.Code %s", err, tc.wantErrCode)
					}
				}
				if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
					t.Fatalf("err = %v, want errors.Is(%v)", err, tc.wantErrIs)
				}
				if gotAuth := db.getProjectCalls.Load() + db.getProjectRoleCalls.Load(); gotAuth != tc.wantAuthQ {
					t.Fatalf("auth queries = %d, want %d", gotAuth, tc.wantAuthQ)
				}
				if tc.wantZeroData {
					if db.listRequestsCalls.Load() != 0 || db.countRequestsCalls.Load() != 0 ||
						db.getPolicyCalls.Load() != 0 || db.getRuleCalls.Load() != 0 {
						t.Fatalf("expected 0 data/policy/rule queries on auth failure, got list=%d count=%d policy=%d rule=%d",
							db.listRequestsCalls.Load(), db.countRequestsCalls.Load(),
							db.getPolicyCalls.Load(), db.getRuleCalls.Load())
					}
				}
			})
		}
	}
}

func TestEgressRequestsBatch_ListRequests_RedactionErrorsAndShortCircuits(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	for _, mode := range egressReqStoreModes() {
		t.Run("HideFalseSkipsStage2/"+mode.name, func(t *testing.T) {
			db := &egressReqBatchFakeDB{
				projects:       map[string]sqlc.Project{"prj_1": {ID: "prj_1", TenantID: "tnt_1"}},
				projectRoles:   map[string]string{"prj_1:usr_m": authz.ProjectMember},
				securityPolicy: []byte(`{"hide_tenant_egress_rules":false}`),
				requests: []sqlc.EgressRuleRequest{
					{ID: "erq_1", TenantID: "tnt_1", ProjectID: "prj_1", Domain: "a.example.com", Status: "approved", RuleID: text("egr_tenant_1"), CreatedAt: ts(base)},
				},
			}
			st, baseStore := mode.make(db)
			svc := newEgressReqTestService(st, nil)

			page, err := svc.ListRequests(egressReqCtx("tnt_1", "usr_m", authz.Member, false), EgressRequestListInput{ProjectID: "prj_1"})
			if err != nil {
				t.Fatalf("ListRequests: %v", err)
			}
			if len(page.Items) != 1 || page.Items[0].RuleID != "egr_tenant_1" {
				t.Fatalf("hide=false must preserve RuleID, got %+v", page.Items)
			}
			if db.getRuleCalls.Load() != 0 {
				t.Fatalf("hide=false must skip Stage 2 (0 rule queries), got %d", db.getRuleCalls.Load())
			}
			if mode.usesBatch && baseStore.rtts.Load() != 2 {
				t.Fatalf("want 2 RTTs (Auth + Data), got %d", baseStore.rtts.Load())
			}
		})

		t.Run("EmptyRuleIDsSkipsStage2/"+mode.name, func(t *testing.T) {
			db := &egressReqBatchFakeDB{
				projects:       map[string]sqlc.Project{"prj_1": {ID: "prj_1", TenantID: "tnt_1"}},
				projectRoles:   map[string]string{"prj_1:usr_m": authz.ProjectMember},
				securityPolicy: []byte(`{"hide_tenant_egress_rules":true}`),
				requests: []sqlc.EgressRuleRequest{
					{ID: "erq_1", TenantID: "tnt_1", ProjectID: "prj_1", Domain: "a.example.com", Status: "pending", CreatedAt: ts(base)},
					{ID: "erq_2", TenantID: "tnt_1", ProjectID: "prj_1", Domain: "b.example.com", Status: "approved", RuleID: pgtype.Text{String: "", Valid: true}, CreatedAt: ts(base.Add(-time.Minute))},
				},
			}
			st, baseStore := mode.make(db)
			svc := newEgressReqTestService(st, nil)

			page, err := svc.ListRequests(egressReqCtx("tnt_1", "usr_m", authz.Member, false), EgressRequestListInput{ProjectID: "prj_1"})
			if err != nil {
				t.Fatalf("ListRequests: %v", err)
			}
			if len(page.Items) != 2 || page.Items[0].RuleID != "" || page.Items[1].RuleID != "" {
				t.Fatalf("unexpected items: %+v", page.Items)
			}
			if db.getRuleCalls.Load() != 0 {
				t.Fatalf("no valid non-empty RuleIDs must skip Stage 2, got %d rule queries", db.getRuleCalls.Load())
			}
			if mode.usesBatch && baseStore.rtts.Load() != 2 {
				t.Fatalf("want 2 RTTs (Auth + Data), got %d", baseStore.rtts.Load())
			}
		})

		t.Run("InvalidSecurityPolicyJSONPropagates/"+mode.name, func(t *testing.T) {
			db := &egressReqBatchFakeDB{
				projects:       map[string]sqlc.Project{"prj_1": {ID: "prj_1", TenantID: "tnt_1"}},
				projectRoles:   map[string]string{"prj_1:usr_m": authz.ProjectMember},
				securityPolicy: []byte(`{not-json`),
			}
			st, _ := mode.make(db)
			svc := newEgressReqTestService(st, nil)

			_, err := svc.ListRequests(egressReqCtx("tnt_1", "usr_m", authz.Member, false), EgressRequestListInput{ProjectID: "prj_1"})
			if err == nil || !strings.Contains(err.Error(), "decode security policy") {
				t.Fatalf("expected decode security policy error, got %v", err)
			}
			if db.getRuleCalls.Load() != 0 {
				t.Fatalf("expected 0 rule queries on policy decode error, got %d", db.getRuleCalls.Load())
			}
		})

		t.Run("Stage2DBErrorTerminatesRequest/"+mode.name, func(t *testing.T) {
			ruleErr := errors.New("db: connection reset during GetEgressRule")
			db := &egressReqBatchFakeDB{
				projects:       map[string]sqlc.Project{"prj_1": {ID: "prj_1", TenantID: "tnt_1"}},
				projectRoles:   map[string]string{"prj_1:usr_m": authz.ProjectMember},
				securityPolicy: []byte(`{"hide_tenant_egress_rules":true}`),
				requests: []sqlc.EgressRuleRequest{
					{ID: "erq_1", TenantID: "tnt_1", ProjectID: "prj_1", Domain: "a.example.com", Status: "approved", RuleID: text("egr_ok"), CreatedAt: ts(base)},
					{ID: "erq_2", TenantID: "tnt_1", ProjectID: "prj_1", Domain: "b.example.com", Status: "approved", RuleID: text("egr_boom"), CreatedAt: ts(base.Add(-time.Minute))},
				},
				rules: map[string]sqlc.EgressRule{
					"egr_ok": {ID: "egr_ok", TenantID: "tnt_1", ProjectID: text("prj_1"), Domain: "a.example.com"},
				},
				getRuleErrByID: map[string]error{"egr_boom": ruleErr},
			}
			st, _ := mode.make(db)
			svc := newEgressReqTestService(st, nil)

			_, err := svc.ListRequests(egressReqCtx("tnt_1", "usr_m", authz.Member, false), EgressRequestListInput{ProjectID: "prj_1"})
			if !errors.Is(err, ruleErr) {
				t.Fatalf("expected ruleErr %v, got %v", ruleErr, err)
			}
		})
	}
}

func buildNotifyExpiry20Fixture(hideRef bool, projectRule bool) (*egressReqBatchFakeDB, time.Time, []string) {
	expiresAt := time.Date(2026, 6, 10, 15, 0, 0, 0, time.UTC)
	rule := sqlc.EgressRule{
		ID:        "egr_exp_1",
		TenantID:  "tnt_1",
		Domain:    "api.partner.example.com",
		Action:    "allow",
		Source:    "request",
		CreatedBy: "usr_00",
		ExpiresAt: ts(expiresAt),
	}
	if projectRule {
		rule.ProjectID = text("prj_1")
	}

	policyJSON := []byte(`{"hide_tenant_egress_rules":false}`)
	if hideRef {
		policyJSON = []byte(`{"hide_tenant_egress_rules":true}`)
	}

	users := make(map[string]sqlc.User, 20)
	memberships := make(map[string]sqlc.Membership, 20)
	requesters := make([]string, 0, 21)
	expectedRecipientIDs := make([]string, 0, 20)
	expectedRecipientIDs = append(expectedRecipientIDs, "usr_00")

	users["usr_00"] = sqlc.User{
		ID:       "usr_00",
		Email:    "usr_00@example.com",
		Locale:   text("zh"),
		Timezone: text("Asia/Shanghai"),
	}
	memberships["tnt_1:usr_00"] = sqlc.Membership{TenantID: "tnt_1", UserID: "usr_00", Role: authz.TenantAdmin, Status: "active"}

	requesters = append(requesters, "usr_00")

	for i := 1; i < 20; i++ {
		uid := fmt.Sprintf("usr_%02d", i)
		requesters = append(requesters, uid)
		expectedRecipientIDs = append(expectedRecipientIDs, uid)
		if i == 2 {
			continue
		}
		u := sqlc.User{
			ID:           uid,
			Email:        uid + "@example.com",
			IsSuperAdmin: i == 1,
		}
		switch i {
		case 1:
			u.Locale = text("en")
			u.Timezone = text("America/New_York")
		case 3:
			u.Timezone = text("Invalid/Timezone")
		default:
		}
		users[uid] = u
		switch i {
		case 1, 4:
		case 5:
			memberships["tnt_1:"+uid] = sqlc.Membership{TenantID: "tnt_1", UserID: uid, Role: authz.TenantAdmin, Status: "active"}
		default:
			memberships["tnt_1:"+uid] = sqlc.Membership{TenantID: "tnt_1", UserID: uid, Role: authz.Member, Status: "active"}
		}
	}

	db := &egressReqBatchFakeDB{
		rules:          map[string]sqlc.EgressRule{rule.ID: rule},
		securityPolicy: policyJSON,
		tenants: map[string]sqlc.Tenant{
			"tnt_1": {
				ID:              "tnt_1",
				Name:            "Acme",
				Slug:            "acme",
				Status:          domain.TenantActive,
				PlanID:          "pln_1",
				DefaultLocale:   "en",
				DefaultTimezone: "Europe/London",
			},
		},
		plans: map[string]sqlc.Plan{
			"pln_1": {ID: "pln_1", Key: "pro", Name: "Pro"},
		},
		requestersByRule: map[string][]string{rule.ID: requesters},
		users:            users,
		reverseListUsers: true,
		memberships:      memberships,
	}
	return db, expiresAt, expectedRecipientIDs
}

func TestNotifyEgressExpiry_BatchUsers(t *testing.T) {
	t.Run("TenantRuleHideRef20Recipients", func(t *testing.T) {
		db, expiresAt, wantRecipientIDs := buildNotifyExpiry20Fixture(true, false)
		st := &egressReqBatchStore{egressReqBaseStore: egressReqBaseStore{db: db}}
		mailer := &egressReqTestMailer{store: &st.egressReqBaseStore}
		svc := newEgressReqTestService(st, mailer)

		if err := svc.NotifyEgressExpiry(context.Background(), "tnt_1", "egr_exp_1", expiresAt); err != nil {
			t.Fatalf("NotifyEgressExpiry: %v", err)
		}

		if db.listUsersByIDsCalls.Load() != 1 {
			t.Fatalf("ListUsersByIDs calls = %d, want 1", db.listUsersByIDsCalls.Load())
		}
		if db.getUserCalls.Load() != 0 {
			t.Fatalf("GetUser calls = %d, want 0", db.getUserCalls.Load())
		}
		if len(db.listUsersByIDsArgs) != 1 || !slices.Equal(db.listUsersByIDsArgs[0], wantRecipientIDs) {
			t.Fatalf("ListUsersByIDs args = %v, want %v", db.listUsersByIDsArgs, wantRecipientIDs)
		}

		wantNotified := make([]string, 0, 19)
		for _, uid := range wantRecipientIDs {
			if uid != "usr_02" {
				wantNotified = append(wantNotified, uid)
			}
		}
		if len(db.notifications) != 19 || len(mailer.sent) != 19 {
			t.Fatalf("notifications=%d emails=%d, want 19 each", len(db.notifications), len(mailer.sent))
		}
		if mailer.sentDuringTx {
			t.Fatalf("emails must be dispatched post-commit, not inside transaction")
		}
		for i, uid := range wantNotified {
			if db.notifications[i].UserID != uid {
				t.Fatalf("notification[%d].UserID = %q, want %q (ordering mismatch)", i, db.notifications[i].UserID, uid)
			}
			if mailer.sent[i].To != uid+"@example.com" {
				t.Fatalf("mail[%d].To = %q, want %q (ordering mismatch)", i, mailer.sent[i].To, uid+"@example.com")
			}
		}

		keepRef := map[string]bool{"usr_00": true, "usr_01": true, "usr_05": true}
		for _, n := range db.notifications {
			gotRuleID := n.Data["rule_id"]
			if keepRef[n.UserID] && gotRuleID != "egr_exp_1" {
				t.Fatalf("user %s expected rule_id preserved, got data=%v", n.UserID, n.Data)
			}
			if !keepRef[n.UserID] && gotRuleID != "" {
				t.Fatalf("user %s expected rule_id redacted, got data=%v", n.UserID, n.Data)
			}
		}

		if db.getMembershipCalls.Load() != 18 {
			t.Fatalf("GetMembership calls = %d, want 18 (19 existing minus 1 superadmin)", db.getMembershipCalls.Load())
		}

		if !strings.Contains(db.notifications[0].Body, "23:00") {
			t.Fatalf("usr_00 body missing Asia/Shanghai time: %q", db.notifications[0].Body)
		}
		if !strings.Contains(db.notifications[1].Body, "11:00") {
			t.Fatalf("usr_01 body missing America/New_York time: %q", db.notifications[1].Body)
		}
		if !strings.Contains(db.notifications[2].Body, "15:00 UTC") {
			t.Fatalf("usr_03 body missing UTC fallback time: %q", db.notifications[2].Body)
		}
		if !strings.Contains(db.notifications[5].Body, "16:00") {
			t.Fatalf("usr_06 body missing Europe/London default time: %q", db.notifications[5].Body)
		}
	})

	t.Run("ProjectRuleSkipsPolicyAndMembership", func(t *testing.T) {
		db, expiresAt, _ := buildNotifyExpiry20Fixture(true, true)
		st := &egressReqBatchStore{egressReqBaseStore: egressReqBaseStore{db: db}}
		mailer := &egressReqTestMailer{store: &st.egressReqBaseStore}
		svc := newEgressReqTestService(st, mailer)

		if err := svc.NotifyEgressExpiry(context.Background(), "tnt_1", "egr_exp_1", expiresAt); err != nil {
			t.Fatalf("NotifyEgressExpiry: %v", err)
		}
		if db.listUsersByIDsCalls.Load() != 1 || db.getUserCalls.Load() != 0 {
			t.Fatalf("want 1 ListUsersByIDs / 0 GetUser, got %d / %d", db.listUsersByIDsCalls.Load(), db.getUserCalls.Load())
		}
		if db.getPolicyCalls.Load() != 0 || db.getMembershipCalls.Load() != 0 {
			t.Fatalf("project rule must skip policy and membership checks, got policy=%d mem=%d",
				db.getPolicyCalls.Load(), db.getMembershipCalls.Load())
		}
		for _, n := range db.notifications {
			if n.Data["rule_id"] != "egr_exp_1" {
				t.Fatalf("project rule user %s lost rule_id: %v", n.UserID, n.Data)
			}
		}
	})

	t.Run("ListUsersByIDsErrorAbortsWithoutEmails", func(t *testing.T) {
		boom := errors.New("db: ListUsersByIDs failed")
		db, expiresAt, _ := buildNotifyExpiry20Fixture(false, true)
		db.listUsersByIDsErr = boom
		st := &egressReqBatchStore{egressReqBaseStore: egressReqBaseStore{db: db}}
		mailer := &egressReqTestMailer{store: &st.egressReqBaseStore}
		svc := newEgressReqTestService(st, mailer)

		err := svc.NotifyEgressExpiry(context.Background(), "tnt_1", "egr_exp_1", expiresAt)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if db.createNotifCalls.Load() != 0 || len(mailer.sent) != 0 {
			t.Fatalf("expected 0 notifications and 0 emails on error, got notifs=%d mails=%d",
				db.createNotifCalls.Load(), len(mailer.sent))
		}
	})

	t.Run("GetMembershipErrorAbortsWithoutEmails", func(t *testing.T) {
		boom := errors.New("db: GetMembership failed")
		db, expiresAt, _ := buildNotifyExpiry20Fixture(true, false)
		db.getMembershipErrByID = map[string]error{"usr_06": boom}
		st := &egressReqBatchStore{egressReqBaseStore: egressReqBaseStore{db: db}}
		mailer := &egressReqTestMailer{store: &st.egressReqBaseStore}
		svc := newEgressReqTestService(st, mailer)

		err := svc.NotifyEgressExpiry(context.Background(), "tnt_1", "egr_exp_1", expiresAt)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if len(mailer.sent) != 0 {
			t.Fatalf("emails must not be sent when tx fails, got %d", len(mailer.sent))
		}
	})
}

func legacyListRequestsBefore(ctx context.Context, st Store, in EgressRequestListInput) (*EgressRequestPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	beforeAt, beforeID, size, err := pageArgs(in.PageToken, in.PageSize)
	if err != nil {
		return nil, err
	}
	projectID := in.ProjectID
	var out []sqlc.EgressRuleRequest
	page := &EgressRequestPage{}
	err = st.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if projectID == "" {
			if err := authz.CanTenant(p, authz.EgressManage); err != nil {
				return err
			}
		} else if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
			return err
		}
		out, err = q.ListEgressRequests(ctx, sqlc.ListEgressRequestsParams{
			TenantID: sc.TenantID, ProjectID: optText(projectID), Status: optText(in.Status),
			BeforeCreatedAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
		})
		if err != nil {
			return err
		}
		out, page.NextPageToken = paginate(out, size, func(r sqlc.EgressRuleRequest) (time.Time, string) { return r.CreatedAt.Time, r.ID })
		if in.IncludeTotal {
			total, err := q.CountEgressRequests(ctx, sqlc.CountEgressRequestsParams{
				TenantID: sc.TenantID, ProjectID: optText(projectID), Status: optText(in.Status),
			})
			if err != nil {
				return err
			}
			page.Total = &total
		}
		if authz.CanTenant(p, authz.EgressManage) == nil {
			return nil
		}
		hide, err := hideTenantEgressRules(ctx, q, sc.TenantID)
		if err != nil || !hide {
			return err
		}
		project := map[string]bool{}
		for i := range out {
			id := out[i].RuleID
			if !id.Valid {
				continue
			}
			keep, seen := project[id.String]
			if !seen {
				r, err := q.GetEgressRule(ctx, sqlc.GetEgressRuleParams{TenantID: sc.TenantID, ID: id.String})
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				keep = err == nil && r.ProjectID.Valid
				project[id.String] = keep
			}
			if !keep {
				out[i].RuleID = pgtype.Text{}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	page.Items = newEgressRuleRequestViews(out)
	return page, nil
}

func legacyNotifyExpiryBefore(ctx context.Context, svc *EgressService, tenantID, ruleID string, expiresAt time.Time) error {
	var mails []pendingMail
	err := svc.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		r, err := q.GetEgressRule(ctx, sqlc.GetEgressRuleParams{TenantID: tenantID, ID: ruleID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !r.ExpiresAt.Valid || !r.ExpiresAt.Time.Equal(expiresAt) {
			return nil
		}
		view, err := loadView(ctx, q, tenantID)
		if err != nil {
			return err
		}
		recipients := []string{r.CreatedBy}
		if r.Source == "request" {
			requesters, err := q.ListEgressRuleRequesters(ctx, sqlc.ListEgressRuleRequestersParams{TenantID: tenantID, RuleID: text(ruleID)})
			if err != nil {
				return err
			}
			for _, uid := range requesters {
				if uid != r.CreatedBy {
					recipients = append(recipients, uid)
				}
			}
		}
		for _, uid := range recipients {
			u, err := q.GetUser(ctx, uid)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			locale := i18n.Resolve(u.Locale.String, view.DefaultLocale)
			tz := view.DefaultTimezone
			if u.Timezone.Valid && u.Timezone.String != "" {
				tz = u.Timezone.String
			}
			loc, lerr := time.LoadLocation(tz)
			if lerr != nil {
				loc = time.UTC
			}
			data := map[string]any{"Target": ruleTarget(ruleFromRow(r)), "ExpiresAt": expiresAt.In(loc).Format("2006-01-02 15:04 MST")}
			if err := svc.notifyInApp(ctx, q, tenantID, u.ID, locale, "egress_rule_expiring", data, map[string]string{"rule_id": ruleID}); err != nil {
				return err
			}
			mails = append(mails, pendingMail{to: u.Email, locale: locale, key: "egress_rule_expiring", data: data})
		}
		return nil
	})
	if err != nil {
		return err
	}
	svc.sendMails(ctx, mails)
	return nil
}

func BenchmarkEgressRequestsBatch(b *testing.B) {
	const simulatedRTT = time.Millisecond

	b.Run("ListRequests_NonAdmin50RuleIDs/Before_LegacyWithScope", func(b *testing.B) {
		db, _, _ := build50RuleFixture()
		db.skipHistory = true
		st := &egressReqFallbackStore{egressReqBaseStore: egressReqBaseStore{db: db, rttDelay: simulatedRTT, skipHistory: true}}
		ctx := egressReqCtx("tnt_1", "usr_member", authz.Member, false)
		in := EgressRequestListInput{ProjectID: "prj_1", PageSize: 55}

		b.ResetTimer()
		for b.Loop() {
			if _, err := legacyListRequestsBefore(ctx, st, in); err != nil {
				b.Fatalf("legacyListRequestsBefore: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.totalTxs())/float64(b.N), "txs/op")
	})

	b.Run("ListRequests_NonAdmin50RuleIDs/After_WithScopeReadBatch", func(b *testing.B) {
		db, _, _ := build50RuleFixture()
		db.skipHistory = true
		st := &egressReqBatchStore{egressReqBaseStore: egressReqBaseStore{db: db, rttDelay: simulatedRTT, skipHistory: true}}
		svc := newEgressReqTestService(st, nil)
		ctx := egressReqCtx("tnt_1", "usr_member", authz.Member, false)
		in := EgressRequestListInput{ProjectID: "prj_1", PageSize: 55}

		b.ResetTimer()
		for b.Loop() {
			if _, err := svc.ListRequests(ctx, in); err != nil {
				b.Fatalf("ListRequests: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.totalTxs())/float64(b.N), "txs/op")
	})

	b.Run("ListRequests_AdminUnfiltered/Before_LegacyWithScope", func(b *testing.B) {
		db, _, _ := build50RuleFixture()
		db.skipHistory = true
		st := &egressReqFallbackStore{egressReqBaseStore: egressReqBaseStore{db: db, rttDelay: simulatedRTT, skipHistory: true}}
		ctx := egressReqCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
		in := EgressRequestListInput{PageSize: 50, IncludeTotal: true}

		b.ResetTimer()
		for b.Loop() {
			if _, err := legacyListRequestsBefore(ctx, st, in); err != nil {
				b.Fatalf("legacyListRequestsBefore: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.totalTxs())/float64(b.N), "txs/op")
	})

	b.Run("ListRequests_AdminUnfiltered/After_WithScopeReadBatch", func(b *testing.B) {
		db, _, _ := build50RuleFixture()
		db.skipHistory = true
		st := &egressReqBatchStore{egressReqBaseStore: egressReqBaseStore{db: db, rttDelay: simulatedRTT, skipHistory: true}}
		svc := newEgressReqTestService(st, nil)
		ctx := egressReqCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
		in := EgressRequestListInput{PageSize: 50, IncludeTotal: true}

		b.ResetTimer()
		for b.Loop() {
			if _, err := svc.ListRequests(ctx, in); err != nil {
				b.Fatalf("ListRequests: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.totalTxs())/float64(b.N), "txs/op")
	})

	b.Run("NotifyEgressExpiry_20Recipients/Before_GetUserLoop", func(b *testing.B) {
		db, expiresAt, _ := buildNotifyExpiry20Fixture(false, true)
		db.users["usr_02"] = sqlc.User{ID: "usr_02", Email: "usr_02@example.com"}
		db.skipHistory = true
		st := &egressReqFallbackStore{egressReqBaseStore: egressReqBaseStore{db: db, rttDelay: simulatedRTT, skipHistory: true}}
		svc := newEgressReqTestService(st, &egressReqTestMailer{})
		ctx := context.Background()

		b.ResetTimer()
		for b.Loop() {
			if err := legacyNotifyExpiryBefore(ctx, svc, "tnt_1", "egr_exp_1", expiresAt); err != nil {
				b.Fatalf("legacyNotifyExpiryBefore: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(db.getUserCalls.Load()+db.listUsersByIDsCalls.Load())/float64(b.N), "user_queries/op")
		b.ReportMetric(float64(st.totalTxs())/float64(b.N), "txs/op")
	})

	b.Run("NotifyEgressExpiry_20Recipients/After_ListUsersByIDs", func(b *testing.B) {
		db, expiresAt, _ := buildNotifyExpiry20Fixture(false, true)
		db.users["usr_02"] = sqlc.User{ID: "usr_02", Email: "usr_02@example.com"}
		db.skipHistory = true
		st := &egressReqBatchStore{egressReqBaseStore: egressReqBaseStore{db: db, rttDelay: simulatedRTT, skipHistory: true}}
		svc := newEgressReqTestService(st, &egressReqTestMailer{})
		ctx := context.Background()

		b.ResetTimer()
		for b.Loop() {
			if err := svc.NotifyEgressExpiry(ctx, "tnt_1", "egr_exp_1", expiresAt); err != nil {
				b.Fatalf("NotifyEgressExpiry: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(db.getUserCalls.Load()+db.listUsersByIDsCalls.Load())/float64(b.N), "user_queries/op")
		b.ReportMetric(float64(st.totalTxs())/float64(b.N), "txs/op")
	})
}
