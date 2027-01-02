package service

import (
	"cmp"
	"context"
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
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type egressListRulesRows struct {
	rows    []sqlc.EgressRule
	idx     int
	rowsErr error
}

func (*egressListRulesRows) Close()                                       {}
func (r *egressListRulesRows) Err() error                                 { return r.rowsErr }
func (*egressListRulesRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*egressListRulesRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*egressListRulesRows) RawValues() [][]byte                          { return nil }
func (*egressListRulesRows) Conn() *pgx.Conn                              { return nil }
func (*egressListRulesRows) TypeMap() *pgtype.Map                         { return nil }
func (*egressListRulesRows) Values() ([]any, error)                       { return nil, nil }

func (r *egressListRulesRows) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}

func (r *egressListRulesRows) Scan(dest ...any) error {
	return scanStructFields(r.rows[r.idx], dest...)
}

type egressListRulesFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	projects       map[string]sqlc.Project
	projectRoles   map[string]string
	rules          []sqlc.EgressRule
	securityPolicy []byte

	getProjectErr        error
	getProjectRoleErr    error
	listRulesErr         error
	listRulesRowsErr     error
	getSecurityPolicyErr error

	queryOrder      []string
	listRulesParams []sqlc.ListEgressRulesParams

	queries             atomic.Int64
	getProjectCalls     atomic.Int64
	getProjectRoleCalls atomic.Int64
	listRulesCalls      atomic.Int64
	getPolicyCalls      atomic.Int64
}

func (d *egressListRulesFakeDB) record(name string) {
	d.queries.Add(1)
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.queryOrder = append(d.queryOrder, name)
	d.mu.Unlock()
}

func (d *egressListRulesFakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in egressListRulesFakeDB: %s", query)
}

func (d *egressListRulesFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.Contains(query, "-- name: ListEgressRules :many") {
		d.record("ListEgressRules")
		d.listRulesCalls.Add(1)
		if len(args) != 3 {
			return nil, fmt.Errorf("ListEgressRules: got %d args, want 3", len(args))
		}
		param := sqlc.ListEgressRulesParams{
			TenantID:        args[0].(string),
			ProjectID:       args[1].(pgtype.Text),
			IncludeProjects: args[2].(bool),
		}
		if !d.skipHistory {
			d.mu.Lock()
			d.listRulesParams = append(d.listRulesParams, param)
			d.mu.Unlock()
		}
		if d.listRulesErr != nil {
			return nil, d.listRulesErr
		}
		out := make([]sqlc.EgressRule, 0, len(d.rules))
		for _, r := range d.rules {
			if r.TenantID != param.TenantID {
				continue
			}
			matches := !r.ProjectID.Valid ||
				(param.ProjectID.Valid && r.ProjectID.String == param.ProjectID.String) ||
				param.IncludeProjects
			if !matches {
				continue
			}
			out = append(out, r)
		}
		slices.SortFunc(out, func(a, b sqlc.EgressRule) int {
			if a.ProjectID.Valid != b.ProjectID.Valid {
				if !a.ProjectID.Valid {
					return -1
				}
				return 1
			}
			if a.ProjectID.Valid {
				if c := cmp.Compare(a.ProjectID.String, b.ProjectID.String); c != 0 {
					return c
				}
			}
			if !a.CreatedAt.Time.Equal(b.CreatedAt.Time) {
				if a.CreatedAt.Time.Before(b.CreatedAt.Time) {
					return -1
				}
				return 1
			}
			return cmp.Compare(a.ID, b.ID)
		})
		return &egressListRulesRows{rows: out, idx: -1, rowsErr: d.listRulesRowsErr}, nil
	}
	d.queries.Add(1)
	return nil, fmt.Errorf("unexpected Query in egressListRulesFakeDB: %s", query)
}

func (d *egressListRulesFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return errRow{err: err}
	}
	switch {
	case strings.Contains(query, "-- name: GetProject :one"):
		d.record("GetProject")
		d.getProjectCalls.Add(1)
		if d.getProjectErr != nil {
			return errRow{err: d.getProjectErr}
		}
		tenantID, projectID := args[0].(string), args[1].(string)
		if p, ok := d.projects[projectID]; ok && p.TenantID == tenantID {
			return funcRow{scan: func(dest ...any) error { return scanStructFields(p, dest...) }}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(query, "-- name: GetProjectMemberRole :one"):
		d.record("GetProjectMemberRole")
		d.getProjectRoleCalls.Add(1)
		if d.getProjectRoleErr != nil {
			return errRow{err: d.getProjectRoleErr}
		}
		tenantID, projectID, userID := args[0].(string), args[1].(string), args[2].(string)
		if role, ok := d.projectRoles[tenantID+":"+projectID+":"+userID]; ok {
			return funcRow{scan: func(dest ...any) error {
				*dest[0].(*string) = role
				return nil
			}}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(query, "-- name: GetTenantSecurityPolicy :one"):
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

	default:
		d.queries.Add(1)
		return errRow{err: fmt.Errorf("unexpected QueryRow in egressListRulesFakeDB: %s", query)}
	}
}

type egressListRulesBaseStore struct {
	db          *egressListRulesFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu               sync.Mutex
	withScopeScopes  []store.Scope
	batchScopes      []store.Scope
	batchStepCounts  []int
	batchQueryCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	readOnlyTxs    atomic.Int64
	readWriteTxs   atomic.Int64
	readRTTs       atomic.Int64
	writeRTTs      atomic.Int64
}

func (s *egressListRulesBaseStore) totalRTTs() int64 {
	return s.readRTTs.Load() + s.writeRTTs.Load()
}

func (s *egressListRulesBaseStore) addRTT(scope store.Scope, n int64) {
	if scope.ReadOnly {
		s.readRTTs.Add(n)
	} else {
		s.writeRTTs.Add(n)
	}
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *egressListRulesBaseStore) recordTxMode(scope store.Scope) {
	if scope.ReadOnly {
		s.readOnlyTxs.Add(1)
		return
	}
	s.readWriteTxs.Add(1)
}

func (s *egressListRulesBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *egressListRulesBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *egressListRulesBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	s.recordTxMode(scope)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(scope, 1)
	err := fn(sqlc.New(&storetest.CountingDBTX{
		DB:     s.db,
		OnCall: func() { s.addRTT(scope, 1) },
	}))
	s.addRTT(scope, 1)
	return err
}

func (s *egressListRulesBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error { return fn(q, nil) })
}

