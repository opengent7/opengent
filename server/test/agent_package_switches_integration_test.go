//go:build integration

package test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func resetAgentPackageSettings(t *testing.T, c *client, super string) {
	t.Helper()
	expect(t, c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{
		"cli_source": "image", "auto_fetch_on_publish": false, "allow_tenant_override": false, "start_wait": "bounded",
		"start_wait_seconds": 180, "compatible_fallback": false, "gc_unreferenced_objects": false, "fetch_verified_only": false,
		"fail_on_noncompliant_image": false,
	}, bearer(super)), http.StatusOK, "")
}

func TestAgentPackageSwitchesSettingsAndResolution(t *testing.T) {
	storeCfg, objects := startArtifactStore(t)
	c := newClient(t, func(cfg *config.Server) { cfg.ObjectStore = storeCfg })
	w := setupWorld(t, c)
	ctx := context.Background()
	t.Cleanup(func() { resetAgentPackageSettings(t, c, w.super) })
	resetAgentPackageSettings(t, c, w.super)
	hidePublishedAgentVersions(t, "claude-code")

	r := c.do(http.MethodGet, "/platform/agent-package-settings", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	for k, v := range map[string]any{
		"allow_tenant_override": false, "start_wait": "bounded", "start_wait_seconds": float64(180), "compatible_fallback": false,
		"gc_unreferenced_objects": false, "fetch_verified_only": false, "fail_on_noncompliant_image": false,
	} {
		if r.body[k] != v {
			t.Fatalf("default %s = %v, want %v", k, r.body[k], v)
		}
	}
	put := func(body map[string]any) response {
		return c.do(http.MethodPut, "/platform/agent-package-settings", body, bearer(w.super))
	}
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "fetch_verified_only": true, "start_wait": "never"}), http.StatusOK, "")
	r = put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false})
	expect(t, r, http.StatusOK, "")
	if r.body["fetch_verified_only"] != true || r.str("start_wait") != "never" {
		t.Fatalf("omitted switches must keep their values: %v", r.body)
	}
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "start_wait_seconds": 5}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "start_wait": "forever"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "allow_tenant_override": true},
		bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	resetAgentPackageSettings(t, c, w.super)
	if n := auditCount(t, "updateAgentPackageSettings", "agent_packages", "success"); n < 3 {
		t.Fatalf("settings audits: %d", n)
	}

	unverified := strings.ReplaceAll(uniqueSlug("7"), "-", ".")
	expect(t, c.do(http.MethodPost, "/agents/claude-code/versions", map[string]any{"version": unverified}, bearer(w.super)), http.StatusCreated, "")
	expect(t, c.putGzip("/agents/claude-code/versions/"+unverified+"/artifacts/linux-x64", artifactTarball(t, "claude-code", unverified, "linux-x64"), bearer(w.super)),
		http.StatusOK, "")
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "fetch_verified_only": true}), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/agents/claude-code/versions/"+unverified+":fetch", nil, bearer(w.super)), http.StatusConflict, "INVALID_STATE")
	expect(t, c.putGzip("/agents/claude-code/versions/"+unverified+"/artifacts/linux-arm64", artifactTarball(t, "claude-code", unverified, "linux-arm64"), bearer(w.super)),
		http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPost, "/agents/claude-code/versions/"+unverified+":verify", nil, bearer(w.super)), http.StatusOK, "")
	expect(t, c.putGzip("/agents/claude-code/versions/"+unverified+"/artifacts/linux-arm64", artifactTarball(t, "claude-code", unverified, "linux-arm64"), bearer(w.super)),
		http.StatusOK, "")
	resetAgentPackageSettings(t, c, w.super)

	newVersion := func(compat string) string {
		v := strings.ReplaceAll(uniqueSlug("9"), "-", ".")
		expect(t, c.do(http.MethodPost, "/agents/claude-code/versions", map[string]any{"version": v, "compatible_runtime": compat}, bearer(w.super)), http.StatusCreated, "")
		expect(t, c.do(http.MethodPost, "/agents/claude-code/versions/"+v+":verify", nil, bearer(w.super)), http.StatusOK, "")
		expect(t, c.do(http.MethodPost, "/agents/claude-code/versions/"+v+":publish", map[string]any{"channel": "stable"}, bearer(w.super)), http.StatusOK, "")
		for _, p := range []string{"linux-x64", "linux-arm64"} {
			expect(t, c.putGzip("/agents/claude-code/versions/"+v+"/artifacts/"+p, artifactTarball(t, "claude-code", v, p), bearer(w.super)), http.StatusOK, "")
		}
		return v
	}
	older := newVersion("")
	newer := newVersion(">=rt-99.0.0")
	rt := c.do(http.MethodPost, "/runtimes", map[string]any{
		"version": uniqueSlug("rt"), "image": "ghcr.io/opengent7/runtime@sha256:" + strings.Repeat("ab", 32), "t3_version": "0.0.46",
		"features": []string{"agent-packages"},
	}, bearer(w.super))
	expect(t, rt, http.StatusCreated, "")
	inst := sqlc.AgentInstance{ID: "ins_" + strings.Repeat("1", 26), TenantID: w.tenantA, RuntimeVersionID: rt.str("id")}
	d := service.NewAgentPackageDelivery(db, objects, func(context.Context, sqlc.AgentInstance) string { return "docker" }, slog.New(slog.DiscardHandler))
	claudeOf := func() (string, string) {
		want, skips, err := d.ConfigPackagesForImage(ctx, inst, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range want {
			if p.Key == "claude-code" {
				return p.Version, ""
			}
		}
		for _, s := range skips {
			if s.Key == "claude-code" {
				return s.Version, s.Reason
			}
		}
		return "", ""
	}

	policy := func(token, tenant string, body map[string]any) response {
		if body == nil {
			return c.do(http.MethodGet, "/agent-package-policy", nil, bearer(token), tenantHeader(tenant))
		}
		return c.do(http.MethodPatch, "/agent-package-policy", body, bearer(token), tenantHeader(tenant))
	}
	r = policy(w.adminA, w.slugA, nil)
	expect(t, r, http.StatusOK, "")
	if r.str("cli_source") != "inherit" || r.body["member_version_choice"] != false || r.str("compatible_fallback") != "inherit" ||
		r.str("effective_cli_source") != "image" || r.body["tenant_override_allowed"] != false {
		t.Fatalf("default policy: %v", r.body)
	}
	expect(t, policy(w.memberA, w.slugA, nil), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, policy(w.memberA, w.slugA, map[string]any{"member_version_choice": true}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, policy(w.adminA, w.slugB, nil), http.StatusNotFound, "NOT_FOUND")
	expect(t, policy(w.adminA, w.slugB, map[string]any{"member_version_choice": true}), http.StatusNotFound, "NOT_FOUND")
	r = policy(w.adminA, w.slugA, map[string]any{"cli_source": "package"})
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if v, _ := claudeOf(); v != "" {
		t.Fatalf("image mode must not deliver: %s", v)
	}
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "allow_tenant_override": true}), http.StatusOK, "")
	r = policy(w.adminA, w.slugA, map[string]any{"cli_source": "package"})
	expect(t, r, http.StatusOK, "")
	if r.str("effective_cli_source") != "package" || r.str("platform_cli_source") != "image" || r.body["effective"] != true {
		t.Fatalf("tenant override: %v", r.body)
	}
	if n := auditCount(t, "updateTenantAgentPackagePolicy", w.tenantA, "success"); n != 1 {
		t.Fatalf("policy audits: %d", n)
	}

	if v, reason := claudeOf(); v != newer || reason != domain.AgentPackageIncompatible {
		t.Fatalf("default incompatible: %s %s", v, reason)
	}
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "compatible_fallback": true}), http.StatusOK, "")
	if v, reason := claudeOf(); v != older || reason != "" {
		t.Fatalf("compatible fallback: %s %s", v, reason)
	}
	expect(t, policy(w.adminA, w.slugA, map[string]any{"compatible_fallback": "disabled"}), http.StatusOK, "")
	if v, reason := claudeOf(); v != newer || reason != domain.AgentPackageIncompatible {
		t.Fatalf("tenant disabled fallback: %s %s", v, reason)
	}
	expect(t, policy(w.adminA, w.slugA, map[string]any{"compatible_fallback": "inherit"}), http.StatusOK, "")

	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "start_wait": "always", "fail_on_noncompliant_image": true}), http.StatusOK, "")
	pkgs, opts := d.EnsurePackages(ctx, inst)
	if len(pkgs) != 1 || opts.Wait != "always" || !opts.StrictImage {
		t.Fatalf("package options: %v %+v", pkgs, opts)
	}
	if u := pkgs[0].Files[0].URL; !strings.Contains(u, "X-Amz-Expires="+strconv.Itoa(int(storeCfg.PresignTTL.Seconds()))+"&") {
		t.Fatalf("default presign ttl: %s", u)
	}
	d.SetPresignTTL(2 * time.Minute)
	if pkgs, _ := d.EnsurePackages(ctx, inst); len(pkgs) != 1 || !strings.Contains(pkgs[0].Files[0].URL, "X-Amz-Expires=120") {
		t.Fatalf("artifact presign ttl: %v", pkgs)
	}

	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "allow_tenant_override": false}), http.StatusOK, "")
	if v, _ := claudeOf(); v != "" {
		t.Fatalf("override withdrawn: %s", v)
	}
	r = policy(w.adminA, w.slugA, nil)
	if r.str("cli_source") != "package" || r.str("effective_cli_source") != "image" {
		t.Fatalf("withdrawn policy: %v", r.body)
	}
	expect(t, policy(w.adminA, w.slugA, map[string]any{"cli_source": "inherit"}), http.StatusOK, "")

	putObject := func() string {
		body := []byte("orphan " + ids.New(ids.AgentArtifact))
		sha := sha256Hex(body)
		key, _ := agentartifact.ObjectKey(sha)
		if _, err := objects.Put(ctx, objectstore.PlatformScope(), key, bytes.NewReader(body), int64(len(body)), "application/gzip"); err != nil {
			t.Fatal(err)
		}
		return sha
	}
	exists := func(sha string) bool {
		key, _ := agentartifact.ObjectKey(sha)
		_, err := objects.Stat(ctx, objectstore.PlatformScope(), key)
		return err == nil
	}
	orphan, held := putObject(), putObject()
	if err := db.Queries().HoldAgentArtifactObject(ctx, sqlc.HoldAgentArtifactObjectParams{Sha256: held, HeldUntil: pgtype.Timestamptz{Time: time.Now().Add(1000 * time.Hour), Valid: true}}); err != nil {
		t.Fatal(err)
	}
	referenced := artifactsOf(t, c, w.super, "claude-code", older)["linux-x64"]["sha256"].(string)
	clk := clocktest.New(time.Now().Add(25 * time.Hour))
	gc := service.NewAgentArtifactGC(db, audit.NewRecorder(clk), clk, objects, slog.New(slog.DiscardHandler))
	if n, err := gc.CollectAgentArtifactObjects(ctx); err != nil || n != 0 {
		t.Fatalf("gc while off: %d %v", n, err)
	}
	clk.Advance(50 * time.Hour)
	if n, err := gc.CollectAgentArtifactObjects(ctx); err != nil || n != 0 || !exists(orphan) {
		t.Fatalf("gc while off (later): %d %v", n, err)
	}
	before := auditCountAction(t, "collectAgentArtifactObjects")
	expect(t, put(map[string]any{"cli_source": "image", "auto_fetch_on_publish": false, "gc_unreferenced_objects": true}), http.StatusOK, "")
	if _, err := gc.CollectAgentArtifactObjects(ctx); err != nil || !exists(orphan) {
		t.Fatalf("first sighting only marks: %v exists=%v", err, exists(orphan))
	}
	clk.Advance(25 * time.Hour)
	if _, err := gc.CollectAgentArtifactObjects(ctx); err != nil {
		t.Fatal(err)
	}
	if exists(orphan) || !exists(held) || !exists(referenced) {
		t.Fatalf("after grace: orphan=%v held=%v referenced=%v", exists(orphan), exists(held), exists(referenced))
	}
	if after := auditCountAction(t, "collectAgentArtifactObjects"); after <= before {
		t.Fatalf("gc audits: %d → %d", before, after)
	}
}

