//go:build integration

// 实例内进程（og-init + Runtime Agent）的容器集成测试（M1a 任务 B4）。用真实的 og-init、runtime-agent 与
// T3 CLI 替身构建最小镜像，按生产的加固参数（cap-drop ALL + SETUID/SETGID、只读根文件系统等）运行，验证：
// 进程身份、T3 只监听回环、入站只经 Runtime Agent 的 mTLS 端口、配置写入家目录、密钥不出现在进程参数与日志中、
// 配对凭据只经 og-init 以 agent 身份签发、agent 用户无法使用 init.sock、实例就绪状态。
package test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dockerclient "github.com/moby/moby/client"
	"github.com/pelletier/go-toml/v2"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

const runtimeTestImage = "opengent-test-runtime:latest"

// buildRuntimeTestImage 交叉编译 og-init、runtime-agent 与 T3 替身，构建最小 Runtime 镜像。
func buildRuntimeTestImage(t *testing.T, cli *dockerclient.Client, goarch string) {
	t.Helper()
	dir := t.TempDir()
	for name, pkg := range map[string]string{
		"og-init": "./cmd/og-init", "runtime-agent": "./cmd/runtime-agent", "t3": "./test/testdata/faket3",
		"og-egress-probe": "./test/testdata/egressprobe",
	} {
		cmd := exec.Command("go", "build", "-o", filepath.Join(dir, name), pkg) //nolint:gosec // name and package come from the fixed map above
		cmd.Dir = ".."
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+goarch, "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
	}
	dockerfile := `FROM busybox:1.36
RUN addgroup -g 10001 agent && adduser -D -u 10001 -G agent -h /home/agent agent \
 && addgroup -g 10002 og-runtime && adduser -D -H -u 10002 -G og-runtime -h /nonexistent og-runtime \
 && chmod 0700 /home/agent && mkdir -p /workspace && chown agent:agent /workspace
COPY og-init runtime-agent /opt/opengent/runtime/
COPY t3 /usr/local/bin/t3
COPY og-egress-probe /usr/local/bin/og-egress-probe
ENTRYPOINT ["/opt/opengent/runtime/og-init"]
`
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(name string, data []byte, mode int64) {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data))})
		_, _ = tw.Write(data)
	}
	add("Dockerfile", []byte(dockerfile), 0o644)
	for _, name := range []string{"og-init", "runtime-agent", "t3", "og-egress-probe"} {
		b, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // name is fixed and dir is test-owned
		if err != nil {
			t.Fatal(err)
		}
		add(name, b, 0o755)
	}
	_ = tw.Close()
	resp, err := cli.ImageBuild(context.Background(), &buf, dockerclient.ImageBuildOptions{Tags: []string{runtimeTestImage}, Remove: true})
	if err != nil {
		t.Fatalf("build image: %v", err)
	}
	out, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if bytes.Contains(out, []byte(`"error"`)) {
		t.Fatalf("image build failed: %s", out)
	}
}

func dockerExec(t *testing.T, user, container string, args ...string) string {
	t.Helper()
	full := []string{"exec"}
	if user != "" {
		full = append(full, "-u", user)
	}
	full = append(append(full, container), args...)
	out, err := exec.Command("docker", full...).CombinedOutput()
	if err != nil {
		t.Logf("docker %s: %v", strings.Join(full, " "), err)
	}
	return string(out)
}

