//go:build integration

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type autoGroupPerfFixture struct {
	st        *tracedPGStore
	tenantID  string
	projectID string
	adminID   string
	adminCtx  context.Context
	provA     string
	provB     string
	now       time.Time
	clk       clock.Clock
	rec       *audit.Recorder
}

func seedAutoGroupPerfFixture(t *testing.T, modelCount int) *autoGroupPerfFixture {
	t.Helper()
	ctx := t.Context()
	st := openTracedPGStore(t)

	now := time.Unix(1_800_000_000, 0).UTC()
	clk := clocktest.New(now)
	rec := audit.NewRecorder(clk)

	tenantID := ids.New(ids.Tenant)
	projectID := ids.New(ids.Project)
	adminID := ids.New(ids.User)
	provA := ids.New(ids.ModelGatewayProvider)
	provB := ids.New(ids.ModelGatewayProvider)
	secA := ids.New(ids.Secret)
	secB := ids.New(ids.Secret)
	acctA := ids.New(ids.ModelGatewayAccount)
	acctB := ids.New(ids.ModelGatewayAccount)

	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`INSERT INTO users (id, email, name, kind, status, is_super_admin) VALUES ($1, $2, 'Perf Admin', 'human', 'active', false)`,
			adminID, fmt.Sprintf("ag-perf-%s@example.test", adminID),
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO tenants (id, name, slug, status, plan_id, default_locale, default_timezone, security_policy)
			 VALUES ($1, 'ag-perf', $2, 'active', 'pln_default', 'en-US', 'UTC',
			 '{"allow_model_virtual_keys":true,"model_gateway_auto_groups":true,"model_gateway_auto_group_strategy":"order"}')`,
			tenantID, "ag-perf-"+tenantID[len(tenantID)-6:],
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'tenant_admin', 'active')`,
			tenantID, adminID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO projects (id, tenant_id, name, slug, status) VALUES ($1, $2, 'default', 'default', 'active')`,
			projectID, tenantID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO project_members (project_id, tenant_id, user_id, role) VALUES ($1, $2, $3, 'project_admin')`,
			projectID, tenantID, adminID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO model_gateway_plugins (id, plugin_key, platform_status, tenant_default_status)
			 VALUES ('mgp_opengent_agperf', 'opengent', 'allowed', 'enabled')
			 ON CONFLICT (plugin_key) DO UPDATE SET platform_status = 'allowed', tenant_default_status = 'enabled'`,
		); err != nil {
			return err
		}

		for _, p := range []struct {
			id, secID, acctID, name, respURL string
		}{
			{provA, secA, acctA, "Provider A", "https://api-a.example.test/v1"},
			{provB, secB, acctB, "Provider B", ""},
		} {
			if _, err := tx.Exec(ctx,
				`INSERT INTO model_gateway_providers (
					id, tenant_id, plugin_key, plugin_version, provider_kind, name, upstream_provider,
					upstream_base_url, upstream_config, chat_base_url, responses_base_url, status, allowed_project_ids
				) VALUES ($1, $2, 'opengent', '1.0.0', 'native', $3, 'openai_compatible',
					'https://api.example.test/v1', '{}'::jsonb, 'https://api.example.test/v1', $4, 'active', '{}')`,
				p.id, tenantID, p.name, p.respURL,
			); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx,
				`INSERT INTO secrets (id, tenant_id, scope, project_id, owner_id, name, type, env_name, file_name,
					description, value_enc, last4, allowed_project_ids, purpose, bound_destination, aad_version)
				 VALUES ($1, $2, 'tenant', '', '', $3, 'api_key', '', '', '', decode('deadbeef', 'hex'), '1234', '{}',
					'upstream_credential', 'https://api.example.test', 1)`,
				p.secID, tenantID, "sec-"+p.id,
			); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx,
				`INSERT INTO model_gateway_accounts (id, tenant_id, provider_id, secret_id, account_label, auth_kind, status)
				 VALUES ($1, $2, $3, $4, 'default', 'api_key', 'active')`,
				p.acctID, tenantID, p.id, p.secID,
			); err != nil {
				return err
			}
		}

		idsA := make([]string, modelCount)
		modelsA := make([]string, modelCount)
		refsA := make([]string, modelCount)
		slugsA := make([]string, modelCount)
		dispsA := make([]string, modelCount)
		protosA := make([]string, modelCount)
		ctxToksA := make([]int32, modelCount)
		enabledA := make([]bool, modelCount)
		pricesA := make([]string, modelCount)
		priceSrcA := make([]string, modelCount)
		for i := range modelCount {
			slug := fmt.Sprintf("gpt-perf-%04d", i)
			idsA[i] = ids.New(ids.ModelCatalogEntry)
			modelsA[i] = slug
			slugsA[i] = slug
			dispsA[i] = fmt.Sprintf("GPT Perf %04d", i)
			protosA[i] = "chat,responses"
			enabledA[i] = true
			priceSrcA[i] = domain.PriceSourceManual
		}
		if err := q.CreateModelCatalogEntriesBatch(ctx, sqlc.CreateModelCatalogEntriesBatchParams{
			Ids: idsA, TenantID: tenantID, ProviderID: provA,
			BackendModels: modelsA, BackendRouteRefs: refsA, ModelSlugs: slugsA, DisplayNames: dispsA,
			ProtocolsCsv: protosA, ContextTokens: ctxToksA, Source: "manual", Enableds: enabledA,
			CreatedBy: text(adminID), PriceSnapshots: pricesA, PriceSources: priceSrcA,
		}); err != nil {
			return err
		}

		idsB := make([]string, modelCount)
		protosB := make([]string, modelCount)
		for i := range modelCount {
			idsB[i] = ids.New(ids.ModelCatalogEntry)
			protosB[i] = "chat"
		}
		return q.CreateModelCatalogEntriesBatch(ctx, sqlc.CreateModelCatalogEntriesBatchParams{
			Ids: idsB, TenantID: tenantID, ProviderID: provB,
			BackendModels: modelsA, BackendRouteRefs: refsA, ModelSlugs: slugsA, DisplayNames: dispsA,
			ProtocolsCsv: protosB, ContextTokens: ctxToksA, Source: "manual", Enableds: enabledA,
			CreatedBy: text(adminID), PriceSnapshots: pricesA, PriceSources: priceSrcA,
		})
	}))

	adminCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: adminID}),
		tenant.Scope{TenantID: tenantID, Slug: "ag-perf", Status: domain.TenantActive, Role: authz.TenantAdmin},
	)

	return &autoGroupPerfFixture{
		st:        st,
		tenantID:  tenantID,
		projectID: projectID,
		adminID:   adminID,
		adminCtx:  adminCtx,
		provA:     provA,
		provB:     provB,
		now:       now,
		clk:       clk,
		rec:       rec,
	}
}

func TestAutoGroupReconcileBatchLivePG18(t *testing.T) {
	const modelCount = 500
	ctx := t.Context()
	f := seedAutoGroupPerfFixture(t, modelCount)
	rgSvc := NewModelRouteGroupService(f.st, f.rec, f.clk)

	manualSlugClean := "manual-clean-model"
	manualSlugEmpty := "manual-empty-model"
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		for _, slug := range []string{manualSlugClean, manualSlugEmpty} {
			if _, err := q.CreateModelCatalogEntry(ctx, sqlc.CreateModelCatalogEntryParams{
				ID: ids.New(ids.ModelCatalogEntry), TenantID: f.tenantID, ProviderID: f.provA,
				BackendModel: slug, BackendRouteRef: "", ModelSlug: slug, DisplayName: slug,
				Protocols: []string{"chat"}, Source: "manual", Enabled: true, CreatedBy: text(f.adminID),
				PriceSource: domain.PriceSourceManual,
			}); err != nil {
				return err
			}
		}
		if _, err := q.CreateModelCatalogEntry(ctx, sqlc.CreateModelCatalogEntryParams{
			ID: ids.New(ids.ModelCatalogEntry), TenantID: f.tenantID, ProviderID: f.provB,
			BackendModel: manualSlugClean, BackendRouteRef: "", ModelSlug: manualSlugClean, DisplayName: manualSlugClean,
			Protocols: []string{"chat"}, Source: "manual", Enabled: true, CreatedBy: text(f.adminID),
			PriceSource: domain.PriceSourceManual,
		}); err != nil {
			return err
		}
		return nil
	}))

	en := true
	nameClean := "Manual Clean"
	nameEmpty := "Manual Empty"
	_, err := rgSvc.Create(f.adminCtx, RouteGroupInput{
		Name:      &nameClean,
		ModelSlug: &manualSlugClean,
		Members: &[]domain.RouteMember{
			{ProviderID: f.provA, BackendModel: manualSlugClean, Protocol: "chat", Priority: 0, Weight: 2, Enabled: &en},
		},
		Publish: true,
	})
	require.NoError(t, err)
	emptyManual, err := rgSvc.Create(f.adminCtx, RouteGroupInput{
		Name:      &nameEmpty,
		ModelSlug: &manualSlugEmpty,
		Members:   &[]domain.RouteMember{},
		Publish:   false,
	})
	require.NoError(t, err)
	disStatus := domain.RouteGroupDisabled
	_, err = rgSvc.Update(f.adminCtx, emptyManual.ID, RouteGroupInput{Status: &disStatus})
	require.NoError(t, err)

	f.st.resetCounters()
	t0 := time.Now()
	createRes, err := rgSvc.ReconcileAutoGroups(f.adminCtx)
	createDur := time.Since(t0)
	createQueries := f.st.tracer.sqlQueries.Load()
	require.NoError(t, err)
	t.Logf("PERF reconcileAutoGroups 500-create: dur=%v sql_queries=%d projected_2ms_rtt=%v",
		createDur, createQueries, time.Duration(createQueries)*2*time.Millisecond)
	require.Equal(t, int32(modelCount), createRes.Created)
	require.Equal(t, int32(2), createRes.Updated)
	require.Equal(t, int32(0), createRes.Disabled)
	require.Equal(t, int32(modelCount), createRes.TotalAutoGroups)
	require.LessOrEqual(t, createQueries, int64(30), "500-create must execute in O(1) SQL RTTs")

	var (
		autoGroups   []sqlc.ModelRouteGroup
		allMembers   []sqlc.ModelRouteMember
		pubRevs      []sqlc.ModelRouteRevision
		publishAudit int
		reconcAudit  int
	)
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var qerr error
		if autoGroups, qerr = q.ListAllModelRouteGroups(ctx, f.tenantID); qerr != nil {
			return qerr
		}
		if allMembers, qerr = q.ListAllModelRouteMembers(ctx, f.tenantID); qerr != nil {
			return qerr
		}
		if pubRevs, qerr = q.ListPublishedModelRouteRevisions(ctx, f.tenantID); qerr != nil {
			return qerr
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'publishModelRouteGroup'`, f.tenantID).Scan(&publishAudit); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'reconcileAutoRouteGroups'`, f.tenantID).Scan(&reconcAudit)
	}))
	require.Len(t, autoGroups, modelCount+2)
	require.Len(t, allMembers, modelCount*2+3)
	require.Len(t, pubRevs, modelCount+2)
	require.Equal(t, modelCount+3, publishAudit)
	require.Equal(t, 1, reconcAudit)
	for _, r := range pubRevs {
		var snap domain.RouteStrategySnapshot
		var ms []domain.RouteMember
		require.NoError(t, json.Unmarshal(r.StrategySnapshot, &snap))
		require.NoError(t, json.Unmarshal(r.MembersSnapshot, &ms))
		require.Equal(t, domain.RouteStrategyOrder, snap.Strategy)
		require.NotEmpty(t, ms)
		for _, m := range ms {
			require.Equal(t, domain.GatewayPluginOpenGent, m.PluginKey)
		}
	}

	f.st.resetCounters()
	t0 = time.Now()
	noopRes, err := rgSvc.ReconcileAutoGroups(f.adminCtx)
	noopDur := time.Since(t0)
	noopQueries := f.st.tracer.sqlQueries.Load()
	require.NoError(t, err)
	t.Logf("PERF reconcileAutoGroups 500-noop: dur=%v sql_queries=%d", noopDur, noopQueries)
	require.Equal(t, int32(0), noopRes.Created)
	require.Equal(t, int32(0), noopRes.Updated)
	require.Equal(t, int32(0), noopRes.Disabled)
	require.Equal(t, int32(2), noopRes.SkippedManual)
	require.Equal(t, int32(modelCount), noopRes.TotalAutoGroups)
	require.LessOrEqual(t, noopQueries, int64(12))

	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`UPDATE tenants SET security_policy = '{"allow_model_virtual_keys":true,"model_gateway_auto_groups":true,"model_gateway_auto_group_strategy":"weighted"}' WHERE id = $1`,
			f.tenantID,
		)
		return err
	}))

	f.st.resetCounters()
	t0 = time.Now()
	updRes, err := rgSvc.ReconcileAutoGroups(f.adminCtx)
	updDur := time.Since(t0)
	updQueries := f.st.tracer.sqlQueries.Load()
	require.NoError(t, err)
	t.Logf("PERF reconcileAutoGroups 500-strategy-update: dur=%v sql_queries=%d projected_2ms_rtt=%v",
		updDur, updQueries, time.Duration(updQueries)*2*time.Millisecond)
	require.Equal(t, int32(0), updRes.Created)
	require.Equal(t, int32(modelCount), updRes.Updated)
	require.Equal(t, int32(0), updRes.Disabled)
	require.Equal(t, int32(modelCount), updRes.TotalAutoGroups)
	require.LessOrEqual(t, updQueries, int64(30), "500-strategy-update must execute in O(1) SQL RTTs")

	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		revs, err := q.ListPublishedModelRouteRevisions(ctx, f.tenantID)
		if err != nil {
			return err
		}
		weightedCount := 0
		for _, r := range revs {
			var snap domain.RouteStrategySnapshot
			if err := json.Unmarshal(r.StrategySnapshot, &snap); err != nil {
				return err
			}
			if snap.Strategy == domain.RouteStrategyWeighted {
				require.Equal(t, int32(2), r.RevisionNo)
				weightedCount++
			}
		}
		require.Equal(t, modelCount, weightedCount)
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'publishModelRouteGroup'`, f.tenantID).Scan(&publishAudit)
	}))
	require.Equal(t, modelCount*2+3, publishAudit)

	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET status = 'disabled' WHERE tenant_id = $1`, f.tenantID)
		return err
	}))

	f.st.resetCounters()
	t0 = time.Now()
	disRes, err := rgSvc.ReconcileAutoGroups(f.adminCtx)
	disDur := time.Since(t0)
	disQueries := f.st.tracer.sqlQueries.Load()
	require.NoError(t, err)
	t.Logf("PERF reconcileAutoGroups 500-disable: dur=%v sql_queries=%d projected_2ms_rtt=%v",
		disDur, disQueries, time.Duration(disQueries)*2*time.Millisecond)
	require.Equal(t, int32(0), disRes.Created)
	require.Equal(t, int32(0), disRes.Updated)
	require.Equal(t, int32(modelCount), disRes.Disabled)
	require.Equal(t, int32(0), disRes.TotalAutoGroups)
	require.LessOrEqual(t, disQueries, int64(20), "500-disable must execute in O(1) SQL RTTs")

	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET status = 'active' WHERE tenant_id = $1`, f.tenantID)
		return err
	}))

	f.st.tracer.rtt.Store(int64(2 * time.Millisecond))
	f.st.resetCounters()
	t0 = time.Now()
	reenableRes, err := rgSvc.ReconcileAutoGroups(f.adminCtx)
	rttDur := time.Since(t0)
	rttQueries := f.st.tracer.sqlQueries.Load()
	f.st.tracer.rtt.Store(0)
	require.NoError(t, err)
	t.Logf("PERF reconcileAutoGroups 500-reenable @2ms-RTT: dur=%v sql_queries=%d", rttDur, rttQueries)
	require.Equal(t, int32(modelCount), reenableRes.Updated)
	require.Less(t, rttDur, 2*time.Second, "500-model reconcile over 2ms cloud RTT must finish well below 15s timeout")
	require.LessOrEqual(t, rttQueries, int64(30))

	var targetGroupID string
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM model_route_groups WHERE tenant_id = $1 AND managed_mode = 'auto' ORDER BY id LIMIT 1`, f.tenantID).Scan(&targetGroupID)
	}))
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`UPDATE tenants SET security_policy = '{"allow_model_virtual_keys":true,"model_gateway_auto_groups":true,"model_gateway_auto_group_strategy":"order"}' WHERE id = $1`,
			f.tenantID,
		)
		return err
	}))

	lockTx, err := f.st.pool.BeginTx(ctx, pgx.TxOptions{})
	require.NoError(t, err)
	defer func() { _ = lockTx.Rollback(context.Background()) }()
	_, err = lockTx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended('opengent.model_route_group:' || $1::text || ':' || $2::text, 0))`,
		f.tenantID, targetGroupID,
	)
	require.NoError(t, err)

	rgSvc.prepareTimeout = 60 * time.Millisecond
	_, lockErr := rgSvc.ReconcileAutoGroups(f.adminCtx)
	require.Error(t, lockErr)
	require.Equal(t, errs.CodeUnavailable, errs.From(lockErr).Code)

	var orderCount int
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM model_route_groups WHERE tenant_id = $1 AND managed_mode = 'auto' AND strategy = 'order'`, f.tenantID).Scan(&orderCount)
	}))
	require.Equal(t, 0, orderCount, "lock timeout must roll back all 500 auto groups atomically")

	require.NoError(t, lockTx.Rollback(ctx))
	rgSvc.prepareTimeout = 0

	cancelCtx, cancelFn := context.WithCancel(f.adminCtx)
	cancelHook := func(sqlText string) {
		if strings.Contains(sqlText, "-- name: PublishModelRouteGroupsBatch") {
			cancelFn()
		}
	}
	f.st.tracer.onQuery.Store(&cancelHook)
	_, cancelErr := rgSvc.ReconcileAutoGroups(cancelCtx)
	f.st.tracer.onQuery.Store(nil)
	require.Error(t, cancelErr)

	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM model_route_groups WHERE tenant_id = $1 AND managed_mode = 'auto' AND strategy = 'order'`, f.tenantID).Scan(&orderCount)
	}))
	require.Equal(t, 0, orderCount, "context cancellation must roll back all 500 auto groups atomically")

	projectID2 := ids.New(ids.Project)
	provScoped := ids.New(ids.ModelGatewayProvider)
	secScoped := ids.New(ids.Secret)
	acctScoped := ids.New(ids.ModelGatewayAccount)
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`INSERT INTO projects (id, tenant_id, name, slug, status) VALUES ($1, $2, 'second', 'second', 'active')`,
			projectID2, f.tenantID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO model_gateway_providers (
				id, tenant_id, plugin_key, plugin_version, provider_kind, name, upstream_provider,
				upstream_base_url, upstream_config, chat_base_url, status, allowed_project_ids
			) VALUES ($1, $2, 'opengent', '1.0.0', 'native', 'Scoped Provider', 'openai_compatible',
				'https://scoped.example.test/v1', '{}'::jsonb, 'https://scoped.example.test/v1', 'active', $3)`,
			provScoped, f.tenantID, []string{f.projectID, projectID2},
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO secrets (id, tenant_id, scope, project_id, owner_id, name, type, env_name, file_name,
				description, value_enc, last4, allowed_project_ids, purpose, bound_destination, aad_version)
			 VALUES ($1, $2, 'tenant', '', '', 'sec-scoped', 'api_key', '', '', '', decode('deadbeef', 'hex'), '5678', '{}',
				'upstream_credential', 'https://scoped.example.test', 1)`,
			secScoped, f.tenantID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO model_gateway_accounts (id, tenant_id, provider_id, secret_id, account_label, auth_kind, status)
			 VALUES ($1, $2, $3, $4, 'default', 'api_key', 'active')`,
			acctScoped, f.tenantID, provScoped, secScoped,
		); err != nil {
			return err
		}
		for _, slug := range []string{"scoped-multi-1", "scoped-multi-2"} {
			if _, err := q.CreateModelCatalogEntry(ctx, sqlc.CreateModelCatalogEntryParams{
				ID: ids.New(ids.ModelCatalogEntry), TenantID: f.tenantID, ProviderID: provScoped,
				BackendModel: slug, BackendRouteRef: "", ModelSlug: slug, DisplayName: slug,
				Protocols: []string{"chat"}, Source: "manual", Enabled: true, CreatedBy: text(f.adminID),
				PriceSource: domain.PriceSourceManual,
			}); err != nil {
				return err
			}
		}
		return nil
	}))

	scopedRes, err := rgSvc.ReconcileAutoGroups(f.adminCtx)
	require.NoError(t, err)
	require.Equal(t, int32(2), scopedRes.Created)
	require.Equal(t, int32(modelCount), scopedRes.Updated)

	wantProjects := []string{f.projectID, projectID2}
	slices.Sort(wantProjects)
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		groups, err := q.ListAllModelRouteGroups(ctx, f.tenantID)
		if err != nil {
			return err
		}
		found := 0
		for _, g := range groups {
			if g.ModelSlug == "scoped-multi-1" || g.ModelSlug == "scoped-multi-2" {
				require.Equal(t, wantProjects, g.AllowedProjectIds)
				require.Equal(t, domain.RouteGroupPublished, g.Status)
				found++
			}
		}
		require.Equal(t, 2, found)
		return nil
	}))
}

func TestRouteCascadeBatchLivePG18(t *testing.T) {
	const (
		modelCount  = 500
		policyCount = 50
		vkCount     = 1000
	)
	ctx := t.Context()
	f := seedAutoGroupPerfFixture(t, modelCount)
	rgSvc := NewModelRouteGroupService(f.st, f.rec, f.clk)

	res, err := rgSvc.ReconcileAutoGroups(f.adminCtx)
	require.NoError(t, err)
	require.Equal(t, int32(modelCount), res.Created)

	var (
		allGroups []sqlc.ModelRouteGroup
		oldProvA  sqlc.ModelGatewayProvider
	)
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var qerr error
		if allGroups, qerr = q.ListAllModelRouteGroups(ctx, f.tenantID); qerr != nil {
			return qerr
		}
		if oldProvA, qerr = q.GetModelGatewayProvider(ctx, sqlc.GetModelGatewayProviderParams{
			TenantID: f.tenantID, ID: f.provA,
		}); qerr != nil {
			return qerr
		}

		group0 := allGroups[0]
		group1 := allGroups[1]
		for i := range policyCount {
			condJSON, merr := json.Marshal(domain.ModelGatewayPolicyConditions{
				RouteGroupIDs: []string{group0.ID, group1.ID},
				ModelSlugs:    []string{group0.ModelSlug},
			})
			if merr != nil {
				return merr
			}
			actsJSON, merr := json.Marshal(domain.ModelGatewayPolicyActions{
				PreferProviderIDs: []string{f.provA, f.provB},
			})
			if merr != nil {
				return merr
			}
			if _, cerr := q.CreateModelGatewayPolicy(ctx, sqlc.CreateModelGatewayPolicyParams{
				ID: ids.New(ids.ModelGatewayPolicy), TenantID: f.tenantID,
				Name: fmt.Sprintf("pol-%03d", i), Description: "", Enabled: true,
				Priority: int32(i + 1), Mode: domain.PolicyModeEnforce,
				Conditions: condJSON, Actions: actsJSON, CreatedBy: text(f.adminID),
			}); cerr != nil {
				return cerr
			}
		}

		vkIDs := make([]string, vkCount)
		vkNames := make([]string, vkCount)
		vkHashes := make([]string, vkCount)
		for i := range vkCount {
			vkIDs[i] = ids.New(ids.ModelVirtualKey)
			vkNames[i] = fmt.Sprintf("vk-cascade-%04d", i)
			vkHashes[i] = fmt.Sprintf("%08x%s", i+1, strings.Repeat("cd", 28))
		}
		_, execErr := tx.Exec(ctx, `
			INSERT INTO model_virtual_keys (
				id, tenant_id, user_id, project_id, name, route_group_ids, model_patterns,
				secret_hash, last4, expires_at, created_by, created_at, updated_at
			)
			SELECT
				unnest($1::text[]), $2, $3, $4, unnest($5::text[]),
				ARRAY[$6, $7]::text[], ARRAY[$8, 'other-*']::text[],
				unnest($9::text[]), '9999', $10, $3, $11, $11`,
			vkIDs, f.tenantID, f.adminID, f.projectID, vkNames,
			group0.ID, group1.ID, group0.ModelSlug, vkHashes,
			f.now.Add(24*time.Hour), f.now,
		)
		return execErr
	}))

	newProvA := oldProvA
	newProvA.ResponsesBaseUrl = ""
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_gateway_providers SET responses_base_url = '' WHERE tenant_id = $1 AND id = $2`, f.tenantID, f.provA)
		return err
	}))

	f.st.resetCounters()
	t0 := time.Now()
	var updatedGroups []DetachedRouteGroup
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var cerr error
		updatedGroups, cerr = cascadeProviderUpdateTx(f.adminCtx, q, f.clk, f.rec, f.tenantID, f.adminID, oldProvA, newProvA)
		return cerr
	}))
	provUpdDur := time.Since(t0)
	provUpdQueries := f.st.tracer.sqlQueries.Load()
	t.Logf("PERF cascadeProviderUpdateTx 500-groups: dur=%v sql_queries=%d projected_2ms_rtt=%v",
		provUpdDur, provUpdQueries, time.Duration(provUpdQueries)*2*time.Millisecond)
	require.Len(t, updatedGroups, modelCount)
	for _, g := range updatedGroups {
		require.Equal(t, routeDetachActionRepublished, g.Action)
	}
	require.LessOrEqual(t, provUpdQueries, int64(30), "cascadeProviderUpdateTx across 500 groups must execute in O(1) SQL RTTs")

	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var respMembers, updAudits int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM model_route_members WHERE tenant_id = $1 AND provider_id = $2 AND protocol = 'responses'`, f.tenantID, f.provA).Scan(&respMembers); err != nil {
			return err
		}
		require.Equal(t, 0, respMembers)
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'updateModelRouteGroup'`, f.tenantID).Scan(&updAudits); err != nil {
			return err
		}
		require.Equal(t, modelCount, updAudits)
		return nil
	}))

	f.st.resetCounters()
	t0 = time.Now()
	var detached []DetachedRouteGroup
	var polCleaned int
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		detached, err = detachFromRouteGroupsTx(
			f.adminCtx, q, f.clk, f.rec, f.tenantID, f.adminID, "provider_deleted",
			func(m domain.RouteMember) bool { return m.ProviderID == f.provA },
			func(dm *domain.DecisionModelConfig) bool { return dm != nil && dm.ProviderID == f.provA },
		)
		if err != nil {
			return err
		}
		polCleaned, err = cleanupPoliciesForDeletedProviderTx(f.adminCtx, q, f.rec, f.tenantID, f.provA)
		return err
	}))
	detachDur := time.Since(t0)
	detachQueries := f.st.tracer.sqlQueries.Load()
	t.Logf("PERF detachFromRouteGroupsTx 500-groups + 50-policies: dur=%v sql_queries=%d projected_2ms_rtt=%v",
		detachDur, detachQueries, time.Duration(detachQueries)*2*time.Millisecond)
	require.Len(t, detached, modelCount)
	require.Equal(t, policyCount, polCleaned)
	for _, d := range detached {
		require.Equal(t, routeDetachActionRepublished, d.Action)
	}
	require.LessOrEqual(t, detachQueries, int64(35), "detach + policy cleanup must execute in O(1) SQL RTTs")

	group0 := allGroups[0]
	group1 := allGroups[1]
	newSlug := group0.ModelSlug + "-renamed"

	f.st.tracer.rtt.Store(int64(2 * time.Millisecond))
	f.st.resetCounters()
	t0 = time.Now()
	var polRenamed, vkRenamed int
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		polRenamed, vkRenamed, err = renameRouteGroupSlugReferencesTx(f.adminCtx, q, f.rec, f.tenantID, group0.ModelSlug, newSlug)
		return err
	}))
	renameDur := time.Since(t0)
	renameQueries := f.st.tracer.sqlQueries.Load()
	f.st.tracer.rtt.Store(0)
	t.Logf("PERF renameRouteGroupSlugReferencesTx 1000-VKs + 50-policies @2ms-RTT: dur=%v sql_queries=%d", renameDur, renameQueries)
	require.Equal(t, policyCount, polRenamed)
	require.Equal(t, vkCount, vkRenamed)
	require.LessOrEqual(t, renameQueries, int64(10), "1000-VK + 50-policy rename must execute in O(1) SQL RTTs")
	require.Less(t, renameDur, 500*time.Millisecond)

	f.st.resetCounters()
	t0 = time.Now()
	var polDel, vkDel int
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		polDel, vkDel, err = cleanupReferencesForDeletedRouteGroupTx(f.adminCtx, q, f.rec, f.tenantID, group0.ID)
		return err
	}))
	delRefDur := time.Since(t0)
	delRefQueries := f.st.tracer.sqlQueries.Load()
	t.Logf("PERF cleanupReferencesForDeletedRouteGroupTx 1000-VKs + 50-policies: dur=%v sql_queries=%d projected_2ms_rtt=%v",
		delRefDur, delRefQueries, time.Duration(delRefQueries)*2*time.Millisecond)
	require.Equal(t, policyCount, polDel)
	require.Equal(t, vkCount, vkDel)
	require.LessOrEqual(t, delRefQueries, int64(10), "1000-VK + 50-policy delete cleanup must execute in O(1) SQL RTTs")

	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		vks, err := q.ListActiveModelVirtualKeysWithBindings(ctx, f.tenantID)
		if err != nil {
			return err
		}
		require.Len(t, vks, vkCount)
		for _, k := range vks {
			require.True(t, slices.Equal(k.RouteGroupIds, []string{group1.ID}), "vk %s route_group_ids = %v", k.ID, k.RouteGroupIds)
			require.True(t, slices.Equal(k.ModelPatterns, []string{newSlug, "other-*"}), "vk %s model_patterns = %v", k.ID, k.ModelPatterns)
		}
		var vkAudits, polAudits int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'updateModelVirtualKey'`, f.tenantID).Scan(&vkAudits); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'updateModelGatewayPolicy'`, f.tenantID).Scan(&polAudits); err != nil {
			return err
		}
		require.Equal(t, vkCount*2, vkAudits)
		require.Equal(t, policyCount*3, polAudits)
		return nil
	}))
}

