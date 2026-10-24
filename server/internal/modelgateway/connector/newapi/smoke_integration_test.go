//go:build integration

package newapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// TestRealNewAPISmoke 是对真实 New API 进程的冒烟（默认跳过）：测试经 New API 的控制台接口（root 账号）建两个渠道（Anthropic、
// OpenAI，上游是本测试进程里的假服务 newapitest，只有假 Key）与一个推理令牌，再由 connector 经 New API v1.0.0-rc.44 的推理 API
// 调用三种协议。启动方式（全新的数据目录，按 plan §2.4 的部署前提：DEBUG 与 ERROR_LOG_ENABLED 默认关闭，`--log-dir=` 不写文件）：
//
//	docker run -d --name og-napi-smoke -p 13000:3000 -v /tmp/og-napi-data:/data \
//	  calciumion/new-api:v1.0.0-rc.44@sha256:67bf271602177ff31bbb4b34f20d5f33003d3108514bd23412cff66498c05a84 --log-dir=
//	OPENGENT_NEWAPI_SMOKE_URL=http://127.0.0.1:13000 OPENGENT_NEWAPI_SMOKE_CONTAINER=og-napi-smoke \
//	  go test -tags=integration -run RealNewAPI -v ./internal/modelgateway/connector/newapi/
//
// 容器经 host.docker.internal:18432 访问假上游（OPENGENT_NEWAPI_SMOKE_UPSTREAM 改监听地址，OPENGENT_NEWAPI_SMOKE_UPSTREAM_URL
// 改容器看到的地址）。设置了 OPENGENT_NEWAPI_SMOKE_CONTAINER 时，最后读取容器日志与 New API 的日志表，报告其中出现的正文标记
// （§2.4 的正文日志检查；结论写在 plan §2.4）。
func TestRealNewAPISmoke(t *testing.T) {
	raw := os.Getenv("OPENGENT_NEWAPI_SMOKE_URL")
	if raw == "" {
		t.Skip("OPENGENT_NEWAPI_SMOKE_URL is not set (real New API smoke)")
	}
	listen := envOr("OPENGENT_NEWAPI_SMOKE_UPSTREAM", "0.0.0.0:18432")
	upstreamURL := envOr("OPENGENT_NEWAPI_SMOKE_UPSTREAM_URL", "http://host.docker.internal:18432")
	const upstreamKey = "sk-upstreamSMOKEFAKE" // no "-": the fake upstream is a New API too
	upstream := newapitest.New(t, newapitest.Options{Tokens: []string{upstreamKey}, Models: []string{"upstream-claude", "upstream-gpt"}, Addr: listen})
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	admin := newAPIAdmin(ctx, t, raw)
	suffix := fmt.Sprint(time.Now().Unix())
	admin.do(ctx, t, http.MethodPost, "/api/channel/", map[string]any{"mode": "single", "channel": map[string]any{
		"type": 14, "name": "og-smoke-claude-" + suffix, "key": upstreamKey, "base_url": upstreamURL, "models": "upstream-claude", "group": "default",
	}})
	admin.do(ctx, t, http.MethodPost, "/api/channel/", map[string]any{"mode": "single", "channel": map[string]any{
		"type": 1, "name": "og-smoke-gpt-" + suffix, "key": upstreamKey, "base_url": upstreamURL, "models": "upstream-gpt", "group": "default",
	}})
	tokenName := "og-smoke-" + suffix
	admin.do(ctx, t, http.MethodPost, "/api/token/", map[string]any{"name": tokenName, "unlimited_quota": true, "expired_time": -1})
	var list struct {
		Data struct {
			Items []struct {
				ID   int    `json:"id"`
				Name string `json:"name"`
			} `json:"items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(admin.do(ctx, t, http.MethodGet, "/api/token/?p=1&page_size=100", nil), &list)
	id := 0
	for _, it := range list.Data.Items {
		if it.Name == tokenName {
			id = it.ID
		}
	}
	var revealed struct {
		Data struct {
			Key string `json:"key"`
		} `json:"data"`
	}
	_ = json.Unmarshal(admin.do(ctx, t, http.MethodPost, fmt.Sprintf("/api/token/%d/key", id), nil), &revealed)
	if revealed.Data.Key == "" {
		t.Fatalf("token %q not found", tokenName)
	}
	smokeKey := "sk-" + revealed.Data.Key

	conn := newapi.New(connector.Options{})
	if err := conn.ValidateConnection(ctx, modelgateway.Upstream{BaseURL: base, Credential: modelgateway.Credential{Value: smokeKey}}); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if err := conn.ValidateConnection(ctx, modelgateway.Upstream{BaseURL: base, Credential: modelgateway.Credential{Value: "sk-NAPIWRONG"}}); modelgateway.Classify(err) != modelgateway.ErrorAuth {
		t.Fatalf("wrong key: %v", err)
	}
	call := func(proto wire.Protocol, model string, stream bool) (*httptest.ResponseRecorder, modelgateway.CallResult, error) {
		b := body(proto, stream)
		meta, _ := meter.ReadRequestMeta(b)
		w := httptest.NewRecorder()
		res, err := conn.Call(ctx, modelgateway.CallRequest{
			Upstream: modelgateway.Upstream{BaseURL: base, Protocol: proto, Model: model, Credential: modelgateway.Credential{Value: smokeKey}},
			Protocol: proto, Path: path(proto), Body: b, Meta: meta, RequestID: "lrq_SMOKE", AttemptID: "lat_SMOKE",
		}, w)
		return w, res, err
	}
	cases := []struct {
		proto wire.Protocol
		model string
	}{
		{wire.Anthropic, "upstream-claude"}, {wire.Chat, "upstream-gpt"}, {wire.Responses, "upstream-gpt"},
	}
	for _, tc := range cases {
		for _, stream := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s stream=%v", tc.proto, stream), func(t *testing.T) {
				upstream.Reset()
				w, res, err := call(tc.proto, tc.model, stream)
				if err != nil || res.StatusCode != http.StatusOK || !strings.Contains(w.Body.String(), "SECRET_ANSWER_TEXT") {
					t.Fatalf("call: %+v %v\n%s", res, err, w.Body.String())
				}
				t.Logf("usage %+v complete=%v", res.Usage, res.Complete)
				reqs := upstream.Requests()
				if len(reqs) == 0 {
					t.Fatal("New API did not call its channel upstream")
				}
				for _, r := range reqs {
					// New API uses the channel's key; OpenGent's token stays between OpenGent and New API
					if strings.Contains(r.Authorization+r.XAPIKey, revealed.Data.Key) || !strings.Contains(r.Authorization+r.XAPIKey, upstreamKey) ||
						r.RequestID != "" || r.AttemptID != "" {
						t.Fatalf("upstream saw %+v", r)
					}
					t.Logf("New API → upstream %s %s model=%s stream=%v", r.Method, r.Path, r.Model, r.Stream)
				}
			})
		}
	}

	// unknown model: no available channel (503) → upstream_http, retryable
	_, res, err := call(wire.Anthropic, "not-a-channel-model", true)
	if c := modelgateway.Classify(err); res.Wrote || c != modelgateway.ErrorUpstreamHTTP || res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("unknown model: %s %+v %v", c, res, err)
	}
	// the channel upstream rate-limits: passed through as 429 → rate_limited, retryable
	upstream.Fail("*", newapitest.UpstreamRateLimited("7"))
	for _, tc := range cases {
		_, res, err = call(tc.proto, tc.model, true)
		if c := modelgateway.Classify(err); res.Wrote || !c.Retryable() || strings.Contains(err.Error(), "SECRET_") {
			t.Fatalf("%s upstream 429 through New API: class %s wrote %v %v", tc.proto, c, res.Wrote, err)
		}
		var me *modelgateway.Error
		_ = errors.As(err, &me)
		t.Logf("%s upstream 429 (Retry-After 7) through New API → %v, Retry-After seen %s", tc.proto, err, me.RetryAfter)
	}
	// error-path probes for §2.4: a non-JSON upstream error body, and an upstream stream cut after the first event
	upstream.Fail("*", newapitest.Failure{Status: http.StatusBadRequest, Body: "SECRET_UPSTREAM_BODY_PROBE plain text"})
	for _, tc := range cases {
		_, res, err = call(tc.proto, tc.model, false)
		t.Logf("%s upstream 400 non-JSON → %+v %v", tc.proto, res, err)
	}
	upstream.Fail("*", newapitest.Failure{DropAfterFirstEvent: true})
	for _, tc := range cases {
		w, res, err := call(tc.proto, tc.model, true)
		t.Logf("%s upstream cut after the first event → complete=%v failed=%v err=%v; client saw %d bytes, ends %q",
			tc.proto, res.Complete, res.StreamFailed, err, w.Body.Len(), tail(w.Body.String(), 80))
	}
	upstream.Recover()

	// §2.4: where did content markers end up?
	logs := admin.do(ctx, t, http.MethodGet, "/api/log/?p=1&page_size=100", nil)
	t.Logf("New API log table: SECRET_ markers %v, OpenGent request IDs %v", markers(string(logs)), strings.Contains(string(logs), "lrq_SMOKE"))
	if name := os.Getenv("OPENGENT_NEWAPI_SMOKE_CONTAINER"); name != "" {
		out, err := exec.CommandContext(ctx, "docker", "logs", name).CombinedOutput()
		if err != nil {
			t.Fatalf("docker logs: %v", err)
		}
		t.Logf("container stdout/stderr: SECRET_ markers %v, OpenGent request IDs %v", markers(string(out)), strings.Contains(string(out), "lrq_SMOKE"))
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "SECRET_") {
				t.Logf("  %s", tail(line, 300))
			}
		}
		if strings.Contains(string(out), revealed.Data.Key) || strings.Contains(string(out), upstreamKey) {
			t.Error("a key reached the New API logs")
		}
		files, _ := exec.CommandContext(ctx, "docker", "exec", name, "sh", "-c", "ls -la /data /data/logs 2>&1").CombinedOutput()
		t.Logf("data directory:\n%s", files)
	}
}

type newAPIConsole struct {
	base, token string
	userID      int
}

// newAPIAdmin initializes a fresh New API (root user, self-use mode so that unpriced models are usable) or logs in.
func newAPIAdmin(ctx context.Context, t *testing.T, base string) *newAPIConsole {
	t.Helper()
	user := envOr("OPENGENT_NEWAPI_SMOKE_ADMIN", "ogsmokeroot")
	pass := newAPIAdminPassword()
	c := &newAPIConsole{base: base}
	var setup struct {
		Data struct {
			Status bool `json:"status"`
		} `json:"data"`
	}
	_ = json.Unmarshal(c.do(ctx, t, http.MethodGet, "/api/setup", nil), &setup)
	if !setup.Data.Status {
		c.do(ctx, t, http.MethodPost, "/api/setup", map[string]any{
			"username": user, "password": pass, "confirmPassword": pass, "SelfUseModeEnabled": true, "DemoSiteEnabled": false,
		})
	}
	return newAPILogin(ctx, t, base, user, pass)
}

// newAPIAdminPassword is the smoke root password.
func newAPIAdminPassword() string { return envOr("OPENGENT_NEWAPI_SMOKE_PASSWORD", "OgSmokeFake123!") }

// newAPILogin signs in to the console (a dashboard session).
func newAPILogin(ctx context.Context, t *testing.T, base, user, pass string) *newAPIConsole {
	t.Helper()
	c := &newAPIConsole{base: base}
	var login struct {
		Data struct {
			AccessToken string `json:"access_token"`
			User        struct {
				ID int `json:"id"`
			} `json:"user"`
		} `json:"data"`
	}
	_ = json.Unmarshal(c.do(ctx, t, http.MethodPost, "/api/user/login", map[string]any{"username": user, "password": pass}), &login)
	if login.Data.AccessToken == "" {
		t.Fatal("New API login failed")
	}
	c.token, c.userID = login.Data.AccessToken, login.Data.User.ID
	return c
}

// createPAT creates a personal access token (nap_…) the way the console does: a password security proof for
// access_token.generate bound to the scopes, then POST /api/user/access_tokens with X-Security-Proof.
func (c *newAPIConsole) createPAT(ctx context.Context, t *testing.T, pass, name string, scopes []string) string {
	t.Helper()
	var proof struct {
		Data struct {
			ProofToken string `json:"proof_token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(c.do(ctx, t, http.MethodPost, "/api/verify", map[string]any{
		"method": "password", "scope": "access_token.generate", "password": pass,
		"context": map[string]any{"scopes": scopes, "expires_at": 0},
	}), &proof)
	if proof.Data.ProofToken == "" {
		t.Fatal("no security proof")
	}
	var created struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(c.doH(ctx, t, http.MethodPost, "/api/user/access_tokens", map[string]any{"name": name, "scopes": scopes, "expires_at": 0},
		http.Header{"X-Security-Proof": {proof.Data.ProofToken}}), &created)
	if !strings.HasPrefix(created.Data.Token, "nap_") {
		t.Fatal("no personal access token")
	}
	return created.Data.Token
}

func (c *newAPIConsole) do(ctx context.Context, t *testing.T, method, p string, in any) []byte {
	t.Helper()
	return c.doH(ctx, t, method, p, in, nil)
}

// doH is do with extra request headers (X-Security-Proof).
func (c *newAPIConsole) doH(ctx context.Context, t *testing.T, method, p string, in any, h http.Header) []byte {
	t.Helper()
	var rd io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, c.base+p, rd)
	for k, v := range h {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("New-Api-User", fmt.Sprint(c.userID))
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, p, err)
	}
	defer func() { _ = res.Body.Close() }()
	out, _ := io.ReadAll(res.Body)
	var ok struct {
		Success bool `json:"success"`
	}
	if res.StatusCode != http.StatusOK || json.Unmarshal(out, &ok) != nil || !ok.Success {
		t.Fatalf("%s %s: %d %s", method, p, res.StatusCode, out)
	}
	return out
}

var marker = regexp.MustCompile(`SECRET_[A-Z_]+`)

func markers(s string) map[string]int {
	out := map[string]int{}
	for _, m := range marker.FindAllString(s, -1) {
		out[m]++
	}
	return out
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
