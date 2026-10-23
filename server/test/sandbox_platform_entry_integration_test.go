//go:build integration

package test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// relayEntry 是测试部署公布的公网中继地址（D-080）。
var relayEntry = config.RelayEntry{EnrollAddr: "relay.opengent.test:18443", HubAddr: "relay.opengent.test:18444"}

func errorReason(r response) any {
	e, _ := r.body["error"].(map[string]any)
	d, _ := e["details"].(map[string]any)
	return d["reason"]
}

// TestSandboxPlatformEntry 覆盖沙箱目标的平台入口（D-080，PR3）：部署未配置中继时不能选择 relay（INVALID_STATE，
// relay_not_configured）；配置后租户管理员可以修改（写审计），成员 403、跨租户 404、非沙箱目标 400；E2B 目标直连而平台
// 地址是私有地址时凭据校验给出 platform_entry_private 提示（不影响结果，改用中继后不再显示）。
func TestSandboxPlatformEntry(t *testing.T) {
	osb := map[string]any{"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8090", "max_concurrency": 3}

	// 没有中继的部署。
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": fakeSandboxDriver{}, "e2b": fakeSandboxDriver{}})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	relayOSB := map[string]any{"platform_entry": "relay"}
	for k, v := range osb {
		relayOSB[k] = v
	}
	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "osb-relay", "type": "sandbox", "sandbox": relayOSB}, bearer(w.adminA), h)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if errorReason(r) != "relay_not_configured" {
		t.Fatalf("create with relay without a deployment relay: %v", r.body)
	}
	r = c.do(http.MethodPost, "/targets", map[string]any{"name": "osb", "type": "sandbox", "sandbox": osb}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	if sb := r.body["sandbox"].(map[string]any); sb["platform_entry"] != "direct" || sb["relay_available"] != false || sb["instances_on_other_entry"] != float64(0) {
		t.Fatalf("default platform entry: %v", sb)
	}
	r = c.do(http.MethodPatch, "/targets/"+target, map[string]any{"platform_entry": "relay"}, bearer(w.adminA), h)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if errorReason(r) != "relay_not_configured" {
		t.Fatalf("relay without a deployment relay: %v", r.body)
	}
	if r := c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(w.adminA), h); r.body["relay_available"] != false {
		t.Fatalf("drivers without relay: %v", r.body)
	}

	// 配置了中继、平台地址是私有地址的部署。
	c, built = newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		cfg.Tunnel.EnrollPublicAddr, cfg.Tunnel.HubPublicAddr = "10.1.7.232:8443", "10.1.7.232:8444"
		cfg.Tunnel.RelayEntry = relayEntry
	})
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": fakeSandboxDriver{}, "e2b": fakeSandboxDriver{}})
	w = setupWorld(t, c)
	h = tenantHeader(w.slugA)
	if r := c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(w.adminA), h); r.body["relay_available"] != true {
		t.Fatalf("drivers with relay: %v", r.body)
	}
	r = c.do(http.MethodPost, "/targets", map[string]any{"name": "osb-relay", "type": "sandbox", "sandbox": relayOSB}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	if sb := r.body["sandbox"].(map[string]any); sb["platform_entry"] != "relay" || sb["relay_available"] != true {
		t.Fatalf("created with relay: %v", sb)
	}
	r = c.do(http.MethodPost, "/targets", map[string]any{"name": "e2b", "type": "sandbox", "sandbox": map[string]any{
		"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://10.0.0.6:3000", "max_concurrency": 2,
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	e2b := r.str("id")

	// 凭据校验：直连入口、平台地址为私有地址时提示，但校验通过。
	r = c.do(http.MethodPut, "/targets/"+e2b+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	check := r.body["check"].(map[string]any)
	if check["ok"] != true || !slices.Equal(anyStrings(check["warnings"]), []string{"platform_entry_private"}) {
		t.Fatalf("private platform address on a direct e2b target: %v", check)
	}

	// 修改入口：成员 403、跨租户 404、非沙箱目标与无效取值 400。
	expect(t, c.do(http.MethodPatch, "/targets/"+e2b, map[string]any{"platform_entry": "relay"}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/targets/"+e2b, map[string]any{"platform_entry": "relay"}, bearer(w.super), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	docker := c.do(http.MethodPost, "/targets", map[string]any{"name": "docker", "type": "docker"}, bearer(w.adminA), h).str("id")
	expect(t, c.do(http.MethodPatch, "/targets/"+docker, map[string]any{"platform_entry": "relay"}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/targets/"+e2b, map[string]any{"platform_entry": "sni"}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodPatch, "/targets/"+e2b, map[string]any{"platform_entry": "relay"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	sb := r.body["sandbox"].(map[string]any)
	if sb["platform_entry"] != "relay" || len(anyStrings(sb["check"].(map[string]any)["warnings"])) != 0 {
		t.Fatalf("after switching to relay: %v", sb)
	}
	if a := latestAudit(t, "updateTarget", e2b, "success"); !strings.Contains(a.params, "relay") {
		t.Fatalf("audit of the platform entry change: %+v", a)
	}
	r = c.do(http.MethodPost, "/targets/"+e2b+"/sandbox-credential:verify", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if ws := anyStrings(r.body["check"].(map[string]any)["warnings"]); len(ws) != 0 {
		t.Fatalf("relay targets get no private address warning: %v", ws)
	}
}

func anyStrings(v any) []string {
	items, _ := v.([]any)
	out := []string{}
	for _, it := range items {
		out = append(out, it.(string))
	}
	return out
}

// TestSandboxPlatformEntryLifecycle：沙箱按创建时的入口注入地址——修改目标入口后新建的实例拿到中继地址（驱动按注入的
// 地址放行出站），已有实例暂停后恢复仍沿用直连地址，直到重建清除放置。
func TestSandboxPlatformEntryLifecycle(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.Tunnel.RelayEntry = relayEntry })
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	runtimeAddr, _ := startFakeRuntimeAgent(t, lp.nodePlatform)
	platform := &fakeSandboxPlatform{t: t, runtime: runtimeAddr, enroll: lp.enrollAddr, hub: lp.hubAddr, dirs: map[string]string{}, running: map[string]context.CancelFunc{}, calls: map[string]int{}}
	lp.built.Lifecycle.Sandboxes.Drivers["opensandbox"] = platform
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": platform})
	t.Cleanup(func() {
		platform.mu.Lock()
		defer platform.mu.Unlock()
		for _, cancel := range platform.running {
			cancel()
		}
	})
	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "osb", "type": "sandbox", "sandbox": map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://opensandbox.test:8090", "max_concurrency": 2,
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	lastEnv := func() map[string]string {
		platform.mu.Lock()
		defer platform.mu.Unlock()
		return platform.env
	}
	entryOf := func(id string) pgtype.Text {
		var e pgtype.Text
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT platform_entry FROM agent_instances WHERE id = $1`, id).Scan(&e)
		}); err != nil {
			t.Fatal(err)
		}
		return e
	}
	direct := []string{"opengent.test:8443", "opengent.test:8444"}
	relay := []string{relayEntry.EnrollAddr, relayEntry.HubAddr}

	// 直连入口创建的实例。
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "direct", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	first := instOf(r)["id"].(string)
	lp.waitState(t, first, "running")
	if got := sandbox.PlatformAddrs(lastEnv(), nil); !slices.Equal(got, direct) || entryOf(first).String != "direct" {
		t.Fatalf("direct instance: addrs %v, entry %v", got, entryOf(first))
	}

	// 改用中继：已有实例不受影响，界面显示 1 个实例仍使用原入口。
	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{"platform_entry": "relay"}, bearer(w.adminA), h), http.StatusOK, "")
	if got := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).body["sandbox"].(map[string]any)["instances_on_other_entry"]; got != float64(1) {
		t.Fatalf("instances on the previous entry: %v", got)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+first+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, first, "hibernated")
	expect(t, c.do(http.MethodPost, "/instances/"+first+":wake", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, first, "running")
	if got := sandbox.PlatformAddrs(lastEnv(), nil); !slices.Equal(got, direct) {
		t.Fatalf("resumed sandbox must keep its entry: %v", got)
	}

	// 之后新建的实例经中继。
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "relay", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	second := instOf(r)["id"].(string)
	lp.waitState(t, second, "running")
	env := lastEnv()
	if got := sandbox.PlatformAddrs(env, nil); !slices.Equal(got, relay) || entryOf(second).String != "relay" {
		t.Fatalf("relay instance: addrs %v, entry %v", got, entryOf(second))
	}
	if env[service.EnvTunnelServerName] == "" || env[service.EnvTunnelCAFingerprint] == "" || env[service.EnvInstanceTunnel] != "1" {
		t.Fatalf("server name and CA pin are unchanged through the relay: %v", env)
	}

	// 重建清除放置时一并清除入口记录，新沙箱按目标当前的入口创建。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.ClearInstancePlacement(ctx, sqlc.ClearInstancePlacementParams{TenantID: w.tenantA, ID: first})
	}); err != nil {
		t.Fatal(err)
	}
	if e := entryOf(first); e.Valid {
		t.Fatalf("clearing the placement must clear the entry: %v", e)
	}
}
