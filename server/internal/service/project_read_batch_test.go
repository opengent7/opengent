package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type projectFakeDB struct {
	mu          sync.Mutex
	projects    []sqlc.Project
	roles       map[string]string
	counts      map[string]sqlc.GetProjectCountsRow
	members     map[string][]sqlc.ListProjectMembersRow
	failQuery   string
	failErr     error
	failByQuery map[string]error
	skipHistory bool

	queriesExecuted   []string
	listAllParams     []sqlc.ListProjectsPageParams
	listMemParams     []sqlc.ListProjectsForMemberPageParams
	listMembersParams []sqlc.ListProjectMembersParams
	queries           atomic.Int64
}

func (d *projectFakeDB) recordQuery(name string) {
	d.queries.Add(1)
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.queriesExecuted = append(d.queriesExecuted, name)
	d.mu.Unlock()
}

func (d *projectFakeDB) injectedErr(name string) error {
	if d.failByQuery != nil {
		if err, ok := d.failByQuery[name]; ok {
			return err
		}
	}
	if d.failQuery == name {
		return d.failErr
	}
	return nil
}

func unescapeLikePattern(escaped string) string {
	var b strings.Builder
	b.Grow(len(escaped))
	for i := 0; i < len(escaped); i++ {
		if escaped[i] == '\\' && i+1 < len(escaped) {
			i++
		}
		b.WriteByte(escaped[i])
	}
	return b.String()
}

func (d *projectFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected Exec in projectFakeDB")
}

func (d *projectFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "-- name: ListMyProjectRoles "):
		d.recordQuery("ListMyProjectRoles")
		if d.failQuery == "ListMyProjectRoles" {
			return nil, d.failErr
		}
		tenantID, userID := args[0].(string), args[1].(string)
		rows := make([]sqlc.ListMyProjectRolesRow, 0)
		for _, p := range d.projects {
			if p.TenantID != tenantID {
				continue
			}
			if r, ok := d.roles[tenantID+":"+p.ID+":"+userID]; ok {
				rows = append(rows, sqlc.ListMyProjectRolesRow{ProjectID: p.ID, Role: r})
			}
		}
		return &structRows[sqlc.ListMyProjectRolesRow]{rows: rows, idx: -1}, nil

	case strings.Contains(query, "-- name: ListProjectsPage "):
		d.recordQuery("ListProjectsPage")
		if d.failQuery == "ListProjectsPage" {
			return nil, d.failErr
		}
		param := sqlc.ListProjectsPageParams{
			TenantID:       args[0].(string),
			AfterCreatedAt: args[1].(pgtype.Timestamptz),
			AfterID:        args[2].(pgtype.Text),
			PageLimit:      args[3].(int32),
		}
		d.mu.Lock()
		d.listAllParams = append(d.listAllParams, param)
		d.mu.Unlock()
		rows := make([]sqlc.ListProjectsPageRow, 0, len(d.projects))
		for _, p := range d.projects {
			if p.TenantID != param.TenantID {
				continue
			}
			if param.AfterCreatedAt.Valid {
				if p.CreatedAt.Time.Before(param.AfterCreatedAt.Time) {
					continue
				}
				if p.CreatedAt.Time.Equal(param.AfterCreatedAt.Time) && p.ID <= param.AfterID.String {
					continue
				}
			}
			c := d.counts[p.ID]
			rows = append(rows, sqlc.ListProjectsPageRow{
				ID: p.ID, TenantID: p.TenantID, Name: p.Name, Slug: p.Slug,
				Description: p.Description, Status: p.Status, CreatedBy: p.CreatedBy,
				CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
				DefaultCustomImageID: p.DefaultCustomImageID,
				MemberImageChoice:    p.MemberImageChoice,
				StandardImageChoice:  p.StandardImageChoice,
				ModelKeyIssuers:      p.ModelKeyIssuers,
				ModelGatewayDefaults: p.ModelGatewayDefaults,
				MemberCount:          c.MemberCount,
				InstanceCount:        c.InstanceCount,
			})
			if len(rows) >= int(param.PageLimit) {
				break
			}
		}
		return &structRows[sqlc.ListProjectsPageRow]{rows: rows, idx: -1}, nil

	case strings.Contains(query, "-- name: ListProjectsForMemberPage "):
		d.recordQuery("ListProjectsForMemberPage")
		if d.failQuery == "ListProjectsForMemberPage" {
			return nil, d.failErr
		}
		param := sqlc.ListProjectsForMemberPageParams{
			TenantID:       args[0].(string),
			UserID:         args[1].(string),
			AfterCreatedAt: args[2].(pgtype.Timestamptz),
			AfterID:        args[3].(pgtype.Text),
			PageLimit:      args[4].(int32),
		}
		d.mu.Lock()
		d.listMemParams = append(d.listMemParams, param)
		d.mu.Unlock()
		rows := make([]sqlc.ListProjectsForMemberPageRow, 0, len(d.projects))
		for _, p := range d.projects {
			if p.TenantID != param.TenantID {
				continue
			}
			if _, member := d.roles[param.TenantID+":"+p.ID+":"+param.UserID]; !member {
				continue
			}
			if param.AfterCreatedAt.Valid {
				if p.CreatedAt.Time.Before(param.AfterCreatedAt.Time) {
					continue
				}
				if p.CreatedAt.Time.Equal(param.AfterCreatedAt.Time) && p.ID <= param.AfterID.String {
					continue
				}
			}
			c := d.counts[p.ID]
			rows = append(rows, sqlc.ListProjectsForMemberPageRow{
				ID: p.ID, TenantID: p.TenantID, Name: p.Name, Slug: p.Slug,
				Description: p.Description, Status: p.Status, CreatedBy: p.CreatedBy,
				CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
				DefaultCustomImageID: p.DefaultCustomImageID,
				MemberImageChoice:    p.MemberImageChoice,
				StandardImageChoice:  p.StandardImageChoice,
				ModelKeyIssuers:      p.ModelKeyIssuers,
				ModelGatewayDefaults: p.ModelGatewayDefaults,
				MemberCount:          c.MemberCount,
				InstanceCount:        c.InstanceCount,
			})
			if len(rows) >= int(param.PageLimit) {
				break
			}
		}
		return &structRows[sqlc.ListProjectsForMemberPageRow]{rows: rows, idx: -1}, nil

	case strings.Contains(query, "-- name: ListProjectMembers "):
		d.recordQuery("ListProjectMembers")
		if err := d.injectedErr("ListProjectMembers"); err != nil {
			return nil, err
		}
		userIDs, ok := args[2].([]string)
		if !ok || userIDs == nil {
			return nil, errors.New("ListProjectMembers received nil user_ids slice")
		}
		param := sqlc.ListProjectMembersParams{
			TenantID:       args[0].(string),
			ProjectID:      args[1].(string),
			UserIds:        userIDs,
			Q:              args[3].(pgtype.Text),
			AfterCreatedAt: args[4].(pgtype.Timestamptz),
			AfterID:        args[5].(pgtype.Text),
			PageLimit:      args[6].(int32),
		}
		if !d.skipHistory {
			d.mu.Lock()
			d.listMembersParams = append(d.listMembersParams, param)
			d.mu.Unlock()
		}
		all := d.members[param.TenantID+":"+param.ProjectID]
		needle := ""
		if param.Q.Valid {
			needle = strings.ToLower(unescapeLikePattern(param.Q.String))
		}
		rows := make([]sqlc.ListProjectMembersRow, 0, len(all))
		for _, m := range all {
			if len(param.UserIds) > 0 && !slices.Contains(param.UserIds, m.UserID) {
				continue
			}
			if param.Q.Valid {
				if !strings.Contains(strings.ToLower(m.Email), needle) && !strings.Contains(strings.ToLower(m.Name), needle) {
					continue
				}
			}
			if param.AfterCreatedAt.Valid {
				if m.CreatedAt.Time.Before(param.AfterCreatedAt.Time) {
					continue
				}
				if m.CreatedAt.Time.Equal(param.AfterCreatedAt.Time) && m.UserID <= param.AfterID.String {
					continue
				}
			}
			rows = append(rows, m)
			if len(rows) >= int(param.PageLimit) {
				break
			}
		}
		return &structRows[sqlc.ListProjectMembersRow]{rows: rows, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query in projectFakeDB: %s", query)
	}
}

func (d *projectFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetProject "):
		d.recordQuery("GetProject")
		if err := d.injectedErr("GetProject"); err != nil {
			return errRow{err: err}
		}
		tenantID, projectID := args[0].(string), args[1].(string)
		for _, p := range d.projects {
			if p.TenantID == tenantID && p.ID == projectID {
				p := p
				return funcRow{scan: func(dest ...any) error { return scanStructFields(p, dest...) }}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(query, "-- name: GetProjectMemberRole "):
		d.recordQuery("GetProjectMemberRole")
		if err := d.injectedErr("GetProjectMemberRole"); err != nil {
			return errRow{err: err}
		}
		tenantID, projectID, userID := args[0].(string), args[1].(string), args[2].(string)
		role, ok := d.roles[tenantID+":"+projectID+":"+userID]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = role
			return nil
		}}

	case strings.Contains(query, "-- name: GetProjectCounts "):
		d.recordQuery("GetProjectCounts")
		if err := d.injectedErr("GetProjectCounts"); err != nil {
			return errRow{err: err}
		}
		memberTenantID, memberProjectID := args[0].(string), args[1].(string)
		instanceTenantID, instanceProjectID := args[2].(string), args[3].(string)
		if memberTenantID != instanceTenantID || memberProjectID != instanceProjectID {
			return errRow{err: fmt.Errorf("mismatched GetProjectCounts args: %v", args)}
		}
		c := d.counts[memberProjectID]
		return funcRow{scan: func(dest ...any) error { return scanStructFields(c, dest...) }}

	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow in projectFakeDB: %s", query)}
	}
}

func sqlcQueryName(sql string) string {
	const prefix = "-- name: "
	idx := strings.Index(sql, prefix)
	if idx < 0 {
		return sql
	}
	rest := sql[idx+len(prefix):]
	if end := strings.IndexAny(rest, " \t\r\n"); end >= 0 {
		return rest[:end]
	}
	return rest
}

type projectDispatchDBTX struct {
	db      sqlc.DBTX
	onQuery func(sql string) error
}

func (d *projectDispatchDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if d.onQuery != nil {
		if err := d.onQuery(sql); err != nil {
			return pgconn.CommandTag{}, err
		}
	}
	return d.db.Exec(ctx, sql, args...)
}

func (d *projectDispatchDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if d.onQuery != nil {
		if err := d.onQuery(sql); err != nil {
			return nil, err
		}
	}
	return d.db.Query(ctx, sql, args...)
}

func (d *projectDispatchDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if d.onQuery != nil {
		if err := d.onQuery(sql); err != nil {
			return errRow{err: err}
		}
	}
	return d.db.QueryRow(ctx, sql, args...)
}

type projectBatchStore struct {
	db                 *projectFakeDB
	rttDelay           time.Duration
	skipHistory        bool
	dispatchErrByQuery map[string]error

	mu                   sync.Mutex
	batchScopes          []store.Scope
	batchStepCount       []int
	withScopeScopes      []store.Scope
	withScopeTxScope     []store.Scope
	dispatchedQueryNames []string

	batchCalls        atomic.Int64
	withScopeCalls    atomic.Int64
	withScopeTxCalls  atomic.Int64
	readWriteTxs      atomic.Int64
	readOnlyTxs       atomic.Int64
	dispatchedQueries atomic.Int64
	rtts              atomic.Int64
}

func (s *projectBatchStore) chargeRTT(_ context.Context, n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 && n > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *projectBatchStore) recordTxMode(readOnly bool) {
	if readOnly {
		s.readOnlyTxs.Add(1)
	} else {
		s.readWriteTxs.Add(1)
	}
}

func (s *projectBatchStore) recordDispatched(name string) {
	s.dispatchedQueries.Add(1)
	if s.skipHistory {
		return
	}
	s.mu.Lock()
	s.dispatchedQueryNames = append(s.dispatchedQueryNames, name)
	s.mu.Unlock()
}

func (s *projectBatchStore) dispatchedCount(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, q := range s.dispatchedQueryNames {
		if q == name {
			n++
		}
	}
	return n
}

