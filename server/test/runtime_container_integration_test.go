//go:build integration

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
RUN ln -sf og-init /opt/opengent/runtime/og-identity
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
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		t.Fatalf("put config: %d", resp.StatusCode)
	}
	eventually(t, "runtime ready", func() bool { return status().Ready })

	resp, err = api.Get("https://instance/v1/selfcheck")
	if err != nil {
		t.Fatal(err)
	}
	var checks []runtimeagent.Check
	err = json.NewDecoder(resp.Body).Decode(&checks)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || len(checks) != 9 {
		t.Fatalf("selfcheck: status=%d checks=%+v err=%v", resp.StatusCode, checks, err)
	}
	for _, check := range checks {
		want := "pass"
		switch check.Name {
		case "codex", "claude", "opencode", "pi", "antigravity":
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

	ps := dockerExec(t, "", name, "ps", "-o", "user,args")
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
	if got := dockerExec(t, "", name, "ls", "/home/agent/.t3"); !strings.Contains(strings.ToLower(got), "permission denied") {
		t.Fatalf("root without CAP_DAC_OVERRIDE must not read the agent home: %q", got)
	}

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

	resp, err = api.Post("https://instance/v1/pairing", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var pairing map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&pairing)
	_ = resp.Body.Close()
	scopes, _ := pairing["scopes"].([]any)
	if resp.StatusCode != http.StatusOK || pairing["credential"] != "fake-pairing-credential" || len(scopes) != 12 {
		t.Fatalf("pairing status=%d scopes=%d", resp.StatusCode, len(scopes))
	}
	if got := dockerExec(t, "agent", name, "cat", "/home/agent/.t3/pairing.log"); !strings.Contains(got, "uid=10001 scopes=12 loopback=true") {
		t.Fatalf("pairing must be issued by t3 running as agent with 12 scopes: %q", got)
	}
	if got := dockerExec(t, "agent", name, "t3", "probe-init"); !strings.Contains(got, "forbidden") || strings.Contains(got, "credential") {
		t.Fatalf("init.sock must reject the agent user: %q", got)
	}
	resp, err = api.Post("https://instance/v1/sessions:revoke", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var revoked map[string]int
	_ = json.NewDecoder(resp.Body).Decode(&revoked)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || revoked["revoked"] != 2 {
		t.Fatalf("revoke: %v", revoked)
	}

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

	logs, _ := exec.Command("docker", "logs", name).CombinedOutput() //nolint:gosec // name is derived from the generated instance ID
	if bytes.Contains(logs, []byte("fake-startup-secret-token")) || bytes.Contains(logs, []byte("sk-test-secret-value")) ||
		bytes.Contains(logs, []byte("fake-pairing-credential")) {
		t.Fatalf("secrets leaked into container logs:\n%s", logs)
	}
	if !bytes.Contains(logs, []byte("runtime agent listening")) {
		t.Fatalf("expected runtime agent logs:\n%s", logs)
	}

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
