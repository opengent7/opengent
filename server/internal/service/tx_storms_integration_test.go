//go:build integration

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type queryMetrics struct {
	queries     atomic.Int64
	txTotal     atomic.Int64
	txWrite     atomic.Int64
	txReadOnly  atomic.Int64
	mu          sync.Mutex
	queryCounts map[string]int
}

func newQueryMetrics() *queryMetrics {
	return &queryMetrics{queryCounts: map[string]int{}}
}

func (m *queryMetrics) reset() {
	m.queries.Store(0)
	m.txTotal.Store(0)
	m.txWrite.Store(0)
	m.txReadOnly.Store(0)
	m.mu.Lock()
	clear(m.queryCounts)
	m.mu.Unlock()
}

func sqlQueryName(sql string) string {
	if idx := strings.Index(sql, "-- name: "); idx >= 0 {
		rest := sql[idx+len("-- name: "):]
		if sp := strings.IndexAny(rest, " \n\r"); sp > 0 {
			return rest[:sp]
		}
	}
	return "raw"
}

func (m *queryMetrics) recordSQL(sql string) string {
	m.queries.Add(1)
	name := sqlQueryName(sql)
	m.mu.Lock()
	m.queryCounts[name]++
	m.mu.Unlock()
	return name
}

func (m *queryMetrics) countOf(name string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.queryCounts[name]
}

type countingDBTX struct {
	inner      sqlc.DBTX
	metrics    *queryMetrics
	rtt        time.Duration
	afterQuery func(name string)
}

func (c *countingDBTX) sleepRTT() {
	if c.rtt > 0 {
		time.Sleep(c.rtt)
	}
}

func (c *countingDBTX) fireAfter(name string) {
	if c.afterQuery != nil {
		c.afterQuery(name)
	}
}

func (c *countingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	name := c.metrics.recordSQL(sql)
	c.sleepRTT()
	tag, err := c.inner.Exec(ctx, sql, args...)
	if err == nil {
		c.fireAfter(name)
	}
	return tag, err
}

func (c *countingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	name := c.metrics.recordSQL(sql)
	c.sleepRTT()
	rows, err := c.inner.Query(ctx, sql, args...)
	if err == nil {
		c.fireAfter(name)
	}
	return rows, err
}

func (c *countingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	name := c.metrics.recordSQL(sql)
	c.sleepRTT()
	row := c.inner.QueryRow(ctx, sql, args...)
	c.fireAfter(name)
	return row
}

type countingStore struct {
	inner      *store.Store
	metrics    *queryMetrics
	rtt        time.Duration
	hookMu     sync.RWMutex
	afterQuery func(name string)
}

func newCountingStore(s *store.Store) *countingStore {
	return &countingStore{inner: s, metrics: newQueryMetrics()}
}

func (c *countingStore) setAfterQuery(fn func(name string)) {
	c.hookMu.Lock()
	c.afterQuery = fn
	c.hookMu.Unlock()
}

func (c *countingStore) currentAfterQuery() func(name string) {
	c.hookMu.RLock()
	defer c.hookMu.RUnlock()
	return c.afterQuery
}

func (c *countingStore) Queries() *sqlc.Queries {
	return sqlc.New(&countingDBTX{inner: c.inner.Pool(), metrics: c.metrics, rtt: c.rtt, afterQuery: c.currentAfterQuery()})
}

func (c *countingStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	c.metrics.txTotal.Add(1)
	c.metrics.txWrite.Add(1)
	return c.inner.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return fn(sqlc.New(&countingDBTX{inner: tx, metrics: c.metrics, rtt: c.rtt, afterQuery: c.currentAfterQuery()}))
	})
}

func (c *countingStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	c.metrics.txTotal.Add(1)
	if scope.ReadOnly {
		c.metrics.txReadOnly.Add(1)
	} else {
		c.metrics.txWrite.Add(1)
	}
	return c.inner.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return fn(sqlc.New(&countingDBTX{inner: tx, metrics: c.metrics, rtt: c.rtt, afterQuery: c.currentAfterQuery()}))
	})
}

func (c *countingStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	c.metrics.txTotal.Add(1)
	if scope.ReadOnly {
		c.metrics.txReadOnly.Add(1)
	} else {
		c.metrics.txWrite.Add(1)
	}
	return c.inner.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return fn(sqlc.New(&countingDBTX{inner: tx, metrics: c.metrics, rtt: c.rtt, afterQuery: c.currentAfterQuery()}), tx)
	})
}