type egressListRulesFallbackStore struct {
	egressListRulesBaseStore
}

type egressListRulesBatchStore struct {
	egressListRulesBaseStore
}

func (s *egressListRulesBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	return storetest.RunReadBatch(s.db, func(captured []storetest.CapturedQuery) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		s.batchCalls.Add(1)
		s.recordTxMode(scope)
		if !s.skipHistory {
			s.mu.Lock()
			s.batchScopes = append(s.batchScopes, scope)
			s.batchStepCounts = append(s.batchStepCounts, len(steps))
			s.batchQueryCounts = append(s.batchQueryCounts, len(captured))
			s.mu.Unlock()
		}
		s.addRTT(scope, 1)
		return nil
	}, steps...)
}

type egressListRulesStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *egressListRulesFakeDB) (Store, *egressListRulesBaseStore)
}

func egressListRulesStoreModes() []egressListRulesStoreMode {
	return []egressListRulesStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *egressListRulesFakeDB) (Store, *egressListRulesBaseStore) {
				st := &egressListRulesBatchStore{egressListRulesBaseStore: egressListRulesBaseStore{db: db}}
				return st, &st.egressListRulesBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *egressListRulesFakeDB) (Store, *egressListRulesBaseStore) {
				st := &egressListRulesFallbackStore{egressListRulesBaseStore: egressListRulesBaseStore{db: db}}
				return st, &st.egressListRulesBaseStore
			},
		},
	}
}

