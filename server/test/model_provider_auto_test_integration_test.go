//go:build integration

// 模型供应商测试结果的保存与定期自动测试（产品负责人 2026-10-25，第 233 项）：默认不保存（列表没有 last_test，周期任务不测试）；
// 租户管理员开启后，手动测试与周期任务（经真实的 Gateway 代换监听）的结果保存在供应商上并出现在列表中，不含 Key、上游地址与
// 正文；修改供应商清除它的结果，关闭开关清除全部结果并停止自动测试。只有租户管理员能读写设置，写审计，其他租户 404。
package test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

func toJSONString(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestModelProviderAutoTestSwitch(t *testing.T) {
	ctx := context.Background()
	const goodKey = "sk-ant-AUTOTEST-SECRET-GOOD"
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	credAddr := lis.Addr().String()
	_ = lis.Close()
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		cfg.Tunnel.CredentialAddr = credAddr
	})
	w := setupWorld(t, c)
	hA, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)

	var probes atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		probes.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+goodKey {
			rw.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(rw, `{"error":{"message":"AUTOTEST_UPSTREAM_BODY"}}`)
			return
		}
		_, _ = io.WriteString(rw, `{"data":[]}`)
	}))
	defer upstream.Close()
	models := []map[string]any{{"slug": "m1"}}
	r := c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "anthropic", "name": "ant", "base_url": upstream.URL + "/anthropic", "api_key": goodKey, "models": models,
	}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	provID := r.str("id")
	// 租户 B 的供应商：B 没有开启，周期任务不能测试它。
	expect(t, c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "anthropic", "name": "b", "base_url": upstream.URL + "/b", "api_key": goodKey, "models": models,
	}, bearer(w.super), hB), http.StatusCreated, "")

	logs := &syncBuffer{}
	stop, _, err := app.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credAddr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
	}, db, built.CA, clock.Real{}, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	eventually(t, "credential proxy listening", func() bool {
		conn, err := net.Dial("tcp", credAddr)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})
	lastTest := func() map[string]any {
		t.Helper()
		r := c.do(http.MethodGet, "/model-providers/"+provID, nil, bearer(w.adminA), hA)
		expect(t, r, http.StatusOK, "")
		lt, _ := r.body["last_test"].(map[string]any)
		return lt
	}
	settings := func(token string, h opt, body map[string]any) response {
		t.Helper()
		if body == nil {
			return c.do(http.MethodGet, "/model-provider-settings", nil, bearer(token), h)
		}
		return c.do(http.MethodPut, "/model-provider-settings", body, bearer(token), h)
	}

	// 默认：关闭，手动测试不保存，周期任务什么也不测。
	r = settings(w.adminA, hA, nil)
	expect(t, r, http.StatusOK, "")
	if r.body["auto_test"] != false || r.body["auto_test_interval_minutes"] != float64(360) {
		t.Fatalf("defaults: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/model-providers/"+provID+":test", nil, bearer(w.adminA), hA), http.StatusOK, "")
	if lt := lastTest(); lt != nil {
		t.Fatalf("results must not be stored by default: %v", lt)
	}
	before := probes.Load()
	if err := built.ModelProviders.SweepModelProviderTests(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if probes.Load() != before {
		t.Fatal("the periodic test must not run while the switch is off")
	}

	// 权限：成员 403；其他租户 404。
	expect(t, settings(w.memberA, hA, nil), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, settings(w.memberA, hA, map[string]any{"auto_test": true}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, settings(w.adminA, hB, map[string]any{"auto_test": true}), http.StatusNotFound, "NOT_FOUND")

	// 开启：写审计；手动测试的结果保存。
	r = settings(w.adminA, hA, map[string]any{"auto_test": true})
	expect(t, r, http.StatusOK, "")
	if r.body["auto_test"] != true {
		t.Fatalf("enabled: %v", r.body)
	}
	if p := auditParams(t, w.tenantA, "updateModelProviderSettings"); p["auto_test"] != true || p["previous"] != false {
		t.Fatalf("audit: %v", p)
	}
	expect(t, c.do(http.MethodPost, "/model-providers/"+provID+":test", nil, bearer(w.adminA), hA), http.StatusOK, "")
	lt := lastTest()
	if lt == nil || lt["ok"] != true || lt["automatic"] != false || lt["checked_at"] == nil || lt["error_class"] != nil {
		t.Fatalf("manual result: %v", lt)
	}

	// 修改供应商（换成错误的 Key）清除结果；周期任务测试从未测试的供应商并保存失败分类，只测试开启了的租户。
	expect(t, c.do(http.MethodPatch, "/model-providers/"+provID, map[string]any{"api_key": "sk-ant-AUTOTEST-SECRET-WRONG"}, bearer(w.adminA), hA), http.StatusOK, "")
	if lt := lastTest(); lt != nil {
		t.Fatalf("an update must clear the result: %v", lt)
	}
	before = probes.Load()
	if err := built.ModelProviders.SweepModelProviderTests(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := probes.Load() - before; n != 1 {
		t.Fatalf("the sweep must probe only tenant A's provider, probed %d", n)
	}
	lt = lastTest()
	if lt == nil || lt["ok"] != false || lt["error_class"] != "auth" || lt["automatic"] != true {
		t.Fatalf("automatic result: %v", lt)
	}
	// 未到间隔时不再测试；到期后再测。
	before = probes.Load()
	if err := built.ModelProviders.SweepModelProviderTests(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := built.ModelProviders.SweepModelProviderTests(ctx, time.Now().Add(7*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := probes.Load() - before; n != 1 {
		t.Fatalf("interval: probed %d", n)
	}

	// 列表同样返回结果；Key 与上游正文不出现在响应与审计中（上游地址是供应商本身的字段，last_test 中没有）。
	r = c.do(http.MethodGet, "/model-providers", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	raw := r.raw()
	if !strings.Contains(raw, `"last_test"`) {
		t.Fatalf("list: %s", raw)
	}
	for _, s := range []string{goodKey, "AUTOTEST-SECRET-WRONG", "AUTOTEST_UPSTREAM_BODY"} {
		if strings.Contains(raw, s) || auditParamsContaining(t, s) != 0 {
			t.Fatalf("%q leaked", s)
		}
	}
	if strings.Contains(toJSONString(lt), upstream.URL) {
		t.Fatalf("last_test must not contain the upstream address: %v", lt)
	}

	// 关闭：清除结果，周期任务停止。
	expect(t, settings(w.adminA, hA, map[string]any{"auto_test": false}), http.StatusOK, "")
	if lt := lastTest(); lt != nil {
		t.Fatalf("disabling must clear results: %v", lt)
	}
	before = probes.Load()
	if err := built.ModelProviders.SweepModelProviderTests(ctx, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if probes.Load() != before {
		t.Fatal("the periodic test must stop when the switch is off")
	}
}
