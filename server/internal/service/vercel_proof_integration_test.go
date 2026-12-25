//go:build integration

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel/verceltest"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type vercelProofFixture struct {
	providerPolicyFixture
	db                                              *store.Store
	service                                         *TargetService
	target, alternate, targetB, projectB, runtimeID string
}

func (f *vercelProofFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	ctx := t.Context()
	require.NoError(t, f.db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		result, err := tx.Exec(ctx, query, args...)
		if err == nil {
			assert.Positive(t, result.RowsAffected())
		}
		return err
	}))
}

func (f *vercelProofFixture) instance(t *testing.T) string {
	t.Helper()
	id := ids.New(ids.Instance)
	f.exec(t, `INSERT INTO agent_instances
		(id, tenant_id, project_id, owner_id, name, state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, target_id)
		VALUES ($1,$2,$3,$4,$1,'running','standard',1000,2147483648,10737418240,$5,'runtime',$6)`,
		id, f.tenantA, f.projectA, f.memberA, f.runtimeID, f.target)
	return id
}

func TestVercelProofIntegration(t *testing.T) {
	db := openRuntimeRegistrationTestStore(t)
	clk := clock.Real{}
	f := &vercelProofFixture{
		providerPolicyFixture: seedProviderPolicyFixture(t, db),
		db:                    db, service: NewTargetService(db, audit.NewRecorder(clk), clk, InstallInfo{}, nil),
		target: ids.New(ids.Target), alternate: ids.New(ids.Target), targetB: ids.New(ids.Target),
		projectB: ids.New(ids.Project), runtimeID: ids.New(ids.RuntimeVersion),
	}
	const image = "registry.example.com/runtime@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	f.exec(t, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status)
		VALUES ($1, 'v1.0.0', $2, '1.0.0', '1.0.0', 'published')`, f.runtimeID, image)
	f.exec(t, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'Project B', 'project-b')`, f.projectB, f.tenantB)
	f.exec(t, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES
		($1, $4, 'first', 'sandbox'), ($2, $4, 'alternate', 'sandbox'), ($3, $5, 'foreign', 'sandbox')`,
		f.target, f.alternate, f.targetB, f.tenantA, f.tenantB)
	f.exec(t, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, region, data_processor, max_concurrency)
		SELECT id, tenant_id, 'vercel', 'saas', 'https://vercel.example.com', 'US East', 'Vercel', 2
		FROM execution_targets WHERE id IN ($1,$2,$3)`, f.target, f.alternate, f.targetB)
	t.Run("RLS", f.rls)
	t.Run("placement", f.placement)
	t.Run("member", f.member)
	t.Run("CAS", f.cas)
	t.Run("rollback", f.rollback)
	t.Run("late", f.late)
	t.Run("router", f.router)
}

func (f *vercelProofFixture) placement(t *testing.T) {
	for _, tc := range []struct {
		name, change, value, target, restore string
	}{
		{"foreign owner", `UPDATE agent_instances SET owner_id=$2 WHERE id=$1`, f.adminB, f.target, ""},
		{"foreign project", `UPDATE agent_instances SET project_id=$2 WHERE id=$1`, f.projectB, f.target, ""},
		{"foreign target", `UPDATE agent_instances SET target_id=$2 WHERE id=$1`, f.targetB, f.targetB, ""},
		{"other driver", `UPDATE target_sandbox_configs SET driver=$2 WHERE target_id=$1`, "e2b", f.target, "vercel"},
		{"wrong target type", `UPDATE execution_targets SET type=$2 WHERE id=$1`, "docker", f.target, "sandbox"},
		{"foreign target tenant", `UPDATE execution_targets SET tenant_id=$2 WHERE id=$1`, f.tenantB, f.target, f.tenantA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			id := f.instance(t)
			if tc.restore == "" {
				f.exec(t, tc.change, id, tc.value)
			} else {
				f.exec(t, tc.change, tc.target, tc.value)
				defer f.exec(t, tc.change, tc.target, tc.restore)
			}
			value, err := f.service.LoadVercelProof(ctx, f.tenantA, tc.target, id)
			assert.ErrorIs(t, err, pgx.ErrNoRows)
			assert.Nil(t, value)
			assert.ErrorIs(t, f.service.SaveVercelProof(ctx, f.tenantA, tc.target, id, nil, []byte("new")), pgx.ErrNoRows)
		})
	}
}