func egressListRulesCtx(tenantID, userID, role string, superAdmin bool) context.Context {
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

func newEgressListRulesTestService(st Store) *EgressService {
	return NewEgressService(st, nil, nil, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func sampleEgressListRulesDB(hideTenant bool) *egressListRulesFakeDB {
	base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	exp := base.Add(24 * time.Hour)
	policy := []byte(`{"hide_tenant_egress_rules":false}`)
	if hideTenant {
		policy = []byte(`{"hide_tenant_egress_rules":true}`)
	}
	return &egressListRulesFakeDB{
		projects: map[string]sqlc.Project{
			"prj_1":     {ID: "prj_1", TenantID: "tnt_1", Name: "Alpha", Status: domain.ProjectActive},
			"prj_2":     {ID: "prj_2", TenantID: "tnt_1", Name: "Beta", Status: domain.ProjectActive},
			"prj_empty": {ID: "prj_empty", TenantID: "tnt_1", Name: "Empty", Status: domain.ProjectActive},
			"prj_other": {ID: "prj_other", TenantID: "tnt_2", Name: "Other", Status: domain.ProjectActive},
		},
		projectRoles: map[string]string{
			"tnt_1:prj_1:usr_member":       authz.ProjectMember,
			"tnt_1:prj_1:usr_proj_admin":   authz.ProjectAdmin,
			"tnt_1:prj_1:usr_auditor":      authz.ProjectMember,
			"tnt_1:prj_1:usr_unknown_role": "viewer",
			"tnt_1:prj_empty:usr_member":   authz.ProjectMember,
		},
		securityPolicy: policy,
		rules: []sqlc.EgressRule{
			{
				ID: "egr_tenant_1", TenantID: "tnt_1", Domain: "registry.npmjs.org", Ports: []int32{443},
				Action: "allow", Description: "tenant npm", Source: "manual", CreatedBy: "usr_admin",
				CreatedAt: ts(base),
			},
			{
				ID: "egr_tenant_2", TenantID: "tnt_1", Cidr: "10.0.0.0/8", Ports: []int32{443},
				Action: "allow", Description: "tenant private", Source: "manual", CreatedBy: "usr_admin",
				ExpiresAt: ts(exp), CreatedAt: ts(base.Add(time.Minute)),
			},
			{
				ID: "egr_prj1_1", TenantID: "tnt_1", ProjectID: text("prj_1"), Domain: "api.alpha.example.com", Ports: []int32{443},
				Action: "allow", Description: "alpha api", Source: "manual", CreatedBy: "usr_proj_admin",
				CreatedAt: ts(base.Add(2 * time.Minute)),
			},
			{
				ID: "egr_prj1_2", TenantID: "tnt_1", ProjectID: text("prj_1"), Domain: "blocked.alpha.example.com", Ports: []int32{80, 443},
				Action: "deny", Description: "alpha deny", Source: "request", CreatedBy: "usr_admin",
				CreatedAt: ts(base.Add(3 * time.Minute)),
			},
			{
				ID: "egr_prj2_1", TenantID: "tnt_1", ProjectID: text("prj_2"), Domain: "api.beta.example.com", Ports: []int32{443},
				Action: "allow", Description: "beta api", Source: "manual", CreatedBy: "usr_admin",
				CreatedAt: ts(base.Add(4 * time.Minute)),
			},
			{
				ID: "egr_other_tenant", TenantID: "tnt_2", Domain: "other.example.com", Ports: []int32{443},
				Action: "allow", Description: "other tenant", Source: "manual", CreatedBy: "usr_other",
				CreatedAt: ts(base.Add(5 * time.Minute)),
			},
		},
	}
}

func runLegacyListEgressRules(ctx context.Context, st Store, projectID string) ([]EgressRuleView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var out []sqlc.EgressRule
	err = st.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		arg := sqlc.ListEgressRulesParams{TenantID: sc.TenantID}
		if projectID == "" {
			if err := authz.CanTenant(p, authz.EgressManage); err != nil {
				return err
			}
			arg.IncludeProjects = true
		} else {
			if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
				return err
			}
			arg.ProjectID = text(projectID)
		}
		if out, err = q.ListEgressRules(ctx, arg); err != nil || projectID == "" || authz.CanTenant(p, authz.EgressManage) == nil {
			return err
		}
		hide, err := hideTenantEgressRules(ctx, q, sc.TenantID)
		if err != nil || !hide {
			return err
		}
		out = slices.DeleteFunc(out, func(r sqlc.EgressRule) bool { return !r.ProjectID.Valid })
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list egress rules: %w", err)
	}
	return newEgressRuleViews(out), nil
}

func egressRuleIDs(views []EgressRuleView) []string {
	ids := make([]string, len(views))
	for i, v := range views {
		ids[i] = v.ID
	}
	return ids
}

func TestEgressListRulesReadBatch_ParityAndRTTs(t *testing.T) {
	cases := []struct {
		name               string
		ctx                context.Context
		projectID          string
		hideTenant         bool
		wantIDs            []string
		wantParam          sqlc.ListEgressRulesParams
		wantQueryOrder     []string
		wantBatchCalls     int64
		wantBatchSteps     []int
		wantBatchScopes    []store.Scope
		wantFallbackCalls  int64
		wantFallbackScopes []store.Scope
		wantLegacyRWRTTs   int64
	}{
		{
			name:       "tenant_admin_unfiltered_hide_true",
			ctx:        egressListRulesCtx("tnt_1", "usr_admin", authz.TenantAdmin, false),
			projectID:  "",
			hideTenant: true,
			wantIDs:    []string{"egr_tenant_1", "egr_tenant_2", "egr_prj1_1", "egr_prj1_2", "egr_prj2_1"},
			wantParam:  sqlc.ListEgressRulesParams{TenantID: "tnt_1", IncludeProjects: true},
			wantQueryOrder: []string{
				"ListEgressRules",
			},
			wantBatchCalls: 1,
			wantBatchSteps: []int{1},
			wantBatchScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true, RepeatableRead: true},
			},
			wantFallbackCalls: 1,
			wantFallbackScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true, RepeatableRead: true},
			},
			wantLegacyRWRTTs: 3,
		},
		{
			name:       "super_admin_unfiltered",
			ctx:        egressListRulesCtx("tnt_1", "usr_super", "", true),
			projectID:  "",
			hideTenant: true,
			wantIDs:    []string{"egr_tenant_1", "egr_tenant_2", "egr_prj1_1", "egr_prj1_2", "egr_prj2_1"},
			wantParam:  sqlc.ListEgressRulesParams{TenantID: "tnt_1", IncludeProjects: true},
			wantQueryOrder: []string{
				"ListEgressRules",
			},
			wantBatchCalls: 1,
			wantBatchSteps: []int{1},
			wantBatchScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_super", ReadOnly: true, RepeatableRead: true},
			},
			wantFallbackCalls: 1,
			wantFallbackScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_super", ReadOnly: true, RepeatableRead: true},
			},
			wantLegacyRWRTTs: 3,
		},
		{
			name:       "tenant_admin_project_filtered_hide_true_skips_policy",
			ctx:        egressListRulesCtx("tnt_1", "usr_admin", authz.TenantAdmin, false),
			projectID:  "prj_1",
			hideTenant: true,
			wantIDs:    []string{"egr_tenant_1", "egr_tenant_2", "egr_prj1_1", "egr_prj1_2"},
			wantParam:  sqlc.ListEgressRulesParams{TenantID: "tnt_1", ProjectID: text("prj_1")},
			wantQueryOrder: []string{
				"GetProject", "GetProjectMemberRole", "ListEgressRules",
			},
			wantBatchCalls: 2,
			wantBatchSteps: []int{2, 1},
			wantBatchScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true},
				{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true, RepeatableRead: true},
			},
			wantFallbackCalls: 2,
			wantFallbackScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true},
				{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true, RepeatableRead: true},
			},
			wantLegacyRWRTTs: 5,
		},
		{
			name:       "super_admin_project_filtered_hide_true_skips_policy",
			ctx:        egressListRulesCtx("tnt_1", "usr_super", "", true),
			projectID:  "prj_1",
			hideTenant: true,
			wantIDs:    []string{"egr_tenant_1", "egr_tenant_2", "egr_prj1_1", "egr_prj1_2"},
			wantParam:  sqlc.ListEgressRulesParams{TenantID: "tnt_1", ProjectID: text("prj_1")},
			wantQueryOrder: []string{
				"GetProject", "GetProjectMemberRole", "ListEgressRules",
			},
			wantBatchCalls: 2,
			wantBatchSteps: []int{2, 1},
			wantBatchScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_super", ReadOnly: true},
				{TenantID: "tnt_1", UserID: "usr_super", ReadOnly: true, RepeatableRead: true},
			},
			wantFallbackCalls: 2,
			wantFallbackScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_super", ReadOnly: true},
				{TenantID: "tnt_1", UserID: "usr_super", ReadOnly: true, RepeatableRead: true},
			},
			wantLegacyRWRTTs: 5,
		},
		{
			name:       "non_admin_member_visible_project_hide_false",
			ctx:        egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID:  "prj_1",
			hideTenant: false,
			wantIDs:    []string{"egr_tenant_1", "egr_tenant_2", "egr_prj1_1", "egr_prj1_2"},
			wantParam:  sqlc.ListEgressRulesParams{TenantID: "tnt_1", ProjectID: text("prj_1")},
			wantQueryOrder: []string{
				"GetProject", "GetProjectMemberRole", "ListEgressRules", "GetTenantSecurityPolicy",
			},
			wantBatchCalls: 2,
			wantBatchSteps: []int{2, 2},
			wantBatchScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true},
				{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true, RepeatableRead: true},
			},
			wantFallbackCalls: 2,
			wantFallbackScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true},
				{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true, RepeatableRead: true},
			},
			wantLegacyRWRTTs: 6,
		},
		{
			name:       "non_admin_member_visible_project_hide_true",
			ctx:        egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID:  "prj_1",
			hideTenant: true,
			wantIDs:    []string{"egr_prj1_1", "egr_prj1_2"},
			wantParam:  sqlc.ListEgressRulesParams{TenantID: "tnt_1", ProjectID: text("prj_1")},
			wantQueryOrder: []string{
				"GetProject", "GetProjectMemberRole", "ListEgressRules", "GetTenantSecurityPolicy",
			},
			wantBatchCalls: 2,
			wantBatchSteps: []int{2, 2},
			wantBatchScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true},
				{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true, RepeatableRead: true},
			},
			wantFallbackCalls: 2,
			wantFallbackScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true},
				{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true, RepeatableRead: true},
			},
			wantLegacyRWRTTs: 6,
		},
		{
			name:       "non_admin_project_admin_visible_project_hide_true",
			ctx:        egressListRulesCtx("tnt_1", "usr_proj_admin", authz.Member, false),
			projectID:  "prj_1",
			hideTenant: true,
			wantIDs:    []string{"egr_prj1_1", "egr_prj1_2"},
			wantParam:  sqlc.ListEgressRulesParams{TenantID: "tnt_1", ProjectID: text("prj_1")},
			wantQueryOrder: []string{
				"GetProject", "GetProjectMemberRole", "ListEgressRules", "GetTenantSecurityPolicy",
			},
			wantBatchCalls: 2,
			wantBatchSteps: []int{2, 2},
			wantBatchScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_proj_admin", ReadOnly: true},
				{TenantID: "tnt_1", UserID: "usr_proj_admin", ReadOnly: true, RepeatableRead: true},
			},
			wantFallbackCalls: 2,
			wantFallbackScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_proj_admin", ReadOnly: true},
				{TenantID: "tnt_1", UserID: "usr_proj_admin", ReadOnly: true, RepeatableRead: true},
			},
			wantLegacyRWRTTs: 6,
		},
		{
			name:       "non_admin_visible_project_all_hidden_empty_slice",
			ctx:        egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID:  "prj_empty",
			hideTenant: true,
			wantIDs:    []string{},
			wantParam:  sqlc.ListEgressRulesParams{TenantID: "tnt_1", ProjectID: text("prj_empty")},
			wantQueryOrder: []string{
				"GetProject", "GetProjectMemberRole", "ListEgressRules", "GetTenantSecurityPolicy",
			},
			wantBatchCalls: 2,
			wantBatchSteps: []int{2, 2},
			wantBatchScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true},
				{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true, RepeatableRead: true},
			},
			wantFallbackCalls: 2,
			wantFallbackScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true},
				{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true, RepeatableRead: true},
			},
			wantLegacyRWRTTs: 6,
		},
		{
			name:       "auditor_visible_project_hide_true",
			ctx:        egressListRulesCtx("tnt_1", "usr_auditor", authz.Auditor, false),
			projectID:  "prj_1",
			hideTenant: true,
			wantIDs:    []string{"egr_prj1_1", "egr_prj1_2"},
			wantParam:  sqlc.ListEgressRulesParams{TenantID: "tnt_1", ProjectID: text("prj_1")},
			wantQueryOrder: []string{
				"GetProject", "GetProjectMemberRole", "ListEgressRules", "GetTenantSecurityPolicy",
			},
			wantBatchCalls: 2,
			wantBatchSteps: []int{2, 2},
			wantBatchScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_auditor", ReadOnly: true},
				{TenantID: "tnt_1", UserID: "usr_auditor", ReadOnly: true, RepeatableRead: true},
			},
			wantFallbackCalls: 2,
			wantFallbackScopes: []store.Scope{
				{TenantID: "tnt_1", UserID: "usr_auditor", ReadOnly: true},
				{TenantID: "tnt_1", UserID: "usr_auditor", ReadOnly: true, RepeatableRead: true},
			},
			wantLegacyRWRTTs: 6,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			legacyDB := sampleEgressListRulesDB(tc.hideTenant)
			legacyStore := &egressListRulesFallbackStore{egressListRulesBaseStore: egressListRulesBaseStore{db: legacyDB}}
			wantViews, err := runLegacyListEgressRules(tc.ctx, legacyStore, tc.projectID)
			if err != nil {
				t.Fatalf("legacy ListRules: %v", err)
			}
			if legacyStore.writeRTTs.Load() != tc.wantLegacyRWRTTs || legacyStore.readRTTs.Load() != 0 {
				t.Fatalf("legacy RTTs = rw:%d ro:%d, want rw:%d ro:0",
					legacyStore.writeRTTs.Load(), legacyStore.readRTTs.Load(), tc.wantLegacyRWRTTs)
			}
			if !slices.Equal(egressRuleIDs(wantViews), tc.wantIDs) {
				t.Fatalf("legacy IDs = %v, want %v", egressRuleIDs(wantViews), tc.wantIDs)
			}

			for _, mode := range egressListRulesStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := sampleEgressListRulesDB(tc.hideTenant)
					st, base := mode.make(db)
					svc := newEgressListRulesTestService(st)

					got, err := svc.ListRules(tc.ctx, tc.projectID)
					if err != nil {
						t.Fatalf("ListRules(%s): %v", mode.name, err)
					}
					if !reflect.DeepEqual(got, wantViews) {
						t.Fatalf("views mismatch vs legacy:\n got=%#v\nwant=%#v", got, wantViews)
					}
					if got == nil {
						t.Fatal("expected non-nil []EgressRuleView slice")
					}
					if !slices.Equal(db.queryOrder, tc.wantQueryOrder) {
						t.Fatalf("query order = %v, want %v", db.queryOrder, tc.wantQueryOrder)
					}
					if len(db.listRulesParams) != 1 || db.listRulesParams[0] != tc.wantParam {
						t.Fatalf("ListEgressRules params = %+v, want [%+v]", db.listRulesParams, tc.wantParam)
					}
					if base.readWriteTxs.Load() != 0 || base.writeRTTs.Load() != 0 {
						t.Fatalf("must not open RW tx: rwTx=%d rwRTTs=%d", base.readWriteTxs.Load(), base.writeRTTs.Load())
					}

					if mode.usesBatch {
						if base.batchCalls.Load() != tc.wantBatchCalls || base.withScopeCalls.Load() != 0 {
							t.Fatalf("batch=%d withScope=%d, want %d/0",
								base.batchCalls.Load(), base.withScopeCalls.Load(), tc.wantBatchCalls)
						}
						if base.readRTTs.Load() != tc.wantBatchCalls {
							t.Fatalf("RO RTTs = %d, want %d", base.readRTTs.Load(), tc.wantBatchCalls)
						}
						if !slices.Equal(base.batchStepCounts, tc.wantBatchSteps) {
							t.Fatalf("batch step counts = %v, want %v", base.batchStepCounts, tc.wantBatchSteps)
						}
						if !slices.Equal(base.batchScopes, tc.wantBatchScopes) {
							t.Fatalf("batch scopes = %+v, want %+v", base.batchScopes, tc.wantBatchScopes)
						}
					} else {
						if base.withScopeCalls.Load() != tc.wantFallbackCalls || base.batchCalls.Load() != 0 {
							t.Fatalf("fallback withScope=%d batch=%d, want %d/0",
								base.withScopeCalls.Load(), base.batchCalls.Load(), tc.wantFallbackCalls)
						}
						if !slices.Equal(base.withScopeScopes, tc.wantFallbackScopes) {
							t.Fatalf("fallback scopes = %+v, want %+v", base.withScopeScopes, tc.wantFallbackScopes)
						}
					}
				})
			}
		})
	}
}

