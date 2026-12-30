//go:build integration

package service

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCapabilityServiceSetInstanceBatchIntegration(t *testing.T) {
	db, f, instanceID := seedT3PolicyInstance(t)
	admin := tenantUserCtx(t.Context(), f.tenantA, f.adminA, authz.TenantAdmin)
	owner := tenantUserCtx(t.Context(), f.tenantA, f.memberA, authz.Member)
	scope := store.Scope{TenantID: f.tenantA}

	svc := NewCapabilityService(db, audit.NewRecorder(clock.Real{}), newTestSecretBox(t), nil, nil)
	queue, err := lifecycle.NewInsertOnlyQueue(db.Pool(), slog.Default())
	require.NoError(t, err)
	svc.SetSyncer(queue)

	on, off := true, false
	toggles200 := make([]InstanceToggle, 0, 200)
	var mcpIDs []string

	for i := range 200 {
		switch i % 3 {
		case 0:
			prompt := fmt.Sprintf("prompt-%03d", i)
			sub, err := svc.CreateSubagent(admin, SubagentInput{
				Scope: "tenant", Name: fmt.Sprintf("batch-sub-%03d", i), Prompt: &prompt, Mode: domain.ModeOptional,
			})
			require.NoError(t, err)
			toggles200 = append(toggles200, InstanceToggle{Type: domain.CapabilitySubagent, ID: sub.ID, Enabled: &on})
		case 1:
			server, err := svc.CreateMcpServer(admin, McpInput{
				Scope: "tenant", Name: fmt.Sprintf("batch-mcp-%03d", i), Kind: "stdio",
				Stdio: &domain.MCPStdio{Command: "echo"},
			})
			require.NoError(t, err)
			mcpIDs = append(mcpIDs, server.ID)
			toggles200 = append(toggles200, InstanceToggle{Type: domain.CapabilityMCP, ID: server.ID, Enabled: &off})
		case 2:
			content := fmt.Sprintf("instruction-%03d", i)
			inst, err := svc.CreateInstruction(admin, InstructionInput{
				Scope: "tenant", Name: fmt.Sprintf("batch-ins-%03d", i), Content: &content, Mode: domain.ModeDefault,
			})
			require.NoError(t, err)
			toggles200 = append(toggles200, InstanceToggle{Type: domain.CapabilityInstruction, ID: inst.ID, Enabled: &off})
		}
	}

	appliedKeys := make([]string, len(mcpIDs))
	for i, id := range mcpIDs {
		appliedKeys[i] = capKey(domain.CapabilityMCP, id)
	}
	require.NoError(t, db.WithScopeTx(t.Context(), scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `UPDATE agent_instances
			SET policy_generation = 1, capability_sync_revision = 1, capability_applied_grants = $3
			WHERE tenant_id = $1 AND id = $2`, f.tenantA, instanceID, appliedKeys)
		return err
	}))

	countJobs := func() int {
		t.Helper()
		var n int
		require.NoError(t, db.Pool().QueryRow(t.Context(),
			"SELECT count(*) FROM river_job WHERE kind = 'capability_sync' AND args->>'tenant_id' = $1 AND args->>'instance_id' = $2",
			f.tenantA, instanceID).Scan(&n))
		return n
	}

	latestAuditItems := func() []map[string]any {
		t.Helper()
		var raw []byte
		require.NoError(t, db.WithScopeTx(t.Context(), scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(t.Context(),
				`SELECT params_digest FROM audit_logs WHERE tenant_id = $1 AND action = 'setInstanceCapabilities' AND resource_id = $2 ORDER BY created_at DESC, id DESC LIMIT 1`,
				f.tenantA, instanceID).Scan(&raw)
		}))
		var payload struct {
			Items []map[string]any `json:"items"`
		}
		require.NoError(t, json.Unmarshal(raw, &payload))
		return payload.Items
	}

	t.Run("empty_toggles_n0", func(t *testing.T) {
		jobsBefore := countJobs()
		got, err := svc.SetInstance(owner, instanceID, []InstanceToggle{})
		require.NoError(t, err)
		require.Len(t, got.Items, 200)
		require.Equal(t, jobsBefore+1, countJobs())
		items := latestAuditItems()
		require.NotNil(t, items)
		require.Empty(t, items)
	})

	t.Run("single_toggle_n1", func(t *testing.T) {
		jobsBefore := countJobs()
		got, err := svc.SetInstance(owner, instanceID, []InstanceToggle{toggles200[0]})
		require.NoError(t, err)
		require.Equal(t, jobsBefore+1, countJobs())
		byKey := map[string]InstanceCapability{}
		for _, it := range got.Items {
			byKey[capKey(it.Type, it.ID)] = it
		}
		it := byKey[capKey(toggles200[0].Type, toggles200[0].ID)]
		require.True(t, it.Enabled)
		require.True(t, it.MemberSet)
		require.Len(t, latestAuditItems(), 1)
	})

	t.Run("batch_200_mixed_with_revocation_and_delete", func(t *testing.T) {
		jobsBefore := countJobs()
		mixed := append([]InstanceToggle(nil), toggles200...)
		mixed[0] = InstanceToggle{Type: toggles200[0].Type, ID: toggles200[0].ID, Enabled: nil}

		got, err := svc.SetInstance(owner, instanceID, mixed)
		require.NoError(t, err)
		require.Len(t, got.Items, 200)
		require.Equal(t, jobsBefore+1, countJobs())

		byKey := map[string]InstanceCapability{}
		for _, it := range got.Items {
			byKey[capKey(it.Type, it.ID)] = it
		}
		require.False(t, byKey[capKey(mixed[0].Type, mixed[0].ID)].Enabled)
		require.False(t, byKey[capKey(mixed[0].Type, mixed[0].ID)].MemberSet)
		for i := 1; i < len(mixed); i++ {
			it := byKey[capKey(mixed[i].Type, mixed[i].ID)]
			switch i % 3 {
			case 0:
				require.True(t, it.Enabled)
				require.True(t, it.MemberSet)
			case 1, 2:
				require.False(t, it.Enabled)
				require.True(t, it.MemberSet)
			}
		}

		var inst sqlc.AgentInstance
		require.NoError(t, db.WithScope(t.Context(), scope, func(q *sqlc.Queries) error {
			var err error
			inst, err = q.GetInstance(t.Context(), sqlc.GetInstanceParams{TenantID: f.tenantA, ID: instanceID})
			return err
		}))
		require.Equal(t, int64(2), inst.PolicyGeneration)
		require.True(t, inst.CapabilityRevocationPending)
		require.Len(t, latestAuditItems(), 200)
	})

	t.Run("duplicate_keys_last_write_wins_in_pg", func(t *testing.T) {
		dup := []InstanceToggle{
			{Type: toggles200[0].Type, ID: toggles200[0].ID, Enabled: &on},
			{Type: toggles200[0].Type, ID: toggles200[0].ID, Enabled: &off},
			{Type: toggles200[2].Type, ID: toggles200[2].ID, Enabled: &off},
			{Type: toggles200[2].Type, ID: toggles200[2].ID, Enabled: nil},
		}
		got, err := svc.SetInstance(owner, instanceID, dup)
		require.NoError(t, err)
		byKey := map[string]InstanceCapability{}
		for _, it := range got.Items {
			byKey[capKey(it.Type, it.ID)] = it
		}
		first := byKey[capKey(toggles200[0].Type, toggles200[0].ID)]
		require.False(t, first.Enabled)
		require.True(t, first.MemberSet)
		third := byKey[capKey(toggles200[2].Type, toggles200[2].ID)]
		require.True(t, third.Enabled)
		require.False(t, third.MemberSet)
		require.Len(t, latestAuditItems(), 4)
	})

	t.Run("invalid_toggle_fails_without_persisting_earlier_items", func(t *testing.T) {
		jobsBefore := countJobs()
		beforeList, err := svc.ListInstance(owner, instanceID)
		require.NoError(t, err)

		_, err = svc.SetInstance(owner, instanceID, []InstanceToggle{
			{Type: toggles200[0].Type, ID: toggles200[0].ID, Enabled: &on},
			{Type: domain.CapabilitySkill, ID: "skl_nonexistent", Enabled: &on},
		})
		require.Error(t, err)
		var ae *errs.Error
		require.ErrorAs(t, err, &ae)
		require.Equal(t, errs.CodeInvalidArgument, ae.Code)
		require.Equal(t, jobsBefore, countJobs())

		afterList, err := svc.ListInstance(owner, instanceID)
		require.NoError(t, err)
		require.Equal(t, beforeList, afterList)
	})
}
