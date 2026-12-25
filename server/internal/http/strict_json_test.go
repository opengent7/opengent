package http

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

func TestValidateStrictJSONObject_ResetCooldown(t *testing.T) {
	reqType := reflect.TypeFor[gen.ResetModelRouteGroupCooldownRequest]()

	validCases := []struct {
		name string
		body string
	}{
		{"empty object", `{}`},
		{"full filter", `{"expected_revision_id":"mrr_1","member_id":"mrm_1","provider_id":"mgw_1","account_id":"mga_1","backend_model":"gpt-5","protocol":"chat","reset_drain":true,"drain_only":false}`},
		{"drain only", `{"drain_only":true}`},
	}
	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			if err := validateStrictNestedJSON[gen.ResetModelRouteGroupCooldownRequest]([]byte(tc.body), reqType, nil); err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.body, err)
			}
		})
	}

	invalidCases := []struct {
		name string
		body string
	}{
		{"top-level null", `null`},
		{"top-level array", `[]`},
		{"top-level string", `"x"`},
		{"explicit null field", `{"member_id":null}`},
		{"explicit null boolean", `{"drain_only":null}`},
		{"unknown typo field", `{"providre_id":"mgw_1"}`},
		{"wrong case field", `{"Provider_ID":"mgw_1"}`},
		{"duplicate field", `{"member_id":"mrm_1","member_id":"mrm_2"}`},
		{"duplicate with null", `{"member_id":"mrm_1","member_id":null}`},
		{"trailing object", `{}{}`},
		{"trailing garbage", `{} true`},
		{"string boolean", `{"drain_only":"false"}`},
		{"number string field", `{"member_id":123}`},
		{"invalid syntax", `{"member_id":"x",}`},
	}
	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			err := validateStrictNestedJSON[gen.ResetModelRouteGroupCooldownRequest]([]byte(tc.body), reqType, nil)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.body)
			}
			if err.Code != errs.CodeInvalidArgument {
				t.Fatalf("error code = %s, want %s (%v)", err.Code, errs.CodeInvalidArgument, err)
			}
		})
	}
}

