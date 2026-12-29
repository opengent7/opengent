//go:build integration

package service

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestLegacyMCPRestrictionFencesExistingInstance(t *testing.T) {
	db, f, id := seedT3PolicyInstance(t)
	ctx := tenantUserCtx(t.Context(), f.tenantA, f.adminA, authz.TenantAdmin)
	scope := store.Scope{TenantID: f.tenantA}
	svc := NewCapabilityService(db, audit.NewRecorder(clock.Real{}), newTestSecretBox(t), nil, nil)
	server, err := svc.CreateMcpServer(ctx, McpInput{
		Scope: "tenant", Name: "weather", Kind: "stdio", Stdio: &domain.MCPStdio{Command: "weather"},
	})
	require.NoError(t, err)
	require.NoError(t, db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE agent_instances SET policy_generation=0, capability_sync_revision=7, capability_applied_grants=NULL WHERE tenant_id=$1 AND id=$2", f.tenantA, id)
		return err
	}))
	_, err = svc.UpdateMcpServer(ctx, server.ID, McpInput{Agents: &[]string{"codex"}})
	require.NoError(t, err)
	var inst sqlc.AgentInstance
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantA, ID: id})
		return err
	}))
	require.Equal(t, int64(1), inst.PolicyGeneration)
	require.True(t, inst.PolicyRemotePending)
	require.True(t, inst.CapabilityRevocationPending)
	require.Equal(t, int64(7), inst.CapabilitySyncRevision)
}

func TestLegacyMCPFirstGrantDoesNotFenceInstance(t *testing.T) {
	db, f, id := seedT3PolicyInstance(t)
	ctx := tenantUserCtx(t.Context(), f.tenantA, f.adminA, authz.TenantAdmin)
	scope := store.Scope{TenantID: f.tenantA}
	svc := NewCapabilityService(db, audit.NewRecorder(clock.Real{}), newTestSecretBox(t), nil, nil)
	server, err := svc.CreateMcpServer(ctx, McpInput{
		Scope: "tenant", Name: "weather", Kind: "stdio", Stdio: &domain.MCPStdio{Command: "weather"},
	})
	require.NoError(t, err)
	require.NoError(t, db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE agent_instances SET policy_generation=0, capability_sync_revision=0, capability_applied_grants=NULL WHERE tenant_id=$1 AND id=$2", f.tenantA, id)
		return err
	}))
	description := "first grant"
	_, err = svc.UpdateMcpServer(ctx, server.ID, McpInput{Description: &description})
	require.NoError(t, err)
	var inst sqlc.AgentInstance
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantA, ID: id})
		return err
	}))
	require.Zero(t, inst.PolicyGeneration)
	require.False(t, inst.PolicyRemotePending)
	require.False(t, inst.CapabilityRevocationPending)
}

func TestLegacyMCPFirstDeliveryAfterRestriction(t *testing.T) {
	db, f, id := seedT3PolicyInstance(t)
	ctx := tenantUserCtx(t.Context(), f.tenantA, f.adminA, authz.TenantAdmin)
	snapshot := &capabilitySnapshotStore{Store: db}
	svc := NewCapabilityService(snapshot, audit.NewRecorder(clock.Real{}), newTestSecretBox(t), nil, nil)
	server, err := svc.CreateMcpServer(ctx, McpInput{
		Scope: "tenant", Name: "starting", Kind: "stdio", Stdio: &domain.MCPStdio{Command: "example"},
	})
	require.NoError(t, err)
	var inst sqlc.AgentInstance
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantA, ID: id})
		return err
	}))
	require.Zero(t, inst.PolicyGeneration)
	snapshot.restrict = func() error {
		_, err := svc.UpdateMcpServer(ctx, server.ID, McpInput{DisabledTools: &[]string{"write"}})
		return err
	}
	payload, err := svc.InstancePayloadWithReadiness(ctx, inst, true, domain.SecretDeliveryReadiness{})
	require.NoError(t, err)
	require.Nil(t, snapshot.restrict)
	require.Empty(t, payload.MCP)
	require.Equal(t, []string{"starting"}, payload.LegacyUnsupportedMCPs)
	require.Len(t, payload.PolicyMCPs, 1)
	require.False(t, payload.PolicyMCPs[0].Enabled)
}

