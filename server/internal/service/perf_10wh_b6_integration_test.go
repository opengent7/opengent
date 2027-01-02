//go:build integration

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/capability/skillscan"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func openB6IntegrationStore(t *testing.T) *store.Store {
	t.Helper()
	dbURL := sharedPGPool.FreshMigratedDB(t)
	st, err := store.Open(context.Background(), dbURL, 8, "")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

type nonPooledStoreNoPool struct {
	inner *store.Store
}

func (w nonPooledStoreNoPool) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return w.inner.WithTx(ctx, fn)
}

func (w nonPooledStoreNoPool) WithScope(ctx context.Context, sc store.Scope, fn func(*sqlc.Queries) error) error {
	return w.inner.WithScope(ctx, sc, fn)
}

func (w nonPooledStoreNoPool) WithScopeTx(ctx context.Context, sc store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return w.inner.WithScopeTx(ctx, sc, fn)
}

func (w nonPooledStoreNoPool) Queries() *sqlc.Queries {
	return w.inner.Queries()
}

func Test10WHB6_InstanceAccessPooledParity(t *testing.T) {
	st := openB6IntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	planID := ids.New(ids.Plan)
	tenantID := ids.New(ids.Tenant)
	projectID := ids.New(ids.Project)
	ownerID := ids.New(ids.User)
	shareUserID := ids.New(ids.User)
	adminUserID := ids.New(ids.User)
	superUserID := ids.New(ids.User)
	demotedUserID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	instID := ids.New(ids.Instance)
	ownerFam := ids.New(ids.Session)
	shareFam := ids.New(ids.Session)
	adminFam := ids.New(ids.Session)
	superFam := ids.New(ids.Session)
	demotedFam := ids.New(ids.Session)
	rawToken := APITokenPrefix + "b6paritytoken0123456789abcdef"
	tokenID := ids.New(ids.APIToken)
	shareGrantID := ids.New(ids.BreakGlassGrant)
	bgAdminGrantID := ids.New(ids.BreakGlassGrant)
	bgSuperGrantID := ids.New(ids.BreakGlassGrant)
	bgDemotedGrantID := ids.New(ids.BreakGlassGrant)

	if err := st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		stmts := []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Plan')`, []any{planID, "p-" + planID[4:10]}},
			{`INSERT INTO tenants (id, slug, name, plan_id, security_policy) VALUES ($1, $2, 'T', $3, '{"allow_mcp_endpoint":true}')`, []any{tenantID, "t-" + tenantID[4:10], planID}},
			{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'Owner')`, []any{ownerID, "o-" + ownerID[4:10] + "@example.com"}},
			{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'Share')`, []any{shareUserID, "s-" + shareUserID[4:10] + "@example.com"}},
			{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'Admin')`, []any{adminUserID, "a-" + adminUserID[4:10] + "@example.com"}},
			{`INSERT INTO users (id, email, name, is_super_admin) VALUES ($1, $2, 'Super', true)`, []any{superUserID, "sa-" + superUserID[4:10] + "@example.com"}},
			{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'Demoted')`, []any{demotedUserID, "d-" + demotedUserID[4:10] + "@example.com"}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, []any{tenantID, ownerID}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, []any{tenantID, shareUserID}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'tenant_admin', 'active')`, []any{tenantID, adminUserID}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, []any{tenantID, demotedUserID}},
			{`INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'P')`, []any{projectID, tenantID, "pr-" + projectID[4:10]}},
			{`INSERT INTO project_members (tenant_id, project_id, user_id, role) VALUES ($1, $2, $3, 'project_member')`, []any{tenantID, projectID, ownerID}},
			{`INSERT INTO project_members (tenant_id, project_id, user_id, role) VALUES ($1, $2, $3, 'project_member')`, []any{tenantID, projectID, shareUserID}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, min_client_version) VALUES ($1, 'v1.0.0', 'ghcr.io/opengent/rt@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', '1.0.0', 'published', '1.2.0')`, []any{rtID}},
			{`INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, runtime_run_op_id, policy_generation, runtime_version_mutation_seq) VALUES ($1, $2, $3, $4, 'inst-1', 'running', 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $5, 'ghcr.io/opengent/rt:v1', 'standard', 'op_run_1', 1, 1)`, []any{instID, tenantID, projectID, ownerID, rtID}},
			{`INSERT INTO auth_sessions (id, family_id, user_id, refresh_token_hash, expires_at) VALUES ($1, $1, $2, $3, $4)`, []any{ownerFam, ownerID, auth.HashToken("o"), now.Add(time.Hour)}},
			{`INSERT INTO auth_sessions (id, family_id, user_id, refresh_token_hash, expires_at) VALUES ($1, $1, $2, $3, $4)`, []any{shareFam, shareUserID, auth.HashToken("s"), now.Add(time.Hour)}},
			{`INSERT INTO auth_sessions (id, family_id, user_id, refresh_token_hash, expires_at) VALUES ($1, $1, $2, $3, $4)`, []any{adminFam, adminUserID, auth.HashToken("a"), now.Add(time.Hour)}},
			{`INSERT INTO auth_sessions (id, family_id, user_id, refresh_token_hash, expires_at) VALUES ($1, $1, $2, $3, $4)`, []any{superFam, superUserID, auth.HashToken("sa"), now.Add(time.Hour)}},
			{`INSERT INTO auth_sessions (id, family_id, user_id, refresh_token_hash, expires_at) VALUES ($1, $1, $2, $3, $4)`, []any{demotedFam, demotedUserID, auth.HashToken("d"), now.Add(time.Hour)}},
			{`INSERT INTO api_tokens (id, user_id, name, token_hash, prefix, last4, scopes, expires_at) VALUES ($1, $2, 'tok', $3, 'og_tok', 'cdef', ARRAY['read','write'], $4)`, []any{tokenID, ownerID, auth.HashToken(rawToken), now.Add(time.Hour)}},
			{`INSERT INTO break_glass_grants (id, tenant_id, project_id, instance_id, owner_id, requester_id, reason, status, duration_minutes, expires_at, kind, approval_mode, include_filesystem) VALUES ($1, $2, $3, $4, $5, $6, 'pairing session verification', 'active', 60, $7, 'share', 'owner_approval', false)`, []any{shareGrantID, tenantID, projectID, instID, ownerID, shareUserID, now.Add(time.Hour)}},
			{`INSERT INTO break_glass_grants (id, tenant_id, project_id, instance_id, owner_id, requester_id, reason, status, duration_minutes, expires_at, kind, approval_mode, include_filesystem) VALUES ($1, $2, $3, $4, $5, $6, 'admin incident investigation', 'active', 60, $7, 'break_glass', 'notify', true)`, []any{bgAdminGrantID, tenantID, projectID, instID, ownerID, adminUserID, now.Add(time.Hour)}},
			{`INSERT INTO break_glass_grants (id, tenant_id, project_id, instance_id, owner_id, requester_id, reason, status, duration_minutes, expires_at, kind, approval_mode, include_filesystem) VALUES ($1, $2, $3, $4, $5, $6, 'super admin incident support', 'active', 60, $7, 'break_glass', 'notify', false)`, []any{bgSuperGrantID, tenantID, projectID, instID, ownerID, superUserID, now.Add(time.Hour)}},
			{`INSERT INTO break_glass_grants (id, tenant_id, project_id, instance_id, owner_id, requester_id, reason, status, duration_minutes, expires_at, kind, approval_mode, include_filesystem) VALUES ($1, $2, $3, $4, $5, $6, 'demoted member grant check', 'active', 60, $7, 'break_glass', 'notify', false)`, []any{bgDemotedGrantID, tenantID, projectID, instID, ownerID, demotedUserID, now.Add(time.Hour)}},
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	pooledSvc := NewInstanceAccessService(st, nil, fixedClock(now), nil)
	fallbackSvc := NewInstanceAccessService(nonPooledStoreNoPool{inner: st}, nil, fixedClock(now), nil)

	compareRoute := func(t *testing.T, name string, got, want InstanceRoute, gotErr, wantErr error) {
		t.Helper()
		if (gotErr != nil) != (wantErr != nil) {
			t.Fatalf("%s: err mismatch: pooled=%v fallback=%v", name, gotErr, wantErr)
		}
		if gotErr != nil {
			if errs.From(gotErr).Code != errs.From(wantErr).Code {
				t.Fatalf("%s: err code mismatch: pooled=%v (%s) fallback=%v (%s)", name, gotErr, errs.From(gotErr).Code, wantErr, errs.From(wantErr).Code)
			}
			return
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: route mismatch:\npooled:   %+v\nfallback: %+v", name, got, want)
		}
	}

	r1, e1 := pooledSvc.AuthorizeSession(ctx, ownerID, ownerFam, instID, false)
	r2, e2 := fallbackSvc.AuthorizeSession(ctx, ownerID, ownerFam, instID, false)
	compareRoute(t, "owner session", r1, r2, e1, e2)

	r1, e1 = pooledSvc.AuthorizeSession(ctx, shareUserID, shareFam, instID, false)
	r2, e2 = fallbackSvc.AuthorizeSession(ctx, shareUserID, shareFam, instID, false)
	compareRoute(t, "share session", r1, r2, e1, e2)

	r1, e1 = pooledSvc.AuthorizeSession(ctx, adminUserID, adminFam, instID, false)
	r2, e2 = fallbackSvc.AuthorizeSession(ctx, adminUserID, adminFam, instID, false)
	compareRoute(t, "break_glass admin", r1, r2, e1, e2)

	r1, e1 = pooledSvc.AuthorizeSession(ctx, superUserID, superFam, instID, false)
	r2, e2 = fallbackSvc.AuthorizeSession(ctx, superUserID, superFam, instID, false)
	compareRoute(t, "break_glass super admin", r1, r2, e1, e2)

	r1, e1 = pooledSvc.AuthorizeSession(ctx, demotedUserID, demotedFam, instID, false)
	r2, e2 = fallbackSvc.AuthorizeSession(ctx, demotedUserID, demotedFam, instID, false)
	compareRoute(t, "demoted break_glass rejected", r1, r2, e1, e2)
	if e1 == nil || errs.From(e1).Code != errs.CodeNotFound {
		t.Fatalf("expected NotFound for demoted member, got %v", e1)
	}

	mcpCtx := withMCPRequestContext(t, "/mcp", 0)
	r1, e1 = pooledSvc.AuthorizeAPIToken(mcpCtx, rawToken, instID)
	r2, e2 = fallbackSvc.AuthorizeAPIToken(mcpCtx, rawToken, instID)
	compareRoute(t, "api token mcp", r1, r2, e1, e2)
	if !r1.MCPPolicyChecked {
		t.Fatal("expected MCPPolicyChecked=true")
	}

	oldClientCtx := WithClientVersion(ctx, "1.0.0")
	_, e1 = pooledSvc.AuthorizeSession(oldClientCtx, ownerID, ownerFam, instID, false)
	_, e2 = fallbackSvc.AuthorizeSession(oldClientCtx, ownerID, ownerFam, instID, false)
	compareRoute(t, "min_client_version upgrade required", InstanceRoute{}, InstanceRoute{}, e1, e2)
	if errs.From(e1).Code != errs.CodeClientUpgradeRequired {
		t.Fatalf("expected CodeClientUpgradeRequired, got %v", e1)
	}

	rawTicket := GatewayTicketPrefix + "b6parityticket0123456789abcdef"
	verEvidence := domain.ParseClientVersionEvidence("2.0.0")
	verParts, _ := json.Marshal(verEvidence.Parts)
	if err := st.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		return q.CreateGatewayTicket(ctx, sqlc.CreateGatewayTicketParams{
			ID: ids.New(ids.GatewayTicket), TenantID: tenantID, InstanceID: instID, UserID: ownerID,
			SessionID: ownerFam, TokenHash: auth.HashToken(rawTicket), Purpose: GatewayTicketPurposeInstance,
			Port: 0, ExpiresAt: ts(now.Add(5 * time.Minute)),
			AccessKind: text("owner"), AccessScopes: oginit.MemberScopes,
			ClientVersionState: text(verEvidence.State), ClientVersionParts: verParts,
			RunOpID: text("op_run_1"), RuntimeID: text(rtID),
			MutationSeq: pgtype.Int8{Int64: 1, Valid: true}, PolicyGeneration: pgtype.Int8{Int64: 1, Valid: true},
		})
	}); err != nil {
		t.Fatalf("create ticket: %v", err)
	}
	validClientCtx := WithClientVersion(ctx, "2.0.0")
	tRoute, err := pooledSvc.AuthorizeTicket(validClientCtx, rawTicket, instID, false)
	if err != nil || tRoute.InstanceID != instID || tRoute.AccessKind != "owner" {
		t.Fatalf("AuthorizeTicket failed: route=%+v err=%v", tRoute, err)
	}
	if _, err := pooledSvc.AuthorizeTicket(validClientCtx, rawTicket, instID, false); errs.From(err).Code != errs.CodeUnauthenticated {
		t.Fatalf("replayed ticket must fail with unauthenticated, got %v", err)
	}

	if err := st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET policy_remote_pending = true WHERE id = $1`, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, e1 = pooledSvc.AuthorizeSession(ctx, ownerID, ownerFam, instID, false)
	_, e2 = fallbackSvc.AuthorizeSession(ctx, ownerID, ownerFam, instID, false)
	compareRoute(t, "policy_remote_pending fail closed", InstanceRoute{}, InstanceRoute{}, e1, e2)
	if e1 == nil {
		t.Fatal("policy_remote_pending must fail closed")
	}
}

func Test10WHB6_CapabilityDeliveryPooledParityAndNoSecretCaching(t *testing.T) {
	st := openB6IntegrationStore(t)
	ctx := context.Background()
	box, err := secret.New(bytes.Repeat([]byte{0x55}, 32))
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	planID := ids.New(ids.Plan)
	tenantA := ids.New(ids.Tenant)
	tenantB := ids.New(ids.Tenant)
	projA := ids.New(ids.Project)
	projB := ids.New(ids.Project)
	ownerID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	instA := ids.New(ids.Instance)
	instB := ids.New(ids.Instance)
	skillA := ids.New(ids.Skill)
	skillHighRisk := ids.New(ids.Skill)
	skillB := ids.New(ids.Skill)
	verA1 := ids.New(ids.SkillVersion)
	verA2 := ids.New(ids.SkillVersion)
	verHigh := ids.New(ids.SkillVersion)
	verB := ids.New(ids.SkillVersion)
	mcpID := ids.New(ids.MCPServer)
	secID := ids.New(ids.Secret)

	zipA1, shaA1, err := capability.Files{"SKILL.md": {Data: []byte("# Skill A v1\n")}}.Zip()
	if err != nil {
		t.Fatal(err)
	}
	zipA2, shaA2, err := capability.Files{"SKILL.md": {Data: []byte("# Skill A v2\n")}}.Zip()
	if err != nil {
		t.Fatal(err)
	}
	zipHigh, shaHigh, err := capability.Files{"SKILL.md": {Data: []byte("# High Risk\n")}}.Zip()
	if err != nil {
		t.Fatal(err)
	}
	zipB, shaB, err := capability.Files{"SKILL.md": {Data: []byte("# Tenant B Secret Data\n")}}.Zip()
	if err != nil {
		t.Fatal(err)
	}

	var rowInstA, rowInstB sqlc.AgentInstance
	if err := st.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		stmts := []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Plan')`, []any{planID, "p-" + planID[4:10]}},
			{`INSERT INTO tenants (id, slug, name, plan_id, security_policy) VALUES ($1, $2, 'TA', $3, '{"skill_scan_high_action":"block"}')`, []any{tenantA, "ta-" + tenantA[4:10], planID}},
			{`INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'TB', $3)`, []any{tenantB, "tb-" + tenantB[4:10], planID}},
			{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'Owner')`, []any{ownerID, "cap-" + ownerID[4:10] + "@example.com"}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'tenant_admin', 'active')`, []any{tenantA, ownerID}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'tenant_admin', 'active')`, []any{tenantB, ownerID}},
			{`INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'PA')`, []any{projA, tenantA, "pa-" + projA[4:10]}},
			{`INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'PB')`, []any{projB, tenantB, "pb-" + projB[4:10]}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, 'v1.0.0', 'ghcr.io/opengent/rt@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', '1.0.0', 'published')`, []any{rtID}},
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
				return err
			}
		}
		var err error
		rowInstA, err = q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instA, TenantID: tenantA, ProjectID: projA, OwnerID: ownerID, Name: "inst-a",
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rtID, Image: "ghcr.io/opengent/rt:v1", SandboxLevel: "standard",
		})
		if err != nil {
			return err
		}
		rowInstB, err = q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instB, TenantID: tenantB, ProjectID: projB, OwnerID: ownerID, Name: "inst-b",
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rtID, Image: "ghcr.io/opengent/rt:v1", SandboxLevel: "standard",
		})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET policy_generation = 1 WHERE tenant_id = $1 AND id = $2`, tenantA, instA); err != nil {
			return err
		}
		rowInstA.PolicyGeneration = 1
		enc1, err := box.Seal([]byte("secret-value-v1"), secretPurpose(tenantA, secID))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, scope, project_id, owner_id, type, name, env_name, value_enc, last4, purpose, created_by) VALUES ($1, $2, 'tenant', '', '', 'env', 'mcp-key', 'MCP_SECRET_TOKEN', $3, 'e-v1', 'general', $4)`, secID, tenantA, enc1, ownerID); err != nil {
			return err
		}
		mcpCfg, _ := json.Marshal(domain.MCPConfig{
			Remote: &domain.MCPRemote{
				URL:       "https://mcp.example.com/sse",
				Transport: "sse",
				Headers:   []domain.MCPValue{{Name: "Authorization", SecretID: secID}},
			},
		})
		if _, err := tx.Exec(ctx, `INSERT INTO mcp_servers (id, tenant_id, scope, name, kind, config, applicable_agents, created_by) VALUES ($1, $2, 'tenant', 'remote-mcp', 'remote', $3, ARRAY['claude-code'], $4)`, mcpID, tenantA, mcpCfg, ownerID); err != nil {
			return err
		}
		if err := q.UpsertInstanceCapability(ctx, sqlc.UpsertInstanceCapabilityParams{
			TenantID: tenantA, InstanceID: instA, CapabilityType: domain.CapabilityMCP, CapabilityID: mcpID, Enabled: true,
		}); err != nil {
			return err
		}

		for _, sk := range []struct {
			tID, iID, sID, vID, name, sha, scan string
			zip                                 []byte
		}{
			{tenantA, instA, skillA, verA1, "skill-a", shaA1, skillscan.StatusClean, zipA1},
			{tenantA, instA, skillHighRisk, verHigh, "skill-bad", shaHigh, skillscan.StatusHigh, zipHigh},
			{tenantB, instB, skillB, verB, "skill-b", shaB, skillscan.StatusClean, zipB},
		} {
			if _, err := q.CreateSkill(ctx, sqlc.CreateSkillParams{
				ID: sk.sID, TenantID: sk.tID, Scope: "tenant", Name: sk.name, ApplicableAgents: []string{"claude-code"}, CreatedBy: text(ownerID),
			}); err != nil {
				return err
			}
			if _, err := q.CreateSkillVersion(ctx, sqlc.CreateSkillVersionParams{
				ID: sk.vID, TenantID: sk.tID, SkillID: sk.sID, Version: 1, Sha256: sk.sha,
				SizeBytes: int64(len(sk.zip)), Source: []byte(`{"type":"upload"}`),
				Content: sk.zip, CreatedBy: text(ownerID), ScanStatus: sk.scan, ScanReport: []byte(`{}`),
			}); err != nil {
				return err
			}
			if _, err := q.UpdateSkill(ctx, sqlc.UpdateSkillParams{
				TenantID: sk.tID, ID: sk.sID, CurrentVersionID: text(sk.vID),
			}); err != nil {
				return err
			}
			if err := q.UpsertInstanceCapability(ctx, sqlc.UpsertInstanceCapabilityParams{
				TenantID: sk.tID, InstanceID: sk.iID, CapabilityType: domain.CapabilitySkill, CapabilityID: sk.sID, Enabled: true,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed cap parity: %v", err)
	}

	readiness := domain.SecretDeliveryReadiness{UserIsolation: true, SecretInjectionReady: true}
	pooledSvc := NewCapabilityService(st, audit.NewRecorder(clock.Real{}), box, nil, logger)
	fallbackSvc := NewCapabilityService(nonPooledStoreNoPool{inner: st}, audit.NewRecorder(clock.Real{}), box, nil, logger)

	gotCold, err := pooledSvc.InstancePayloadWithReadiness(ctx, rowInstA, true, readiness)
	if err != nil {
		t.Fatalf("pooled cold: %v", err)
	}
	if err := st.WithScope(ctx, store.Scope{TenantID: tenantA}, func(q *sqlc.Queries) error {
		rowInstA, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantA, ID: instA})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	gotWarm, err := pooledSvc.InstancePayloadWithReadiness(ctx, rowInstA, true, readiness)
	if err != nil {
		t.Fatalf("pooled warm: %v", err)
	}
	wantFallback, err := fallbackSvc.InstancePayloadWithReadiness(ctx, rowInstA, true, readiness)
	if err != nil {
		t.Fatalf("fallback: %v", err)
	}

	if len(gotWarm.Skills) != 1 || gotWarm.Skills[0].ID != skillA || !bytes.Equal(gotWarm.Skills[0].Zip, zipA1) {
		t.Fatalf("high-risk skill must be skipped and clean skill returned: %+v", gotWarm.Skills)
	}
	if !bytes.Equal(gotCold.Skills[0].Zip, wantFallback.Skills[0].Zip) || !bytes.Equal(gotWarm.Skills[0].Zip, wantFallback.Skills[0].Zip) {
		t.Fatal("pooled cold/warm ZIP bytes diverged from fallback")
	}
	if len(gotWarm.MCP) != 1 || gotWarm.MCP[0].Headers[0].Value != "secret-value-v1" {
		t.Fatalf("unexpected MCP secret value: %+v", gotWarm.MCP)
	}

	enc2, err := box.Seal([]byte("secret-value-v2-rotated"), secretPurpose(tenantA, secID))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WithScopeTx(ctx, store.Scope{TenantID: tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE secrets SET value_enc = $1, last4 = 'ated' WHERE tenant_id = $2 AND id = $3`, enc2, tenantA, secID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	gotRotated, err := pooledSvc.InstancePayloadWithReadiness(ctx, rowInstA, true, readiness)
	if err != nil {
		t.Fatalf("after secret rotation: %v", err)
	}
	if len(gotRotated.MCP) != 1 || gotRotated.MCP[0].Headers[0].Value != "secret-value-v2-rotated" {
		t.Fatalf("secret MUST NOT be cached; got %+v", gotRotated.MCP)
	}
	if err := st.WithScope(ctx, store.Scope{TenantID: tenantA}, func(q *sqlc.Queries) error {
		rowInstA, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantA, ID: instA})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.WithScope(ctx, store.Scope{TenantID: tenantA}, func(q *sqlc.Queries) error {
		if _, err := q.CreateSkillVersion(ctx, sqlc.CreateSkillVersionParams{
			ID: verA2, TenantID: tenantA, SkillID: skillA, Version: 2, Sha256: shaA2,
			SizeBytes: int64(len(zipA2)), Source: []byte(`{"type":"upload"}`),
			Content: zipA2, CreatedBy: text(ownerID), ScanStatus: skillscan.StatusClean, ScanReport: []byte(`{}`),
		}); err != nil {
			return err
		}
		_, err := q.UpdateSkill(ctx, sqlc.UpdateSkillParams{TenantID: tenantA, ID: skillA, CurrentVersionID: text(verA2)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	gotBumped, err := pooledSvc.InstancePayloadWithReadiness(ctx, rowInstA, true, readiness)
	if err != nil {
		t.Fatalf("after version bump: %v", err)
	}
	if !bytes.Equal(gotBumped.Skills[0].Zip, zipA2) || gotBumped.Skills[0].Tag != shaA2 {
		t.Fatal("version bump must miss ZIP cache and return v2 bytes")
	}

	gotB, err := pooledSvc.InstancePayloadWithReadiness(ctx, rowInstB, true, readiness)
	if err != nil {
		t.Fatalf("tenant B: %v", err)
	}
	if len(gotB.Skills) != 1 || !bytes.Equal(gotB.Skills[0].Zip, zipB) {
		t.Fatal("tenant B received wrong ZIP payload")
	}

	staleInst := rowInstA
	staleInst.PolicyGeneration = 999
	if _, err := pooledSvc.InstancePayloadWithReadiness(ctx, staleInst, true, readiness); !errors.Is(err, runtimeagent.ErrStaleCapabilities) {
		t.Fatalf("expected ErrStaleCapabilities, got %v", err)
	}
}

func Test10WHB6_ModelProviderBatchNotifyAndConfigParity(t *testing.T) {
	st := openB6IntegrationStore(t)
	ctx := context.Background()
	box, err := secret.New(bytes.Repeat([]byte{0x66}, 32))
	if err != nil {
		t.Fatal(err)
	}

	planID := ids.New(ids.Plan)
	tenantID := ids.New(ids.Tenant)
	projectID := ids.New(ids.Project)
	ownerID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	gwProvID := ids.New(ids.ModelGatewayProvider)
	rgID := ids.New(ids.ModelRouteGroup)
	secID := ids.New(ids.Secret)

	var sampleInst sqlc.AgentInstance
	const nInstances = 10
	if err := st.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		stmts := []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Plan')`, []any{planID, "p-" + planID[4:10]}},
			{`INSERT INTO tenants (id, slug, name, plan_id, security_policy) VALUES ($1, $2, 'T', $3, '{"instance_model_gateway":false,"model_gateway_restart_changes":"warn"}')`, []any{tenantID, "t-" + tenantID[4:10], planID}},
			{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'Owner')`, []any{ownerID, "mp-" + ownerID[4:10] + "@example.com"}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'tenant_admin', 'active')`, []any{tenantID, ownerID}},
			{`INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'P')`, []any{projectID, tenantID, "pr-" + projectID[4:10]}},
			{`INSERT INTO project_members (tenant_id, project_id, user_id, role) VALUES ($1, $2, $3, 'project_member')`, []any{tenantID, projectID, ownerID}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status) VALUES ($1, 'v1.0.0', 'ghcr.io/opengent/rt@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', '1.0.0', 'published')`, []any{rtID}},
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
				return err
			}
		}
		for i := range nInstances {
			id := ids.New(ids.Instance)
			created, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: id, TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID,
				Name: fmt.Sprintf("mp-inst-%02d", i), InstanceClass: "standard-2c4g",
				CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
				RuntimeVersionID: rtID, Image: "ghcr.io/opengent/rt@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				SandboxLevel: "standard",
			})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running' WHERE tenant_id = $1 AND id = $2`, tenantID, id); err != nil {
				return err
			}
			if i == 0 {
				created.State = string(domain.StateRunning)
				sampleInst = created
			}
		}
		enc, err := box.Seal([]byte("super-secret-env"), secretPurpose(tenantID, secID))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, scope, project_id, owner_id, type, name, env_name, value_enc, last4, purpose, created_by) VALUES ($1, $2, 'tenant', '', '', 'env', 'env-1', 'PARITY_ENV', $3, '-env', 'general', $4)`, secID, tenantID, enc, ownerID); err != nil {
			return err
		}
		if err := q.AddInstanceSecretBindings(ctx, sqlc.AddInstanceSecretBindingsParams{
			TenantID: tenantID, InstanceID: sampleInst.ID, SecretIds: []string{secID},
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, provider_kind, name, upstream_provider, status) VALUES ($1, $2, 'opengent', 'native', 'gw-p', 'anthropic', 'active')`, gwProvID, tenantID); err != nil {
			return err
		}
		gwSecID := ids.New(ids.Secret)
		if _, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, scope, name, type, value_enc, last4) VALUES ($1, $2, 'tenant', 'gw_sec', 'api_key', '\x01'::bytea, '0000')`, gwSecID, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO model_gateway_accounts (id, tenant_id, provider_id, secret_id, account_label, auth_kind, status) VALUES ($1, $2, $3, $4, 'acct', 'api_key', 'active')`, ids.New(ids.ModelGatewayAccount), tenantID, gwProvID, gwSecID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO model_catalog_entries (id, tenant_id, provider_id, backend_model, model_slug, display_name, protocols, enabled) VALUES ($1, $2, $3, 'claude-sonnet-4-5', 'claude-sonnet-4-5', 'Sonnet', ARRAY['anthropic','responses','chat']::text[], true)`, ids.New(ids.ModelCatalogEntry), tenantID, gwProvID); err != nil {
			return err
		}
		membersJSON, _ := json.Marshal([]domain.RouteMember{
			{ProviderID: gwProvID, Protocol: adapter.GatewayAnthropic, BackendModel: "claude-sonnet-4-5", Weight: 1},
		})
		revID := ids.New(ids.ModelRouteRevision)
		if _, err := tx.Exec(ctx, `INSERT INTO model_route_groups (id, tenant_id, name, model_slug, strategy, status, allowed_project_ids) VALUES ($1, $2, 'Sonnet', 'claude-sonnet-4-5', 'order', 'draft', '{}')`, rgID, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO model_route_revisions (id, tenant_id, route_group_id, revision_no, strategy_snapshot, members_snapshot, published_at) VALUES ($1, $2, $3, 1, '{"strategy":"order"}'::jsonb, $4, now())`, revID, tenantID, rgID, membersJSON); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE model_route_groups SET status = 'published', published_revision_id = $1, published_at = now() WHERE id = $2`, revID, rgID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed mp parity: %v", err)
	}

	listenConn, err := st.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer listenConn.Release()
	if _, err := listenConn.Exec(ctx, "LISTEN og_events"); err != nil {
		t.Fatal(err)
	}

	adminCtx := auth.WithIdentity(ctx, auth.Identity{UserID: ownerID, SessionID: "ses_1"})
	adminCtx = tenant.With(adminCtx, tenant.Scope{TenantID: tenantID, Role: authz.TenantAdmin, Status: "active"})
	pooledSvc := NewModelProviderService(st, audit.NewRecorder(clock.Real{}), box).WithModelGateway(true)
	fallbackSvc := NewModelProviderService(nonPooledStoreNoPool{inner: st}, audit.NewRecorder(clock.Real{}), box).WithModelGateway(true)

	name := "openai"
	apiKey := "sk-parity-1234567890"
	if _, err := pooledSvc.Create(adminCtx, ModelProviderInput{
		Type: "openai", Name: &name, APIKey: &apiKey,
		Models: []domain.ProviderModel{{Slug: "gpt-5", Name: "GPT-5"}},
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	var eventCount int
	if err := st.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM instance_events WHERE tenant_id = $1 AND type = $2`, tenantID, lifecycle.EventInstanceWarning).Scan(&eventCount)
	}); err != nil {
		t.Fatal(err)
	}
	if eventCount != nInstances {
		t.Fatalf("eventCount = %d, want %d", eventCount, nInstances)
	}

	notifiedIDs := make([]string, 0, nInstances)
	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for len(notifiedIDs) < nInstances {
		n, err := listenConn.Conn().WaitForNotification(waitCtx)
		if err != nil {
			t.Fatalf("WaitForNotification (%d/%d): %v", len(notifiedIDs), nInstances, err)
		}
		var ev struct {
			Seq        int64          `json:"seq"`
			TenantID   string         `json:"tenant_id"`
			ProjectID  string         `json:"project_id"`
			InstanceID string         `json:"instance_id"`
			OwnerID    string         `json:"owner_id"`
			Type       string         `json:"type"`
			Data       map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(n.Payload), &ev); err != nil {
			t.Fatalf("decode notify payload: %v", err)
		}
		if ev.Type != lifecycle.EventInstanceWarning {
			continue
		}
		if ev.Seq <= 0 || ev.TenantID != tenantID || ev.ProjectID != projectID || ev.OwnerID != ownerID ||
			ev.Data["code"] != lifecycle.WarningModelRestartRequired || ev.Data["instance_id"] != ev.InstanceID {
			t.Fatalf("unexpected notify payload: %+v", ev)
		}
		notifiedIDs = append(notifiedIDs, ev.InstanceID)
	}
	slices.Sort(notifiedIDs)
	if len(slices.Compact(notifiedIDs)) != nInstances {
		t.Fatalf("expected %d unique notified instances", nInstances)
	}

	if err := st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE tenants SET security_policy = '{"instance_model_gateway":true,"model_gateway_restart_changes":"warn"}' WHERE id = $1`, tenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	opts := lifecycle.ConfigOptions{
		Substitute:           true,
		ModelGateway:         true,
		UserIsolation:        true,
		SecretInjectionReady: true,
		T3EphemeralReady:     true,
		RuntimeIdentityReady: true,
	}
	gotCfg, err := pooledSvc.InstanceConfig(ctx, sampleInst, opts)
	if err != nil {
		t.Fatalf("pooled InstanceConfig: %v", err)
	}
	wantCfg, err := fallbackSvc.InstanceConfig(ctx, sampleInst, opts)
	if err != nil {
		t.Fatalf("fallback InstanceConfig: %v", err)
	}
	if !reflect.DeepEqual(gotCfg, wantCfg) {
		t.Fatalf("InstanceConfig mismatch:\npooled:   %+v\nfallback: %+v", gotCfg, wantCfg)
	}

	gotModels, gotOK, err := pooledSvc.InstanceGatewayModels(ctx, sampleInst, opts)
	if err != nil {
		t.Fatalf("pooled InstanceGatewayModels: %v", err)
	}
	wantModels, wantOK, err := fallbackSvc.InstanceGatewayModels(ctx, sampleInst, opts)
	if err != nil {
		t.Fatalf("fallback InstanceGatewayModels: %v", err)
	}
	if gotOK != wantOK || !reflect.DeepEqual(gotModels, wantModels) {
		t.Fatalf("InstanceGatewayModels mismatch:\npooled:   ok=%v %+v\nfallback: ok=%v %+v", gotOK, gotModels, wantOK, wantModels)
	}
}

func Test10WHB6_RuntimeRolloutPrefilterParity(t *testing.T) {
	st := openB6IntegrationStore(t)
	ctx := context.Background()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	idleAt := now.Add(-2 * time.Hour)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	planID := ids.New(ids.Plan)
	tenantClosed := ids.New(ids.Tenant)
	tenantOpen := ids.New(ids.Tenant)
	projClosed := ids.New(ids.Project)
	projOpen := ids.New(ids.Project)
	ownerID := ids.New(ids.User)
	rtOld := ids.New(ids.RuntimeVersion)
	rtNew := ids.New(ids.RuntimeVersion)
	rtBlocked := ids.New(ids.RuntimeVersion)

	closedWindow, _ := json.Marshal(domain.MaintenanceWindow{Days: []int{0}, Start: "02:00", DurationMinutes: 60})
	openWindow, _ := json.Marshal(domain.MaintenanceWindow{Days: []int{0, 1, 2, 3, 4, 5, 6}, Start: "06:00", DurationMinutes: 720})
	rtNewMigrations, _ := json.Marshal([]int{1, 2, 3})
	incompatMigrations, _ := json.Marshal([]domain.T3RecordedMigration{{ID: 1}, {ID: 2}, {ID: 99}})

	if err := st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		stmts := []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Plan')`, []any{planID, "p-" + planID[4:10]}},
			{`INSERT INTO tenants (id, slug, name, plan_id, maintenance_window, default_timezone) VALUES ($1, $2, 'Closed', $3, $4, 'UTC')`, []any{tenantClosed, "tc-" + tenantClosed[4:10], planID, closedWindow}},
			{`INSERT INTO tenants (id, slug, name, plan_id, maintenance_window, default_timezone) VALUES ($1, $2, 'Open', $3, $4, 'UTC')`, []any{tenantOpen, "to-" + tenantOpen[4:10], planID, openWindow}},
			{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'Owner')`, []any{ownerID, "ro-" + ownerID[4:10] + "@example.com"}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, []any{tenantClosed, ownerID}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, []any{tenantOpen, ownerID}},
			{`INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'PC')`, []any{projClosed, tenantClosed, "pc-" + projClosed[4:10]}},
			{`INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'PO')`, []any{projOpen, tenantOpen, "po-" + projOpen[4:10]}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default) VALUES ($1, 'v1.0.0', 'ghcr.io/opengent/rt@sha256:1111111111111111111111111111111111111111111111111111111111111111', '1.0.0', 'published', false)`, []any{rtOld}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default, t3_v2_migrations) VALUES ($1, 'v2.0.0', 'ghcr.io/opengent/rt@sha256:2222222222222222222222222222222222222222222222222222222222222222', '1.0.0', 'published', true, $2)`, []any{rtNew, rtNewMigrations}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default) VALUES ($1, 'v0.9.0', 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000000', '1.0.0', 'blocked', false)`, []any{rtBlocked}},
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed rollout parity: %v", err)
	}

	queue, err := lifecycle.NewInsertOnlyQueue(st.Pool(), logger)
	if err != nil {
		t.Fatal(err)
	}
	act := &benchRolloutActivity{}
	drainer := &benchRolloutDrainer{direct: st}
	svc := NewRuntimeRolloutService(st, queue, nil, audit.NewRecorder(fixedClock(now)), logger)
	svc.SetActivity(act)
	svc.SetIdleDrainer(drainer)

	t.Run("forward skips closed-window pending but still supersedes incompatible pending and upgrades open", func(t *testing.T) {
		rolloutID := ids.New(ids.RuntimeRollout)
		idClosedPending := ids.New(ids.Instance)
		idClosedIncompat := ids.New(ids.Instance)
		idOpenEligible := ids.New(ids.Instance)

		if err := st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO runtime_rollouts (id, runtime_version_id, strategy, canary_percent, failure_threshold_percent, status, created_by, metadata_revision) VALUES ($1, $2, 'scheduled', 100, 20, 'active', $3, 0)`, rolloutID, rtNew, ownerID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, pending_runtime_version_id, last_runtime_rollout_id, runtime_version_mutation_seq, image, sandbox_level, state_changed_at, last_active_at) VALUES ($1, $2, $3, $4, 'closed-ok', 'running', 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $5, $6, $7, 1, 'ghcr.io/opengent/rt:v1', 'standard', $8, $8)`, idClosedPending, tenantClosed, projClosed, ownerID, rtOld, rtNew, rolloutID, idleAt); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id, status, previous_runtime_version_id, previous_image, applied_mutation_seq) VALUES ($1, $2, $3, 'pending', $4, 'ghcr.io/opengent/rt:v1', 1)`, tenantClosed, rolloutID, idClosedPending, rtOld); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, pending_runtime_version_id, last_runtime_rollout_id, runtime_version_mutation_seq, image, sandbox_level, state_changed_at, last_active_at, t3_recorded_migrations) VALUES ($1, $2, $3, $4, 'closed-incompat', 'running', 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $5, $6, $7, 1, 'ghcr.io/opengent/rt:v1', 'standard', $8, $8, $9)`, idClosedIncompat, tenantClosed, projClosed, ownerID, rtOld, rtNew, rolloutID, idleAt, incompatMigrations); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id, status, previous_runtime_version_id, previous_image, applied_mutation_seq) VALUES ($1, $2, $3, 'pending', $4, 'ghcr.io/opengent/rt:v1', 1)`, tenantClosed, rolloutID, idClosedIncompat, rtOld); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, state_changed_at, last_active_at) VALUES ($1, $2, $3, $4, 'open-ok', 'running', 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $5, 'ghcr.io/opengent/rt:v1', 'standard', $6, $6)`, idOpenEligible, tenantOpen, projOpen, ownerID, rtOld, idleAt); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		act.calls.Store(0)
		drainer.acquireCalls.Store(0)
		drainer.releaseCalls.Store(0)
		if err := svc.sweepForward(ctx, now); err != nil {
			t.Fatalf("sweepForward: %v", err)
		}
		if got := drainer.acquireCalls.Load(); got != 1 {
			t.Fatalf("drain acquire calls = %d, want 1 (only open eligible)", got)
		}
		if got := drainer.releaseCalls.Load(); got != 0 {
			t.Fatalf("wasted drain releases = %d, want 0", got)
		}
		var statusClosed, statusIncompat, statusOpen string
		if err := st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT status FROM runtime_rollout_instances WHERE rollout_id = $1 AND instance_id = $2`, rolloutID, idClosedPending).Scan(&statusClosed); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT status FROM runtime_rollout_instances WHERE rollout_id = $1 AND instance_id = $2`, rolloutID, idClosedIncompat).Scan(&statusIncompat); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT status FROM runtime_rollout_instances WHERE rollout_id = $1 AND instance_id = $2`, rolloutID, idOpenEligible).Scan(&statusOpen)
		}); err != nil {
			t.Fatal(err)
		}
		if statusClosed != "pending" || statusIncompat != "superseded" || statusOpen != "upgrading" {
			t.Fatalf("unexpected statuses: closed=%q incompat=%q open=%q", statusClosed, statusIncompat, statusOpen)
		}
	})

	t.Run("blocked still records first notice with active op without draining and skips repeat noticed", func(t *testing.T) {
		idFirstNoticeActiveOp := ids.New(ids.Instance)
		idRepeatNoticedActiveOp := ids.New(ids.Instance)
		idEligible := ids.New(ids.Instance)

		if err := st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			for _, id := range []string{idFirstNoticeActiveOp, idRepeatNoticedActiveOp, idEligible} {
				if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, state_changed_at, last_active_at) VALUES ($1, $2, $3, $4, $1, 'running', 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $5, 'ghcr.io/opengent/rt:v0', 'standard', $6, $6)`, id, tenantOpen, projOpen, ownerID, rtBlocked, idleAt); err != nil {
					return err
				}
			}
			for _, id := range []string{idFirstNoticeActiveOp, idRepeatNoticedActiveOp} {
				if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type) VALUES ($1, $2, $3, $4, 'snapshot', 'running', 'snapshotting', 'system')`, ids.New(ids.Operation), tenantOpen, projOpen, id); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, `INSERT INTO runtime_blocked_notices (tenant_id, instance_id, runtime_version_id) VALUES ($1, $2, $3)`, tenantOpen, idRepeatNoticedActiveOp, rtBlocked)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		act.calls.Store(0)
		drainer.acquireCalls.Store(0)
		drainer.releaseCalls.Store(0)
		if err := svc.sweepBlocked(ctx, now); err != nil {
			t.Fatalf("sweepBlocked: %v", err)
		}
		if got := drainer.acquireCalls.Load(); got != 1 {
			t.Fatalf("drain acquire calls = %d, want 1 (only eligible)", got)
		}
		if got := drainer.releaseCalls.Load(); got != 0 {
			t.Fatalf("wasted drain releases = %d, want 0", got)
		}
		var noticeCount int
		if err := st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM runtime_blocked_notices WHERE instance_id = $1`, idFirstNoticeActiveOp).Scan(&noticeCount)
		}); err != nil {
			t.Fatal(err)
		}
		if noticeCount != 1 {
			t.Fatalf("first-time blocked instance with active op must still record notice, got count=%d", noticeCount)
		}
	})

	t.Run("rollback skips active waiting rows before timeout and fails them after 24h timeout", func(t *testing.T) {
		rolloutID := ids.New(ids.RuntimeRollout)
		idTerminal := ids.New(ids.Instance)
		idWaiting := ids.New(ids.Instance)

		if err := st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO runtime_rollouts (id, runtime_version_id, strategy, canary_percent, failure_threshold_percent, status, rollback_status, rolled_back_at, created_by, metadata_revision) VALUES ($1, $2, 'when_idle', 100, 20, 'cancelled', 'rolling_back', $3, $4, 0)`, rolloutID, rtNew, now.Add(-time.Hour), ownerID); err != nil {
				return err
			}
			for _, id := range []string{idTerminal, idWaiting} {
				if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, last_runtime_rollout_id, runtime_version_mutation_seq, image, sandbox_level) VALUES ($1, $2, $3, $4, $1, 'running', 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $5, $6, 1, 'ghcr.io/opengent/rt:v2', 'standard')`, id, tenantClosed, projClosed, ownerID, rtNew, rolloutID); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id, status, previous_runtime_version_id, previous_image, applied_mutation_seq, rollback_state, rollback_reason) VALUES ($1, $2, $3, 'applied', $4, 'ghcr.io/opengent/rt@sha256:1111111111111111111111111111111111111111111111111111111111111111', 1, 'rolled_back', 'verified_after_restart')`, tenantClosed, rolloutID, idTerminal, rtOld); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id, status, previous_runtime_version_id, previous_image, applied_mutation_seq, rollback_state, rollback_reason) VALUES ($1, $2, $3, 'applied', $4, 'ghcr.io/opengent/rt@sha256:1111111111111111111111111111111111111111111111111111111111111111', 1, 'waiting_active_op', 'active_operation')`, tenantClosed, rolloutID, idWaiting, rtOld); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type) VALUES ($1, $2, $3, $4, 'snapshot', 'running', 'snapshotting', 'system')`, ids.New(ids.Operation), tenantClosed, projClosed, idWaiting)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		if err := svc.sweepRollbacks(ctx, now); err != nil {
			t.Fatalf("sweepRollbacks before timeout: %v", err)
		}
		var rbStatus, waitState string
		if err := st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT rollback_status FROM runtime_rollouts WHERE id = $1`, rolloutID).Scan(&rbStatus); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT rollback_state FROM runtime_rollout_instances WHERE rollout_id = $1 AND instance_id = $2`, rolloutID, idWaiting).Scan(&waitState)
		}); err != nil {
			t.Fatal(err)
		}
		if rbStatus != domain.RuntimeRolloutRollbackRollingBack || waitState != domain.RuntimeRolloutRollbackStateWaitingActiveOp {
			t.Fatalf("before timeout: status=%q waitState=%q", rbStatus, waitState)
		}

		if err := svc.sweepRollbacks(ctx, now.Add(25*time.Hour)); err != nil {
			t.Fatalf("sweepRollbacks after timeout: %v", err)
		}
		if err := st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT rollback_status FROM runtime_rollouts WHERE id = $1`, rolloutID).Scan(&rbStatus); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT rollback_state FROM runtime_rollout_instances WHERE rollout_id = $1 AND instance_id = $2`, rolloutID, idWaiting).Scan(&waitState)
		}); err != nil {
			t.Fatal(err)
		}
		if rbStatus != domain.RuntimeRolloutRollbackRolledBack || waitState != domain.RuntimeRolloutRollbackStateFailed {
			t.Fatalf("after timeout: status=%q waitState=%q", rbStatus, waitState)
		}
	})
}