func (s *projectBatchStore) dispatchCallback(ctx context.Context) func(sql string) error {
	return func(sql string) error {
		name := sqlcQueryName(sql)
		s.recordDispatched(name)
		s.chargeRTT(ctx, 1)
		if s.dispatchErrByQuery != nil {
			if err, ok := s.dispatchErrByQuery[name]; ok {
				return err
			}
		}
		return nil
	}
}

func (s *projectBatchStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *projectBatchStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.recordTxMode(scope.ReadOnly)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.chargeRTT(ctx, 1)
	err := fn(sqlc.New(&projectDispatchDBTX{db: s.db, onQuery: s.dispatchCallback(ctx)}))
	s.chargeRTT(ctx, 1)
	return err
}

func (s *projectBatchStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withScopeTxCalls.Add(1)
	s.recordTxMode(scope.ReadOnly)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeTxScope = append(s.withScopeTxScope, scope)
		s.mu.Unlock()
	}
	s.chargeRTT(ctx, 2)
	err := fn(sqlc.New(&projectDispatchDBTX{db: s.db, onQuery: s.dispatchCallback(ctx)}), nil)
	s.chargeRTT(ctx, 1)
	return err
}

func (s *projectBatchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *projectBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	s.recordTxMode(true)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCount = append(s.batchStepCount, len(steps))
		s.mu.Unlock()
	}

	return storetest.RunReadBatch(s.db, func(captured []storetest.CapturedQuery) error {
		s.dispatchedQueries.Add(int64(len(captured)))
		if !s.skipHistory {
			s.mu.Lock()
			for _, cq := range captured {
				s.dispatchedQueryNames = append(s.dispatchedQueryNames, sqlcQueryName(cq.SQL))
			}
			s.mu.Unlock()
		}
		s.chargeRTT(ctx, 1)
		if s.dispatchErrByQuery != nil {
			for _, cq := range captured {
				if err, ok := s.dispatchErrByQuery[sqlcQueryName(cq.SQL)]; ok {
					return err
				}
			}
		}
		return nil
	}, steps...)
}

type projectFallbackOnlyStore struct {
	inner *projectBatchStore
}

func (s *projectFallbackOnlyStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.inner.WithTx(ctx, fn)
}

func (s *projectFallbackOnlyStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	return s.inner.WithScope(ctx, scope, fn)
}

func (s *projectFallbackOnlyStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.inner.WithScopeTx(ctx, scope, fn)
}

func (s *projectFallbackOnlyStore) Queries() *sqlc.Queries { return s.inner.Queries() }

func projectTestCtx(tenantID, userID, tenantRole string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Slug:       "acme",
		Status:     domain.TenantActive,
		Role:       tenantRole,
		SuperAdmin: superAdmin,
	})
}

func sampleProjectsDB(base time.Time) *projectFakeDB {
	return &projectFakeDB{
		projects: []sqlc.Project{
			{
				ID:                   "prj_1",
				TenantID:             "tnt_1",
				Name:                 "Alpha",
				Slug:                 "alpha",
				Description:          "First project",
				Status:               domain.ProjectActive,
				DefaultCustomImageID: text("img_1"),
				MemberImageChoice:    true,
				StandardImageChoice:  true,
				ModelKeyIssuers:      domain.ModelKeyIssuersInherit,
				ModelGatewayDefaults: []byte(`{"claude_code":"claude-sonnet-4-6","codex":"gpt-5"}`),
				CreatedAt:            ts(base.Add(1 * time.Minute)),
			},
			{
				ID:                   "prj_2",
				TenantID:             "tnt_1",
				Name:                 "Beta",
				Slug:                 "beta",
				Description:          "Second project",
				Status:               domain.ProjectActive,
				MemberImageChoice:    false,
				StandardImageChoice:  true,
				ModelKeyIssuers:      domain.ModelKeyIssuersAllMembers,
				ModelGatewayDefaults: []byte(`{}`),
				CreatedAt:            ts(base.Add(2 * time.Minute)),
			},
			{
				ID:                   "prj_3",
				TenantID:             "tnt_1",
				Name:                 "Gamma Archived",
				Slug:                 "gamma",
				Description:          "Archived project",
				Status:               domain.ProjectArchived,
				MemberImageChoice:    true,
				StandardImageChoice:  false,
				ModelKeyIssuers:      domain.ModelKeyIssuersProjectAdmins,
				ModelGatewayDefaults: []byte(`{}`),
				CreatedAt:            ts(base.Add(3 * time.Minute)),
			},
			{
				ID:        "prj_other_tenant",
				TenantID:  "tnt_other",
				Name:      "Other Tenant",
				Slug:      "other",
				Status:    domain.ProjectActive,
				CreatedAt: ts(base.Add(4 * time.Minute)),
			},
		},
		roles: map[string]string{
			"tnt_1:prj_1:usr_member":  authz.ProjectAdmin,
			"tnt_1:prj_3:usr_member":  authz.ProjectMember,
			"tnt_1:prj_1:usr_admin":   authz.ProjectAdmin,
			"tnt_1:prj_2:usr_auditor": authz.ProjectMember,
			"tnt_1:prj_1:usr_weird":   "unrecognized_role",
			"tnt_1:prj_1:usr_outside": authz.ProjectAdmin,
		},
		counts: map[string]sqlc.GetProjectCountsRow{
			"prj_1": {MemberCount: 4, InstanceCount: 7},
			"prj_2": {MemberCount: 2, InstanceCount: 0},
			"prj_3": {MemberCount: 5, InstanceCount: 1},
		},
		members: map[string][]sqlc.ListProjectMembersRow{
			"tnt_1:prj_1": {
				{UserID: "usr_admin", Role: authz.ProjectAdmin, CreatedAt: ts(base.Add(10 * time.Minute)), Email: "admin@acme.test", Name: "Alice Admin"},
				{UserID: "usr_member", Role: authz.ProjectAdmin, CreatedAt: ts(base.Add(11 * time.Minute)), Email: "member@acme.test", Name: "Bob Member"},
				{UserID: "usr_pct", Role: authz.ProjectMember, CreatedAt: ts(base.Add(12 * time.Minute)), Email: "100%_ops@acme.test", Name: "Carol_Ops"},
				{UserID: "usr_zeta", Role: authz.ProjectMember, CreatedAt: ts(base.Add(12 * time.Minute)), Email: "zeta@acme.test", Name: "Zeta Dev"},
			},
			"tnt_1:prj_2": {
				{UserID: "usr_auditor", Role: authz.ProjectMember, CreatedAt: ts(base.Add(20 * time.Minute)), Email: "auditor@acme.test", Name: "Dana Auditor"},
			},
			"tnt_1:prj_3": {},
		},
	}
}

func TestProjectServiceListPipelinesReadBatch(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	t.Run("tenant_admin_list_all_with_pagination_1rtt", func(t *testing.T) {
		t.Parallel()
		db := sampleProjectsDB(base)
		st := &projectBatchStore{db: db}
		svc := NewProjectService(st, nil, nil, nil)
		ctx := projectTestCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

		page1, err := svc.List(ctx, 2, "")
		require.NoError(t, err)
		require.Equal(t, int64(1), st.batchCalls.Load(), "ProjectService.List must use WithScopeReadBatch")
		require.Equal(t, int64(0), st.withScopeCalls.Load())
		require.Equal(t, int64(1), st.rtts.Load(), "ProjectService.List must take 1 RTT (down from 4)")
		require.Equal(t, int64(2), db.queries.Load())
		require.Equal(t, []string{"ListMyProjectRoles", "ListProjectsPage"}, db.queriesExecuted)
		require.Equal(t, []store.Scope{{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true}}, st.batchScopes)
		require.Equal(t, []int{2}, st.batchStepCount)

		require.Len(t, page1.Items, 2)
		require.Equal(t, "prj_1", page1.Items[0].Project.ID)
		require.Equal(t, int64(4), page1.Items[0].MemberCount)
		require.Equal(t, int64(7), page1.Items[0].InstanceCount)
		require.Equal(t, "img_1", page1.Items[0].Project.DefaultCustomImageID)
		require.Equal(t, "prj_2", page1.Items[1].Project.ID)
		require.Equal(t, map[string]string{"prj_1": authz.ProjectAdmin}, page1.Roles)
		require.NotEmpty(t, page1.NextPageToken)

		page2, err := svc.List(ctx, 2, page1.NextPageToken)
		require.NoError(t, err)
		require.Equal(t, int64(2), st.batchCalls.Load())
		require.Equal(t, int64(2), st.rtts.Load())
		require.Empty(t, page2.NextPageToken)
		require.Len(t, page2.Items, 1)
		require.Equal(t, "prj_3", page2.Items[0].Project.ID)
		require.Equal(t, domain.ProjectArchived, page2.Items[0].Project.Status)
		require.Equal(t, map[string]string{"prj_1": authz.ProjectAdmin}, page2.Roles)
		require.Len(t, db.listAllParams, 2)
		require.True(t, db.listAllParams[1].AfterCreatedAt.Valid)
		require.Equal(t, base.Add(2*time.Minute), db.listAllParams[1].AfterCreatedAt.Time)
		require.Equal(t, "prj_2", db.listAllParams[1].AfterID.String)
	})

	t.Run("super_admin_uses_list_all_path", func(t *testing.T) {
		t.Parallel()
		db := sampleProjectsDB(base)
		st := &projectBatchStore{db: db}
		svc := NewProjectService(st, nil, nil, nil)
		ctx := projectTestCtx("tnt_1", "usr_root", "", true)

		page, err := svc.List(ctx, 10, "")
		require.NoError(t, err)
		require.Equal(t, int64(1), st.rtts.Load())
		require.Equal(t, []string{"ListMyProjectRoles", "ListProjectsPage"}, db.queriesExecuted)
		require.Len(t, page.Items, 3)
		require.NotNil(t, page.Roles)
		require.Empty(t, page.Roles)
	})

	t.Run("member_scoped_with_pagination_1rtt", func(t *testing.T) {
		t.Parallel()
		db := sampleProjectsDB(base)
		st := &projectBatchStore{db: db}
		svc := NewProjectService(st, nil, nil, nil)
		ctx := projectTestCtx("tnt_1", "usr_member", authz.Member, false)

		page1, err := svc.List(ctx, 1, "")
		require.NoError(t, err)
		require.Equal(t, int64(1), st.batchCalls.Load())
		require.Equal(t, int64(1), st.rtts.Load(), "member ProjectService.List must take 1 RTT (down from 4)")
		require.Equal(t, []string{"ListMyProjectRoles", "ListProjectsForMemberPage"}, db.queriesExecuted)
		require.Equal(t, []store.Scope{{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true}}, st.batchScopes)
		require.Len(t, page1.Items, 1)
		require.Equal(t, "prj_1", page1.Items[0].Project.ID)
		require.Equal(t, map[string]string{
			"prj_1": authz.ProjectAdmin,
			"prj_3": authz.ProjectMember,
		}, page1.Roles)
		require.NotEmpty(t, page1.NextPageToken)

		page2, err := svc.List(ctx, 1, page1.NextPageToken)
		require.NoError(t, err)
		require.Equal(t, int64(2), st.rtts.Load())
		require.Empty(t, page2.NextPageToken)
		require.Len(t, page2.Items, 1)
		require.Equal(t, "prj_3", page2.Items[0].Project.ID)
		require.Equal(t, int64(5), page2.Items[0].MemberCount)
		require.Equal(t, int64(1), page2.Items[0].InstanceCount)
		require.Len(t, db.listMemParams, 2)
		require.Equal(t, "usr_member", db.listMemParams[1].UserID)
		require.Equal(t, "prj_1", db.listMemParams[1].AfterID.String)
	})

	t.Run("fallback_without_read_batch", func(t *testing.T) {
		t.Parallel()
		db := sampleProjectsDB(base)
		inner := &projectBatchStore{db: db}
		svc := NewProjectService(&projectFallbackOnlyStore{inner: inner}, nil, nil, nil)
		ctx := projectTestCtx("tnt_1", "usr_member", authz.Member, false)

		page, err := svc.List(ctx, 10, "")
		require.NoError(t, err)
		require.Equal(t, int64(0), inner.batchCalls.Load())
		require.Equal(t, int64(1), inner.withScopeCalls.Load())
		require.Equal(t, []store.Scope{{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true}}, inner.withScopeScopes)
		require.Len(t, page.Items, 2)
		require.Equal(t, map[string]string{"prj_1": authz.ProjectAdmin, "prj_3": authz.ProjectMember}, page.Roles)
	})

	t.Run("errors_and_short_circuits", func(t *testing.T) {
		t.Parallel()

		st := &projectBatchStore{db: sampleProjectsDB(base)}
		svc := NewProjectService(st, nil, nil, nil)
		_, err := svc.List(projectTestCtx("tnt_1", "usr_outside", "", false), 10, "")
		require.Equal(t, errs.CodeNotFound, errs.From(err).Code)
		require.Equal(t, int64(0), st.rtts.Load())

		_, err = svc.List(projectTestCtx("tnt_1", "usr_admin", authz.TenantAdmin, false), 10, "invalid-token")
		require.Equal(t, errs.CodeInvalidArgument, errs.From(err).Code)
		require.Equal(t, int64(0), st.rtts.Load())

		boom1 := errors.New("roles query failed")
		db1 := sampleProjectsDB(base)
		db1.failQuery, db1.failErr = "ListMyProjectRoles", boom1
		_, err = NewProjectService(&projectBatchStore{db: db1}, nil, nil, nil).List(
			projectTestCtx("tnt_1", "usr_admin", authz.TenantAdmin, false), 10, "",
		)
		require.ErrorIs(t, err, boom1)
		require.Contains(t, err.Error(), "list projects in tnt_1")

		for _, tc := range []struct {
			name, failQ, role string
		}{
			{name: "admin_page_err", failQ: "ListProjectsPage", role: authz.TenantAdmin},
			{name: "member_page_err", failQ: "ListProjectsForMemberPage", role: authz.Member},
		} {
			boom2 := errors.New(tc.name)
			db2 := sampleProjectsDB(base)
			db2.failQuery, db2.failErr = tc.failQ, boom2
			_, err = NewProjectService(&projectBatchStore{db: db2}, nil, nil, nil).List(
				projectTestCtx("tnt_1", "usr_member", tc.role, false), 10, "",
			)
			require.ErrorIs(t, err, boom2)
			require.Contains(t, err.Error(), "list projects in tnt_1")
		}
	})
}