func TestBreakGlassSweepDisqualifiedIntegration(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	cs := newCountingStore(db)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	now := time.Date(2026, 12, 26, 6, 0, 0, 0, time.UTC)
	expires := now.Add(2 * time.Hour)
	platform := store.Scope{Platform: true}

	tntID := ids.New(ids.Tenant)
	projID := ids.New(ids.Project)
	rtID := ids.New(ids.RuntimeVersion)
	targetID := ids.New(ids.Target)

	ownerActive := ids.New(ids.User)
	tenantAdmin := ids.New(ids.User)
	projAdmin := ids.New(ids.User)
	superAdminNoMem := ids.New(ids.User)
	shareGrantee := ids.New(ids.User)

	disabledReq := ids.New(ids.User)
	suspendedReq := ids.New(ids.User)
	demotedMember := ids.New(ids.User)
	superAdminSuspended := ids.New(ids.User)
	shareRemovedReq := ids.New(ids.User)
	shareDisabledOwner := ids.New(ids.User)
	shareSuspendedOwner := ids.New(ids.User)
	shareOwnerLeftProj := ids.New(ids.User)

	validGrantIDs := make([]string, 0, 1000)
	disqualifiedGrantIDs := make(map[string]string)

	const image = "registry.example.com/opengent/runtime@sha256:1111111111111111111111111111111111111111111111111111111111111111"

	require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status)
			VALUES ($1,'v1.0.0',$2,'1.0.0','1.0.0','published')`, rtID, image); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
			VALUES ($1,'BG Tenant','bg-tenant','pln_default','en','UTC')`, tntID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1,$2,'BG Proj','bg-proj')`, projID, tntID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1,$2,'bg-target','docker')`, targetID, tntID); err != nil {
			return err
		}

		users := []struct {
			id, email, status string
			super             bool
		}{
			{ownerActive, "owner@bg.test", "active", false},
			{tenantAdmin, "tadmin@bg.test", "active", false},
			{projAdmin, "padmin@bg.test", "active", false},
			{superAdminNoMem, "super@bg.test", "active", true},
			{shareGrantee, "share@bg.test", "active", false},
			{disabledReq, "disabled@bg.test", "disabled", false},
			{suspendedReq, "suspended@bg.test", "active", false},
			{demotedMember, "demoted@bg.test", "active", false},
			{superAdminSuspended, "supersusp@bg.test", "active", true},
			{shareRemovedReq, "shareremoved@bg.test", "active", false},
			{shareDisabledOwner, "sharedisown@bg.test", "disabled", false},
			{shareSuspendedOwner, "sharesuspown@bg.test", "active", false},
			{shareOwnerLeftProj, "shareleftown@bg.test", "active", false},
		}
		for _, u := range users {
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, status, is_super_admin, kind)
				VALUES ($1,$2,$2,$3,$4,'human')`, u.id, u.email, u.status, u.super); err != nil {
				return err
			}
		}

		mems := []struct{ uid, role, status string }{
			{ownerActive, authz.Member, "active"},
			{tenantAdmin, authz.TenantAdmin, "active"},
			{projAdmin, authz.Member, "active"},
			{shareGrantee, authz.Member, "active"},
			{disabledReq, authz.TenantAdmin, "active"},
			{suspendedReq, authz.TenantAdmin, "disabled"},
			{demotedMember, authz.Member, "active"},
			{superAdminSuspended, authz.TenantAdmin, "disabled"},
			{shareRemovedReq, authz.Member, "active"},
			{shareDisabledOwner, authz.Member, "active"},
			{shareSuspendedOwner, authz.Member, "disabled"},
			{shareOwnerLeftProj, authz.Member, "active"},
		}
		for _, m := range mems {
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status)
				VALUES ($1,$2,$3,$4)`, tntID, m.uid, m.role, m.status); err != nil {
				return err
			}
		}

		pms := []struct{ uid, role string }{
			{ownerActive, authz.ProjectMember},
			{projAdmin, authz.ProjectAdmin},
			{shareGrantee, authz.ProjectMember},
			{demotedMember, authz.ProjectMember},
			{shareDisabledOwner, authz.ProjectMember},
			{shareSuspendedOwner, authz.ProjectMember},
		}
		for _, pm := range pms {
			if _, err := tx.Exec(ctx, `INSERT INTO project_members (tenant_id, project_id, user_id, role)
				VALUES ($1,$2,$3,$4)`, tntID, projID, pm.uid, pm.role); err != nil {
				return err
			}
		}

		mkInst := func(owner, state string) (string, error) {
			iid := ids.New(ids.Instance)
			desired := state
			if state == string(domain.StatePurged) {
				desired = string(domain.StateStopped)
			}
			_, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, target_id)
				VALUES ($1,$2,$3,$4,$5,$6,$7,'standard',1000,1073741824,10737418240,$8,$9,$10)`,
				iid, tntID, projID, owner, "inst-"+iid[len(iid)-6:], state, desired, rtID, image, targetID)
			return iid, err
		}
		mkGrant := func(gid, iid, owner, req, kind string) error {
			_, err := tx.Exec(ctx, `INSERT INTO break_glass_grants
				(id, tenant_id, project_id, instance_id, owner_id, requester_id, reason, duration_minutes, include_filesystem, approval_mode, status, activated_at, expires_at, kind)
				VALUES ($1,$2,$3,$4,$5,$6,'incident triage verification',60,false,'notify','active',$7,$8,$9)`,
				gid, tntID, projID, iid, owner, req, now.Add(-10*time.Minute), expires, kind)
			return err
		}

		for range 250 {
			iid, err := mkInst(ownerActive, string(domain.StateRunning))
			if err != nil {
				return err
			}
			for _, g := range []struct{ req, kind string }{
				{tenantAdmin, domain.GrantKindBreakGlass},
				{projAdmin, domain.GrantKindBreakGlass},
				{superAdminNoMem, domain.GrantKindBreakGlass},
				{shareGrantee, domain.GrantKindShare},
			} {
				gid := ids.New(ids.BreakGlassGrant)
				if err := mkGrant(gid, iid, ownerActive, g.req, g.kind); err != nil {
					return err
				}
				validGrantIDs = append(validGrantIDs, gid)
			}
		}

		activeInst, err := mkInst(ownerActive, string(domain.StateRunning))
		if err != nil {
			return err
		}
		purgedInst, err := mkInst(ownerActive, string(domain.StatePurged))
		if err != nil {
			return err
		}
		transferredInst, err := mkInst(tenantAdmin, string(domain.StateRunning))
		if err != nil {
			return err
		}
		disOwnerInst, err := mkInst(shareDisabledOwner, string(domain.StateRunning))
		if err != nil {
			return err
		}
		suspOwnerInst, err := mkInst(shareSuspendedOwner, string(domain.StateRunning))
		if err != nil {
			return err
		}
		leftOwnerInst, err := mkInst(shareOwnerLeftProj, string(domain.StateRunning))
		if err != nil {
			return err
		}

		cases := []struct {
			reason, iid, owner, req, kind string
		}{
			{"bg_requester_disabled", activeInst, ownerActive, disabledReq, domain.GrantKindBreakGlass},
			{"bg_requester_suspended", activeInst, ownerActive, suspendedReq, domain.GrantKindBreakGlass},
			{"bg_requester_demoted", activeInst, ownerActive, demotedMember, domain.GrantKindBreakGlass},
			{"bg_superadmin_suspended_membership", activeInst, ownerActive, superAdminSuspended, domain.GrantKindBreakGlass},
			{"share_requester_left_project", activeInst, ownerActive, shareRemovedReq, domain.GrantKindShare},
			{"share_owner_disabled", disOwnerInst, shareDisabledOwner, shareGrantee, domain.GrantKindShare},
			{"share_owner_suspended", suspOwnerInst, shareSuspendedOwner, shareGrantee, domain.GrantKindShare},
			{"share_owner_left_project", leftOwnerInst, shareOwnerLeftProj, shareGrantee, domain.GrantKindShare},
			{"instance_purged", purgedInst, ownerActive, tenantAdmin, domain.GrantKindBreakGlass},
			{"instance_transferred", transferredInst, ownerActive, tenantAdmin, domain.GrantKindBreakGlass},
		}
		for _, tc := range cases {
			gid := ids.New(ids.BreakGlassGrant)
			if err := mkGrant(gid, tc.iid, tc.owner, tc.req, tc.kind); err != nil {
				return err
			}
			disqualifiedGrantIDs[gid] = tc.reason
		}
		return nil
	}))

	svc := NewBreakGlassService(cs, audit.NewRecorder(fixedClock(now)), fixedClock(now), nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	cs.metrics.reset()
	require.NoError(t, svc.sweepActiveQualifications(ctx, now))
	assert.Equal(t, 10, cs.metrics.countOf("GetBreakGlassGrantForUpdate"), "only 10 disqualified grants should be locked and rechecked")
	assert.Equal(t, 10, cs.metrics.countOf("RevokeBreakGlassGrant"), "all 10 disqualified grants must be revoked")

	require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var activeCount, revokedCount int
		require.NoError(t, tx.QueryRow(ctx, `SELECT count(*) FROM break_glass_grants WHERE tenant_id = $1 AND status = 'active'`, tntID).Scan(&activeCount))
		require.NoError(t, tx.QueryRow(ctx, `SELECT count(*) FROM break_glass_grants WHERE tenant_id = $1 AND status = 'revoked'`, tntID).Scan(&revokedCount))
		assert.Equal(t, 1000, activeCount)
		assert.Equal(t, 10, revokedCount)
		return nil
	}))

	cs.metrics.reset()
	t0 := time.Now()
	require.NoError(t, svc.sweepActiveQualifications(ctx, now))
	afterDur := time.Since(t0)
	assert.Equal(t, int64(0), cs.metrics.txWrite.Load(), "1,000 valid active grants must open 0 write TXs")
	assert.Equal(t, int64(1), cs.metrics.txReadOnly.Load(), "1,000 valid active grants should run 1 ReadOnly discovery query")
	assert.Equal(t, int64(1), cs.metrics.queries.Load(), "1,000 valid active grants should run 1 SQL query total")

	baseStart := time.Now()
	baseSQL := 0
	baseTX := 0
	afterID := ""
	for {
		var rows []sqlc.ListActiveBreakGlassGrantsRow
		baseTX++
		baseSQL++
		require.NoError(t, db.WithScope(ctx, platform, func(q *sqlc.Queries) error {
			var err error
			rows, err = q.ListActiveBreakGlassGrants(ctx, sqlc.ListActiveBreakGlassGrantsParams{AfterID: afterID, MaxRows: 200})
			return err
		}))
		for _, row := range rows {
			baseTX++
			require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: row.TenantID}, func(q *sqlc.Queries) error {
				g, err := q.GetBreakGlassGrantForUpdate(ctx, sqlc.GetBreakGlassGrantForUpdateParams(row))
				baseSQL++
				if err != nil {
					return err
				}
				_, err = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: g.TenantID, ID: g.InstanceID})
				baseSQL++
				if err != nil {
					return err
				}
				_, err = grantStillAuthorized(ctx, q, g)
				baseSQL += 3
				return err
			}))
		}
		if len(rows) < 200 {
			break
		}
		afterID = rows[len(rows)-1].ID
	}
	baseDur := time.Since(baseStart)
	t.Logf("BENCH Win1 BreakGlass (N=1000 valid active grants): BEFORE=%v (%d TXs, %d SQL) -> AFTER=%v (%d write TXs, %d total TXs, %d SQL) speedup=%.1fx",
		baseDur, baseTX, baseSQL, afterDur, cs.metrics.txWrite.Load(), cs.metrics.txTotal.Load(), cs.metrics.queries.Load(),
		float64(baseDur)/float64(max(afterDur, time.Nanosecond)))

	reActInst := ids.New(ids.Instance)
	reActGrant := ids.New(ids.BreakGlassGrant)
	reActUser := ids.New(ids.User)
	require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, status, is_super_admin, kind) VALUES ($1,'react@bg.test','react','disabled',false,'human')`, reActUser); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1,$2,'tenant_admin','active')`, tntID, reActUser); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, target_id)
			VALUES ($1,$2,$3,$4,'react-inst','running','running','standard',1000,1073741824,10737418240,$5,$6,$7)`,
			reActInst, tntID, projID, ownerActive, rtID, image, targetID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO break_glass_grants (id, tenant_id, project_id, instance_id, owner_id, requester_id, reason, duration_minutes, include_filesystem, approval_mode, status, activated_at, expires_at, kind)
			VALUES ($1,$2,$3,$4,$5,$6,'incident triage verification',60,false,'notify','active',$7,$8,'break_glass')`,
			reActGrant, tntID, projID, reActInst, ownerActive, reActUser, now.Add(-5*time.Minute), expires)
		return err
	}))

	var reactivated atomic.Bool
	cs.setAfterQuery(func(name string) {
		if name == "ListDisqualifiedActiveBreakGlassGrants" && reactivated.CompareAndSwap(false, true) {
			require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE users SET status = 'active' WHERE id = $1`, reActUser)
				return err
			}))
		}
	})
	defer cs.setAfterQuery(nil)

	cs.metrics.reset()
	require.NoError(t, svc.sweepActiveQualifications(ctx, now))
	assert.True(t, reactivated.Load(), "re-activation hook must execute right after discovery")
	assert.Equal(t, 1, cs.metrics.countOf("GetBreakGlassGrantForUpdate"), "locked re-check must execute for discovered candidate")
	assert.Equal(t, 0, cs.metrics.countOf("RevokeBreakGlassGrant"), "locked re-check must skip revoking concurrently re-activated user")

	var status string
	require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT status FROM break_glass_grants WHERE id = $1`, reActGrant).Scan(&status)
	}))
	assert.Equal(t, domain.BreakGlassActive, status, "re-activated user grant must remain active")
}

func TestT3PolicyCachedGoldenParityIntegration(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	cs := newCountingStore(db)
	f := seedProviderPolicyFixture(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	platform := store.Scope{Platform: true}

	const (
		imageV1      = "registry.example.com/opengent/runtime@sha256:2222222222222222222222222222222222222222222222222222222222222222"
		variantImgV1 = "registry.example.com/opengent/runtime@sha256:2222222222222222222222222222222222222222222222222222222222222299"
		customImgV1  = "registry.example.com/custom/img@sha256:3333333333333333333333333333333333333333333333333333333333333333"
	)

	rtPub := ids.New(ids.RuntimeVersion)
	rtBlocked := ids.New(ids.RuntimeVersion)
	tgtTenant := ids.New(ids.Target)
	tgtPool := ids.New(ids.Target)
	nodeTenant := ids.New(ids.Node)
	projB := ids.New(ids.Project)
	projTenantB := ids.New(ids.Project)
	tgtTenantB := ids.New(ids.Target)
	mcpTenantBID := ids.New(ids.MCPServer)
	customImgID := ids.New(ids.CustomImage)
	customBuildID := ids.New(ids.CustomImageBuild)
	mcpTenantID := ids.New(ids.MCPServer)
	mcpProjID := ids.New(ids.MCPServer)
	mcpRemoteGWID := ids.New(ids.MCPServer)
	agtCodexID := ids.New(ids.Agent)
	cliOverrideID := ids.New(ids.CLIOverride)
	evalTrialID := ids.New(ids.EvalTrial)
	evalSuiteID := ids.New(ids.EvalSuite)
	evalRunID := ids.New(ids.EvalRun)

	matrixInstances := make([]sqlc.AgentInstance, 0, 109)

	require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status, features, installed_clis, installed_clis_known)
			VALUES ($1,'v1.5.0',$2,'1.5.0','1.5.0','published',ARRAY['provider_hot_reload'],'{"claude-code":"1.0.0","codex":"1.0.0"}'::jsonb,true),
			       ($3,'v1.0.0',$2,'1.0.0','1.0.0','blocked',ARRAY['provider_hot_reload'],'{"claude-code":"1.0.0"}'::jsonb,true)`,
			rtPub, imageV1, rtBlocked); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_version_variants (runtime_version_id, variant_key, platform, image_ref, installed_clis, features)
			VALUES ($1,'claude-plus','linux/amd64',$2,'{"claude-code":"2.0.0"}'::jsonb,ARRAY['provider_hot_reload'])`,
			rtPub, variantImgV1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug, model_gateway_defaults)
			VALUES ($1,$2,'Project B','project-b','{"anthropic":"claude-sonnet"}'::jsonb),
			       ($3,$4,'Tenant B Project','tenant-b-proj','{"openai":"tenant-b-gw-model"}'::jsonb)`,
			projB, f.tenantA, projTenantB, f.tenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type)
			VALUES ($1,$2,'tenant-docker','docker'),
			       ($3,$4,'pool-docker','docker'),
			       ($5,$6,'tenantb-docker','docker')`, tgtTenant, f.tenantA, tgtPool, ids.PoolTenant, tgtTenantB, f.tenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname, arch)
			VALUES ($1,$2,$3,'node-amd64','amd64')`, nodeTenant, f.tenantA, tgtTenant); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_images (id, tenant_id, project_id, key, name, status)
			VALUES ($1,$2,$3,'dev-img','Dev Image','active')`, customImgID, f.tenantA, f.projectA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_image_revisions (tenant_id, project_id, custom_image_id, revision, spec, spec_hash, dockerfile, approval_status)
			VALUES ($1,$2,$3,1,'{}'::jsonb,$4,'FROM scratch','not_required')`,
			f.tenantA, f.projectA, customImgID, strings.Repeat("a", 64)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, platform, trigger, base_image_ref, image_ref, status)
			VALUES ($1,$2,$3,1,$4,'linux/amd64','manual',$5,$6,'succeeded')`,
			customBuildID, f.tenantA, customImgID, rtPub, imageV1, customImgV1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO mcp_servers (id, tenant_id, scope, project_id, name, kind, status, config)
			VALUES ($1,$4,'tenant','','tenant-docs','stdio','active','{"stdio":{"command":"npx","args":["docs"]}}'::jsonb),
			       ($2,$4,'project',$5,'proj-tool','stdio','active','{"stdio":{"command":"npx","args":["proj"]}}'::jsonb),
			       ($3,$4,'tenant','','gw-mcp','remote','active','{"remote":{"transport":"http","url":"https://mcp.example.com","delivery_mode":"gateway"}}'::jsonb),
			       ($6,$7,'tenant','','tenant-b-only-mcp','stdio','active','{"stdio":{"command":"npx","args":["tenant-b"]}}'::jsonb)`,
			mcpTenantID, mcpProjID, mcpRemoteGWID, f.tenantA, f.projectA, mcpTenantBID, f.tenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO capability_assignments (tenant_id, project_id, capability_type, capability_id, mode)
			VALUES ($1,'','mcp',$2,'default'),
			       ($1,$3,'mcp',$4,'default'),
			       ($1,'','mcp',$5,'optional'),
			       ($6,'','mcp',$7,'default')`,
			f.tenantA, mcpTenantID, f.projectA, mcpProjID, mcpRemoteGWID, f.tenantB, mcpTenantBID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO agent_definitions (id, key, display_name, t3_provider, executable, kind)
			VALUES ($1,'codex','Codex','codex','codex','builtin') ON CONFLICT (key) DO UPDATE SET display_name = EXCLUDED.display_name RETURNING id`, agtCodexID).Scan(&agtCodexID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_cli_overrides (id, driver, version, status, packages)
			VALUES ($1,'codex','1.2.3','published','{"npm":"@openai/codex@1.2.3","integrity":"sha512-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=="}'::jsonb)`,
			cliOverrideID); err != nil {
			return err
		}
		legSecID := ids.New(ids.Secret)
		legSecBID := ids.New(ids.Secret)
		if _, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, scope, project_id, owner_id, name, type, env_name, file_name, description, value_enc, last4)
			VALUES ($1,$2,'tenant','','','legacy-key','api_key','ANTHROPIC_API_KEY','','','enc','9999'),
			       ($3,$4,'tenant','','','legacy-b-key','api_key','OPENAI_API_KEY','','','enc','8888')`,
			legSecID, f.tenantA, legSecBID, f.tenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO model_providers (id, tenant_id, name, type, base_url, models, secret_id, credential_mode)
			VALUES ($1,$2,'Legacy Anth','anthropic','https://api.anthropic.com','[{"slug":"claude-legacy","name":"Claude Legacy"}]'::jsonb,$3,'substitute'),
			       ($4,$5,'Legacy OpenAI B','openai','https://api.openai.com/v1','[{"slug":"gpt-b-only","name":"GPT B Only"}]'::jsonb,$6,'substitute')`,
			ids.New(ids.ModelProvider), f.tenantA, legSecID, ids.New(ids.ModelProvider), f.tenantB, legSecBID); err != nil {
			return err
		}
		gwProvB := ids.New(ids.ModelGatewayProvider)
		gwRGB := ids.New(ids.ModelRouteGroup)
		gwRevB := ids.New(ids.ModelRouteRevision)
		if _, err := tx.Exec(ctx, `INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, provider_kind, name, upstream_provider, status)
			VALUES ($1,$2,'opengent','native','Tenant B OpenAI','openai','active')`, gwProvB, f.tenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO model_route_groups (id, tenant_id, name, model_slug, strategy, status)
			VALUES ($1,$2,'Tenant B Route','tenant-b-gw-model','order','draft')`, gwRGB, f.tenantB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO model_route_revisions (id, tenant_id, route_group_id, revision_no, strategy_snapshot, members_snapshot, published_at)
			VALUES ($1,$2,$3,1,'{"strategy":"order"}'::jsonb,$4::jsonb,now())`,
			gwRevB, f.tenantB, gwRGB, fmt.Sprintf(`[{"provider_id":%q,"backend_model":"gpt-4o","enabled":true,"priority":1,"weight":1}]`, gwProvB)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE model_route_groups SET status = 'published', published_revision_id = $2, published_at = now() WHERE id = $1`, gwRGB, gwRevB); err != nil {
			return err
		}

		insertInst := func(tenant, owner, name, proj, rt, img string, tgt, nod, cImg, cBld pgtype.Text, dataClass string) (string, error) {
			iid := ids.New(ids.Instance)
			_, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes,
				 runtime_version_id, image, target_id, node_id, custom_image_id, custom_image_build_id, data_class,
				 policy_generation, t3_migration_config_seq, t3_migration_observed_run_op_id)
				VALUES ($1,$2,$3,$4,$5,'running','running','standard',1000,1073741824,10737418240,$6,$7,$8,$9,$10,$11,$12,1,2,'op_run_1')`,
				iid, tenant, proj, owner, name, rt, img, tgt, nod, cImg, cBld, dataClass)
			return iid, err
		}
		id1, err := insertInst(f.tenantA, f.memberA, "m-gw-override", f.projectA, rtPub, imageV1, text(tgtTenant), text(nodeTenant), pgtype.Text{}, pgtype.Text{}, domain.DataClassDurable)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO instance_capabilities (tenant_id, instance_id, capability_type, capability_id, enabled)
			VALUES ($1,$2,'mcp',$3,false), ($1,$2,'mcp',$4,true)`, f.tenantA, id1, mcpTenantID, mcpRemoteGWID); err != nil {
			return err
		}
		if _, err := insertInst(f.tenantA, f.memberA, "m-projb", projB, rtPub, imageV1, text(tgtTenant), pgtype.Text{}, pgtype.Text{}, pgtype.Text{}, domain.DataClassDurable); err != nil {
			return err
		}
		if _, err := insertInst(f.tenantA, f.memberA, "m-pool", f.projectA, rtPub, imageV1, text(tgtPool), pgtype.Text{}, pgtype.Text{}, pgtype.Text{}, domain.DataClassDurable); err != nil {
			return err
		}
		if _, err := insertInst(f.tenantA, f.memberA, "m-variant", f.projectA, rtPub, variantImgV1, text(tgtTenant), text(nodeTenant), pgtype.Text{}, pgtype.Text{}, domain.DataClassDurable); err != nil {
			return err
		}
		if _, err := insertInst(f.tenantA, f.memberA, "m-custom-img", f.projectA, rtPub, customImgV1, text(tgtTenant), text(nodeTenant), text(customImgID), text(customBuildID), domain.DataClassDurable); err != nil {
			return err
		}
		if _, err := insertInst(f.tenantA, f.memberA, "m-blocked-rt", f.projectA, rtBlocked, imageV1, text(tgtTenant), pgtype.Text{}, pgtype.Text{}, pgtype.Text{}, domain.DataClassDurable); err != nil {
			return err
		}
		idEval, err := insertInst(f.tenantA, f.memberA, "m-eval-ephem", f.projectA, rtPub, imageV1, text(tgtTenant), pgtype.Text{}, pgtype.Text{}, pgtype.Text{}, domain.DataClassEphemeral)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO eval_suites (id, tenant_id, project_id, name, seed_ref, created_by) VALUES ($1,$2,$3,'s1','https://example.com/repo.git@main',$4)`, evalSuiteID, f.tenantA, f.projectA, f.adminA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO eval_runs (id, tenant_id, suite_id, run_kind, status, created_by) VALUES ($1,$2,$3,'agent_eval','running',$4)`, evalRunID, f.tenantA, evalSuiteID, f.adminA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO eval_trials (id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, agent_version, instance_id, status, requested_model)
			VALUES ($1,$2,$3,$4,'agent_eval','arm1',$5,'mrg_only','1.0.0',$6,'running','claude-only')`,
			evalTrialID, f.tenantA, evalRunID, evalSuiteID, tgtTenant, idEval); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ephemeral_instance_leases (id, tenant_id, instance_id, owner_kind, owner_ref_id, expires_at)
			VALUES ($1,$2,$3,$4,$5,now() + interval '1 hour')`,
			ids.New(ids.EphemeralLease), f.tenantA, idEval, domain.EphemeralOwnerAgentEval, evalTrialID); err != nil {
			return err
		}
		for i := range 100 {
			if _, err := insertInst(f.tenantA, f.memberA, fmt.Sprintf("scale-%03d", i), f.projectA, rtPub, imageV1, text(tgtTenant), text(nodeTenant), pgtype.Text{}, pgtype.Text{}, domain.DataClassDurable); err != nil {
				return err
			}
		}
		if _, err := insertInst(f.tenantB, f.adminB, "tb-primary", projTenantB, rtPub, imageV1, text(tgtTenantB), pgtype.Text{}, pgtype.Text{}, pgtype.Text{}, domain.DataClassDurable); err != nil {
			return err
		}
		if _, err := insertInst(f.tenantB, f.adminB, "tb-variant", projTenantB, rtPub, variantImgV1, text(tgtTenantB), pgtype.Text{}, pgtype.Text{}, pgtype.Text{}, domain.DataClassDurable); err != nil {
			return err
		}
		return nil
	}))

	svc := NewT3PolicyService(cs, audit.NewRecorder(clock.Real{}))
	svc.SetPolicyRuntime(nil, true)

	for _, gwMode := range []bool{true, false} {
		modeName := "gateway"
		if !gwMode {
			modeName = "legacy_providers"
		}
		t.Run("golden_parity_"+modeName, func(t *testing.T) {
			require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
				secA := fmt.Sprintf(`{"instance_model_gateway":%v}`, gwMode)
				secB := fmt.Sprintf(`{"instance_model_gateway":%v}`, !gwMode)
				if _, err := tx.Exec(ctx, `UPDATE tenants SET security_policy = $2::jsonb WHERE id = $1`, f.tenantA, secA); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `UPDATE tenants SET security_policy = $2::jsonb WHERE id = $1`, f.tenantB, secB)
				return err
			}))

			effective := domain.ResolveEffectiveT3Policy(domain.DefaultPlatformT3Policy(), domain.DefaultTenantT3Policy())
			policyJSON, err := json.Marshal(effective)
			require.NoError(t, err)
			sharedPlatCache := &t3PolicyPlatformCache{}

			require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantA, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				rows, err := sqlc.New(tx).ListRunningInstancesForSync(ctx, sqlc.ListRunningInstancesForSyncParams{TenantID: f.tenantA})
				require.NoError(t, err)
				require.GreaterOrEqual(t, len(rows), 107)
				matrixInstances = rows

				uncachedMetrics := newQueryMetrics()
				uncachedQ := sqlc.New(&countingDBTX{inner: tx, metrics: uncachedMetrics})
				baseStart := time.Now()
				uncachedDigests := make(map[string][]byte, len(rows))
				for _, inst := range rows {
					ex, err := svc.projectInstancePolicy(ctx, uncachedQ, inst, effective, nil)
					require.NoError(t, err)
					uncachedDigests[inst.ID] = ex.ManagedPolicy
				}
				baseDur := time.Since(baseStart)

				cachedMetrics := newQueryMetrics()
				cachedQ := sqlc.New(&countingDBTX{inner: tx, metrics: cachedMetrics})
				cachedStart := time.Now()
				tenantCache, err := newT3PolicyTenantCache(ctx, cachedQ, f.tenantA, rows, sharedPlatCache)
				require.NoError(t, err)
				for _, inst := range rows {
					ex, err := svc.projectInstancePolicyCached(ctx, cachedQ, inst, effective, policyJSON, tenantCache)
					require.NoError(t, err)
					assert.Equal(t, string(uncachedDigests[inst.ID]), string(ex.ManagedPolicy), "managed policy mismatch for instance %s (%s)", inst.Name, inst.ID)
					assert.Equal(t, domain.ManagedPolicyDigest(uncachedDigests[inst.ID]), ex.ManagedPolicyDigest(), "digest mismatch for instance %s", inst.Name)
					assert.NotContains(t, string(ex.ManagedPolicy), "tenant-b-only-mcp", "tenant A must not see tenant B MCP")
				}
				cachedDur := time.Since(cachedStart)
				assert.Equal(t, 1, cachedMetrics.countOf("ListRuntimeVersionVariantsByIDs"), "must batch preload runtime version variants in 1 query")
				assert.Equal(t, 0, cachedMetrics.countOf("ListRuntimeVersionVariants"), "must not N+1 query single runtime version variants")
				t.Logf("BENCH Win2 T3Policy [%s] (N=%d instances): BEFORE=%v (%d SQL) -> AFTER=%v (%d SQL) speedup=%.1fx",
					modeName, len(rows), baseDur, uncachedMetrics.queries.Load(), cachedDur, cachedMetrics.queries.Load(),
					float64(baseDur)/float64(max(cachedDur, time.Nanosecond)))
				return nil
			}))

			require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantB, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				rowsB, err := sqlc.New(tx).ListRunningInstancesForSync(ctx, sqlc.ListRunningInstancesForSyncParams{TenantID: f.tenantB})
				require.NoError(t, err)
				require.Len(t, rowsB, 2)

				uncachedQ := sqlc.New(tx)
				uncachedB := make(map[string][]byte, len(rowsB))
				for _, inst := range rowsB {
					ex, err := svc.projectInstancePolicy(ctx, uncachedQ, inst, effective, nil)
					require.NoError(t, err)
					uncachedB[inst.ID] = ex.ManagedPolicy
				}

				cachedMetricsB := newQueryMetrics()
				cachedQB := sqlc.New(&countingDBTX{inner: tx, metrics: cachedMetricsB})
				tenantCacheB, err := newT3PolicyTenantCache(ctx, cachedQB, f.tenantB, rowsB, sharedPlatCache)
				require.NoError(t, err)
				assert.Equal(t, 0, cachedMetricsB.countOf("ListRuntimeVersionVariantsByIDs"), "shared platform cache must reuse preloaded runtime variants across tenants")
				for _, inst := range rowsB {
					ex, err := svc.projectInstancePolicyCached(ctx, cachedQB, inst, effective, policyJSON, tenantCacheB)
					require.NoError(t, err)
					assert.Equal(t, string(uncachedB[inst.ID]), string(ex.ManagedPolicy), "tenant B managed policy mismatch for %s", inst.Name)
					assert.Equal(t, domain.ManagedPolicyDigest(uncachedB[inst.ID]), ex.ManagedPolicyDigest(), "tenant B digest mismatch for %s", inst.Name)
					assert.Contains(t, string(ex.ManagedPolicy), "tenant-b-only-mcp", "tenant B must include its own MCP")
					assert.NotContains(t, string(ex.ManagedPolicy), "tenant-docs", "tenant B must not bleed tenant A MCP")
					assert.NotContains(t, string(ex.ManagedPolicy), "claude-legacy", "tenant B must not bleed tenant A legacy provider")
				}
				return nil
			}))
		})
	}

	require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE tenants SET security_policy = '{"instance_model_gateway":true}'::jsonb WHERE id = $1`, f.tenantA)
		return err
	}))
	adminCtx := t3HumanCtx(f.adminA, false, f.tenantA, authz.TenantAdmin)
	cs.metrics.reset()
	org := "Acme Reconcile"
	_, err := svc.UpdateTenantPolicy(adminCtx, UpdateTenantT3PolicyInput{Organization: &org})
	require.NoError(t, err)
	assert.Less(t, cs.metrics.queries.Load(), int64(40), "UpdateTenantPolicy across 106 running instances should execute O(1) queries (<40), got %d", cs.metrics.queries.Load())
	assert.Equal(t, 1, cs.metrics.countOf("BatchMarkInstancePolicyRestartRequired"), "must batch mark restart required in 1 UNNEST update")
	_ = matrixInstances
}

func TestLLMUsagePrunePlatformIntegration(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	cs := newCountingStore(db)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	platform := store.Scope{Platform: true}

	now := time.Date(2026, 12, 26, 6, 0, 0, 0, time.UTC)
	oldEv := now.Add(-UsageEventRetention - 24*time.Hour)
	freshEv := now.Add(-time.Hour)
	oldRec := now.Add(-UsageRecordRetention - 24*time.Hour)
	freshRec := now.Add(-24 * time.Hour)
	expiredAt := now.Add(-time.Hour)
	futureAt := now.Add(time.Hour)

	const numTenants = 10
	tenantIDs := make([]string, numTenants)
	userID := ids.New(ids.User)

	require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, status, kind) VALUES ($1,'prune@test.local','Prune','active','human')`, userID); err != nil {
			return err
		}
		for i := range numTenants {
			tid := ids.New(ids.Tenant)
			pid := ids.New(ids.Project)
			tenantIDs[i] = tid
			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
				VALUES ($1,$2,$3,'pln_default','en','UTC')`, tid, fmt.Sprintf("Prune T%d", i), fmt.Sprintf("prune-t%d", i)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1,$2,'member','active')`, tid, userID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1,$2,'P','p')`, pid, tid); err != nil {
				return err
			}
			rgID := ids.New(ids.ModelRouteGroup)
			revID := ids.New(ids.ModelRouteRevision)
			if _, err := tx.Exec(ctx, `INSERT INTO model_route_groups (id, tenant_id, name, model_slug, strategy, status)
				VALUES ($1,$2,'Prune RG','prune-rg','order','draft')`, rgID, tid); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO model_route_revisions (id, tenant_id, route_group_id, revision_no, strategy_snapshot, members_snapshot, published_at)
				VALUES ($1,$2,$3,1,'{}'::jsonb,'[]'::jsonb,now())`, revID, tid, rgID); err != nil {
				return err
			}
			for _, isOld := range []bool{true, false} {
				evAt, recAt, expAt := freshEv, freshRec, futureAt
				if isOld {
					evAt, recAt, expAt = oldEv, oldRec, expiredAt
				}
				reqID := ids.New(ids.ModelRequest)
				attID := ids.New(ids.LLMAttempt)
				if _, err := tx.Exec(ctx, `INSERT INTO llm_usage_events (event_id, event_kind, request_id, tenant_id, project_id, user_id, instance_id, caller_kind, target_scope, usage_status, status, error_class, method, protocol_path, status_code, latency_ms, bytes_in, bytes_out, client_aborted, occurred_at)
					VALUES ($1,'request_terminal',$2,$3,$4,$5,'ins_1','instance','tenant','complete','succeeded','none','POST','messages',200,10,1,1,false,$6)`,
					ids.New(ids.ModelRequest), reqID, tid, pid, userID, evAt); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO llm_usage_hourly (id, tenant_id, user_id, project_id, instance_id, target_scope, period_start, request_count, failed_count, denied_count, aborted_count, latency_ms, bytes_in, bytes_out)
					VALUES ($1,$2,$3,$4,'ins_1','tenant',$5,1,0,0,0,10,1,1)`,
					ids.New(ids.LLMUsageHourly), tid, userID, pid, recAt.Truncate(time.Hour)); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO llm_attempts (attempt_id, tenant_id, request_id, attempt_no, project_id, user_id, instance_id, caller_kind, target_scope, route_group_id, revision_id, provider_id, account_id, requested_model, status, error_class, latency_ms, started_at, finished_at)
					VALUES ($1,$2,$3,1,$4,$5,'ins_1','instance','tenant',$6,$7,'mgw_1','mga_1','m','succeeded','none',10,$8,$8)`,
					attID, tid, reqID, pid, userID, rgID, revID, evAt); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO llm_attempt_usage_events (event_id, tenant_id, request_id, attempt_id, attempt_no, project_id, user_id, instance_id, caller_kind, target_scope, route_group_id, revision_id, provider_id, account_id, requested_model, status, error_class, usage_status, occurred_at)
					VALUES ($1,$2,$3,$4,1,$5,$6,'ins_1','instance','tenant',$7,$8,'mgw_1','mga_1','m','succeeded','none','unknown',$9)`,
					ids.New(ids.ModelRequest), tid, reqID, attID, pid, userID, rgID, revID, evAt); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO llm_backend_costs (id, tenant_id, provider_id, request_id, attempt_id, backend_trace_id, started_at, raw_unit, synced_at)
					VALUES ($1,$2,'mgw_1',$3,$4,$5,$6,'usd',$6)`,
					ids.New(ids.LLMBackendCost), tid, reqID, attID, "trace-"+attID, evAt); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO model_continuation_bindings (id, tenant_id, project_id, user_id, caller_kind, instance_id, response_hash, route_group_id, revision_id, member_index, provider_id, account_id, expires_at, created_at)
					VALUES ($1,$2,$3,$4,'instance','ins_1',$5,$6,$7,0,'mgw_1','mga_1',$8,$9)`,
					ids.New(ids.ModelContinuation), tid, pid, userID, domain.ContinuationHash(reqID), rgID, revID, expAt, expAt.Add(-time.Hour)); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO llm_request_payloads (request_id, tenant_id, project_id, user_id, occurred_at, request_body, expires_at)
					VALUES ($1,$2,$3,$4,$5,'hello',$6)`,
					reqID, tid, pid, userID, evAt, expAt); err != nil {
					return err
				}
			}
		}
		return nil
	}))

	for _, idx := range []string{
		"llm_usage_events_occurred_at",
		"llm_usage_hourly_period_start",
		"llm_attempts_started_at",
		"llm_attempt_usage_events_occurred_at",
		"llm_backend_costs_started_at",
		"model_continuation_bindings_expires_at",
		"llm_request_payloads_expires",
	} {
		var exists bool
		require.NoError(t, db.Pool().QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = $1)`, idx).Scan(&exists))
		assert.True(t, exists, "missing prune timestamp index %s", idx)
	}

	svc := NewLLMUsageService(cs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	cs.metrics.reset()
	t0 := time.Now()
	deleted, err := svc.PruneUsage(ctx, now)
	pruneDur := time.Since(t0)
	require.NoError(t, err)
	assert.Equal(t, int64(numTenants*7), deleted, "must delete all 70 expired rows across 10 tenants")
	assert.Equal(t, int64(7), cs.metrics.txTotal.Load(), "platform prune must open exactly 7 TXs (1 per table), not 7*T")
	assert.Equal(t, int64(7), cs.metrics.queries.Load(), "platform prune must execute 7 SQL queries")

	require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, tbl := range []string{
			"llm_usage_events", "llm_usage_hourly", "llm_attempts",
			"llm_attempt_usage_events", "llm_backend_costs", "model_continuation_bindings", "llm_request_payloads",
		} {
			var rem int
			require.NoError(t, tx.QueryRow(ctx, fmt.Sprintf("SELECT count(*) FROM %s WHERE tenant_id = ANY($1::text[])", tbl), tenantIDs).Scan(&rem))
			assert.Equal(t, numTenants, rem, "table %s must retain %d non-expired rows", tbl, numTenants)
		}
		return nil
	}))

	cs.metrics.reset()
	t1 := time.Now()
	deleted2, err := svc.PruneUsage(ctx, now)
	zeroDur := time.Since(t1)
	require.NoError(t, err)
	assert.Equal(t, int64(0), deleted2)
	assert.Equal(t, int64(7), cs.metrics.txTotal.Load())

	baseStart := time.Now()
	baseTX := 0
	for _, tid := range tenantIDs {
		sc := store.Scope{TenantID: tid}
		for _, fn := range []func(q *sqlc.Queries) (int64, error){
			func(q *sqlc.Queries) (int64, error) {
				return q.PruneModelUsageEvents(ctx, sqlc.PruneModelUsageEventsParams{TenantID: tid, Before: ts(now.Add(-UsageEventRetention))})
			},
			func(q *sqlc.Queries) (int64, error) {
				return q.PruneModelUsageHourly(ctx, sqlc.PruneModelUsageHourlyParams{TenantID: tid, Before: ts(now.Add(-UsageRecordRetention))})
			},
			func(q *sqlc.Queries) (int64, error) {
				return q.PruneLLMAttempts(ctx, sqlc.PruneLLMAttemptsParams{TenantID: tid, Before: ts(now.Add(-UsageEventRetention))})
			},
			func(q *sqlc.Queries) (int64, error) {
				return q.PruneLLMAttemptUsageEvents(ctx, sqlc.PruneLLMAttemptUsageEventsParams{TenantID: tid, Before: ts(now.Add(-UsageEventRetention))})
			},
			func(q *sqlc.Queries) (int64, error) {
				return q.PruneLLMBackendCosts(ctx, sqlc.PruneLLMBackendCostsParams{TenantID: tid, Before: ts(now.Add(-UsageEventRetention))})
			},
			func(q *sqlc.Queries) (int64, error) {
				return q.PruneModelContinuationBindings(ctx, sqlc.PruneModelContinuationBindingsParams{TenantID: tid, Before: ts(now)})
			},
			func(q *sqlc.Queries) (int64, error) {
				return q.PruneExpiredLLMRequestPayloads(ctx, sqlc.PruneExpiredLLMRequestPayloadsParams{TenantID: tid, Now: ts(now)})
			},
		} {
			baseTX++
			require.NoError(t, db.WithScope(ctx, sc, func(q *sqlc.Queries) error {
				_, err := fn(q)
				return err
			}))
		}
	}
	baseDur := time.Since(baseStart)
	t.Logf("BENCH Win3 PruneUsage (T=%d tenants): BEFORE=%v (%d TXs) -> AFTER_prune=%v AFTER_empty=%v (7 TXs) speedup=%.1fx",
		numTenants, baseDur, baseTX, pruneDur, zeroDur, float64(baseDur)/float64(max(zeroDur, time.Nanosecond)))
}

func TestLLMUsagePrunePlatformLargeBacklogIntegration(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	cs := newCountingStore(db)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	platform := store.Scope{Platform: true}

	now := time.Date(2026, 12, 26, 6, 0, 0, 0, time.UTC)
	oldEv := now.Add(-UsageEventRetention - 24*time.Hour)
	freshEv := now.Add(-time.Hour)
	expiredAt := now.Add(-time.Hour)
	futureAt := now.Add(time.Hour)

	const (
		perTenantExpired = 55000
		perTenantFresh   = 5
	)
	userID := ids.New(ids.User)
	tenants := []string{ids.New(ids.Tenant), ids.New(ids.Tenant)}
	projects := []string{ids.New(ids.Project), ids.New(ids.Project)}

	require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, status, kind) VALUES ($1,'prune-large@test.local','Prune Large','active','human')`, userID); err != nil {
			return err
		}
		for i, tid := range tenants {
			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
				VALUES ($1,$2,$3,'pln_default','en','UTC')`, tid, fmt.Sprintf("Large T%d", i), fmt.Sprintf("large-t%d", i)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1,$2,'member','active')`, tid, userID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1,$2,'P','p')`, projects[i], tid); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO llm_request_payloads (request_id, tenant_id, project_id, user_id, occurred_at, request_body, expires_at)
				SELECT $1 || g, $2, $3, $4, $5, '', $6
				FROM generate_series(1, $7) AS g`,
				fmt.Sprintf("mreq_exp_%d_", i), tid, projects[i], userID, oldEv, expiredAt, perTenantExpired); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO llm_request_payloads (request_id, tenant_id, project_id, user_id, occurred_at, request_body, expires_at)
				SELECT $1 || g, $2, $3, $4, $5, '', $6
				FROM generate_series(1, $7) AS g`,
				fmt.Sprintf("mreq_fresh_%d_", i), tid, projects[i], userID, freshEv, futureAt, perTenantFresh); err != nil {
				return err
			}
		}
		return nil
	}))

	svc := NewLLMUsageService(cs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	cs.metrics.reset()
	deleted, err := svc.PruneUsage(ctx, now)
	require.NoError(t, err)
	assert.Equal(t, int64(2*perTenantExpired), deleted, "single PruneUsage tick must prune all 110,000 expired rows across 2 tenants")

	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, tid := range tenants {
			var rem int
			require.NoError(t, tx.QueryRow(ctx, `SELECT count(*) FROM llm_request_payloads WHERE tenant_id = $1`, tid).Scan(&rem))
			assert.Equal(t, perTenantFresh, rem, "tenant %s must retain all %d fresh rows", tid, perTenantFresh)
		}
		return nil
	}))
}

func TestModelRouteAndGatewayBatchingIntegration(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	cs := newCountingStore(db)
	f := seedProviderPolicyFixture(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	platform := store.Scope{Platform: true}

	require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE tenants SET security_policy = '{"model_gateway_auto_groups":true,"model_gateway_auto_group_min_providers":1}'::jsonb WHERE id = $1`, f.tenantA)
		return err
	}))

	const numProviders = 40
	provIDs := make([]string, numProviders)
	require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for i := range numProviders {
			pid := ids.New(ids.ModelGatewayProvider)
			provIDs[i] = pid
			infSec := ids.New(ids.Secret)
			mgmtSec := ids.New(ids.Secret)
			for _, sec := range []struct{ id, purpose, last4 string }{
				{infSec, domain.SecretPurposeBackendInference, fmt.Sprintf("i%03d", i)},
				{mgmtSec, domain.SecretPurposeBackendManagement, fmt.Sprintf("m%03d", i)},
			} {
				if _, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, scope, project_id, owner_id, name, type, env_name, file_name, description, value_enc, last4, purpose)
					VALUES ($1,$2,'tenant','','',$3,'api_key','','','','enc',$4,$5)`,
					sec.id, f.tenantA, pid+"."+sec.purpose, sec.last4, sec.purpose); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO model_gateway_providers
				(id, tenant_id, plugin_key, provider_kind, name, inference_base_url, inference_secret_id, management_base_url, management_secret_id, status)
				VALUES ($1,$2,'new-api','external_connector',$3,'https://gw.example.com',$4,'https://gw.example.com',$5,'active')`,
				pid, f.tenantA, fmt.Sprintf("Ext Prov %02d", i), infSec, mgmtSec); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO model_catalog_entries
				(id, tenant_id, provider_id, backend_model, backend_route_ref, model_slug, display_name, protocols, source, enabled)
				VALUES ($1,$2,$3,$4,'',$4,$4,ARRAY['chat'],'manual',true)`,
				ids.New(ids.ModelCatalogEntry), f.tenantA, pid, fmt.Sprintf("model-%02d", i)); err != nil {
				return err
			}
		}
		return nil
	}))

	adminCtx := tenantUserCtx(ctx, f.tenantA, f.adminA, authz.TenantAdmin)
	gwSvc := NewModelGatewayService(cs, audit.NewRecorder(clock.Real{}), testSecretBox(t))
	rgSvc := NewModelRouteGroupService(cs, audit.NewRecorder(clock.Real{}), clock.Real{})

	res1, err := rgSvc.ReconcileAutoGroups(adminCtx)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, int(res1.Created), numProviders)

	cs.metrics.reset()
	tReconcile := time.Now()
	res2, err := rgSvc.ReconcileAutoGroups(adminCtx)
	reconcileDur := time.Since(tReconcile)
	require.NoError(t, err)
	assert.Equal(t, int32(0), res2.Created)
	assert.Equal(t, int32(0), res2.Updated)
	assert.Equal(t, 0, cs.metrics.countOf("GetModelRouteGroupForUpdate"), "unchanged auto-groups must acquire 0 FOR UPDATE locks")
	assert.Equal(t, 0, cs.metrics.countOf("ListModelRouteMembers"), "unchanged auto-groups must execute 0 per-group ListModelRouteMembers")
	assert.Equal(t, 1, cs.metrics.countOf("ListAllModelRouteMembers"), "must preload all members in 1 query")

	cs.metrics.reset()
	tListProv := time.Now()
	provPage, err := gwSvc.ListProviders(adminCtx, 100, "")
	listProvDur := time.Since(tListProv)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(provPage.Items), numProviders)
	assert.Equal(t, 0, cs.metrics.countOf("GetModelGatewaySecretLast4"), "must not N+1 query secrets")
	assert.Equal(t, 1, cs.metrics.countOf("ListModelGatewaySecretLast4ByIDs"), "must batch load secret last4 in 1 query")
	var foundP0 bool
	for _, p := range provPage.Items {
		if p.ID == provIDs[0] {
			foundP0 = true
			assert.Equal(t, "i000", p.InferenceKeyLast4)
			assert.Equal(t, "m000", p.ManagementKeyLast4)
		}
	}
	assert.True(t, foundP0)

	cs.metrics.reset()
	tListRG := time.Now()
	rgPage, err := rgSvc.List(adminCtx, 100, "")
	listRGDur := time.Since(tListRG)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(rgPage.Items), numProviders)
	assert.Equal(t, 0, cs.metrics.countOf("ListModelRouteMembers"), "must not N+1 query route members")
	assert.Equal(t, 1, cs.metrics.countOf("ListModelRouteMembersByGroups"), "must batch load route members in 1 query")
	autoWithMembers := 0
	for _, g := range rgPage.Items {
		if g.ManagedMode == domain.RouteGroupManagedAuto {
			assert.NotEmpty(t, g.Members, "auto route group %s should have members populated", g.ID)
			autoWithMembers++
		}
	}
	assert.GreaterOrEqual(t, autoWithMembers, numProviders)

	cs.metrics.reset()
	tPrev := time.Now()
	prev, err := gwSvc.PreviewDeleteProvider(adminCtx, provIDs[0])
	prevDur := time.Since(tPrev)
	require.NoError(t, err)
	assert.Len(t, prev.AffectedRouteGroups, 1)
	assert.True(t, prev.AffectedRouteGroups[0].WillDisable)
	assert.Equal(t, 0, cs.metrics.countOf("ListModelRouteMembers"), "PreviewDeleteProvider must not N+1 query members")
	assert.Equal(t, 0, cs.metrics.countOf("GetModelRouteRevision"), "PreviewDeleteProvider must not N+1 query revisions")
	assert.Equal(t, 1, cs.metrics.countOf("ListAllModelRouteMembers"))
	assert.Equal(t, 1, cs.metrics.countOf("ListModelRouteRevisionsByIDs"))

	t.Logf("BENCH Win4 ModelRoute/Gateway (N=%d groups/providers): ListProviders=%v (2 SQL) ListRouteGroups=%v (2 SQL) PreviewDeleteProvider=%v (O(1) SQL) ReconcileAutoGroupsUnchanged=%v (0 row locks)",
		len(rgPage.Items), listProvDur, listRGDur, prevDur, reconcileDur)
}

func TestModelGatewayPreviewDeleteProviderConcurrentPublishIntegration(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	cs := newCountingStore(db)
	f := seedProviderPolicyFixture(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	platform := store.Scope{Platform: true}

	provP := ids.New(ids.ModelGatewayProvider)
	provQ := ids.New(ids.ModelGatewayProvider)
	require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, p := range []struct{ id, name string }{
			{provP, "Concurrent Prov P"},
			{provQ, "Concurrent Prov Q"},
		} {
			infSec := ids.New(ids.Secret)
			mgmtSec := ids.New(ids.Secret)
			for _, sec := range []struct{ id, purpose string }{
				{infSec, domain.SecretPurposeBackendInference},
				{mgmtSec, domain.SecretPurposeBackendManagement},
			} {
				if _, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, scope, project_id, owner_id, name, type, env_name, file_name, description, value_enc, last4, purpose)
					VALUES ($1,$2,'tenant','','',$3,'api_key','','','','enc','0000',$4)`,
					sec.id, f.tenantA, p.id+"."+sec.purpose, sec.purpose); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO model_gateway_providers
				(id, tenant_id, plugin_key, provider_kind, name, inference_base_url, inference_secret_id, management_base_url, management_secret_id, status)
				VALUES ($1,$2,'new-api','external_connector',$3,'https://gw.example.com',$4,'https://gw.example.com',$5,'active')`,
				p.id, f.tenantA, p.name, infSec, mgmtSec); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO model_catalog_entries
				(id, tenant_id, provider_id, backend_model, backend_route_ref, model_slug, display_name, protocols, source, enabled)
				VALUES ($1,$2,$3,'shared-model','','shared-model','Shared Model',ARRAY['chat'],'manual',true)`,
				ids.New(ids.ModelCatalogEntry), f.tenantA, p.id); err != nil {
				return err
			}
		}
		return nil
	}))

	adminCtx := tenantUserCtx(ctx, f.tenantA, f.adminA, authz.TenantAdmin)
	rgSvcDB := NewModelRouteGroupService(db, audit.NewRecorder(clock.Real{}), clock.Real{})
	gwSvc := NewModelGatewayService(cs, audit.NewRecorder(clock.Real{}), testSecretBox(t))

	name := "Concurrent Publish Group"
	slug := "conc-pub-model"
	strategy := domain.RouteStrategyOrder
	enabled := true
	membersP := []domain.RouteMember{{ProviderID: provP, BackendModel: "shared-model", Protocol: "chat", Enabled: &enabled, Priority: 1, Weight: 1}}
	created, err := rgSvcDB.Create(adminCtx, RouteGroupInput{
		Name:      &name,
		ModelSlug: &slug,
		Strategy:  &strategy,
		Members:   &membersP,
		Publish:   true,
	})
	require.NoError(t, err)
	require.NotEmpty(t, created.PublishedRevisionID)
	rev1ID := created.PublishedRevisionID

	membersQ := []domain.RouteMember{{ProviderID: provQ, BackendModel: "shared-model", Protocol: "chat", Enabled: &enabled, Priority: 1, Weight: 1}}
	updated, err := rgSvcDB.Update(adminCtx, created.ID, RouteGroupInput{
		Members:         &membersQ,
		ExpectedVersion: &created.DraftVersion,
	})
	require.NoError(t, err)

	var (
		publishedMidPreview atomic.Bool
		rev2ID              string
		publishErr          error
	)
	cs.setAfterQuery(func(qName string) {
		if qName == "ListAllModelRouteGroups" && publishedMidPreview.CompareAndSwap(false, true) {
			_, r2, err := rgSvcDB.Publish(adminCtx, updated.ID, updated.DraftVersion)
			publishErr = err
			if r2 != nil {
				rev2ID = r2.ID
			}
		}
	})
	defer cs.setAfterQuery(nil)

	prev, err := gwSvc.PreviewDeleteProvider(adminCtx, provP)
	require.NoError(t, err)
	require.True(t, publishedMidPreview.Load(), "concurrent publish hook must run mid-preview")
	require.NoError(t, publishErr, "concurrent publish must succeed without blocking on read-only preview")
	require.NotEmpty(t, rev2ID)
	require.NotEqual(t, rev1ID, rev2ID)

	require.Len(t, prev.AffectedRouteGroups, 1, "group whose R1 referenced provider P must remain reported despite concurrent publish to R2")
	assert.Equal(t, created.ID, prev.AffectedRouteGroups[0].ID)
	assert.True(t, prev.AffectedRouteGroups[0].Published)
	assert.False(t, prev.AffectedRouteGroups[0].WillDisable)
	assert.Equal(t, 1, prev.AffectedRouteGroups[0].RemainingMemberCount)

	var currentPubRev string
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantA, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT published_revision_id FROM model_route_groups WHERE id = $1`, created.ID).Scan(&currentPubRev)
	}))
	assert.Equal(t, rev2ID, currentPubRev)
}

func TestRuntimeRolloutViewAndSweepersIntegration(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	cs := newCountingStore(db)
	f := seedProviderPolicyFixture(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	platform := store.Scope{Platform: true}

	const image = "registry.example.com/opengent/runtime@sha256:4444444444444444444444444444444444444444444444444444444444444444"
	rtV1 := ids.New(ids.RuntimeVersion)
	rtV2 := ids.New(ids.RuntimeVersion)
	rtV3 := ids.New(ids.RuntimeVersion)
	cancelledRollout := ids.New(ids.RuntimeRollout)
	activeRollout := ids.New(ids.RuntimeRollout)
	targetID := ids.New(ids.Target)
	superAdmin := ids.New(ids.User)

	const numInsts = 60
	require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, status, is_super_admin, kind) VALUES ($1,'sa@ro.test','SA','active',true,'human')`, superAdmin); err != nil {
			return err
		}
		for _, rv := range []struct {
			id, ver string
			def     bool
		}{
			{rtV1, "v1.0.0", false},
			{rtV2, "v2.0.0", false},
			{rtV3, "v3.0.0", true},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status, is_default)
				VALUES ($1,$2,$3,'1.0.0','1.0.0','published',$4)`, rv.id, rv.ver, image, rv.def); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1,$2,'ro-target','docker')`, targetID, f.tenantA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_rollouts (id, runtime_version_id, strategy, canary_percent, failure_threshold_percent, status, created_by, metadata_revision)
			VALUES ($1,$2,'on_next_start',100,20,'cancelled',$3,1),
			       ($4,$5,'on_next_start',100,20,'active',$3,1)`,
			cancelledRollout, rtV2, superAdmin, activeRollout, rtV3); err != nil {
			return err
		}
		for i := range numInsts {
			iid := ids.New(ids.Instance)
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes,
				 runtime_version_id, pending_runtime_version_id, last_runtime_rollout_id, runtime_version_mutation_seq, image, target_id)
				VALUES ($1,$2,$3,$4,$5,'running','running','standard',1000,1073741824,10737418240,$6,$7,$8,1,$9,$10)`,
				iid, f.tenantA, f.projectA, f.memberA, fmt.Sprintf("ro-inst-%02d", i), rtV1, rtV2, cancelledRollout, image, targetID); err != nil {
				return err
			}
			if i%2 == 0 {
				if _, err := tx.Exec(ctx, `INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id, status, applied_mutation_seq)
					VALUES ($1,$2,$3,'pending',1)`, f.tenantA, cancelledRollout, iid); err != nil {
					return err
				}
			}
		}
		for i := range 12 {
			nid := ids.New(ids.Node)
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname, arch, last_heartbeat_at, node_settings_hash)
				VALUES ($1,$2,$3,$4,'amd64',now(),'stale')`, nid, f.tenantA, targetID, fmt.Sprintf("n-%02d", i)); err != nil {
				return err
			}
		}
		return nil
	}))

	roSvc := NewRuntimeRolloutService(cs, nil, nil, audit.NewRecorder(clock.Real{}), slog.New(slog.NewTextHandler(io.Discard, nil)))
	saCtx := t3HumanCtx(superAdmin, true, "", "")
	cs.metrics.reset()
	tView := time.Now()
	view, err := roSvc.Get(saCtx, activeRollout)
	viewDur := time.Since(tView)
	require.NoError(t, err)
	assert.Equal(t, int64(numInsts/2), view.RemainingEligible, "exactly half (30) should be eligible after cancelled rollout check")
	assert.Equal(t, 0, cs.metrics.countOf("IsCancelledRolloutPending"), "view() must not N+1 query IsCancelledRolloutPending")
	assert.Equal(t, 1, cs.metrics.countOf("ListCancelledRolloutPendingInstances"), "view() must batch cancelled rollout check in 1 query")

	cs.metrics.reset()
	tNode := time.Now()
	syncer := NewNodeSettingsSyncer(cs, &mockNodeSenderNoFail{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, syncer.SyncNodeSettings(ctx, time.Now()))
	nodeDur := time.Since(tNode)
	assert.Equal(t, 0, cs.metrics.countOf("SetNodeSettingsHash"), "must not update nodes one-by-one")
	assert.Equal(t, 1, cs.metrics.countOf("BatchSetNodeSettingsHash"), "must batch update all 12 nodes in 1 query")

	_, expectedHash, err := nodeSettingsMessage(domain.DefaultImageBuildSettings())
	require.NoError(t, err)
	var totalCount, matchingHashCount int
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT count(*), count(*) FILTER (WHERE node_settings_hash = $2) FROM target_nodes WHERE target_id = $1`,
			targetID, expectedHash,
		).Scan(&totalCount, &matchingHashCount)
	}))
	assert.Equal(t, 12, totalCount, "platform-scoped check must observe all 12 target_nodes rows")
	assert.Equal(t, 12, matchingHashCount, "all 12 online nodes must have the synced settings hash")

	t.Logf("BENCH Win5 RolloutView & NodeSettingsSync: view(N=%d)=%v (1 batch SQL) NodeSettingsSync(N=12)=%v (1 batch SQL)",
		numInsts, viewDur, nodeDur)
}

type mockNodeSenderNoFail struct{}

func (mockNodeSenderNoFail) SendControl(context.Context, string, *tunnelv1.ControlMessage) error {
	return nil
}
