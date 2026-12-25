package http

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func TestSandboxRawWriteGuards(t *testing.T) {
	for _, tc := range []struct{ op, field string }{{"createTarget", "sandbox_credential"}, {"checkSandboxDriver", "credential"}} {
		for _, fields := range []string{`"expected_driver":null`, `"if_configuration_revision":null`, `"expected_driver":""`, `"if_configuration_revision":0`, `"expected_driver":"e2b","if_configuration_revision":1`, `"expected_\u0064river":null`, `"EXPECTED_DRIVER":null`, `"api_key":null,"api_\u006bey":null`} {
			body := `{"` + tc.field + `":{` + fields + `}}`
			if err := validateRawWriteJSON(tc.op, []byte(body)); err == nil || err.Code != errs.CodeInvalidArgument {
				t.Errorf("%s accepted conditional or ambiguous input %s", tc.op, fields)
			}
		}
	}
	for _, op := range []string{"updateTarget", "setTargetSandboxCredential"} {
		for _, body := range []string{`{"expected_driver":null,"if_configuration_revision":null}`, `{"expected_driver":"e2b"}`, `{"if_configuration_revision":0}`, `{"expected_driver":"A","if_configuration_revision":1}`, `{"expected_driver":"acme-v2","if_configuration_revision":-1}`, `{"expected_driver":"e2b","expected_\u0064river":"e2b","if_configuration_revision":1}`, `{"expected_driver":"e2b","if_configuration_revision":1.2}`, `{}{}`} {
			if validateRawWriteJSON(op, []byte(body)) == nil {
				t.Errorf("%s accepted an invalid condition: %s", op, body)
			}
		}
	}
	for _, tc := range []struct {
		op, body string
		valid    bool
	}{
		{"createTarget", `{"type":"docker","labels":{"Name":"ok"}}`, true},
		{"createTarget", `{"sandbox_credential":{},"sandbox_\u0063redential":null}`, false},
		{"checkSandboxDriver", `{"credential":{},"sandbox":{"options":{"workspace":"x"}}}`, false},
		{"updateTarget", `{"sandbox":{"extra_options":null}}`, true},
		{"updateTarget", `{"sandbox":{"extra_options":{"pool":""}}}`, true},
		{"updateTarget", `{"sandbox":{"extra_options":{"pool":null}}}`, false},
		{"updateTarget", `{"sandbox":{"extra_options":{"pool":"a","p\u006fol":"b"}}}`, false},
		{"updateTarget", `{"sandbox_settings":{"custom_images":false,"custom_images":true}}`, false},
		{"setTargetSandboxCredential", `{}`, true},
		{"setTargetSandboxCredential", `{"expected_driver":"acme-v2","if_configuration_revision":0}`, true},
		{"updateSandboxDriverSettings", `{"hidden_drivers":[],"registered_drivers":["e2b"],"revision":3,"extension_drivers":[]}`, true},
		{"updateSandboxDriverSettings", `{"hidden_drivers":[],"extension_changes":{"acme-v2":false},"if_revision":0}`, true},
		{"updateSandboxDriverSettings", `{"hidden_drivers":[],"extension_changes":{"acme-v2":false,"acme-\u00762":true},"if_revision":0}`, false},
		{"updateSandboxDriverSettings", `{"hidden_drivers":[],"extension_changes":{"acme-v2":null},"if_revision":0}`, false},
		{"updateSandboxDriverSettings", `{"hidden_drivers":[],"extension_changes":{}}`, false},
		{"updateSandboxDriverSettings", `{"hidden_drivers":[],"if_revision":null}`, false},
		{"updateSandboxDriverSettings", `{"hidden_drivers":[],"hidden_\u0064rivers":[]}`, false},
		{"updateSandboxDriverSettings", `{"hidden_drivers":null}`, false},
		{"updateSandboxDriverSettings", `{}`, false},
	} {
		if err := validateRawWriteJSON(tc.op, []byte(tc.body)); (err == nil) != tc.valid {
			t.Errorf("%s %s: %v", tc.op, tc.body, err)
		}
	}
}