func (f *vercelProofFixture) member(t *testing.T) {
	ctx := t.Context()
	id := f.instance(t)
	value := []byte("sensitive proof")
	owner := tenantUserCtx(ctx, f.tenantA, f.memberA, "member")
	require.NoError(t, f.service.SaveVercelProof(owner, f.tenantA, f.target, id, nil, value))
	raw, err := f.service.LoadVercelProof(owner, f.tenantA, f.target, id)
	require.NoError(t, err)
	require.Equal(t, value, raw)
	denied := func(t *testing.T, caller context.Context) {
		t.Helper()
		proof, err := f.service.LoadVercelProof(caller, f.tenantA, f.target, id)
		assert.Error(t, err)
		assert.Nil(t, proof)
		assert.Error(t, f.service.SaveVercelProof(caller, f.tenantA, f.target, id, value, []byte("unauthorized")))
		assert.Error(t, f.service.SaveVercelProof(caller, f.tenantA, f.target, id, value, nil))
	}
	for _, tc := range []struct {
		name   string
		caller context.Context
	}{
		{"other member", tenantUserCtx(ctx, f.tenantA, f.outsiderA, "member")},
		{"non-owner administrator", tenantUserCtx(ctx, f.tenantA, f.adminA, "tenant_admin")},
		{"other tenant", tenantUserCtx(ctx, f.tenantB, f.adminB, "tenant_admin")},
		{"owner wrong tenant", tenantUserCtx(ctx, f.tenantB, f.memberA, "member")},
		{"other tenant user with forged scope", tenantUserCtx(ctx, f.tenantA, f.adminB, "member")},
		{"identity without tenant", auth.WithIdentity(ctx, auth.Identity{UserID: f.memberA})},
		{"tenant without identity", tenant.With(ctx, tenant.Scope{TenantID: f.tenantA})},
		{"empty identity", tenantUserCtx(ctx, f.tenantA, "", "member")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			denied(t, tc.caller)
		})
	}
	t.Run("disabled user", func(t *testing.T) {
		f.exec(t, `UPDATE users SET status='disabled' WHERE id=$1`, f.memberA)
		defer f.exec(t, `UPDATE users SET status='active' WHERE id=$1`, f.memberA)
		denied(t, owner)
	})
	t.Run("removed project member", func(t *testing.T) {
		f.exec(t, `DELETE FROM project_members WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3`, f.tenantA, f.projectA, f.memberA)
		defer f.exec(t, `INSERT INTO project_members (tenant_id,project_id,user_id,role) VALUES ($1,$2,$3,'project_member')`,
			f.tenantA, f.projectA, f.memberA)
		denied(t, owner)
	})
	f.exec(t, `UPDATE memberships SET status='disabled' WHERE tenant_id=$1 AND user_id=$2`, f.tenantA, f.memberA)
	defer f.exec(t, `UPDATE memberships SET status='active' WHERE tenant_id=$1 AND user_id=$2`, f.tenantA, f.memberA)
	denied(t, owner)
	require.NoError(t, f.service.SaveVercelProof(ctx, f.tenantA, f.target, id, value, nil))
	require.NoError(t, f.db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var total, personal, cleanup int
		err := tx.QueryRow(ctx, `SELECT count(*),
			count(*) FILTER (WHERE actor_type='user' AND actor_id=$2 AND actor_role='member'),
			count(*) FILTER (WHERE actor_type='system' AND actor_id='sandbox-vercel' AND action='updateVercelResourceProof')
			FROM audit_logs WHERE resource_id=$1`, id, f.memberA).Scan(&total, &personal, &cleanup)
		assert.Equal(t, 3, total)
		assert.Equal(t, 2, personal)
		assert.Equal(t, 1, cleanup)
		return err
	}))
}