func TestProjectServiceGetWithStatsAndParityWithGetPlusStats(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	cases := []struct {
		name           string
		userID         string
		tenantRole     string
		superAdmin     bool
		projectID      string
		wantCode       errs.Code
		wantRole       string
		wantStatus     string
		wantMembers    int64
		wantInstances  int64
		wantQueryNames []string
	}{
		{
			name:           "super_admin_no_membership",
			userID:         "usr_root",
			superAdmin:     true,
			projectID:      "prj_1",
			wantRole:       "",
			wantStatus:     domain.ProjectActive,
			wantMembers:    4,
			wantInstances:  7,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
		},
		{
			name:           "tenant_admin_no_membership",
			userID:         "usr_admin",
			tenantRole:     authz.TenantAdmin,
			projectID:      "prj_2",
			wantRole:       "",
			wantStatus:     domain.ProjectActive,
			wantMembers:    2,
			wantInstances:  0,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
		},
		{
			name:           "tenant_admin_with_project_admin_role",
			userID:         "usr_admin",
			tenantRole:     authz.TenantAdmin,
			projectID:      "prj_1",
			wantRole:       authz.ProjectAdmin,
			wantStatus:     domain.ProjectActive,
			wantMembers:    4,
			wantInstances:  7,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
		},
		{
			name:           "member_with_project_admin_role",
			userID:         "usr_member",
			tenantRole:     authz.Member,
			projectID:      "prj_1",
			wantRole:       authz.ProjectAdmin,
			wantStatus:     domain.ProjectActive,
			wantMembers:    4,
			wantInstances:  7,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
		},
		{
			name:           "member_with_project_member_role_archived_project",
			userID:         "usr_member",
			tenantRole:     authz.Member,
			projectID:      "prj_3",
			wantRole:       authz.ProjectMember,
			wantStatus:     domain.ProjectArchived,
			wantMembers:    5,
			wantInstances:  1,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
		},
		{
			name:           "auditor_with_project_member_role",
			userID:         "usr_auditor",
			tenantRole:     authz.Auditor,
			projectID:      "prj_2",
			wantRole:       authz.ProjectMember,
			wantStatus:     domain.ProjectActive,
			wantMembers:    2,
			wantInstances:  0,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
		},
		{
			name:           "member_without_project_membership_returns_not_found",
			userID:         "usr_member",
			tenantRole:     authz.Member,
			projectID:      "prj_2",
			wantCode:       errs.CodeNotFound,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "auditor_without_project_membership_returns_not_found",
			userID:         "usr_auditor",
			tenantRole:     authz.Auditor,
			projectID:      "prj_3",
			wantCode:       errs.CodeNotFound,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "outsider_returns_not_found_even_if_project_role_row_exists",
			userID:         "usr_outside",
			tenantRole:     "",
			projectID:      "prj_1",
			wantCode:       errs.CodeNotFound,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "member_with_unpermitted_role_returns_forbidden",
			userID:         "usr_weird",
			tenantRole:     authz.Member,
			projectID:      "prj_1",
			wantCode:       errs.CodePermissionDenied,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "missing_project_returns_not_found",
			userID:         "usr_admin",
			tenantRole:     authz.TenantAdmin,
			projectID:      "prj_missing",
			wantCode:       errs.CodeNotFound,
			wantQueryNames: []string{"GetProject"},
		},
		{
			name:           "cross_tenant_project_returns_not_found",
			userID:         "usr_admin",
			tenantRole:     authz.TenantAdmin,
			projectID:      "prj_other_tenant",
			wantCode:       errs.CodeNotFound,
			wantQueryNames: []string{"GetProject"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := projectTestCtx("tnt_1", tc.userID, tc.tenantRole, tc.superAdmin)

			newDB := sampleProjectsDB(base)
			newSt := &projectBatchStore{db: newDB}
			newSvc := NewProjectService(newSt, nil, nil, nil)
			got, gotErr := newSvc.GetWithStats(ctx, tc.projectID)

			oldDB := sampleProjectsDB(base)
			oldSt := &projectBatchStore{db: oldDB}
			oldSvc := NewProjectService(oldSt, nil, nil, nil)
			oldView, oldRole, oldErr := oldSvc.Get(ctx, tc.projectID)
			var oldMembers, oldInstances int64
			if oldErr == nil {
				oldMembers, oldInstances, oldErr = oldSvc.Stats(ctx, oldView.ID)
			}

			require.Equal(t, int64(1), newSt.batchCalls.Load(), "GetWithStats must use WithScopeReadBatch")
			require.Equal(t, int64(0), newSt.withScopeTxCalls.Load())
			require.Equal(t, int64(0), newSt.withScopeCalls.Load())
			require.Equal(t, int64(1), newSt.rtts.Load(), "GetWithStats must take 1 RTT total")
			require.Equal(t, []store.Scope{{TenantID: "tnt_1", UserID: tc.userID, ReadOnly: true}}, newSt.batchScopes)
			require.Equal(t, []int{3}, newSt.batchStepCount)
			require.Equal(t, tc.wantQueryNames, newDB.queriesExecuted)

			if tc.wantCode != "" {
				require.Error(t, gotErr)
				require.Error(t, oldErr)
				require.Equal(t, tc.wantCode, errs.From(gotErr).Code)
				require.Equal(t, errs.From(oldErr).Code, errs.From(gotErr).Code)
				require.Equal(t, oldErr.Error(), gotErr.Error())
				require.Equal(t, ProjectWithStats{}, got)
				return
			}

			require.NoError(t, gotErr)
			require.NoError(t, oldErr)
			require.Equal(t, int64(0), oldSt.withScopeTxCalls.Load(), "batched Get+Stats must not open RW WithScopeTx")
			wantOldQueries := int64(5)
			if tc.superAdmin || tc.tenantRole == authz.TenantAdmin {
				wantOldQueries = 4
			}
			require.Equal(t, int64(3), oldSt.batchCalls.Load(), "batched Get+Stats RO read-batch count")
			require.Equal(t, int64(3), oldSt.rtts.Load(), "batched Get+Stats RO RTT count (down from 12 RW RTTs)")
			require.Equal(t, wantOldQueries, oldDB.queries.Load(), "batched Get+Stats query count")
			require.Equal(t, wantOldQueries, oldSt.dispatchedQueries.Load(), "batched Get+Stats dispatched query count")
			require.Equal(t, int64(3), newDB.queries.Load(), "GetWithStats runs 3 queries")

			require.Equal(t, oldView, got.Project)
			require.Equal(t, oldRole, got.Role)
			require.Equal(t, oldMembers, got.MemberCount)
			require.Equal(t, oldInstances, got.InstanceCount)

			require.Equal(t, tc.wantRole, got.Role)
			require.Equal(t, tc.wantStatus, got.Project.Status)
			require.Equal(t, tc.wantMembers, got.MemberCount)
			require.Equal(t, tc.wantInstances, got.InstanceCount)
		})
	}
}

func TestProjectServiceGetWithStatsErrorsAndFallback(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	t.Run("missing_tenant_scope_short_circuits", func(t *testing.T) {
		t.Parallel()
		st := &projectBatchStore{db: sampleProjectsDB(base)}
		svc := NewProjectService(st, nil, nil, nil)
		_, err := svc.GetWithStats(context.Background(), "prj_1")
		require.Error(t, err)
		require.Equal(t, int64(0), st.rtts.Load())
	})

	t.Run("db_error_propagates_for_each_step", func(t *testing.T) {
		t.Parallel()
		ctx := projectTestCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
		for _, failQ := range []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"} {
			boom := errors.New(failQ + " timeout")
			db := sampleProjectsDB(base)
			db.failQuery, db.failErr = failQ, boom
			st := &projectBatchStore{db: db}
			_, err := NewProjectService(st, nil, nil, nil).GetWithStats(ctx, "prj_1")
			require.ErrorIs(t, err, boom)
			require.Contains(t, err.Error(), "project prj_1:")
			require.Equal(t, int64(1), st.rtts.Load())
		}
	})

	t.Run("authz_denial_takes_precedence_over_counts_error", func(t *testing.T) {
		t.Parallel()
		db := sampleProjectsDB(base)
		db.failQuery, db.failErr = "GetProjectCounts", errors.New("counts exploded")
		st := &projectBatchStore{db: db}
		svc := NewProjectService(st, nil, nil, nil)

		_, err := svc.GetWithStats(projectTestCtx("tnt_1", "usr_weird", authz.Member, false), "prj_1")
		require.Error(t, err)
		require.Equal(t, errs.CodePermissionDenied, errs.From(err).Code)
		require.Equal(t, []string{"GetProject", "GetProjectMemberRole"}, db.queriesExecuted)
	})

	t.Run("fallback_without_read_batch", func(t *testing.T) {
		t.Parallel()
		db := sampleProjectsDB(base)
		inner := &projectBatchStore{db: db}
		svc := NewProjectService(&projectFallbackOnlyStore{inner: inner}, nil, nil, nil)
		ctx := projectTestCtx("tnt_1", "usr_member", authz.Member, false)

		got, err := svc.GetWithStats(ctx, "prj_1")
		require.NoError(t, err)
		require.Equal(t, int64(0), inner.batchCalls.Load())
		require.Equal(t, int64(1), inner.withScopeCalls.Load())
		require.Equal(t, []store.Scope{{TenantID: "tnt_1", UserID: "usr_member", ReadOnly: true}}, inner.withScopeScopes)
		require.Equal(t, "prj_1", got.Project.ID)
		require.Equal(t, authz.ProjectAdmin, got.Role)
		require.Equal(t, int64(4), got.MemberCount)
		require.Equal(t, int64(7), got.InstanceCount)

		db.queriesExecuted = nil
		_, err = svc.GetWithStats(ctx, "prj_2")
		require.Equal(t, errs.CodeNotFound, errs.From(err).Code)
		require.Equal(t, []string{"GetProject", "GetProjectMemberRole"}, db.queriesExecuted)
	})
}

type projectStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *projectFakeDB) (Store, *projectBatchStore)
}

func projectStoreModes() []projectStoreMode {
	return []projectStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *projectFakeDB) (Store, *projectBatchStore) {
				st := &projectBatchStore{db: db}
				return st, st
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *projectFakeDB) (Store, *projectBatchStore) {
				inner := &projectBatchStore{db: db}
				return &projectFallbackOnlyStore{inner: inner}, inner
			},
		},
	}
}