func TestRuntimeProcessesInHardenedContainer(t *testing.T) {
	ctx := context.Background()
	prov, err := docker.New(docker.Options{ReadOnlyRootfs: true, StopGrace: 5 * time.Second, SubnetPool: testSubnetPool})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prov.Close() }()
	info, err := prov.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	goarch := map[string]string{"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64"}[info.Arch]
	if goarch == "" {
		t.Skipf("unsupported docker architecture %q", info.Arch)
	}
	cli, err := dockerclient.New(dockerclient.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	buildRuntimeTestImage(t, cli, goarch)

	ca, _, _, err := pki.GenerateCA("Test Platform CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Certificate().Raw})
	spec := docker.Spec{
		InstanceID: ids.New(ids.Instance), TenantID: ids.New(ids.Tenant), Image: runtimeTestImage,
		CPUMillis: 500, MemoryBytes: 256 << 20, Env: map[string]string{"OPENGENT_PLATFORM_CA": string(caPEM)},
	}
	name := "og-" + spec.InstanceID
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := exec.Command("docker", "logs", name).CombinedOutput() //nolint:gosec // name is derived from the generated instance ID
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
	// 控制面经隧道访问控制端口；测试中由 Provider 直接拨到容器（与 Node Agent 的数据路径相同）。
	// 每次连接使用短超时：新建网络的宿主机路由可能稍后才生效，单次连接不应挂满整个等待时间。
	api := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			raw, err := prov.Dial(dctx, spec.InstanceID, 7444)
			if err != nil {
				return nil, err
			}
			c := tls.Client(raw, &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, Certificates: []tls.Certificate{platform}}) //nolint:gosec // D-020
			return c, c.HandshakeContext(ctx)
		},
	}}
	status := func() runtimeagent.StatusResponse {
		var st runtimeagent.StatusResponse
		resp, err := api.Get("https://instance/v1/status")
		if err != nil {
			return st
		}
		defer func() { _ = resp.Body.Close() }()
		_ = json.NewDecoder(resp.Body).Decode(&st)
		return st
	}
	eventually(t, "runtime agent answering", func() bool { return statusOK(api) })
	if st := status(); st.Ready {
		t.Fatalf("runtime must not be ready before config is applied: %+v", st)
	}

	// 下发配置：密钥只进入 T3 进程环境，配置文件以 agent 身份写入家目录。
	body, _ := json.Marshal(map[string]any{
		"env":   map[string]string{"OPENAI_API_KEY": "sk-test-secret-value"},
		"files": []map[string]any{{"path": ".codex/config.toml", "content": "model = \"test\"\n", "mode": 0o600}},
	})
	req, _ := http.NewRequest(http.MethodPut, "https://instance/v1/config", bytes.NewReader(body))
	resp, err := api.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("put config: %d", resp.StatusCode)
	}
	eventually(t, "runtime ready", func() bool { return status().Ready })

	// The actual og-init subprocess must check the 0700 home as agent, with no installed Agent CLIs.
	resp, err = api.Get("https://instance/v1/selfcheck")
	if err != nil {
		t.Fatal(err)
	}
	var checks []runtimeagent.Check
	err = json.NewDecoder(resp.Body).Decode(&checks)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || len(checks) != 5 {
		t.Fatalf("selfcheck: status=%d checks=%+v err=%v", resp.StatusCode, checks, err)
	}
	for _, check := range checks {
		want := "pass"
		if check.Name == "codex" || check.Name == "claude" {
			want = "skip"
		}
		if check.Status != want {
			t.Fatalf("selfcheck: %+v", check)
		}
		if strings.Contains(check.Detail, "secret") {
			t.Fatal("selfcheck must not contain credentials")
		}
	}
	if got := strings.TrimSpace(dockerExec(t, "agent", name, "cat", "/home/agent/.t3/selfcheck.log")); got != "uid=10001" {
		t.Fatalf("selfcheck must run as agent: %q", got)
	}

	// 进程身份：og-init 是 root，Runtime Agent 是 og-runtime，T3 是 agent；密钥不在任何进程参数中。
	ps := dockerExec(t, "", name, "ps", "-o", "user,args")
	// busybox ps 把用户名截断为 8 个字符（og-runtime → og-runti）。
	for _, want := range []string{"root ", "og-runti", "agent "} {
		if !strings.Contains(ps, want) {
			t.Fatalf("process list must contain %q:\n%s", want, ps)
		}
	}
	for _, line := range strings.Split(ps, "\n") {
		if strings.Contains(line, "t3 serve") && !strings.HasPrefix(strings.TrimSpace(line), "agent") {
			t.Fatalf("t3 must run as agent: %q", line)
		}
		if strings.Contains(line, "runtime-agent") && !strings.HasPrefix(strings.TrimSpace(line), "og-runti") {
			t.Fatalf("runtime-agent must run as og-runtime: %q", line)
		}
	}
	if strings.Contains(ps, "sk-test-secret-value") {
		t.Fatal("the API key must not appear in process arguments")
	}
	if got := dockerExec(t, "agent", name, "cat", "/home/agent/.t3/serve.log"); !strings.Contains(got, "uid=10001 key=true") {
		t.Fatalf("t3 must run as uid 10001 with the key in its environment: %q", got)
	}
	// Capability sync reserializes TOML, so verify values rather than quoting style.
	got := dockerExec(t, "agent", name, "cat", "/home/agent/.codex/config.toml")
	var config map[string]any
	if err := toml.Unmarshal([]byte(got), &config); err != nil {
		t.Fatalf("config file in the agent home must be valid TOML: %v", err)
	}
	if config["model"] != "test" {
		t.Fatalf("config file must preserve the model: %v", config["model"])
	}
	if got := strings.TrimSpace(dockerExec(t, "agent", name, "stat", "-c", "%u:%g:%a", "/home/agent/.codex/config.toml")); got != "10001:10001:600" {
		t.Fatalf("config file must be private and owned by agent: %q", got)
	}
	// root（没有 DAC 能力）也进不了 agent 的 0700 家目录。
	if got := dockerExec(t, "", name, "ls", "/home/agent/.t3"); !strings.Contains(strings.ToLower(got), "permission denied") {
		t.Fatalf("root without CAP_DAC_OVERRIDE must not read the agent home: %q", got)
	}

	// 入站：T3 只监听回环，宿主侧不可达；经 Runtime Agent 的 mTLS 转发端口可达。
	if c, err := prov.Dial(ctx, spec.InstanceID, 3773); err == nil {
		_ = c.Close()
		t.Fatal("t3 must not be reachable from outside the sandbox")
	}
	raw, err := prov.Dial(ctx, spec.InstanceID, 7443)
	if err != nil {
		t.Fatal(err)
	}
	fwd := tls.Client(raw, &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, Certificates: []tls.Certificate{platform}}) //nolint:gosec // D-020
	_ = fwd.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = fwd.Write([]byte("hello runtime"))
	buf := make([]byte, len("hello runtime"))
	if _, err := io.ReadFull(fwd, buf); err != nil || string(buf) != "hello runtime" {
		t.Fatalf("forward through runtime agent: %q %v", buf, err)
	}
	_ = fwd.Close()

	// 配对凭据：经控制端口 → og-init → 以 agent 身份执行 t3，固定 12 项成员权限。
	resp, err = api.Post("https://instance/v1/pairing", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var pairing map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&pairing)
	_ = resp.Body.Close()
	if pairing["credential"] != "fake-pairing-credential" || len(pairing["scopes"].([]any)) != 12 {
		t.Fatalf("pairing: %v", pairing)
	}
	if got := dockerExec(t, "agent", name, "cat", "/home/agent/.t3/pairing.log"); !strings.Contains(got, "uid=10001 scopes=12") {
		t.Fatalf("pairing must be issued by t3 running as agent with 12 scopes: %q", got)
	}
	// agent 用户（成员可控）不能使用 init.sock 签发凭据。
	if got := dockerExec(t, "agent", name, "t3", "probe-init"); !strings.Contains(got, "forbidden") || strings.Contains(got, "credential") {
		t.Fatalf("init.sock must reject the agent user: %q", got)
	}
	// 吊销会话。
	resp, err = api.Post("https://instance/v1/sessions:revoke", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var revoked map[string]int
	_ = json.NewDecoder(resp.Body).Decode(&revoked)
	_ = resp.Body.Close()
	if revoked["revoked"] != 2 {
		t.Fatalf("revoke: %v", revoked)
	}

	// 热同步 Skill / MCP / 插件后，og-init 以 agent 身份写入重载信号，T3（平台模式）据此在空闲时重建 Provider 会话（M3 R13）。
	// 启动时的计划为空，这里推送一个 MCP Server 使内容变化；内容相同（只有版本号不同）的补偿同步不通知。
	putCaps := func(caps runtimeagent.Capabilities) {
		t.Helper()
		body, _ := json.Marshal(caps)
		req, _ := http.NewRequest(http.MethodPut, "https://instance/v1/capabilities", bytes.NewReader(body))
		resp, err := api.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var synced runtimeagent.SyncResult
		_ = json.NewDecoder(resp.Body).Decode(&synced)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || len(synced.Warnings) != 0 {
			t.Fatalf("put capabilities: %d %+v", resp.StatusCode, synced)
		}
	}
	docsMCP := []runtimeagent.MCPPayload{{ID: "mcp_e2e", Name: "docs", Kind: "stdio", Command: "docs-mcp"}}
	putCaps(runtimeagent.Capabilities{Revision: 3, MCP: docsMCP})
	reloadPath := "/home/agent/.t3/opengent/provider-config-reload"
	if got := dockerExec(t, "agent", name, "cat", reloadPath); !strings.Contains(got, `"revision":3`) {
		t.Fatalf("capability sync must signal a provider session reload: %q", got)
	}
	putCaps(runtimeagent.Capabilities{Revision: 4, MCP: docsMCP})
	if got := dockerExec(t, "agent", name, "cat", reloadPath); !strings.Contains(got, `"revision":3`) {
		t.Fatalf("an unchanged plan must not signal another reload: %q", got)
	}
	if got := strings.TrimSpace(dockerExec(t, "agent", name, "stat", "-c", "%u:%g:%a", reloadPath)); got != "10001:10001:600" {
		t.Fatalf("reload signal must be private and owned by agent: %q", got)
	}

	// 日志：T3 启动时打印的凭据被过滤，密钥不进入容器日志。
	logs, _ := exec.Command("docker", "logs", name).CombinedOutput() //nolint:gosec // name is derived from the generated instance ID
	if bytes.Contains(logs, []byte("fake-startup-secret-token")) || bytes.Contains(logs, []byte("sk-test-secret-value")) ||
		bytes.Contains(logs, []byte("fake-pairing-credential")) {
		t.Fatalf("secrets leaked into container logs:\n%s", logs)
	}
	if !bytes.Contains(logs, []byte("runtime agent listening")) {
		t.Fatalf("expected runtime agent logs:\n%s", logs)
	}

	// 系统日志缓冲（GET /v1/logs）：与容器日志相同的系统日志（og-init、Runtime Agent、T3），同样不含凭据与密钥。
	resp, err = api.Get("https://instance/v1/logs?tail=1000")
	if err != nil {
		t.Fatal(err)
	}
	var tail runtimeagent.LogTail
	_ = json.NewDecoder(resp.Body).Decode(&tail)
	_ = resp.Body.Close()
	joined := strings.Join(tail.Lines, "\n")
	if resp.StatusCode != http.StatusOK || !strings.Contains(joined, "runtime agent listening") ||
		!strings.Contains(joined, `"component":"og-init"`) {
		t.Fatalf("runtime logs: %d %v", resp.StatusCode, tail)
	}
	for _, leak := range []string{"fake-startup-secret-token", "sk-test-secret-value", "fake-pairing-credential"} {
		if strings.Contains(joined, leak) {
			t.Fatalf("secrets leaked into runtime logs:\n%s", joined)
		}
	}

	// 优雅停止：og-init 先停 T3 再停 Runtime Agent，容器正常退出。
	if err := prov.Stop(ctx, spec.InstanceID, 15*time.Second); err != nil {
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

func statusOK(c *http.Client) bool {
	resp, err := c.Get("https://instance/v1/status")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
