//go:build integration

package test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// fakeSandboxDriver 只接受 API Key "good-key"。
type fakeSandboxDriver struct{}

func (fakeSandboxDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{Persistence: provider.PersistenceDisk, Hibernate: provider.HibernatePause, Hosting: provider.HostingSelfHosted, UserIsolation: true}
}

func (fakeSandboxDriver) Check(_ context.Context, t sandbox.Target) provider.SandboxCheck {
	if t.APIKey == "good-key" {
		return provider.SandboxCheck{Reachable: true, Authorized: true}
	}
	return provider.SandboxCheck{Reachable: true, Error: "401 unauthorized"}
}

// TestSandboxTargets 覆盖沙箱平台目标的模型与接入（M2 U5）：只能选择已注册的驱动；SaaS 托管需要套餐开放并确认数据处理；
// API Key 只写不读、末 4 位；更换健康的 Key 时新 Key 必须通过校验；没有节点与注册令牌；成员 403、跨租户 404、RLS。
func TestSandboxTargets(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	osb := map[string]any{"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8090", "max_concurrency": 3}
	create := func(token string, body map[string]any, hdr opt) response {
		return c.do(http.MethodPost, "/targets", body, bearer(token), hdr)
	}

	// 没有注册的驱动：不能创建。
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{})
	expect(t, create(w.adminA, map[string]any{"name": "osb", "type": "sandbox", "sandbox": osb}, h), http.StatusBadRequest, "INVALID_ARGUMENT")
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": fakeSandboxDriver{}, "e2b": fakeSandboxDriver{}})

	drivers := func() map[string]string {
		r := c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
		out := map[string]string{}
		for _, it := range r.body["items"].([]any) {
			m := it.(map[string]any)
			var hs []string
			for _, x := range m["hosting"].([]any) {
				hs = append(hs, x.(string))
			}
			out[m["driver"].(string)] = strings.Join(hs, ",")
		}
		return out
	}
	if got := drivers(); got["opensandbox"] != "self-hosted" || got["e2b"] != "self-hosted" {
		t.Fatalf("drivers without SaaS: %v", got)
	}
	expect(t, c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")

	// 自托管的 OpenSandbox。
	r := create(w.adminA, map[string]any{"name": "osb", "type": "sandbox", "sandbox": osb}, h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	sb := r.body["sandbox"].(map[string]any)
	if r.str("status") != "pending" || r.body["nodes_total"] != float64(0) || sb["driver"] != "opensandbox" || sb["max_concurrency"] != float64(3) || sb["key_last4"] != "" {
		t.Fatalf("created sandbox target: %v", r.body)
	}
	expect(t, create(w.adminA, map[string]any{"name": "osb-saas", "type": "sandbox", "sandbox": map[string]any{
		"driver": "opensandbox", "hosting": "saas", "endpoint": "https://x.test", "max_concurrency": 1, "region": "us", "data_processor": "x", "acknowledge_data_processing": true,
	}}, h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create(w.adminA, map[string]any{"name": "docker-with-sandbox", "type": "docker", "sandbox": osb}, h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create(w.memberA, map[string]any{"name": "osb2", "type": "sandbox", "sandbox": osb}, h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")

	// SaaS：套餐未开放时拒绝；开放后需要确认数据处理并标注地域与处理方。
	e2bSaaS := map[string]any{"driver": "e2b", "hosting": "saas", "endpoint": "https://api.e2b.dev", "max_concurrency": 10, "region": "us-west", "data_processor": "E2B Inc.", "acknowledge_data_processing": true}
	r = create(w.adminA, map[string]any{"name": "e2b", "type": "sandbox", "sandbox": e2bSaaS}, h)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if d, _ := r.body["error"].(map[string]any)["details"].(map[string]any); d["reason"] != "saas_not_allowed" {
		t.Fatalf("saas rejection details: %v", r.body)
	}
	var planID string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT plan_id FROM tenants WHERE id = $1`, w.tenantA).Scan(&planID)
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": true}, bearer(w.super)), http.StatusOK, "")
	t.Cleanup(func() {
		c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": false}, bearer(w.super))
	})
	if got := drivers(); got["e2b"] != "self-hosted,saas" || got["opensandbox"] != "self-hosted" {
		t.Fatalf("drivers with SaaS: %v", got)
	}
	unacked := map[string]any{}
	for k, v := range e2bSaaS {
		unacked[k] = v
	}
	unacked["acknowledge_data_processing"] = false
	expect(t, create(w.adminA, map[string]any{"name": "e2b", "type": "sandbox", "sandbox": unacked}, h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create(w.adminA, map[string]any{"name": "e2b", "type": "sandbox", "sandbox": e2bSaaS}, h), http.StatusCreated, "")

	// API Key：首次填写校验失败也保存；之后用通过校验的 Key 更换；健康时失败的新 Key 不替换。
	put := func(key string) response {
		return c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": key}, bearer(w.adminA), h)
	}
	status := func() string { return c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).str("status") }
	expect(t, c.do(http.MethodGet, "/targets/"+target+"/sandbox-credential", nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	r = put("bad-key-1111")
	expect(t, r, http.StatusOK, "")
	if r.str("key_last4") != "1111" || r.body["check"].(map[string]any)["ok"] != false || status() != "not_ready" {
		t.Fatalf("first failing key: %v / %s", r.body, status())
	}
	r = put("good-key")
	expect(t, r, http.StatusOK, "")
	if r.body["check"].(map[string]any)["ok"] != true || status() != "ready" {
		t.Fatalf("good key: %v / %s", r.body, status())
	}
	expect(t, put("bad-key-2222"), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.do(http.MethodGet, "/targets/"+target+"/sandbox-credential", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("key_last4") != "-key" || strings.Contains(r.raw(), "good-key") {
		t.Fatalf("credential summary: %s", r.raw())
	}
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/sandbox-credential:verify", nil, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	// 跨租户：在租户 B 中管理（超级管理员进入租户 B）看不到租户 A 的目标。
	expect(t, c.do(http.MethodGet, "/targets/"+target+"/sandbox-credential", nil, bearer(w.super), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.super), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	// 目标详情中的沙箱配置。
	r = c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h)
	if sb := r.body["sandbox"].(map[string]any); sb["running_instances"] != float64(0) || sb["check"].(map[string]any)["ok"] != true {
		t.Fatalf("target detail: %v", r.body)
	}

	// 修改沙箱配置：无实例时可修改地址、并发限额、出站策略、驱动与驱动选项，已配置 API Key 时自动重新校验。
	r = c.do(http.MethodPatch, "/targets/"+target, map[string]any{
		"sandbox": map[string]any{
			"endpoint":        "http://10.0.0.9:8090",
			"egress_policy":   "cluster",
			"max_concurrency": 8,
		},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if sb := r.body["sandbox"].(map[string]any); sb["endpoint"] != "http://10.0.0.9:8090" || sb["egress_policy"] != "cluster" || sb["max_concurrency"] != float64(8) || sb["check"].(map[string]any)["ok"] != true {
		t.Fatalf("updated sandbox config: %v", r.body)
	}
	r = c.do(http.MethodPatch, "/targets/"+target, map[string]any{
		"sandbox": map[string]any{
			"driver":          "e2b",
			"hosting":         "self-hosted",
			"endpoint":        "http://10.0.0.9:3000",
			"sandbox_url":     "http://10.0.0.9:3002",
			"max_concurrency": 6,
			"options":         map[string]any{"session_cap": "6h"},
		},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if sb := r.body["sandbox"].(map[string]any); sb["driver"] != "e2b" || sb["endpoint"] != "http://10.0.0.9:3000" || sb["sandbox_url"] != "http://10.0.0.9:3002" || sb["egress_policy"] != "sandbox" || sb["options"].(map[string]any)["session_cap"] != "6h" {
		t.Fatalf("switched sandbox driver: %v", r.body)
	}
	// 红线地址拒绝；成员 403；跨租户 404。
	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{
		"sandbox": map[string]any{"endpoint": "http://169.254.169.254:3000"},
	}, bearer(w.adminA), h), http.StatusBadRequest, "ADDRESS_NOT_ALLOWED")
	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{
		"sandbox": map[string]any{"max_concurrency": 9},
	}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{
		"sandbox": map[string]any{"max_concurrency": 9},
	}, bearer(w.super), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	// RLS：其他租户与无作用域读不到沙箱配置，也不能为其他租户写入。
	count := func(scope store.Scope) int {
		var n int
		if err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM target_sandbox_configs WHERE target_id = $1`, target).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if own, other, none := count(store.Scope{TenantID: w.tenantA}), count(store.Scope{TenantID: w.tenantB}), count(store.Scope{}); own != 1 || other != 0 || none != 0 {
		t.Fatalf("visible configs: own %d, other %d, none %d", own, other, none)
	}
	err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.InsertTargetSandboxConfig(ctx, sqlc.InsertTargetSandboxConfigParams{
			TargetID: target, TenantID: w.tenantA, Driver: "opensandbox", Hosting: "self-hosted", Endpoint: "http://x", MaxConcurrency: 1,
		})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant insert must be rejected by RLS, got %v", err)
	}
}