func runLegacyProjectStats(ctx context.Context, s *ProjectService, projectID string) (int64, int64, error) {
	var counts sqlc.GetProjectCountsRow
	err := s.withProject(ctx, projectID, authz.ProjectRead, func(q *sqlc.Queries, p sqlc.Project) error {
		var err error
		counts, err = q.GetProjectCounts(ctx, sqlc.GetProjectCountsParams{
			MemberTenantID: p.TenantID, MemberProjectID: p.ID, InstanceTenantID: p.TenantID, InstanceProjectID: p.ID,
		})
		return err
	})
	return counts.MemberCount, counts.InstanceCount, err
}

func runLegacyProjectGet(ctx context.Context, s *ProjectService, projectID string) (ProjectView, string, error) {
	var out ProjectView
	var role string
	err := s.withProject(ctx, projectID, authz.ProjectRead, func(q *sqlc.Queries, p sqlc.Project) error {
		out = newProjectView(p)
		var err error
		role, err = projectRole(ctx, q, p.TenantID, p.ID, currentUserID(ctx))
		return err
	})
	return out, role, err
}

func runLegacyProjectListMembers(ctx context.Context, s *ProjectService, projectID, query string, userIDs []string, pageSize int, pageToken string) (*ProjectMemberPage, error) {
	afterAt, afterID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	if userIDs == nil {
		userIDs = []string{}
	}
	var page ProjectMemberPage
	err = s.withProject(ctx, projectID, authz.ProjectRead, func(q *sqlc.Queries, p sqlc.Project) error {
		rows, err := q.ListProjectMembers(ctx, sqlc.ListProjectMembersParams{
			TenantID: p.TenantID, ProjectID: p.ID, UserIds: userIDs, Q: optText(likeEscape(query)),
			AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: pageLimit(size),
		})
		if err != nil {
			return err
		}
		page = buildPage(rows, size,
			func(r sqlc.ListProjectMembersRow) (time.Time, string) { return r.CreatedAt.Time, r.UserID },
			func(r sqlc.ListProjectMembersRow) ProjectMember {
				return ProjectMember{UserID: r.UserID, Email: r.Email, Name: r.Name, Role: r.Role, AddedAt: r.CreatedAt.Time}
			},
		)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &page, nil
}

func TestProjectServiceStatsReadBatch(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	type statsResult struct {
		members   int64
		instances int64
		errText   string
		errCode   errs.Code
	}

	cases := []struct {
		name                   string
		userID                 string
		tenantRole             string
		superAdmin             bool
		projectID              string
		wantCode               errs.Code
		wantMembers            int64
		wantInstances          int64
		wantStepCounts         []int
		wantQueryNames         []string
		wantDispatchedBatch    []string
		wantDispatchedFallback []string
	}{
		{
			name:                   "super_admin_skips_role_lookup",
			userID:                 "usr_root",
			superAdmin:             true,
			projectID:              "prj_1",
			wantMembers:            4,
			wantInstances:          7,
			wantStepCounts:         []int{1, 1},
			wantQueryNames:         []string{"GetProject", "GetProjectCounts"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectCounts"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectCounts"},
		},
		{
			name:                   "tenant_admin_no_membership_skips_role_lookup",
			userID:                 "usr_admin",
			tenantRole:             authz.TenantAdmin,
			projectID:              "prj_2",
			wantMembers:            2,
			wantInstances:          0,
			wantStepCounts:         []int{1, 1},
			wantQueryNames:         []string{"GetProject", "GetProjectCounts"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectCounts"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectCounts"},
		},
		{
			name:                   "tenant_admin_with_project_admin_skips_role_lookup",
			userID:                 "usr_admin",
			tenantRole:             authz.TenantAdmin,
			projectID:              "prj_1",
			wantMembers:            4,
			wantInstances:          7,
			wantStepCounts:         []int{1, 1},
			wantQueryNames:         []string{"GetProject", "GetProjectCounts"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectCounts"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectCounts"},
		},
		{
			name:                   "member_with_project_admin_role",
			userID:                 "usr_member",
			tenantRole:             authz.Member,
			projectID:              "prj_1",
			wantMembers:            4,
			wantInstances:          7,
			wantStepCounts:         []int{2, 1},
			wantQueryNames:         []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
		},
		{
			name:                   "member_with_project_member_role_archived_project",
			userID:                 "usr_member",
			tenantRole:             authz.Member,
			projectID:              "prj_3",
			wantMembers:            5,
			wantInstances:          1,
			wantStepCounts:         []int{2, 1},
			wantQueryNames:         []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
		},
		{
			name:                   "auditor_with_project_member_role",
			userID:                 "usr_auditor",
			tenantRole:             authz.Auditor,
			projectID:              "prj_2",
			wantMembers:            2,
			wantInstances:          0,
			wantStepCounts:         []int{2, 1},
			wantQueryNames:         []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
		},
		{
			name:                   "member_without_membership_hidden_not_found",
			userID:                 "usr_member",
			tenantRole:             authz.Member,
			projectID:              "prj_2",
			wantCode:               errs.CodeNotFound,
			wantStepCounts:         []int{2},
			wantQueryNames:         []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:                   "auditor_without_membership_hidden_not_found",
			userID:                 "usr_auditor",
			tenantRole:             authz.Auditor,
			projectID:              "prj_3",
			wantCode:               errs.CodeNotFound,
			wantStepCounts:         []int{2},
			wantQueryNames:         []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:                   "outsider_with_stale_project_role_hidden_not_found",
			userID:                 "usr_outside",
			tenantRole:             "",
			projectID:              "prj_1",
			wantCode:               errs.CodeNotFound,
			wantStepCounts:         []int{2},
			wantQueryNames:         []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:                   "member_with_unrecognized_role_forbidden",
			userID:                 "usr_weird",
			tenantRole:             authz.Member,
			projectID:              "prj_1",
			wantCode:               errs.CodePermissionDenied,
			wantStepCounts:         []int{2},
			wantQueryNames:         []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:                   "missing_project_not_found",
			userID:                 "usr_admin",
			tenantRole:             authz.TenantAdmin,
			projectID:              "prj_missing",
			wantCode:               errs.CodeNotFound,
			wantStepCounts:         []int{1},
			wantQueryNames:         []string{"GetProject"},
			wantDispatchedBatch:    []string{"GetProject"},
			wantDispatchedFallback: []string{"GetProject"},
		},
		{
			name:                   "cross_tenant_project_not_found",
			userID:                 "usr_member",
			tenantRole:             authz.Member,
			projectID:              "prj_other_tenant",
			wantCode:               errs.CodeNotFound,
			wantStepCounts:         []int{2},
			wantQueryNames:         []string{"GetProject"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedFallback: []string{"GetProject"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := projectTestCtx("tnt_1", tc.userID, tc.tenantRole, tc.superAdmin)
			isAdmin := tc.superAdmin || tc.tenantRole == authz.TenantAdmin
			wantStage1Scope := store.Scope{TenantID: "tnt_1", UserID: tc.userID, ReadOnly: true, RepeatableRead: !isAdmin}
			wantScopes := []store.Scope{wantStage1Scope}
			if len(tc.wantStepCounts) == 2 {
				wantScopes = append(wantScopes, store.Scope{TenantID: "tnt_1", UserID: tc.userID, ReadOnly: true})
			}

			legacyDB := sampleProjectsDB(base)
			legacySt := &projectBatchStore{db: legacyDB}
			legacyMembers, legacyInstances, legacyErr := runLegacyProjectStats(ctx, NewProjectService(legacySt, nil, nil, nil), tc.projectID)
			if tc.wantCode == "" {
				require.NoError(t, legacyErr)
				require.Equal(t, int64(6), legacySt.rtts.Load())
				require.Equal(t, int64(1), legacySt.readWriteTxs.Load())
				require.Equal(t, int64(0), legacySt.readOnlyTxs.Load())
			} else {
				require.Error(t, legacyErr)
				require.Equal(t, tc.wantCode, errs.From(legacyErr).Code)
			}

			results := make(map[string]statsResult, 2)
			for _, mode := range projectStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := sampleProjectsDB(base)
					st, baseSt := mode.make(db)
					svc := NewProjectService(st, nil, nil, nil)

					members, instances, err := svc.Stats(ctx, tc.projectID)
					require.Equal(t, int64(0), baseSt.withScopeTxCalls.Load())
					require.Equal(t, int64(0), baseSt.readWriteTxs.Load())
					require.Equal(t, int64(len(wantScopes)), baseSt.readOnlyTxs.Load())
					require.Equal(t, tc.wantQueryNames, db.queriesExecuted)

					if mode.usesBatch {
						require.Equal(t, int64(len(wantScopes)), baseSt.batchCalls.Load())
						require.Equal(t, int64(0), baseSt.withScopeCalls.Load())
						require.Equal(t, int64(len(wantScopes)), baseSt.rtts.Load())
						require.Equal(t, wantScopes, baseSt.batchScopes)
						require.Equal(t, tc.wantStepCounts, baseSt.batchStepCount)
						require.Equal(t, tc.wantDispatchedBatch, baseSt.dispatchedQueryNames)
						require.Equal(t, int64(len(tc.wantDispatchedBatch)), baseSt.dispatchedQueries.Load())
					} else {
						require.Equal(t, int64(0), baseSt.batchCalls.Load())
						require.Equal(t, int64(len(wantScopes)), baseSt.withScopeCalls.Load())
						require.Equal(t, wantScopes, baseSt.withScopeScopes)
						require.Equal(t, tc.wantDispatchedFallback, baseSt.dispatchedQueryNames)
						require.Equal(t, int64(len(tc.wantDispatchedFallback)), baseSt.dispatchedQueries.Load())
					}
					if isAdmin {
						require.Equal(t, 0, baseSt.dispatchedCount("GetProjectMemberRole"))
					}
					if tc.wantCode != "" {
						require.Equal(t, 0, baseSt.dispatchedCount("GetProjectCounts"))
					}

					if tc.wantCode != "" {
						require.Error(t, err)
						require.Equal(t, tc.wantCode, errs.From(err).Code)
						require.Equal(t, legacyErr.Error(), err.Error())
						require.Zero(t, members)
						require.Zero(t, instances)
						results[mode.name] = statsResult{errText: err.Error(), errCode: errs.From(err).Code}
						return
					}

					require.NoError(t, err)
					require.Equal(t, tc.wantMembers, members)
					require.Equal(t, tc.wantInstances, instances)
					require.Equal(t, legacyMembers, members)
					require.Equal(t, legacyInstances, instances)
					results[mode.name] = statsResult{members: members, instances: instances}
				})
			}
			if len(results) == 2 {
				require.Equal(t, results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		})
	}

	t.Run("missing_tenant_scope_short_circuits", func(t *testing.T) {
		t.Parallel()
		for _, mode := range projectStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := sampleProjectsDB(base)
				st, baseSt := mode.make(db)
				m, i, err := NewProjectService(st, nil, nil, nil).Stats(context.Background(), "prj_1")
				require.Error(t, err)
				require.Zero(t, m)
				require.Zero(t, i)
				require.Equal(t, int64(0), baseSt.rtts.Load())
				require.Equal(t, int64(0), db.queries.Load())
				require.Equal(t, int64(0), baseSt.dispatchedQueries.Load())
			})
		}
	})

	t.Run("error_propagation_and_precedence", func(t *testing.T) {
		t.Parallel()
		getProjErr := errors.New("get project timeout")
		roleErr := errors.New("member role timeout")
		countsErr := errors.New("counts timeout")

		errCases := []struct {
			name                 string
			userID               string
			tenantRole           string
			projectID            string
			failByQuery          map[string]error
			wantErr              error
			wantCode             errs.Code
			wantBatchRTTs        int64
			wantDispatchedCounts int
			wantQueryNames       []string
		}{
			{
				name:                 "tenant_admin_ignores_role_error_when_skipping_role_query",
				userID:               "usr_admin",
				tenantRole:           authz.TenantAdmin,
				projectID:            "prj_1",
				failByQuery:          map[string]error{"GetProjectMemberRole": roleErr},
				wantBatchRTTs:        2,
				wantDispatchedCounts: 1,
				wantQueryNames:       []string{"GetProject", "GetProjectCounts"},
			},
			{
				name:                 "get_project_error_beats_role_and_counts_errors",
				userID:               "usr_member",
				tenantRole:           authz.Member,
				projectID:            "prj_1",
				failByQuery:          map[string]error{"GetProject": getProjErr, "GetProjectMemberRole": roleErr, "GetProjectCounts": countsErr},
				wantErr:              getProjErr,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
				wantQueryNames:       []string{"GetProject"},
			},
			{
				name:                 "missing_project_beats_role_and_counts_errors",
				userID:               "usr_member",
				tenantRole:           authz.Member,
				projectID:            "prj_missing",
				failByQuery:          map[string]error{"GetProjectMemberRole": roleErr, "GetProjectCounts": countsErr},
				wantCode:             errs.CodeNotFound,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
				wantQueryNames:       []string{"GetProject"},
			},
			{
				name:                 "role_db_error_beats_counts_error",
				userID:               "usr_member",
				tenantRole:           authz.Member,
				projectID:            "prj_1",
				failByQuery:          map[string]error{"GetProjectMemberRole": roleErr, "GetProjectCounts": countsErr},
				wantErr:              roleErr,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
				wantQueryNames:       []string{"GetProject", "GetProjectMemberRole"},
			},
			{
				name:                 "hidden_project_not_found_beats_counts_error",
				userID:               "usr_member",
				tenantRole:           authz.Member,
				projectID:            "prj_2",
				failByQuery:          map[string]error{"GetProjectCounts": countsErr},
				wantCode:             errs.CodeNotFound,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
				wantQueryNames:       []string{"GetProject", "GetProjectMemberRole"},
			},
			{
				name:                 "permission_denied_beats_counts_error",
				userID:               "usr_weird",
				tenantRole:           authz.Member,
				projectID:            "prj_1",
				failByQuery:          map[string]error{"GetProjectCounts": countsErr},
				wantCode:             errs.CodePermissionDenied,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
				wantQueryNames:       []string{"GetProject", "GetProjectMemberRole"},
			},
			{
				name:                 "counts_error_propagates_for_tenant_admin",
				userID:               "usr_admin",
				tenantRole:           authz.TenantAdmin,
				projectID:            "prj_1",
				failByQuery:          map[string]error{"GetProjectCounts": countsErr},
				wantErr:              countsErr,
				wantBatchRTTs:        2,
				wantDispatchedCounts: 1,
				wantQueryNames:       []string{"GetProject", "GetProjectCounts"},
			},
			{
				name:                 "counts_error_propagates_for_member",
				userID:               "usr_member",
				tenantRole:           authz.Member,
				projectID:            "prj_1",
				failByQuery:          map[string]error{"GetProjectCounts": countsErr},
				wantErr:              countsErr,
				wantBatchRTTs:        2,
				wantDispatchedCounts: 1,
				wantQueryNames:       []string{"GetProject", "GetProjectMemberRole", "GetProjectCounts"},
			},
		}

		for _, tc := range errCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := projectTestCtx("tnt_1", tc.userID, tc.tenantRole, false)
				errTexts := make(map[string]string, 2)
				for _, mode := range projectStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleProjectsDB(base)
						db.failByQuery = tc.failByQuery
						st, baseSt := mode.make(db)
						m, i, err := NewProjectService(st, nil, nil, nil).Stats(ctx, tc.projectID)
						require.Equal(t, tc.wantQueryNames, db.queriesExecuted)
						require.Equal(t, tc.wantDispatchedCounts, baseSt.dispatchedCount("GetProjectCounts"))
						if mode.usesBatch {
							require.Equal(t, tc.wantBatchRTTs, baseSt.rtts.Load())
						}
						if tc.wantErr == nil && tc.wantCode == "" {
							require.NoError(t, err)
							require.Equal(t, int64(4), m)
							require.Equal(t, int64(7), i)
							errTexts[mode.name] = ""
							return
						}
						require.Error(t, err)
						require.NotErrorIs(t, err, storetest.ErrBatchQueued)
						require.Contains(t, err.Error(), "project "+tc.projectID+":")
						require.Zero(t, m)
						require.Zero(t, i)
						if tc.wantErr != nil {
							require.ErrorIs(t, err, tc.wantErr)
						}
						if tc.wantCode != "" {
							require.Equal(t, tc.wantCode, errs.From(err).Code)
						}
						errTexts[mode.name] = err.Error()
					})
				}
				if len(errTexts) == 2 {
					require.Equal(t, errTexts["WithScopeReadBatch"], errTexts["FallbackWithScope"])
				}
			})
		}
	})

	t.Run("stage2_dispatch_error_precedence", func(t *testing.T) {
		t.Parallel()
		stage2DispatchErr := errors.New("stage2 prepare GetProjectCounts failed")
		getProjErr := errors.New("stage1 GetProject failed")
		roleErr := errors.New("stage1 GetProjectMemberRole failed")

		dispatchCases := []struct {
			name                 string
			userID               string
			tenantRole           string
			superAdmin           bool
			projectID            string
			failByQuery          map[string]error
			wantErr              error
			wantCode             errs.Code
			wantBatchRTTs        int64
			wantDispatchedCounts int
		}{
			{
				name:                 "tenant_admin_missing_project_skips_stage2_dispatch",
				userID:               "usr_admin",
				tenantRole:           authz.TenantAdmin,
				projectID:            "prj_missing",
				wantCode:             errs.CodeNotFound,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
			},
			{
				name:                 "super_admin_missing_project_skips_stage2_dispatch",
				userID:               "usr_root",
				superAdmin:           true,
				projectID:            "prj_missing",
				wantCode:             errs.CodeNotFound,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
			},
			{
				name:                 "tenant_admin_cross_tenant_project_skips_stage2_dispatch",
				userID:               "usr_admin",
				tenantRole:           authz.TenantAdmin,
				projectID:            "prj_other_tenant",
				wantCode:             errs.CodeNotFound,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
			},
			{
				name:                 "super_admin_cross_tenant_project_skips_stage2_dispatch",
				userID:               "usr_root",
				superAdmin:           true,
				projectID:            "prj_other_tenant",
				wantCode:             errs.CodeNotFound,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
			},
			{
				name:                 "tenant_admin_stage1_get_project_error_skips_stage2_dispatch",
				userID:               "usr_admin",
				tenantRole:           authz.TenantAdmin,
				projectID:            "prj_1",
				failByQuery:          map[string]error{"GetProject": getProjErr},
				wantErr:              getProjErr,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
			},
			{
				name:                 "super_admin_stage1_get_project_error_skips_stage2_dispatch",
				userID:               "usr_root",
				superAdmin:           true,
				projectID:            "prj_1",
				failByQuery:          map[string]error{"GetProject": getProjErr},
				wantErr:              getProjErr,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
			},
			{
				name:                 "authorized_tenant_admin_propagates_stage2_dispatch_error",
				userID:               "usr_admin",
				tenantRole:           authz.TenantAdmin,
				projectID:            "prj_1",
				wantErr:              stage2DispatchErr,
				wantBatchRTTs:        2,
				wantDispatchedCounts: 1,
			},
			{
				name:                 "authorized_super_admin_propagates_stage2_dispatch_error",
				userID:               "usr_root",
				superAdmin:           true,
				projectID:            "prj_1",
				wantErr:              stage2DispatchErr,
				wantBatchRTTs:        2,
				wantDispatchedCounts: 1,
			},
			{
				name:                 "missing_project_skips_stage2_dispatch",
				userID:               "usr_member",
				tenantRole:           authz.Member,
				projectID:            "prj_missing",
				wantCode:             errs.CodeNotFound,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
			},
			{
				name:                 "hidden_project_skips_stage2_dispatch",
				userID:               "usr_member",
				tenantRole:           authz.Member,
				projectID:            "prj_2",
				wantCode:             errs.CodeNotFound,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
			},
			{
				name:                 "outsider_skips_stage2_dispatch",
				userID:               "usr_outside",
				tenantRole:           "",
				projectID:            "prj_1",
				wantCode:             errs.CodeNotFound,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
			},
			{
				name:                 "unknown_role_skips_stage2_dispatch",
				userID:               "usr_weird",
				tenantRole:           authz.Member,
				projectID:            "prj_1",
				wantCode:             errs.CodePermissionDenied,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
			},
			{
				name:                 "stage1_get_project_error_skips_stage2_dispatch",
				userID:               "usr_member",
				tenantRole:           authz.Member,
				projectID:            "prj_1",
				failByQuery:          map[string]error{"GetProject": getProjErr},
				wantErr:              getProjErr,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
			},
			{
				name:                 "stage1_role_error_skips_stage2_dispatch",
				userID:               "usr_member",
				tenantRole:           authz.Member,
				projectID:            "prj_1",
				failByQuery:          map[string]error{"GetProjectMemberRole": roleErr},
				wantErr:              roleErr,
				wantBatchRTTs:        1,
				wantDispatchedCounts: 0,
			},
			{
				name:                 "authorized_member_propagates_stage2_dispatch_error",
				userID:               "usr_member",
				tenantRole:           authz.Member,
				projectID:            "prj_1",
				wantErr:              stage2DispatchErr,
				wantBatchRTTs:        2,
				wantDispatchedCounts: 1,
			},
		}

		for _, tc := range dispatchCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := projectTestCtx("tnt_1", tc.userID, tc.tenantRole, tc.superAdmin)
				errTexts := make(map[string]string, 2)
				for _, mode := range projectStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleProjectsDB(base)
						db.failByQuery = tc.failByQuery
						st, baseSt := mode.make(db)
						baseSt.dispatchErrByQuery = map[string]error{"GetProjectCounts": stage2DispatchErr}

						m, i, err := NewProjectService(st, nil, nil, nil).Stats(ctx, tc.projectID)
						require.Error(t, err)
						require.NotErrorIs(t, err, storetest.ErrBatchQueued)
						require.Contains(t, err.Error(), "project "+tc.projectID+":")
						require.Zero(t, m)
						require.Zero(t, i)
						require.Equal(t, tc.wantDispatchedCounts, baseSt.dispatchedCount("GetProjectCounts"))
						if mode.usesBatch {
							require.Equal(t, tc.wantBatchRTTs, baseSt.rtts.Load())
						}
						if tc.wantErr != nil {
							require.ErrorIs(t, err, tc.wantErr)
						}
						if tc.wantCode != "" {
							require.Equal(t, tc.wantCode, errs.From(err).Code)
						}
						errTexts[mode.name] = err.Error()
					})
				}
				if len(errTexts) == 2 {
					require.Equal(t, errTexts["WithScopeReadBatch"], errTexts["FallbackWithScope"])
				}
			})
		}
	})
}

