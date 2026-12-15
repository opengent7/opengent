package eval

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

func TestEvalCaptureGateErrorReason(t *testing.T) {
	platErr := evalCaptureGateError(false, true)
	var appErr *errs.Error
	if !errors.As(platErr, &appErr) || appErr.Code != errs.CodeInvalidState {
		t.Fatalf("expected CodeInvalidState, got %v", platErr)
	}
	if appErr.Details["reason"] != "eval_capture_platform_disabled" || appErr.Details["field"] != "capture_enabled" {
		t.Fatalf("unexpected details for platform disabled: %+v", appErr.Details)
	}

	tenantErr := evalCaptureGateError(true, false)
	appErr = nil
	if !errors.As(tenantErr, &appErr) || appErr.Code != errs.CodeInvalidState {
		t.Fatalf("expected CodeInvalidState, got %v", tenantErr)
	}
	if appErr.Details["reason"] != "eval_capture_tenant_disabled" || appErr.Details["field"] != "capture_enabled" {
		t.Fatalf("unexpected details for tenant disabled: %+v", appErr.Details)
	}
}

func TestEffectiveEvalBodyCaptureIndependentOfMemberBodyCapture(t *testing.T) {
	platOff := domain.DefaultModelGatewaySettings()
	platOn := platOff
	platOn.AllowBodyCapture = true

	tenOnlyMember := domain.ModelGatewayD129Switches{ModelGatewayBodyCapture: true, EvalBodyCapture: false}
	tenOnlyEval := domain.ModelGatewayD129Switches{ModelGatewayBodyCapture: false, EvalBodyCapture: true}

	if domain.EffectiveEvalBodyCapture(platOff, tenOnlyEval, true) {
		t.Fatal("eval capture must stay off when platform allow_body_capture=false")
	}
	if domain.EffectiveEvalBodyCapture(platOn, tenOnlyMember, true) {
		t.Fatal("model_gateway_body_capture must NOT implicitly enable eval_body_capture")
	}
	if domain.EffectiveEvalBodyCapture(platOn, tenOnlyEval, false) {
		t.Fatal("eval capture must stay off when suite capture_enabled=false")
	}
	if !domain.EffectiveEvalBodyCapture(platOn, tenOnlyEval, true) {
		t.Fatal("eval capture must be true when all 3 gates are enabled even with model_gateway_body_capture=false")
	}
}

func TestScrubEvalPayloadSecretsAndFixtureScanner(t *testing.T) {
	markers := []string{
		"OPENGENT_SYNTH_SECRET_99887766",
		"sk-proj-SYNTHETIC1234567890ABC",
		"ghp_0123456789abcdef0123456789abcdef",
		"AKIAIOSFODNN7EXAMPLE",
		"Bearer very_secret_token_value_12345",
		"ogk_virtualkeysecret123456",
		"og_gw=secretcookievalue",
	}
	joined := "payload " + strings.Join(markers, " | ") + " end"

	findings := ScanSecretsForFixture([]RecordedFixtureTurn{{Index: 0, RequestBody: joined, ResponseBody: "ok"}})
	if len(findings) < len(markers) {
		t.Fatalf("expected at least %d secret findings, got %d (%+v)", len(markers), len(findings), findings)
	}
	for _, f := range findings {
		for _, m := range markers {
			if strings.Contains(f.Rule, m) || strings.Contains(f.Field, m) {
				t.Fatalf("secret finding leaked raw marker %q: %+v", m, f)
			}
		}
	}

	scrubbed := ScrubEvalPayloadSecrets(joined)
	for _, m := range markers {
		if strings.Contains(scrubbed, m) {
			t.Fatalf("ScrubEvalPayloadSecrets left raw secret marker %q in %q", m, scrubbed)
		}
	}
	// Scrubbed text must now scan completely clean.
	if rem := ScanSecretsForFixture([]RecordedFixtureTurn{{Index: 0, RequestBody: scrubbed, ResponseBody: "ok"}}); len(rem) != 0 {
		t.Fatalf("expected scrubbed text to pass secret scan, got %+v", rem)
	}
}

func TestTruncateBytesPreservesValidUTF8(t *testing.T) {
	// 3-byte CJK runes and 4-byte emoji; cutting mid-rune must back off cleanly.
	s := "中文错误🚀测试数据"
	for maxBytes := 1; maxBytes <= len(s)+2; maxBytes++ {
		got, truncated := truncateBytes(s, maxBytes)
		if !utf8.ValidString(got) {
			t.Fatalf("maxBytes=%d produced invalid UTF-8: %q", maxBytes, got)
		}
		if len(got) > maxBytes {
			t.Fatalf("maxBytes=%d exceeded limit: len=%d", maxBytes, len(got))
		}
		if truncated != (len(s) > maxBytes) {
			t.Fatalf("maxBytes=%d truncated=%v, want %v", maxBytes, truncated, len(s) > maxBytes)
		}
	}
}
