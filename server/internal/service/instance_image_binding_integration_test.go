//go:build integration

package service

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func TestInstanceImageBindingGC(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	tenantID, project, owner := seedVerificationFixture(t, db)
	scope := store.Scope{TenantID: tenantID}
	logger := slog.New(slog.DiscardHandler)
	rec := audit.NewRecorder(clock.Real{})
	controller := lifecycle.NewController(lifecycle.Options{Store: db, Audit: rec, Logger: logger})
	queue, _, err := lifecycle.NewQueue(db.Pool(), controller, 0, logger)
	require.NoError(t, err)
	svc := NewInstanceService(db, rec, clock.Real{}, queue, ConnectOptions{})
	svc.EnableSnapshots()
	rt, target := ids.New(ids.RuntimeVersion), ids.New(ids.Target)
	require.NoError(t, db.WithScopeTx(t.Context(), scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		ctx := t.Context()
		require.NoError(t, seedInstanceClasses(ctx, q, tenantID))
		_, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default)
			VALUES ($1, 'rt-1.0.0', $2, '1.0.0', 'published', true)`, rt, "example.org/runtime@sha256:"+strings.Repeat("a", 64))
		require.NoError(t, err)
		_, err = q.CreateTarget(ctx, sqlc.CreateTargetParams{
			ID: target, TenantID: tenantID, Name: "amd", Type: "docker", Labels: []byte("{}"), MinSandboxLevel: "standard", AccessMode: "agent",
		})
		require.NoError(t, err)
		return q.CreateTargetNode(ctx, sqlc.CreateTargetNodeParams{
			ID: ids.New(ids.Node), TenantID: tenantID, TargetID: target, Hostname: "amd", AgentVersion: "test", Arch: "amd64",
		})
	}))

	for _, path := range []string{
		"create", "create-scope", "create-deprecate", "create-republish",
		"recovery", "recovery-republish", "arch", "arch-proof", "schedule", "bind-first",
	} {
		t.Run(path, func(t *testing.T) {
			action, change, _ := strings.Cut(path, "-")
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			ctx = tenant.With(auth.WithIdentity(ctx, auth.Identity{UserID: owner}), tenant.Scope{TenantID: tenantID, Role: authz.TenantAdmin})
			img, old, chosen := ids.New(ids.CustomImage), ids.New(ids.CustomImageBuild), ids.New(ids.CustomImageBuild)
			oldRef := "example.org/arm@sha256:" + strings.Repeat("b", 64)
			newRef := "example.org/amd@sha256:" + strings.Repeat("c", 64)
			var inst sqlc.AgentInstance
			var op sqlc.Operation
			require.NoError(t, db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
				_, err := q.CreateCustomImage(ctx, sqlc.CreateCustomImageParams{
					ID: img, TenantID: tenantID, Key: path, Name: path, AllowedProjectIds: []string{project},
				})
				require.NoError(t, err)
				for _, rev := range []int32{1, 2} {
					_, err = q.CreateCustomImageRevision(ctx, sqlc.CreateCustomImageRevisionParams{
						TenantID: tenantID, CustomImageID: img, Revision: rev, Spec: []byte("{}"), SpecHash: strings.Repeat("d", 64), ApprovalStatus: domain.ApprovalNotRequired,
					})
					require.NoError(t, err)
				}
				_, err = tx.Exec(ctx, `INSERT INTO custom_image_builds
					(id,tenant_id,custom_image_id,revision,runtime_version_id,base_image_ref,platform,trigger,status,image_ref,verification_status,verification_exempt,finished_at,unreferenced_since)
					SELECT b.id,$1,$2,1,r.id,r.image_ref,b.platform,'manual','succeeded',b.ref,'skipped',true,now()-interval '9 days',now()-interval '8 days'
					FROM runtime_versions r CROSS JOIN (VALUES ($3::text,'linux/arm64',$4::text),($5::text,'linux/amd64',$6::text)) b(id,platform,ref)
					WHERE r.id=$7`, tenantID, img, old, oldRef, chosen, newRef, rt)
				require.NoError(t, err)
				_, err = tx.Exec(ctx, `INSERT INTO custom_image_builds
					(id,tenant_id,custom_image_id,revision,runtime_version_id,base_image_ref,platform,trigger,status,image_ref,verification_status,finished_at)
					SELECT b.id || '-' || n,b.tenant_id,b.custom_image_id,2,b.runtime_version_id,b.base_image_ref,b.platform,
						'manual','succeeded','example.org/new@sha256:' || lpad(n::text,64,'0'),'skipped',now()
					FROM custom_image_builds b CROSS JOIN generate_series(1,3) n WHERE b.id=$1`, chosen)
				require.NoError(t, err)
				if action == "create" || action == "recovery" {
					_, err = q.PublishCustomImage(ctx, sqlc.PublishCustomImageParams{
						TenantID: tenantID, ID: img, Revision: pgtype.Int4{Int32: 1, Valid: true},
					})
					require.NoError(t, err)
				}
				if action == "create" {
					return nil
				}
				targetID := text(target)
				if path == "schedule" {
					targetID = pgtype.Text{}
				}
				inst, err = q.CreateInstance(ctx, sqlc.CreateInstanceParams{
					ID: ids.New(ids.Instance), TenantID: tenantID, ProjectID: project, OwnerID: owner, Name: path, TargetID: targetID,
					InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30, SandboxLevel: "standard",
					RuntimeVersionID: rt, Image: oldRef, CustomImageID: text(img), CustomImageBuildID: text(old),
				})
				require.NoError(t, err)
				if path == "schedule" {
					_, err = tx.Exec(ctx, `UPDATE target_nodes SET last_heartbeat_at=now(),firewall_healthy=true,firewall_status='healthy',
						capacity='{"cpu_millis":8000,"memory_bytes":17179869184}' WHERE tenant_id=$1 AND target_id=$2`, tenantID, target)
					require.NoError(t, err)
					op, _, err = lifecycle.Begin(ctx, q, tx, queue, inst, lifecycle.OpCreate, domain.StatePending, lifecycle.Actor{UserID: owner}, "")
					return err
				}
				if action != "recovery" {
					return nil
				}
				_, err = q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{TenantID: tenantID, ID: inst.ID, State: string(domain.StateStopped)})
				require.NoError(t, err)
				snap, err := q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{
					ID: ids.New(ids.Snapshot), TenantID: tenantID, ProjectID: project, InstanceID: inst.ID, OwnerID: owner,
					Type: SnapshotPreRebuild, ObjectKey: "recovery", RuntimeVersionID: text(rt),
				})
				require.NoError(t, err)
				_, err = q.CompleteSnapshot(ctx, sqlc.CompleteSnapshotParams{TenantID: tenantID, ID: snap.ID, SizeBytes: 10, Segments: 1})
				require.NoError(t, err)
				return lifecycle.PinRecovery(ctx, q, inst, snap.ID, pgtype.Text{})
			}))
			if path == "bind-first" {
				checkArchBindingBeforeGC(ctx, t, db, inst, chosen, newRef)
				return
			}
			bind := func() error {
				switch action {
				case "schedule":
					return controller.Advance(ctx, tenantID, op.ID)
				case "create":
					_, err := svc.Create(ctx, CreateInstanceInput{Name: path, ProjectID: project, TargetID: target, CustomImageID: img, InstanceClass: "standard-2c4g"})
					return err
				case "recovery":
					_, err := svc.Rebuild(ctx, inst.ID, RebuildInput{TargetID: target, RuntimeVersionID: rt})
					return err
				default:
					return db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
						cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: inst.ID})
						if err != nil {
							return err
						}
						_, err = lifecycle.ResolveTargetImage(ctx, q, cur, "")
						return err
					})
				}
			}
			done := make(chan error, 1)
			require.NoError(t, db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
				_, err := q.GetCustomImageBuildForUpdate(ctx, sqlc.GetCustomImageBuildForUpdateParams{TenantID: tenantID, ID: chosen})
				require.NoError(t, err)
				require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(read *sqlc.Queries) error {
					if action == "create" {
						candidates, err := lifecycle.LoadImageBuilds(ctx, read, tenantID, img, 1)
						require.Len(t, candidates, 2)
						return err
					}
					candidate, ok, err := lifecycle.ResolveInstanceArchBuild(ctx, read, inst, []string{domain.PlatformAMD64})
					require.True(t, ok)
					require.Equal(t, chosen, candidate.BuildID)
					return err
				}))
				go func() { done <- bind() }()
				waitForImageBuildLock(ctx, t, tx, done)
				switch change {
				case "scope":
					_, err = q.UpdateCustomImage(ctx, sqlc.UpdateCustomImageParams{TenantID: tenantID, ID: img, AllowedProjectIds: []string{ids.New(ids.Project)}})
					return err
				case "deprecate":
					_, err = q.DeprecateCustomImage(ctx, sqlc.DeprecateCustomImageParams{TenantID: tenantID, ID: img})
					return err
				case "proof":
					_, err = tx.Exec(ctx, `UPDATE custom_image_builds SET verification_status='failed' WHERE tenant_id=$1 AND id=$2`, tenantID, chosen)
					return err
				}
				if action == "create" || action == "recovery" {
					_, err = q.PublishCustomImage(ctx, sqlc.PublishCustomImageParams{
						TenantID: tenantID, ID: img, Revision: pgtype.Int4{Int32: 2, Valid: true},
					})
					require.NoError(t, err)
					if change == "republish" {
						return nil
					}
				}
				n, err := q.MarkImageBuildPruned(ctx, sqlc.MarkImageBuildPrunedParams{TenantID: tenantID, ID: chosen, Cutoff: ts(time.Now().Add(-7 * 24 * time.Hour))})
				require.NoError(t, err)
				require.EqualValues(t, 1, n)
				return nil
			}))
			err := <-done
			switch action {
			case "create", "recovery":
				require.Error(t, err)
				if change == "scope" || change == "deprecate" {
					require.Equal(t, errs.CodeInvalidArgument, errs.From(err).Code)
				} else {
					require.Equal(t, errs.CodeImageNotReady, errs.From(err).Code)
				}
			case "schedule":
				require.Error(t, err)
			default:
				require.NoError(t, err)
			}
			require.NoError(t, db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
				var count int
				err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_instances WHERE tenant_id=$1 AND custom_image_build_id=$2`, tenantID, chosen).Scan(&count)
				require.NoError(t, err)
				require.Zero(t, count)
				if action != "create" {
					cur, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: inst.ID})
					require.NoError(t, err)
					require.Equal(t, old, cur.CustomImageBuildID.String)
					require.Equal(t, oldRef, cur.Image)
					if path == "schedule" {
						require.False(t, cur.NodeID.Valid)
						require.False(t, cur.TargetID.Valid)
						current, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: tenantID, ID: op.ID})
						require.NoError(t, err)
						require.Equal(t, "schedule", current.Phase)
						require.Equal(t, lifecycle.ReasonNoCapacity, current.WaitingReason)
					}
				}
				return nil
			}))
		})
	}
}

