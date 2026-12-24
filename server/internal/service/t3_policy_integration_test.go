//go:build integration

package service

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type policyQueueProbe struct {
	queue *lifecycle.Queue
	err   error
}

func (s *policyQueueProbe) EnqueueCapabilitySync(ctx context.Context, tx pgx.Tx, tenantID, instanceID string) error {
	if tenantID == "" || instanceID != "" || tx == nil {
		return errors.New("policy sync requires the tenant-wide write transaction")
	}
	var stale bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM agent_instances WHERE tenant_id=$1 AND policy_generation=0)", tenantID).Scan(&stale); err != nil {
		return err
	}
	if stale {
		return errors.New("policy sync enqueued before generation was advanced")
	}
	if err := s.queue.EnqueueCapabilitySync(ctx, tx, tenantID, instanceID); err != nil {
		return err
	}
	return s.err
}

func seedT3PolicyInstance(t *testing.T) (*store.Store, providerPolicyFixture, string) {
	t.Helper()
	db := openRuntimeRegistrationTestStore(t)
	f := seedProviderPolicyFixture(t, db)
	instID := ids.New(ids.Instance)
	runtimeID := ids.New(ids.RuntimeVersion)
	targetID := ids.New(ids.Target)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	platform := store.Scope{Platform: true}
	require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
		const image = "registry.example.com/opengent/runtime@sha256:1111111111111111111111111111111111111111111111111111111111111111"
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status)
			VALUES ($1,'v1.0.0',$2,'1.0.0','1.0.0','published')`, runtimeID, image); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1,$2,'policy','docker')", targetID, f.tenantA); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image,target_id)
			VALUES ($1,$2,$3,$4,'policy-test','running','running','standard',1000,1073741824,10737418240,$5,$6,$7)`,
			instID, f.tenantA, f.projectA, f.memberA, runtimeID, image, targetID)
		return err
	}))
	return db, f, instID
}

