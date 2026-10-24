//go:build integration

package sub2api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api/sub2apitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// TestRealSub2APISmoke 是对真实 Sub2API 进程的冒烟（默认跳过）：测试先以管理员身份在 Sub2API 中建一个 anthropic 平台的
// group、一个 apikey 账户（上游是本测试进程里的假服务 sub2apitest，只有假 Key）与一个绑定该 group 的推理 Key，然后
// connector 经 Sub2API 0.2.16 的推理 API 调用三种协议（Chat / Responses 由 Sub2API 转换为上游的 Messages）。管理接口只在
// 测试的准备步骤中使用，connector 本身只用推理 Key。
//
// 前提：Sub2API 0.2.16 的管理接口要求管理员先完成"部署与运营合规承诺"的电子确认（ADMIN_COMPLIANCE_ACK_REQUIRED，423），
// 这是运营方自己的确认，测试不代为确认。用平台 Compose 的 sub2api profile 启动（只有假凭据，见
// docs/runtime/ops-deploy-compose.md"Sub2API（可选）"）：
//
//	docker compose --profile sub2api up -d sub2api   # OPENGENT_SUB2API_* 写在 deploy/compose/.env 中
//	（运营方在 http://127.0.0.1:18080 的控制台完成合规确认，或以管理员令牌 POST /api/v1/admin/compliance/accept）
//	OPENGENT_SUB2API_SMOKE_URL=http://127.0.0.1:18080 OPENGENT_SUB2API_SMOKE_ADMIN_EMAIL=<OPENGENT_SUB2API_ADMIN_EMAIL> \
//	  OPENGENT_SUB2API_SMOKE_ADMIN_PASSWORD=<OPENGENT_SUB2API_ADMIN_PASSWORD> \
//	  go test -tags=integration -run RealSub2API -v ./internal/modelgateway/connector/sub2api/
//
// 推理 Key 按管理员自己的余额计费（余额为 0 时 403 INSUFFICIENT_BALANCE），准备步骤会给管理员加 100 的测试额度。
// 容器经 host.docker.internal:18432 访问假上游（OPENGENT_SUB2API_SMOKE_UPSTREAM 改监听地址，
// OPENGENT_SUB2API_SMOKE_UPSTREAM_URL 改容器看到的地址；Linux 上 Compose 容器没有 host.docker.internal，改用 Compose
// 网络的网关地址，例如 http://172.30.42.1:18432）。
func TestRealSub2APISmoke(t *testing.T) {
	raw := os.Getenv("OPENGENT_SUB2API_SMOKE_URL")
	if raw == "" {
		t.Skip("OPENGENT_SUB2API_SMOKE_URL is not set (real Sub2API smoke)")
	}
	listen := envOr("OPENGENT_SUB2API_SMOKE_UPSTREAM", "0.0.0.0:18432")
	upstreamURL := envOr("OPENGENT_SUB2API_SMOKE_UPSTREAM_URL", "http://host.docker.internal:18432")
	const upstreamKey = "sk-upstream-S2A-SMOKE-FAKE"
	upstream := sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{upstreamKey}, Models: []string{"upstream-claude"}, Addr: listen})
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	key := smokeSetup(ctx, t, raw, upstreamURL, upstreamKey)

	conn := sub2api.New(connector.Options{})
	if err := conn.ValidateConnection(ctx, modelgateway.Upstream{BaseURL: base, Credential: modelgateway.Credential{Value: key}}); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if err := conn.ValidateConnection(ctx, modelgateway.Upstream{BaseURL: base, Credential: modelgateway.Credential{Value: "sk-s2a-WRONG"}}); modelgateway.Classify(err) != modelgateway.ErrorAuth {
		t.Fatalf("wrong key: %v", err)
	}
	call := func(proto wire.Protocol, stream bool) (*httptest.ResponseRecorder, modelgateway.CallResult, error) {
		b := body(proto, stream)
		meta, _ := meter.ReadRequestMeta(b)
		w := httptest.NewRecorder()
		res, err := conn.Call(ctx, modelgateway.CallRequest{
			Upstream: modelgateway.Upstream{BaseURL: base, Protocol: proto, Model: "smoke-claude", Credential: modelgateway.Credential{Value: key}},
			Protocol: proto, Path: path(proto), Body: b, Meta: meta, RequestID: "lrq_SMOKE", AttemptID: "lat_SMOKE",
		}, w)
		return w, res, err
	}
	for _, proto := range []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses} {
		for _, stream := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s stream=%v", proto, stream), func(t *testing.T) {
				upstream.Reset()
				w, res, err := call(proto, stream)
				if err != nil || res.StatusCode != http.StatusOK || !strings.Contains(w.Body.String(), "SECRET_ANSWER_TEXT") {
					t.Fatalf("call: %+v %v\n%s", res, err, w.Body.String())
				}
				t.Logf("usage %+v complete=%v", res.Usage, res.Complete)
				reqs := upstream.Requests()
				if len(reqs) == 0 {
					t.Fatal("Sub2API did not call its upstream")
				}
				for _, r := range reqs {
					// Sub2API uses its account's key; OpenGent's inference key and correlation headers stay in Sub2API
					if strings.Contains(r.Authorization+r.XAPIKey, key) || !strings.Contains(r.Authorization+r.XAPIKey, upstreamKey) ||
						r.RequestID != "" || r.AttemptID != "" {
						t.Fatalf("upstream saw %+v", r)
					}
					t.Logf("Sub2API → upstream %s %s?%s model=%s stream=%v", r.Method, r.Path, r.Query, r.Model, r.Stream)
				}
			})
		}
	}
	// the upstream rejects the request (400): Sub2API's error reaches the connector before the first byte
	upstream.Fail("*", sub2apitest.Failure{Status: http.StatusBadRequest, Type: "invalid_request_error"})
	_, res, err := call(wire.Anthropic, true)
	t.Logf("upstream 400 through Sub2API → %v (wrote %v)", err, res.Wrote)
	if err == nil || res.Wrote || strings.Contains(err.Error(), "SECRET_") {
		t.Fatalf("upstream 400 through Sub2API: %+v %v", res, err)
	}
	// the upstream rate-limits: retryable before the first byte
	upstream.Fail("*", sub2apitest.UpstreamRateLimited("7"))
	_, res, err = call(wire.Anthropic, true)
	t.Logf("upstream 429 through Sub2API → %v (wrote %v)", err, res.Wrote)
	if c := modelgateway.Classify(err); res.Wrote || !c.Retryable() || strings.Contains(err.Error(), "SECRET_") {
		t.Fatalf("upstream 429 through Sub2API: class %s wrote %v %v", c, res.Wrote, err)
	}
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// smokeSetup logs in as the Sub2API admin, tops up the admin's balance and creates an anthropic group, an apikey account on the fake upstream
// and an inference key bound to the group (test preparation only: the connector never uses the admin API).
func smokeSetup(ctx context.Context, t *testing.T, base, upstreamURL, upstreamKey string) string {
	t.Helper()
	return smokeSetupFull(ctx, t, base, upstreamURL, upstreamKey).key
}

