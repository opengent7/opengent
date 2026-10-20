//go:build integration

// 真实 Runtime 镜像上的 MCP 端点（M6 M，D-073）：启动配置带受信签发方与 T3CODE_MCP_ENDPOINT 时，T3 注册 /mcp 与断言
// 兑换端点；平台签发的 MCP 连接断言换成 mcp-client 会话后，MCP 客户端完成 initialize 与 tools/list；同一断言不能兑换两次，
// 连接断言不能当作 MCP 断言。与 TestRealRuntimeImage 一样需要 OPENGENT_TEST_RUNTIME_IMAGE。
package test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	dockerclient "github.com/moby/moby/client"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

func TestRealRuntimeMCPEndpoint(t *testing.T) {
	image := os.Getenv("OPENGENT_TEST_RUNTIME_IMAGE")
	if image == "" {
		t.Skip("set OPENGENT_TEST_RUNTIME_IMAGE to run the real Runtime MCP endpoint test")
	}
	ctx := context.Background()
	prov, err := docker.New(docker.Options{ReadOnlyRootfs: true, StopGrace: 20 * time.Second, SubnetPool: testSubnetPool})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prov.Close() }()
	ca, _, _, err := pki.GenerateCA("Test Platform CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Certificate().Raw})
	spec := docker.Spec{
		InstanceID: ids.New(ids.Instance), TenantID: ids.New(ids.Tenant), Image: image,
		CPUMillis: 2000, MemoryBytes: 2 << 30, Env: map[string]string{"OPENGENT_PLATFORM_CA": string(caPEM)},
	}
	cli, err := dockerclient.New(dockerclient.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	name := "og-" + spec.InstanceID
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := dockerLogs(name)
			t.Logf("container logs:\n%s", out)
		}
		_ = prov.Delete(ctx, spec.InstanceID, false)
		_, _ = cli.NetworkRemove(ctx, "og-"+spec.TenantID, dockerclient.NetworkRemoveOptions{})
	})
	if err := prov.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	platform, err := ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	dialTLS := func(ctx context.Context, port uint32) (*tls.Conn, error) {
		dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		raw, err := prov.Dial(dctx, spec.InstanceID, port)
		if err != nil {
			return nil, err
		}
		c := tls.Client(raw, &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, Certificates: []tls.Certificate{platform}}) //nolint:gosec // D-020
		return c, c.HandshakeContext(ctx)
	}
	client := func(port uint32) *http.Client {
		return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
			DisableKeepAlives: true,
			DialTLSContext:    func(ctx context.Context, _, _ string) (net.Conn, error) { return dialTLS(ctx, port) },
		}}
	}
	api, t3 := client(7444), client(7443)
	eventually(t, "runtime agent answering", func() bool { return statusOK(api) })

	// 控制面在启动配置中下发的环境变量（service.TrustedIssuer.Env 与 MCPEndpointService.Env）。
	signer, err := auth.NewAssertionSigner(bytes.Repeat([]byte{7}, 32), "https://opengent.test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	env, _ := json.Marshal(map[string]any{"env": map[string]string{
		"T3CODE_OPENGENT_TRUSTED_ISSUER": signer.Issuer(), "T3CODE_OPENGENT_TRUSTED_AUDIENCE": spec.InstanceID,
		"T3CODE_OPENGENT_TRUSTED_PUBLIC_KEY": signer.PublicKeyPEM(), "T3CODE_MCP_ENDPOINT": "1",
	}, "files": []any{}})
	req, _ := http.NewRequest(http.MethodPut, "https://instance/v1/config", bytes.NewReader(env))
	resp, err := api.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("put config: %d", resp.StatusCode)
	}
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
	// 连接断言（opengent-connect+jwt）不能兑换 MCP 会话。
	connect, err := signer.SignConnect(spec.InstanceID, "opengent:usr_test", []string{"orchestration:read"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if code, out := exchange(connect.Token); code != http.StatusUnauthorized {
		t.Fatalf("a connect assertion must not be exchanged for an MCP session: %d %v", code, out)
	}
	a, err := signer.SignMCP(spec.InstanceID, "opengent:usr_test", "read-only", "OpenGent e2e")
	if err != nil {
		t.Fatal(err)
	}
	code, out := exchange(a.Token)
	token, _ := out["token"].(string)
	if code != http.StatusOK || token == "" || out["expires_at"] == nil {
		t.Fatalf("exchange the MCP assertion: %d %v", code, out)
	}
	if code, _ := exchange(a.Token); code != http.StatusUnauthorized {
		t.Fatalf("an MCP assertion must be exchanged only once: %d", code)
	}

	// MCP 客户端：initialize → notifications/initialized → tools/list（Streamable HTTP，响应可能是 JSON 或 SSE）。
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
		t.Fatalf("MCP initialize: %d %s", code, body)
	}
	if code, body := call(0, "notifications/initialized", nil); code >= 300 {
		t.Fatalf("MCP initialized notification: %d %s", code, body)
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
		t.Fatalf("MCP tools/list: %d %v %s", code, err, body)
	}
	t.Logf("tools/list returned %d tools (first: %s)", len(list.Result.Tools), list.Result.Tools[0].Name)

	// 没有 mcp-client 会话（或会话无效）时被拒绝。
	token = "invalid"
	if code, body := call(3, "tools/list", map[string]any{}); code != http.StatusUnauthorized {
		t.Fatalf("/mcp without a valid MCP session: %d %s", code, body)
	}
	logs, _ := dockerLogs(name)
	if bytes.Contains(logs, []byte(a.Token)) || bytes.Contains(logs, []byte(out["token"].(string))) {
		t.Fatal("assertions and MCP session tokens must not appear in container logs")
	}
}

// sseData 把 SSE 响应还原为最后一个 data 事件的 JSON；普通 JSON 响应原样返回。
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
