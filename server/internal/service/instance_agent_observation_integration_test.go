//go:build integration

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestAgentVersionChoiceObservation(t *testing.T) {
	db, f, instID := seedT3PolicyInstance(t)
	ctx := t.Context()
	scope := store.Scope{TenantID: f.tenantA}
	owner := t3HumanCtx(f.memberA, false, f.tenantA, authz.Member)
	admin := t3HumanCtx(f.adminA, false, f.tenantA, authz.TenantAdmin)
	token := auth.WithIdentity(owner, auth.Identity{UserID: f.memberA, TokenID: "tok_read", Scopes: []string{ScopeRead}})
	sessionID := "ses_" + f.memberA
	_, err := db.Queries().UpdateAgentPackageSettings(ctx, []byte(`{"cli_source":"image"}`))
	require.NoError(t, err)
	require.NoError(t, db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		_, err := q.CreateAuthSession(ctx, sqlc.CreateAuthSessionParams{
			ID: sessionID, FamilyID: sessionID, UserID: f.memberA, RefreshTokenHash: "test-only-agent", ExpiresAt: ts(time.Now().Add(time.Hour)),
		})
		if err != nil {
			return err
		}
		if err := q.SetTenantAgentPackagePolicy(ctx, sqlc.SetTenantAgentPackagePolicyParams{ID: f.tenantA, AgentPackagePolicy: []byte(`{"member_version_choice":true}`)}); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE agent_instances SET runtime_run_op_id='op_8', t3_migration_observed_run_op_id='op_8',
			t3_migration_boot_epoch='boot_8', t3_migration_config_seq=14, t3_migration_max_seen_boot_id=3
			WHERE tenant_id=$1 AND id=$2`, f.tenantA, instID)
		return err
	}))
	svc := NewInstanceService(db, audit.NewRecorder(clock.Real{}), clock.Real{}, nil, ConnectOptions{})
	calls := 0
	var duringRead func()
	var rpcErr error
	svc.conn.RuntimeStatus = func(_ context.Context, inst sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
		calls++
		assert.Zero(t, db.Pool().Stat().AcquiredConns(), "runtime call inside database transaction")
		if duringRead != nil {
			duringRead()
		}
		return runtimeagent.StatusResponse{
			ConfigApplied: true, RuntimeRunning: true, ObservedRunOpID: inst.RuntimeRunOpID.String, DrainRunID: inst.RuntimeRunOpID.String,
			OgInitBootEpoch: inst.T3MigrationBootEpoch, ObservedConfigSeq: inst.T3MigrationConfigSeq,
			CurrentProcessBootID: 3, ObservedProcessBootID: 3,
			CLIOverrides: []runtimeagent.ACPAgentStatus{{Key: "codex", Version: "1.2.3", State: runtimeagent.ACPReady}},
		}, rpcErr
	}
	exec := func(query string, args ...any) {
		t.Helper()
		require.NoError(t, db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, query, args...)
			if err == nil {
				assert.EqualValues(t, 1, tag.RowsAffected())
			}
			return err
		}))
	}
	check := func(caller context.Context, wantCalls int, wantVersion string, denied errs.Code) AgentVersionChoice {
		t.Helper()
		before := calls
		got, err := svc.AgentVersionChoice(caller, instID)
		assert.Equal(t, wantCalls, calls-before, "unexpected runtime read count")
		if denied != "" {
			assert.True(t, hasErrCode(err, denied), "want denial %s, got %v", denied, err)
			assert.Empty(t, got.Agents, "leaked choice after revocation")
			return got
		}
		require.NoError(t, err)
		if got.MemberVersionChoice {
			for _, a := range got.Agents {
				if a.Key == "codex" {
					assert.Equal(t, wantVersion, a.Delivered)
					assert.Equal(t, wantVersion, a.Installed)
					return got
				}
			}
			t.Error("missing codex metadata")
		}
		return got
	}
	require.NotEmpty(t, check(token, 0, "", "").Agents)
	require.NotEmpty(t, check(admin, 0, "", "").Agents)
	check(owner, 1, "1.2.3", "")
	duringRead = func() {
		_, err := db.Queries().UpdateAgentPackageSettings(ctx, []byte(`{"cli_source":"package"}`))
		require.NoError(t, err)
	}
	check(owner, 1, "", "")
	duringRead = func() {
		exec("UPDATE agent_instances SET t3_migration_max_seen_boot_id=t3_migration_max_seen_boot_id+1 WHERE id=$1", instID)
	}
	check(owner, 1, "", "")
	exec("UPDATE agent_instances SET t3_migration_max_seen_boot_id=3 WHERE id=$1", instID)
	duringRead = func() {
		exec("UPDATE agent_instances SET t3_migration_config_seq=t3_migration_config_seq+1 WHERE id=$1", instID)
	}
	check(owner, 1, "", "")
	duringRead = func() { exec(`UPDATE agent_instances SET agent_versions='{"codex":"2.3.4"}' WHERE id=$1`, instID) }
	changed := check(owner, 1, "", "")
	for _, a := range changed.Agents {
		if a.Key == "codex" {
			assert.Equal(t, "2.3.4", a.Selected)
		}
	}
	duringRead = func() {
		exec(`UPDATE tenants SET agent_package_policy='{"member_version_choice":false}' WHERE id=$1`, f.tenantA)
	}
	disabled := check(owner, 1, "", "")
	assert.False(t, disabled.MemberVersionChoice)
	assert.Empty(t, disabled.Agents)
	check(owner, 0, "", "")
	exec(`UPDATE tenants SET agent_package_policy='{"member_version_choice":true}' WHERE id=$1`, f.tenantA)
	duringRead = func() { exec("UPDATE agent_instances SET owner_id=$1 WHERE id=$2", f.adminA, instID) }
	check(owner, 1, "", errs.CodeNotFound)
	exec("UPDATE agent_instances SET owner_id=$1 WHERE id=$2", f.memberA, instID)
	duringRead = func() {
		exec("UPDATE memberships SET status='disabled' WHERE tenant_id=$1 AND user_id=$2", f.tenantA, f.memberA)
	}
	check(owner, 1, "", errs.CodePermissionDenied)
	check(owner, 0, "", errs.CodePermissionDenied)
	exec("UPDATE memberships SET status='active' WHERE tenant_id=$1 AND user_id=$2", f.tenantA, f.memberA)
	duringRead = func() {
		exec("DELETE FROM project_members WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3", f.tenantA, f.projectA, f.memberA)
	}
	check(owner, 1, "", errs.CodeNotFound)
	exec("INSERT INTO project_members (tenant_id,project_id,user_id,role) VALUES ($1,$2,$3,'project_member')", f.tenantA, f.projectA, f.memberA)
	rpcErr = errors.New("offline")
	duringRead = func() {
		exec("UPDATE projects SET status='archived' WHERE id=$1", f.projectA)
	}
	check(owner, 1, "", errs.CodePermissionDenied)
	exec("UPDATE projects SET status='active' WHERE id=$1", f.projectA)
	rpcErr = nil
	duringRead = func() {
		require.NoError(t, db.Queries().RevokeAuthSession(ctx, sqlc.RevokeAuthSessionParams{ID: sessionID, RevokedAt: ts(time.Now())}))
	}
	check(owner, 1, "", errs.CodeUnauthenticated)
	check(owner, 0, "", errs.CodeUnauthenticated)
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		logs, err := q.ListAuditLogsPage(ctx, sqlc.ListAuditLogsPageParams{
			TenantID: optText(f.tenantA), ResourceID: optText(instID), Action: optText("getInstanceAgentVersions"), PageLimit: 20,
		})
		assert.Len(t, logs, 6)
		for _, log := range logs {
			assert.Equal(t, f.memberA, log.ActorID)
			assert.NotContains(t, string(log.ParamsDigest), "1.2.3")
		}
		return err
	}))
}
