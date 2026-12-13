//go:build integration

package test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	dockerclient "github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// TestEvalForkSnapshotROMinIOEndToEnd exercises the FULL real data-plane fork_snapshot_ro workflow
// across real PostgreSQL 18, real MinIO (S3 v2 encrypted snapshot packs + index), a real Docker Node
// Agent, and real hardened runtime containers (og-init + runtime-agent):
//  1. Admin creates a durable parent instance, writes workspace + home state, and uploads a real
//     v2 encrypted snapshot to MinIO (ciphertext verified in MinIO).
//  2. Cross-owner fork_snapshot_ro (admin attempting to fork memberA's real MinIO snapshot) is
//     rejected with 403 PERMISSION_DENIED (D-058 / D-144).
//  3. Same-owner fork_snapshot_ro trial claim provisions a fresh ephemeral Docker sandbox with
//     data_class='ephemeral', snapshot_key=NULL, OpRestore, and a one-time snapshot_restore_grants row.
//  4. Lifecycle controller verifies the grant, unwraps the parent's key strictly in memory, presigns
//     the MinIO index & encrypted pack URLs, and runtime-agent downloads/decrypts/stages the parent
//     workspace into the fresh child Docker container, then consumes the one-time grant.
//  5. Ephemeral child is hidden from member instance lists, cannot create snapshots (409), has
//     snapshot_key=NULL in DB (parent key never persisted on child), and contains the exact restored
//     parent files & checksums.
//  6. POST /eval/trials/{trial}:drive verifies grant consumption (seed_status=ready), runs a real
//     task_recipe that mutates the child workspace, executes the Suite's deterministic verify_recipe
//     inside the child container (passed), and releases/purges the ephemeral container + volumes.
//  7. Parent container workspace & MinIO snapshot packs remain 100% untouched by child mutations,
//     and parent snapshot deletion (previously pinned while a grant is active) succeeds cleanly
//     once no active grant references it.
func TestEvalForkSnapshotROMinIOEndToEnd(t *testing.T) {
	ctx := context.Background()
	cli, err := dockerclient.New(dockerclient.FromEnv)
	require.NoError(t, err)
	defer func() { _ = cli.Close() }()

	buildRuntimeTestImage(t, cli, goarchOfDocker(t, cli))
	image := pushToLocalRegistry(t, runtimeTestImage)

	// Start real MinIO on Docker bridge gateway so both control plane and child Docker containers
	// use the exact same presigned Host address.
	const bucket = "opengent-eval-fork-snapshots"
	s3, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        snapshotS3Image,
			Cmd:          []string{"server", "/data"},
			Env:          map[string]string{"MINIO_ROOT_USER": "opengent", "MINIO_ROOT_PASSWORD": "opengent-secret"},
			ExposedPorts: []string{"9000/tcp"},
			WaitingFor:   wait.ForHTTP("/minio/health/live").WithPort("9000/tcp").WithStartupTimeout(2 * time.Minute),
		},
		Started: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s3.Terminate(context.Background()) })

	mapped, err := s3.MappedPort(ctx, "9000/tcp")
	require.NoError(t, err)
	endpoint := net.JoinHostPort(dockerBridgeGateway(t), mapped.Port())
	objects, err := objectstore.New(objectstore.Config{
		Endpoint:        endpoint,
		Bucket:          bucket,
		AccessKey:       "opengent",
		SecretKey:       "opengent-secret",
		Region:          "us-east-1",
		AddressingStyle: objectstore.AddressingPath,
		PresignTTL:      10 * time.Minute,
	})
	require.NoError(t, err)
	require.NoError(t, objects.EnsureBucket(ctx))

	const masterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = masterKey
		cfg.Lifecycle.IdleCheckInterval = time.Hour
		cfg.ObjectStore = config.ObjectStore{
			Endpoint:        endpoint,
			Bucket:          bucket,
			AccessKey:       "opengent",
			SecretKey:       "opengent-secret",
			Region:          "us-east-1",
			AddressingStyle: config.AddressingPath,
			PresignTTL:      10 * time.Minute,
		}
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, image)

	adminID := mustUserID(t, c, w.adminA)
	require.NoError(t, db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
			ProjectID: w.p1, TenantID: w.tenantA, UserID: adminID, Role: "project_member",
		})
		return err
	}))

	// Register and run a real Docker Node Agent.
	targetID := c.do(http.MethodPost, "/targets", map[string]any{"name": "eval-fork-docker", "type": "docker"}, bearer(w.adminA), h).str("id")
	regToken := c.do(http.MethodPost, "/targets/"+targetID+"/registration-tokens", nil, bearer(w.adminA), h).str("token")
	stateDir := t.TempDir()
	_, err = app.RegisterNode(ctx, app.NodeRegistration{
		EnrollAddr:    lp.enrollAddr,
		HubAddr:       lp.hubAddr,
		ServerName:    "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
		Token:         regToken,
		StateDir:      stateDir,
	}, discard)
	require.NoError(t, err)

	runCtx, cancelNode := context.WithCancel(ctx)
	nodeDone := make(chan struct{})
	go func() {
		_ = app.RunNode(runCtx, app.NodeOptions{
			StateDir:    stateDir,
			SubnetPool:  reachableSubnetPool,
			Egress:      app.EgressOpen,
			Development: true,
			Scope:       testNodeScope(),
		}, discard)
		close(nodeDone)
	}()
	t.Cleanup(func() { cancelNode(); <-nodeDone })

	eventually(t, "docker node ready", func() bool {
		its, _ := c.do(http.MethodGet, "/targets/"+targetID+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
		return len(its) == 1 && its[0].(map[string]any)["status"] == "ready"
	})

	var trackedContainers []string
	t.Cleanup(func() {
		for _, cname := range trackedContainers {
			if t.Failed() {
				if out, _ := dockerLogs(cname); len(out) > 0 {
					t.Logf("container %s logs:\n%s", cname, out)
				}
			}
			_, _ = cli.ContainerRemove(context.Background(), cname, dockerclient.ContainerRemoveOptions{Force: true})
			for _, vol := range []string{cname + "-home", cname + "-workspace"} {
				_, _ = cli.VolumeRemove(context.Background(), vol, dockerclient.VolumeRemoveOptions{Force: true})
			}
		}
		_, _ = cli.NetworkRemove(context.Background(), "og-"+w.tenantA, dockerclient.NetworkRemoveOptions{})
	})

	waitOp := func(token, opID string) map[string]any {
		t.Helper()
		var op response
		deadline := time.Now().Add(3 * time.Minute)
		for time.Now().Before(deadline) {
			op = c.do(http.MethodGet, "/operations/"+opID, nil, bearer(token), h)
			if s := op.str("status"); s == "succeeded" || s == "failed" {
				return op.body
			}
			time.Sleep(300 * time.Millisecond)
		}
		t.Fatalf("operation %s did not finish: %v", opID, op.body)
		return nil
	}

	// 1. Create admin's durable parent instance on the real Docker node, seed workspace + home files,
	//    and upload a real v2 encrypted snapshot to MinIO.
	parentResp := c.do(http.MethodPost, "/instances", map[string]any{
		"name": "eval-parent", "project_id": w.p1, "instance_class": "small-1c2g", "target_id": targetID,
	}, bearer(w.adminA), h)
	expect(t, parentResp, http.StatusAccepted, "")
	parentID := instOf(parentResp)["id"].(string)
	parentContainer := "og-" + parentID
	trackedContainers = append(trackedContainers, parentContainer)
	lp.waitState(t, parentID, "running")

	const parentMarker = "RESTORED_FROM_PARENT_V2_MINIO_SEED"
	const parentHomeMarker = "PARENT_HOME_STATE_V2"
	parentPayload := strings.Repeat("eval-fork-seed-line-0123456789abcdef\n", 4096)
	wantBlobSum := sha256.Sum256([]byte(parentPayload))
	wantBlobHex := hex.EncodeToString(wantBlobSum[:])

	dockerExec(t, "10001", parentContainer, "sh", "-c",
		"mkdir -p /workspace/repo /home/agent/.t3 && printf '%s\n' '"+parentMarker+"' > /workspace/repo/app.txt && printf '%s' '"+parentHomeMarker+"' > /home/agent/.t3/state")
	// Write deterministic multi-KB payload file via sh loop so pack chunks contain real file content.
	dockerExec(t, "10001", parentContainer, "sh", "-c",
		"i=0; : > /workspace/repo/dataset.txt; while [ $i -lt 4096 ]; do printf 'eval-fork-seed-line-0123456789abcdef\\n' >> /workspace/repo/dataset.txt; i=$((i+1)); done")
	gotParentSum := strings.Fields(dockerExec(t, "10001", parentContainer, "sha256sum", "/workspace/repo/dataset.txt"))[0]
	require.Equal(t, wantBlobHex, gotParentSum)

	snapResp := c.do(http.MethodPost, "/instances/"+parentID+":snapshot", nil, bearer(w.adminA), h)
	expect(t, snapResp, http.StatusAccepted, "")
	parentSnapID, _ := opOf(snapResp)["snapshot_id"].(string)
	require.NotEmpty(t, parentSnapID)
	snapOp := waitOp(w.adminA, opOf(snapResp)["id"].(string))
	require.Equal(t, "succeeded", snapOp["status"], "parent snapshot op failed: %v", snapOp)
	lp.waitState(t, parentID, "running")

	// Verify real MinIO objects exist and are genuinely encrypted (zero plaintext leakage in S3).
	scope, err := objectstore.TenantScope(w.tenantA)
	require.NoError(t, err)
	packsPrefix, err := scope.Key("instances", parentID, "packs")
	require.NoError(t, err)
	packs, err := objects.List(ctx, scope, packsPrefix)
	require.NoError(t, err)
	require.NotEmpty(t, packs, "parent v2 snapshot must upload packs to real MinIO")
	indexKey, err := scope.Key("instances", parentID, "snapshots", parentSnapID, "index")
	require.NoError(t, err)
	for _, k := range []string{packs[0].Key, indexKey} {
		rc, _, gerr := objects.Get(ctx, scope, k)
		require.NoError(t, gerr)
		raw, _ := io.ReadAll(rc)
		_ = rc.Close()
		require.NotEmpty(t, raw)
		require.False(t, bytes.Contains(raw, []byte(parentMarker)), "MinIO object %s must be encrypted", k)
		require.False(t, bytes.Contains(raw, []byte("eval-fork-seed-line")), "MinIO object %s must be encrypted", k)
	}

	// 2. Also create a durable instance owned by memberA + real MinIO snapshot, and prove
	//    cross-owner fork_snapshot_ro is strictly blocked with 403 PERMISSION_DENIED (D-058).
	memberInstResp := c.do(http.MethodPost, "/instances", map[string]any{
		"name": "member-parent", "project_id": w.p1, "instance_class": "small-1c2g", "target_id": targetID,
	}, bearer(w.memberA), h)
	expect(t, memberInstResp, http.StatusAccepted, "")
	memberInstID := instOf(memberInstResp)["id"].(string)
	trackedContainers = append(trackedContainers, "og-"+memberInstID)
	lp.waitState(t, memberInstID, "running")

	memberSnapResp := c.do(http.MethodPost, "/instances/"+memberInstID+":snapshot", nil, bearer(w.memberA), h)
	expect(t, memberSnapResp, http.StatusAccepted, "")
	memberSnapID, _ := opOf(memberSnapResp)["snapshot_id"].(string)
	require.Equal(t, "succeeded", waitOp(w.memberA, opOf(memberSnapResp)["id"].(string))["status"])
	lp.waitState(t, memberInstID, "running")

	crossSuite := c.do(http.MethodPost, "/eval/suites", map[string]any{
		"project_id": w.p1, "name": "cross-owner-fork-" + uniqueSlug("s"),
		"seed_kind": "fork_snapshot_ro", "seed_ref": memberSnapID,
	}, bearer(w.adminA), h)
	expect(t, crossSuite, http.StatusCreated, "")
	crossRun := c.do(http.MethodPost, "/eval/suites/"+crossSuite.str("id")+"/runs", map[string]any{
		"verdict_mode": "advisory",
		"arms":         []any{map[string]any{"arm_key": "control", "route_group_id": "mrg_fork_ro", "max_concurrency": 1}},
	}, bearer(w.adminA), h)
	expect(t, crossRun, http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/eval/runs/"+crossRun.str("id")+"/trials", map[string]any{
		"arm":       map[string]any{"arm_key": "control", "route_group_id": "mrg_fork_ro", "max_concurrency": 1},
		"target_id": targetID,
	}, bearer(w.adminA), h), http.StatusForbidden, "PERMISSION_DENIED")

	// 3. Create same-owner fork_snapshot_ro Suite with a real deterministic verify_recipe that asserts
	//    BOTH the restored MinIO parent files AND the task's child-only output exist.
	verifyCmd := "grep -q '" + parentMarker + "' /workspace/repo/app.txt && " +
		"[ \"$(sha256sum /workspace/repo/dataset.txt | awk '{print $1}')\" = '" + wantBlobHex + "' ] && " +
		"grep -q 'EVAL_CHILD_TASK_DONE' /workspace/repo/child_output.txt"
	suiteResp := c.do(http.MethodPost, "/eval/suites", map[string]any{
		"project_id": w.p1,
		"name":       "minio-fork-ro-suite-" + uniqueSlug("s"),
		"seed_kind":  "fork_snapshot_ro",
		"seed_ref":   parentSnapID,
		"verify_recipe": map[string]any{
			"recipe_id":       "fork-minio-verify",
			"workdir":         "repo",
			"command":         []string{"/bin/sh", "-c", verifyCmd},
			"timeout_seconds": 30,
		},
	}, bearer(w.adminA), h)
	expect(t, suiteResp, http.StatusCreated, "")
	suiteID := suiteResp.str("id")

	runResp := c.do(http.MethodPost, "/eval/suites/"+suiteID+"/runs", map[string]any{
		"verdict_mode": "advisory",
		"arms": []any{
			map[string]any{"arm_key": "control", "route_group_id": "mrg_fork_ro", "max_concurrency": 1},
		},
	}, bearer(w.adminA), h)
	expect(t, runResp, http.StatusCreated, "")
	runID := runResp.str("id")

	// 4. Claim Trial: atomically creates ephemeral child + OpRestore + one-time snapshot_restore_grant.
	//    The real lifecycle controller + real Docker runtime-agent downloads encrypted packs from MinIO,
	//    decrypts using the one-time in-memory parent key, restores /workspace + /home/agent, and
	//    consumes the grant before transitioning the child to running.
	trialResp := c.do(http.MethodPost, "/eval/runs/"+runID+"/trials", map[string]any{
		"arm":       map[string]any{"arm_key": "control", "route_group_id": "mrg_fork_ro", "max_concurrency": 1},
		"target_id": targetID,
	}, bearer(w.adminA), h)
	expect(t, trialResp, http.StatusCreated, "")
	trialID := trialResp.str("id")
	childID := trialResp.str("instance_id")
	require.NotEmpty(t, childID)
	childContainer := "og-" + childID
	trackedContainers = append(trackedContainers, childContainer)

	// Wait for the REAL MinIO staged restore + runtime-agent startup to reach running!
	lp.waitState(t, childID, "running")

	// 5. Verify D-058 & D-144 invariants on the live restored ephemeral child:
	//    (a) DB row is ephemeral, owned by adminA, and child.SnapshotKey is STILL NULL (parent key never stored on child!)
	//    (b) One-time snapshot_restore_grants row is consumed (consumed_at != NULL, cancelled_at == NULL).
	var (
		childRow sqlc.AgentInstance
		grant    sqlc.SnapshotRestoreGrant
	)
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		var qerr error
		if childRow, qerr = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: w.tenantA, ID: childID}); qerr != nil {
			return qerr
		}
		grant, qerr = q.GetLatestSnapshotRestoreGrantByDestInstance(ctx, sqlc.GetLatestSnapshotRestoreGrantByDestInstanceParams{
			TenantID: w.tenantA, DestInstanceID: childID,
		})
		return qerr
	}))
	require.Equal(t, domain.DataClassEphemeral, childRow.DataClass)
	require.Equal(t, adminID, childRow.OwnerID)
	require.Nil(t, childRow.SnapshotKey, "D-058 red line: parent snapshot key must NEVER be persisted onto the ephemeral child")
	require.Equal(t, parentSnapID, grant.SourceSnapshotID)
	require.Equal(t, parentID, grant.SourceInstanceID)
	require.True(t, grant.ConsumedAt.Valid, "real MinIO restore must consume the one-time grant")
	require.False(t, grant.CancelledAt.Valid)

	//    (c) Restored files & checksum inside the real Docker child container match the parent snapshot!
	childAppText := strings.TrimSpace(dockerExec(t, "10001", childContainer, "cat", "/workspace/repo/app.txt"))
	require.Equal(t, parentMarker, childAppText)
	childHomeText := strings.TrimSpace(dockerExec(t, "10001", childContainer, "cat", "/home/agent/.t3/state"))
	require.Equal(t, parentHomeMarker, childHomeText)
	childBlobSum := strings.Fields(dockerExec(t, "10001", childContainer, "sha256sum", "/workspace/repo/dataset.txt"))[0]
	require.Equal(t, wantBlobHex, childBlobSum)

	//    (d) Ephemeral child is hidden from member instance list and forbidden from creating snapshots (409).
	for _, it := range items(c.do(http.MethodGet, "/instances?project_id="+w.p1, nil, bearer(w.adminA), h)) {
		require.NotEqual(t, childID, it["id"], "ephemeral trial sandbox must remain hidden from instance list")
	}
	expect(t, c.do(http.MethodPost, "/instances/"+childID+":snapshot", nil, bearer(w.adminA), h), http.StatusConflict, "EPHEMERAL_ACTION_NOT_ALLOWED")

	// 6. Drive the trial end-to-end via POST /eval/trials/{trial}:drive!
	//    The task mutates the child workspace (proving child is writable in isolation), then verify_recipe
	//    checks both parent-restored content and child output, completes the trial, and purges the child sandbox.
	taskCmd := "printf 'CHILD_ONLY_MUTATION\\n' >> /workspace/repo/app.txt && printf 'EVAL_CHILD_TASK_DONE\\n' > /workspace/repo/child_output.txt"
	driveResp := c.do(http.MethodPost, "/eval/trials/"+trialID+":drive", map[string]any{
		"task_recipe": map[string]any{
			"recipe_id":       "fork-child-task",
			"workdir":         "repo",
			"command":         []string{"/bin/sh", "-c", taskCmd},
			"timeout_seconds": 30,
		},
		"auto_complete": true,
	}, bearer(w.adminA), h)
	expect(t, driveResp, http.StatusOK, "")
	require.Equal(t, eval.SeedStatusReady, driveResp.str("seed_status"))
	require.Equal(t, parentSnapID, driveResp.str("seed_digest_observed"))
	require.Equal(t, eval.TrialStatusPassed, driveResp.str("status"))

	// 7. Verify ephemeral child container & volumes are purged and its lease transitions to purged!
	eventually(t, "ephemeral child sandbox and Docker container purged", func() bool {
		var instState, leaseState string
		var purgeVerified bool
		_ = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE id = $1`, childID).Scan(&instState); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT state, purge_verified_at IS NOT NULL FROM ephemeral_instance_leases WHERE instance_id = $1`, childID).
				Scan(&leaseState, &purgeVerified)
		})
		if instState != string(domain.StatePurged) || leaseState != domain.EphemeralLeasePurged || !purgeVerified {
			return false
		}
		_, cerr := cli.ContainerInspect(ctx, childContainer, dockerclient.ContainerInspectOptions{})
		return cerr != nil
	})

	// 8. Verify parent workspace & parent snapshot chain are 100% untouched by the child trial!
	parentAppAfter := strings.TrimSpace(dockerExec(t, "10001", parentContainer, "cat", "/workspace/repo/app.txt"))
	require.Equal(t, parentMarker, parentAppAfter, "child mutations must NEVER leak into parent workspace")
	parentChildFileCheck := strings.TrimSpace(dockerExec(t, "10001", parentContainer, "sh", "-c", "test ! -e /workspace/repo/child_output.txt && echo clean"))
	require.Equal(t, "clean", parentChildFileCheck)

	parentSnaps := items(c.do(http.MethodGet, "/instances/"+parentID+"/snapshots", nil, bearer(w.adminA), h))
	require.Len(t, parentSnaps, 1, "fork_snapshot_ro must NEVER append child snapshots to parent chain")

	// Also prove active-grant delete pinning: while an unconsumed grant exists on parentSnapID,
	// DELETE /instances/{parentID}/snapshots/{parentSnapID} MUST return 409 INVALID_STATE; once
	// the grant is cancelled/consumed, deleting the snapshot succeeds cleanly (204).
	forkSvc := service.NewSnapshotForkService(db, audit.NewRecorder(clock.Real{}), clock.Real{})
	pinOpID := ids.New(ids.Operation)
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, execErr := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, actor_type, requested_by)
			VALUES ($1, $2, $3, $4, 'restore', 'pending', 'user', $5)`, pinOpID, w.tenantA, w.p1, childID, adminID)
		return execErr
	}))
	_, err = forkSvc.IssueRestoreGrant(ctx, service.CrossInstanceRestoreGrantInput{
		TenantID:         w.tenantA,
		OwnerID:          adminID,
		SourceSnapshotID: parentSnapID,
		DestInstanceID:   childID,
		OperationID:      pinOpID,
		ReadOnly:         true,
		ActorType:        audit.ActorUser,
		ActorID:          adminID,
	})
	require.NoError(t, err)
	expect(t, c.do(http.MethodDelete, "/instances/"+parentID+"/snapshots/"+parentSnapID, nil, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.CancelSnapshotRestoreGrant(ctx, sqlc.CancelSnapshotRestoreGrantParams{
			TenantID: w.tenantA, OperationID: pinOpID,
		})
	}))
	expect(t, c.do(http.MethodDelete, "/instances/"+parentID+"/snapshots/"+parentSnapID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
}
