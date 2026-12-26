package service

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/opengent7/opengent/server/internal/tenant"
)

type projectFakeDB struct {
	mu          sync.Mutex
	projects    []sqlc.Project
	roles       map[string]string
	counts      map[string]sqlc.GetProjectCountsRow
	failQuery   string
	failErr     error
	skipHistory bool

	queriesExecuted []string
	listAllParams   []sqlc.ListProjectsPageParams
	listMemParams   []sqlc.ListProjectsForMemberPageParams
	queries         atomic.Int64
}

func (d *projectFakeDB) recordQuery(name string) {
	d.queries.Add(1)
	if !d.skipHistory {
		d.mu.Lock()
		d.queriesExecuted = append(d.queriesExecuted, name)
		d.mu.Unlock()
	}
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
		if !d.skipHistory {
			d.mu.Lock()
			d.listAllParams = append(d.listAllParams, param)
			d.mu.Unlock()
		}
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
		if !d.skipHistory {
			d.mu.Lock()
			d.listMemParams = append(d.listMemParams, param)
			d.mu.Unlock()
		}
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

	default:
		return nil, fmt.Errorf("unexpected Query in projectFakeDB: %s", query)
	}
}

func (d *projectFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetProject "):
		d.recordQuery("GetProject")
		if d.failQuery == "GetProject" {
			return errRow{err: d.failErr}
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
		if d.failQuery == "GetProjectMemberRole" {
			return errRow{err: d.failErr}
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
		if d.failQuery == "GetProjectCounts" {
			return errRow{err: d.failErr}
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

type projectBatchStore struct {
	db          *projectFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu               sync.Mutex
	batchScopes      []store.Scope
	batchStepCount   []int
	withScopeScopes  []store.Scope
	withScopeTxScope []store.Scope

	batchCalls       atomic.Int64
	withScopeCalls   atomic.Int64
	withScopeTxCalls atomic.Int64
	rtts             atomic.Int64
}

func (s *projectBatchStore) chargeRTT(ctx context.Context, n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		timer := time.NewTimer(time.Duration(n) * s.rttDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (s *projectBatchStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *projectBatchStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.chargeRTT(ctx, 1)
	err := fn(sqlc.New(&envGateCountingDBTX{db: s.db, onCall: func() { s.chargeRTT(ctx, 1) }}))
	s.chargeRTT(ctx, 1)
	return err
}

func (s *projectBatchStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withScopeTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeTxScope = append(s.withScopeTxScope, scope)
		s.mu.Unlock()
	}
	s.chargeRTT(ctx, 2)
	err := fn(sqlc.New(&envGateCountingDBTX{db: s.db, onCall: func() { s.chargeRTT(ctx, 1) }}), nil)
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
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCount = append(s.batchStepCount, len(steps))
		s.mu.Unlock()
	}

	capDB := &notifCaptureDBTX{}
	capQ := sqlc.New(capDB)
	captured := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("projectBatchStore.WithScopeReadBatch: step %d is nil", i)
		}
		before := capDB.queued
		err := step(capQ)
		if err != nil && !errors.Is(err, errTestBatchQueued) {
			return err
		}
		delta := capDB.queued - before
		if delta > 1 {
			return fmt.Errorf("projectBatchStore.WithScopeReadBatch: step %d queued %d queries (max 1)", i, delta)
		}
		captured[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	s.chargeRTT(ctx, 1)

	var replayCalls int
	repQ := sqlc.New(&envGateCountingDBTX{db: s.db, onCall: func() { replayCalls++ }})
	for i, step := range steps {
		before := replayCalls
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := replayCalls - before; consumed != captured[i] {
			return fmt.Errorf("projectBatchStore.WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, captured[i])
		}
	}
	return nil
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
			require.Equal(t, int64(12), oldSt.rtts.Load(), "legacy Get+Stats takes 12 RTTs (2x WithScopeTx + 6 queries)")
			require.Equal(t, int64(6), oldDB.queries.Load(), "legacy Get+Stats runs 6 queries")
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

func runLegacyProjectList(ctx context.Context, st Store, listAll bool, tenantID, userID string, size int) error {
	sc := store.Scope{TenantID: tenantID, UserID: userID}
	return st.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		if _, err := q.ListMyProjectRoles(ctx, sqlc.ListMyProjectRolesParams{TenantID: tenantID, UserID: userID}); err != nil {
			return err
		}
		if listAll {
			_, err := q.ListProjectsPage(ctx, sqlc.ListProjectsPageParams{TenantID: tenantID, PageLimit: pageLimit(size)})
			return err
		}
		_, err := q.ListProjectsForMemberPage(ctx, sqlc.ListProjectsForMemberPageParams{
			TenantID: tenantID, UserID: userID, PageLimit: pageLimit(size),
		})
		return err
	})
}

func BenchmarkProjectServiceListBeforeAfter(b *testing.B) {
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	adminCtx := projectTestCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
	memberCtx := projectTestCtx("tnt_1", "usr_member", authz.Member, false)

	for _, tc := range []struct {
		name     string
		rttDelay time.Duration
	}{
		{name: "0ms", rttDelay: 0},
		{name: "1ms", rttDelay: time.Millisecond},
	} {
		b.Run("before_admin_4rtt_"+tc.name, func(b *testing.B) {
			db := sampleProjectsDB(base)
			db.skipHistory = true
			st := &projectBatchStore{db: db, rttDelay: tc.rttDelay, skipHistory: true}
			b.ResetTimer()
			for b.Loop() {
				if err := runLegacyProjectList(adminCtx, st, true, "tnt_1", "usr_admin", 20); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("after_admin_1rtt_"+tc.name, func(b *testing.B) {
			db := sampleProjectsDB(base)
			db.skipHistory = true
			st := &projectBatchStore{db: db, rttDelay: tc.rttDelay, skipHistory: true}
			svc := NewProjectService(st, nil, nil, nil)
			b.ResetTimer()
			for b.Loop() {
				if _, err := svc.List(adminCtx, 20, ""); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("before_member_4rtt_"+tc.name, func(b *testing.B) {
			db := sampleProjectsDB(base)
			db.skipHistory = true
			st := &projectBatchStore{db: db, rttDelay: tc.rttDelay, skipHistory: true}
			b.ResetTimer()
			for b.Loop() {
				if err := runLegacyProjectList(memberCtx, st, false, "tnt_1", "usr_member", 20); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("after_member_1rtt_"+tc.name, func(b *testing.B) {
			db := sampleProjectsDB(base)
			db.skipHistory = true
			st := &projectBatchStore{db: db, rttDelay: tc.rttDelay, skipHistory: true}
			svc := NewProjectService(st, nil, nil, nil)
			b.ResetTimer()
			for b.Loop() {
				if _, err := svc.List(memberCtx, 20, ""); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	}
}

func BenchmarkProjectServiceGetWithStatsBeforeAfter(b *testing.B) {
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	ctx := projectTestCtx("tnt_1", "usr_member", authz.Member, false)

	for _, tc := range []struct {
		name     string
		rttDelay time.Duration
	}{
		{name: "0ms", rttDelay: 0},
		{name: "1ms", rttDelay: time.Millisecond},
	} {
		b.Run("before_GetPlusStats_12rtt_"+tc.name, func(b *testing.B) {
			db := sampleProjectsDB(base)
			db.skipHistory = true
			st := &projectBatchStore{db: db, rttDelay: tc.rttDelay, skipHistory: true}
			svc := NewProjectService(st, nil, nil, nil)
			b.ResetTimer()
			for b.Loop() {
				p, _, err := svc.Get(ctx, "prj_1")
				if err != nil {
					b.Fatal(err)
				}
				if _, _, err := svc.Stats(ctx, p.ID); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("after_GetWithStats_1rtt_"+tc.name, func(b *testing.B) {
			db := sampleProjectsDB(base)
			db.skipHistory = true
			st := &projectBatchStore{db: db, rttDelay: tc.rttDelay, skipHistory: true}
			svc := NewProjectService(st, nil, nil, nil)
			b.ResetTimer()
			for b.Loop() {
				if _, err := svc.GetWithStats(ctx, "prj_1"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	}
}