func TestEgressListRulesReadBatch_AuthBoundariesAndZeroRuleQueries(t *testing.T) {
	cases := []struct {
		name               string
		ctx                context.Context
		projectID          string
		hideTenant         bool
		wantErrCode        errs.Code
		wantBatchRTTs      int64
		wantAuthBatchQ     int64
		wantAuthFallbackQ  int64
		wantZeroStoreCalls bool
	}{
		{
			name:               "missing_identity_and_tenant_scope_pre_db",
			ctx:                context.Background(),
			projectID:          "",
			hideTenant:         false,
			wantErrCode:        errs.CodeInternal,
			wantZeroStoreCalls: true,
		},
		{
			name:               "missing_tenant_scope_pre_db",
			ctx:                auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"}),
			projectID:          "",
			hideTenant:         false,
			wantErrCode:        errs.CodeInternal,
			wantZeroStoreCalls: true,
		},
		{
			name:               "missing_identity_with_tenant_scope_pre_db",
			ctx:                tenant.With(context.Background(), tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin, Status: domain.TenantActive}),
			projectID:          "",
			hideTenant:         false,
			wantErrCode:        errs.CodeInternal,
			wantZeroStoreCalls: true,
		},
		{
			name:               "non_admin_unfiltered_hide_false_pre_db",
			ctx:                egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID:          "",
			hideTenant:         false,
			wantErrCode:        errs.CodePermissionDenied,
			wantZeroStoreCalls: true,
		},
		{
			name:               "non_admin_unfiltered_hide_true_pre_db",
			ctx:                egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID:          "",
			hideTenant:         true,
			wantErrCode:        errs.CodePermissionDenied,
			wantZeroStoreCalls: true,
		},
		{
			name:               "auditor_unfiltered_hide_true_pre_db",
			ctx:                egressListRulesCtx("tnt_1", "usr_auditor", authz.Auditor, false),
			projectID:          "",
			hideTenant:         true,
			wantErrCode:        errs.CodePermissionDenied,
			wantZeroStoreCalls: true,
		},
		{
			name:               "outsider_unfiltered_pre_db",
			ctx:                egressListRulesCtx("tnt_1", "usr_outsider", "", false),
			projectID:          "",
			hideTenant:         false,
			wantErrCode:        errs.CodeNotFound,
			wantZeroStoreCalls: true,
		},
		{
			name:              "non_admin_hidden_project_no_membership",
			ctx:               egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID:         "prj_2",
			hideTenant:        true,
			wantErrCode:       errs.CodeNotFound,
			wantBatchRTTs:     1,
			wantAuthBatchQ:    2,
			wantAuthFallbackQ: 2,
		},
		{
			name:              "auditor_hidden_project_no_membership",
			ctx:               egressListRulesCtx("tnt_1", "usr_auditor", authz.Auditor, false),
			projectID:         "prj_2",
			hideTenant:        false,
			wantErrCode:       errs.CodeNotFound,
			wantBatchRTTs:     1,
			wantAuthBatchQ:    2,
			wantAuthFallbackQ: 2,
		},
		{
			name:              "outsider_hidden_project",
			ctx:               egressListRulesCtx("tnt_1", "usr_outsider", "", false),
			projectID:         "prj_1",
			hideTenant:        false,
			wantErrCode:       errs.CodeNotFound,
			wantBatchRTTs:     1,
			wantAuthBatchQ:    2,
			wantAuthFallbackQ: 2,
		},
		{
			name:              "non_admin_unknown_project_role_permission_denied",
			ctx:               egressListRulesCtx("tnt_1", "usr_unknown_role", authz.Member, false),
			projectID:         "prj_1",
			hideTenant:        true,
			wantErrCode:       errs.CodePermissionDenied,
			wantBatchRTTs:     1,
			wantAuthBatchQ:    2,
			wantAuthFallbackQ: 2,
		},
		{
			name:              "non_admin_missing_project",
			ctx:               egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID:         "prj_missing",
			hideTenant:        true,
			wantErrCode:       errs.CodeNotFound,
			wantBatchRTTs:     1,
			wantAuthBatchQ:    1,
			wantAuthFallbackQ: 1,
		},
		{
			name:              "tenant_admin_missing_project",
			ctx:               egressListRulesCtx("tnt_1", "usr_admin", authz.TenantAdmin, false),
			projectID:         "prj_missing",
			hideTenant:        false,
			wantErrCode:       errs.CodeNotFound,
			wantBatchRTTs:     1,
			wantAuthBatchQ:    1,
			wantAuthFallbackQ: 1,
		},
		{
			name:              "super_admin_missing_project",
			ctx:               egressListRulesCtx("tnt_1", "usr_super", "", true),
			projectID:         "prj_missing",
			hideTenant:        false,
			wantErrCode:       errs.CodeNotFound,
			wantBatchRTTs:     1,
			wantAuthBatchQ:    1,
			wantAuthFallbackQ: 1,
		},
		{
			name:              "cross_tenant_project_id_not_found",
			ctx:               egressListRulesCtx("tnt_1", "usr_admin", authz.TenantAdmin, false),
			projectID:         "prj_other",
			hideTenant:        false,
			wantErrCode:       errs.CodeNotFound,
			wantBatchRTTs:     1,
			wantAuthBatchQ:    1,
			wantAuthFallbackQ: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			legacyDB := sampleEgressListRulesDB(tc.hideTenant)
			legacyStore := &egressListRulesFallbackStore{egressListRulesBaseStore: egressListRulesBaseStore{db: legacyDB}}
			_, legacyErr := runLegacyListEgressRules(tc.ctx, legacyStore, tc.projectID)
			if legacyErr == nil {
				t.Fatal("expected legacy error, got nil")
			}

			for _, mode := range egressListRulesStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := sampleEgressListRulesDB(tc.hideTenant)
					st, base := mode.make(db)
					svc := newEgressListRulesTestService(st)

					got, err := svc.ListRules(tc.ctx, tc.projectID)
					if err == nil {
						t.Fatalf("expected error, got views=%+v", got)
					}
					if got != nil {
						t.Fatalf("expected nil views on error, got %+v", got)
					}
					if errs.From(err).Code != tc.wantErrCode {
						t.Fatalf("err=%v code=%s, want %s", err, errs.From(err).Code, tc.wantErrCode)
					}
					if err.Error() != legacyErr.Error() {
						t.Fatalf("error parity mismatch:\n got=%q\nwant=%q", err.Error(), legacyErr.Error())
					}
					if db.listRulesCalls.Load() != 0 || db.getPolicyCalls.Load() != 0 {
						t.Fatalf("must issue 0 rule and 0 policy queries on auth/missing failure, got list=%d policy=%d",
							db.listRulesCalls.Load(), db.getPolicyCalls.Load())
					}
					if base.readWriteTxs.Load() != 0 || base.writeRTTs.Load() != 0 {
						t.Fatalf("must not open RW tx: rwTx=%d rwRTTs=%d", base.readWriteTxs.Load(), base.writeRTTs.Load())
					}

					if tc.wantZeroStoreCalls {
						if db.queries.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || base.totalRTTs() != 0 {
							t.Fatalf("expected 0 DB/store calls pre-DB, got queries=%d batch=%d withScope=%d rtts=%d",
								db.queries.Load(), base.batchCalls.Load(), base.withScopeCalls.Load(), base.totalRTTs())
						}
						return
					}

					gotAuthQ := db.getProjectCalls.Load() + db.getProjectRoleCalls.Load()
					if mode.usesBatch {
						if gotAuthQ != tc.wantAuthBatchQ {
							t.Fatalf("batch auth queries = %d, want %d", gotAuthQ, tc.wantAuthBatchQ)
						}
						if base.batchCalls.Load() != tc.wantBatchRTTs || base.readRTTs.Load() != tc.wantBatchRTTs {
							t.Fatalf("batch calls=%d roRTTs=%d, want %d",
								base.batchCalls.Load(), base.readRTTs.Load(), tc.wantBatchRTTs)
						}
					} else if gotAuthQ != tc.wantAuthFallbackQ {
						t.Fatalf("fallback auth queries = %d, want %d", gotAuthQ, tc.wantAuthFallbackQ)
					}
				})
			}
		})
	}
}