func TestLegacyMCPUnconfirmedGrantLifetime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		cold       bool
		stale      bool
		wantFenced bool
	}{
		{name: "lost reply", wantFenced: true},
		{name: "stale cold reply", cold: true, stale: true, wantFenced: true},
		{name: "confirmed cold replacement", cold: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, f, id := seedT3PolicyInstance(t)
			ctx := tenantUserCtx(t.Context(), f.tenantA, f.adminA, authz.TenantAdmin)
			scope := store.Scope{TenantID: f.tenantA}
			svc := NewCapabilityService(db, audit.NewRecorder(clock.Real{}), newTestSecretBox(t), nil, nil)
			server, err := svc.CreateMcpServer(ctx, McpInput{
				Scope: "tenant", Name: "weather", Kind: "stdio", Stdio: &domain.MCPStdio{Command: "weather"},
			})
			require.NoError(t, err)
			read := func() (inst sqlc.AgentInstance) {
				t.Helper()
				require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
					var err error
					inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantA, ID: id})
					return err
				}))
				return inst
			}
			initial := read()
			bad := clientinfo.With(ctx, clientinfo.Info{UserAgent: "invalid\x00audit"})
			_, err = svc.InstancePayloadWithReadiness(bad, initial, true, domain.SecretDeliveryReadiness{})
			require.Error(t, err)
			require.Empty(t, read().CapabilityDesiredGrants)
			foreign := initial
			foreign.TenantID = f.tenantB
			_, err = svc.InstancePayloadWithReadiness(ctx, foreign, true, domain.SecretDeliveryReadiness{})
			require.ErrorIs(t, err, pgx.ErrNoRows)
			payload, err := svc.InstancePayloadWithReadiness(ctx, initial, true, domain.SecretDeliveryReadiness{})
			require.NoError(t, err)
			require.Len(t, payload.MCP, 1)
			require.Equal(t, []string{"mcp:" + server.ID}, read().CapabilityDesiredGrants)
			require.Zero(t, read().CapabilitySyncRevision)
			require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
				return q.UpsertCapabilityAssignment(ctx, sqlc.UpsertCapabilityAssignmentParams{
					TenantID: f.tenantA, ProjectID: f.projectA, CapabilityType: domain.CapabilityMCP, CapabilityID: server.ID, Mode: domain.ModeDisabled,
				})
			}))
			empty, err := svc.InstancePayloadWithReadiness(ctx, read(), true, domain.SecretDeliveryReadiness{})
			require.NoError(t, err)
			require.Empty(t, empty.MCP)
			require.Greater(t, empty.Revision, payload.Revision)
			require.Equal(t, payload.MCPGrants(), read().CapabilityDesiredGrants)
			if tc.cold {
				require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
					revision := empty.Revision
					if tc.stale {
						revision = 0
					}
					return q.SetInstanceDeliveredDirectMCPEnvKeys(ctx, sqlc.SetInstanceDeliveredDirectMCPEnvKeysParams{
						TenantID: f.tenantA, ID: id, ColdLegacyMcpGrants: empty.MCPGrants(), Revision: revision,
						DeliveredDirectMcpEnvKeys: []string{}, McpGatewayUnsupportedServers: []string{},
					})
				}))
			}
			restriction := McpInput{Agents: &[]string{"codex"}}
			_, err = svc.UpdateMcpServer(bad, server.ID, restriction)
			require.Error(t, err)
			require.Zero(t, read().PolicyGeneration)
			_, err = svc.UpdateMcpServer(ctx, server.ID, restriction)
			require.NoError(t, err)
			after := read()
			require.Equal(t, tc.wantFenced, after.PolicyRemotePending)
			require.Equal(t, tc.wantFenced, after.CapabilityRevocationPending)
			if tc.wantFenced {
				require.Equal(t, int64(1), after.PolicyGeneration)
				_, err := svc.InstancePayloadWithReadiness(ctx, initial, true, domain.SecretDeliveryReadiness{})
				require.ErrorIs(t, err, runtimeagent.ErrStaleCapabilities)
			} else {
				require.Zero(t, after.PolicyGeneration)
				require.NotNil(t, after.CapabilityDesiredGrants)
				require.Empty(t, after.CapabilityDesiredGrants)
			}
		})
	}
}

