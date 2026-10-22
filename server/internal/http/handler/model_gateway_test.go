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
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// testOnlyGateway implements only TestProvider (the embedded interface panics on anything else).
type testOnlyGateway struct {
	ModelGatewayService
	id  string
	res gateway.ConnectionTestResult
	err error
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