func TestProjectServiceGetReadBatch(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	type getResult struct {
		view    ProjectView
		role    string
		errText string
		errCode errs.Code
	}

	cases := []struct {
		name           string
		userID         string
		tenantRole     string
		superAdmin     bool
		extraRoles     map[string]string
		projectID      string
		wantCode       errs.Code
		wantRole       string
		wantStatus     string
		wantQueryNames []string
	}{
		{
			name:           "super_admin_no_membership",
			userID:         "usr_root",
			superAdmin:     true,
			projectID:      "prj_1",
			wantRole:       "",
			wantStatus:     domain.ProjectActive,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "super_admin_with_project_role_preserves_role",
			userID:         "usr_root_mem",
			superAdmin:     true,
			extraRoles:     map[string]string{"tnt_1:prj_1:usr_root_mem": authz.ProjectMember},
			projectID:      "prj_1",
			wantRole:       authz.ProjectMember,
			wantStatus:     domain.ProjectActive,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "tenant_admin_no_membership",
			userID:         "usr_admin",
			tenantRole:     authz.TenantAdmin,
			projectID:      "prj_2",
			wantRole:       "",
			wantStatus:     domain.ProjectActive,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "tenant_admin_with_project_admin_role",
			userID:         "usr_admin",
			tenantRole:     authz.TenantAdmin,
			projectID:      "prj_1",
			wantRole:       authz.ProjectAdmin,
			wantStatus:     domain.ProjectActive,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "member_with_project_admin_role",
			userID:         "usr_member",
			tenantRole:     authz.Member,
			projectID:      "prj_1",
			wantRole:       authz.ProjectAdmin,
			wantStatus:     domain.ProjectActive,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "member_with_project_member_role_archived_project",
			userID:         "usr_member",
			tenantRole:     authz.Member,
			projectID:      "prj_3",
			wantRole:       authz.ProjectMember,
			wantStatus:     domain.ProjectArchived,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "auditor_with_project_member_role",
			userID:         "usr_auditor",
			tenantRole:     authz.Auditor,
			projectID:      "prj_2",
			wantRole:       authz.ProjectMember,
			wantStatus:     domain.ProjectActive,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "member_without_membership_hidden_not_found",
			userID:         "usr_member",
			tenantRole:     authz.Member,
			projectID:      "prj_2",
			wantCode:       errs.CodeNotFound,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "auditor_without_membership_hidden_not_found",
			userID:         "usr_auditor",
			tenantRole:     authz.Auditor,
			projectID:      "prj_3",
			wantCode:       errs.CodeNotFound,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "outsider_with_stale_project_role_hidden_not_found",
			userID:         "usr_outside",
			tenantRole:     "",
			projectID:      "prj_1",
			wantCode:       errs.CodeNotFound,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "member_with_unrecognized_role_forbidden",
			userID:         "usr_weird",
			tenantRole:     authz.Member,
			projectID:      "prj_1",
			wantCode:       errs.CodePermissionDenied,
			wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:           "missing_project_not_found",
			userID:         "usr_admin",
			tenantRole:     authz.TenantAdmin,
			projectID:      "prj_missing",
			wantCode:       errs.CodeNotFound,
			wantQueryNames: []string{"GetProject"},
		},
		{
			name:           "cross_tenant_project_not_found",
			userID:         "usr_admin",
			tenantRole:     authz.TenantAdmin,
			projectID:      "prj_other_tenant",
			wantCode:       errs.CodeNotFound,
			wantQueryNames: []string{"GetProject"},
		},
	}

	makeDB := func(extraRoles map[string]string) *projectFakeDB {
		db := sampleProjectsDB(base)
		for k, v := range extraRoles {
			db.roles[k] = v
		}
		return db
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := projectTestCtx("tnt_1", tc.userID, tc.tenantRole, tc.superAdmin)
			wantScope := store.Scope{TenantID: "tnt_1", UserID: tc.userID, ReadOnly: true, RepeatableRead: true}

			legacyDB := makeDB(tc.extraRoles)
			legacySt := &projectBatchStore{db: legacyDB}
			legacyView, legacyRole, legacyErr := runLegacyProjectGet(ctx, NewProjectService(legacySt, nil, nil, nil), tc.projectID)
			if tc.wantCode == "" {
				require.NoError(t, legacyErr)
				require.Equal(t, int64(6), legacySt.rtts.Load())
				require.Equal(t, int64(3), legacyDB.queries.Load())
				require.Equal(t, int64(1), legacySt.readWriteTxs.Load())
			} else {
				require.Error(t, legacyErr)
				require.Equal(t, tc.wantCode, errs.From(legacyErr).Code)
			}

			results := make(map[string]getResult, 2)
			for _, mode := range projectStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := makeDB(tc.extraRoles)
					st, baseSt := mode.make(db)
					view, role, err := NewProjectService(st, nil, nil, nil).Get(ctx, tc.projectID)

					require.Equal(t, int64(0), baseSt.withScopeTxCalls.Load())
					require.Equal(t, int64(0), baseSt.readWriteTxs.Load())
					require.Equal(t, int64(1), baseSt.readOnlyTxs.Load())
					require.Equal(t, tc.wantQueryNames, db.queriesExecuted)

					if mode.usesBatch {
						require.Equal(t, int64(1), baseSt.batchCalls.Load())
						require.Equal(t, int64(0), baseSt.withScopeCalls.Load())
						require.Equal(t, int64(1), baseSt.rtts.Load())
						require.Equal(t, []store.Scope{wantScope}, baseSt.batchScopes)
						require.Equal(t, []int{2}, baseSt.batchStepCount)
						require.Equal(t, []string{"GetProject", "GetProjectMemberRole"}, baseSt.dispatchedQueryNames)
						require.Equal(t, int64(2), baseSt.dispatchedQueries.Load())
					} else {
						require.Equal(t, int64(0), baseSt.batchCalls.Load())
						require.Equal(t, int64(1), baseSt.withScopeCalls.Load())
						require.Equal(t, []store.Scope{wantScope}, baseSt.withScopeScopes)
						require.Equal(t, tc.wantQueryNames, baseSt.dispatchedQueryNames)
						require.Equal(t, int64(len(tc.wantQueryNames)), baseSt.dispatchedQueries.Load())
					}

					if tc.wantCode != "" {
						require.Error(t, err)
						require.Equal(t, tc.wantCode, errs.From(err).Code)
						require.Equal(t, legacyErr.Error(), err.Error())
						require.Equal(t, ProjectView{}, view)
						require.Empty(t, role)
						results[mode.name] = getResult{errText: err.Error(), errCode: errs.From(err).Code}
						return
					}

					require.NoError(t, err)
					require.Equal(t, int64(2), db.queries.Load())
					require.Equal(t, legacyView, view)
					require.Equal(t, legacyRole, role)
					require.Equal(t, tc.wantRole, role)
					require.Equal(t, tc.wantStatus, view.Status)
					results[mode.name] = getResult{view: view, role: role}
				})
			}
			if len(results) == 2 {
				require.Equal(t, results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		})
	}

	t.Run("missing_tenant_scope_short_circuits", func(t *testing.T) {
		t.Parallel()
		for _, mode := range projectStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := sampleProjectsDB(base)
				st, baseSt := mode.make(db)
				view, role, err := NewProjectService(st, nil, nil, nil).Get(context.Background(), "prj_1")
				require.Error(t, err)
				require.Equal(t, ProjectView{}, view)
				require.Empty(t, role)
				require.Equal(t, int64(0), baseSt.rtts.Load())
				require.Equal(t, int64(0), db.queries.Load())
			})
		}
	})

	t.Run("error_propagation_and_precedence", func(t *testing.T) {
		t.Parallel()
		getProjErr := errors.New("get project failed")
		roleErr := errors.New("get role failed")

		errCases := []struct {
			name           string
			userID         string
			tenantRole     string
			projectID      string
			failByQuery    map[string]error
			wantErr        error
			wantCode       errs.Code
			wantQueryNames []string
		}{
			{
				name:           "get_project_error_beats_role_error",
				userID:         "usr_member",
				tenantRole:     authz.Member,
				projectID:      "prj_1",
				failByQuery:    map[string]error{"GetProject": getProjErr, "GetProjectMemberRole": roleErr},
				wantErr:        getProjErr,
				wantQueryNames: []string{"GetProject"},
			},
			{
				name:           "missing_project_beats_role_error",
				userID:         "usr_member",
				tenantRole:     authz.Member,
				projectID:      "prj_missing",
				failByQuery:    map[string]error{"GetProjectMemberRole": roleErr},
				wantCode:       errs.CodeNotFound,
				wantQueryNames: []string{"GetProject"},
			},
			{
				name:           "role_db_error_propagates_for_tenant_admin",
				userID:         "usr_admin",
				tenantRole:     authz.TenantAdmin,
				projectID:      "prj_1",
				failByQuery:    map[string]error{"GetProjectMemberRole": roleErr},
				wantErr:        roleErr,
				wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
			},
			{
				name:           "role_db_error_propagates_for_member",
				userID:         "usr_member",
				tenantRole:     authz.Member,
				projectID:      "prj_1",
				failByQuery:    map[string]error{"GetProjectMemberRole": roleErr},
				wantErr:        roleErr,
				wantQueryNames: []string{"GetProject", "GetProjectMemberRole"},
			},
		}

		for _, tc := range errCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := projectTestCtx("tnt_1", tc.userID, tc.tenantRole, false)
				errTexts := make(map[string]string, 2)
				for _, mode := range projectStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleProjectsDB(base)
						db.failByQuery = tc.failByQuery
						st, baseSt := mode.make(db)
						view, role, err := NewProjectService(st, nil, nil, nil).Get(ctx, tc.projectID)
						require.Error(t, err)
						require.NotErrorIs(t, err, storetest.ErrBatchQueued)
						require.Contains(t, err.Error(), "project "+tc.projectID+":")
						require.Equal(t, ProjectView{}, view)
						require.Empty(t, role)
						require.Equal(t, tc.wantQueryNames, db.queriesExecuted)
						if mode.usesBatch {
							require.Equal(t, int64(1), baseSt.rtts.Load())
						}
						if tc.wantErr != nil {
							require.ErrorIs(t, err, tc.wantErr)
						}
						if tc.wantCode != "" {
							require.Equal(t, tc.wantCode, errs.From(err).Code)
						}
						errTexts[mode.name] = err.Error()
					})
				}
				if len(errTexts) == 2 {
					require.Equal(t, errTexts["WithScopeReadBatch"], errTexts["FallbackWithScope"])
				}
			})
		}
	})
}