// smokeEnv is what the smoke setup created: the inference key, its group, and the admin's session token.
type smokeEnv struct {
	key, group, token string
}

// smokeSetupFull is smokeSetup returning the group and the admin's session token as well.
func smokeSetupFull(ctx context.Context, t *testing.T, base, upstreamURL, upstreamKey string) smokeEnv {
	t.Helper()
	var token string
	api := func(method, p string, in any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(in)
		// the smoke URL comes from the operator's environment (test-only)
		req, _ := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+p, bytes.NewReader(b)) //nolint:gosec
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req) //nolint:gosec
		if err != nil {
			t.Fatalf("%s %s: %v", method, p, err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		var out struct {
			Code int            `json:"code"`
			Data map[string]any `json:"data"`
		}
		if json.Unmarshal(raw, &out) != nil || out.Code != 0 || resp.StatusCode >= 300 {
			t.Fatalf("%s %s: %d %s", method, p, resp.StatusCode, raw)
		}
		return out.Data
	}
	login := api(http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email": os.Getenv("OPENGENT_SUB2API_SMOKE_ADMIN_EMAIL"), "password": os.Getenv("OPENGENT_SUB2API_SMOKE_ADMIN_PASSWORD"),
	})
	token, _ = login["access_token"].(string)
	// the inference key bills the admin's own balance (403 INSUFFICIENT_BALANCE at 0): top it up with test credit
	user, _ := login["user"].(map[string]any)
	api(http.MethodPost, fmt.Sprintf("/api/v1/admin/users/%v/balance", user["id"]), map[string]any{
		"balance": 100, "operation": "add", "notes": "opengent smoke",
	})
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := api(http.MethodPost, "/api/v1/admin/groups", map[string]any{"name": "og-smoke-" + suffix, "platform": "anthropic", "rate_multiplier": 1})
	gid := group["id"]
	api(http.MethodPost, "/api/v1/admin/accounts", map[string]any{
		"name": "og-smoke-" + suffix, "platform": "anthropic", "type": "apikey", "concurrency": 4, "group_ids": []any{gid},
		"credentials": map[string]any{"api_key": upstreamKey, "base_url": upstreamURL, "model_mapping": map[string]string{"smoke-claude": "upstream-claude"}},
	})
	k := api(http.MethodPost, "/api/v1/keys", map[string]any{"name": "og-smoke-" + suffix, "group_id": gid})
	key, _ := k["key"].(string)
	if key == "" {
		t.Fatalf("no key in %v", k)
	}
	return smokeEnv{key: key, group: fmt.Sprint(gid), token: token}
}
