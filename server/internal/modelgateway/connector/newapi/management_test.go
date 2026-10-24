package newapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
)

// assertAllowlisted fails the test on any management request the fake received outside the connector's allowlist.
func assertAllowlisted(t *testing.T, fake *newapitest.Server, conn *connector.Connector) {
	t.Helper()
	allowed := conn.ManagementEndpoints()
	for _, r := range fake.ManagementRequests() {
		if !slices.Contains(allowed, connector.Endpoint{Method: r.Method, Path: r.Path}) {
			t.Errorf("management request outside the allowlist: %s %s", r.Method, r.Path)
		}
	}
}

// TestReadQuota 覆盖 inference 级别的 quota.read：推理令牌以 Bearer 原样读 GET /api/usage/token/，结果只有额度点数、是否无限与
// 过期时间（令牌名称与模型限制丢弃），带来源、读取时间与后端版本；无限额度不给出上限与剩余；被停用的令牌 401 →
// management_forbidden；200 success:false（带渠道后缀的令牌）与非 token_usage 回复为 upstream_http；版本不同带警告。只调用允许列表。
func TestReadQuota(t *testing.T) {
	const token, disabled, suffixed = "sk-napiQUOTA", "sk-napiDISABLED", "sk-napiQUOTA-7" //nolint:gosec // G101: fake test tokens
	var logs bytes.Buffer
	fake := newapitest.New(t, newapitest.Options{
		Tokens: []string{token, disabled}, DisabledTokens: []string{disabled},
		TokenUsage: map[string]newapitest.TokenUsage{"napiQUOTA": {Remain: 4500, Used: 500, ExpiresAt: 1798761600}},
	})
	conn := newapi.New(connector.Options{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	base, _ := url.Parse(fake.URL)
	target := func(key string) modelgateway.ManagementTarget {
		return modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: key}}
	}
	ctx := context.Background()
	q, err := conn.ReadQuota(ctx, target(token))
	if err != nil {
		t.Fatal(err)
	}
	if q.Source != modelgateway.SourceBackendReported || q.Scope != modelgateway.QuotaScopeToken || q.Unit != modelgateway.UnitQuotaPoints ||
		q.Unlimited || q.Limit != "5000" || q.Used != "500" || q.Remaining != "4500" || q.ExpiresAt == nil ||
		!q.ExpiresAt.Equal(time.Unix(1798761600, 0)) || q.BackendVersion != "v1.0.0-rc.44" || len(q.Warnings) != 0 || q.ObservedAt.IsZero() {
		t.Fatalf("quota %+v", q)
	}
	reqs := fake.ManagementRequests()
	if len(reqs) != 1 || reqs[0].Authorization != "Bearer "+token || reqs[0].NewAPIUser != "" {
		t.Fatalf("requests %+v", reqs)
	}
	// an unlimited token reports no limit or remainder
	fake2 := newapitest.New(t, newapitest.Options{Tokens: []string{token}, Version: "v1.0.1"})
	base2, _ := url.Parse(fake2.URL)
	q2, err := conn.ReadQuota(ctx, modelgateway.ManagementTarget{BaseURL: base2, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: token}})
	if err != nil || !q2.Unlimited || q2.Limit != "" || q2.Remaining != "" || q2.Used != "0" || q2.ExpiresAt != nil ||
		len(q2.Warnings) != 1 || q2.Warnings[0] != modelgateway.WarningVersionMismatch || q2.BackendVersion != "v1.0.1" {
		t.Fatalf("unlimited %+v %v", q2, err)
	}
	for key, want := range map[string]modelgateway.ErrorClass{
		disabled: modelgateway.ErrorManagementForbidden, "sk-napiUNKNOWN": modelgateway.ErrorManagementForbidden,
		suffixed: modelgateway.ErrorUpstreamHTTP,
	} {
		if _, err := conn.ReadQuota(ctx, target(key)); modelgateway.Classify(err) != want {
			t.Errorf("%s: %v, want %s", key, err, want)
		}
	}
	for status, want := range map[int]modelgateway.ErrorClass{
		http.StatusTooManyRequests: modelgateway.ErrorRateLimited, http.StatusInternalServerError: modelgateway.ErrorUpstreamHTTP,
		http.StatusNotFound: modelgateway.ErrorUnsupported,
	} {
		fake.FailManagement(newapitest.TokenUsagePath, status)
		if _, err := conn.ReadQuota(ctx, target(token)); modelgateway.Classify(err) != want {
			t.Errorf("status %d: %v, want %s", status, err, want)
		}
	}
	fake.Recover()
	// usage and pricing are self-tier on New API: not implemented, not at the inference tier
	if _, err := conn.ReadUsage(ctx, target(token), modelgateway.UsageRange{}); !errors.Is(err, modelgateway.ErrUnsupported) {
		t.Fatalf("usage: %v", err)
	}
	if _, err := conn.ReadPricing(ctx, target(token)); !errors.Is(err, modelgateway.ErrUnsupported) {
		t.Fatalf("pricing: %v", err)
	}
	// a self / dedicated target for the inference-tier read is refused before any request
	n := len(fake.ManagementRequests())
	if _, err := conn.ReadQuota(ctx, modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: modelgateway.Credential{Value: token}}); !errors.Is(err, modelgateway.ErrUnsupported) {
		t.Fatalf("dedicated target: %v", err)
	}
	if len(fake.ManagementRequests()) != n {
		t.Fatal("a refused target reached the backend")
	}
	assertAllowlisted(t, fake, conn)

	// the result, errors and logs carry none of the backend's sensitive fields nor the token
	raw, _ := json.Marshal(q)
	all := string(raw) + logs.String() + fmt.Sprintf("%v %+v", q, q)
	for _, s := range []string{"SECRET_", token, "napiQUOTA"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked: %s", s, all)
		}
	}
}
