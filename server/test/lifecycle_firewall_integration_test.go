//go:build integration

package test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestLifecyclePausesStartupUntilHostFirewallRecovers(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, nodeID := lp.setupFakeNode(t)

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "firewall-pause", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "stopped")

	baseline := f.count(f.ensures, id)
	setNodeFirewallHealthy(t, nodeID, false)
	r = c.do(http.MethodPost, "/instances/"+id+":start", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	opID := opOf(r)["id"].(string)
	time.Sleep(3 * time.Second)
	if got := f.count(f.ensures, id); got != baseline {
		t.Fatalf("unhealthy node received Ensure %d times, baseline %d", got, baseline)
	}
	phase, attempts, status := operationProgress(t, w.tenantA, opID)
	if phase != "ensure" || attempts != 0 || status != "running" {
		t.Fatalf("paused operation = phase %q attempts %d status %q, want ensure/0/running", phase, attempts, status)
	}

	// A tenant or policy stop that arrives while startup is paused wins over
	// firewall recovery: the controller must not start and then stop the instance.
	setInstanceDesiredState(t, w.tenantA, id, "stopped")
	lp.waitState(t, id, "stopped")
	_, _, status = operationProgress(t, w.tenantA, opID)
	if status != "succeeded" {
		t.Fatalf("superseded startup operation status = %q, want succeeded", status)
	}
	setNodeFirewallHealthy(t, nodeID, true)
	time.Sleep(2 * time.Second)
	if got := f.count(f.ensures, id); got != baseline {
		t.Fatalf("desired stopped instance restarted after firewall recovery: ensures %d, want %d", got, baseline)
	}
	if got := lp.instance(w.memberA, id).str("state"); got != "stopped" {
		t.Fatalf("desired stopped instance state after firewall recovery = %q", got)
	}

	// A later explicit start sets desired_state back to running and may proceed.
	expect(t, c.do(http.MethodPost, "/instances/"+id+":start", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")

	// A restart may still release compute during an incident, but its startup
	// half must wait until host firewall enforcement is healthy again.
	baseline = f.count(f.ensures, id)
	setNodeFirewallHealthy(t, nodeID, false)
	r = c.do(http.MethodPost, "/instances/"+id+":restart", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	opID = opOf(r)["id"].(string)
	eventually(t, "restart stops during firewall incident", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.state[id] == "stopped"
	})
	// 等控制器把操作推进到启动阶段（负载高时轮询会晚于固定的等待时间），再确认启动在防火墙恢复前一直暂停。
	eventually(t, "restart reaches its paused startup phase", func() bool {
		phase, attempts, status = operationProgress(t, w.tenantA, opID)
		return phase == "ensure" && attempts == 0 && status == "running"
	})
	time.Sleep(2 * time.Second)
	if got := f.count(f.ensures, id); got != baseline {
		t.Fatalf("restart bypassed unhealthy firewall with %d Ensure calls, want %d", got, baseline)
	}
	phase, attempts, status = operationProgress(t, w.tenantA, opID)
	if phase != "ensure" || attempts != 0 || status != "running" {
		t.Fatalf("paused restart = phase %q attempts %d status %q, want ensure/0/running", phase, attempts, status)
	}
	setNodeFirewallHealthy(t, nodeID, true)
	lp.waitState(t, id, "running")
}

func TestHostFirewallEnsureFailuresDoNotExhaustProviderAttempts(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "firewall-race", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "stopped")

	baseline := f.count(f.ensures, id)
	f.mu.Lock()
	f.ensureErrorCode = "HOST_FIREWALL_UNHEALTHY"
	f.mu.Unlock()
	f.failEnsure.Store(true)
	r = c.do(http.MethodPost, "/instances/"+id+":start", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	opID := opOf(r)["id"].(string)
	eventually(t, "firewall guard retries remain pending", func() bool {
		return f.count(f.ensures, id) >= baseline+4
	})
	_, attempts, status := operationProgress(t, w.tenantA, opID)
	if status != "running" || attempts > 1 {
		t.Fatalf("firewall guard operation = attempts %d status %q, want pending with refunded attempt", attempts, status)
	}
	if got := lp.instance(w.memberA, id).str("state"); got == "failed" {
		t.Fatal("host firewall safety failures must not permanently fail the instance")
	}

	f.failEnsure.Store(false)
	lp.waitState(t, id, "running")
	_, attempts, status = operationProgress(t, w.tenantA, opID)
	if status != "succeeded" {
		t.Fatalf("recovered operation = attempts %d status %q, want succeeded", attempts, status)
	}
}

func setNodeFirewallHealthy(t *testing.T, nodeID string, healthy bool) {
	t.Helper()
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE target_nodes
			SET firewall_healthy = $2, firewall_status = CASE WHEN $2 THEN 'healthy' ELSE 'unhealthy' END
			WHERE id = $1`, nodeID, healthy)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func setInstanceDesiredState(t *testing.T, tenantID, instanceID, desired string) {
	t.Helper()
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{
			TenantID: tenantID, ID: instanceID, DesiredState: desired,
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func operationProgress(t *testing.T, tenantID, operationID string) (string, int32, string) {
	t.Helper()
	ctx := context.Background()
	var phase, status string
	var attempts int32
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT phase, phase_attempts, status FROM operations WHERE tenant_id = $1 AND id = $2`, tenantID, operationID).
			Scan(&phase, &attempts, &status)
	}); err != nil {
		t.Fatal(err)
	}
	return phase, attempts, status
}
