//go:build integration

package test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type countedActivity struct{ instances map[string]bool }

func (a *countedActivity) Activity(_ context.Context, inst sqlc.AgentInstance) (runtimeagent.Activity, error) {
	a.instances[inst.ID] = true
	return runtimeagent.Activity{Known: false}, nil
}

func TestIdleSweepReachesLaterPages(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	expect(t, c.do(http.MethodPut, "/lifecycle-policies/tenant/"+w.tenantA, map[string]any{"idle_timeout_minutes": 0}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/lifecycle-policies/project/"+w.p2, map[string]any{"idle_timeout_minutes": 10}, bearer(w.adminA), h), http.StatusOK, "")
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "page-template", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	ctx := context.Background()
	var eligible string
	err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for n := range 501 {
			project := w.p1
			cloneID := fmt.Sprintf("%s-page-%03d", id, n)
			if n == 500 {
				project, eligible = w.p2, cloneID
			}
			_, err := tx.Exec(ctx, `INSERT INTO agent_instances
SELECT (jsonb_populate_record(NULL::agent_instances, to_jsonb(i) || jsonb_build_object(
 'id', $1::text, 'name', $1::text, 'project_id', $2::text, 'state', 'running',
 'state_changed_at', now()-interval '2 days', 'last_active_at', NULL, 'keep_awake_until', NULL))).*
FROM agent_instances i WHERE i.tenant_id=$3 AND i.id=$4`, cloneID, project, w.tenantA, id)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `DELETE FROM agent_instances WHERE tenant_id=$1 AND id LIKE $2`, w.tenantA, id+"-page-%")
			return err
		}); err != nil {
			t.Error(err)
		}
	})
	a := &countedActivity{instances: make(map[string]bool)}
	s := service.NewIdleService(db, nil, a, audit.NewRecorder(clock.Real{}), discard)
	if err := s.SweepIdle(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !a.instances[eligible] {
		t.Fatal("eligible instance after 500 never-hibernate instances was not inspected")
	}
}

