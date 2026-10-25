//go:build integration

// 模型供应商连通性测试（`POST /model-providers/{id}:test`，需求文档 §10.2.9）：控制面没有到供应商的出站路径，经 Gateway 代换监听
// 的内部端点 `/internal/model-providers/test`（只接受控制面证书）执行，Gateway 解密 Key 并以代换路径相同的认证方式请求模型列表。
// 覆盖：Anthropic 兼容地址（Bearer）与 OpenAI 成功、Key 错误（auth）、云元数据地址不发请求（no_address）、跨租户 404、成员 403、
// Gateway 未启动 UNAVAILABLE；Key、上游地址与上游正文不进入响应、审计与日志。
package test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelProviderConnectivityTest(t *testing.T) {
	ctx := context.Background()
	const (
		antKey   = "sk-ant-PROVTEST-SECRET-GOOD"
		wrongKey = "sk-ant-PROVTEST-SECRET-WRONG"
		oaiKey   = "sk-oai-PROVTEST-SECRET-GOOD"
	)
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

	var mu sync.Mutex
	var seen []string
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Anthropic-Version"))
		mu.Unlock()
		auth := r.Header.Get("Authorization")
		if r.Method != http.MethodGet || (auth != "Bearer "+antKey && auth != "Bearer "+oaiKey) || r.Header.Get("X-Api-Key") != "" {
			rw.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(rw, `{"error":{"message":"SECRET_UPSTREAM_ERROR"}}`)
			return
		}
		_, _ = io.WriteString(rw, `{"data":[]}`)
	}))
	defer upstream.Close()
	models := []map[string]any{{"slug": "m1"}}
	create := func(token string, h opt, body map[string]any) string {
		t.Helper()
		r := c.do(http.MethodPost, "/model-providers", body, bearer(token), h)
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	antID := create(w.adminA, hA, map[string]any{"type": "anthropic", "name": "ant", "base_url": upstream.URL + "/anthropic", "api_key": antKey, "models": models})
	oaiID := create(w.adminA, hA, map[string]any{"type": "openai", "name": "oai", "base_url": upstream.URL + "/v1", "api_key": oaiKey, "models": models})
	otherID := create(w.super, hB, map[string]any{"type": "openai", "name": "b", "api_key": "sk-other", "models": models})
	test := func(id, token string, h opt) response {
		t.Helper()
		return c.do(http.MethodPost, "/model-providers/"+id+":test", nil, bearer(token), h)
	}

	// Gateway 还没有启动：UNAVAILABLE；权限检查不依赖 Gateway。
	expect(t, test(antID, w.adminA, hA), http.StatusServiceUnavailable, "UNAVAILABLE")
	expect(t, test(antID, w.memberA, hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, test(otherID, w.adminA, hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, test(antID, w.super, hB), http.StatusNotFound, "NOT_FOUND")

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

	var bodies []string
	check := func(id string, ok bool, class string) {
		t.Helper()
		r := test(id, w.adminA, hA)
		expect(t, r, http.StatusOK, "")
		bodies = append(bodies, r.raw())
		if r.body["ok"] != ok || (class == "" && r.body["error_class"] != nil) || (class != "" && r.str("error_class") != class) ||
			r.str("checked_at") == "" || r.body["latency_ms"] == nil {
			t.Fatalf("%s: %s", id, r.raw())
		}
	}
	// 1. 成功：Anthropic 兼容地址（自定义地址用 Bearer，带 anthropic-version）与 OpenAI。
	check(antID, true, "")
	check(oaiID, true, "")
	mu.Lock()
	if len(seen) != 2 || seen[0] != "GET /anthropic/v1/models 2023-06-01" || seen[1] != "GET /v1/models " {
		t.Fatalf("upstream requests: %q", seen)
	}
	mu.Unlock()
	// 2. Key 错误：auth，上游正文不回显。
	expect(t, c.do(http.MethodPatch, "/model-providers/"+antID, map[string]any{"api_key": wrongKey}, bearer(w.adminA), hA), http.StatusOK, "")
	check(antID, false, "auth")
	// 3. 云元数据地址：不发请求（地址保存时只做格式校验，这里直接改库）。
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_providers SET base_url = 'http://169.254.169.254/v1' WHERE tenant_id = $1 AND id = $2`, w.tenantA, oaiID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	before := len(seen)
	mu.Unlock()
	check(oaiID, false, "no_address")
	mu.Lock()
	if len(seen) != before {
		t.Fatal("a metadata address was probed")
	}
	mu.Unlock()
	// 4. 跨租户仍为 404。
	expect(t, test(otherID, w.adminA, hA), http.StatusNotFound, "NOT_FOUND")

	// 5. 审计：每次完成的测试一条成功的 testModelProvider；Key、上游地址与正文不进入响应、审计与 Gateway 日志。
	if n := auditCount(t, "testModelProvider", antID, "success"); n != 2 {
		t.Fatalf("audits for %s: %d", antID, n)
	}
	all := strings.Join(bodies, "\n") + logs.String()
	for _, s := range []string{antKey, wrongKey, oaiKey, "SECRET_UPSTREAM", upstream.URL} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into the responses or Gateway logs:\n%s", s, all)
		}
	}
	for _, s := range []string{antKey, wrongKey, oaiKey} {
		if n := auditParamsContaining(t, s); n != 0 {
			t.Fatalf("%q in %d audit entries", s, n)
		}
	}
}
