//go:build integration

package test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// fakeTemplateDriver 是需要模板的沙箱驱动：Prepare 记录请求并把模板记为就绪。
type fakeTemplateDriver struct {
	fakeSandboxDriver
	rec      sandbox.TemplateRecorder
	mu       sync.Mutex
	prepared []string
	done     chan struct{}
}

func (f *fakeTemplateDriver) Prepare(ctx context.Context, t sandbox.Target, image string, res provider.Resources) error {
	f.mu.Lock()
	f.prepared = append(f.prepared, t.SandboxURL+"|"+image)
	f.mu.Unlock()
	err := f.rec.RecordSandboxTemplate(ctx, t, sandbox.Template{
		Name: "opengent-test", Image: image, CPUCount: (res.CPUMillis + 999) / 1000, MemoryMB: res.MemoryBytes >> 20, Status: "ready",
	})
	f.done <- struct{}{}
	return err
}

// TestE2BSandboxTarget 覆盖 E2B 协议目标（M2 U7）：sandbox_url 只用于 e2b，明文 HTTP 只允许私有 / 回环 IP；凭据校验通过后
// 预先构建默认 Runtime 版本 × 默认规格的模板，构建记录出现在目标详情中；sandbox_templates 的 RLS。
func TestE2BSandboxTarget(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	drv := &fakeTemplateDriver{rec: built.Targets, done: make(chan struct{}, 4)}
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": fakeSandboxDriver{}, "e2b": drv})
	create := func(name string, sb map[string]any) response {
		return c.do(http.MethodPost, "/targets", map[string]any{"name": name, "type": "sandbox", "sandbox": sb}, bearer(w.adminA), h)
	}
	embed := map[string]any{
		"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://192.168.31.234:3000", "sandbox_url": "http://192.168.31.234:3002", "max_concurrency": 4,
	}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for kk, vv := range embed {
			m[kk] = vv
		}
		m[k] = v
		return m
	}
	expect(t, create("public-http", with("endpoint", "http://e2b.example.com")), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create("public-sandbox-url", with("sandbox_url", "http://sandbox.example.com")), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create("osb-sandbox-url", map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8090", "sandbox_url": "http://10.0.0.5:3002", "max_concurrency": 1,
	}), http.StatusBadRequest, "INVALID_ARGUMENT")
	// 由集群限制出站只用于 OpenSandbox（M2 U6）。
	expect(t, create("e2b-cluster-egress", with("egress_policy", "cluster")), http.StatusBadRequest, "INVALID_ARGUMENT")
	r := create("osb-cluster-egress", map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8090", "max_concurrency": 1, "egress_policy": "cluster",
	})
	expect(t, r, http.StatusCreated, "")
	if sb := r.body["sandbox"].(map[string]any); sb["egress_policy"] != "cluster" {
		t.Fatalf("created opensandbox target: %v", r.body)
	}

	r = create("embed", embed)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	if sb := r.body["sandbox"].(map[string]any); sb["sandbox_url"] != "http://192.168.31.234:3002" || sb["templates"] != nil || sb["egress_policy"] != "sandbox" {
		t.Fatalf("created e2b target: %v", r.body)
	}

	// 凭据校验通过后预先构建模板（默认 Runtime 版本 × 默认规格）。
	image := fakeDigestImage()
	useDefaultRuntime(t, c, w.super, image)
	waitPrepared := func() {
		select {
		case <-drv.done:
		case <-time.After(10 * time.Second):
			t.Fatal("the template was not prepared")
		}
	}
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h), http.StatusOK, "")
	waitPrepared()
	drv.mu.Lock()
	prepared := append([]string(nil), drv.prepared...)
	drv.mu.Unlock()
	if len(prepared) != 1 || prepared[0] != "http://192.168.31.234:3002|"+image {
		t.Fatalf("prepare calls: %v", prepared)
	}
	r = c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h)
	tpls, _ := r.body["sandbox"].(map[string]any)["templates"].([]any)
	if len(tpls) != 1 {
		t.Fatalf("templates in the target detail: %v", r.body)
	}
	if tp := tpls[0].(map[string]any); tp["name"] != "opengent-test" || tp["status"] != "ready" || tp["cpu_count"].(float64) < 1 || tp["image"] != image {
		t.Fatalf("template: %v", tp)
	}
	// 重新校验通过时再次确认模板（已就绪时驱动直接返回）。
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/sandbox-credential:verify", nil, bearer(w.adminA), h), http.StatusOK, "")
	waitPrepared()

	// RLS：其他租户与无作用域读不到模板记录，也不能为其他租户写入。
	count := func(scope store.Scope) int {
		var n int
		if err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM sandbox_templates WHERE target_id = $1`, target).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if own, other, none := count(store.Scope{TenantID: w.tenantA}), count(store.Scope{TenantID: w.tenantB}), count(store.Scope{}); own != 1 || other != 0 || none != 0 {
		t.Fatalf("visible templates: own %d, other %d, none %d", own, other, none)
	}
	err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.UpsertSandboxTemplate(ctx, sqlc.UpsertSandboxTemplateParams{
			TargetID: target, TenantID: w.tenantA, Name: "x", Image: "x", CpuCount: 1, MemoryMb: 512, Status: "ready",
		})
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant insert must be rejected by RLS, got %v", err)
	}
}