func waitForImageBuildLock(ctx context.Context, t *testing.T, tx pgx.Tx, done <-chan error) {
	t.Helper()
	require.Eventually(t, func() bool {
		var waiting bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting)
		return len(done) > 0 || (err == nil && waiting)
	}, 5*time.Second, 10*time.Millisecond)
	if len(done) > 0 {
		t.Fatalf("concurrent transaction ended before the build lock was released: %v", <-done)
	}
}

func checkArchBindingBeforeGC(ctx context.Context, t *testing.T, db *store.Store, inst sqlc.AgentInstance, chosen, ref string) {
	t.Helper()
	scope := store.Scope{TenantID: inst.TenantID}
	registry := &RegistryService{store: db, audit: audit.NewRecorder(clock.Real{})}
	due := sqlc.ListPrunableImageBuildsRow{TenantID: inst.TenantID, CustomImageID: inst.CustomImageID.String, ID: chosen, ImageRef: ref}
	done := make(chan error, 1)
	require.NoError(t, db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		require.NoError(t, err)
		bound, err := lifecycle.ResolveTargetImage(ctx, q, cur, "")
		require.NoError(t, err)
		require.Equal(t, chosen, bound.CustomImageBuildID.String)
		require.Equal(t, ref, bound.Image)
		go func() {
			done <- registry.pruneBuild(ctx, due, ts(time.Now().Add(-7*24*time.Hour)))
		}()
		waitForImageBuildLock(ctx, t, tx, done)
		return nil
	}))
	require.NoError(t, <-done)
	require.NoError(t, db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		_, err := q.GetUsableCustomImageBuild(ctx, sqlc.GetUsableCustomImageBuildParams{TenantID: inst.TenantID, ID: chosen})
		return err
	}))
}
