//go:build integration

package test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel/verceltest"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type accountWarningDriver struct{ fakeSandboxDriver }

func (accountWarningDriver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	c := fakeSandboxDriver{}.Check(ctx, t)
	if c.OK() {
		c.Warnings = []string{"daytona_network_tier_unknown"}
	}
	return c
}

func (accountWarningDriver) AccountWarnings() map[string]string {
	return map[string]string{"daytona_network_tier_unknown": "the network tier could not be read"}
}

func auditParams(t *testing.T, tenantID, action string) map[string]any {
	t.Helper()
	ctx := context.Background()
	var raw []byte
	scope := store.Scope{TenantID: tenantID}
	if tenantID == "" {
		scope = store.Scope{Platform: true}
	}
	require.NoError(t, db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT params_digest FROM audit_logs WHERE action = $1 AND ($2 = '' OR tenant_id = $2) ORDER BY created_at DESC, id DESC LIMIT 1`,
			action, tenantID).Scan(&raw)
	}))
	out := map[string]any{}
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

func TestSandboxDriverOfferingSwitch(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": fakeSandboxDriver{}, "e2b": fakeSandboxDriver{}})
	t.Cleanup(func() {
		if _, err := db.DB().ExecContext(context.Background(), `UPDATE platform_settings SET sandbox_drivers = '{}' WHERE id = 'default'`); err != nil {
			t.Errorf("reset sandbox driver settings: %v", err)
		}
	})
	listed := func() []string {
		r := c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
		var out []string
		for _, it := range r.body["items"].([]any) {
			out = append(out, it.(map[string]any)["driver"].(string))
		}
		return out
	}
	e2b := func(name string) response {
		return c.do(http.MethodPost, "/targets", map[string]any{"name": name, "type": "sandbox", "sandbox": map[string]any{
			"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:3000", "max_concurrency": 2,
		}}, bearer(w.adminA), h)
	}

	r := c.do(http.MethodGet, "/platform/sandbox-driver-settings", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if len(r.body["hidden_drivers"].([]any)) != 0 || len(r.body["registered_drivers"].([]any)) != 6 {
		t.Fatalf("defaults: %v", r.body)
	}
	if got := listed(); !slices.Equal(got, []string{"e2b", "opensandbox"}) {
		t.Fatalf("drivers by default: %v", got)
	}
	r = e2b("before")
	expect(t, r, http.StatusCreated, "")
	existing := r.str("id")
	if r.body["sandbox"].(map[string]any)["driver_offered"] != true {
		t.Fatalf("offered: %v", r.body)
	}

	expect(t, c.do(http.MethodGet, "/platform/sandbox-driver-settings", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/platform/sandbox-driver-settings", map[string]any{"hidden_drivers": []string{}}, bearer(w.adminA)),
		http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/platform/sandbox-driver-settings", map[string]any{"hidden_drivers": []string{"e2b", "e2b"}}, bearer(w.super)),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/platform/sandbox-driver-settings", map[string]any{"hidden_drivers": []string{"docker"}}, bearer(w.super)),
		http.StatusBadRequest, "INVALID_ARGUMENT")

	r = c.do(http.MethodPut, "/platform/sandbox-driver-settings", map[string]any{"hidden_drivers": []string{"vercel", "e2b"}}, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if got := anyStrings(r.body["hidden_drivers"]); !slices.Equal(got, []string{"e2b", "vercel"}) {
		t.Fatalf("hidden: %v", got)
	}
	if p := auditParams(t, "", "updateSandboxDriverSettings"); len(anyStrings(p["hidden_drivers"])) != 2 || len(anyStrings(p["previous_hidden_drivers"])) != 0 {
		t.Fatalf("audit: %v", p)
	}
	if got := listed(); !slices.Equal(got, []string{"opensandbox"}) {
		t.Fatalf("drivers with e2b hidden: %v", got)
	}
	r = e2b("after")
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if d := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "driver_not_offered" || d["field"] != "sandbox.driver" {
		t.Fatalf("details: %v", r.body)
	}
	tv := c.do(http.MethodGet, "/targets/"+existing, nil, bearer(w.adminA), h)
	expect(t, tv, http.StatusOK, "")
	if tv.body["sandbox"].(map[string]any)["driver_offered"] != false {
		t.Fatalf("existing target: %v", tv.body)
	}
	expect(t, c.do(http.MethodPut, "/targets/"+existing+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h), http.StatusOK, "")
	if got := c.do(http.MethodGet, "/targets/"+existing, nil, bearer(w.adminA), h).str("status"); got != "ready" {
		t.Fatalf("an existing target of a hidden driver keeps working: %s", got)
	}

	expect(t, c.do(http.MethodPut, "/platform/sandbox-driver-settings", map[string]any{"hidden_drivers": []string{}}, bearer(w.super)), http.StatusOK, "")
	expect(t, e2b("again"), http.StatusCreated, "")
}

func TestSandboxTargetSettingsAPI(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": accountWarningDriver{}})
	create := func(name string, settings map[string]any) response {
		sb := map[string]any{"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8090", "max_concurrency": 2}
		if settings != nil {
			sb["settings"] = settings
		}
		return c.do(http.MethodPost, "/targets", map[string]any{"name": name, "type": "sandbox", "sandbox": sb}, bearer(w.adminA), h)
	}
	settingsOf := func(r response) map[string]any {
		return r.body["sandbox"].(map[string]any)["settings"].(map[string]any)
	}

	r := create("defaults", nil)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	s := settingsOf(r)
	if s["strict_account_checks"] != false || s["custom_images"] != true || len(s) != 2 {
		t.Fatalf("defaults (vercel-only items omitted): %v", s)
	}
	r = create("vercel-only", map[string]any{"snapshot_retention": 2})
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["field"] != "sandbox.settings" {
		t.Fatalf("details: %v", r.body)
	}
	r = create("strict", map[string]any{"strict_account_checks": true, "custom_images": false})
	expect(t, r, http.StatusCreated, "")
	if s := settingsOf(r); s["strict_account_checks"] != true || s["custom_images"] != false {
		t.Fatalf("created with settings: %v", s)
	}

	r = c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if chk := r.body["check"].(map[string]any); chk["ok"] != true || !slices.Contains(anyStrings(chk["warnings"]), "daytona_network_tier_unknown") {
		t.Fatalf("lenient check: %v", r.body)
	}
	status := func() (string, map[string]any) {
		r := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
		return r.str("status"), r.body["sandbox"].(map[string]any)["check"].(map[string]any)
	}
	if st, _ := status(); st != "ready" {
		t.Fatalf("status: %s", st)
	}

	r = c.do(http.MethodPatch, "/targets/"+target, map[string]any{"sandbox_settings": map[string]any{"strict_account_checks": true}}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "not_ready" || settingsOf(r)["custom_images"] != true {
		t.Fatalf("strict on: %v", r.body)
	}
	st, chk := status()
	if st != "not_ready" || chk["ok"] != false || !strings.HasPrefix(chk["error"].(string), "daytona_network_tier_unknown: ") ||
		slices.Contains(anyStrings(chk["warnings"]), "daytona_network_tier_unknown") {
		t.Fatalf("strict check: %s %v", st, chk)
	}
	p := auditParams(t, w.tenantA, "updateTarget")
	if p["sandbox_settings"].(map[string]any)["strict_account_checks"] != true ||
		p["previous_sandbox_settings"].(map[string]any)["strict_account_checks"] != false || p["healthy"] != false {
		t.Fatalf("audit: %v", p)
	}
	r = c.do(http.MethodPost, "/targets/"+target+"/sandbox-credential:verify", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.body["check"].(map[string]any)["ok"] != false {
		t.Fatalf("verify under strict checks: %v", r.body)
	}
	r = c.do(http.MethodGet, "/targets/"+target+"/sandbox-credential", nil, bearer(w.adminA), h)
	if r.body["check"].(map[string]any)["ok"] != false {
		t.Fatalf("credential under strict checks: %v", r.body)
	}

	r = c.do(http.MethodPatch, "/targets/"+target, map[string]any{"sandbox_settings": map[string]any{"strict_account_checks": false}}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if st, chk := status(); st != "ready" || chk["ok"] != true {
		t.Fatalf("strict off: %s %v", st, chk)
	}

	r = c.do(http.MethodPatch, "/targets/"+target, map[string]any{"sandbox_settings": map[string]any{"resource_shape": "reject"}}, bearer(w.adminA), h)
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["field"] != "sandbox_settings" {
		t.Fatalf("details: %v", r.body)
	}
	dr := c.do(http.MethodPost, "/targets", map[string]any{"name": "docker-1", "type": "docker"}, bearer(w.adminA), h)
	expect(t, dr, http.StatusCreated, "")
	expect(t, c.do(http.MethodPatch, "/targets/"+dr.str("id"), map[string]any{"sandbox_settings": map[string]any{"custom_images": false}}, bearer(w.adminA), h),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{"sandbox_settings": map[string]any{"custom_images": false}}, bearer(w.memberA), h),
		http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{"sandbox_settings": map[string]any{"custom_images": false}}, bearer(w.super), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")
	if s := settingsOf(c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h)); s["custom_images"] != true {
		t.Fatalf("rejected changes must not apply: %v", s)
	}
}

func TestSandboxTemplateRecordDuringSettingsUpdate(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	w := setupWorld(t, c)
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": fakeSandboxDriver{}})
	r := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "template-lock", "type": "sandbox",
		"sandbox": map[string]any{"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8090", "max_concurrency": 2},
	}, bearer(w.adminA), tenantHeader(w.slugA))
	expect(t, r, http.StatusCreated, "")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	target := sandbox.Target{TenantID: w.tenantA, ID: r.str("id"), Driver: "opensandbox"}
	tpl := sandbox.Template{Name: "test", Image: "runtime", Status: "building"}
	var updated sqlc.TargetSandboxConfig
	written := make(chan error, 1)
	err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.LockTarget(ctx, sqlc.LockTargetParams{TenantID: target.TenantID, ID: target.ID}); err != nil {
			return err
		}
		cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: target.TenantID, TargetID: target.ID})
		if err != nil {
			return err
		}
		target.ConfigurationRevision = cfg.ConfigurationRevision
		go func() { written <- built.Targets.RecordSandboxTemplate(ctx, target, tpl) }()
		for {
			var waiting bool
			err := db.Pool().QueryRow(ctx, `SELECT EXISTS (
				SELECT 1 FROM pg_locks WHERE NOT granted AND $1::int = ANY(pg_blocking_pids(pid))
			)`, tx.Conn().PgConn().PID()).Scan(&waiting)
			if err != nil {
				return err
			}
			if waiting {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		updated, err = q.SetTargetSandboxSettings(ctx, sqlc.SetTargetSandboxSettingsParams{
			TenantID: target.TenantID, TargetID: target.ID, Healthy: cfg.Healthy,
			Settings: []byte(`{"strict_account_checks":true}`),
		})
		return err
	})
	require.NoError(t, err)
	var stale *errs.Error
	require.ErrorAs(t, <-written, &stale)
	require.Equal(t, errs.CodeConflict, stale.Code)
	target.ConfigurationRevision = updated.ConfigurationRevision
	require.NoError(t, built.Targets.RecordSandboxTemplate(ctx, target, tpl))
}

func TestVercelTargetSwitches(t *testing.T) {
	p := startCustomImagePlatform(t, func(cfg *config.Server) {
		cfg.Tunnel.EnrollPublicAddr, cfg.Tunnel.HubPublicAddr = "platform.opengent.test:8443", "platform.opengent.test:8444"
	})
	c, w := p.c, p.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	f := verceltest.New(t.TempDir())
	t.Cleanup(f.Close)
	rtID := useDefaultRuntime(t, c, w.super, pushFakeRuntimeImage(t, f))
	runtimeAddr, _ := startFakeRuntimeAgent(t, p.nodePlatform)
	startFakeVercelRuntime(t, p.lifecyclePlatform, f, runtimeAddr)
	driver := &vercel.Driver{
		HTTP: &http.Client{}, Registry: verceltest.Host(f.VCR), RegistryInsecure: true, PollInterval: 20 * time.Millisecond,
		ServerName: "localhost", PurgeWait: 5 * time.Second, Templates: p.built.Targets,
	}
	driver.Proofs = p.built.Targets
	p.built.Lifecycle.Sandboxes.ReplaceFixtureDriver("vercel", driver)
	p.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"vercel": driver})
	p.allowSaaS(t)

	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "vercel", "type": "sandbox", "sandbox": map[string]any{
		"driver": "vercel", "hosting": "saas", "endpoint": "https://api.vercel.com", "max_concurrency": 4, "region": "US East",
		"data_processor": "Vercel Inc.", "acknowledge_data_processing": true, "options": map[string]any{"team_id": f.TeamID, "project_id": f.ProjectID},
		"settings": map[string]any{"snapshot_retention": 3, "snapshot_expiration_days": 7},
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	if s := r.body["sandbox"].(map[string]any)["settings"].(map[string]any); s["snapshot_retention"] != float64(3) ||
		s["snapshot_expiration_days"] != float64(7) || s["resource_shape"] != "round_up" {
		t.Fatalf("vercel settings: %v", s)
	}
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE target_sandbox_configs SET endpoint = $1 WHERE target_id = $2`, f.API.URL, target)
		return err
	}))
	patch := func(settings map[string]any) response {
		t.Helper()
		r := c.do(http.MethodPatch, "/targets/"+target, map[string]any{"sandbox_settings": settings}, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
		return r
	}

	waitDefaultVercelTemplateSettled := func() {
		t.Helper()
		eventually(t, "default vercel template publication settled", func() bool {
			var total, building int
			err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE status = 'building') FROM sandbox_templates WHERE target_id = $1`, target).Scan(&total, &building)
			})
			return err == nil && total > 0 && building == 0
		})
	}

	f.Plan = ""
	r = c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": f.Token}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if chk := r.body["check"].(map[string]any); chk["ok"] != true || !slices.Contains(anyStrings(chk["warnings"]), vercel.WarningPlanUnknown) {
		t.Fatalf("plan unknown: %v", r.body)
	}
	waitDefaultVercelTemplateSettled()
	if r := patch(map[string]any{"strict_account_checks": true}); r.str("status") != "not_ready" ||
		!strings.HasPrefix(r.body["sandbox"].(map[string]any)["check"].(map[string]any)["error"].(string), vercel.WarningPlanUnknown) {
		t.Fatalf("strict plan check: %v", r.body)
	}
	if r := patch(map[string]any{"strict_account_checks": false}); r.str("status") != "ready" {
		t.Fatalf("lenient plan check: %v", r.body)
	}
	f.Plan = "pro"
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/sandbox-credential:verify", nil, bearer(w.adminA), h), http.StatusOK, "")
	waitDefaultVercelTemplateSettled()

	create := func(name string, extra map[string]any) string {
		t.Helper()
		body := map[string]any{"name": name, "project_id": w.p1}
		for k, v := range extra {
			body[k] = v
		}
		r := c.do(http.MethodPost, "/instances", body, bearer(w.memberA), h)
		expect(t, r, http.StatusAccepted, "")
		return instOf(r)["id"].(string)
	}
	purge := func(id string) {
		t.Helper()
		expect(t, c.do(http.MethodDelete, "/instances/"+id+"?force=true", nil, bearer(w.adminA), h), http.StatusAccepted, "")
		eventually(t, "instance purged", func() bool { return p.instance(w.adminA, id).status == http.StatusNotFound })
	}

	id := create("retention", nil)
	require.Equal(t, target, p.waitState(t, id, "running").str("target_id"))
	week := (7 * 24 * time.Hour).Milliseconds()
	sb := f.Get(vercel.SandboxName(id))
	require.NotNil(t, sb)
	require.Equal(t, 3, sb.KeepLast)
	require.Equal(t, week, sb.SnapshotExpiration)
	patch(map[string]any{"snapshot_retention": 1, "snapshot_expiration_days": 0})
	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	p.waitState(t, id, "hibernated")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	p.waitState(t, id, "running")
	sb = f.Get(vercel.SandboxName(id))
	require.Equal(t, 1, sb.KeepLast)
	require.Equal(t, int64(0), sb.SnapshotExpiration)
	purge(id)

	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE instance_classes SET memory_bytes = $2 WHERE tenant_id = $1 AND key = 'small-1c2g'`, w.tenantA, int64(6<<30))
		return err
	}))
	patch(map[string]any{"resource_shape": "reject"})
	id = create("reject", map[string]any{"instance_class": "small-1c2g"})
	failed := p.waitState(t, id, "failed")
	if failed.str("status_reason") != "NO_CAPACITY" || !strings.Contains(failed.str("status_message"), "resource shape") ||
		!strings.Contains(failed.str("status_message"), target+" (") || !strings.Contains(failed.str("status_message"), "4 vCPU / 8 GB") {
		t.Fatalf("rejected shape: %v", failed.body)
	}
	if f.Get(vercel.SandboxName(id)) != nil {
		t.Fatal("nothing may be created for a rejected shape")
	}
	patch(map[string]any{"resource_shape": "round_up"})
	id = create("round-up", map[string]any{"instance_class": "small-1c2g"})
	require.Equal(t, target, p.waitState(t, id, "running").str("target_id"))
	if sb := f.Get(vercel.SandboxName(id)); sb.VCPUs != 4 || sb.Memory != 8192 {
		t.Fatalf("rounded up: %d vCPU / %d MB", sb.VCPUs, sb.Memory)
	}
	purge(id)

	ref := p.reg.push(t, tenantRepo(t, w.tenantA, "tools"))
	img, _ := p.seedImage(t, "tools", ref, rtID)
	r = patch(map[string]any{"custom_images": false})
	if r.body["sandbox"].(map[string]any)["capabilities"].(map[string]any)["custom_image"] != false {
		t.Fatalf("capability off: %v", r.body)
	}
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "img-pinned", "project_id": w.p1, "custom_image_id": img, "target_id": target},
		bearer(w.memberA), h)
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["reason"] != "custom_image_unsupported" {
		t.Fatalf("pinned: %v", r.body)
	}
	id = create("img-scheduled", map[string]any{"custom_image_id": img})
	failed = p.waitState(t, id, "failed")
	if failed.str("status_reason") != "NO_CAPACITY" || !strings.Contains(failed.str("status_message"), "custom image") {
		t.Fatalf("scheduled with custom images off: %v", failed.body)
	}
	r = patch(map[string]any{"custom_images": true})
	if r.body["sandbox"].(map[string]any)["capabilities"].(map[string]any)["custom_image"] != true {
		t.Fatalf("capability on: %v", r.body)
	}
	id = create("img-on", map[string]any{"custom_image_id": img, "target_id": target})
	require.Equal(t, target, p.waitState(t, id, "running").str("target_id"))
	purge(id)
}