func TestProjectServiceListMembersReadBatch(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	type listMembersResult struct {
		page    *ProjectMemberPage
		errText string
		errCode errs.Code
	}

	cases := []struct {
		name                   string
		userID                 string
		tenantRole             string
		superAdmin             bool
		projectID              string
		wantCode               errs.Code
		wantUserIDs            []string
		wantStepCounts         []int
		wantQueryNames         []string
		wantDispatchedBatch    []string
		wantDispatchedFallback []string
	}{
		{
			name:                   "super_admin_skips_role_lookup",
			userID:                 "usr_root",
			superAdmin:             true,
			projectID:              "prj_1",
			wantUserIDs:            []string{"usr_admin", "usr_member", "usr_pct", "usr_zeta"},
			wantStepCounts:         []int{1, 1},
			wantQueryNames:         []string{"GetProject", "ListProjectMembers"},
			wantDispatchedBatch:    []string{"GetProject", "ListProjectMembers"},
			wantDispatchedFallback: []string{"GetProject", "ListProjectMembers"},
		},
		{
			name:                   "tenant_admin_no_membership_skips_role_lookup",
			userID:                 "usr_admin",
			tenantRole:             authz.TenantAdmin,
			projectID:              "prj_2",
			wantUserIDs:            []string{"usr_auditor"},
			wantStepCounts:         []int{1, 1},
			wantQueryNames:         []string{"GetProject", "ListProjectMembers"},
			wantDispatchedBatch:    []string{"GetProject", "ListProjectMembers"},
			wantDispatchedFallback: []string{"GetProject", "ListProjectMembers"},
		},
		{
			name:                   "tenant_admin_with_project_admin_skips_role_lookup",
			userID:                 "usr_admin",
			tenantRole:             authz.TenantAdmin,
			projectID:              "prj_1",
			wantUserIDs:            []string{"usr_admin", "usr_member", "usr_pct", "usr_zeta"},
			wantStepCounts:         []int{1, 1},
			wantQueryNames:         []string{"GetProject", "ListProjectMembers"},
			wantDispatchedBatch:    []string{"GetProject", "ListProjectMembers"},
			wantDispatchedFallback: []string{"GetProject", "ListProjectMembers"},
		},
		{
			name:                   "member_with_project_admin_role",
			userID:                 "usr_member",
			tenantRole:             authz.Member,
			projectID:              "prj_1",
			wantUserIDs:            []string{"usr_admin", "usr_member", "usr_pct", "usr_zeta"},
			wantStepCounts:         []int{2, 1},
			wantQueryNames:         []string{"GetProject", "GetProjectMemberRole", "ListProjectMembers"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole", "ListProjectMembers"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole", "ListProjectMembers"},
		},
		{
			name:                   "member_with_project_member_role_empty_archived_project",
			userID:                 "usr_member",
			tenantRole:             authz.Member,
			projectID:              "prj_3",
			wantUserIDs:            []string{},
			wantStepCounts:         []int{2, 1},
			wantQueryNames:         []string{"GetProject", "GetProjectMemberRole", "ListProjectMembers"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole", "ListProjectMembers"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole", "ListProjectMembers"},
		},
		{
			name:                   "auditor_with_project_member_role",
			userID:                 "usr_auditor",
			tenantRole:             authz.Auditor,
			projectID:              "prj_2",
			wantUserIDs:            []string{"usr_auditor"},
			wantStepCounts:         []int{2, 1},
			wantQueryNames:         []string{"GetProject", "GetProjectMemberRole", "ListProjectMembers"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole", "ListProjectMembers"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole", "ListProjectMembers"},
		},
		{
			name:                   "member_without_membership_hidden_not_found",
			userID:                 "usr_member",
			tenantRole:             authz.Member,
			projectID:              "prj_2",
			wantCode:               errs.CodeNotFound,
			wantStepCounts:         []int{2},
			wantQueryNames:         []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:                   "auditor_without_membership_hidden_not_found",
			userID:                 "usr_auditor",
			tenantRole:             authz.Auditor,
			projectID:              "prj_3",
			wantCode:               errs.CodeNotFound,
			wantStepCounts:         []int{2},
			wantQueryNames:         []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:                   "outsider_with_stale_project_role_hidden_not_found",
			userID:                 "usr_outside",
			tenantRole:             "",
			projectID:              "prj_1",
			wantCode:               errs.CodeNotFound,
			wantStepCounts:         []int{2},
			wantQueryNames:         []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:                   "member_with_unrecognized_role_forbidden",
			userID:                 "usr_weird",
			tenantRole:             authz.Member,
			projectID:              "prj_1",
			wantCode:               errs.CodePermissionDenied,
			wantStepCounts:         []int{2},
			wantQueryNames:         []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedFallback: []string{"GetProject", "GetProjectMemberRole"},
		},
		{
			name:                   "missing_project_not_found",
			userID:                 "usr_admin",
			tenantRole:             authz.TenantAdmin,
			projectID:              "prj_missing",
			wantCode:               errs.CodeNotFound,
			wantStepCounts:         []int{1},
			wantQueryNames:         []string{"GetProject"},
			wantDispatchedBatch:    []string{"GetProject"},
			wantDispatchedFallback: []string{"GetProject"},
		},
		{
			name:                   "cross_tenant_project_not_found",
			userID:                 "usr_member",
			tenantRole:             authz.Member,
			projectID:              "prj_other_tenant",
			wantCode:               errs.CodeNotFound,
			wantStepCounts:         []int{2},
			wantQueryNames:         []string{"GetProject"},
			wantDispatchedBatch:    []string{"GetProject", "GetProjectMemberRole"},
			wantDispatchedFallback: []string{"GetProject"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := projectTestCtx("tnt_1", tc.userID, tc.tenantRole, tc.superAdmin)
			isAdmin := tc.superAdmin || tc.tenantRole == authz.TenantAdmin
			wantStage1Scope := store.Scope{TenantID: "tnt_1", UserID: tc.userID, ReadOnly: true, RepeatableRead: !isAdmin}
			wantScopes := []store.Scope{wantStage1Scope}
			if len(tc.wantStepCounts) == 2 {
				wantScopes = append(wantScopes, store.Scope{TenantID: "tnt_1", UserID: tc.userID, ReadOnly: true})
			}

			legacyDB := sampleProjectsDB(base)
			legacySt := &projectBatchStore{db: legacyDB}
			legacyPage, legacyErr := runLegacyProjectListMembers(ctx, NewProjectService(legacySt, nil, nil, nil), tc.projectID, "", nil, 10, "")
			if tc.wantCode == "" {
				require.NoError(t, legacyErr)
				require.Equal(t, int64(6), legacySt.rtts.Load())
				require.Equal(t, int64(1), legacySt.readWriteTxs.Load())
				require.Equal(t, int64(0), legacySt.readOnlyTxs.Load())
			} else {
				require.Error(t, legacyErr)
				require.Equal(t, tc.wantCode, errs.From(legacyErr).Code)
			}

			results := make(map[string]listMembersResult, 2)
			for _, mode := range projectStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := sampleProjectsDB(base)
					st, baseSt := mode.make(db)
					page, err := NewProjectService(st, nil, nil, nil).ListMembers(ctx, tc.projectID, "", nil, 10, "")

					require.Equal(t, int64(0), baseSt.withScopeTxCalls.Load())
					require.Equal(t, int64(0), baseSt.readWriteTxs.Load())
					require.Equal(t, int64(len(wantScopes)), baseSt.readOnlyTxs.Load())
					require.Equal(t, tc.wantQueryNames, db.queriesExecuted)

					if mode.usesBatch {
						require.Equal(t, int64(len(wantScopes)), baseSt.batchCalls.Load())
						require.Equal(t, int64(0), baseSt.withScopeCalls.Load())
						require.Equal(t, int64(len(wantScopes)), baseSt.rtts.Load())
						require.Equal(t, wantScopes, baseSt.batchScopes)
						require.Equal(t, tc.wantStepCounts, baseSt.batchStepCount)
						require.Equal(t, tc.wantDispatchedBatch, baseSt.dispatchedQueryNames)
						require.Equal(t, int64(len(tc.wantDispatchedBatch)), baseSt.dispatchedQueries.Load())
					} else {
						require.Equal(t, int64(0), baseSt.batchCalls.Load())
						require.Equal(t, int64(len(wantScopes)), baseSt.withScopeCalls.Load())
						require.Equal(t, wantScopes, baseSt.withScopeScopes)
						require.Equal(t, tc.wantDispatchedFallback, baseSt.dispatchedQueryNames)
						require.Equal(t, int64(len(tc.wantDispatchedFallback)), baseSt.dispatchedQueries.Load())
					}
					if isAdmin {
						require.Equal(t, 0, baseSt.dispatchedCount("GetProjectMemberRole"))
					}
					if tc.wantCode != "" {
						require.Equal(t, 0, baseSt.dispatchedCount("ListProjectMembers"))
					}

					if tc.wantCode != "" {
						require.Error(t, err)
						require.Equal(t, tc.wantCode, errs.From(err).Code)
						require.Equal(t, legacyErr.Error(), err.Error())
						require.Nil(t, page)
						results[mode.name] = listMembersResult{errText: err.Error(), errCode: errs.From(err).Code}
						return
					}

					require.NoError(t, err)
					require.Equal(t, legacyPage, page)
					gotIDs := make([]string, 0, len(page.Items))
					for _, item := range page.Items {
						gotIDs = append(gotIDs, item.UserID)
					}
					require.Equal(t, tc.wantUserIDs, gotIDs)
					require.Len(t, db.listMembersParams, 1)
					require.NotNil(t, db.listMembersParams[0].UserIds)
					require.Empty(t, db.listMembersParams[0].UserIds)
					results[mode.name] = listMembersResult{page: page}
				})
			}
			if len(results) == 2 {
				require.Equal(t, results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		})
	}

	t.Run("pagination_filters_and_like_escape", func(t *testing.T) {
		t.Parallel()
		ctx := projectTestCtx("tnt_1", "usr_member", authz.Member, false)
		for _, mode := range projectStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := sampleProjectsDB(base)
				st, baseSt := mode.make(db)
				svc := NewProjectService(st, nil, nil, nil)

				page1, err := svc.ListMembers(ctx, "prj_1", "", nil, 2, "")
				require.NoError(t, err)
				require.Len(t, page1.Items, 2)
				require.Equal(t, "usr_admin", page1.Items[0].UserID)
				require.Equal(t, "usr_member", page1.Items[1].UserID)
				require.NotEmpty(t, page1.NextPageToken)

				page2, err := svc.ListMembers(ctx, "prj_1", "", nil, 1, page1.NextPageToken)
				require.NoError(t, err)
				require.Len(t, page2.Items, 1)
				require.Equal(t, "usr_pct", page2.Items[0].UserID)
				require.NotEmpty(t, page2.NextPageToken)

				page3, err := svc.ListMembers(ctx, "prj_1", "", nil, 2, page2.NextPageToken)
				require.NoError(t, err)
				require.Len(t, page3.Items, 1)
				require.Equal(t, "usr_zeta", page3.Items[0].UserID)
				require.Empty(t, page3.NextPageToken)

				filtered, err := svc.ListMembers(ctx, "prj_1", " 100%_ops ", []string{"usr_pct", "usr_zeta"}, 10, "")
				require.NoError(t, err)
				require.Len(t, filtered.Items, 1)
				require.Equal(t, "usr_pct", filtered.Items[0].UserID)
				require.Equal(t, "100%_ops@acme.test", filtered.Items[0].Email)
				require.Equal(t, "Carol_Ops", filtered.Items[0].Name)

				lastParam := db.listMembersParams[len(db.listMembersParams)-1]
				require.True(t, lastParam.Q.Valid)
				require.Equal(t, `100\%\_ops`, lastParam.Q.String)
				require.Equal(t, []string{"usr_pct", "usr_zeta"}, lastParam.UserIds)

				if mode.usesBatch {
					require.Equal(t, int64(8), baseSt.batchCalls.Load())
					require.Equal(t, int64(8), baseSt.rtts.Load())
				}
			})
		}
	})

	t.Run("validation_and_missing_scope_short_circuit", func(t *testing.T) {
		t.Parallel()
		for _, mode := range projectStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := sampleProjectsDB(base)
				st, baseSt := mode.make(db)
				svc := NewProjectService(st, nil, nil, nil)

				page, err := svc.ListMembers(context.Background(), "prj_1", "", nil, 10, "invalid-token")
				require.Nil(t, page)
				require.Equal(t, errs.CodeInvalidArgument, errs.From(err).Code)
				require.Equal(t, int64(0), baseSt.rtts.Load())
				require.Equal(t, int64(0), db.queries.Load())
				require.Equal(t, int64(0), baseSt.dispatchedQueries.Load())

				page, err = svc.ListMembers(context.Background(), "prj_1", "", nil, 10, "")
				require.Nil(t, page)
				require.Error(t, err)
				require.Equal(t, int64(0), baseSt.rtts.Load())
				require.Equal(t, int64(0), db.queries.Load())
				require.Equal(t, int64(0), baseSt.dispatchedQueries.Load())
			})
		}
	})

	t.Run("error_propagation_and_precedence", func(t *testing.T) {
		t.Parallel()
		getProjErr := errors.New("get project timeout")
		roleErr := errors.New("get role timeout")
		listErr := errors.New("list members timeout")

		errCases := []struct {
			name               string
			userID             string
			tenantRole         string
			projectID          string
			failByQuery        map[string]error
			wantErr            error
			wantCode           errs.Code
			wantBatchRTTs      int64
			wantDispatchedList int
			wantQueryNames     []string
		}{
			{
				name:               "tenant_admin_ignores_role_error_when_skipping_role_query",
				userID:             "usr_admin",
				tenantRole:         authz.TenantAdmin,
				projectID:          "prj_1",
				failByQuery:        map[string]error{"GetProjectMemberRole": roleErr},
				wantBatchRTTs:      2,
				wantDispatchedList: 1,
				wantQueryNames:     []string{"GetProject", "ListProjectMembers"},
			},
			{
				name:               "get_project_error_beats_role_and_list_errors",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_1",
				failByQuery:        map[string]error{"GetProject": getProjErr, "GetProjectMemberRole": roleErr, "ListProjectMembers": listErr},
				wantErr:            getProjErr,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
				wantQueryNames:     []string{"GetProject"},
			},
			{
				name:               "missing_project_beats_role_and_list_errors",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_missing",
				failByQuery:        map[string]error{"GetProjectMemberRole": roleErr, "ListProjectMembers": listErr},
				wantCode:           errs.CodeNotFound,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
				wantQueryNames:     []string{"GetProject"},
			},
			{
				name:               "role_db_error_beats_list_error",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_1",
				failByQuery:        map[string]error{"GetProjectMemberRole": roleErr, "ListProjectMembers": listErr},
				wantErr:            roleErr,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
				wantQueryNames:     []string{"GetProject", "GetProjectMemberRole"},
			},
			{
				name:               "hidden_project_not_found_beats_list_error",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_2",
				failByQuery:        map[string]error{"ListProjectMembers": listErr},
				wantCode:           errs.CodeNotFound,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
				wantQueryNames:     []string{"GetProject", "GetProjectMemberRole"},
			},
			{
				name:               "permission_denied_beats_list_error",
				userID:             "usr_weird",
				tenantRole:         authz.Member,
				projectID:          "prj_1",
				failByQuery:        map[string]error{"ListProjectMembers": listErr},
				wantCode:           errs.CodePermissionDenied,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
				wantQueryNames:     []string{"GetProject", "GetProjectMemberRole"},
			},
			{
				name:               "list_error_propagates_for_tenant_admin",
				userID:             "usr_admin",
				tenantRole:         authz.TenantAdmin,
				projectID:          "prj_1",
				failByQuery:        map[string]error{"ListProjectMembers": listErr},
				wantErr:            listErr,
				wantBatchRTTs:      2,
				wantDispatchedList: 1,
				wantQueryNames:     []string{"GetProject", "ListProjectMembers"},
			},
			{
				name:               "list_error_propagates_for_member",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_1",
				failByQuery:        map[string]error{"ListProjectMembers": listErr},
				wantErr:            listErr,
				wantBatchRTTs:      2,
				wantDispatchedList: 1,
				wantQueryNames:     []string{"GetProject", "GetProjectMemberRole", "ListProjectMembers"},
			},
		}

		for _, tc := range errCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := projectTestCtx("tnt_1", tc.userID, tc.tenantRole, false)
				errTexts := make(map[string]string, 2)
				for _, mode := range projectStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleProjectsDB(base)
						db.failByQuery = tc.failByQuery
						st, baseSt := mode.make(db)
						page, err := NewProjectService(st, nil, nil, nil).ListMembers(ctx, tc.projectID, "", nil, 10, "")
						require.Equal(t, tc.wantQueryNames, db.queriesExecuted)
						require.Equal(t, tc.wantDispatchedList, baseSt.dispatchedCount("ListProjectMembers"))
						if mode.usesBatch {
							require.Equal(t, tc.wantBatchRTTs, baseSt.rtts.Load())
						}
						if tc.wantErr == nil && tc.wantCode == "" {
							require.NoError(t, err)
							require.NotNil(t, page)
							require.Len(t, page.Items, 4)
							errTexts[mode.name] = ""
							return
						}
						require.Error(t, err)
						require.NotErrorIs(t, err, storetest.ErrBatchQueued)
						require.Contains(t, err.Error(), "project "+tc.projectID+":")
						require.Nil(t, page)
						if tc.wantErr != nil {
							require.ErrorIs(t, err, tc.wantErr)
						}
						if tc.wantCode != "" {
							require.Equal(t, tc.wantCode, errs.From(err).Code)
						}
						errTexts[mode.name] = err.Error()
					})
				}
				if len(errTexts) == 2 {
					require.Equal(t, errTexts["WithScopeReadBatch"], errTexts["FallbackWithScope"])
				}
			})
		}
	})

	t.Run("stage2_dispatch_error_precedence", func(t *testing.T) {
		t.Parallel()
		stage2DispatchErr := errors.New("stage2 prepare ListProjectMembers failed")
		getProjErr := errors.New("stage1 GetProject failed")
		roleErr := errors.New("stage1 GetProjectMemberRole failed")

		dispatchCases := []struct {
			name               string
			userID             string
			tenantRole         string
			superAdmin         bool
			projectID          string
			failByQuery        map[string]error
			wantErr            error
			wantCode           errs.Code
			wantBatchRTTs      int64
			wantDispatchedList int
		}{
			{
				name:               "tenant_admin_missing_project_skips_stage2_dispatch",
				userID:             "usr_admin",
				tenantRole:         authz.TenantAdmin,
				projectID:          "prj_missing",
				wantCode:           errs.CodeNotFound,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
			},
			{
				name:               "super_admin_missing_project_skips_stage2_dispatch",
				userID:             "usr_root",
				superAdmin:         true,
				projectID:          "prj_missing",
				wantCode:           errs.CodeNotFound,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
			},
			{
				name:               "tenant_admin_cross_tenant_project_skips_stage2_dispatch",
				userID:             "usr_admin",
				tenantRole:         authz.TenantAdmin,
				projectID:          "prj_other_tenant",
				wantCode:           errs.CodeNotFound,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
			},
			{
				name:               "super_admin_cross_tenant_project_skips_stage2_dispatch",
				userID:             "usr_root",
				superAdmin:         true,
				projectID:          "prj_other_tenant",
				wantCode:           errs.CodeNotFound,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
			},
			{
				name:               "tenant_admin_stage1_get_project_error_skips_stage2_dispatch",
				userID:             "usr_admin",
				tenantRole:         authz.TenantAdmin,
				projectID:          "prj_1",
				failByQuery:        map[string]error{"GetProject": getProjErr},
				wantErr:            getProjErr,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
			},
			{
				name:               "super_admin_stage1_get_project_error_skips_stage2_dispatch",
				userID:             "usr_root",
				superAdmin:         true,
				projectID:          "prj_1",
				failByQuery:        map[string]error{"GetProject": getProjErr},
				wantErr:            getProjErr,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
			},
			{
				name:               "authorized_tenant_admin_propagates_stage2_dispatch_error",
				userID:             "usr_admin",
				tenantRole:         authz.TenantAdmin,
				projectID:          "prj_1",
				wantErr:            stage2DispatchErr,
				wantBatchRTTs:      2,
				wantDispatchedList: 1,
			},
			{
				name:               "authorized_super_admin_propagates_stage2_dispatch_error",
				userID:             "usr_root",
				superAdmin:         true,
				projectID:          "prj_1",
				wantErr:            stage2DispatchErr,
				wantBatchRTTs:      2,
				wantDispatchedList: 1,
			},
			{
				name:               "missing_project_skips_stage2_dispatch",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_missing",
				wantCode:           errs.CodeNotFound,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
			},
			{
				name:               "hidden_project_skips_stage2_dispatch",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_2",
				wantCode:           errs.CodeNotFound,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
			},
			{
				name:               "outsider_skips_stage2_dispatch",
				userID:             "usr_outside",
				tenantRole:         "",
				projectID:          "prj_1",
				wantCode:           errs.CodeNotFound,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
			},
			{
				name:               "unknown_role_skips_stage2_dispatch",
				userID:             "usr_weird",
				tenantRole:         authz.Member,
				projectID:          "prj_1",
				wantCode:           errs.CodePermissionDenied,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
			},
			{
				name:               "stage1_get_project_error_skips_stage2_dispatch",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_1",
				failByQuery:        map[string]error{"GetProject": getProjErr},
				wantErr:            getProjErr,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
			},
			{
				name:               "stage1_role_error_skips_stage2_dispatch",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_1",
				failByQuery:        map[string]error{"GetProjectMemberRole": roleErr},
				wantErr:            roleErr,
				wantBatchRTTs:      1,
				wantDispatchedList: 0,
			},
			{
				name:               "authorized_member_propagates_stage2_dispatch_error",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_1",
				wantErr:            stage2DispatchErr,
				wantBatchRTTs:      2,
				wantDispatchedList: 1,
			},
		}

		for _, tc := range dispatchCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := projectTestCtx("tnt_1", tc.userID, tc.tenantRole, tc.superAdmin)
				errTexts := make(map[string]string, 2)
				for _, mode := range projectStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleProjectsDB(base)
						db.failByQuery = tc.failByQuery
						st, baseSt := mode.make(db)
						baseSt.dispatchErrByQuery = map[string]error{"ListProjectMembers": stage2DispatchErr}

						page, err := NewProjectService(st, nil, nil, nil).ListMembers(ctx, tc.projectID, "", nil, 10, "")
						require.Error(t, err)
						require.NotErrorIs(t, err, storetest.ErrBatchQueued)
						require.Contains(t, err.Error(), "project "+tc.projectID+":")
						require.Nil(t, page)
						require.Equal(t, tc.wantDispatchedList, baseSt.dispatchedCount("ListProjectMembers"))
						if mode.usesBatch {
							require.Equal(t, tc.wantBatchRTTs, baseSt.rtts.Load())
						}
						if tc.wantErr != nil {
							require.ErrorIs(t, err, tc.wantErr)
						}
						if tc.wantCode != "" {
							require.Equal(t, tc.wantCode, errs.From(err).Code)
						}
						errTexts[mode.name] = err.Error()
					})
				}
				if len(errTexts) == 2 {
					require.Equal(t, errTexts["WithScopeReadBatch"], errTexts["FallbackWithScope"])
				}
			})
		}
	})
}