func TestStrictJSONObjectMiddleware_WhitespaceAndEmptyBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ops := map[string]operation{
		"ResetModelRouteGroupCooldown": {route: "POST /test/reset"},
	}
	var gotErr *errs.Error
	r := gin.New()
	r.Use(strictNestedJSONObject[gen.ResetModelRouteGroupCooldownRequest](ops, "ResetModelRouteGroupCooldown", true, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), func(c *gin.Context, _ *slog.Logger, e *errs.Error) {
		gotErr = e
		c.AbortWithStatus(e.Status())
	}))
	r.POST("/test/reset", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	cases := []struct {
		name     string
		body     string
		wantCode int
	}{
		{"zero byte body", "", http.StatusOK},
		{"empty object", "{}", http.StatusOK},
		{"padded empty object", " {} \n", http.StatusOK},
		{"spaces only", "   ", http.StatusBadRequest},
		{"newline and tab only", "\n\t ", http.StatusBadRequest},
		{"unknown field", `{"providre_id":"mgw_1"}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotErr = nil
			req := httptest.NewRequest(http.MethodPost, "/test/reset", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("body %q status = %d, want %d (err=%v)", tc.body, rec.Code, tc.wantCode, gotErr)
			}
			if tc.wantCode == http.StatusBadRequest && (gotErr == nil || gotErr.Code != errs.CodeInvalidArgument) {
				t.Fatalf("body %q err = %v, want INVALID_ARGUMENT", tc.body, gotErr)
			}
		})
	}
}

func TestValidateStrictNestedJSON_ModelGatewayPolicy(t *testing.T) {
	createReq := map[string][]string{
		"":                           {"name", "actions"},
		"conditions.time_window_utc": {"start_hour", "end_hour"},
	}
	updateReq := map[string][]string{
		"conditions.time_window_utc": {"start_hour", "end_hour"},
	}

	validCreate := `{"name":"Cap Night","enabled":true,"priority":10,"mode":"enforce","conditions":{"model_slugs":["claude-*"],"time_window_utc":{"start_hour":22,"end_hour":6}},"actions":{"cap_max_tokens":4096}}`
	if err := validateStrictNestedJSON[gen.CreateModelGatewayPolicyRequest]([]byte(validCreate), reflect.TypeFor[gen.CreateModelGatewayPolicyRequest](), createReq); err != nil {
		t.Fatalf("valid create rejected: %v", err)
	}
	validEval := `{"caller_kind":"instance","model_slug":"claude-5","evaluated_at":"2026-12-07T23:00:00Z","has_tools":true}`
	if err := validateStrictNestedJSON[gen.EvaluateModelGatewayPoliciesRequest]([]byte(validEval), reflect.TypeFor[gen.EvaluateModelGatewayPoliciesRequest](), nil); err != nil {
		t.Fatalf("valid evaluate rejected: %v", err)
	}

	invalidCreate := []struct {
		name string
		body string
	}{
		{"top-level null", `null`},
		{"missing actions", `{"name":"X"}`},
		{"typo in conditions", `{"name":"X","conditions":{"model_slug":["claude-*"]},"actions":{"deny":true}}`},
		{"typo in actions", `{"name":"X","actions":{"cap_max_tokens":512,"require_pii":true}}`},
		{"wrong case nested key", `{"name":"X","conditions":{"Model_Slugs":["claude-*"]},"actions":{"deny":true}}`},
		{"duplicate nested key", `{"name":"X","actions":{"deny":true,"deny":false}}`},
		{"explicit null nested field", `{"name":"X","conditions":{"model_slugs":null},"actions":{"deny":true}}`},
		{"null element in array", `{"name":"X","conditions":{"model_slugs":[null]},"actions":{"deny":true}}`},
		{"missing time_window_utc end_hour", `{"name":"X","conditions":{"time_window_utc":{"start_hour":22}},"actions":{"deny":true}}`},
		{"missing time_window_utc start_hour", `{"name":"X","conditions":{"time_window_utc":{"end_hour":6}},"actions":{"deny":true}}`},
		{"trailing tokens", `{"name":"X","actions":{"deny":true}}{}`},
	}
	for _, tc := range invalidCreate {
		t.Run("create/"+tc.name, func(t *testing.T) {
			err := validateStrictNestedJSON[gen.CreateModelGatewayPolicyRequest]([]byte(tc.body), reflect.TypeFor[gen.CreateModelGatewayPolicyRequest](), createReq)
			if err == nil || err.Code != errs.CodeInvalidArgument {
				t.Fatalf("expected INVALID_ARGUMENT for %s, got %v", tc.body, err)
			}
		})
	}

	invalidUpdate := []string{
		`null`,
		`{"conditions":null}`,
		`{"actions":null}`,
		`{"description":null}`,
		`{"conditions":{"time_window_utc":{"start_hour":22}}}`,
	}
	for _, body := range invalidUpdate {
		if err := validateStrictNestedJSON[gen.UpdateModelGatewayPolicyRequest]([]byte(body), reflect.TypeFor[gen.UpdateModelGatewayPolicyRequest](), updateReq); err == nil || err.Code != errs.CodeInvalidArgument {
			t.Fatalf("expected INVALID_ARGUMENT for update %s, got %v", body, err)
		}
	}
	if err := validateStrictNestedJSON[gen.EvaluateModelGatewayPoliciesRequest]([]byte(`{"model":"claude-5"}`), reflect.TypeFor[gen.EvaluateModelGatewayPoliciesRequest](), nil); err == nil || err.Code != errs.CodeInvalidArgument {
		t.Fatalf("expected INVALID_ARGUMENT for unknown evaluate field, got %v", err)
	}
}