func TestT3PolicyConcurrentWritersAndReactivation(t *testing.T) {
	db, f, instID := seedT3PolicyInstance(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	platform := store.Scope{Platform: true}
	svc := NewT3PolicyService(db, audit.NewRecorder(clock.Real{}))
	svc.SetPolicyRuntime(nil, true)
	queue, err := lifecycle.NewInsertOnlyQueue(db.Pool(), slog.Default())
	require.NoError(t, err)
	syncer := &policyQueueProbe{queue: queue}
	svc.SetInstanceSyncer(syncer)
	platformCtx, done := context.WithTimeout(t3HumanCtx(f.adminA, true, "", ""), 15*time.Second)
	defer done()
	adminCtx := tenantUserCtx(ctx, f.tenantA, f.adminA, authz.TenantAdmin)
	setStatus := func(status string) {
		t.Helper()
		require.NoError(t, db.WithScopeTx(ctx, platform, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE tenants SET status=$1 WHERE id=$2`, status, f.tenantA)
			return err
		}))
	}
	updatePlatform := func(clients ...string) error {
		_, err := svc.UpdatePlatformPolicy(platformCtx, UpdatePlatformT3PolicyInput{AllowedClients: &clients})
		return err
	}
	check := func(generation int64, remote bool) {
		t.Helper()
		require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: f.tenantA, ReadOnly: true}, func(q *sqlc.Queries) error {
			inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantA, ID: instID})
			if err != nil {
				return err
			}
			assert.Equal(t, generation, inst.PolicyGeneration)
			assert.True(t, inst.PolicyRemotePending)
			assert.True(t, inst.PolicyRestartRequiredAt.Valid)
			assert.True(t, hasErrCode(checkInstanceRemotePolicy(ctx, q, f.tenantA, true), errs.CodeT3PolicyBlocked))
			assert.Equal(t, remote, checkInstanceRemotePolicy(ctx, q, f.tenantA, false) == nil)
			if !remote {
				return nil
			}
			inst.T3MigrationConfigSeq, inst.T3MigrationObservedRunOpID = 1, "run_1"
			st := &runtimeagent.StatusResponse{CredentialProxy: runtimeagent.CredentialProxyReady, ModelGateway: true, ProviderHotReload: true, Manifest: &domain.RuntimeManifest{CLIs: map[string]string{"codex": "1", "claude-code": "1"}}}
			eff := domain.ResolveEffectiveT3Policy(domain.DefaultPlatformT3Policy(), domain.DefaultTenantT3Policy())
			ex, err := svc.projectInstancePolicy(ctx, q, inst, eff, st)
			if err != nil {
				return err
			}
			if !assert.NotNil(t, ex.ManagedProjection) {
				return nil
			}
			assert.Len(t, ex.ManagedProjection.Providers, 2)
			for _, p := range ex.ManagedProjection.Providers {
				assert.NotEmpty(t, p.Models)
			}
			return nil
		}))
	}
	var writers errgroup.Group
	writers.Go(func() error { return updatePlatform("local-browser") })
	writers.Go(func() error {
		name := "Policy team"
		_, err := svc.UpdateTenantPolicy(adminCtx, UpdateTenantT3PolicyInput{Organization: &name})
		return err
	})
	require.NoError(t, writers.Wait())
	check(2, false)
	setStatus("suspended")
	require.NoError(t, updatePlatform("local-browser", "remote"))
	setStatus("active")
	require.NoError(t, updatePlatform("local-browser", "remote"))
	check(3, true)
	checkJobs := func() {
		t.Helper()
		var tenantA, tenantB int
		err := db.Pool().QueryRow(ctx, `SELECT count(*) FILTER (WHERE args->>'tenant_id'=$1),
			count(*) FILTER (WHERE args->>'tenant_id'=$2) FROM river_job
			WHERE kind='capability_sync' AND coalesce(args->>'instance_id','')='' `, f.tenantA, f.tenantB).Scan(&tenantA, &tenantB)
		require.NoError(t, err)
		require.Equal(t, 3, tenantA)
		require.Equal(t, 2, tenantB)
	}
	checkJobs()
	syncer.err = errors.New("queue unavailable")
	require.ErrorIs(t, updatePlatform("local-browser"), syncer.err)
	check(3, true)
	name := "rolled back"
	_, err = svc.UpdateTenantPolicy(adminCtx, UpdateTenantT3PolicyInput{Organization: &name})
	require.ErrorIs(t, err, syncer.err)
	view, err := svc.GetTenantPolicy(adminCtx)
	require.NoError(t, err)
	require.Equal(t, "Policy team", view.Organization)
	check(3, true)
	checkJobs()

	syncer.err = nil
	require.NoError(t, db.WithScope(ctx, platform, func(q *sqlc.Queries) error {
		_, err := q.SetTenantT3Policy(ctx, sqlc.SetTenantT3PolicyParams{ID: f.tenantA, T3Policy: []byte(`{"allowed_clients":["desktop"]}`)})
		return err
	}))
	require.NoError(t, updatePlatform("local-browser", "remote", "desktop"))
	_, err = svc.EffectivePolicyJSON(ctx, f.tenantA)
	require.True(t, hasErrCode(err, errs.CodeT3PolicyBlocked))
	_, err = svc.UpdateTenantPolicy(adminCtx, UpdateTenantT3PolicyInput{AllowedClients: &[]string{}})
	require.NoError(t, err)
	check(5, true)
	var jobs int
	require.NoError(t, db.Pool().QueryRow(ctx, "SELECT count(*) FROM river_job WHERE kind='capability_sync' AND args->>'tenant_id'=$1", f.tenantA).Scan(&jobs))
	require.Equal(t, 5, jobs)
}

func TestT3PolicyReadyDigestReconciliation(t *testing.T) {
	db, f, id := seedT3PolicyInstance(t)
	ctx := t.Context()
	svc := NewT3PolicyService(db, audit.NewRecorder(clock.Real{}))
	st := runtimeagent.StatusResponse{
		ManagedPolicy: true, CredentialProxy: runtimeagent.CredentialProxyReady,
		Manifest: &domain.RuntimeManifest{CLIs: map[string]string{"codex": "1"}},
	}
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET policy_generation=2, t3_migration_config_seq=3,
			t3_migration_observed_run_op_id='run_ready' WHERE tenant_id=$1 AND id=$2`, f.tenantA, id)
		if err != nil {
			return err
		}
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: f.tenantA, ID: id})
		if err != nil {
			return err
		}
		policy, err := effectivePolicyForTenant(ctx, q, f.tenantA)
		if err != nil {
			return err
		}
		projection, err := svc.projectInstancePolicy(ctx, q, inst, policy, &st)
		if err != nil {
			return err
		}
		want := projection.ManagedPolicyDigest()
		assert.NotEmpty(t, want)
		other := strings.Repeat("a", 64)
		for _, tc := range []struct {
			desired, applied string
			marked, mismatch bool
		}{
			{"", want, false, false},
			{"", other, false, true},
			{want, other, false, true},
			{want, want, true, false},
		} {
			st.ManagedPolicyDigest = tc.applied
			before, err := q.SetInstanceManagedPolicyState(ctx, sqlc.SetInstanceManagedPolicyStateParams{
				TenantID: f.tenantA, ID: id, DesiredDigest: tc.desired, AppliedDigest: tc.applied,
				MarkRestartRequired: tc.marked, ClearRestartRequired: !tc.marked,
			})
			if err != nil {
				return err
			}
			got, err := svc.ReconcileReadyPolicy(ctx, q, before, st)
			if err != nil {
				return err
			}
			assert.Equal(t, want, got.DesiredManagedPolicyDigest)
			assert.Equal(t, tc.applied, got.AppliedManagedPolicyDigest)
			assert.Equal(t, tc.mismatch, got.PolicyRestartRequiredAt.Valid)
			repeated, err := svc.ReconcileReadyPolicy(ctx, q, got, st)
			if err != nil {
				return err
			}
			assert.Equal(t, got, repeated)
		}
		var recorded int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id=$1 AND resource_id=$2
			AND action='reconcileInstancePolicyDigest'`, f.tenantA, id).Scan(&recorded); err != nil {
			return err
		}
		assert.Equal(t, 4, recorded)
		return nil
	}))
}

func TestT3PolicyPreviewOwnerObservation(t *testing.T) {
	db, f, instID := seedT3PolicyInstance(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	sc := store.Scope{TenantID: f.tenantA}
	require.NoError(t, db.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		_, err := q.CreateAuthSession(ctx, sqlc.CreateAuthSessionParams{
			ID: "ses_" + f.memberA, FamilyID: "ses_" + f.memberA, UserID: f.memberA,
			RefreshTokenHash: "test-only-hash", ExpiresAt: ts(time.Now().Add(time.Hour)),
		})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE agent_instances SET runtime_run_op_id='op_8',
			t3_migration_observed_run_op_id='op_8', t3_migration_boot_epoch='boot_8',
			t3_migration_config_seq=14, policy_generation=8 WHERE tenant_id=$1 AND id=$2`, f.tenantA, instID)
		return err
	}))

	svc := NewT3PolicyService(db, audit.NewRecorder(clock.Real{}))
	calls := 0
	var duringRead func()
	svc.SetPolicyRuntime(func(_ context.Context, inst sqlc.AgentInstance) (runtimeagent.StatusResponse, error) {
		calls++
		assert.Zero(t, db.Pool().Stat().AcquiredConns(), "preview holds a connection during runtime RPC")
		if duringRead != nil {
			duringRead()
		}
		return runtimeagent.StatusResponse{
			ObservedRunOpID: inst.RuntimeRunOpID.String, DrainRunID: inst.RuntimeRunOpID.String,
			ObservedConfigSeq: inst.T3MigrationConfigSeq, OgInitBootEpoch: inst.T3MigrationBootEpoch,
			ManagedPolicy: true, ProviderHotReload: true, CredentialProxy: runtimeagent.CredentialProxyReady,
			ModelGateway: true, Manifest: &domain.RuntimeManifest{CLIs: map[string]string{"codex": "1", "claude-code": "1"}},
			PolicyReceipt: &domain.PolicyReceipt{
				ProjectionVersion: domain.ManagedProjectionVersion, RunOpID: inst.RuntimeRunOpID.String,
				BootEpoch: inst.T3MigrationBootEpoch, ConfigSeq: inst.T3MigrationConfigSeq,
				PolicyGeneration: inst.PolicyGeneration, CapabilityRevision: inst.CapabilitySyncRevision,
				NormalizedDigest: strings.Repeat("a", 64), Failures: []string{"reload_failed"},
			},
		}, nil
	}, true)
	in := PreviewTenantT3PolicyInput{InstanceID: instID}
	admin := t3HumanCtx(f.adminA, false, f.tenantA, authz.TenantAdmin)
	owner := t3HumanCtx(f.memberA, false, f.tenantA, authz.Member)
	template, err := svc.PreviewTenantPolicy(owner, PreviewTenantT3PolicyInput{})
	require.NoError(t, err)
	require.Equal(t, "template", template.Scope)
	metadata, err := svc.PreviewTenantPolicy(admin, in)
	require.NoError(t, err)
	require.Equal(t, "instance", metadata.Scope)
	require.Equal(t, "unknown", metadata.PolicyApplication.State)
	require.Zero(t, calls)

	live, err := svc.PreviewTenantPolicy(owner, in)
	require.NoError(t, err)
	require.Equal(t, 1, calls)
	require.Equal(t, "failed", live.PolicyApplication.State)
	require.NotEqual(t, metadata.EffectiveDigest, live.EffectiveDigest)

	duringRead = func() {
		require.NoError(t, db.WithScopeTx(ctx, sc, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET policy_generation=policy_generation+1,
				policy_remote_pending=true, desired_managed_policy_digest='new'
				WHERE tenant_id=$1 AND id=$2`, f.tenantA, instID)
			return err
		}))
	}
	updated, err := svc.PreviewTenantPolicy(owner, in)
	require.NoError(t, err)
	require.Equal(t, 2, calls)
	require.Equal(t, "new", updated.DesiredDigest)
	require.Equal(t, "pending", updated.PolicyApplication.State)
	require.Equal(t, metadata.EffectiveDigest, updated.EffectiveDigest)

	duringRead = func() {
		require.NoError(t, db.WithScopeTx(ctx, sc, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `DELETE FROM project_members WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3`,
				f.tenantA, f.projectA, f.memberA)
			return err
		}))
	}
	denied, err := svc.PreviewTenantPolicy(owner, in)
	require.True(t, hasErrCode(err, errs.CodePermissionDenied), "%v", err)
	require.Empty(t, denied)
	require.Equal(t, 3, calls)
	_, err = svc.PreviewTenantPolicy(owner, in)
	require.True(t, hasErrCode(err, errs.CodePermissionDenied), "%v", err)
	require.Equal(t, 3, calls)

	var adminAudits, ownerAudits int
	require.NoError(t, db.WithScopeTx(ctx, sc, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE actor_id=$3), count(*) FILTER (WHERE actor_id=$4)
			FROM audit_logs WHERE tenant_id=$1 AND resource_id=$2 AND action='previewTenantT3Policy'`,
			f.tenantA, instID, f.adminA, f.memberA).Scan(&adminAudits, &ownerAudits)
	}))
	require.Equal(t, 1, adminAudits)
	require.Equal(t, 2, ownerAudits)
}