func TestProjectServiceWritePathKeepsWithProjectTx(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	db := sampleProjectsDB(base)
	st := &projectBatchStore{db: db}
	svc := NewProjectService(st, nil, nil, nil)
	ctx := projectTestCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	newName := "Alpha Renamed"
	_, err := svc.Update(ctx, "prj_1", ProjectUpdate{Name: &newName})
	require.Error(t, err)
	require.Equal(t, int64(0), st.batchCalls.Load(), "write path must not use WithScopeReadBatch")
	require.Equal(t, int64(1), st.withScopeTxCalls.Load(), "write path must keep RW WithScopeTx")
	require.Equal(t, int64(1), st.readWriteTxs.Load())
	require.Equal(t, int64(0), st.readOnlyTxs.Load())
	require.Equal(t, []store.Scope{{TenantID: "tnt_1", UserID: "usr_admin"}}, st.withScopeTxScope)
}

func BenchmarkProjectServiceReadsBatch(b *testing.B) {
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	adminCtx := projectTestCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
	memberCtx := projectTestCtx("tnt_1", "usr_member", authz.Member, false)

	newBenchHarness := func(rttDelay time.Duration) (*projectFakeDB, *projectBatchStore, *ProjectService) {
		db := sampleProjectsDB(base)
		db.skipHistory = true
		st := &projectBatchStore{db: db, rttDelay: rttDelay, skipHistory: true}
		return db, st, NewProjectService(st, nil, nil, nil)
	}

	report := func(b *testing.B, st *projectBatchStore) {
		b.Helper()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(st.readWriteTxs.Load())/float64(b.N), "rw_tx/op")
		b.ReportMetric(float64(st.readOnlyTxs.Load())/float64(b.N), "ro_tx/op")
		b.ReportMetric(float64(st.dispatchedQueries.Load())/float64(b.N), "queries/op")
	}

	for _, rttDelay := range []time.Duration{0, time.Millisecond} {
		suffix := "0ms"
		if rttDelay > 0 {
			suffix = "1ms"
		}

		for _, actor := range []struct {
			name            string
			ctx             context.Context
			statsAfterLabel string
			listAfterLabel  string
		}{
			{name: "TenantAdmin", ctx: adminCtx, statsAfterLabel: "after-RO-2rtt-", listAfterLabel: "after-RO-2rtt-"},
			{name: "ProjectMember", ctx: memberCtx, statsAfterLabel: "after-RO-2rtt-", listAfterLabel: "after-RO-2rtt-"},
		} {
			b.Run("Stats/"+actor.name+"/before-RW-6rtt-"+suffix, func(b *testing.B) {
				_, st, svc := newBenchHarness(rttDelay)
				b.ResetTimer()
				for b.Loop() {
					if _, _, err := runLegacyProjectStats(actor.ctx, svc, "prj_1"); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				report(b, st)
			})

			b.Run("Stats/"+actor.name+"/"+actor.statsAfterLabel+suffix, func(b *testing.B) {
				_, st, svc := newBenchHarness(rttDelay)
				b.ResetTimer()
				for b.Loop() {
					if _, _, err := svc.Stats(actor.ctx, "prj_1"); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				report(b, st)
			})

			b.Run("Get/"+actor.name+"/before-RW-6rtt-"+suffix, func(b *testing.B) {
				_, st, svc := newBenchHarness(rttDelay)
				b.ResetTimer()
				for b.Loop() {
					if _, _, err := runLegacyProjectGet(actor.ctx, svc, "prj_1"); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				report(b, st)
			})

			b.Run("Get/"+actor.name+"/after-RO-1rtt-"+suffix, func(b *testing.B) {
				_, st, svc := newBenchHarness(rttDelay)
				b.ResetTimer()
				for b.Loop() {
					if _, _, err := svc.Get(actor.ctx, "prj_1"); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				report(b, st)
			})

			b.Run("ListMembers/"+actor.name+"/before-RW-6rtt-"+suffix, func(b *testing.B) {
				_, st, svc := newBenchHarness(rttDelay)
				b.ResetTimer()
				for b.Loop() {
					if _, err := runLegacyProjectListMembers(actor.ctx, svc, "prj_1", "", nil, 10, ""); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				report(b, st)
			})

			b.Run("ListMembers/"+actor.name+"/"+actor.listAfterLabel+suffix, func(b *testing.B) {
				_, st, svc := newBenchHarness(rttDelay)
				b.ResetTimer()
				for b.Loop() {
					if _, err := svc.ListMembers(actor.ctx, "prj_1", "", nil, 10, ""); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				report(b, st)
			})
		}
	}
}
