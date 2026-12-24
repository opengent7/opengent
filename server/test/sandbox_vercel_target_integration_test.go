//go:build integration

package test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel/verceltest"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestVercelSandboxTarget(t *testing.T) {
	t.Run("normal", func(t *testing.T) { testVercelSandboxTarget(t, 0) })
	t.Run("single_503", func(t *testing.T) { testVercelSandboxTarget(t, 1) })
}

func testVercelSandboxTarget(t *testing.T, readFailures int) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Tunnel.EnrollPublicAddr, cfg.Tunnel.HubPublicAddr = "platform.opengent.test:8443", "platform.opengent.test:8444"
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := t.Context()
	f := verceltest.New(t.TempDir())
	f.FailFirstReadAfterResume = readFailures == 1
	t.Cleanup(f.Close)
	useDefaultRuntime(t, c, w.super, pushFakeRuntimeImage(t, f))
	runtimeAddr, _ := startFakeRuntimeAgent(t, lp.nodePlatform)
	rt := startFakeVercelRuntime(t, lp, f, runtimeAddr)
	driver := &vercel.Driver{
		HTTP: &http.Client{}, Registry: verceltest.Host(f.VCR), RegistryInsecure: true, PollInterval: 20 * time.Millisecond,
		ServerName: "localhost", PurgeWait: 5 * time.Second, Templates: lp.built.Targets, Proofs: lp.built.Targets,
	}
	lp.built.Lifecycle.Sandboxes.ReplaceFixtureDriver("vercel", driver)
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"vercel": driver})

	checkResponse := func(r response, wantStatus int, wantCode string) {
		t.Helper()
		if r.status != wantStatus || r.code() != wantCode {
			t.Fatalf("got HTTP %d, expected HTTP %d with code %q", r.status, wantStatus, wantCode)
		}
	}
	r := c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(w.adminA), h)
	checkResponse(r, http.StatusOK, "")
	items := r.body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected one sandbox driver, got %d", len(items))
	}
	d0 := items[0].(map[string]any)
	caps, limits := d0["capabilities"].(map[string]any), d0["limits"].(map[string]any)
	if d0["driver"] != "vercel" || caps["hibernate"] != "stop" || caps["persistence"] != "snapshot" || caps["max_run_seconds"] != float64(86400) ||
		limits["max_cpu_millis"] != float64(32000) || len(d0["egress_modes"].([]any)) != 1 || d0["egress_modes"].([]any)[0] != "tunnel" {
		t.Fatal("unexpected Vercel capabilities, limits or egress modes")
	}
	var planID string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT plan_id FROM tenants WHERE id = $1`, w.tenantA).Scan(&planID)
	}); err != nil {
		t.Fatal(err)
	}
	checkResponse(c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": true}, bearer(w.super)), http.StatusOK, "")
	t.Cleanup(func() {
		c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": false}, bearer(w.super))
	})

	body := func(opts map[string]any) map[string]any {
		return map[string]any{"name": "vercel", "type": "sandbox", "sandbox": map[string]any{
			"driver": "vercel", "hosting": "saas", "endpoint": "https://api.vercel.com", "max_concurrency": 2, "region": "US East",
			"data_processor": "Vercel Inc.", "acknowledge_data_processing": true, "options": opts,
		}}
	}
	checkResponse(c.do(http.MethodPost, "/targets", body(map[string]any{"team_id": f.TeamID}), bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPost, "/targets", body(map[string]any{"team_id": f.TeamID, "project_id": f.ProjectID, "region": "fra1"}), bearer(w.adminA), h)
	checkResponse(r, http.StatusCreated, "")
	target := r.str("id")
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE target_sandbox_configs SET endpoint = $1 WHERE target_id = $2`, f.API.URL, target)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	f.Plan = "hobby"
	r = c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": f.Token}, bearer(w.adminA), h)
	checkResponse(r, http.StatusOK, "")
	if chk := r.body["check"].(map[string]any); chk["ok"] != false || !strings.HasPrefix(chk["error"].(string), vercel.CheckPlanHobby) {
		t.Fatal("expected a Hobby plan rejection")
	}
	f.Plan = "pro"
	r = c.do(http.MethodPost, "/targets/"+target+"/sandbox-credential:verify", nil, bearer(w.adminA), h)
	checkResponse(r, http.StatusOK, "")
	if chk := r.body["check"].(map[string]any); chk["ok"] != true || !strings.Contains(strings.Join(anyStrings(chk["warnings"]), ","), vercel.WarningTokenNoExpiry) {
		t.Fatal("expected a Pro plan and no-expiry warning")
	}
	eventually(t, "runtime image synced to the VCR", func() bool {
		tpls, _ := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).body["sandbox"].(map[string]any)["templates"].([]any)
		return len(tpls) == 1 && tpls[0].(map[string]any)["status"] == "ready" && strings.HasPrefix(tpls[0].(map[string]any)["name"].(string), vercel.RuntimeRepository+":rt-")
	})
	tv := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h)
	checkResponse(tv, http.StatusOK, "")
	sbv := tv.body["sandbox"].(map[string]any)
	if tv.str("status") != "ready" || sbv["limits"].(map[string]any)["max_cpu_millis"] != float64(8000) || sbv["options"].(map[string]any)["region"] != "fra1" {
		t.Fatal("expected a ready Vercel target with the configured region and plan limits")
	}

	checkResponse(c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "vcl", "project_id": w.p1}, bearer(w.memberA), h)
	checkResponse(r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	name := vercel.SandboxName(id)
	waitState := func(state string) {
		t.Helper()
		eventuallyFor(t, time.Minute, "Vercel instance "+state, func() bool {
			current := lp.instance(w.adminA, id)
			if current.str("state") == "failed" {
				t.Fatalf("Vercel instance failed while waiting for %s", state)
			}
			return current.status == http.StatusOK && current.str("state") == state && current.str("target_id") == target
		})
	}
	waitState("running")
	sb := f.Get(name)
	if sb == nil || sb.Sessions != 1 || sb.SnapshotExpiration != 0 || sb.KeepLast != 1 || !sb.Persistent || sb.Region != "fra1" || sb.CreateBody["env"] != nil {
		t.Fatal("expected one persistent Vercel session with snapshot retention, configured region and no creation environment")
	}
	first := checkVercelBoot(t, lp, f, rt, id, 1)
	checkVercelRedemptions(t, lp, id, first.session.Tokens[0])

	checkResponse(c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	waitState("hibernated")
	eventually(t, "tunnel closed after stop", func() bool { return !lp.hub.Connected(id) })
	sb, snapshots := f.Get(name), f.Snapshots(name)
	if sb == nil || sb.Status != "stopped" || sb.Session != nil || len(snapshots) != 1 ||
		snapshots[0].SourceSessionID != first.session.ID || snapshots[0].ID != sb.CurrentSnapshot || snapshots[0].Status != "created" {
		t.Fatal("expected one completed snapshot of the stopped session")
	}
	if _, err := os.Stat(first.session.StateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the first session retained its runtime identity after stop")
	}

	checkResponse(c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	waitState("running")
	second := checkVercelBoot(t, lp, f, rt, id, 2)
	if second.session.ID == first.session.ID || second.session.StateDir == first.session.StateDir || second.session.Tokens[0] == first.session.Tokens[0] {
		t.Fatal("the cold start reused a session, identity directory or bootstrap token")
	}
	if second.serial == first.serial || second.generation == first.generation || lp.built.InstanceTunnels.ValidateInstanceTunnel(ctx, id, first.serial) == nil {
		t.Fatal("the cold start did not replace the certificate and tunnel or still accepted the old certificate")
	}
	checkVercelRedemptions(t, lp, id, first.session.Tokens[0], second.session.Tokens[0])
	if sb := f.Get(name); sb == nil || sb.Sessions != 2 || sb.CurrentSnapshot != snapshots[0].ID {
		t.Fatal("expected the second session to use the first session's snapshot")
	}
	if failures := f.ResumeReadFailures(); failures != readFailures {
		t.Fatalf("got %d HTTP 503 responses on reads after resume, want %d", failures, readFailures)
	}

	checkResponse(c.do(http.MethodDelete, "/instances/"+id+"?force=true", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	eventually(t, "instance purged", func() bool { return lp.instance(w.adminA, id).status == http.StatusNotFound })
	eventually(t, "tunnel closed after purge", func() bool { return !lp.hub.Connected(id) })
	if f.Get(name) != nil || len(f.Snapshots(name)) != 0 {
		t.Fatal("the purge left the sandbox or its snapshots")
	}
	if _, err := os.Stat(second.session.StateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the purge left the second session's runtime identity")
	}
	var proofExists bool
	err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM vercel_resource_proofs WHERE tenant_id=$1 AND instance_id=$2)`, w.tenantA, id).Scan(&proofExists)
	})
	if err != nil || proofExists {
		t.Fatal("could not confirm removal of the Vercel resource proof")
	}
	checkVercelResumeOnce(t, f, name)
}

type vercelBoot struct {
	session    verceltest.SessionState
	serial     string
	generation string
}

func checkVercelBoot(t *testing.T, lp *lifecyclePlatform, f *verceltest.Server, rt *fakeVercelRuntime, id string, boot int) vercelBoot {
	t.Helper()
	eventually(t, "running instance tunnel", func() bool { return lp.hub.Connected(id) })
	session, ok := f.Session(vercel.SandboxName(id))
	if !ok || session.ID == "" || !session.Mounted || !session.InitRunning || session.InitEnv["OPENGENT_INSTANCE_ID"] != id {
		t.Fatalf("boot %d lacks a running init with mounted state for this instance", boot)
	}
	if len(session.Tokens) != 1 || !strings.HasPrefix(session.Tokens[0], tunnel.InstanceTokenPrefix) {
		t.Fatalf("boot %d expected one instance token delivery, got %d deliveries", boot, len(session.Tokens))
	}
	for key, value := range session.InitEnv {
		if key == service.EnvTunnelToken || key == "OG_TOKEN" || strings.Contains(value, tunnel.InstanceTokenPrefix) || strings.Contains(value, f.Token) {
			t.Fatalf("boot %d exposed a credential in the init environment", boot)
		}
	}
	for _, suffix := range []string{"", ".tmp", ".claimed", ".pending"} {
		if _, err := os.Stat(filepath.Join(session.StateDir, "identity", runtimeagent.BootstrapTokenFile+suffix)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("boot %d retained a bootstrap token file after enrollment", boot)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var inst sqlc.AgentInstance
	err := db.WithScope(ctx, store.Scope{TenantID: lp.w.tenantA, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: lp.w.tenantA, ID: id})
		return err
	})
	if err != nil {
		t.Fatalf("boot %d could not load the instance identity (%T)", boot, err)
	}
	proof, err := lp.built.Targets.LoadVercelProof(ctx, lp.w.tenantA, inst.TargetID.String, id)
	if err != nil || len(proof) == 0 || bytes.Contains(proof, []byte(session.Tokens[0])) || bytes.Contains(proof, []byte(f.Token)) {
		t.Fatalf("boot %d expected a persisted resource proof without raw credentials", boot)
	}
	serial := inst.TunnelCertSerial
	enrolled := rt.enrollments(id)
	if len(enrolled) != boot || enrolled[boot-1].sessionID != session.ID || enrolled[boot-1].serial != serial || serial == "" {
		t.Fatalf("boot %d expected a new enrollment with the session's certificate, got %d enrollments", boot, len(enrolled))
	}
	gen := lp.hub.StreamGeneration(id)
	if gen == "" || lp.built.InstanceTunnels.ValidateInstanceTunnel(ctx, id, serial) != nil {
		t.Fatalf("boot %d lacks an active tunnel with a valid certificate", boot)
	}
	runtime, err := lp.built.Lifecycle.Controller.RuntimeStatus(ctx, inst)
	if err != nil || !runtime.Ready || !runtime.RuntimeRunning {
		t.Fatalf("boot %d failed the runtime readiness check through the tunnel", boot)
	}
	return vercelBoot{session: session, serial: serial, generation: gen}
}

func checkVercelRedemptions(t *testing.T, lp *lifecyclePlatform, id string, tokens ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	before := lp.instanceCertSerial(t, id)
	hashes := make([]string, len(tokens))
	for i, token := range tokens {
		hashes[i] = auth.HashToken(token)
		enrollment, err := tunnel.Enroll(ctx, lp.enrollAddr, "localhost", tunnel.CertificateFingerprint(lp.built.CA.Certificate()), token, &tunnelv1.NodeInfo{Hostname: id})
		if enrollment != nil || status.Code(err) != codes.PermissionDenied {
			t.Fatalf("expected PermissionDenied replaying boot %d's token, got %s", i+1, status.Code(err))
		}
	}
	if lp.instanceCertSerial(t, id) != before {
		t.Fatal("replaying a delivered token changed the instance certificate")
	}
	var total, matched int
	err := db.WithScopeTx(ctx, store.Scope{TenantID: lp.w.tenantA, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*), count(DISTINCT token_hash) FILTER (WHERE token_hash = ANY($3::text[]) AND used_at IS NOT NULL)
			FROM instance_tunnel_tokens WHERE tenant_id=$1 AND instance_id=$2`, lp.w.tenantA, id, hashes).Scan(&total, &matched)
	})
	if err != nil {
		t.Fatalf("could not verify delivered tokens against the instance's token records (%T)", err)
	}
	if total != len(tokens) || matched != len(tokens) {
		t.Fatalf("for %d delivered tokens got %d issued rows and %d matching consumed rows", len(tokens), total, matched)
	}
	for _, action := range []string{"issueInstanceTunnelToken", "redeemInstanceTunnelToken"} {
		if got := auditCount(t, action, id, "success"); got != len(tokens) {
			t.Fatalf("got %d successful %s events for %d deliveries", got, action, len(tokens))
		}
	}
}
