package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegisterArgsUsesStdinToken(t *testing.T) {
	install := `(set -eu; curl -fsSL 'https://opengent.test/install/node.sh' | sudo bash -s -- --url 'https://opengent.test' --mode 'docker' --enroll 'enroll.test:8443' --hub 'hub.test:8444' --server-name 'opengent.test' --ca-fingerprint 'abc123' --token-file "$og_token_file")`
	got, err := registerArgs(install)
	if err != nil {
		t.Fatal(err)
	}
	want := "--enroll enroll.test:8443 --hub hub.test:8444 --server-name opengent.test --ca-fingerprint abc123 --token-stdin"
	if got != want || strings.Contains(got, "og_token_file") {
		t.Fatalf("register args = %q, want %q", got, want)
	}
}

func TestHelmArgsLeaveTheTokenOut(t *testing.T) {
	install := `(set +x; printf '%s' 'ogn_secret' > "$og_tmp/token"; helm upgrade --install opengent-operator "$og_tmp/opengent-operator.tgz" --namespace opengent-system --create-namespace --set-string platform.enrollAddr='host.docker.internal:18443' --set-string platform.hubAddr='host.docker.internal:18444' --set-string platform.serverName='localhost' --set-string platform.caFingerprint='abc123' --set-file registration.token="$og_tmp/token")`
	got, err := helmArgs(install)
	if err != nil {
		t.Fatal(err)
	}
	want := "--set-string platform.enrollAddr=host.docker.internal:18443 --set-string platform.hubAddr=host.docker.internal:18444 --set-string platform.serverName=localhost --set-string platform.caFingerprint=abc123"
	if got != want || strings.Contains(got, "ogn_secret") {
		t.Fatalf("helm args = %q, want %q", got, want)
	}
	if _, err := helmArgs("helm upgrade --install x"); err == nil {
		t.Fatal("a command without platform values must fail")
	}
}

func TestWriteNodeTokenIsOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node-token")
	if err := os.WriteFile(path, []byte("stale"), 0o644); err != nil { //nolint:gosec // 测试旧的不安全权限会被替换
		t.Fatal(err)
	}
	if err := writeNodeToken(path, "ogn_secret"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path) //nolint:gosec // 测试临时文件
	if err != nil || info.Mode().Perm() != 0o600 || string(b) != "ogn_secret" {
		t.Fatalf("token file: mode=%o content=%q err=%v", info.Mode().Perm(), b, err)
	}
}

func TestExpectDoesNotExposeResponseBody(t *testing.T) {
	r := response{status: http.StatusOK, raw: []byte(`{"access_token":"private-access-token"}`)}
	err := expect("connect", r, http.StatusAccepted, "")
	if err == nil || strings.Contains(err.Error(), "private-access-token") {
		t.Fatalf("unexpected diagnostic: %v", err)
	}
}

func TestInvitationTokenRejectsMalformedMessages(t *testing.T) {
	for _, tc := range []struct {
		name    string
		message any
		body    string
		want    string
	}{
		{name: "invalid message", message: nil},
		{name: "missing id", message: map[string]any{}},
		{name: "empty token", message: map[string]any{"ID": "mail-id"}, body: "https://example.test/#token=  "},
		{name: "valid token", message: map[string]any{"ID": "mail-id"}, body: "https://example.test/#token=invite-token\n", want: "invite-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body any = map[string]any{"messages": []any{tc.message}}
				if r.URL.Path == "/api/v1/message/mail-id" {
					body = map[string]any{"Text": tc.body}
				}
				if err := json.NewEncoder(w).Encode(body); err != nil {
					t.Error(err)
				}
			}))
			defer srv.Close()
			got, err := invitationToken(srv.URL, "member@example.test")
			if tc.want == "" {
				if err == nil {
					t.Fatal("malformed message must return an error")
				}
			} else if err != nil || got != tc.want {
				t.Fatalf("token = %q, error = %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestAllowTargetTypeRejectsInvalidInstanceClass(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := json.NewEncoder(w).Encode(map[string]any{"items": []any{nil}}); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	if err := allowTargetType(newClient(srv.URL), as("", ""), "ssh", "standard"); err == nil {
		t.Fatal("invalid instance class must return an error")
	}
}

func TestEnableTenantBuilder(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		wantErr bool
	}{
		{name: "enabled", status: http.StatusOK},
		{name: "deployment does not allow tenant builders", status: http.StatusBadRequest, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var method, path, tenant, auth string
			var body map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method, path = r.Method, r.URL.Path
				tenant, auth = r.Header.Get("X-OpenGent-Tenant"), r.Header.Get("Authorization")
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				w.WriteHeader(tc.status)
				if err := json.NewEncoder(w).Encode(map[string]any{"id": "tgt_1"}); err != nil {
					t.Error(err)
				}
			}))
			defer srv.Close()
			err := enableTenantBuilder(newClient(srv.URL), as("super-token", "e2e-x"), "tgt_1")
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want error %v", err, tc.wantErr)
			}
			if method != http.MethodPatch || path != "/api/v1/targets/tgt_1" || tenant != "e2e-x" || auth != "Bearer super-token" {
				t.Fatalf("request = %s %s tenant=%q auth=%q", method, path, tenant, auth)
			}
			if len(body) != 1 || body["build_enabled"] != true {
				t.Fatalf("body = %v, want only build_enabled=true", body)
			}
		})
	}
}