func TestEgressListRulesReadBatch_DBErrorsAndPrecedence(t *testing.T) {
	errProject := errors.New("db: get project failed")
	errRole := errors.New("db: get project member role failed")
	errList := errors.New("db: list egress rules failed")
	errRows := errors.New("db: list egress rules rows scan failed")
	errPolicy := errors.New("db: get tenant security policy failed")

	cases := []struct {
		name           string
		ctx            context.Context
		projectID      string
		mutate         func(db *egressListRulesFakeDB)
		wantErrIs      error
		wantSubs       string
		wantZeroRules  bool
		wantZeroPolicy bool
	}{
		{
			name:      "get_project_db_error_beats_role_error_zero_rule_queries",
			ctx:       egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID: "prj_1",
			mutate: func(db *egressListRulesFakeDB) {
				db.getProjectErr = errProject
				db.getProjectRoleErr = errRole
			},
			wantErrIs:      errProject,
			wantZeroRules:  true,
			wantZeroPolicy: true,
		},
		{
			name:      "get_project_role_db_error_non_admin_zero_rule_queries",
			ctx:       egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID: "prj_1",
			mutate: func(db *egressListRulesFakeDB) {
				db.getProjectRoleErr = errRole
			},
			wantErrIs:      errRole,
			wantZeroRules:  true,
			wantZeroPolicy: true,
		},
		{
			name:      "get_project_role_db_error_admin_zero_rule_queries",
			ctx:       egressListRulesCtx("tnt_1", "usr_admin", authz.TenantAdmin, false),
			projectID: "prj_1",
			mutate: func(db *egressListRulesFakeDB) {
				db.getProjectRoleErr = errRole
			},
			wantErrIs:      errRole,
			wantZeroRules:  true,
			wantZeroPolicy: true,
		},
		{
			name:      "list_rules_db_error_admin_unfiltered",
			ctx:       egressListRulesCtx("tnt_1", "usr_admin", authz.TenantAdmin, false),
			projectID: "",
			mutate: func(db *egressListRulesFakeDB) {
				db.listRulesErr = errList
			},
			wantErrIs:      errList,
			wantZeroPolicy: true,
		},
		{
			name:      "list_rules_db_error_admin_project_filtered",
			ctx:       egressListRulesCtx("tnt_1", "usr_admin", authz.TenantAdmin, false),
			projectID: "prj_1",
			mutate: func(db *egressListRulesFakeDB) {
				db.listRulesErr = errList
			},
			wantErrIs:      errList,
			wantZeroPolicy: true,
		},
		{
			name:      "list_rules_db_error_beats_policy_error_for_non_admin",
			ctx:       egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID: "prj_1",
			mutate: func(db *egressListRulesFakeDB) {
				db.listRulesErr = errList
				db.getSecurityPolicyErr = errPolicy
			},
			wantErrIs: errList,
		},
		{
			name:      "list_rules_rows_err_propagates",
			ctx:       egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID: "prj_1",
			mutate: func(db *egressListRulesFakeDB) {
				db.listRulesRowsErr = errRows
			},
			wantErrIs: errRows,
		},
		{
			name:      "security_policy_db_error_fails_closed_for_non_admin",
			ctx:       egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID: "prj_1",
			mutate: func(db *egressListRulesFakeDB) {
				db.getSecurityPolicyErr = errPolicy
			},
			wantErrIs: errPolicy,
		},
		{
			name:      "security_policy_corrupt_json_fails_closed_for_non_admin",
			ctx:       egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID: "prj_1",
			mutate: func(db *egressListRulesFakeDB) {
				db.securityPolicy = []byte(`{not-json`)
			},
			wantSubs: "decode security policy",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			legacyDB := sampleEgressListRulesDB(true)
			tc.mutate(legacyDB)
			legacyStore := &egressListRulesFallbackStore{egressListRulesBaseStore: egressListRulesBaseStore{db: legacyDB}}
			_, legacyErr := runLegacyListEgressRules(tc.ctx, legacyStore, tc.projectID)
			if legacyErr == nil {
				t.Fatal("expected legacy error, got nil")
			}

			for _, mode := range egressListRulesStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := sampleEgressListRulesDB(true)
					tc.mutate(db)
					st, base := mode.make(db)
					svc := newEgressListRulesTestService(st)

					got, err := svc.ListRules(tc.ctx, tc.projectID)
					if err == nil {
						t.Fatalf("expected error, got views=%+v", got)
					}
					if got != nil {
						t.Fatalf("expected nil views on error, got %+v", got)
					}
					if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
						t.Fatalf("err=%v, want errors.Is(_, %v)", err, tc.wantErrIs)
					}
					if tc.wantSubs != "" && !strings.Contains(err.Error(), tc.wantSubs) {
						t.Fatalf("err=%q, want substring %q", err.Error(), tc.wantSubs)
					}
					if err.Error() != legacyErr.Error() {
						t.Fatalf("error parity mismatch:\n got=%q\nwant=%q", err.Error(), legacyErr.Error())
					}
					if tc.wantZeroRules && db.listRulesCalls.Load() != 0 {
						t.Fatalf("expected 0 ListEgressRules calls, got %d", db.listRulesCalls.Load())
					}
					if tc.wantZeroPolicy && db.getPolicyCalls.Load() != 0 {
						t.Fatalf("expected 0 GetTenantSecurityPolicy calls, got %d", db.getPolicyCalls.Load())
					}
					if base.readWriteTxs.Load() != 0 || base.writeRTTs.Load() != 0 {
						t.Fatalf("must not open RW tx: rwTx=%d rwRTTs=%d", base.readWriteTxs.Load(), base.writeRTTs.Load())
					}
				})
			}
		})
	}

	t.Run("corrupt_policy_json_does_not_affect_tenant_admin_project_filtered", func(t *testing.T) {
		for _, mode := range egressListRulesStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := sampleEgressListRulesDB(true)
				db.securityPolicy = []byte(`{not-json`)
				st, _ := mode.make(db)
				svc := newEgressListRulesTestService(st)

				got, err := svc.ListRules(egressListRulesCtx("tnt_1", "usr_admin", authz.TenantAdmin, false), "prj_1")
				if err != nil {
					t.Fatalf("tenant admin must skip policy read: %v", err)
				}
				if db.getPolicyCalls.Load() != 0 {
					t.Fatalf("tenant admin policy calls = %d, want 0", db.getPolicyCalls.Load())
				}
				if len(got) != 4 {
					t.Fatalf("got %d rules, want 4", len(got))
				}
			})
		}
	})

	t.Run("context_canceled_before_db", func(t *testing.T) {
		for _, projectID := range []string{"", "prj_1"} {
			t.Run("project="+projectID, func(t *testing.T) {
				var errMsgs []string
				for _, mode := range egressListRulesStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleEgressListRulesDB(true)
						st, base := mode.make(db)
						svc := newEgressListRulesTestService(st)

						ctx, cancel := context.WithCancel(egressListRulesCtx("tnt_1", "usr_admin", authz.TenantAdmin, false))
						cancel()

						got, err := svc.ListRules(ctx, projectID)
						if !errors.Is(err, context.Canceled) {
							t.Fatalf("expected context.Canceled, got views=%+v err=%v", got, err)
						}
						if db.queries.Load() != 0 {
							t.Fatalf("expected 0 DB queries on canceled context, got %d", db.queries.Load())
						}
						if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || base.totalRTTs() != 0 {
							t.Fatalf("expected 0 store calls on canceled context, got batch=%d withScope=%d rtts=%d",
								base.batchCalls.Load(), base.withScopeCalls.Load(), base.totalRTTs())
						}
						errMsgs = append(errMsgs, err.Error())
					})
				}
				if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
					t.Fatalf("batch vs fallback canceled error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
				}
			})
		}
	})
}

