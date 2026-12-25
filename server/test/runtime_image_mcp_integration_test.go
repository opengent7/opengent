//go:build integration

package test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

func TestRealRuntimeMCPEndpoint(t *testing.T) {
	f := startRealRuntimeContainer(t, "set OPENGENT_TEST_RUNTIME_IMAGE to run the real Runtime MCP endpoint test")
	spec, name := f.spec, f.name
	api, t3 := f.client(7444, 30*time.Second), f.client(7443, 30*time.Second)

	signer, err := auth.NewAssertionSigner(bytes.Repeat([]byte{7}, 32), "https://opengent.test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	env, _ := json.Marshal(map[string]any{"env": map[string]string{
		"T3CODE_OPENGENT_TRUSTED_ISSUER": signer.Issuer(), "T3CODE_OPENGENT_TRUSTED_AUDIENCE": spec.InstanceID,
		"T3CODE_OPENGENT_TRUSTED_PUBLIC_KEY": signer.PublicKeyPEM(), "T3CODE_MCP_ENDPOINT": "1",
	}, "files": []any{}})
	f.putConfig(t, api, env)
	eventually(t, "real T3 runtime ready", func() bool {
		var st runtimeagent.StatusResponse
		r, err := api.Get("https://instance/v1/status")
		if err != nil {
			return false
		}
		defer func() { _ = r.Body.Close() }()
		_ = json.NewDecoder(r.Body).Decode(&st)
		return st.Ready
	})

	exchange := func(assertion string) (int, map[string]any) {
		body, _ := json.Marshal(map[string]string{"assertion": assertion})
		r, err := t3.Post("https://instance/api/opengent/mcp-client-session", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Body.Close() }()
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		return r.StatusCode, out
	}
	connect, err := signer.SignConnect(spec.InstanceID, "opengent:usr_test", []string{"orchestration:read"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := exchange(connect.Token); code != http.StatusUnauthorized {
		t.Fatalf("a connect assertion must not be exchanged for an MCP session: %d", code)
	}
	a, err := signer.SignMCP(spec.InstanceID, "opengent:usr_test", "read-only", "OpenGent e2e")
	if err != nil {
		t.Fatal(err)
	}
	code, out := exchange(a.Token)
	token, _ := out["token"].(string)
	if code != http.StatusOK || token == "" || out["expires_at"] == nil {
		t.Fatalf("exchange the MCP assertion: HTTP %d, token present=%t, expiry present=%t", code, token != "", out["expires_at"] != nil)
	}
	if code, _ := exchange(a.Token); code != http.StatusUnauthorized {
		t.Fatalf("an MCP assertion must be exchanged only once: %d", code)
	}

	session := ""
	call := func(id int, method string, params any) (int, string) {
		msg := map[string]any{"jsonrpc": "2.0", "method": method}
		if id > 0 {
			msg["id"] = id
		}
		if params != nil {
			msg["params"] = params
		}
		body, _ := json.Marshal(msg)
		req, _ := http.NewRequest(http.MethodPost, "https://instance/mcp", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("MCP-Protocol-Version", "2025-06-18")
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
		}
		r, err := t3.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Body.Close() }()
		if s := r.Header.Get("Mcp-Session-Id"); s != "" {
			session = s
		}
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		return r.StatusCode, sseData(raw)
	}
	code, body := call(1, "initialize", map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "opengent-e2e", "version": "1"},
	})
	if code != http.StatusOK || !strings.Contains(body, `"serverInfo"`) {
		t.Fatalf("MCP initialize: HTTP %d, %d bytes", code, len(body))
	}
	if code, body := call(0, "notifications/initialized", nil); code >= 300 {
		t.Fatalf("MCP initialized notification: HTTP %d, %d bytes", code, len(body))
	}
	code, body = call(2, "tools/list", map[string]any{})
	var list struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(body), &list); code != http.StatusOK || err != nil || len(list.Result.Tools) == 0 {
		t.Fatalf("MCP tools/list: HTTP %d, %d bytes, decode error=%v", code, len(body), err)
	}
	t.Logf("tools/list returned %d tools (first: %s)", len(list.Result.Tools), list.Result.Tools[0].Name)

	token = "invalid"
	if code, body := call(3, "tools/list", map[string]any{}); code != http.StatusUnauthorized {
		t.Fatalf("/mcp without a valid MCP session: HTTP %d, %d bytes", code, len(body))
	}
	logs, err := dockerLogs(name)
	if err != nil {
		t.Fatalf("read container logs: %v", err)
	}
	if bytes.Contains(logs, []byte(a.Token)) || bytes.Contains(logs, []byte(out["token"].(string))) {
		t.Fatal("assertions and MCP session tokens must not appear in container logs")
	}
}

func sseData(raw []byte) string {
	if !bytes.Contains(raw, []byte("data:")) {
		return string(raw)
	}
	last := ""
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "data:"); ok {
			last = strings.TrimSpace(v)
		}
	}
	return last
}
