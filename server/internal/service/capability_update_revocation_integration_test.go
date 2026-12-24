//go:build integration

package service

import (
	"errors"
	"log/slog"
	"math"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCapabilityUpdateRevocation(t *testing.T) {
	db, f, instance := seedT3PolicyInstance(t)
	ctx := tenantUserCtx(t.Context(), f.tenantA, f.adminA, authz.TenantAdmin)
	scope := store.Scope{TenantID: f.tenantA}
	rec := audit.NewRecorder(clock.Real{})
	box := newTestSecretBox(t)
	svc := NewCapabilityService(db, rec, box, nil, nil)
	queue, err := lifecycle.NewInsertOnlyQueue(db.Pool(), slog.Default())
	require.NoError(t, err)
	syncer := &policyQueueProbe{queue: queue}

	server, err := svc.CreateMcpServer(ctx, McpInput{
		Scope: "project", ProjectID: f.projectA, Name: "managed", Kind: "stdio",
		Stdio: &domain.MCPStdio{Command: "example"},
	})
	require.NoError(t, err)
	plugin, err := svc.CreateAgentPlugin(ctx, PluginInput{Name: "managed-plugin", Agent: "codex"})
	require.NoError(t, err)
	version := func(v string) string {
		t.Helper()
		files := capability.Files{".codex-plugin/plugin.json": {Data: []byte(`{"name":"managed-plugin","version":"` + v + `"}`)}}
		data, _, err := files.Zip()
		require.NoError(t, err)
		row, err := svc.CreateAgentPluginVersion(ctx, plugin.ID, PackageInput{Zip: data})
		require.NoError(t, err)
		return row.ID
	}
	first, second := version("1.0.0"), version("2.0.0")
	secrets := NewSecretService(db, rec, box)
	makeRef := func(name string) PluginSecretRef {
		t.Helper()
		value := "test-value"
		s, err := secrets.Create(ctx, SecretInput{Scope: "tenant", Type: "env", Name: &name, EnvName: &name, Value: &value})
		require.NoError(t, err)
		return PluginSecretRef{EnvName: name, SecretID: s.ID}
	}
	one, two := makeRef("FIRST_ENV"), makeRef("SECOND_ENV")
	mcpKey, pluginKey := capKey(domain.CapabilityMCP, server.ID), capKey(domain.CapabilityPlugin, plugin.ID)
	apply := func(keys ...string) {
		t.Helper()
		require.NoError(t, db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET policy_generation = 1, pinned = true,
			    policy_remote_pending = false, capability_revocation_pending = false,
			    capability_sync_revision = 1, capability_applied_grants = $3
			    WHERE tenant_id = $1 AND id = $2`, f.tenantA, instance, keys)
			return err
		}))
	}
	check := func(generation int64) {
		t.Helper()
		require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			row, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantA, ID: instance})
			if err != nil {
				return err
			}
			assert.Equal(t, generation, row.PolicyGeneration)
			assert.Equal(t, generation > 1, row.PolicyRemotePending)
			assert.Equal(t, generation > 1, row.CapabilityRevocationPending)
			assert.Equal(t, int64(1), row.CapabilitySyncRevision)
			return nil
		}))
	}
	svc.SetSyncer(syncer)
	apply(mcpKey, pluginKey)
	desc := "description"
	_, err = svc.UpdateMcpServer(ctx, server.ID, McpInput{Description: &desc, Stdio: &domain.MCPStdio{Command: "example"}})
	require.NoError(t, err)
	_, err = svc.ApproveAgentPluginVersion(ctx, plugin.ID, first, nil)
	require.NoError(t, err)
	_, err = svc.ApproveAgentPluginVersion(ctx, plugin.ID, first, nil)
	require.NoError(t, err)
	_, err = svc.UpdateAgentPlugin(ctx, plugin.ID, PluginInput{Description: &desc, SecretRefs: &[]PluginSecretRef{one, two}})
	require.NoError(t, err)
	_, err = svc.UpdateAgentPlugin(ctx, plugin.ID, PluginInput{SecretRefs: &[]PluginSecretRef{two, one}})
	require.NoError(t, err)
	check(1)

	countWrites := func() [2]int {
		t.Helper()
		var counts [2]int
		require.NoError(t, db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM audit_logs WHERE tenant_id=$1 AND resource_id=$2 AND action='updateMcpServer'),
				(SELECT count(*) FROM river_job WHERE kind='capability_sync' AND args->>'tenant_id'=$1)`, f.tenantA, server.ID).Scan(&counts[0], &counts[1])
		}))
		return counts
	}
	before := countWrites()
	require.Equal(t, [2]int{1, 5}, before)
	syncer.err = errors.New("test enqueue failure")
	restrict := McpInput{Agents: &[]string{"codex"}}
	_, err = svc.UpdateMcpServer(ctx, server.ID, restrict)
	require.ErrorIs(t, err, syncer.err)
	syncer.err = nil
	require.Equal(t, before, countWrites())
	current, err := svc.GetMcpServer(ctx, server.ID)
	require.NoError(t, err)
	require.Empty(t, current.ApplicableAgents)
	check(1)

	require.NoError(t, db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE agent_instances SET policy_generation=$3 WHERE tenant_id=$1 AND id=$2", f.tenantA, instance, int64(math.MaxInt64))
		return err
	}))
	_, err = svc.ApproveAgentPluginVersion(ctx, plugin.ID, second, nil)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	require.Equal(t, "22003", pgErr.Code)
	currentPlugin, err := svc.GetAgentPlugin(ctx, plugin.ID)
	require.NoError(t, err)
	require.Equal(t, int32(1), currentPlugin.CurrentVersion)
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		v, err := q.GetAgentPluginVersion(ctx, sqlc.GetAgentPluginVersionParams{TenantID: f.tenantA, PluginID: plugin.ID, ID: second})
		if err == nil {
			assert.False(t, v.ApprovedAt.Valid)
		}
		return err
	}))
	require.Equal(t, before, countWrites())
	apply(mcpKey, pluginKey)

	concurrent := func(write func() error) {
		t.Helper()
		var writers errgroup.Group
		for range 4 {
			writers.Go(write)
		}
		require.NoError(t, writers.Wait())
	}
	concurrent(func() error {
		_, err := svc.UpdateMcpServer(ctx, server.ID, restrict)
		return err
	})
	check(2)
	apply(mcpKey)
	_, err = svc.UpdateMcpServer(ctx, server.ID, McpInput{Agents: &[]string{"codex", "claude-code"}})
	require.NoError(t, err)
	_, err = svc.ApproveAgentPluginVersion(ctx, plugin.ID, second, nil)
	require.NoError(t, err)
	check(1)
	_, err = svc.UpdateMcpServer(ctx, server.ID, McpInput{DisabledTools: &[]string{"write"}})
	require.NoError(t, err)
	check(2)
	apply(mcpKey)
	_, err = svc.UpdateMcpServer(ctx, server.ID, McpInput{DisabledTools: &[]string{}})
	require.NoError(t, err)
	check(1)
	_, err = svc.UpdateMcpServer(ctx, server.ID, McpInput{Stdio: &domain.MCPStdio{Command: "replacement"}})
	require.NoError(t, err)
	check(2)

	apply(pluginKey)
	disabled := domain.CapabilityDisabled
	_, err = svc.UpdateMcpServer(ctx, server.ID, McpInput{Status: &disabled})
	require.NoError(t, err)
	check(1)
	concurrent(func() error {
		_, err := svc.ApproveAgentPluginVersion(ctx, plugin.ID, first, nil)
		return err
	})
	check(2)
	one.SecretID, two.SecretID = two.SecretID, one.SecretID
	_, err = svc.UpdateAgentPlugin(ctx, plugin.ID, PluginInput{SecretRefs: &[]PluginSecretRef{one, two}})
	require.NoError(t, err)
	check(3)
	_, err = svc.UpdateAgentPlugin(ctx, plugin.ID, PluginInput{SecretRefs: &[]PluginSecretRef{one}})
	require.NoError(t, err)
	check(4)
	_, err = svc.UpdateAgentPlugin(ctx, plugin.ID, PluginInput{Status: &disabled})
	require.NoError(t, err)
	check(5)

	other := ids.New(ids.Project)
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		_, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: other, TenantID: f.tenantA, Name: "other", Slug: "other", CreatedBy: text(f.adminA)})
		return err
	}))
	unrelated, err := svc.CreateMcpServer(ctx, McpInput{
		Scope: "project", ProjectID: other, Name: "unrelated", Kind: "stdio", Stdio: &domain.MCPStdio{Command: "example"},
	})
	require.NoError(t, err)
	apply()
	_, err = svc.UpdateMcpServer(ctx, unrelated.ID, McpInput{Status: &disabled})
	require.NoError(t, err)
	check(1)

	remote := &domain.MCPRemote{
		URL: "https://example.com/tools", Transport: "streamable_http",
		Headers: []domain.MCPValue{{Name: "Authorization", SecretID: one.SecretID}},
	}
	direct, err := svc.CreateMcpServer(ctx, McpInput{Scope: "tenant", Name: "direct", Kind: "remote", Remote: remote})
	require.NoError(t, err)
	apply(pluginKey)
	require.NoError(t, db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state='starting', capability_desired_grants=$3,
			capability_desired_revision=2, capability_desired_digest=$4 WHERE tenant_id=$1 AND id=$2`,
			f.tenantA, instance, []string{capKey(domain.CapabilityMCP, direct.ID)}, make([]byte, 32))
		return err
	}))
	remote.Headers[0].Name = "authorization"
	saved, err := svc.UpdateMcpServerConfig(ctx, direct.ID, McpInput{Remote: remote, ExpectedConfigVersion: &direct.ConfigVersion})
	require.NoError(t, err)
	check(1)
	remote.Headers[0].SecretID = two.SecretID
	_, err = svc.UpdateMcpServerConfig(ctx, direct.ID, McpInput{Remote: remote, ExpectedConfigVersion: &saved.ConfigVersion})
	require.NoError(t, err)
	check(2)
	blocked := domain.CapabilityBlocked
	_, err = svc.UpdateMcpServer(ctx, direct.ID, McpInput{Status: &blocked})
	require.NoError(t, err)
	check(3)
}
