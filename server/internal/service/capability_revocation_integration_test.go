//go:build integration

package service

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestManagedMCPRevocationBeforeDelivery(t *testing.T) {
	db, f, instance := seedT3PolicyInstance(t)
	ctx := tenantUserCtx(t.Context(), f.tenantA, f.adminA, authz.TenantAdmin)
	scope := store.Scope{TenantID: f.tenantA}
	rec := audit.NewRecorder(clock.Real{})
	box := newTestSecretBox(t)
	service := NewCapabilityService(db, rec, box, nil, nil)
	secrets := NewSecretService(db, rec, box)
	syncer := &recordingSyncer{}
	secrets.SetInstanceSyncer(syncer)
	service.SetSyncer(syncer)
	name, env, value := "managed", "MANAGED_ENV", "initial"
	secret, err := secrets.Create(ctx, SecretInput{Scope: "tenant", Type: "env", Name: &name, EnvName: &env, Value: &value})
	require.NoError(t, err)
	server, err := service.CreateMcpServer(ctx, McpInput{Scope: "tenant", Name: "managed", Kind: "stdio", Stdio: &domain.MCPStdio{
		Command: "example", Env: []domain.MCPValue{{Name: env, SecretID: secret.ID}},
	}})
	require.NoError(t, err)
	read := func() (out sqlc.AgentInstance) {
		t.Helper()
		require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var err error
			out, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantA, ID: instance})
			return err
		}))
		return out
	}
	require.NoError(t, db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE agent_instances SET policy_generation = 1, pinned = true WHERE tenant_id = $1 AND id = $2", f.tenantA, instance)
		return err
	}))
	payload, err := service.InstancePayloadWithReadiness(ctx, read(), true, domain.SecretDeliveryReadiness{UserIsolation: true, SecretInjectionReady: true})
	require.NoError(t, err)
	require.Len(t, payload.MCP, 1)
	require.Len(t, payload.MCP[0].Env, 1)
	require.NoError(t, db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE agent_instances SET capability_sync_revision = capability_desired_revision, capability_applied_grants = capability_desired_grants WHERE tenant_id = $1 AND id = $2", f.tenantA, instance)
		return err
	}))
	_, err = service.CreateMcpServer(ctx, McpInput{Scope: "tenant", Name: "addition", Kind: "stdio", Stdio: &domain.MCPStdio{Command: "another"}})
	require.NoError(t, err)
	require.False(t, read().PolicyRemotePending)
	t.Run("secret access scope", func(t *testing.T) {
		other, foreign := ids.New(ids.Project), ids.New(ids.Project)
		require.NoError(t, db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			for tenant, project := range map[string]string{f.tenantA: other, f.tenantB: foreign} {
				if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{
					TenantID: tenant, ID: project, Name: "Other", Slug: "other",
				}); err != nil {
					return err
				}
			}
			return nil
		}))
		setAllowed := func(projects ...string) error {
			_, err := secrets.Update(ctx, secret.ID, SecretInput{AllowedProjectIDs: &projects})
			return err
		}
		before := read()
		baseline, err := service.InstancePayloadWithReadiness(ctx, before, true, domain.SecretDeliveryReadiness{UserIsolation: true, SecretInjectionReady: true})
		require.NoError(t, err)
		require.Error(t, setAllowed(foreign))
		foreignCtx := tenantUserCtx(t.Context(), f.tenantB, f.adminB, authz.TenantAdmin)
		_, err = secrets.Update(foreignCtx, secret.ID, SecretInput{AllowedProjectIDs: &[]string{foreign}})
		require.Error(t, err)
		require.NoError(t, setAllowed(f.projectA))
		require.NoError(t, setAllowed(other, f.projectA))
		require.NoError(t, setAllowed())
		current, err := service.InstancePayloadWithReadiness(ctx, read(), true, domain.SecretDeliveryReadiness{UserIsolation: true, SecretInjectionReady: true})
		require.NoError(t, err)
		require.Equal(t, baseline.Revision, current.Revision)
		require.Equal(t, before.PolicyGeneration, read().PolicyGeneration)
		require.False(t, read().CapabilityRevocationPending)
		require.NoError(t, setAllowed(other))
		blocked := read()
		require.Equal(t, before.PolicyGeneration+1, blocked.PolicyGeneration)
		require.True(t, blocked.CapabilityRevocationPending)
		require.True(t, blocked.PolicyRemotePending)
		require.NoError(t, setAllowed(other, f.projectA))
		require.True(t, read().CapabilityRevocationPending)
		require.Equal(t, blocked.PolicyGeneration, read().PolicyGeneration)
	})
	t.Run("secret rotation", func(t *testing.T) {
		before := syncer.calls.Load()
		generation := read().PolicyGeneration
		value = "replacement"
		_, err := secrets.Update(ctx, secret.ID, SecretInput{Value: &value})
		require.NoError(t, err)
		require.True(t, read().PolicyRemotePending)
		require.Greater(t, read().PolicyGeneration, generation)
		require.Greater(t, syncer.calls.Load(), before)
	})
	t.Run("project restriction", func(t *testing.T) {
		before := read().PolicyGeneration
		_, err := service.SetAssignment(ctx, AssignmentInput{ProjectID: f.projectA, ID: server.ID, Type: domain.CapabilityMCP, Mode: domain.ModeDisabled})
		require.NoError(t, err)
		require.Greater(t, read().PolicyGeneration, before)
		require.True(t, read().PolicyRemotePending)
	})
	t.Run("removal", func(t *testing.T) {
		before := read().PolicyGeneration
		require.NoError(t, service.DeleteMcpServer(ctx, server.ID))
		after := read()
		require.True(t, after.PolicyRemotePending)
		require.Greater(t, after.PolicyGeneration, before)
		require.Equal(t, payload.Revision, after.CapabilitySyncRevision)
	})
}