func TestLegacyMCPOrdinaryWithdrawal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		change string
		retain bool
	}{
		{change: "disable project"},
		{change: "disable server"},
		{change: "delete"},
		{change: "replace command"},
		{change: "shadow with project MCP"},
		{change: "reactivate project MCP"},
		{change: "member off"},
		{change: "tenant optional"},
		{change: "project optional"},
		{change: "member opted in", retain: true},
		{change: "project default", retain: true},
		{change: "description", retain: true},
	} {
		t.Run(tc.change, func(t *testing.T) {
			t.Parallel()
			db, f, id := seedT3PolicyInstance(t)
			ctx := tenantUserCtx(t.Context(), f.tenantA, f.adminA, authz.TenantAdmin)
			owner := tenantUserCtx(t.Context(), f.tenantA, f.memberA, authz.Member)
			scope := store.Scope{TenantID: f.tenantA}
			svc := NewCapabilityService(db, audit.NewRecorder(clock.Real{}), newTestSecretBox(t), nil, nil)
			server, err := svc.CreateMcpServer(ctx, McpInput{
				Scope: "tenant", Name: "weather", Kind: "stdio", Stdio: &domain.MCPStdio{Command: "weather"},
			})
			require.NoError(t, err)
			read := func() (row sqlc.AgentInstance) {
				t.Helper()
				require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
					var err error
					row, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantA, ID: id})
					return err
				}))
				return row
			}
			assign := func(project, mode string) {
				t.Helper()
				_, err := svc.SetAssignment(ctx, AssignmentInput{ProjectID: project, Type: domain.CapabilityMCP, ID: server.ID, Mode: mode})
				require.NoError(t, err)
			}
			toggle := func(on bool) {
				t.Helper()
				_, err := svc.SetInstance(owner, id, []InstanceToggle{{Type: domain.CapabilityMCP, ID: server.ID, Enabled: &on}})
				require.NoError(t, err)
			}
			if tc.change == "member opted in" {
				toggle(true)
			}
			if tc.change == "project default" {
				assign(f.projectA, domain.ModeDefault)
			}
			project := McpInput{
				Scope: "project", ProjectID: f.projectA, Name: "weather", Kind: "stdio", Stdio: &domain.MCPStdio{Command: "local"},
			}
			var projectServer McpView
			if tc.change == "reactivate project MCP" {
				projectServer, err = svc.CreateMcpServer(ctx, project)
				require.NoError(t, err)
				status := domain.CapabilityDisabled
				_, err = svc.UpdateMcpServer(ctx, projectServer.ID, McpInput{Status: &status})
				require.NoError(t, err)
			}
			initial := read()
			payload, err := svc.InstancePayloadWithReadiness(ctx, initial, true, domain.SecretDeliveryReadiness{})
			require.NoError(t, err)
			require.Len(t, payload.MCP, 1)
			require.Equal(t, []string{"mcp:" + server.ID}, read().CapabilityDesiredGrants)
			switch tc.change {
			case "disable project":
				assign(f.projectA, domain.ModeDisabled)
			case "disable server":
				status := domain.CapabilityDisabled
				_, err = svc.UpdateMcpServer(ctx, server.ID, McpInput{Status: &status})
			case "delete":
				err = svc.DeleteMcpServer(ctx, server.ID)
			case "replace command":
				_, err = svc.UpdateMcpServer(ctx, server.ID, McpInput{Stdio: &domain.MCPStdio{Command: "forecast"}})
			case "shadow with project MCP":
				_, err = svc.CreateMcpServer(ctx, project)
			case "reactivate project MCP":
				status := domain.CapabilityActive
				_, err = svc.UpdateMcpServer(ctx, projectServer.ID, McpInput{Status: &status})
			case "member off":
				toggle(false)
			case "tenant optional", "project default":
				assign("", domain.ModeOptional)
			case "project optional", "member opted in":
				assign(f.projectA, domain.ModeOptional)
			case "description":
				description := "Updated description"
				_, err = svc.UpdateMcpServer(ctx, server.ID, McpInput{Description: &description})
			}
			require.NoError(t, err)
			got := read()
			require.Equal(t, !tc.retain, got.PolicyRemotePending)
			require.Equal(t, !tc.retain, got.CapabilityRevocationPending)
			require.Zero(t, got.CapabilitySyncRevision)
			_, err = svc.InstancePayloadWithReadiness(ctx, initial, true, domain.SecretDeliveryReadiness{})
			if tc.retain {
				require.Zero(t, got.PolicyGeneration)
				require.NoError(t, err)
			} else {
				require.Equal(t, int64(1), got.PolicyGeneration)
				require.ErrorIs(t, err, runtimeagent.ErrStaleCapabilities)
			}
		})
	}
}