func TestAgentPackageMemberVersionChoice(t *testing.T) {
	storeCfg, _ := startArtifactStore(t)
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.ObjectStore = storeCfg })
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	t.Cleanup(func() { resetAgentPackageSettings(t, c, w.super) })
	resetAgentPackageSettings(t, c, w.super)
	hidePublishedAgentVersions(t, "claude-code")
	hidePublishedAgentVersions(t, "codex")
	expect(t, c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{"cli_source": "package", "auto_fetch_on_publish": false}, bearer(w.super)), http.StatusOK, "")

	r := c.do(http.MethodPost, "/runtimes", map[string]any{
		"version": "test-" + ids.New(ids.RuntimeVersion)[4:16], "image": fakeDigestImage(), "t3_version": "test", "features": []string{"agent-packages"},
	}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	rv := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rv+":publish", nil, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rv+":set-default", runtimeTestOverride(), bearer(w.super)), http.StatusOK, "")
	publishWith := func(v, compatible string) string {
		expect(t, c.do(http.MethodPost, "/agents/claude-code/versions", map[string]any{"version": v, "compatible_runtime": compatible}, bearer(w.super)), http.StatusCreated, "")
		expect(t, c.do(http.MethodPost, "/agents/claude-code/versions/"+v+":verify", nil, bearer(w.super)), http.StatusOK, "")
		expect(t, c.do(http.MethodPost, "/agents/claude-code/versions/"+v+":publish", map[string]any{"channel": "stable"}, bearer(w.super)), http.StatusOK, "")
		for _, p := range []string{"linux-x64", "linux-arm64"} {
			expect(t, c.putGzip("/agents/claude-code/versions/"+v+"/artifacts/"+p, artifactTarball(t, "claude-code", v, p), bearer(w.super)), http.StatusOK, "")
		}
		return v
	}
	version := func() string { return strings.ReplaceAll(uniqueSlug("8"), "-", ".") }
	base := version()
	chosen := publishWith(base+"+aaa", "")
	sibling := publishWith(base+"+bbb", "")
	incompatible := publishWith(version(), ">=rt-999.0.0")
	latest := publishWith(version(), "")
	draft := strings.ReplaceAll(uniqueSlug("8"), "-", ".")
	expect(t, c.do(http.MethodPost, "/agents/claude-code/versions", map[string]any{"version": draft}, bearer(w.super)), http.StatusCreated, "")

	node, _, _ := lp.setupFakeNode(t)
	expect(t, c.do(http.MethodPost, "/instances", map[string]any{"name": "pick", "project_id": w.p1, "agent_versions": map[string]string{"claude-code": chosen}},
		bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	cr := c.do(http.MethodPost, "/instances", map[string]any{"name": "pick", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, cr, http.StatusAccepted, "")
	instID := instOf(cr)["id"].(string)
	lp.waitState(t, instID, "running")
	ensured := func() (string, string, bool) {
		node.mu.Lock()
		defer node.mu.Unlock()
		e := node.lastEnsure
		for _, p := range e.GetAgentPackages() {
			if p.GetAgent() == "claude-code" {
				return p.GetVersion(), e.GetAgentPackageWait(), e.GetAgentPackageStrictImage()
			}
		}
		return "", e.GetAgentPackageWait(), e.GetAgentPackageStrictImage()
	}
	if v, wait, strict := ensured(); v != latest || wait != "bounded" || strict {
		t.Fatalf("default ensure: %s %s %v", v, wait, strict)
	}
	setVersions := func(token, tenant string, versions map[string]string) response {
		return c.do(http.MethodPut, "/instances/"+instID+"/agent-versions", map[string]any{"agent_versions": versions}, bearer(token), tenantHeader(tenant))
	}
	r = setVersions(w.memberA, w.slugA, map[string]string{"claude-code": chosen})
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	if d, _ := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "member_version_choice_disabled" {
		t.Fatalf("disabled details: %v", r.body)
	}
	expect(t, setVersions(w.memberA, w.slugA, map[string]string{}), http.StatusOK, "")
	choice := func(token, tenant string) response {
		return c.do(http.MethodGet, "/instances/"+instID+"/agent-versions", nil, bearer(token), tenantHeader(tenant))
	}
	r = choice(w.memberA, w.slugA)
	expect(t, r, http.StatusOK, "")
	if r.body["member_version_choice"] != false || r.body["applies"] != true || r.body["not_applied_reason"] != nil {
		t.Fatalf("choice when disabled: %v", r.body)
	}
	if agents, ok := r.body["agents"].([]any); !ok || len(agents) != 0 {
		t.Fatalf("choice agents when disabled: %v", r.body)
	}
	expect(t, choice(w.memberB, w.slugB), http.StatusNotFound, "NOT_FOUND")

	expect(t, c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"member_version_choice": true}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, setVersions(w.memberA, w.slugA, map[string]string{"claude-code": draft}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, setVersions(w.memberA, w.slugA, map[string]string{"opencode": chosen}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, setVersions(w.memberB, w.slugB, map[string]string{"claude-code": chosen}), http.StatusNotFound, "NOT_FOUND")
	r = setVersions(w.memberA, w.slugA, map[string]string{"claude-code": chosen})
	expect(t, r, http.StatusOK, "")
	if av, _ := r.body["agent_versions"].(map[string]any); av["claude-code"] != chosen {
		t.Fatalf("instance agent_versions: %v", r.body)
	}
	for _, tc := range []struct{ name, raw string }{
		{"missing replacement", `{}`},
		{"null replacement", `{"agent_versions":null}`},
		{"null expectation", `{"agent_versions":{},"expected_agent_versions":null}`},
		{"null selection", `{"agent_versions":{"claude-code":null}}`},
		{"null expected selection", `{"agent_versions":{},"expected_agent_versions":{"claude-code":null}}`},
		{"duplicate replacement", `{"agent_versions":{},"agent_versions":{}}`},
		{"duplicate expectation", `{"agent_versions":{},"expected_agent_versions":{},"expected_agent_\u0076ersions":null}`},
		{"duplicate selection", `{"agent_versions":{"claude-code":"1","claude-code":""}}`},
		{"duplicate expected selection", `{"agent_versions":{},"expected_agent_versions":{"codex":"1","code\u0078":""}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := c.do(http.MethodPut, "/instances/"+instID+"/agent-versions", json.RawMessage(tc.raw), bearer(w.memberA), h)
			expect(t, got, http.StatusBadRequest, "INVALID_ARGUMENT")
		})
	}
	if n := auditCount(t, "setInstanceAgentVersions", instID, "success"); n != 2 {
		t.Fatalf("agent version audits: %d", n)
	}
	r = choice(w.memberA, w.slugA)
	expect(t, r, http.StatusOK, "")
	if r.body["member_version_choice"] != true || r.body["applies"] != true || r.str("runtime_version") == "" {
		t.Fatalf("choice when enabled: %v", r.body)
	}
	var claude map[string]any
	for _, a := range r.body["agents"].([]any) {
		if m := a.(map[string]any); m["agent_key"] == "claude-code" {
			claude = m
		}
	}
	if claude == nil || claude["selected_version"] != chosen || claude["default_version"] != latest || claude["display_name"] == "" {
		t.Fatalf("claude-code choice: %v", r.body)
	}
	offered := map[string]bool{}
	for _, v := range claude["versions"].([]any) {
		m := v.(map[string]any)
		offered[m["version"].(string)] = m["ready"] == true && m["channel"] == "stable"
	}
	if !offered[chosen] || !offered[sibling] || !offered[latest] {
		t.Fatalf("offered versions: %v", claude["versions"])
	}
	if _, ok := offered[incompatible]; ok {
		t.Fatalf("incompatible version offered: %v", claude["versions"])
	}
	if _, ok := offered[draft]; ok {
		t.Fatalf("unpublished version offered: %v", claude["versions"])
	}

	conditionalSave := func(expected, next map[string]string) response {
		return c.do(http.MethodPut, "/instances/"+instID+"/agent-versions", map[string]any{
			"agent_versions": next, "expected_agent_versions": expected,
		}, bearer(w.memberA), h)
	}
	original := map[string]string{"claude-code": chosen}
	replacement := map[string]string{"claude-code": latest}
	empty := map[string]string{}
	for range 2 {
		read := choice(w.memberA, w.slugA)
		expect(t, read, http.StatusOK, "")
		var observed string
		for _, item := range read.body["agents"].([]any) {
			agent := item.(map[string]any)
			if agent["agent_key"] == "claude-code" {
				observed, _ = agent["selected_version"].(string)
			}
		}
		if observed != chosen {
			t.Fatal("reader did not observe the initial choice")
		}
	}
	for name, invalid := range map[string]map[string]string{
		"unknown":  {"unknown-agent": ""},
		"invalid":  {"claude-code": "invalid version"},
		"oversize": {"claude-code": strings.Repeat("1", 256)},
	} {
		t.Run(name, func(t *testing.T) {
			expect(t, conditionalSave(invalid, replacement), http.StatusBadRequest, "INVALID_ARGUMENT")
		})
	}
	expect(t, conditionalSave(map[string]string{"claude-code": " " + chosen + " ", "codex": ""}, replacement), http.StatusOK, "")
	expect(t, conditionalSave(original, empty), http.StatusConflict, "CONFLICT")
	expect(t, conditionalSave(empty, original), http.StatusConflict, "CONFLICT")
	expect(t, conditionalSave(replacement, empty), http.StatusOK, "")
	expect(t, conditionalSave(map[string]string{"claude-code": ""}, original), http.StatusOK, "")
	if n := auditCount(t, "setInstanceAgentVersions", instID, "success"); n != 5 {
		t.Fatalf("conditional agent version audits: %d", n)
	}
	start := make(chan struct{})
	type saveResult struct {
		response response
		versions map[string]string
	}
	results := make(chan saveResult, 2)
	for _, next := range []map[string]string{replacement, empty} {
		go func() {
			<-start
			results <- saveResult{conditionalSave(original, next), next}
		}()
	}
	close(start)
	winner, loser := <-results, <-results
	if winner.response.status != http.StatusOK {
		winner, loser = loser, winner
	}
	expect(t, winner.response, http.StatusOK, "")
	expect(t, loser.response, http.StatusConflict, "CONFLICT")
	expect(t, conditionalSave(winner.versions, original), http.StatusOK, "")
	if n := auditCount(t, "setInstanceAgentVersions", instID, "success"); n != 7 {
		t.Fatalf("concurrent agent version audits: %d", n)
	}

	currentVersion := r.str("runtime_version")
	pending := createPublishedRuntime(t, c, w.super, fakeDigestImage(), map[string]any{
		"features": []string{"agent-packages"}, "agent_constraints": map[string]string{"claude-code": "<0.0.1"},
	})
	execPlatform(t, "UPDATE agent_instances SET pending_runtime_version_id=$1 WHERE id=$2", pending, instID)
	for _, status := range []string{"published", "deprecated", "blocked"} {
		execPlatform(t, "UPDATE runtime_versions SET status=$1 WHERE id=$2", status, pending)
		preview := choice(w.memberA, w.slugA)
		expect(t, preview, http.StatusOK, "")
		if (preview.str("runtime_version") == currentVersion) != (status == "blocked") {
			t.Fatalf("unexpected preview runtime for %s pending release", status)
		}
		save := setVersions(w.memberA, w.slugA, map[string]string{"claude-code": chosen})
		if status == "blocked" {
			expect(t, save, http.StatusOK, "")
		} else {
			expect(t, save, http.StatusBadRequest, "INVALID_ARGUMENT")
		}
	}
	execPlatform(t, "UPDATE agent_instances SET pending_runtime_version_id=NULL WHERE id=$1", instID)

	expect(t, c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{
		"cli_source": "package", "auto_fetch_on_publish": false, "start_wait": "never", "fail_on_noncompliant_image": true,
	}, bearer(w.super)), http.StatusOK, "")
	restart := func() {
		t.Helper()
		expect(t, c.do(http.MethodPost, "/instances/"+instID+":restart", nil, bearer(w.memberA), h), http.StatusAccepted, "")
		lp.waitState(t, instID, "running")
	}
	restart()
	if v, wait, strict := ensured(); v != chosen || wait != "never" || !strict {
		t.Fatalf("member choice ensure: %s %s %v", v, wait, strict)
	}

	expect(t, c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"member_version_choice": false}, bearer(w.adminA), h), http.StatusOK, "")
	restart()
	if v, _, _ := ensured(); v != latest {
		t.Fatalf("choice ignored when disabled: %s", v)
	}
	r = choice(w.memberA, w.slugA)
	expect(t, r, http.StatusOK, "")
	if agents, ok := r.body["agents"].([]any); !ok || len(agents) != 0 {
		t.Fatalf("choice agents when disabled after a saved selection: %v", r.body)
	}

	expect(t, c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"member_version_choice": true}, bearer(w.adminA), h), http.StatusOK, "")
	r = choice(w.memberA, w.slugA)
	expect(t, r, http.StatusOK, "")
	if r.body["member_version_choice"] != true {
		t.Fatalf("member version choice was not re-enabled: %v", r.body)
	}
	var restored map[string]any
	for _, a := range r.body["agents"].([]any) {
		if m := a.(map[string]any); m["agent_key"] == "claude-code" {
			restored = m
		}
	}
	if restored == nil || restored["selected_version"] != chosen {
		t.Fatalf("saved choice was not restored: %v", r.body)
	}
	restart()
	if v, _, _ := ensured(); v != chosen {
		t.Fatalf("restored choice ensure: %s", v)
	}
	node.rt.agentPackagesMissing.Store(true)
	restart()
	eventually(t, "missing package receipt", func() bool {
		for _, event := range instanceWarnings(context.Background(), t, w.tenantA, instID) {
			if event["agent"] == "claude-code" && event["version"] == chosen && event["reason"] == domain.AgentPackageNotInstalled {
				return true
			}
		}
		return false
	})
	node.rt.agentPackagesMissing.Store(false)
	beforeRetry := node.rt.configs.Load()
	restart()
	eventually(t, "retry after missing package receipt", func() bool {
		return node.rt.configs.Load() > beforeRetry
	})
	if v, _, _ := ensured(); v != chosen {
		t.Fatalf("retry ensure: %s", v)
	}
	if packages := node.rt.lastConfig().AgentPackages; len(packages) != 1 || packages[0].Key != "claude-code" || packages[0].Version != chosen {
		t.Fatalf("retry runtime config: %v", packages)
	}
	cr = c.do(http.MethodPost, "/instances", map[string]any{"name": "pick2", "project_id": w.p1, "agent_versions": map[string]string{"claude-code": chosen}},
		bearer(w.memberA), h)
	expect(t, cr, http.StatusAccepted, "")
	if av, _ := instOf(cr)["agent_versions"].(map[string]any); av["claude-code"] != chosen {
		t.Fatalf("created with agent_versions: %v", instOf(cr))
	}
	expect(t, setVersions(w.memberA, w.slugA, replacement), http.StatusOK, "")
	restart()
	if v, _, _ := ensured(); v != latest {
		t.Fatalf("plain version ensure: %s", v)
	}
	equivalent := publishWith(latest+"+bbb", "")
	r = choice(w.memberA, w.slugA)
	expect(t, r, http.StatusOK, "")
	found := false
	for _, item := range r.body["agents"].([]any) {
		ag := item.(map[string]any)
		if ag["agent_key"] == "claude-code" {
			found = true
			if ag["resolved_version"] != latest || ag["latest_version"] != equivalent || ag["upgrade_available"] != false {
				t.Fatalf("build metadata must not imply an upgrade: %v", ag)
			}
		}
	}
	if !found {
		t.Fatal("missing claude-code choice")
	}
}

func TestAgentPackageSwitchesArchitectureAndInvalidation(t *testing.T) {
	useIsolatedTestDatabase(t)
	ctx := context.Background()
	storeCfg, objects := startArtifactStore(t)
	c := newClient(t, func(cfg *config.Server) { cfg.ObjectStore = storeCfg })
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	resetAgentPackageSettings(t, c, w.super)
	t.Cleanup(func() { resetAgentPackageSettings(t, c, w.super) })
	hidePublishedAgentVersions(t, "claude-code")
	hidePublishedAgentVersions(t, "codex")
	expect(t, c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{"cli_source": "package", "auto_fetch_on_publish": false}, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"member_version_choice": true}, bearer(w.adminA), h), http.StatusOK, "")
	rt := c.do(http.MethodPost, "/runtimes", map[string]any{
		"version": uniqueSlug("rt"), "image": fakeDigestImage(), "t3_version": "test", "features": []string{"agent-packages"},
	}, bearer(w.super))
	expect(t, rt, http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rt.str("id")+":publish", nil, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rt.str("id")+":set-default", runtimeTestOverride(), bearer(w.super)), http.StatusOK, "")
	target := createTargetOfType(t, w.tenantA, "docker")
	node := ids.New(ids.Node)
	scope := store.Scope{TenantID: w.tenantA}
	if err := db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return q.CreateTargetNode(ctx, sqlc.CreateTargetNodeParams{
			ID: node, TenantID: w.tenantA, TargetID: target, Hostname: "arm-node", AgentVersion: "test", Arch: "arm64",
		})
	}); err != nil {
		t.Fatal(err)
	}
	id := insertRecoverableInstance(t, w, target, node, mustUserID(t, c, w.memberA))
	read := func() sqlc.AgentInstance {
		t.Helper()
		var inst sqlc.AgentInstance
		if err := db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var err error
			inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: w.tenantA, ID: id})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return inst
	}
	inst := read()
	d := service.NewAgentPackageDelivery(db, objects, func(context.Context, sqlc.AgentInstance) string { return "docker" }, discard)
	const agent = "claude-code"
	path := "/instances/" + id + "/agent-versions"
	put := func(versions map[string]string) response {
		return c.do(http.MethodPut, path, map[string]any{"agent_versions": versions}, bearer(w.memberA), h)
	}
	publish := func(key, platform string) string {
		t.Helper()
		version := strings.ReplaceAll(uniqueSlug("8"), "-", ".")
		base := "/agents/" + key + "/versions"
		expect(t, c.do(http.MethodPost, base, map[string]any{"version": version}, bearer(w.super)), http.StatusCreated, "")
		base += "/" + version
		expect(t, c.do(http.MethodPost, base+":verify", nil, bearer(w.super)), http.StatusOK, "")
		expect(t, c.do(http.MethodPost, base+":publish", map[string]any{"channel": "stable"}, bearer(w.super)), http.StatusOK, "")
		if platform != "" {
			expect(t, c.putGzip(base+"/artifacts/"+platform, artifactTarball(t, key, version, platform), bearer(w.super)), http.StatusOK, "")
		}
		return version
	}
	preview := func() map[string]any {
		t.Helper()
		r := c.do(http.MethodGet, path, nil, bearer(w.memberA), h)
		expect(t, r, http.StatusOK, "")
		for _, a := range r.body["agents"].([]any) {
			if m := a.(map[string]any); m["agent_key"] == agent {
				return m
			}
		}
		t.Fatal("missing agent preview")
		return nil
	}
	assertDelivery := func(version string) {
		t.Helper()
		pkgs, _ := d.EnsurePackages(ctx, inst)
		want, skips, err := d.ConfigPackagesForImage(ctx, inst, nil)
		if err != nil {
			t.Fatal(err)
		}
		if version == "" {
			if len(pkgs)+len(want) != 0 || len(skips) == 0 {
				t.Errorf("expected an unavailable package, got ensure=%d config=%v skips=%v", len(pkgs), want, skips)
			}
		} else {
			if len(pkgs) != 1 || pkgs[0].Agent != agent || pkgs[0].Version != version || len(pkgs[0].Files) != 1 || pkgs[0].Files[0].Platform != "linux-arm64" || pkgs[0].Files[0].URL == "" {
				t.Errorf("missing arm64 ensure for %s (package count %d)", version, len(pkgs))
			}
			if len(want) != 1 || want[0].Key != agent || want[0].Version != version {
				t.Errorf("config=%v, want %s", want, version)
			}
		}
		resolved := domain.ParseMemberAgentVersions(read().ResolvedAgentVersions)
		if resolved[agent] != version || resolved["codex"] != "" {
			t.Errorf("resolved=%v, want only %q", resolved, version)
		}
	}
	good := publish(agent, "linux-arm64")
	wrong := publish(agent, "linux-x64")
	missing := publish("codex", "")
	ag := preview()
	ready := map[string]bool{}
	for _, item := range ag["versions"].([]any) {
		v := item.(map[string]any)
		ready[v["version"].(string)] = v["ready"] == true
	}
	if !ready[good] || ready[wrong] || ag["default_version"] != good || ag["latest_version"] != good {
		t.Errorf("wrong arm64 preview: %v", ag)
	}
	expect(t, put(map[string]string{agent: wrong, "codex": missing}), http.StatusOK, "")
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			if i%2 == 0 {
				d.EnsurePackages(ctx, inst)
			} else {
				if _, _, err := d.ConfigPackagesForImage(ctx, inst, nil); err != nil {
					t.Errorf("config packages: %v", err)
				}
			}
		})
	}
	wg.Wait()
	assertDelivery(good)
	other := inst
	other.TenantID = w.tenantB
	if pkgs, _ := d.EnsurePackages(ctx, other); len(pkgs) != 0 {
		t.Fatal("cross-tenant delivery from caller snapshot")
	}

	if selected := preview()["selected_version"]; selected != wrong {
		t.Errorf("lost requested version: %v", selected)
	}
	changes := func() []map[string]any {
		var result []map[string]any
		for _, event := range instanceWarnings(ctx, t, w.tenantA, id) {
			if event["code"] == "agent_version_changed" {
				result = append(result, event)
			}
		}
		return result
	}
	if got := changes(); len(got) != 2 {
		t.Errorf("expected one version change per invalid agent across retries: %v", got)
	} else {
		for _, change := range got {
			if change["reason"] != domain.AgentPackageNotFetched {
				t.Errorf("missing architecture or package reason: %v", change)
			}
		}
	}
	if got := auditCount(t, "agent_version_changed", id, "success"); got != 1 {
		t.Errorf("resolution audits=%d, want one atomic update", got)
	}
	if err := db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		logs, err := q.ListAuditLogsPage(ctx, sqlc.ListAuditLogsPageParams{
			TenantID: pgtype.Text{String: w.tenantA, Valid: true}, Action: pgtype.Text{String: "agent_version_changed", Valid: true},
			ResourceID: pgtype.Text{String: id, Valid: true}, PageLimit: 1,
		})
		if err != nil {
			return err
		}
		var params struct {
			Code    string           `json:"code"`
			Changes []map[string]any `json:"changes"`
		}
		if len(logs) != 1 || json.Unmarshal(logs[0].ParamsDigest, &params) != nil || params.Code != "agent_version_changed" || len(params.Changes) != 2 {
			t.Error("missing version-change audit metadata")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, put(map[string]string{agent: ""}), http.StatusOK, "")
	if versions := domain.ParseMemberAgentVersions(read().AgentVersions); len(versions) != 0 {
		t.Fatalf("omitted and explicitly cleared selections: %v", versions)
	}
	assertDelivery(good)
	newer := publish(agent, "linux-arm64")
	assertDelivery(good)
	expect(t, c.do(http.MethodPatch, "/tenant-agents/"+agent, map[string]any{"upgrade_policy": "follow_latest"}, bearer(w.adminA), h), http.StatusOK, "")
	assertDelivery(newer)
	block := func(version string) {
		t.Helper()
		expect(t, c.do(http.MethodPost, "/agents/"+agent+"/versions/"+version+":block", map[string]any{"reason": "withdrawn"}, bearer(w.super)), http.StatusOK, "")
	}
	before := len(changes())
	block(newer)
	assertDelivery(good)
	assertDelivery(good)
	if got := changes(); len(got) != before+1 || got[before]["previous_version"] != newer || got[before]["version"] != good {
		t.Errorf("blocked retained version: %v", got)
	}
	expect(t, put(map[string]string{agent: newer, "codex": missing}), http.StatusBadRequest, "INVALID_ARGUMENT")
	if len(domain.ParseMemberAgentVersions(read().AgentVersions)) != 0 {
		t.Fatal("an invalid replacement wrote a partial selection")
	}

	block(good)
	assertDelivery("")
	assertDelivery("")
	if got := changes(); len(got) != before+2 || got[before+1]["previous_version"] != good || got[before+1]["version"] != "" {
		t.Errorf("empty candidate warning: %v", got)
	}
	expect(t, c.putGzip("/agents/"+agent+"/versions/"+wrong+"/artifacts/linux-arm64", artifactTarball(t, agent, wrong, "linux-arm64"), bearer(w.super)), http.StatusOK, "")
	if want, _, err := d.ConfigPackagesForImage(ctx, inst, nil); err != nil || len(want) != 1 || want[0].Version != wrong {
		t.Fatalf("missing delivery after retry: %v err=%v", want, err)
	}
	if pkgs, _ := d.EnsurePackages(ctx, inst); len(pkgs) != 1 || pkgs[0].Version != wrong || len(pkgs[0].Files) != 2 {
		t.Fatal("missing dual-architecture package on retry")
	}
}

func TestAgentPackageSettingsConcurrentUpdates(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	t.Cleanup(func() { resetAgentPackageSettings(t, c, w.super) })
	both := func(a, b func() response) {
		t.Helper()
		var wg sync.WaitGroup
		res := make([]response, 2)
		for i, f := range []func() response{a, b} {
			wg.Add(1)
			go func() { defer wg.Done(); res[i] = f() }()
		}
		wg.Wait()
		for _, r := range res {
			expect(t, r, http.StatusOK, "")
		}
	}
	h := tenantHeader(w.slugA)
	for round := range 15 {
		resetAgentPackageSettings(t, c, w.super)
		both(func() response {
			return c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{
				"cli_source": "image", "auto_fetch_on_publish": false, "gc_unreferenced_objects": true,
			}, bearer(w.super))
		}, func() response {
			return c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{
				"cli_source": "image", "auto_fetch_on_publish": false, "fetch_verified_only": true,
			}, bearer(w.super))
		})
		r := c.do(http.MethodGet, "/platform/agent-package-settings", nil, bearer(w.super))
		if r.body["gc_unreferenced_objects"] != true || r.body["fetch_verified_only"] != true {
			t.Fatalf("round %d: a concurrent update was lost: %v", round, r.body)
		}

		expect(t, c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"member_version_choice": false, "compatible_fallback": "inherit"},
			bearer(w.adminA), h), http.StatusOK, "")
		both(func() response {
			return c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"member_version_choice": true}, bearer(w.adminA), h)
		}, func() response {
			return c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"compatible_fallback": "enabled"}, bearer(w.adminA), h)
		})
		r = c.do(http.MethodGet, "/agent-package-policy", nil, bearer(w.adminA), h)
		if r.body["member_version_choice"] != true || r.str("compatible_fallback") != "enabled" {
			t.Fatalf("round %d: a concurrent tenant policy update was lost: %v", round, r.body)
		}
	}
	expect(t, c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"member_version_choice": false, "compatible_fallback": "inherit"},
		bearer(w.adminA), h), http.StatusOK, "")
}