type capabilitySnapshotStore struct {
	*store.Store
	restrict func() error
}

func (s *capabilitySnapshotStore) WithScope(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	return s.Store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if s.restrict != nil {
			if err := s.restrict(); err != nil {
				return err
			}
			s.restrict = nil
		}
		return fn(q)
	})
}

func TestManagedMCPFirstDeliveryAfterRestriction(t *testing.T) {
	db, f, id := seedT3PolicyInstance(t)
	ctx := tenantUserCtx(t.Context(), f.tenantA, f.adminA, authz.TenantAdmin)
	scope := store.Scope{TenantID: f.tenantA}
	snapshot := &capabilitySnapshotStore{Store: db}
	svc := NewCapabilityService(snapshot, audit.NewRecorder(clock.Real{}), newTestSecretBox(t), nil, nil)
	server, err := svc.CreateMcpServer(ctx, McpInput{
		Scope: "tenant", Name: "starting", Kind: "stdio",
		Stdio: &domain.MCPStdio{Command: "example"},
	})
	require.NoError(t, err)
	var inst sqlc.AgentInstance
	require.NoError(t, db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "UPDATE agent_instances SET state='starting', policy_generation=1 WHERE tenant_id=$1 AND id=$2", f.tenantA, id); err != nil {
			return err
		}
		var err error
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantA, ID: id})
		return err
	}))
	snapshot.restrict = func() error {
		_, err := svc.SetAssignment(ctx, AssignmentInput{ProjectID: f.projectA, Type: domain.CapabilityMCP, ID: server.ID, Mode: domain.ModeDisabled})
		return err
	}
	delivered, err := svc.InstancePayloadWithReadiness(ctx, inst, true, domain.SecretDeliveryReadiness{})
	require.NoError(t, err)
	require.Nil(t, snapshot.restrict)
	require.Empty(t, delivered.MCP)
}

func TestManagedMCPRevocationReplayAndRollback(t *testing.T) {
	db, f, id := seedT3PolicyInstance(t)
	ctx := tenantUserCtx(t.Context(), f.tenantA, f.adminA, authz.TenantAdmin)
	owner := tenantUserCtx(t.Context(), f.tenantA, f.memberA, authz.Member)
	scope := store.Scope{TenantID: f.tenantA}
	svc := NewCapabilityService(db, audit.NewRecorder(clock.Real{}), newTestSecretBox(t), nil, nil)
	server, err := svc.CreateMcpServer(ctx, McpInput{
		Scope: "tenant", Name: "tools", Kind: "stdio",
		Stdio: &domain.MCPStdio{Command: "example"},
	})
	require.NoError(t, err)
	key := capKey(domain.CapabilityMCP, server.ID)
	require.NoError(t, db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET policy_generation=1, capability_sync_revision=1,
			capability_applied_grants=$3 WHERE tenant_id=$1 AND id=$2`, f.tenantA, id, []string{key})
		return err
	}))
	check := func(generation int64) {
		t.Helper()
		var got sqlc.AgentInstance
		require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var err error
			got, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantA, ID: id})
			return err
		}))
		require.Equal(t, generation, got.PolicyGeneration)
		require.Equal(t, generation != 1, got.PolicyRemotePending)
		require.Equal(t, generation != 1, got.CapabilityRevocationPending)
	}
	assign := func(mode string) error {
		_, err := svc.SetAssignment(ctx, AssignmentInput{ProjectID: f.projectA, Type: domain.CapabilityMCP, ID: server.ID, Mode: mode})
		return err
	}
	set := func(enabled *bool) error {
		_, err := svc.SetInstance(owner, id, []InstanceToggle{{ID: server.ID, Type: domain.CapabilityMCP, Enabled: enabled}})
		return err
	}
	on, off := true, false
	require.NoError(t, set(&on))
	require.NoError(t, assign(domain.ModeOptional))
	check(1)
	require.NoError(t, set(nil))
	check(2)
	require.NoError(t, set(&on))
	check(2)
	var writers errgroup.Group
	for range 4 {
		writers.Go(func() error { return set(&off) })
	}
	require.NoError(t, writers.Wait())
	check(3)
	require.NoError(t, set(&on))
	queue, err := lifecycle.NewInsertOnlyQueue(db.Pool(), slog.Default())
	require.NoError(t, err)
	rejected := errors.New("sync failed")
	svc.SetSyncer(&policyQueueProbe{queue: queue, err: rejected})
	require.ErrorIs(t, assign(domain.ModeDisabled), rejected)
	check(3)
	var jobs int
	require.NoError(t, db.Pool().QueryRow(ctx, "SELECT count(*) FROM river_job WHERE kind='capability_sync' AND args->>'tenant_id'=$1", f.tenantA).Scan(&jobs))
	require.Zero(t, jobs)
	svc.SetSyncer(queue)
	for range 4 {
		writers.Go(func() error { return assign(domain.ModeDisabled) })
	}
	require.NoError(t, writers.Wait())
	check(4)
	require.NoError(t, assign(domain.ModeInherit))
	check(4)
}
