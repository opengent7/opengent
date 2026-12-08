//go:build integration

package service

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type recordingSyncer struct {
	calls atomic.Int32
}

func (r *recordingSyncer) EnqueueCapabilitySync(_ context.Context, _ pgx.Tx, _, _ string) error {
	r.calls.Add(1)
	return nil
}

type providerPolicyFixture struct {
	tenantA   string
	tenantB   string
	projectA  string
	adminA    string
	memberA   string
	outsiderA string
	adminB    string
}

func seedProviderPolicyFixture(t *testing.T, db *store.Store) providerPolicyFixture {
	t.Helper()
	ctx := t.Context()
	f := providerPolicyFixture{
		tenantA:   ids.New(ids.Tenant),
		tenantB:   ids.New(ids.Tenant),
		projectA:  ids.New(ids.Project),
		adminA:    ids.New(ids.User),
		memberA:   ids.New(ids.User),
		outsiderA: ids.New(ids.User),
		adminB:    ids.New(ids.User),
	}

	err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		for _, u := range []struct {
			id, email, name string
		}{
			{f.adminA, "admin-a@example.com", "Admin A"},
			{f.memberA, "member-a@example.com", "Member A"},
			{f.outsiderA, "outsider-a@example.com", "Outsider A"},
			{f.adminB, "admin-b@example.com", "Admin B"},
		} {
			if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: u.id, Email: u.email, Name: u.name}); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
			VALUES ($1, 'Tenant A', 'tenant-a', 'pln_default', 'zh-CN', 'Asia/Shanghai'),
			       ($2, 'Tenant B', 'tenant-b', 'pln_default', 'zh-CN', 'Asia/Shanghai')`, f.tenantA, f.tenantB); err != nil {
			return err
		}
		for _, m := range []sqlc.CreateMembershipParams{
			{TenantID: f.tenantA, UserID: f.adminA, Role: "tenant_admin"},
			{TenantID: f.tenantA, UserID: f.memberA, Role: "member"},
			{TenantID: f.tenantA, UserID: f.outsiderA, Role: "member"},
			{TenantID: f.tenantB, UserID: f.adminB, Role: "tenant_admin"},
		} {
			if _, err := q.CreateMembership(ctx, m); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'Project A', 'project-a')`,
			f.projectA, f.tenantA); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_members (tenant_id, project_id, user_id, role) VALUES ($1, $2, $3, 'project_member')`,
			f.tenantA, f.projectA, f.memberA); err != nil {
			return err
		}
		// Seed active native gateway providers (anthropic + openai) + accounts + catalog entries + published route groups.
		anthProvID := ids.New(ids.ModelGatewayProvider)
		openaiProvID := ids.New(ids.ModelGatewayProvider)
		for _, gp := range []struct{ id, name, upstream string }{
			{anthProvID, "Native Anthropic", "anthropic"},
			{openaiProvID, "Native OpenAI", "openai"},
		} {
			if _, err := tx.Exec(ctx, `
				INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, provider_kind, name, upstream_provider, status)
				VALUES ($1, $2, 'opengent', 'native', $3, $4, 'active')`,
				gp.id, f.tenantA, gp.name, gp.upstream); err != nil {
				return err
			}
			secID := ids.New(ids.Secret)
			if _, err := tx.Exec(ctx, `
				INSERT INTO secrets (id, tenant_id, scope, name, type, value_enc, last4)
				VALUES ($1, $2, 'tenant', $3, 'api_key', '\x01'::bytea, '0000')`,
				secID, f.tenantA, "gw_"+gp.upstream); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO model_gateway_accounts (id, tenant_id, provider_id, secret_id, account_label, auth_kind, status)
				VALUES ($1, $2, $3, $4, $5, 'api_key', 'active')`,
				ids.New(ids.ModelGatewayAccount), f.tenantA, gp.id, secID, gp.name+" Acct"); err != nil {
				return err
			}
		}
		for _, entry := range []struct{ provID, proto, model string }{
			{anthProvID, domain.GatewayProtocolAnthropic, "claude-sonnet-4"},
			{anthProvID, domain.GatewayProtocolAnthropic, "claude-opus-5"},
			{openaiProvID, domain.GatewayProtocolResponses, "gpt-5"},
			{openaiProvID, domain.GatewayProtocolChat, "qwen3-coder"},
		} {
			entryID := ids.New(ids.ModelCatalogEntry)
			if _, err := tx.Exec(ctx, `
				INSERT INTO model_catalog_entries (id, tenant_id, provider_id, backend_model, model_slug, display_name, protocols, enabled)
				VALUES ($1, $2, $3, $4, $4, $4, ARRAY[$5]::text[], true)`,
				entryID, f.tenantA, entry.provID, entry.model, entry.proto); err != nil {
				return err
			}
			rgID := ids.New(ids.ModelRouteGroup)
			revID := ids.New(ids.ModelRouteRevision)
			membersJSON, err := json.Marshal([]domain.RouteMember{{
				ProviderID:   entry.provID,
				Protocol:     entry.proto,
				BackendModel: entry.model,
				Weight:       1,
			}})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO model_route_groups (id, tenant_id, name, model_slug, strategy, status, allowed_project_ids)
				VALUES ($1, $2, $3, $3, 'order', 'draft', '{}')`,
				rgID, f.tenantA, entry.model); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO model_route_revisions (id, tenant_id, route_group_id, revision_no, strategy_snapshot, members_snapshot, published_at)
				VALUES ($1, $2, $3, 1, '{"strategy":"order"}'::jsonb, $4, now())`,
				revID, f.tenantA, rgID, membersJSON); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				UPDATE model_route_groups SET status = 'published', published_revision_id = $1, published_at = now()
				 WHERE id = $2`, revID, rgID); err != nil {
				return err
			}
		}
		return nil
	})
	require.NoError(t, err)
	return f
}

func tenantUserCtx(ctx context.Context, tenantID, userID, role string) context.Context {
	ctx = auth.WithIdentity(ctx, auth.Identity{UserID: userID})
	return tenant.With(ctx, tenant.Scope{TenantID: tenantID, Role: role})
}

func TestProviderPolicyIntegrationCRUDAndRewriteConfigs(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	f := seedProviderPolicyFixture(t, db)
	ctx := t.Context()
	clk := clock.Real{}
	rec := audit.NewRecorder(clk)
	syncer := &recordingSyncer{}

	svc := NewProviderPolicyService(db, rec, true, "https://gw.opengent.example.com")
	svc.SetInstanceSyncer(syncer)
	catalogSvc := NewCatalogService(db, rec, clk)
	box, err := secret.New(nil)
	require.NoError(t, err)
	mpSvc := NewModelProviderService(db, rec, box).WithModelGateway(true)

	adminACtx := tenantUserCtx(ctx, f.tenantA, f.adminA, "tenant_admin")
	memberACtx := tenantUserCtx(ctx, f.tenantA, f.memberA, "member")
	outsiderACtx := tenantUserCtx(ctx, f.tenantA, f.outsiderA, "member")
	adminBCtx := tenantUserCtx(ctx, f.tenantB, f.adminB, "tenant_admin")

	// 1. Authoritative catalog returns all 10 T3 drivers.
	defs := svc.ListDefinitions(ctx)
	require.Len(t, defs, 10)

	// 2. Default tenant provider list: claudeAgent & codex enabled, opencode/pi/qwen-code disabled.
	list, err := svc.ListTenantProviders(adminACtx)
	require.NoError(t, err)
	byID := map[string]TenantProviderView{}
	for _, it := range list {
		key := it.Driver
		if it.ACPKey != "" {
			key += ":" + it.ACPKey
		}
		byID[key] = it
	}
	assert.True(t, byID[domain.ProviderDriverClaudeAgent].Enabled)
	assert.True(t, byID[domain.ProviderDriverClaudeAgent].ProviderAvailable)
	assert.True(t, byID[domain.ProviderDriverCodex].Enabled)
	assert.False(t, byID[domain.ProviderDriverOpenCode].Enabled)
	assert.False(t, byID[domain.ProviderDriverPi].Enabled)
	assert.False(t, byID[domain.ProviderDriverACPRegistry+":"+domain.QwenCodeKey].Enabled)

	// 3. Disable built-in codex and enable opencode (chat) + pi (anthropic, default=claude-opus-5) + qwen-code.
	fFalse, fTrue := false, true
	chatProto := domain.GatewayProtocolChat
	opusModel := "claude-opus-5"

	codexView, err := svc.UpdateTenantProvider(adminACtx, domain.ProviderDriverCodex, UpdateTenantProviderInput{
		Enabled: &fFalse,
	})
	require.NoError(t, err)
	assert.False(t, codexView.Enabled)
	assert.True(t, codexView.Configured)

	ocView, err := svc.UpdateTenantProvider(adminACtx, domain.ProviderDriverOpenCode, UpdateTenantProviderInput{
		Enabled:               &fTrue,
		RouteProtocolOverride: &chatProto,
	})
	require.NoError(t, err)
	assert.True(t, ocView.Enabled)
	assert.Equal(t, domain.GatewayProtocolChat, ocView.EffectiveProtocol)

	piView, err := svc.UpdateTenantProvider(adminACtx, domain.ProviderDriverPi, UpdateTenantProviderInput{
		Enabled:      &fTrue,
		DefaultModel: &opusModel,
	})
	require.NoError(t, err)
	assert.True(t, piView.Enabled)
	assert.Equal(t, domain.GatewayProtocolAnthropic, piView.EffectiveProtocol)
	assert.Equal(t, opusModel, piView.DefaultModel)

	qwenView, err := svc.UpdateTenantProvider(adminACtx, domain.ProviderDriverACPRegistry, UpdateTenantProviderInput{
		ACPKey:  domain.QwenCodeKey,
		Enabled: &fTrue,
	})
	require.NoError(t, err)
	assert.True(t, qwenView.Enabled)
	assert.GreaterOrEqual(t, syncer.calls.Load(), int32(4))

	// 4. Verify bidirectional sync with legacy /tenant-agents for qwen-code.
	legacyAgents, err := catalogSvc.ListTenantAgents(adminACtx)
	require.NoError(t, err)
	var qwenLegacyFound bool
	for _, a := range legacyAgents {
		if a.Agent.Key == domain.QwenCodeKey {
			qwenLegacyFound = true
			assert.True(t, a.Enabled, "qwen-code enabled in tenant_providers must sync to tenant_agents")
		}
	}
	require.True(t, qwenLegacyFound)

	// Disabling qwen-code via legacy UpdateTenantAgent must sync back to tenant_providers.
	_, err = catalogSvc.UpdateTenantAgent(adminACtx, domain.QwenCodeKey, TenantAgentUpdate{Enabled: &fFalse})
	require.NoError(t, err)
	afterLegacy, err := svc.ListTenantProviders(adminACtx)
	require.NoError(t, err)
	for _, it := range afterLegacy {
		if it.Driver == domain.ProviderDriverACPRegistry && it.ACPKey == domain.QwenCodeKey {
			assert.False(t, it.Enabled, "qwen-code disabled via UpdateTenantAgent must sync back to tenant_providers")
		}
	}
	// Re-enable qwen-code for GetMyProviderConfigs check.
	_, err = svc.UpdateTenantProvider(adminACtx, domain.ProviderDriverACPRegistry, UpdateTenantProviderInput{
		ACPKey:  domain.QwenCodeKey,
		Enabled: &fTrue,
	})
	require.NoError(t, err)

	// 5. GetMyProviderConfigs: project member receives declarative specs for claudeAgent, opencode, pi, qwen-code (NOT codex!).
	myCfg, err := svc.GetMyProviderConfigs(memberACtx, f.projectA)
	require.NoError(t, err)
	assert.True(t, myCfg.GatewayAvailable)
	require.NotNil(t, myCfg.Endpoints)
	assert.Equal(t, "https://gw.opengent.example.com/m/anthropic", myCfg.Endpoints.Anthropic)
	assert.False(t, myCfg.AllProvidersDisabled)
	assert.Contains(t, myCfg.DisabledDrivers, domain.ProviderDriverCodex)

	specsByInst := map[string]domain.ProviderRewriteSpec{}
	for _, sp := range myCfg.Items {
		specsByInst[sp.InstanceID] = sp
	}
	assert.Contains(t, specsByInst, domain.ProviderDriverClaudeAgent)
	assert.NotContains(t, specsByInst, domain.ProviderDriverCodex)
	assert.Contains(t, specsByInst, domain.ProviderDriverOpenCode)
	assert.Contains(t, specsByInst, domain.ProviderDriverPi)
	assert.Contains(t, specsByInst, domain.QwenCodeKey)
	assert.Equal(t, domain.GatewayProtocolChat, specsByInst[domain.ProviderDriverOpenCode].Protocol)
	assert.Equal(t, opusModel, specsByInst[domain.ProviderDriverPi].Models[0].Slug)
	assert.Equal(t, "opengent/"+opusModel, specsByInst[domain.ProviderDriverPi].Models[0].DisplaySlug)

	// Outsider (not project member) must get NOT_FOUND.
	_, err = svc.GetMyProviderConfigs(outsiderACtx, f.projectA)
	require.Error(t, err)
	var apiErr *errs.Error
	require.True(t, errors.As(err, &apiErr))
	assert.Equal(t, errs.CodeNotFound, apiErr.Code)

	// 6. Remote InstanceConfig & InstanceGatewayModels honor tenant_providers (no responses for disabled codex; includes opencode & pi).
	inst := sqlc.AgentInstance{ID: ids.New(ids.Instance), TenantID: f.tenantA, ProjectID: f.projectA}
	cfgReq, err := mpSvc.InstanceConfig(ctx, inst, lifecycle.ConfigOptions{Substitute: true, ModelGateway: true})
	require.NoError(t, err)
	assert.True(t, cfgReq.DriverPolicyEnforced)
	gotDrivers := map[string]adapter.DriverPolicy{}
	for _, dp := range cfgReq.DriverPolicies {
		gotDrivers[dp.Driver] = dp
	}
	assert.Contains(t, gotDrivers, domain.ProviderDriverClaudeAgent)
	assert.NotContains(t, gotDrivers, domain.ProviderDriverCodex)
	assert.Equal(t, domain.GatewayProtocolChat, gotDrivers[domain.ProviderDriverOpenCode].Protocol)
	assert.Equal(t, opusModel, gotDrivers[domain.ProviderDriverPi].DefaultModel)
	for _, mp := range cfgReq.ModelProviders {
		assert.NotEqual(t, adapter.GatewayResponses, mp.Gateway, "disabled codex protocol responses must be omitted")
	}

	modelsReq, ok, err := mpSvc.InstanceGatewayModels(ctx, inst, lifecycle.ConfigOptions{Substitute: true, ModelGateway: true})
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, modelsReq.DriverPolicyEnforced)
	gotModelDrivers := map[string]adapter.DriverPolicy{}
	for _, dp := range modelsReq.DriverPolicies {
		gotModelDrivers[dp.Driver] = dp
	}
	assert.Contains(t, gotModelDrivers, domain.ProviderDriverClaudeAgent)
	assert.NotContains(t, gotModelDrivers, domain.ProviderDriverCodex)
	assert.Equal(t, domain.GatewayProtocolChat, gotModelDrivers[domain.ProviderDriverOpenCode].Protocol)
	assert.Equal(t, opusModel, gotModelDrivers[domain.ProviderDriverPi].DefaultModel)
	for _, mp := range modelsReq.ModelProviders {
		assert.NotEqual(t, adapter.GatewayResponses, mp.Gateway)
	}

	// 7. Tenant B isolation (RLS): Tenant B still sees default enabled codex and disabled opencode/pi.
	listB, err := svc.ListTenantProviders(adminBCtx)
	require.NoError(t, err)
	for _, it := range listB {
		switch it.Driver {
		case domain.ProviderDriverCodex:
			assert.True(t, it.Enabled, "Tenant A disabling codex must not affect Tenant B")
			assert.False(t, it.Configured)
		case domain.ProviderDriverOpenCode, domain.ProviderDriverPi:
			assert.False(t, it.Enabled, "Tenant A enabling opencode/pi must not leak to Tenant B")
			assert.False(t, it.Configured)
		}
	}

	// 8. Disabling ALL providers in Tenant A produces all_providers_disabled=true and empty InstanceConfig (clean terminal/IDE fallback).
	for _, req := range []struct {
		driver, acpKey string
	}{
		{domain.ProviderDriverClaudeAgent, ""},
		{domain.ProviderDriverOpenCode, ""},
		{domain.ProviderDriverPi, ""},
		{domain.ProviderDriverACPRegistry, domain.QwenCodeKey},
	} {
		_, err = svc.UpdateTenantProvider(adminACtx, req.driver, UpdateTenantProviderInput{
			ACPKey: req.acpKey, Enabled: &fFalse,
		})
		require.NoError(t, err)
	}
	emptyMyCfg, err := svc.GetMyProviderConfigs(memberACtx, f.projectA)
	require.NoError(t, err)
	assert.True(t, emptyMyCfg.AllProvidersDisabled)
	assert.Empty(t, emptyMyCfg.Items)

	emptyInstCfg, err := mpSvc.InstanceConfig(ctx, inst, lifecycle.ConfigOptions{Substitute: true, ModelGateway: true})
	require.NoError(t, err)
	assert.True(t, emptyInstCfg.DriverPolicyEnforced)
	assert.Empty(t, emptyInstCfg.DriverPolicies)
	assert.Empty(t, emptyInstCfg.ModelProviders)
}

func TestProviderPolicyDirectModeProtocolResolutionIntegration(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	f := seedProviderPolicyFixture(t, db)
	ctx := t.Context()
	clk := clock.Real{}
	rec := audit.NewRecorder(clk)

	// Switch Tenant A to non-gateway (direct/substitute) mode with ONLY an openai model_provider.
	err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE tenants SET security_policy = '{"instance_model_gateway":false}'::jsonb WHERE id = $1`, f.tenantA); err != nil {
			return err
		}
		secID := ids.New(ids.Secret)
		if _, err := tx.Exec(ctx, `
			INSERT INTO secrets (id, tenant_id, scope, name, type, value_enc, last4)
			VALUES ($1, $2, 'tenant', 'openai_direct_key', 'api_key', '\x01'::bytea, '1234')`,
			secID, f.tenantA); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO model_providers (id, tenant_id, name, type, base_url, api_key_enc, api_key_last4, secret_id, credential_mode, models, allowed_project_ids)
			VALUES ($1, $2, 'OpenAI Direct', 'openai', 'https://api.openai.com/v1', '\x01'::bytea, '1234', $3, 'substitute', '[{"slug":"gpt-5","name":"GPT-5"}]'::jsonb, '{}')`,
			ids.New(ids.ModelProvider), f.tenantA, secID)
		return err
	})
	require.NoError(t, err)

	svc := NewProviderPolicyService(db, rec, false, "")
	box, err := secret.New(nil)
	require.NoError(t, err)
	mpSvc := NewModelProviderService(db, rec, box).WithModelGateway(false)
	adminACtx := tenantUserCtx(ctx, f.tenantA, f.adminA, "tenant_admin")

	// Enable OpenCode without protocol override (default is anthropic, but only openai/chat+responses exists) and disable claudeAgent + codex.
	fTrue, fFalse := true, false
	_, err = svc.UpdateTenantProvider(adminACtx, domain.ProviderDriverClaudeAgent, UpdateTenantProviderInput{Enabled: &fFalse})
	require.NoError(t, err)
	_, err = svc.UpdateTenantProvider(adminACtx, domain.ProviderDriverCodex, UpdateTenantProviderInput{Enabled: &fFalse})
	require.NoError(t, err)
	_, err = svc.UpdateTenantProvider(adminACtx, domain.ProviderDriverOpenCode, UpdateTenantProviderInput{Enabled: &fTrue})
	require.NoError(t, err)

	inst := sqlc.AgentInstance{ID: ids.New(ids.Instance), TenantID: f.tenantA, ProjectID: f.projectA}
	cfgReq, err := mpSvc.InstanceConfig(ctx, inst, lifecycle.ConfigOptions{Substitute: true, ModelGateway: false})
	require.NoError(t, err)
	assert.False(t, cfgReq.ModelGatewayOnly)
	assert.True(t, cfgReq.DriverPolicyEnforced)
	require.Len(t, cfgReq.DriverPolicies, 1)
	assert.Equal(t, domain.ProviderDriverOpenCode, cfgReq.DriverPolicies[0].Driver)
	assert.Equal(t, domain.GatewayProtocolChat, cfgReq.DriverPolicies[0].Protocol, "must resolve to chat when only openai provider exists")
	require.Len(t, cfgReq.ModelProviders, 1)
	assert.Equal(t, "openai", cfgReq.ModelProviders[0].Type)

	// Now disable opencode too -> all providers disabled -> zero ModelProviders delivered even in non-gateway mode!
	_, err = svc.UpdateTenantProvider(adminACtx, domain.ProviderDriverOpenCode, UpdateTenantProviderInput{Enabled: &fFalse})
	require.NoError(t, err)
	emptyCfg, err := mpSvc.InstanceConfig(ctx, inst, lifecycle.ConfigOptions{Substitute: true, ModelGateway: false})
	require.NoError(t, err)
	assert.True(t, emptyCfg.DriverPolicyEnforced)
	assert.Empty(t, emptyCfg.DriverPolicies)
	assert.Empty(t, emptyCfg.ModelProviders)
}