func (f *vercelProofFixture) rls(t *testing.T) {
	ctx := t.Context()
	var version, role string
	var enforced bool
	require.NoError(t, f.db.Pool().QueryRow(ctx, `SELECT current_setting('server_version'), current_user,
		c.relrowsecurity AND c.relforcerowsecurity AND row_security_active(c.oid)
		AND NOT r.rolsuper AND NOT r.rolbypassrls
		FROM pg_class c, pg_roles r WHERE c.oid='vercel_resource_proofs'::regclass AND r.rolname=current_user`).
		Scan(&version, &role, &enforced))
	require.Equal(t, "opengent_app", role)
	require.True(t, enforced)
	t.Logf("PostgreSQL %s, %s, FORCE RLS enabled and active", version, role)

	id, unbound := f.instance(t), f.instance(t)
	ctxA := store.Scope{TenantID: f.tenantA, UserID: f.memberA}
	ctxB := store.Scope{TenantID: f.tenantB, UserID: f.adminB}
	known := []byte("owned")
	require.NoError(t, f.service.SaveVercelProof(ctx, f.tenantA, f.target, id, nil, known))
	for _, scope := range []store.Scope{ctxA, ctxB, {}, {Platform: true}} {
		require.NoError(t, f.db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			var count int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM vercel_resource_proofs WHERE instance_id=$1", id).Scan(&count); err != nil {
				return err
			}
			if scope.Platform || scope.TenantID == f.tenantA {
				assert.Equal(t, 1, count)
				return nil
			}
			assert.Zero(t, count)
			for _, statement := range []string{
				"UPDATE vercel_resource_proofs SET proof='changed' WHERE instance_id=$1",
				"DELETE FROM vercel_resource_proofs WHERE instance_id=$1",
			} {
				tag, err := tx.Exec(ctx, statement, id)
				if err != nil {
					return err
				}
				assert.Zero(t, tag.RowsAffected())
			}
			return nil
		}))
	}
	err := f.db.WithScope(ctx, ctxB, func(q *sqlc.Queries) error {
		_, err := q.CreateVercelResourceProof(ctx, sqlc.CreateVercelResourceProofParams{
			TenantID: f.tenantA, TargetID: f.target, InstanceID: unbound, Proof: known,
		})
		return err
	})
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	require.Equal(t, "42501", pgErr.Code)
	raw, err := f.service.LoadVercelProof(ctx, f.tenantA, f.target, id)
	require.NoError(t, err)
	require.Equal(t, known, raw)
}