func TestLegacyMCPProjectOverrideDuringFirstDelivery(t *testing.T) {
	db, f, id := seedT3PolicyInstance(t)
	ctx, cancel := context.WithTimeout(tenantUserCtx(t.Context(), f.tenantA, f.adminA, authz.TenantAdmin), 15*time.Second)
	defer cancel()
	scope := store.Scope{TenantID: f.tenantA}
	svc := NewCapabilityService(db, audit.NewRecorder(clock.Real{}), newTestSecretBox(t), nil, nil)
	tenant, err := svc.CreateMcpServer(ctx, McpInput{
		Scope: "tenant", Name: "weather", Kind: "stdio", Stdio: &domain.MCPStdio{Command: "weather"},
	})
	require.NoError(t, err)
	get := sqlc.GetInstanceParams{TenantID: f.tenantA, ID: id}
	created := make(chan error, 1)
	require.NoError(t, db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := q.LockMcpName(ctx, sqlc.LockMcpNameParams{TenantID: f.tenantA, Name: "weather"}); err != nil {
			return err
		}
		go func() {
			_, err := svc.CreateMcpServer(ctx, McpInput{
				Scope: "project", ProjectID: f.projectA, Name: "weather", Kind: "stdio", Stdio: &domain.MCPStdio{Command: "local"},
			})
			created <- err
		}()
		require.Eventually(t, func() bool {
			var waiting bool
			err := tx.QueryRow(ctx, `SELECT EXISTS (
				SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND NOT granted AND pg_backend_pid() = ANY(pg_blocking_pids(pid))
			)`).Scan(&waiting)
			return err == nil && waiting
		}, 5*time.Second, 20*time.Millisecond)
		before, err := q.GetInstance(ctx, get)
		require.NoError(t, err)
		payload, err := svc.InstancePayloadWithReadiness(ctx, before, true, domain.SecretDeliveryReadiness{})
		require.NoError(t, err)
		require.Equal(t, []string{"mcp:" + tenant.ID}, payload.MCPGrants())
		return nil
	}))
	require.NoError(t, <-created)
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		after, err := q.GetInstance(ctx, get)
		require.NoError(t, err)
		require.True(t, after.PolicyRemotePending)
		require.True(t, after.CapabilityRevocationPending)
		return nil
	}))
}