func TestHibernateUsesPolicyGrace(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	expect(t, c.do(http.MethodPut, "/lifecycle-policies/tenant/"+w.tenantA, map[string]any{"hibernate_grace_seconds": 300}, bearer(w.adminA), h), http.StatusOK, "")
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "policy-grace", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	r = c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")
	if got := f.stopGrace.Load(); got != 300 {
		t.Fatalf("node grace = %d, want policy's 300 seconds", got)
	}
	if err := db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var opID string
		if err := tx.QueryRow(context.Background(), `SELECT id FROM operations WHERE tenant_id=$1 AND instance_id=$2 AND type='hibernate'`, w.tenantA, id).Scan(&opID); err != nil {
			return err
		}
		grace, err := q.PinOperationStopGrace(context.Background(), sqlc.PinOperationStopGraceParams{TenantID: w.tenantA, ID: opID, GraceSeconds: 10})
		if err == nil && (!grace.Valid || grace.Int32 != 300) {
			t.Fatalf("retry grace = %v, want 300", grace)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

type capabilitySyncFunc func(context.Context, pgx.Tx, string, string) error

func (f capabilitySyncFunc) EnqueueCapabilitySync(ctx context.Context, tx pgx.Tx, tenantID, instanceID string) error {
	return f(ctx, tx, tenantID, instanceID)
}

func TestCapabilityChangeAndQueueAreAtomic(t *testing.T) {
	c, built := newNodeClientWith(t, nil)
	w := setupWorld(t, c)
	r := c.do(http.MethodPost, "/skills", map[string]any{"scope": "tenant", "name": "atomic"}, bearer(w.adminA), tenantHeader(w.slugA))
	expect(t, r, http.StatusCreated, "")
	id := r.str("id")
	adminID := userIDOf(t, c, w.adminA)
	ctx := tenant.With(auth.WithIdentity(context.Background(), auth.Identity{UserID: adminID}), tenant.Scope{TenantID: w.tenantA, Role: authz.TenantAdmin})
	s := service.NewCapabilityService(db, audit.NewRecorder(clock.Real{}), nil, nil, discard)
	queueErr := errors.New("queue unavailable")
	s.SetSyncer(capabilitySyncFunc(func(ctx context.Context, tx pgx.Tx, tenantID, instanceID string) error {
		if err := built.Lifecycle.Queue.EnqueueCapabilitySync(ctx, tx, tenantID, instanceID); err != nil {
			return err
		}
		return queueErr
	}))
	description := "updated"
	if _, err := s.UpdateSkill(ctx, id, service.SkillInput{Description: &description}); !errors.Is(err, queueErr) {
		t.Fatalf("update error = %v, want queue failure", err)
	}
	check := func(wantDescription string, wantJobs int) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
			skill, err := q.GetSkill(ctx, sqlc.GetSkillParams{TenantID: w.tenantA, ID: id})
			if err != nil {
				return err
			}
			var jobs int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind='capability_sync' AND args->>'tenant_id'=$1`, w.tenantA).Scan(&jobs); err != nil {
				return err
			}
			if skill.Description != wantDescription || jobs != wantJobs {
				t.Fatalf("description/jobs = %q/%d, want %q/%d", skill.Description, jobs, wantDescription, wantJobs)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	check("", 0)
	s.SetSyncer(built.Lifecycle.Queue)
	if _, err := s.UpdateSkill(ctx, id, service.SkillInput{Description: &description}); err != nil {
		t.Fatal(err)
	}
	check(description, 1)
	image := fakeDigestImage()
	runtimeID := useDefaultRuntime(t, c, w.super, image)
	var inst sqlc.AgentInstance
	if err := db.WithTenant(ctx, w.tenantA, "", func(q *sqlc.Queries) error {
		var err error
		inst, err = q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: ids.New(ids.Instance), TenantID: w.tenantA, ProjectID: w.p1, OwnerID: adminID, Name: "empty-plan",
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: runtimeID, Image: image, SandboxLevel: "standard",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	first, err := s.InstancePayloadWithReadiness(ctx, inst, true, domain.SecretDeliveryReadiness{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.InstancePayloadWithReadiness(ctx, inst, true, domain.SecretDeliveryReadiness{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Revision <= 0 || second.Revision <= first.Revision || len(second.Skills) != 0 {
		t.Fatalf("empty plan revisions = %d, %d; skills = %d", first.Revision, second.Revision, len(second.Skills))
	}
}

func TestManagedOnlyCapabilityPolicyAndQueueAreAtomic(t *testing.T) {
	c, built := newNodeClientWith(t, nil)
	w := setupWorld(t, c)
	ctx := tenant.With(auth.WithIdentity(context.Background(), auth.Identity{UserID: mustUserID(t, c, w.adminA)}), tenant.Scope{TenantID: w.tenantA, Role: authz.TenantAdmin})
	s := service.NewTenantService(db, audit.NewRecorder(clock.Real{}), nil, nil)
	queueErr := errors.New("queue unavailable")
	s.SetCapabilitySyncer(capabilitySyncFunc(func(ctx context.Context, tx pgx.Tx, tenantID, instanceID string) error {
		if tenantID != w.tenantA || instanceID != "" {
			t.Fatalf("policy must enqueue tenant fanout, got tenant %q instance %q", tenantID, instanceID)
		}
		if err := built.Lifecycle.Queue.EnqueueCapabilitySync(ctx, tx, tenantID, instanceID); err != nil {
			return err
		}
		return queueErr
	}))
	policy := domain.DefaultSecurityPolicy()
	policy.AllowMemberCapabilities = false
	if _, err := s.SetSecurityPolicy(ctx, policy, service.SecurityPolicyOptions{}); !errors.Is(err, queueErr) {
		t.Fatalf("set policy error = %v, want queue failure", err)
	}
	check := func(wantAllow bool, wantJobs int) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
			raw, err := q.GetTenantSecurityPolicy(ctx, w.tenantA)
			if err != nil {
				return err
			}
			got, err := domain.ParseSecurityPolicy(raw)
			if err != nil {
				return err
			}
			var jobs int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM river_job WHERE kind='capability_sync' AND args->>'tenant_id'=$1`, w.tenantA).Scan(&jobs); err != nil {
				return err
			}
			if got.AllowMemberCapabilities != wantAllow || jobs != wantJobs {
				t.Fatalf("allow_member_capabilities/jobs = %v/%d, want %v/%d", got.AllowMemberCapabilities, jobs, wantAllow, wantJobs)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	check(true, 0)
	s.SetCapabilitySyncer(built.Lifecycle.Queue)
	if _, err := s.SetSecurityPolicy(ctx, policy, service.SecurityPolicyOptions{}); err != nil {
		t.Fatal(err)
	}
	check(false, 1)
}

func useIsolatedTestDatabase(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(ctx) })
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal("invalid test database URL")
	}
	name := "isolated_" + ids.New(ids.Operation)
	identifier := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+identifier); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(ctx, "DROP DATABASE "+identifier); err != nil {
			t.Error(err)
		}
	})
	u.Path = "/" + name
	if err := store.Migrate(ctx, u.String(), discard); err != nil {
		t.Fatal(err)
	}
	isolated, err := store.Open(ctx, u.String(), 10, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(isolated.Close)
	shared, passwordFile := db, initialPasswordFile
	dir := t.TempDir()
	t.Cleanup(func() {
		db, initialPasswordFile = shared, passwordFile
	})
	db, initialPasswordFile = isolated, filepath.Join(dir, "initial-admin-password")
}

