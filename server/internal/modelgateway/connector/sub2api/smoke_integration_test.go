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
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/conntest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api/sub2apitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// 真实 Sub2API 0.2.16 冒烟（默认跳过）：需先完成管理员合规确认（否则 /api/v1/admin/* 返 423），设
// OPENGENT_SUB2API_SMOKE_URL / _ADMIN_EMAIL / _ADMIN_PASSWORD，运行 go test -tags=integration -run RealSub2API。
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
		b := conntest.RequestBody(proto, stream)
		meta, _ := meter.ReadRequestMeta(b)
		w := httptest.NewRecorder()
		res, err := conn.Call(ctx, modelgateway.CallRequest{
			Upstream: modelgateway.Upstream{BaseURL: base, Protocol: proto, Model: "smoke-claude", Credential: modelgateway.Credential{Value: key}},
			Protocol: proto, Path: conntest.ProtocolPath(proto), Body: b, Meta: meta, RequestID: "lrq_SMOKE", AttemptID: "lat_SMOKE",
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
					if strings.Contains(r.Authorization+r.XAPIKey, key) || !strings.Contains(r.Authorization+r.XAPIKey, upstreamKey) ||
						r.RequestID != "" || r.AttemptID != "" {
						t.Fatalf("upstream saw %+v", r)
					}
					t.Logf("Sub2API → upstream %s %s?%s model=%s stream=%v", r.Method, r.Path, r.Query, r.Model, r.Stream)
				}
			})
		}
	}
	upstream.Fail("*", sub2apitest.Failure{Status: http.StatusBadRequest, Type: "invalid_request_error"})
	_, res, err := call(wire.Anthropic, true)
	t.Logf("upstream 400 through Sub2API → %v (wrote %v)", err, res.Wrote)
	if err == nil || res.Wrote || strings.Contains(err.Error(), "SECRET_") {
		t.Fatalf("upstream 400 through Sub2API: %+v %v", res, err)
	}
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

func smokeSetup(ctx context.Context, t *testing.T, base, upstreamURL, upstreamKey string) string {
	t.Helper()
	return smokeSetupFull(ctx, t, base, upstreamURL, upstreamKey).key
}

type smokeEnv struct {
	key, group, token string
}

func smokeSetupFull(ctx context.Context, t *testing.T, base, upstreamURL, upstreamKey string) smokeEnv {
	t.Helper()
	var token string
	api := func(method, p string, in any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(in)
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
	// 推理 Key 扣管理员余额（0 余额返 403），须先充值测试额度。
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
