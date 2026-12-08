//go:build integration

package service

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestProviderD129AndRequestsIntegration(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	f := seedProviderPolicyFixture(t, db)
	ctx := t.Context()

	clk := clock.Real{}
	rec := audit.NewRecorder(clk)
	syncer := &recordingSyncer{}
	notifier := notify.New(nil, i18n.MustNew(), "https://console.example.com")

	svc := NewProviderPolicyService(db, rec, true, "https://gateway.example.com")
	svc.SetInstanceSyncer(syncer)
	svc.SetNotifier(notifier)
	svc.SetClock(clk)

	tenantSvc := NewTenantService(db, rec, nil, nil)
	box, err := secret.New(nil)
	require.NoError(t, err)
	mpSvc := NewModelProviderService(db, rec, box).WithModelGateway(true)

	superAdminID := ids.New(ids.User)
	require.NoError(t, db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		_, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: superAdminID, Email: "super@example.com", Name: "Super Admin", IsSuperAdmin: true})
		return err
	}))

	superCtx := auth.WithIdentity(ctx, auth.Identity{UserID: superAdminID, IsSuperAdmin: true})
	adminACtx := tenantUserCtx(ctx, f.tenantA, f.adminA, "tenant_admin")
	memberACtx := tenantUserCtx(ctx, f.tenantA, f.memberA, "member")
	outsiderACtx := tenantUserCtx(ctx, f.tenantA, f.outsiderA, "member")
	adminBCtx := tenantUserCtx(ctx, f.tenantB, f.adminB, "tenant_admin")

	// 1. Default platform D-129 policy is off; non-super-admin is forbidden.
	_, err = svc.GetPlatformProviderPolicy(adminACtx)
	var appErr *errs.Error
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, errs.CodePermissionDenied, appErr.Code)

	platPol, err := svc.GetPlatformProviderPolicy(superCtx)
	require.NoError(t, err)
	assert.False(t, platPol.AllowPersonalProviderLogin)
	assert.Empty(t, platPol.AllowedPersonalLoginDrivers)

	// 2. Tenant cannot turn on personal login while platform master gate is off.
	bTrue, bFalse := true, false
	_, err = tenantSvc.SetSecurityPolicy(adminACtx, domain.DefaultSecurityPolicy(), SecurityPolicyOptions{
		AllowPersonalProviderLogin: &bTrue,
	})
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, errs.CodeInvalidState, appErr.Code)

	// Member cannot request personal_login when platform gate is off.
	_, err = svc.CreateProviderRequest(memberACtx, CreateProviderRequestInput{
		ProjectID:     f.projectA,
		Driver:        domain.ProviderDriverAntigravity,
		RequestedMode: domain.ProviderRequestModePersonalLogin,
		Reason:        "Need Antigravity",
	})
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, errs.CodeInvalidState, appErr.Code)

	// 3. Super-admin cannot put acpRegistry in platform allowlist.
	badList := []string{domain.ProviderDriverACPRegistry}
	_, err = svc.UpdatePlatformProviderPolicy(superCtx, UpdatePlatformProviderPolicyInput{
		AllowPersonalProviderLogin:  &bTrue,
		AllowedPersonalLoginDrivers: &badList,
	})
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, errs.CodeInvalidArgument, appErr.Code)

	// Super-admin enables platform D-129 master gate for antigravity + claudeAgent.
	allowList := []string{domain.ProviderDriverAntigravity, domain.ProviderDriverClaudeAgent}
	platPol, err = svc.UpdatePlatformProviderPolicy(superCtx, UpdatePlatformProviderPolicyInput{
		AllowPersonalProviderLogin:  &bTrue,
		AllowedPersonalLoginDrivers: &allowList,
	})
	require.NoError(t, err)
	assert.True(t, platPol.AllowPersonalProviderLogin)
	assert.Equal(t, []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverAntigravity}, platPol.AllowedPersonalLoginDrivers)

	// Verify platform audit recorded (audit_logs has FORCE RLS -> read via platform scope).
	var auditCount int
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE action = 'updatePlatformProviderPolicy'`).Scan(&auditCount)
	}))
	assert.Equal(t, 1, auditCount)

	// Tenant cannot enable a driver outside the platform allowlist (codex).
	notAllowed := []string{domain.ProviderDriverCodex}
	_, err = tenantSvc.SetSecurityPolicy(adminACtx, domain.DefaultSecurityPolicy(), SecurityPolicyOptions{
		AllowPersonalProviderLogin: &bTrue,
		PersonalLoginDrivers:       &notAllowed,
	})
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, errs.CodeInvalidState, appErr.Code)

	// 4. Member requests personal_login for antigravity; outsider cannot request for Project A.
	_, err = svc.CreateProviderRequest(outsiderACtx, CreateProviderRequestInput{
		ProjectID:     f.projectA,
		Driver:        domain.ProviderDriverAntigravity,
		RequestedMode: domain.ProviderRequestModePersonalLogin,
		Reason:        "Outsider attempt",
	})
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, errs.CodeNotFound, appErr.Code)

	reqAgy, err := svc.CreateProviderRequest(memberACtx, CreateProviderRequestInput{
		ProjectID:     f.projectA,
		Driver:        domain.ProviderDriverAntigravity,
		RequestedMode: domain.ProviderRequestModePersonalLogin,
		Reason:        "Need Antigravity CLI for project review",
	})
	require.NoError(t, err)
	assert.Equal(t, domain.ProviderRequestStatusPending, reqAgy.Status)
	assert.Equal(t, domain.ProviderDriverAntigravity, reqAgy.Driver)
	assert.Equal(t, domain.ProviderPersonalLoginEgressDomains(domain.ProviderDriverAntigravity), reqAgy.EgressPresetDomains)

	// Duplicate pending request for same (tenant, driver, acp_key, mode) returns CONFLICT.
	_, err = svc.CreateProviderRequest(memberACtx, CreateProviderRequestInput{
		ProjectID:     f.projectA,
		Driver:        domain.ProviderDriverAntigravity,
		RequestedMode: domain.ProviderRequestModePersonalLogin,
		Reason:        "Duplicate",
	})
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, errs.CodeConflict, appErr.Code)

	// Cross-tenant RLS isolation: Tenant B sees 0 requests and gets NOT_FOUND on approve/reject.
	pageB, err := svc.ListProviderRequests(adminBCtx, ProviderRequestListInput{IncludeTotal: true})
	require.NoError(t, err)
	assert.Empty(t, pageB.Items)
	require.NotNil(t, pageB.Total)
	assert.Equal(t, int64(0), *pageB.Total)

	_, err = svc.ApproveProviderRequest(adminBCtx, reqAgy.ID, ApproveProviderRequestInput{})
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, errs.CodeNotFound, appErr.Code)

	_, err = svc.RejectProviderRequest(adminBCtx, reqAgy.ID, "nope")
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, errs.CodeNotFound, appErr.Code)

	// Member listing sees their own request; admin listing sees all.
	memberPage, err := svc.ListProviderRequests(memberACtx, ProviderRequestListInput{Status: domain.ProviderRequestStatusPending})
	require.NoError(t, err)
	require.Len(t, memberPage.Items, 1)
	assert.Equal(t, reqAgy.ID, memberPage.Items[0].ID)

	// Pre-create one of Antigravity's preset domains so approval skips duplicates cleanly.
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
		_, err := q.CreateEgressRule(ctx, sqlc.CreateEgressRuleParams{
			ID: ids.New(ids.EgressRule), TenantID: f.tenantA, Domain: "oauth2.googleapis.com",
			Ports: []int32{443}, Action: "allow", Description: "pre-existing", Source: "manual", CreatedBy: f.adminA,
		})
		return err
	}))

	// 5. Tenant admin approves antigravity personal_login request atomically!
	syncBefore := syncer.calls.Load()
	approved, err := svc.ApproveProviderRequest(adminACtx, reqAgy.ID, ApproveProviderRequestInput{
		ApplyEgressPreset: &bTrue,
		EgressToTenant:    &bTrue,
	})
	require.NoError(t, err)
	assert.Equal(t, domain.ProviderRequestStatusApproved, approved.Status)
	assert.Equal(t, f.adminA, approved.DecidedBy)
	require.NotNil(t, approved.DecidedAt)
	// 4 preset domains minus 1 already-covered domain = 3 newly created provider_preset rules!
	assert.Len(t, approved.AppliedEgressRuleIDs, 3)
	assert.Greater(t, syncer.calls.Load(), syncBefore)

	// Verify created egress rules have source = 'provider_preset'.
	var presetRuleDomains []string
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
		rows, err := q.ListEgressRules(ctx, sqlc.ListEgressRulesParams{TenantID: f.tenantA, IncludeProjects: true})
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.Source == "provider_preset" {
				presetRuleDomains = append(presetRuleDomains, r.Domain)
			}
		}
		return nil
	}))
	assert.ElementsMatch(t, []string{
		"accounts.google.com",
		"generativelanguage.googleapis.com",
		"cloudcode-pa.googleapis.com",
	}, presetRuleDomains)

	// Re-approving an already decided request returns INVALID_STATE.
	_, err = svc.ApproveProviderRequest(adminACtx, reqAgy.ID, ApproveProviderRequestInput{})
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, errs.CodeInvalidState, appErr.Code)

	// Verify requester received in-app notification for approval.
	var notifCount int
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT count(*) FROM notifications WHERE tenant_id = $1 AND user_id = $2 AND type = 'provider.request.decided'`,
			f.tenantA, f.memberA).Scan(&notifCount)
	}))
	assert.Equal(t, 1, notifCount)

	// Verify ListTenantProvidersView reflects antigravity enabled & personal_login_allowed=true!
	listView, err := svc.ListTenantProvidersView(adminACtx)
	require.NoError(t, err)
	assert.True(t, listView.PlatformPersonalLoginEnabled)
	assert.Equal(t, []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverAntigravity}, listView.PlatformAllowedPersonalLoginDrivers)
	var agyView *TenantProviderView
	for i := range listView.Items {
		if listView.Items[i].Driver == domain.ProviderDriverAntigravity {
			agyView = &listView.Items[i]
		}
	}
	require.NotNil(t, agyView)
	assert.True(t, agyView.Enabled)
	assert.True(t, agyView.PersonalLoginAllowed)

	// Verify GetMyProviderConfigs returns personal_login_allowed_drivers & platform_personal_login_drivers.
	myCfg, err := svc.GetMyProviderConfigs(memberACtx, f.projectA)
	require.NoError(t, err)
	assert.True(t, myCfg.AllowMemberProviderRequests)
	assert.Equal(t, []string{domain.ProviderDriverAntigravity}, myCfg.PersonalLoginAllowedDrivers)
	assert.Equal(t, []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverAntigravity}, myCfg.PlatformPersonalLoginDrivers)
	assert.False(t, slices.Contains(myCfg.DisabledDrivers, domain.ProviderDriverAntigravity))

	// Verify InstanceConfig and InstanceGatewayModels deliver PersonalLoginDrivers=["antigravity"].
	inst := sqlc.AgentInstance{ID: ids.New(ids.Instance), TenantID: f.tenantA, ProjectID: f.projectA}
	cfgReq, err := mpSvc.InstanceConfig(ctx, inst, lifecycle.ConfigOptions{Substitute: true, ModelGateway: true})
	require.NoError(t, err)
	assert.Equal(t, []string{domain.ProviderDriverAntigravity}, cfgReq.PersonalLoginDrivers)

	gwModels, ok, err := mpSvc.InstanceGatewayModels(ctx, inst, lifecycle.ConfigOptions{Substitute: true, ModelGateway: true})
	require.NoError(t, err)
	assert.True(t, ok)
	assert.True(t, gwModels.PersonalLoginPolicySet)
	assert.Equal(t, []string{domain.ProviderDriverAntigravity}, gwModels.PersonalLoginDrivers)

	// 6. Verify M4: disabling antigravity in tenant_providers immediately removes it from GetMyProviderConfigs.PersonalLoginAllowedDrivers.
	_, err = svc.UpdateTenantProvider(adminACtx, domain.ProviderDriverAntigravity, UpdateTenantProviderInput{Enabled: &bFalse})
	require.NoError(t, err)
	myCfgDisabledAgy, err := svc.GetMyProviderConfigs(memberACtx, f.projectA)
	require.NoError(t, err)
	assert.Empty(t, myCfgDisabledAgy.PersonalLoginAllowedDrivers, "disabled provider must not appear in PersonalLoginAllowedDrivers (M4)")
	// Re-enable antigravity so floor-override check below tests platform switch independently.
	_, err = svc.UpdateTenantProvider(adminACtx, domain.ProviderDriverAntigravity, UpdateTenantProviderInput{Enabled: &bTrue})
	require.NoError(t, err)

	// 7. Verify H1: turning off tenant personal login clears stored drivers so later approving a different
	// driver (claudeAgent) does NOT resurrect antigravity!
	_, err = tenantSvc.SetSecurityPolicy(adminACtx, domain.DefaultSecurityPolicy(), SecurityPolicyOptions{
		AllowPersonalProviderLogin: &bFalse,
	})
	require.NoError(t, err)
	reqClaudePL, err := svc.CreateProviderRequest(memberACtx, CreateProviderRequestInput{
		ProjectID:     f.projectA,
		Driver:        domain.ProviderDriverClaudeAgent,
		RequestedMode: domain.ProviderRequestModePersonalLogin,
		Reason:        "Need Claude personal login without resurrecting antigravity",
	})
	require.NoError(t, err)
	_, err = svc.ApproveProviderRequest(adminACtx, reqClaudePL.ID, ApproveProviderRequestInput{ApplyEgressPreset: &bFalse})
	require.NoError(t, err)
	myCfgAfterH1, err := svc.GetMyProviderConfigs(memberACtx, f.projectA)
	require.NoError(t, err)
	assert.Equal(t, []string{domain.ProviderDriverClaudeAgent}, myCfgAfterH1.PersonalLoginAllowedDrivers, "H1: approving claudeAgent must not resurrect historical antigravity")

	// 8. Floor-override + B1 fan-out: when super-admin turns OFF platform master gate, active tenants immediately
	// get capability sync enqueued (syncer.calls increments) and effective PersonalLoginDrivers drops to empty!
	syncBeforePlatOff := syncer.calls.Load()
	_, err = svc.UpdatePlatformProviderPolicy(superCtx, UpdatePlatformProviderPolicyInput{
		AllowPersonalProviderLogin: &bFalse,
	})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, syncer.calls.Load(), syncBeforePlatOff+2, "B1: platform tighten must enqueue sync for all active tenants (Tenant A + Tenant B)")

	cfgAfterOff, err := mpSvc.InstanceConfig(ctx, inst, lifecycle.ConfigOptions{Substitute: true, ModelGateway: true})
	require.NoError(t, err)
	assert.Empty(t, cfgAfterOff.PersonalLoginDrivers)

	myCfgAfterOff, err := svc.GetMyProviderConfigs(memberACtx, f.projectA)
	require.NoError(t, err)
	assert.Empty(t, myCfgAfterOff.PersonalLoginAllowedDrivers)
	assert.Empty(t, myCfgAfterOff.PlatformPersonalLoginDrivers)

	// Unrelated security policy edit (allow_member_provider_requests=false) succeeds even while platform gate is off!
	_, err = tenantSvc.SetSecurityPolicy(adminACtx, domain.DefaultSecurityPolicy(), SecurityPolicyOptions{
		AllowMemberProviderRequests: &bFalse,
	})
	require.NoError(t, err)

	// With allow_member_provider_requests=false, member requests are forbidden.
	_, err = svc.CreateProviderRequest(memberACtx, CreateProviderRequestInput{
		ProjectID:     f.projectA,
		Driver:        domain.ProviderDriverOpenCode,
		RequestedMode: domain.ProviderRequestModeGateway,
		Reason:        "Need OpenCode",
	})
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, errs.CodePermissionDenied, appErr.Code)

	// 7. Re-enable member requests, test gateway request reject -> re-request -> approve!
	_, err = tenantSvc.SetSecurityPolicy(adminACtx, domain.DefaultSecurityPolicy(), SecurityPolicyOptions{
		AllowMemberProviderRequests: &bTrue,
	})
	require.NoError(t, err)

	reqOC, err := svc.CreateProviderRequest(memberACtx, CreateProviderRequestInput{
		ProjectID:     f.projectA,
		Driver:        domain.ProviderDriverOpenCode,
		RequestedMode: domain.ProviderRequestModeGateway,
		Reason:        "Need OpenCode gateway",
	})
	require.NoError(t, err)

	// Empty reject reason must fail.
	_, err = svc.RejectProviderRequest(adminACtx, reqOC.ID, "   ")
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, errs.CodeInvalidArgument, appErr.Code)

	rejected, err := svc.RejectProviderRequest(adminACtx, reqOC.ID, "Wait for security review")
	require.NoError(t, err)
	assert.Equal(t, domain.ProviderRequestStatusRejected, rejected.Status)
	assert.Equal(t, "Wait for security review", rejected.DecisionReason)

	// Re-requesting after rejection is allowed (partial unique index only applies to pending).
	reqOC2, err := svc.CreateProviderRequest(memberACtx, CreateProviderRequestInput{
		ProjectID:     f.projectA,
		Driver:        domain.ProviderDriverOpenCode,
		RequestedMode: domain.ProviderRequestModeGateway,
		Reason:        "Security review passed",
	})
	require.NoError(t, err)
	assert.NotEqual(t, reqOC.ID, reqOC2.ID)

	approvedOC, err := svc.ApproveProviderRequest(adminACtx, reqOC2.ID, ApproveProviderRequestInput{})
	require.NoError(t, err)
	assert.Equal(t, domain.ProviderRequestStatusApproved, approvedOC.Status)
	assert.Empty(t, approvedOC.AppliedEgressRuleIDs)

	// OpenCode is now enabled in tenant_providers!
	listAfterOC, err := svc.ListTenantProviders(adminACtx)
	require.NoError(t, err)
	var ocEnabled bool
	for _, item := range listAfterOC {
		if item.Driver == domain.ProviderDriverOpenCode {
			ocEnabled = item.Enabled
		}
	}
	assert.True(t, ocEnabled)

	// Verify audit logs cover create/approve/reject.
	for _, action := range []string{"createProviderRequest", "approveProviderRequest", "rejectProviderRequest"} {
		var n int
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = $2`, f.tenantA, action).Scan(&n)
		}))
		assert.GreaterOrEqual(t, n, 1, "missing audit action %s", action)
	}
}
