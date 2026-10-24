//go:build integration

package cliproxyapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// TestRealCLIProxyAPIManagementSmoke 是 dedicated 级别管理读取对真实 CLIProxyAPI v8.0.36 的冒烟（默认跳过）。容器同
// TestRealCLIProxyAPISmoke，另以环境变量 MANAGEMENT_PASSWORD 开启管理接口（它同时允许远程管理）：
//
//	docker run -d --name og-cpa-smoke -p 18317:8317 -e MANAGEMENT_PASSWORD=<key> \
//	  -v $PWD/internal/modelgateway/connector/cliproxyapi/testdata/smoke-config.yaml:/CLIProxyAPI/config.yaml:ro \
//	  -v $PWD/internal/modelgateway/connector/cliproxyapi/testdata/smoke-auth:/root/.cli-proxy-api \
//	  eceasy/cli-proxy-api:v8.0.36@sha256:bc25ea627f675e4e3714f48d3b1dd22643e45464dcc1c3c7c5688f51bc6b49fb
//	OPENGENT_CLIPROXYAPI_SMOKE_URL=http://127.0.0.1:18317 OPENGENT_CLIPROXYAPI_SMOKE_MANAGEMENT_KEY=<key> \
//	  go test -tags=integration -run RealCLIProxyAPIManagement ./internal/modelgateway/connector/cliproxyapi/
//
// testdata/smoke-auth 是两个假 OAuth 凭据文件（Claude、Codex，令牌是假的、远未过期，不刷新）：凭据列表只列凭据文件，配置中的上游 Key
// 账户不在其中。经推理 Key 调用一次 Messages 后，connector 只用管理密钥读 GET /v8/management/credentials：级别探测、账户（两个凭据
// 文件，标签脱敏，邮箱、文件名、令牌与 id_token 声明不在结果中）、额度水位与请求数；版本取自 X-CPA-VERSION。错误的管理密钥：同一
// connector 连续被拒后在本地暂停，后端从未封禁（新的 connector 用正确的密钥照常读取）。
func TestRealCLIProxyAPIManagementSmoke(t *testing.T) {
	raw, mgmt := os.Getenv("OPENGENT_CLIPROXYAPI_SMOKE_URL"), os.Getenv("OPENGENT_CLIPROXYAPI_SMOKE_MANAGEMENT_KEY")
	if raw == "" || mgmt == "" {
		t.Skip("OPENGENT_CLIPROXYAPI_SMOKE_URL / OPENGENT_CLIPROXYAPI_SMOKE_MANAGEMENT_KEY are not set (real CLIProxyAPI smoke)")
	}
	listen := os.Getenv("OPENGENT_CLIPROXYAPI_SMOKE_UPSTREAM")
	if listen == "" {
		listen = "0.0.0.0:18431"
	}
	const (
		smokeKey    = "sk-cpa-SMOKE-FAKE-INFERENCE"
		upstreamKey = "sk-upstream-SMOKE-FAKE"
	)
	cliproxyapitest.New(t, cliproxyapitest.Options{InferenceKeys: []string{upstreamKey}, Models: []string{"upstream-claude", "upstream-gpt"}, Addr: listen})
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn := cliproxyapi.New(connector.Options{})
	b := body(wire.Anthropic, false)
	meta, _ := meter.ReadRequestMeta(b)
	if res, err := conn.Call(ctx, modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{BaseURL: base, Protocol: wire.Anthropic, Model: "smoke-claude", Credential: modelgateway.Credential{Value: smokeKey}},
		Protocol: wire.Anthropic, Path: path(wire.Anthropic), Body: b, Meta: meta, RequestID: "lrq_MGMT_SMOKE", AttemptID: "lat_MGMT_SMOKE",
	}, httptest.NewRecorder()); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("inference call: %+v %v", res, err)
	}
	target := modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: modelgateway.Credential{Value: mgmt}}
	id, err := conn.ProbeScope(ctx, target)
	if err != nil || !id.Privileged {
		t.Fatalf("probe %+v %v", id, err)
	}
	accts, err := conn.ListAccounts(ctx, target)
	t.Logf("accounts: %+v", accts)
	if err != nil || len(accts.Accounts) != 2 || len(accts.Warnings) != 0 || accts.BackendVersion != cliproxyapi.BackendVersion {
		t.Fatalf("accounts %+v %v", accts, err)
	}
	for _, a := range accts.Accounts {
		if !strings.Contains(a.Label, "***") || (a.Provider != "claude" && a.Provider != "codex") || a.Status == "" || a.ID == "" {
			t.Fatalf("account %+v", a)
		}
	}
	q, err := conn.ReadQuota(ctx, target)
	t.Logf("quota: %+v", q)
	if err != nil || q.Scope != modelgateway.QuotaScopeAccounts || q.Unit != modelgateway.UnitSignals {
		t.Fatalf("quota %+v %v", q, err)
	}
	now := time.Now().UTC()
	u, err := conn.ReadUsage(ctx, target, modelgateway.UsageRange{From: now, To: now})
	t.Logf("usage: %+v", u.Totals)
	if err != nil || len(u.Totals) != 1 || u.Totals[0].Period != modelgateway.UsagePeriodSinceRestart || !u.RequestCountsOnly {
		t.Fatalf("usage %+v %v", u, err)
	}
	out, _ := json.Marshal([]any{accts, q, u})
	for _, s := range []string{upstreamKey, smokeKey, mgmt, "SECRET_", "smoke-owner", "example.com.json", "fake-SMOKE", "acct_SMOKE"} {
		if strings.Contains(string(out), s) {
			t.Fatalf("%q reached the results: %s", s, out)
		}
	}

	// wrong keys: the connector stops before CLIProxyAPI's fifth failure; a fresh connector still reads
	wrongConn := cliproxyapi.New(connector.Options{})
	var paused bool
	for i := range 8 {
		wrong := target
		wrong.Credential.Value = "wrong-management-key-" + string(rune('a'+i%2))
		_, err := wrongConn.ProbeScope(ctx, wrong)
		if modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
			t.Fatalf("wrong key %d: %v", i, err)
		}
		paused = paused || errors.Is(err, connector.ErrAuthFailureLimit)
	}
	if !paused {
		t.Fatal("the connector never paused the address")
	}
	if _, err := cliproxyapi.New(connector.Options{}).ListAccounts(ctx, target); err != nil {
		t.Fatalf("CLIProxyAPI banned the address: %v", err)
	}
}