func (f *vercelProofFixture) checkAudit(t *testing.T, id string, wantReads, wantWrites int) {
	t.Helper()
	ctx := t.Context()
	require.NoError(t, f.db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var reads, writes, invalid int
		err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE action='readVercelResourceProof'),
			count(*) FILTER (WHERE action='updateVercelResourceProof'),
			count(*) FILTER (WHERE actor_type <> 'system' OR actor_id <> 'sandbox-vercel' OR result <> 'success'
			    OR resource_type <> 'instance' OR params_digest <> '{}'::jsonb)
			FROM audit_logs WHERE resource_id=$1`, id).Scan(&reads, &writes, &invalid)
		assert.Equal(t, wantReads, reads)
		assert.Equal(t, wantWrites, writes)
		assert.Zero(t, invalid)
		return err
	}))
}

func (f *vercelProofFixture) cas(t *testing.T) {
	ctx := t.Context()
	id := f.instance(t)
	read := func() []byte {
		t.Helper()
		proof, err := f.service.LoadVercelProof(ctx, f.tenantA, f.target, id)
		require.NoError(t, err)
		return proof
	}
	write := func(prev, next []byte) error {
		return f.service.SaveVercelProof(ctx, f.tenantA, f.target, id, prev, next)
	}
	require.Nil(t, read())
	require.Error(t, write(nil, nil))
	require.Error(t, write(nil, []byte{}))
	require.Error(t, write([]byte{}, []byte("empty is not absent")))
	var previous []byte
	for _, phase := range []string{"create", "replace", "clear"} {
		var group sync.WaitGroup
		start := make(chan struct{})
		results := make([]error, 4)
		values := make([][]byte, len(results))
		for i := range results {
			if phase != "clear" {
				values[i] = append([]byte(phase), 0, byte(i), 0xff)
			}
			group.Go(func() {
				<-start
				results[i] = write(previous, values[i])
			})
		}
		close(start)
		group.Wait()
		wins := 0
		var winner []byte
		for i, err := range results {
			if err == nil {
				wins++
				winner = values[i]
			} else {
				require.ErrorContains(t, err, "changed concurrently")
			}
		}
		require.Equal(t, 1, wins, phase)
		require.Equal(t, winner, read(), phase)
		t.Logf("%s committed once among %d competing writes", phase, len(results))
		if phase == "clear" {
			require.Error(t, write(previous, nil), "a stale clear must reload the absent record")
		} else {
			require.Error(t, write(winner, []byte{}))
			stale := append(bytes.Clone(winner), ' ')
			require.Error(t, write(stale, []byte("late update")))
			require.Error(t, write(stale, nil))
		}
		previous = winner
	}
	require.Nil(t, read())
	f.checkAudit(t, id, 5, 3)
}

func (f *vercelProofFixture) rollback(t *testing.T) {
	ctx := t.Context()
	id := f.instance(t)
	fail := clientinfo.With(ctx, clientinfo.Info{UserAgent: "injected\x00audit failure"})
	first, second := []byte("initial"), []byte("replaced")
	for _, step := range []struct{ previous, next []byte }{
		{nil, first}, {first, second}, {second, nil},
	} {
		err := f.service.SaveVercelProof(fail, f.tenantA, f.target, id, step.previous, step.next)
		require.ErrorContains(t, err, "insert audit log updateVercelResourceProof")
		raw, err := f.service.LoadVercelProof(ctx, f.tenantA, f.target, id)
		require.NoError(t, err)
		require.Equal(t, step.previous, raw)
		require.NoError(t, f.service.SaveVercelProof(ctx, f.tenantA, f.target, id, step.previous, step.next))
		raw, err = f.service.LoadVercelProof(fail, f.tenantA, f.target, id)
		require.ErrorContains(t, err, "insert audit log readVercelResourceProof")
		require.Nil(t, raw)
	}
	raw, err := f.service.LoadVercelProof(ctx, f.tenantA, f.target, id)
	require.NoError(t, err)
	require.Nil(t, raw)
	f.checkAudit(t, id, 4, 3)
}

func (f *vercelProofFixture) late(t *testing.T) {
	ctx := t.Context()
	id := f.instance(t)
	old, newer := []byte("old"), []byte("newer")
	require.NoError(t, f.service.SaveVercelProof(ctx, f.tenantA, f.target, id, nil, old))
	reject := func(tenantID, targetID string) {
		t.Helper()
		raw, err := f.service.LoadVercelProof(ctx, tenantID, targetID, id)
		require.ErrorIs(t, err, pgx.ErrNoRows)
		require.Nil(t, raw)
		for _, pair := range [][2][]byte{{nil, old}, {old, newer}, {old, nil}} {
			require.ErrorIs(t, f.service.SaveVercelProof(ctx, tenantID, targetID, id, pair[0], pair[1]), pgx.ErrNoRows)
		}
	}
	reject(f.tenantB, f.targetB)
	reject(f.tenantA, f.alternate)
	f.exec(t, "UPDATE agent_instances SET target_id=$2 WHERE id=$1", id, f.alternate)
	reject(f.tenantA, f.target)
	reject(f.tenantA, f.alternate)
	f.exec(t, "UPDATE agent_instances SET target_id=$2 WHERE id=$1", id, f.target)
	require.NoError(t, f.service.SaveVercelProof(ctx, f.tenantA, f.target, id, old, nil))
	require.NoError(t, f.service.SaveVercelProof(ctx, f.tenantA, f.target, id, nil, newer))
	require.Error(t, f.service.SaveVercelProof(ctx, f.tenantA, f.target, id, old, nil))
	require.Error(t, f.service.SaveVercelProof(ctx, f.tenantA, f.target, id, old, []byte("late")))
	require.NoError(t, f.service.SaveVercelProof(ctx, f.tenantA, f.target, id, newer, nil))
	f.exec(t, "UPDATE agent_instances SET state='purged' WHERE id=$1", id)
	reject(f.tenantA, f.target)
	f.checkAudit(t, id, 0, 4)
}

type failVercelClearAudit struct{ *TargetService }

func (s failVercelClearAudit) SaveVercelProof(ctx context.Context, tenantID, targetID, instanceID string, previous, next []byte) error {
	if next == nil {
		ctx = clientinfo.With(ctx, clientinfo.Info{UserAgent: "injected\x00audit failure"})
	}
	return s.TargetService.SaveVercelProof(ctx, tenantID, targetID, instanceID, previous, next)
}

func (f *vercelProofFixture) router(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cloud := verceltest.New(t.TempDir())
	t.Cleanup(cloud.Close)
	cloud.KeepOrphans = true
	box, err := secret.New(make([]byte, 32))
	require.NoError(t, err)
	cipher, err := box.Seal([]byte(cloud.Token), sandboxCredentialPurpose(f.tenantA, f.target))
	require.NoError(t, err)
	f.service.SetK8sCredentials(box)
	f.exec(t, `UPDATE target_sandbox_configs SET endpoint=$2, credential_enc=$3,
		options=jsonb_build_object('team_id', $4::text, 'project_id', $5::text)
		WHERE target_id=$1`, f.target, cloud.API.URL, cipher, cloud.TeamID, cloud.ProjectID)
	runtime, err := random.Image(256, 1)
	require.NoError(t, err)
	ref, err := name.ParseReference(verceltest.Host(cloud.Source)+"/opengent/runtime:local", name.Insecure)
	require.NoError(t, err)
	require.NoError(t, remote.Write(ref, runtime, remote.WithContext(ctx)))

	type report struct {
		attempt string
		err     error
	}
	results := make(chan report, 1)
	newRouter := func(t *testing.T, proofs vercel.ProofStore) *sandbox.Router {
		t.Helper()
		driver := &vercel.Driver{
			Proofs: proofs, Allow: []string{"hub.example.net:7446"}, HTTP: cloud.API.Client(),
			Registry: verceltest.Host(cloud.VCR), RegistryInsecure: true, PollInterval: time.Millisecond, PurgeWait: 5 * time.Second,
		}
		registry, err := sandbox.NewRegistry([]sandbox.Registration{{Descriptor: driver.Descriptor(), Driver: driver}})
		require.NoError(t, err)
		router := &sandbox.Router{
			Lookup: f.service.SandboxTarget, Timeout: 10 * time.Second,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Report: func(_ context.Context, attempt string, err error) error {
				results <- report{attempt, err}
				return nil
			},
		}
		require.NoError(t, router.SetRegistry(registry))
		require.NoError(t, f.service.SetSandboxRegistry(registry))
		return router
	}
	result := func(t *testing.T, want string) error {
		t.Helper()
		select {
		case got := <-results:
			require.Equal(t, want, got.attempt)
			return got.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	newRequest := func(t *testing.T) provider.EnsureRequest {
		t.Helper()
		inst := provider.Instance{ID: f.instance(t), TenantID: f.tenantA, ProjectID: f.projectA, TargetID: f.target}
		return provider.EnsureRequest{
			Instance: inst, AttemptID: inst.ID + ".1", AllowCreateData: true, Image: ref.Name(),
			Env: map[string]string{sandbox.TokenEnv: "ogi_integration"},
		}
	}
	router := newRouter(t, f.service)
	t.Run("cleanup after restart", func(t *testing.T) {
		req := newRequest(t)
		inst := req.Instance
		read := func() []byte {
			t.Helper()
			raw, err := f.service.LoadVercelProof(ctx, inst.TenantID, inst.TargetID, inst.ID)
			require.NoError(t, err)
			return raw
		}
		require.NoError(t, router.Ensure(ctx, req))
		require.NoError(t, result(t, req.AttemptID))
		sandboxName := vercel.SandboxName(inst.ID)
		session, ok := cloud.Session(sandboxName)
		require.True(t, ok)
		_, exposed := session.InitEnv[sandbox.TokenEnv]
		require.False(t, exposed)
		require.Equal(t, 1, len(session.Tokens))
		require.True(t, session.Tokens[0] == req.Env[sandbox.TokenEnv])
		initial := read()
		require.True(t, bytes.Contains(initial, []byte(session.ID)))
		require.False(t, bytes.Contains(initial, []byte(cloud.Token)) || bytes.Contains(initial, []byte(session.Tokens[0])))

		cloud.Fail(http.MethodDelete, "/v2/sandboxes/snapshots/", http.StatusForbidden, "forbidden", 1)
		del := provider.DeleteRequest{Instance: inst, AttemptID: "delete.1"}
		require.NoError(t, router.Delete(ctx, del))
		require.ErrorIs(t, result(t, del.AttemptID), vercel.ErrDataCleanupRequired)
		require.Nil(t, cloud.Get(sandboxName))
		snaps := cloud.Snapshots(sandboxName)
		require.Len(t, snaps, 1)
		pending := read()
		var evidence struct {
			Removed  bool              `json:"removed"`
			Deleting bool              `json:"deleting"`
			Sources  map[string]string `json:"sources"`
		}
		require.NoError(t, json.Unmarshal(pending, &evidence))
		require.True(t, evidence.Deleting && evidence.Removed)
		require.Equal(t, session.ID, evidence.Sources[snaps[0].ID])
		require.Error(t, f.service.SaveVercelProof(ctx, f.tenantA, f.target, inst.ID, initial, nil))

		del.AttemptID = "delete.2"
		require.NoError(t, newRouter(t, failVercelClearAudit{f.service}).Delete(ctx, del))
		clearErr := result(t, del.AttemptID)
		require.ErrorIs(t, clearErr, vercel.ErrDataCleanupRequired)
		require.ErrorContains(t, clearErr, "insert audit log updateVercelResourceProof")
		require.Empty(t, cloud.Snapshots(sandboxName))
		require.Equal(t, pending, read())

		del.AttemptID = "delete.3"
		require.NoError(t, newRouter(t, f.service).Delete(ctx, del))
		require.NoError(t, result(t, del.AttemptID))
		require.Empty(t, cloud.Snapshots(sandboxName))
		require.Nil(t, read())
		require.Error(t, f.service.SaveVercelProof(ctx, f.tenantA, f.target, inst.ID, pending, initial))
		require.Nil(t, read())
	})

	startLateCreate := func(t *testing.T) (provider.EnsureRequest, func()) {
		t.Helper()
		endpoint, created, resume := delayVercelCreate(t, cloud)
		f.exec(t, "UPDATE target_sandbox_configs SET endpoint=$2 WHERE target_id=$1", f.target, endpoint)
		late := newRequest(t)
		require.NoError(t, router.Ensure(ctx, late))
		select {
		case <-created:
		case got := <-results:
			t.Fatalf("unexpected report before the create response: %v", got.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return late, resume
	}
	t.Run("late create after target change", func(t *testing.T) {
		moved, resume := startLateCreate(t)
		f.exec(t, "UPDATE agent_instances SET target_id=$2 WHERE id=$1", moved.Instance.ID, f.alternate)
		resume()
		require.ErrorIs(t, result(t, moved.AttemptID), pgx.ErrNoRows)
		late, ok := cloud.Session(vercel.SandboxName(moved.Instance.ID))
		require.True(t, ok)
		require.False(t, late.InitRunning)
		require.Zero(t, len(late.Tokens))
		proof, err := f.service.LoadVercelProof(ctx, f.tenantA, f.alternate, moved.Instance.ID)
		require.NoError(t, err)
		require.Nil(t, proof)
	})
	t.Run("late create after cleanup", func(t *testing.T) {
		other := newRouter(t, f.service)
		deleted, resume := startLateCreate(t)
		del := provider.DeleteRequest{Instance: deleted.Instance, AttemptID: "delete.late"}
		require.NoError(t, other.Delete(ctx, del))
		require.NoError(t, result(t, del.AttemptID))
		require.Nil(t, cloud.Get(vercel.SandboxName(deleted.Instance.ID)))
		resume()
		require.ErrorIs(t, result(t, deleted.AttemptID), vercel.ErrOwnership)
		proof, err := f.service.LoadVercelProof(ctx, f.tenantA, f.target, deleted.Instance.ID)
		require.NoError(t, err)
		require.True(t, proof == nil, "the delayed create receipt must not restore a cleared proof")
	})
}

func delayVercelCreate(t *testing.T, cloud *verceltest.Server) (string, <-chan struct{}, func()) {
	t.Helper()
	created := make(chan struct{})
	release := make(chan struct{})
	delay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v3/sandboxes" {
			cloud.API.Config.Handler.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		cloud.API.Config.Handler.ServeHTTP(rec, r)
		if rec.Code >= 200 && rec.Code < 300 {
			close(created)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	t.Cleanup(delay.Close)
	resume := sync.OnceFunc(func() { close(release) })
	t.Cleanup(resume)
	return delay.URL, created, resume
}