func TestCapabilityReconciliationRecoversFailedInstances(t *testing.T) {
	useIsolatedTestDatabase(t)
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	queueDB := lp.built.DB
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	var runtimes []*fakeRuntime
	h := tenantHeader(w.slugA)
	for _, name := range []string{"reconcile-first", "reconcile-second"} {
		created := c.do(http.MethodPost, "/targets", map[string]any{"name": name, "type": "docker"}, bearer(w.adminA), h)
		expect(t, created, http.StatusCreated, "")
		target := created.str("id")
		node, _ := lp.setupFakeNodeForTarget(t, target)
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": w.p1, "target_id": target}, bearer(w.memberA), h)
		expect(t, r, http.StatusAccepted, "")
		if got := lp.waitState(t, instOf(r)["id"].(string), "running"); got.str("target_id") != target {
			t.Fatal("reconciliation instance was scheduled to the wrong target")
		}
		node.rt.failCapabilities.Store(true)
		runtimes = append(runtimes, node.rt)
	}
	ctx := context.Background()
	enqueue := func(tenantID string) int64 {
		t.Helper()
		var fanoutID int64
		if err := queueDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := lp.built.Lifecycle.Queue.EnqueueCapabilitySync(ctx, tx, tenantID, ""); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT max(id) FROM river_job
WHERE kind='capability_sync' AND args->>'tenant_id'=$1 AND NOT (args ? 'instance_id')`, tenantID).Scan(&fanoutID)
		}); err != nil {
			t.Fatal(err)
		}
		return fanoutID
	}
	countJobs := func(after int64, condition string) int {
		t.Helper()
		var n int
		err := queueDB.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(DISTINCT args->>'instance_id') FROM river_job
WHERE kind='capability_sync' AND args->>'tenant_id'=$1 AND args->>'instance_id'<>'' AND id>$2 AND `+condition, w.tenantA, after).Scan(&n)
		})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	const rejected = "cardinality(errors)>0 AND errors[1]->>'error' LIKE '%PUT /v1/capabilities: status 503%'"
	failed := enqueue(w.tenantA)
	eventually(t, "both instances get independent failed attempts", func() bool {
		return countJobs(failed, rejected) == 2
	})
	first, second := runtimes[0], runtimes[1]
	firstBefore, secondBefore := first.pushes.Load(), second.pushes.Load()
	first.failCapabilities.Store(false)
	partial := enqueue(w.tenantA)
	eventually(t, "one instance recovers while the other still rejects capabilities", func() bool {
		return first.pushes.Load() > firstBefore && second.pushes.Load() == secondBefore &&
			countJobs(partial, "state='completed'") == 1 && countJobs(partial, rejected) == 1
	})
	if err := queueDB.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE river_job SET state='discarded', finalized_at=now()
WHERE kind='capability_sync' AND args->>'tenant_id'=$1 AND args->>'instance_id'<>'' AND state IN ('available','retryable','scheduled')`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	firstBefore = first.pushes.Load()
	second.failCapabilities.Store(false)
	recovery := enqueue("")
	eventually(t, "periodic reconciliation reaches both recovered instances", func() bool {
		return countJobs(recovery, "state='completed'") == 2 &&
			first.pushes.Load() > firstBefore && second.pushes.Load() > secondBefore
	})
}
