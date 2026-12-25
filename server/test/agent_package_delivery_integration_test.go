//go:build integration

package test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestAgentPackageSettingsAndDelivery(t *testing.T) {
	useIsolatedTestDatabase(t)
	storeCfg, objects := startArtifactStore(t)
	c := newClient(t, func(cfg *config.Server) { cfg.ObjectStore = storeCfg })
	w := setupWorld(t, c)
	ctx := context.Background()

	expect(t, c.do(http.MethodGet, "/platform/agent-package-settings", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	r := c.do(http.MethodGet, "/platform/agent-package-settings", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.str("cli_source") != "image" || r.body["auto_fetch_on_publish"] != false || r.body["effective"] != true {
		t.Fatalf("default settings: %v", r.body)
	}
	bare := newClient(t, nil)
	expect(t, bare.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{"cli_source": "package", "auto_fetch_on_publish": false}, bearer(w.super)),
		http.StatusConflict, "OBJECT_STORAGE_NOT_CONFIGURED")
	expect(t, bare.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{"cli_source": "image", "auto_fetch_on_publish": false}, bearer(w.super)),
		http.StatusOK, "")
	put := func(body map[string]any) response {
		return c.do(http.MethodPut, "/platform/agent-package-settings", body, bearer(w.super))
	}
	t.Cleanup(func() { put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false}) })
	expect(t, put(map[string]any{"cli_source": "npm", "auto_fetch_on_publish": false}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{"cli_source": "package", "auto_fetch_on_publish": true}, bearer(w.adminA)),
		http.StatusForbidden, "PERMISSION_DENIED")
	r = put(map[string]any{"cli_source": "package", "auto_fetch_on_publish": true})
	expect(t, r, http.StatusOK, "")
	if r.str("cli_source") != "package" || r.body["auto_fetch_on_publish"] != true || r.body["effective"] != true || r.body["ineffective_reason"] != nil {
		t.Fatalf("updated settings: %v", r.body)
	}
	r = bare.do(http.MethodGet, "/platform/agent-package-settings", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.str("cli_source") != "package" || r.body["effective"] != false || r.str("ineffective_reason") != "object_storage_not_configured" {
		t.Fatalf("settings without object storage: %v", r.body)
	}
	r = bare.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{"cli_source": "package", "auto_fetch_on_publish": true}, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.body["effective"] != false {
		t.Fatalf("resave without object storage: %v", r.body)
	}
	if n := auditCount(t, "updateAgentPackageSettings", "agent_packages", "success"); n < 1 {
		t.Fatalf("settings audits: %d", n)
	}

	newVersion := func(agent, channel, compat string) (string, string) {
		v := strings.ReplaceAll(uniqueSlug("9"), "-", ".")
		r := c.do(http.MethodPost, "/agents/"+agent+"/versions", map[string]any{"version": v, "compatible_runtime": compat}, bearer(w.super))
		expect(t, r, http.StatusCreated, "")
		expect(t, c.do(http.MethodPost, "/agents/"+agent+"/versions/"+v+":verify", nil, bearer(w.super)), http.StatusOK, "")
		pub := c.do(http.MethodPost, "/agents/"+agent+"/versions/"+v+":publish", map[string]any{"channel": channel}, bearer(w.super))
		expect(t, pub, http.StatusOK, "")
		return v, r.str("id")
	}
	stable, stableID := newVersion("claude-code", "stable", "")
	beta, _ := newVersion("claude-code", "beta", ">=rt-99.0.0")
	codexVer, _ := newVersion("codex", "stable", "")
	arts := artifactsOf(t, c, w.super, "codex", codexVer)
	if len(arts) != 2 || arts["linux-x64"]["status"] != "pending" {
		t.Fatalf("auto fetch on publish: %v", arts)
	}
	for _, p := range []string{"linux-x64", "linux-arm64"} {
		for _, v := range []string{stable, beta} {
			expect(t, c.putGzip("/agents/claude-code/versions/"+v+"/artifacts/"+p, artifactTarball(t, "claude-code", v, p), bearer(w.super)), http.StatusOK, "")
		}
	}

	patch := func(agent string, body map[string]any) response {
		return c.do(http.MethodPatch, "/tenant-agents/"+agent, body, bearer(w.adminA), tenantHeader(w.tenantA))
	}
	expect(t, patch("claude-code", map[string]any{"enabled": false}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, patch("claude-code", map[string]any{"channel": "nightly"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, patch("qwen-code", map[string]any{"channel": "beta"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/tenant-agents/claude-code", map[string]any{"channel": "beta"}, bearer(w.memberA), tenantHeader(w.tenantA)),
		http.StatusForbidden, "PERMISSION_DENIED")
	r = patch("claude-code", map[string]any{"channel": "stable"})
	expect(t, r, http.StatusOK, "")
	if r.str("channel") != "stable" || r.str("effective_version") != stable {
		t.Fatalf("stable channel: %v", r.body)
	}

	rt := uniqueSlug("rt")
	r = c.do(http.MethodPost, "/runtimes", map[string]any{
		"version": rt, "image": "ghcr.io/opengent7/runtime@sha256:" + strings.Repeat("cd", 32), "t3_version": "0.0.46",
		"features": []string{"agent-packages"}, "agent_constraints": map[string]any{"codex": "<0.0.1"},
	}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	inst := sqlc.AgentInstance{ID: "ins_" + strings.Repeat("0", 26), TenantID: w.tenantA, RuntimeVersionID: r.str("id")}
	targetType := "docker"
	d := service.NewAgentPackageDelivery(db, objects, func(context.Context, sqlc.AgentInstance) string { return targetType }, slog.New(slog.DiscardHandler))
	pkgs, opts := d.EnsurePackages(ctx, inst)
	if opts != (provider.AgentPackageOptions{Wait: "bounded", WaitSeconds: 180}) {
		t.Fatalf("default package options: %+v", opts)
	}
	if len(pkgs) != 1 || pkgs[0].Agent != "claude-code" || pkgs[0].Version != stable || len(pkgs[0].Files) != 2 || !strings.HasPrefix(pkgs[0].Files[0].URL, "http") {
		t.Fatalf("ensure packages: %v", pkgs)
	}
	configPackages := func(target sqlc.AgentInstance) ([]runtimeagent.AgentPackage, []runtimeagent.AgentPackageSkip) {
		t.Helper()
		packages, skips, err := d.ConfigPackagesForImage(ctx, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		return packages, skips
	}
	want, skips := configPackages(inst)
	if len(want) != 1 || want[0] != (runtimeagent.AgentPackage{Key: "claude-code", Version: stable}) {
		t.Fatalf("config packages: %v", want)
	}
	if len(skips) != 1 || skips[0].Key != "codex" || skips[0].Reason != domain.AgentPackageIncompatible {
		t.Fatalf("skips: %+v", skips)
	}

	expect(t, patch("claude-code", map[string]any{"channel": "beta"}), http.StatusOK, "")
	if _, skips := configPackages(inst); len(skips) != 2 || skips[0].Reason != domain.AgentPackageIncompatible {
		t.Fatalf("beta skips: %+v", skips)
	}
	r = patch("claude-code", map[string]any{"pinned_version": stable})
	expect(t, r, http.StatusOK, "")
	if want, _ := configPackages(inst); len(want) != 1 || want[0].Version != stable {
		t.Fatalf("pinned: %v", want)
	}
	expect(t, c.do(http.MethodPost, "/agents/claude-code/versions/"+stable+":block", map[string]any{"reason": "CVE"}, bearer(w.super)), http.StatusOK, "")
	if want, skips := configPackages(inst); len(want) != 0 || len(skips) != 2 || skips[0].Version != beta {
		t.Fatalf("blocked pin: %v %+v", want, skips)
	}
	if n := auditCount(t, "publishAgentVersion", stableID, "success"); n != 1 {
		t.Fatalf("publish audits: %d", n)
	}

	expect(t, patch("claude-code", map[string]any{"pinned_version": "", "channel": "stable"}), http.StatusOK, "")
	targetType = "kubernetes"
	if pkgs, _ := d.EnsurePackages(ctx, inst); len(pkgs) != 0 {
		t.Fatalf("kubernetes target: %v", pkgs)
	}
	targetType = "docker"
	plain := c.do(http.MethodPost, "/runtimes", map[string]any{
		"version": uniqueSlug("rt"), "image": "ghcr.io/opengent7/runtime@sha256:" + strings.Repeat("ef", 32), "t3_version": "0.0.46",
	}, bearer(w.super))
	expect(t, plain, http.StatusCreated, "")
	if want, skips := configPackages(sqlc.AgentInstance{ID: inst.ID, TenantID: w.tenantA, RuntimeVersionID: plain.str("id")}); len(want)+len(skips) != 0 {
		t.Fatalf("runtime without the feature: %v %v", want, skips)
	}

	codexSkip := func() string {
		_, skips := configPackages(inst)
		for _, s := range skips {
			if s.Key == "codex" {
				return s.Reason
			}
		}
		return ""
	}
	if r := codexSkip(); r != domain.AgentPackageIncompatible {
		t.Fatalf("codex skip before hiding its versions: %q", r)
	}
	restore := hidePublishedAgentVersions(t, "codex")
	if r := codexSkip(); r != "" {
		t.Fatalf("no published codex version should be silent: %q", r)
	}
	restore()

	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false}), http.StatusOK, "")
	if want, skips := configPackages(inst); len(want)+len(skips) != 0 {
		t.Fatalf("image mode: %v %v", want, skips)
	}
}

func hidePublishedAgentVersions(t *testing.T, agentKey string) func() {
	t.Helper()
	ctx := context.Background()
	pool := db.Pool()
	rows, err := pool.Query(ctx, `UPDATE agent_versions SET status = 'deprecated'
		WHERE status = 'published' AND agent_id = (SELECT id FROM agent_definitions WHERE key = $1) RETURNING id`, agentKey)
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	restore := func() {
		once.Do(func() {
			if _, err := pool.Exec(ctx, `UPDATE agent_versions SET status = 'published' WHERE id = ANY($1)`, hidden); err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(restore)
	return restore
}

func TestAgentPackagesInstanceFlow(t *testing.T) {
	storeCfg, _ := startArtifactStore(t)
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.ObjectStore = storeCfg })
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	put := func(source string) {
		expect(t, c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{"cli_source": source, "auto_fetch_on_publish": false}, bearer(w.super)), http.StatusOK, "")
	}
	put("package")
	t.Cleanup(func() { put("image") })
	hidePublishedAgentVersions(t, "claude-code")
	hidePublishedAgentVersions(t, "codex")

	r := c.do(http.MethodPost, "/runtimes", map[string]any{
		"version": "test-" + ids.New(ids.RuntimeVersion)[4:16], "image": fakeDigestImage(), "t3_version": "test", "features": []string{"agent-packages"},
	}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	rv := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rv+":publish", nil, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rv+":set-default", runtimeTestOverride(), bearer(w.super)), http.StatusOK, "")

	publish := func(agent string) string {
		v := strings.ReplaceAll(uniqueSlug("8"), "-", ".")
		expect(t, c.do(http.MethodPost, "/agents/"+agent+"/versions", map[string]any{"version": v}, bearer(w.super)), http.StatusCreated, "")
		expect(t, c.do(http.MethodPost, "/agents/"+agent+"/versions/"+v+":verify", nil, bearer(w.super)), http.StatusOK, "")
		expect(t, c.do(http.MethodPost, "/agents/"+agent+"/versions/"+v+":publish", map[string]any{"channel": "stable"}, bearer(w.super)), http.StatusOK, "")
		return v
	}
	claude := publish("claude-code")
	codex := publish("codex")
	for _, p := range []string{"linux-x64", "linux-arm64"} {
		expect(t, c.putGzip("/agents/claude-code/versions/"+claude+"/artifacts/"+p, artifactTarball(t, "claude-code", claude, p), bearer(w.super)), http.StatusOK, "")
	}

	node, _, _ := lp.setupFakeNode(t)
	cr := c.do(http.MethodPost, "/instances", map[string]any{"name": "pkg", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, cr, http.StatusAccepted, "")
	instID := instOf(cr)["id"].(string)
	lp.waitState(t, instID, "running")

	node.mu.Lock()
	ensure := node.lastEnsure
	node.mu.Unlock()
	pkgs := ensure.GetAgentPackages()
	if len(pkgs) != 1 || pkgs[0].GetAgent() != "claude-code" || pkgs[0].GetVersion() != claude || len(pkgs[0].GetFiles()) != 2 {
		t.Fatalf("ensure packages: %v", pkgs)
	}
	for _, f := range pkgs[0].GetFiles() {
		if len(f.GetSha256()) != 64 || f.GetSizeBytes() <= 0 || !strings.Contains(f.GetUrl(), "X-Amz-Signature") {
			t.Fatalf("package file: platform=%s sha=%s size=%d", f.GetPlatform(), f.GetSha256(), f.GetSizeBytes())
		}
	}
	cfg := node.rt.lastConfig()
	if len(cfg.AgentPackages) != 1 || cfg.AgentPackages[0] != (runtimeagent.AgentPackage{Key: "claude-code", Version: claude}) {
		t.Fatalf("config packages: %v", cfg.AgentPackages)
	}
	warnings := func() []map[string]any {
		var out []map[string]any
		for _, wv := range instanceWarnings(ctx, t, w.tenantA, instID) {
			if wv["code"] == "agent_package_unavailable" {
				out = append(out, wv)
			}
		}
		return out
	}
	ws := warnings()
	if len(ws) != 1 || ws[0]["agent"] != "codex" || ws[0]["version"] != codex || ws[0]["reason"] != domain.AgentPackageNotFetched {
		t.Fatalf("warnings after start: %v", ws)
	}

	node.rt.agentPackagesMissing.Store(true)
	expect(t, c.do(http.MethodPost, "/instances/"+instID+":restart", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	eventually(t, "not_installed warning", func() bool {
		for _, wv := range warnings() {
			if wv["agent"] == "claude-code" && wv["reason"] == domain.AgentPackageNotInstalled && wv["message"] == "the package is not mounted" {
				return true
			}
		}
		return false
	})
	lp.waitState(t, instID, "running")
}

func instanceWarnings(ctx context.Context, t *testing.T, tenantID, instID string) []map[string]any {
	t.Helper()
	var out []map[string]any
	err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT data FROM instance_events WHERE tenant_id = $1 AND instance_id = $2 AND type = 'instance.warning' ORDER BY seq`, tenantID, instID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