func TestAutoGroupDuplicateManualWavesAndDraftBatchCASLivePG18(t *testing.T) {
	const manualCount = 50
	ctx := t.Context()
	f := seedAutoGroupPerfFixture(t, 0)
	rgSvc := NewModelRouteGroupService(f.st, f.rec, f.clk)

	provC := ids.New(ids.ModelGatewayProvider)
	secC := ids.New(ids.Secret)
	acctC := ids.New(ids.ModelGatewayAccount)

	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`INSERT INTO model_gateway_providers (
				id, tenant_id, plugin_key, plugin_version, provider_kind, name, upstream_provider,
				upstream_base_url, upstream_config, chat_base_url, status, allowed_project_ids
			) VALUES ($1, $2, 'opengent', '1.0.0', 'native', 'Provider C', 'openai_compatible',
				'https://api-c.example.test/v1', '{}'::jsonb, 'https://api-c.example.test/v1', 'active', '{}')`,
			provC, f.tenantID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO secrets (id, tenant_id, scope, project_id, owner_id, name, type, env_name, file_name,
				description, value_enc, last4, allowed_project_ids, purpose, bound_destination, aad_version)
			 VALUES ($1, $2, 'tenant', '', '', 'sec-prov-c', 'api_key', '', '', '', decode('deadbeef', 'hex'), '3333', '{}',
				'upstream_credential', 'https://api-c.example.test', 1)`,
			secC, f.tenantID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO model_gateway_accounts (id, tenant_id, provider_id, secret_id, account_label, auth_kind, status)
			 VALUES ($1, $2, $3, $4, 'default', 'api_key', 'active')`,
			acctC, f.tenantID, provC, secC,
		); err != nil {
			return err
		}

		idsA := make([]string, manualCount)
		idsB := make([]string, manualCount)
		idsC := make([]string, manualCount)
		backendA := make([]string, manualCount)
		slugA := make([]string, manualCount)
		backendB := make([]string, manualCount)
		slugB := make([]string, manualCount)
		backendC := make([]string, manualCount)
		slugC := make([]string, manualCount)
		refs := make([]string, manualCount)
		disps := make([]string, manualCount)
		protos := make([]string, manualCount)
		ctxToks := make([]int32, manualCount)
		enableds := make([]bool, manualCount)
		prices := make([]string, manualCount)
		priceSrcs := make([]string, manualCount)

		for i := range manualCount {
			dotSlug := fmt.Sprintf("deepseek-v4.1-wave-%03d", i)
			canonSlug := fmt.Sprintf("deepseek-v4-1-wave-%03d", i)
			aliasBackendC := fmt.Sprintf("ds-wave-alias-%03d", i)

			idsA[i] = ids.New(ids.ModelCatalogEntry)
			backendA[i] = dotSlug
			slugA[i] = dotSlug

			idsB[i] = ids.New(ids.ModelCatalogEntry)
			backendB[i] = canonSlug
			slugB[i] = canonSlug

			idsC[i] = ids.New(ids.ModelCatalogEntry)
			backendC[i] = aliasBackendC
			slugC[i] = dotSlug

			disps[i] = dotSlug
			protos[i] = "chat"
			enableds[i] = true
			priceSrcs[i] = domain.PriceSourceManual
		}
		if err := q.CreateModelCatalogEntriesBatch(ctx, sqlc.CreateModelCatalogEntriesBatchParams{
			Ids: idsA, TenantID: f.tenantID, ProviderID: f.provA,
			BackendModels: backendA, BackendRouteRefs: refs, ModelSlugs: slugA, DisplayNames: disps,
			ProtocolsCsv: protos, ContextTokens: ctxToks, Source: "manual", Enableds: enableds,
			CreatedBy: text(f.adminID), PriceSnapshots: prices, PriceSources: priceSrcs,
		}); err != nil {
			return err
		}
		if err := q.CreateModelCatalogEntriesBatch(ctx, sqlc.CreateModelCatalogEntriesBatchParams{
			Ids: idsB, TenantID: f.tenantID, ProviderID: f.provB,
			BackendModels: backendB, BackendRouteRefs: refs, ModelSlugs: slugB, DisplayNames: disps,
			ProtocolsCsv: protos, ContextTokens: ctxToks, Source: "manual", Enableds: enableds,
			CreatedBy: text(f.adminID), PriceSnapshots: prices, PriceSources: priceSrcs,
		}); err != nil {
			return err
		}
		return q.CreateModelCatalogEntriesBatch(ctx, sqlc.CreateModelCatalogEntriesBatchParams{
			Ids: idsC, TenantID: f.tenantID, ProviderID: provC,
			BackendModels: backendC, BackendRouteRefs: refs, ModelSlugs: slugC, DisplayNames: disps,
			ProtocolsCsv: protos, ContextTokens: ctxToks, Source: "manual", Enableds: enableds,
			CreatedBy: text(f.adminID), PriceSnapshots: prices, PriceSources: priceSrcs,
		})
	}))

	en := true
	manualIDs := make([]string, manualCount)
	for i := range manualCount {
		dotSlug := fmt.Sprintf("deepseek-v4.1-wave-%03d", i)
		name := fmt.Sprintf("Manual Wave %03d", i)
		created, err := rgSvc.Create(f.adminCtx, RouteGroupInput{
			Name:      &name,
			ModelSlug: &dotSlug,
			Members: &[]domain.RouteMember{
				{ProviderID: f.provA, BackendModel: dotSlug, Protocol: "chat", Priority: 0, Weight: 1, Enabled: &en},
			},
			Publish: true,
		})
		require.NoError(t, err)
		manualIDs[i] = created.ID
	}

	var beforePubAudits int
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'publishModelRouteGroup'`, f.tenantID).Scan(&beforePubAudits)
	}))
	require.Equal(t, manualCount, beforePubAudits)

	f.st.resetCounters()
	t0 := time.Now()
	waveRes, err := rgSvc.ReconcileAutoGroups(f.adminCtx)
	waveDur := time.Since(t0)
	waveQueries := f.st.tracer.sqlQueries.Load()
	require.NoError(t, err)
	t.Logf("PERF reconcileAutoGroups 50-manual-groups x 2-waves: dur=%v sql_queries=%d projected_2ms_rtt=%v",
		waveDur, waveQueries, time.Duration(waveQueries)*2*time.Millisecond)
	require.Equal(t, int32(0), waveRes.Created)
	require.Equal(t, int32(manualCount*2), waveRes.Updated)
	require.Equal(t, int32(0), waveRes.SkippedManual)
	require.LessOrEqual(t, waveQueries, int64(35), "duplicate manual-group waves must execute in O(waves) SQL RTTs")

	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		groups, err := q.ListAllModelRouteGroups(ctx, f.tenantID)
		if err != nil {
			return err
		}
		require.Len(t, groups, manualCount)
		memberRows, err := q.ListAllModelRouteMembers(ctx, f.tenantID)
		if err != nil {
			return err
		}
		byGroup := groupRouteMembersByGroupID(memberRows)
		pubRevs, err := q.ListPublishedModelRouteRevisions(ctx, f.tenantID)
		if err != nil {
			return err
		}
		revByGroup := make(map[string]sqlc.ModelRouteRevision, len(pubRevs))
		for _, r := range pubRevs {
			revByGroup[r.RouteGroupID] = r
		}
		for _, g := range groups {
			require.Equal(t, domain.RouteGroupPublished, g.Status)
			require.Equal(t, int64(6), g.DraftVersion)
			require.True(t, g.PublishedDraftVersion.Valid && g.PublishedDraftVersion.Int64 == 6)
			ms := byGroup[g.ID]
			require.Len(t, ms, 3)
			require.Equal(t, []string{f.provA, f.provB, provC}, []string{ms[0].ProviderID, ms[1].ProviderID, ms[2].ProviderID})
			require.Equal(t, []int32{0, 1, 2}, []int32{ms[0].Priority, ms[1].Priority, ms[2].Priority})
			rev, ok := revByGroup[g.ID]
			require.True(t, ok)
			require.Equal(t, int32(3), rev.RevisionNo)
		}
		var afterPubAudits int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'publishModelRouteGroup'`, f.tenantID).Scan(&afterPubAudits); err != nil {
			return err
		}
		require.Equal(t, manualCount*3, afterPubAudits)
		return nil
	}))

	casErr := f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		b := newRouteGroupDraftBatchBuilder(f.tenantID, 2)
		if err := b.add(manualIDs[0], 6, routeGroupDraftUpdate{VersionDelta: 1, SetStatus: true, Status: domain.RouteGroupDisabled}); err != nil {
			return err
		}
		if err := b.add(manualIDs[1], 5, routeGroupDraftUpdate{VersionDelta: 1, SetStatus: true, Status: domain.RouteGroupDisabled}); err != nil {
			return err
		}
		_, err := b.execute(ctx, q)
		return err
	})
	require.Error(t, casErr)
	require.Equal(t, errs.CodeConflict, errs.From(casErr).Code)

	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		g0, err := q.GetModelRouteGroup(ctx, sqlc.GetModelRouteGroupParams{TenantID: f.tenantID, ID: manualIDs[0]})
		if err != nil {
			return err
		}
		require.Equal(t, domain.RouteGroupPublished, g0.Status, "CAS conflict rollback must leave group 0 untouched")
		require.Equal(t, int64(6), g0.DraftVersion)
		return nil
	}))

	singleSlug := "single-detach-version-check"
	singleName := "Single Detach Version Check"
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.CreateModelCatalogEntry(ctx, sqlc.CreateModelCatalogEntryParams{
			ID: ids.New(ids.ModelCatalogEntry), TenantID: f.tenantID, ProviderID: f.provA,
			BackendModel: singleSlug, BackendRouteRef: "", ModelSlug: singleSlug, DisplayName: singleSlug,
			Protocols: []string{"chat"}, Source: "manual", Enabled: true, CreatedBy: text(f.adminID),
			PriceSource: domain.PriceSourceManual,
		})
		return err
	}))
	singleGroup, err := rgSvc.Create(f.adminCtx, RouteGroupInput{
		Name:      &singleName,
		ModelSlug: &singleSlug,
		Members: &[]domain.RouteMember{
			{ProviderID: f.provA, BackendModel: singleSlug, Protocol: "chat", Priority: 0, Weight: 1, Enabled: &en},
		},
		Publish: true,
	})
	require.NoError(t, err)
	require.Equal(t, int64(2), singleGroup.DraftVersion)

	var detached []DetachedRouteGroup
	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var derr error
		detached, derr = detachFromRouteGroupsTx(
			f.adminCtx, q, f.clk, f.rec, f.tenantID, f.adminID, "catalog_entry_deleted",
			func(m domain.RouteMember) bool { return m.ProviderID == f.provA && m.BackendModel == singleSlug },
			nil,
		)
		return derr
	}))
	require.Len(t, detached, 1)
	require.Equal(t, routeDetachActionDisabled, detached[0].Action)

	require.NoError(t, f.st.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		got, err := q.GetModelRouteGroup(ctx, sqlc.GetModelRouteGroupParams{TenantID: f.tenantID, ID: singleGroup.ID})
		if err != nil {
			return err
		}
		require.Equal(t, domain.RouteGroupDisabled, got.Status)
		require.Equal(t, int64(4), got.DraftVersion, "rewrite + disable must increment draft_version by +2 (2 -> 4)")
		return nil
	}))
}
