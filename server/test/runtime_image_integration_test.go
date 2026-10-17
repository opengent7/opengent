//go:build integration

// 真实 Runtime 镜像的冒烟测试（M1a 任务 T2）。镜像较大、构建依赖外网，默认跳过；
// 构建后设置环境变量运行：
//
//	make runtime-image RUNTIME_IMAGE=opengent/runtime:dev
//	OPENGENT_TEST_RUNTIME_IMAGE=opengent/runtime:dev go test -tags=integration -run TestRealRuntimeImage ./test/
//
// 验证：按生产加固参数（runc）启动，真实 T3 Runtime 就绪且只监听回环；经 Runtime Agent 的 mTLS 转发端口能访问 T3；
// 经 og-init 签发真实的配对凭据（12 项成员权限）；平台模式不注册 MCP 端点（R11）、拒绝 `t3 update`（R7）、
// 经 Runtime Agent 排空真实 T3（R6）；SIGTERM 后正常退出。gVisor（runsc）下的验证在测试主机上进行。
package test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	dockerclient "github.com/moby/moby/client"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

func TestRealRuntimeImage(t *testing.T) {
	image := os.Getenv("OPENGENT_TEST_RUNTIME_IMAGE")
	if image == "" {
		t.Skip("set OPENGENT_TEST_RUNTIME_IMAGE to run the real Runtime image smoke test")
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
	api := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialTLSContext:    func(ctx context.Context, _, _ string) (net.Conn, error) { return dialTLS(ctx, 7444) },
	}}
	eventually(t, "runtime agent answering", func() bool { return statusOK(api) })

	req, _ := http.NewRequest(http.MethodPut, "https://instance/v1/config", bytes.NewReader([]byte(`{"env":{},"files":[]}`)))
	resp, err := api.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("put config: %d", resp.StatusCode)
	}
	deadline := time.Now().Add(90 * time.Second)
	for {
		var st runtimeagent.StatusResponse
		if r, err := api.Get("https://instance/v1/status"); err == nil {
			_ = json.NewDecoder(r.Body).Decode(&st)
			_ = r.Body.Close()
		}
		if st.Ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("real T3 runtime did not become ready: %+v", st)
		}
		time.Sleep(time.Second)
	}

	// T3 只监听回环：宿主侧直连 3773 失败。
	if c, err := prov.Dial(ctx, spec.InstanceID, 3773); err == nil {
		_ = c.Close()
		t.Fatal("t3 must listen on loopback only")
	}
	// 经转发端口访问 T3 的 HTTP 服务。
	fwd, err := dialTLS(ctx, 7443)
	if err != nil {
		t.Fatal(err)
	}
	_ = fwd.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = fwd.Write([]byte("GET / HTTP/1.1\r\nHost: instance\r\nConnection: close\r\n\r\n"))
	line, err := bufio.NewReader(fwd).ReadString('\n')
	_ = fwd.Close()
	if err != nil || !strings.HasPrefix(line, "HTTP/1.1 ") {
		t.Fatalf("T3 must answer HTTP through the forward port: %q %v", line, err)
	}

	// 真实 T3 签发配对凭据：固定 12 项成员权限。
	resp, err = api.Post("https://instance/v1/pairing", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var pairing map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&pairing)
	_ = resp.Body.Close()
	cred, _ := pairing["credential"].(string)
	scopes, _ := pairing["scopes"].([]any)
	if resp.StatusCode != http.StatusOK || cred == "" || len(scopes) != 12 {
		t.Fatalf("pairing from the real runtime: %d %v", resp.StatusCode, pairing)
	}
	for _, s := range scopes {
		if str, _ := s.(string); strings.HasPrefix(str, "access:") || strings.HasPrefix(str, "relay:") {
			t.Fatalf("member scopes must not include %s", str)
		}
	}
	logs, _ := dockerLogs(name)
	if bytes.Contains(logs, []byte(cred)) {
		t.Fatal("the pairing credential must not appear in container logs")
	}

	// R11：平台模式下 T3 不注册 MCP 端点（og-init 固定设置 T3CODE_OPENGENT_PLATFORM=1，未设 T3CODE_MCP_ENDPOINT）。
	// 端点存在时未带 T3 会话应返回 401；不存在时为 404。
	if line := forwardRequest(t, dialTLS, "POST /mcp HTTP/1.1\r\nHost: instance\r\nContent-Type: application/json\r\n"+
		"Content-Length: 2\r\nConnection: close\r\n\r\n{}"); !strings.HasPrefix(line, "HTTP/1.1 404") {
		t.Fatalf("R11: the MCP endpoint must not be registered in platform mode: %q", line)
	}

	// R12：平台模式下 T3 启动时不签发、不打印配对凭据。直接读取 T3 自身的输出（不经 og-init 的按行过滤）；
	// 镜像中的 t3 来自 npm 上游包时（没有执行 make t3-runtime）不包含该改动，跳过。
	if source, _ := dockerOutput("exec", name, "cat", "/opt/t3/SOURCE"); bytes.HasPrefix(source, []byte("archive")) {
		out, _ := dockerOutput("exec", "-u", "10001", name, "sh", "-c",
			`d=$(mktemp -d); T3CODE_OPENGENT_PLATFORM=1 T3CODE_HOME="$d" timeout 25 t3 serve --host 127.0.0.1 --port 3999 --no-browser 2>&1; true`)
		lower := strings.ToLower(string(out))
		if !strings.Contains(string(out), "OpenGent platform mode") || strings.Contains(lower, "pairing url") || strings.Contains(lower, "token:") {
			t.Fatalf("platform mode must not issue or print pairing credentials at startup:\n%s", out)
		}
		// R7：平台模式下 `t3 update` 被拒绝，不下载、不切换版本。
		out, err := dockerOutput("exec", "-u", "10001", name, "sh", "-c",
			`d=$(mktemp -d); T3CODE_OPENGENT_PLATFORM=1 T3CODE_HOME="$d" timeout 60 t3 update --yes 2>&1`)
		if err == nil || !strings.Contains(string(out), "managed by the OpenGent platform") {
			t.Fatalf("R7: t3 update must be refused in platform mode (err=%v):\n%s", err, out)
		}
	} else {
		t.Logf("t3 installed from npm (%s); skipping the platform-mode startup and update checks", bytes.TrimSpace(source))
	}

	// R6：经 Runtime Agent 排空真实 T3（og-init 签发排空会话，T3 的 /api/opengent/drain）。空闲实例应立即完成。
	resp, err = api.Post("https://instance/v1/drain", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var drained runtimeagent.DrainResult
	_ = json.NewDecoder(resp.Body).Decode(&drained)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !drained.RuntimeRunning || !drained.Settled {
		t.Fatalf("R6: drain the real runtime: %d %+v", resp.StatusCode, drained)
	}

	if err := prov.Stop(ctx, spec.InstanceID, 20*time.Second); err != nil {
		t.Fatal(err)
	}
	insp, err := cli.ContainerInspect(ctx, name, dockerclient.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if code := insp.Container.State.ExitCode; code != 0 {
		t.Fatalf("og-init must exit cleanly on SIGTERM, exit code %d", code)
	}
}

// forwardRequest 经 Runtime Agent 的转发端口发送一个原始 HTTP 请求，返回状态行。
func forwardRequest(t *testing.T, dialTLS func(context.Context, uint32) (*tls.Conn, error), raw string) string {
	t.Helper()
	c, err := dialTLS(context.Background(), 7443)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(c).ReadString('\n')
	return strings.TrimSpace(line)
}

func dockerLogs(name string) ([]byte, error) {
	return exec.Command("docker", "logs", name).CombinedOutput() //nolint:gosec // name is derived from the generated instance ID
}

func dockerOutput(args ...string) ([]byte, error) {
	return exec.Command("docker", args...).CombinedOutput() //nolint:gosec // arguments are fixed verbs plus the generated instance ID
}