func TestRuntimeConstraintRawWrite(t *testing.T) {
	if err := validateRawWriteJSON("createRuntime", []byte(`{"features":null}`)); err != nil {
		t.Fatalf("legacy manual registration: %v", err)
	}
	for _, tc := range []struct {
		fields string
		valid  bool
	}{
		{`"clis_known":true`, true},
		{`"clis_known":true,"cli_order":["codex"]`, false},
		{`"clis_known":false,"clis":{}`, false},
		{`"clis_known":false,"cli_order":["codex"]`, true},
		{`"variant":"base","cli_order":["codex"]`, false},
		{`"t3_v2_migrations_known":true,"t3_v2_migrations":[]`, true},
		{`"t3_v2_migrations_known":true`, false},
		{`"controlled_access_v2_known":true,"controlled_access_v2":false`, true},
		{`"controlled_access_v2_known":false,"controlled_access_v2":false`, false},
	} {
		raw := []byte(`{"manifest":{"schema":1,"version":"2","t3_version":"1","features":[],` + tc.fields + `}}`)
		if err := validateRawWriteJSON("registerRuntimeFromImage", raw); (err == nil) != tc.valid {
			t.Errorf("fields %s, valid=%t: %v", tc.fields, tc.valid, err)
		}
	}
	for _, manifest := range []string{
		`null`, `{}`, `{"features":null}`, `{"features":[],"variant":null}`,
		`{"features":[],"clis":null}`, `{"features":[],"controlled_access_v2":null}`,
		`{"features":[],"settings_defaults_digest":null}`, `{"features":[],"cli_order":null}`,
		`{"features":[],"t3_v2_migrations":null}`, `{"features":[],"min_client_version":null}`,
		`{"features":[],"runtime_agent_version":null}`, `{"features":[],"clis":{"codex":"1","codex":"2"}}`,
	} {
		if err := validateRawWriteJSON("registerRuntimeFromImage", []byte(`{"manifest":`+manifest+`}`)); err == nil {
			t.Errorf("accepted manifest %s", manifest)
		}
	}
	for _, op := range []string{"createRuntime", "registerRuntimeFromImage"} {
		for _, body := range []string{
			`{}`, `{"agent_constraints":{}}`, `{"agent_constraints":{"codex":"","claude-code":"<rt-2"}}`,
		} {
			if err := validateRawWriteJSON(op, []byte(body)); err != nil {
				t.Errorf("%s rejected %s: %v", op, body, err)
			}
		}
		for _, body := range []string{
			`{"agent_constraints":null}`, `{"agent_constraints":[]}`,
			`{"agent_constraints":{},"agent_\u0063onstraints":{}}`,
			`{"agent_constraints":{},"AGENT_CONSTRAINTS":{}}`,
			`{"agent_constraints":{"codex":"<2","code\u0078":""}}`,
			`{"agent_constraints":{"codex":null}}`, `{"agent_constraints":{"codex":1}}`,
			`{"agent_constraints":{"codex":false}}`, `{"agent_constraints":{"codex":{}}}`,
			`{"agent_constraints":{"codex":[]}}`, `{"agent_constraints":{}} {}`,
		} {
			if err := validateRawWriteJSON(op, []byte(body)); err == nil || err.Code != errs.CodeInvalidArgument {
				t.Errorf("%s accepted or misclassified %s: %v", op, body, err)
			}
		}
	}
}

func TestAgentVersionsRawWrite(t *testing.T) {
	const op = "setInstanceAgentVersions"
	for _, body := range []string{
		`{"agent_versions":{}}`,
		`{"agent_versions":{"claude-code":""},"expected_agent_versions":{}}`,
		`{"expected_agent_versions":{"codex":"","pi":"1.0"},"agent_\u0076ersions":{"codex":"2"}}`,
	} {
		if err := validateRawWriteJSON(op, []byte(body)); err != nil {
			t.Errorf("rejected %s: %v", body, err)
		}
	}
	reject := func(body string) {
		t.Helper()
		if err := validateRawWriteJSON(op, []byte(body)); err == nil || err.Code != errs.CodeInvalidArgument {
			t.Errorf("accepted or misclassified %q: %v", body, err)
		}
	}
	for _, body := range []string{
		``, `null`, `[]`, `{}`, `{"expected_agent_versions":{}}`,
		`{"agent_versions":{}} {}`, `{"agent_versions":{}`,
		`{"agent_versions":{},"agent_\u0076ersions":{}}`,
		`{"agent_versions":{},"expected_agent_versions":{},"expected_agent_versions":null}`,
		`{"agent_versions":{},"EXPECTED_AGENT_VERSIONS":null}`,
		`{"agent_versions":{},"expected_agent_version":{}}`,
		`{"agent_versions":{"codex":"` + "\xff" + `"}}`,
	} {
		reject(body)
	}
	for _, value := range []string{`null`, `[]`, `1`, `false`, `"v"`, `{"codex":"1","code\u0078":"2"}`} {
		reject(`{"agent_versions":` + value + `}`)
		reject(`{"agent_versions":{},"expected_agent_versions":` + value + `}`)
	}
	for _, value := range []string{`null`, `[]`, `{}`, `1`, `false`} {
		reject(`{"agent_versions":{"codex":` + value + `}}`)
		reject(`{"agent_versions":{},"expected_agent_versions":{"codex":` + value + `}}`)
	}
}

func TestSandboxWriteGuardAfterAuthAndTenant(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	h, err := NewHandler(logger, &handler.API{}, Options{Authenticator: stubAuth{id: auth.Identity{UserID: "usr_1", SessionID: "ses_1"}}, Tenants: stubTenants{scope: tenant.Scope{TenantID: "tnt_1", Role: "admin"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path, body string
		auth, tenant       bool
		status             int
	}{
		{"PUT", "/instances/ins_1/agent-versions", `{}`, false, false, 401},
		{"PUT", "/instances/ins_1/agent-versions", `{}`, true, true, 400},
		{"POST", "/targets", `{"sandbox_credential":{"expected_driver":null}}`, false, false, 401},
		{"POST", "/targets", `{"sandbox_credential":{"expected_driver":null}}`, true, true, 400},
		{"POST", "/sandbox-drivers:check", `{"credential":{"if_configuration_revision":null}}`, true, true, 400},
		{"PATCH", "/targets/tgt_1", `{"if_configuration_revision":null}`, true, true, 400},
		{"PUT", "/targets/tgt_1/sandbox-credential", `{"expected_driver":null}`, true, true, 400},
		{"PUT", "/platform/sandbox-driver-settings", `{"hidden_drivers":[],"if_revision":0,"extension_changes":{"acme":true,"acme":false}}`, true, false, 400},
	} {
		req := httptest.NewRequest(tc.method, BaseURL+tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		if tc.auth {
			req.Header.Set("Authorization", "Bearer fixture")
		}
		if tc.tenant {
			req.Header.Set(TenantHeader, "tnt_1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.status || w.Code == http.StatusBadRequest && !strings.Contains(w.Body.String(), "INVALID_ARGUMENT") {
			t.Errorf("%s %s HTTP %d, want %d", tc.method, tc.path, w.Code, tc.status)
		}
	}
}
