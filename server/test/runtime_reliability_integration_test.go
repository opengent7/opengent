//go:build integration

package test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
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
			// Equal timestamps exercise the ID tie-breaker in the page cursor.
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
	// A retry keeps the original grace even if the policy changes meanwhile.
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
	me := c.do(http.MethodGet, "/me", nil, bearer(w.adminA))
	expect(t, me, http.StatusOK, "")
	ctx := tenant.With(auth.WithIdentity(context.Background(), auth.Identity{UserID: me.str("id")}), tenant.Scope{TenantID: w.tenantA, Role: authz.TenantAdmin})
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
	// Empty plans still need increasing revisions so a removal can supersede an old install.
	inst := sqlc.AgentInstance{TenantID: w.tenantA, ProjectID: w.p1}
	first, err := s.InstancePayload(ctx, inst)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.InstancePayload(ctx, inst)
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

func TestCapabilityReconciliationRecoversFailedInstances(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	for _, name := range []string{"reconcile-first", "reconcile-second"} {
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": w.p1}, bearer(w.memberA), tenantHeader(w.slugA))
		expect(t, r, http.StatusAccepted, "")
		lp.waitState(t, instOf(r)["id"].(string), "running")
	}
	f.rt.failCapabilities.Store(true)
	ctx := context.Background()
	enqueue := func(tenantID string) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return lp.built.Lifecycle.Queue.EnqueueCapabilitySync(ctx, tx, tenantID, "")
		}); err != nil {
			t.Fatal(err)
		}
	}
	countJobs := func(condition string) int {
		t.Helper()
		var n int
		err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(DISTINCT args->>'instance_id') FROM river_job
WHERE kind='capability_sync' AND args->>'tenant_id'=$1 AND args->>'instance_id'<>'' AND `+condition, w.tenantA).Scan(&n)
		})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	enqueue(w.tenantA)
	eventually(t, "both instances get independent failed attempts", func() bool { return countJobs("cardinality(errors)>0") == 2 })
	// Simulate exhausted retries; the periodic job must create fresh work after recovery.
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE river_job SET state='discarded', finalized_at=now()
WHERE kind='capability_sync' AND args->>'tenant_id'=$1 AND args->>'instance_id'<>''`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.rt.failCapabilities.Store(false)
	pushes := f.rt.pushes.Load()
	enqueue("") // Same global job arguments used by the periodic scheduler.
	eventually(t, "periodic reconciliation reaches both recovered instances", func() bool {
		return countJobs("state='completed'") == 2 && f.rt.pushes.Load() >= pushes+2
	})
}
