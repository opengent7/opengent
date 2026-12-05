package http

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

func TestValidateStrictJSONObject_ResetCooldown(t *testing.T) {
	allowed := allowedJSONFields[gen.ResetModelRouteGroupCooldownRequest]()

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
			if err := validateStrictJSONObject[gen.ResetModelRouteGroupCooldownRequest]([]byte(tc.body), allowed); err != nil {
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
			err := validateStrictJSONObject[gen.ResetModelRouteGroupCooldownRequest]([]byte(tc.body), allowed)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.body)
			}
			if err.Code != errs.CodeInvalidArgument {
				t.Fatalf("error code = %s, want %s (%v)", err.Code, errs.CodeInvalidArgument, err)
			}
		})
	}
}
