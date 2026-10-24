//go:build integration

package cliproxyapi_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
)

// TestRealCLIProxyAPIRotationSmoke 是托管轮换推理 Key（tokens.issue，PR E.7）对真实 CLIProxyAPI v8.0.36 的冒烟（默认跳过）。容器同
// TestRealCLIProxyAPIManagementSmoke，但配置文件必须可写（轮换经 PUT /v8/management/config/access/api-keys 改写它）：把
// testdata/smoke-config.yaml 复制到临时目录再挂载（不加 :ro）。
//
// 依次核对：CurrentToken 在 access.api-keys 中找到推理 Key（X-CPA-VERSION 为锁定版本，版本门放行）；真实后端对过期的 If-Match 回 412
// 且不写入；IssueToken 追加新 Key（其余 Key 原样保留），新 Key 在异步重新加载后可用于推理（GET /v1/models）；RevokeToken 只删旧 Key，
// 旧 Key 随后被推理接口拒绝（401）；再删一次不写入。冒烟之后容器中的配置只剩新 Key，重跑前重建容器（或恢复配置副本）。
func TestRealCLIProxyAPIRotationSmoke(t *testing.T) {
	raw, mgmt := os.Getenv("OPENGENT_CLIPROXYAPI_SMOKE_URL"), os.Getenv("OPENGENT_CLIPROXYAPI_SMOKE_MANAGEMENT_KEY")
	if raw == "" || mgmt == "" || os.Getenv("OPENGENT_CLIPROXYAPI_SMOKE_ROTATE") == "" {
		t.Skip("OPENGENT_CLIPROXYAPI_SMOKE_URL / _MANAGEMENT_KEY / _ROTATE are not set (real CLIProxyAPI rotation smoke; writes the config)")
	}
	const oldKey = "sk-cpa-SMOKE-FAKE-INFERENCE"
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn := cliproxyapi.New(connector.Options{})
	target := modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: modelgateway.Credential{Value: mgmt}, KeySalt: "mgw_smoke"}
	keys := func() ([]string, string) {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, raw+cliproxyapi.APIKeysPath, nil)
		req.Header.Set("Authorization", "Bearer "+mgmt)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		b, _ := io.ReadAll(res.Body)
		var out []string
		for _, s := range strings.Split(strings.Trim(strings.TrimSpace(string(b)), "[]"), ",") {
			if s = strings.Trim(strings.TrimSpace(s), `"`); s != "" {
				out = append(out, s)
			}
		}
		return out, res.Header.Get("ETag")
	}
	works := func(key string) bool {
		return conn.ValidateConnection(ctx, modelgateway.Upstream{BaseURL: base, Credential: modelgateway.Credential{Value: key}}) == nil
	}
	waitFor := func(what string, cond func() bool) time.Duration {
		t.Helper()
		start := time.Now()
		for !cond() {
			if time.Since(start) > 20*time.Second {
				t.Fatalf("%s: not within 20 s", what)
			}
			time.Sleep(100 * time.Millisecond)
		}
		return time.Since(start)
	}

	cur, err := conn.CurrentToken(ctx, target, modelgateway.Credential{Value: oldKey})
	if err != nil || cur.KeyHash != modelgateway.ManagedKeyHash("mgw_smoke", oldKey) {
		t.Fatalf("current key: %+v %v", cur, err)
	}
	before, etag := keys()
	if !slices.Contains(before, oldKey) || !strings.HasPrefix(etag, `"`) {
		t.Fatalf("api-keys %d etag %q", len(before), etag)
	}
	// a stale If-Match is refused (412) without a write
	req, _ := http.NewRequestWithContext(ctx, http.MethodPut, raw+cliproxyapi.APIKeysPath, strings.NewReader(`["sk-should-not-be-written"]`))
	req.Header.Set("Authorization", "Bearer "+mgmt)
	req.Header.Set("If-Match", `"stale"`)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if after, _ := keys(); res.StatusCode != http.StatusPreconditionFailed || !slices.Equal(after, before) {
		t.Fatalf("stale If-Match: status %d, keys changed %v", res.StatusCode, !slices.Equal(after, before))
	}

	var recorded modelgateway.BackendTokenRef
	ref, cred, err := conn.IssueToken(ctx, target, "opengent-mgw_smoke-2", cur, func(r modelgateway.BackendTokenRef) error { recorded = r; return nil })
	if err != nil || recorded.KeyHash != ref.KeyHash || !strings.HasPrefix(cred.Value, "sk-og-") {
		t.Fatalf("issue: %v", err)
	}
	after, _ := keys()
	if !slices.Equal(after, append(slices.Clone(before), cred.Value)) {
		t.Fatalf("keys after issue: %d", len(after))
	}
	t.Logf("new key usable after %s (asynchronous configuration reload)", waitFor("new key valid", func() bool { return works(cred.Value) }))
	if err := conn.RevokeToken(ctx, target, cur); err != nil {
		t.Fatal(err)
	}
	t.Logf("old key rejected after %s", waitFor("old key rejected", func() bool { return !works(oldKey) }))
	if after, _ := keys(); slices.Contains(after, oldKey) || !slices.Contains(after, cred.Value) {
		t.Fatalf("keys after revoke: %d", len(after))
	}
	_, etag2 := keys()
	if err := conn.RevokeToken(ctx, target, cur); err != nil {
		t.Fatal(err)
	}
	if _, etag3 := keys(); etag3 != etag2 {
		t.Fatal("a second revoke wrote the configuration")
	}
}
