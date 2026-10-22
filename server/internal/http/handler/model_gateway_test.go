package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// testOnlyGateway implements only TestProvider and ListUpstreamModels (the embedded interface panics on
// anything else).
type testOnlyGateway struct {
	ModelGatewayService
	id     string
	res    gateway.ConnectionTestResult
	models gateway.ModelDiscoveryResult
	err    error
}

func (f *testOnlyGateway) ListUpstreamModels(_ context.Context, id string) (gateway.ModelDiscoveryResult, error) {
	f.id = id
	return f.models, f.err
}

func (f *testOnlyGateway) TestProvider(_ context.Context, id string) (gateway.ConnectionTestResult, error) {
	f.id = id
	return f.res, f.err
}

// TestTestModelGatewayProvider 覆盖 `:test` 的响应映射：成功时不带 error_class；失败时带分类，未知分类按 internal；响应只有
// ok、error_class、latency_ms、checked_at；服务层错误原样返回（由 http 层统一映射）。
func TestTestModelGatewayProvider(t *testing.T) {
	at := time.Date(2026, 10, 22, 8, 0, 0, 0, time.FixedZone("CST", 8*3600))
	cases := []struct {
		name  string
		res   gateway.ConnectionTestResult
		class string
	}{
		{"ok", gateway.ConnectionTestResult{OK: true, LatencyMS: 5, CheckedAt: at}, ""},
		{"auth", gateway.ConnectionTestResult{ErrorClass: "auth", LatencyMS: 7, CheckedAt: at}, "auth"},
		{"unknown class", gateway.ConnectionTestResult{ErrorClass: "brand_new", CheckedAt: at}, "internal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &testOnlyGateway{res: tc.res}
			a := &API{ModelGateway: svc}
			resp, err := a.TestModelGatewayProvider(context.Background(), gen.TestModelGatewayProviderRequestObject{Provider: "mgw_1"})
			if err != nil || svc.id != "mgw_1" {
				t.Fatalf("err %v id %s", err, svc.id)
			}
			w := httptest.NewRecorder()
			if err := resp.VisitTestModelGatewayProviderResponse(w); err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			for k := range body {
				if !strings.Contains(" ok error_class latency_ms checked_at ", " "+k+" ") {
					t.Fatalf("unexpected field %q: %s", k, w.Body.String())
				}
			}
			class, _ := body["error_class"].(string)
			if w.Code != 200 || body["ok"] != tc.res.OK || class != tc.class || body["checked_at"] != "2026-10-22T00:00:00Z" {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
		})
	}
	svc := &testOnlyGateway{err: errs.New(errs.CodeUnavailable, "x")}
	_, err := (&API{ModelGateway: svc}).TestModelGatewayProvider(context.Background(), gen.TestModelGatewayProviderRequestObject{Provider: "mgw_1"})
	if e := (*errs.Error)(nil); !errors.As(err, &e) || e.Code != errs.CodeUnavailable {
		t.Fatalf("error %v", err)
	}
}

// TestListModelGatewayProviderUpstreamModels 覆盖 `…/upstream-models` 的响应映射：模型只有 id、display_name、context_tokens（为空的
// 省略）；没有模型时 items 是空数组；失败时带分类，未知分类按 internal；服务层错误原样返回。
func TestListModelGatewayProviderUpstreamModels(t *testing.T) {
	at := time.Date(2026, 10, 22, 8, 0, 0, 0, time.FixedZone("CST", 8*3600))
	n := int64(200000)
	cases := []struct {
		name  string
		res   gateway.ModelDiscoveryResult
		items int
		class string
	}{
		{"listed", gateway.ModelDiscoveryResult{
			Models:    []modelgateway.UpstreamModel{{ID: "claude-sonnet-5", DisplayName: "Claude Sonnet 5", ContextTokens: &n}, {ID: "gpt-5"}},
			Truncated: true, CheckedAt: at,
		}, 2, ""},
		{"auth", gateway.ModelDiscoveryResult{ErrorClass: "auth", CheckedAt: at}, 0, "auth"},
		{"unknown class", gateway.ModelDiscoveryResult{ErrorClass: "brand_new", CheckedAt: at}, 0, "internal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &testOnlyGateway{models: tc.res}
			a := &API{ModelGateway: svc}
			resp, err := a.ListModelGatewayProviderUpstreamModels(context.Background(), gen.ListModelGatewayProviderUpstreamModelsRequestObject{Provider: "mgw_1"})
			if err != nil || svc.id != "mgw_1" {
				t.Fatalf("err %v id %s", err, svc.id)
			}
			w := httptest.NewRecorder()
			if err := resp.VisitListModelGatewayProviderUpstreamModelsResponse(w); err != nil {
				t.Fatal(err)
			}
			var body struct {
				Items      []map[string]any `json:"items"`
				Truncated  bool             `json:"truncated"`
				ErrorClass string           `json:"error_class"`
				CheckedAt  string           `json:"checked_at"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != 200 || body.Items == nil || len(body.Items) != tc.items || body.ErrorClass != tc.class ||
				body.Truncated != tc.res.Truncated || body.CheckedAt != "2026-10-22T00:00:00Z" {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
			for _, item := range body.Items {
				for k := range item {
					if !strings.Contains(" id display_name context_tokens ", " "+k+" ") {
						t.Fatalf("unexpected field %q: %s", k, w.Body.String())
					}
				}
			}
			if tc.items == 2 && (body.Items[1]["display_name"] != nil || body.Items[1]["context_tokens"] != nil ||
				body.Items[0]["context_tokens"] != float64(200000)) {
				t.Fatalf("items %s", w.Body.String())
			}
		})
	}
	svc := &testOnlyGateway{err: errs.New(errs.CodeUnavailable, "x")}
	_, err := (&API{ModelGateway: svc}).ListModelGatewayProviderUpstreamModels(context.Background(), gen.ListModelGatewayProviderUpstreamModelsRequestObject{Provider: "mgw_1"})
	if e := (*errs.Error)(nil); !errors.As(err, &e) || e.Code != errs.CodeUnavailable {
		t.Fatalf("error %v", err)
	}
}