func TestEgressListRulesReadBatch_RTTComparison(t *testing.T) {
	scenarios := []struct {
		name         string
		ctx          context.Context
		projectID    string
		hideTenant   bool
		wantErr      bool
		beforeRWRTTs int64
		afterRORTTs  int64
	}{
		{
			name:         "admin_unfiltered",
			ctx:          egressListRulesCtx("tnt_1", "usr_admin", authz.TenantAdmin, false),
			projectID:    "",
			hideTenant:   true,
			beforeRWRTTs: 3,
			afterRORTTs:  1,
		},
		{
			name:         "admin_project_filtered",
			ctx:          egressListRulesCtx("tnt_1", "usr_admin", authz.TenantAdmin, false),
			projectID:    "prj_1",
			hideTenant:   true,
			beforeRWRTTs: 5,
			afterRORTTs:  2,
		},
		{
			name:         "non_admin_visible_project_hide_true",
			ctx:          egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID:    "prj_1",
			hideTenant:   true,
			beforeRWRTTs: 6,
			afterRORTTs:  2,
		},
		{
			name:         "non_admin_visible_project_hide_false",
			ctx:          egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID:    "prj_1",
			hideTenant:   false,
			beforeRWRTTs: 6,
			afterRORTTs:  2,
		},
		{
			name:         "non_admin_unfiltered_denied",
			ctx:          egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID:    "",
			hideTenant:   true,
			wantErr:      true,
			beforeRWRTTs: 2,
			afterRORTTs:  0,
		},
		{
			name:         "non_admin_hidden_project",
			ctx:          egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID:    "prj_2",
			hideTenant:   true,
			wantErr:      true,
			beforeRWRTTs: 4,
			afterRORTTs:  1,
		},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			beforeDB := sampleEgressListRulesDB(sc.hideTenant)
			beforeStore := &egressListRulesFallbackStore{egressListRulesBaseStore: egressListRulesBaseStore{db: beforeDB}}
			beforeViews, beforeErr := runLegacyListEgressRules(sc.ctx, beforeStore, sc.projectID)
			if (beforeErr != nil) != sc.wantErr {
				t.Fatalf("legacy err=%v wantErr=%v", beforeErr, sc.wantErr)
			}

			afterDB := sampleEgressListRulesDB(sc.hideTenant)
			afterStore := &egressListRulesBatchStore{egressListRulesBaseStore: egressListRulesBaseStore{db: afterDB}}
			afterSvc := newEgressListRulesTestService(afterStore)
			afterViews, afterErr := afterSvc.ListRules(sc.ctx, sc.projectID)
			if (afterErr != nil) != sc.wantErr {
				t.Fatalf("batch err=%v wantErr=%v", afterErr, sc.wantErr)
			}
			if !sc.wantErr && !reflect.DeepEqual(afterViews, beforeViews) {
				t.Fatalf("output mismatch:\n got=%#v\nwant=%#v", afterViews, beforeViews)
			}

			gotBefore := beforeStore.writeRTTs.Load()
			gotAfter := afterStore.readRTTs.Load()
			if gotBefore != sc.beforeRWRTTs || beforeStore.readRTTs.Load() != 0 {
				t.Fatalf("before RTTs = rw:%d ro:%d, want rw:%d ro:0", gotBefore, beforeStore.readRTTs.Load(), sc.beforeRWRTTs)
			}
			if gotAfter != sc.afterRORTTs || afterStore.writeRTTs.Load() != 0 {
				t.Fatalf("after RTTs = ro:%d rw:%d, want ro:%d rw:0", gotAfter, afterStore.writeRTTs.Load(), sc.afterRORTTs)
			}
			reduction := float64(gotBefore-gotAfter) / float64(gotBefore) * 100
			t.Logf("%s: before=%d RW RTTs -> after=%d RO RTTs (-%.1f%%)", sc.name, gotBefore, gotAfter, reduction)
		})
	}
}