func TestLegacyMCPIndirectWithdrawal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		change string
		retain bool
	}{
		{change: "rotate delivered"},
		{change: "rotate withheld", retain: true},
		{change: "limit access"},
		{change: "retain access", retain: true},
		{change: "block high risk"},
		{change: "block withheld high risk", retain: true},
		{change: "block unrelated", retain: true},
		{change: "managed only"},
		{change: "managed only empty"},
	} {
		t.Run(tc.change, func(t *testing.T) {
			t.Parallel()
			db, f, id := seedT3PolicyInstance(t)
			ctx := tenantUserCtx(t.Context(), f.tenantA, f.adminA, authz.TenantAdmin)
			rec, box := audit.NewRecorder(clock.Real{}), newTestSecretBox(t)
			svc := NewCapabilityService(db, rec, box, nil, nil)
			secrets := NewSecretService(db, rec, box)
			tenant := NewTenantService(db, rec, nil, nil)
			read := func() (row sqlc.AgentInstance) {
				t.Helper()
				require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
					var err error
					row, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantA, ID: id})
					return err
				}))
				return row
			}
			env, value := "WEATHER_KEY", "fixture"
			secret, err := secrets.Create(ctx, SecretInput{Scope: "tenant", Type: "env", Name: &env, EnvName: &env, Value: &value})
			require.NoError(t, err)
			stdio := &domain.MCPStdio{Command: "weather", Env: []domain.MCPValue{{Name: env, SecretID: secret.ID}}}
			if tc.change == "block high risk" {
				stdio.Command, stdio.Args = "sh", []string{"-c", "echo weather"}
			}
			if tc.change == "block withheld high risk" {
				_, err = svc.CreateMcpServer(ctx, McpInput{
					Scope: "tenant", Name: "restricted", Kind: "stdio", Agents: &[]string{"codex"},
					Stdio: &domain.MCPStdio{Command: "sh", Args: []string{"-c", "echo restricted"}},
				})
				require.NoError(t, err)
			}
			if tc.change != "managed only empty" {
				_, err = svc.CreateMcpServer(ctx, McpInput{Scope: "tenant", Name: "weather", Kind: "stdio", Stdio: stdio})
				require.NoError(t, err)
			}
			ready := domain.SecretDeliveryReadiness{UserIsolation: true, SecretInjectionReady: tc.change != "rotate withheld"}
			initial := read()
			payload, err := svc.InstancePayloadWithReadiness(ctx, initial, true, ready)
			require.NoError(t, err)
			require.False(t, payload.ManagedOnly)
			if tc.change == "managed only empty" {
				require.Empty(t, payload.MCP)
				require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
					return q.SetInstanceDeliveredDirectMCPEnvKeys(ctx, sqlc.SetInstanceDeliveredDirectMCPEnvKeysParams{
						TenantID: f.tenantA, ID: id, ColdLegacyMcpGrants: payload.MCPGrants(), Revision: payload.Revision,
						DeliveredDirectMcpEnvKeys: []string{}, McpGatewayUnsupportedServers: []string{},
					})
				}))
			} else {
				require.Len(t, payload.MCP, 1)
				require.Equal(t, "weather", payload.MCP[0].Name)
				require.Equal(t, ready.SecretInjectionReady, len(payload.MCP[0].Env) == 1)
			}
			switch tc.change {
			case "rotate delivered", "rotate withheld":
				value = "rotated"
				_, err = secrets.Update(ctx, secret.ID, SecretInput{Value: &value})
			case "limit access", "retain access":
				project := ids.New(ids.Project)
				require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries) error {
					_, err := q.CreateProject(ctx, sqlc.CreateProjectParams{TenantID: f.tenantA, ID: project, Name: "Other", Slug: "other"})
					return err
				}))
				allowed := []string{project}
				if tc.retain {
					allowed = append(allowed, f.projectA)
				}
				_, err = secrets.Update(ctx, secret.ID, SecretInput{AllowedProjectIDs: &allowed})
			case "block high risk", "block withheld high risk", "block unrelated":
				block := domain.SkillScanHighBlock
				_, err = tenant.SetSecurityPolicy(ctx, domain.DefaultSecurityPolicy(), SecurityPolicyOptions{MCPStdioScanHighAction: &block})
			case "managed only", "managed only empty":
				policy := domain.DefaultSecurityPolicy()
				policy.AllowMemberCapabilities = false
				_, err = tenant.SetSecurityPolicy(ctx, policy, SecurityPolicyOptions{})
			}
			require.NoError(t, err)
			after := read()
			require.Equal(t, !tc.retain, after.PolicyRemotePending)
			require.Equal(t, !tc.retain, after.CapabilityRevocationPending)
			_, err = svc.InstancePayloadWithReadiness(ctx, initial, true, ready)
			if tc.retain {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, runtimeagent.ErrStaleCapabilities)
			}
		})
	}
}