func BenchmarkEgressServiceListRulesReadBatch(b *testing.B) {
	scenarios := []struct {
		name       string
		ctx        context.Context
		projectID  string
		hideTenant bool
		beforeTag  string
		afterTag   string
	}{
		{
			name:       "AdminUnfiltered",
			ctx:        egressListRulesCtx("tnt_1", "usr_admin", authz.TenantAdmin, false),
			projectID:  "",
			hideTenant: true,
			beforeTag:  "Before_RW_WithScope_3RTTs",
			afterTag:   "After_RO_WithScopeReadBatch_1RTT",
		},
		{
			name:       "AdminProjectFiltered",
			ctx:        egressListRulesCtx("tnt_1", "usr_admin", authz.TenantAdmin, false),
			projectID:  "prj_1",
			hideTenant: true,
			beforeTag:  "Before_RW_WithScope_5RTTs",
			afterTag:   "After_RO_WithScopeReadBatch_2RTTs",
		},
		{
			name:       "NonAdminProjectFilteredHideTrue",
			ctx:        egressListRulesCtx("tnt_1", "usr_member", authz.Member, false),
			projectID:  "prj_1",
			hideTenant: true,
			beforeTag:  "Before_RW_WithScope_6RTTs",
			afterTag:   "After_RO_WithScopeReadBatch_2RTTs",
		},
	}

	for _, sc := range scenarios {
		b.Run(sc.name, func(b *testing.B) {
			for _, rtt := range []struct {
				name  string
				delay time.Duration
			}{
				{name: "0msRTT", delay: 0},
				{name: "1msRTT", delay: time.Millisecond},
			} {
				b.Run(rtt.name, func(b *testing.B) {
					b.Run(sc.beforeTag, func(b *testing.B) {
						db := sampleEgressListRulesDB(sc.hideTenant)
						db.skipHistory = true
						st := &egressListRulesFallbackStore{
							egressListRulesBaseStore: egressListRulesBaseStore{
								db:          db,
								rttDelay:    rtt.delay,
								skipHistory: true,
							},
						}
						b.ResetTimer()
						for b.Loop() {
							if _, err := runLegacyListEgressRules(sc.ctx, st, sc.projectID); err != nil {
								b.Fatal(err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
						b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
						b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
						b.ReportMetric(float64(st.readWriteTxs.Load())/float64(b.N), "rw_tx/op")
						b.ReportMetric(float64(st.readOnlyTxs.Load())/float64(b.N), "ro_tx/op")
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
					})

					b.Run(sc.afterTag, func(b *testing.B) {
						db := sampleEgressListRulesDB(sc.hideTenant)
						db.skipHistory = true
						st := &egressListRulesBatchStore{
							egressListRulesBaseStore: egressListRulesBaseStore{
								db:          db,
								rttDelay:    rtt.delay,
								skipHistory: true,
							},
						}
						svc := newEgressListRulesTestService(st)
						b.ResetTimer()
						for b.Loop() {
							if _, err := svc.ListRules(sc.ctx, sc.projectID); err != nil {
								b.Fatal(err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
						b.ReportMetric(float64(st.writeRTTs.Load())/float64(b.N), "rw_rtts/op")
						b.ReportMetric(float64(st.readRTTs.Load())/float64(b.N), "ro_rtts/op")
						b.ReportMetric(float64(st.readWriteTxs.Load())/float64(b.N), "rw_tx/op")
						b.ReportMetric(float64(st.readOnlyTxs.Load())/float64(b.N), "ro_tx/op")
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
					})
				})
			}
		})
	}
}
