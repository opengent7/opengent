//go:build integration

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
	"strings"
	"testing"
	"time"

	dockerclient "github.com/moby/moby/client"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

type realRuntimeFixture struct {
	ctx      context.Context
	prov     *docker.Provider
	cli      *dockerclient.Client
	spec     docker.Spec
	name     string
	platform tls.Certificate
}

func startRealRuntimeContainer(t *testing.T, skipMsg string) *realRuntimeFixture {
	t.Helper()
	image := os.Getenv("OPENGENT_TEST_RUNTIME_IMAGE")
	if image == "" {
		t.Skip(skipMsg)
	}
	ctx := context.Background()
	prov, err := docker.New(docker.Options{ReadOnlyRootfs: true, StopGrace: 20 * time.Second, SubnetPool: testSubnetPool})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = prov.Close() })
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
	t.Cleanup(func() { _ = cli.Close() })
	name := "og-" + spec.InstanceID
	t.Cleanup(func() {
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
	f := &realRuntimeFixture{ctx: ctx, prov: prov, cli: cli, spec: spec, name: name, platform: platform}
	eventually(t, "runtime agent answering", func() bool { return statusOK(f.client(7444, 30*time.Second)) })
	return f
}

func (f *realRuntimeFixture) dial(ctx context.Context, port uint32, cfg *tls.Config) (*tls.Conn, error) {
	dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	raw, err := f.prov.Dial(dctx, f.spec.InstanceID, port)
	if err != nil {
		return nil, err
	}
	cfg.MinVersion, cfg.InsecureSkipVerify, cfg.Certificates = tls.VersionTLS13, true, []tls.Certificate{f.platform} //nolint:gosec // D-020
	c := tls.Client(raw, cfg)
	return c, c.HandshakeContext(ctx)
}

func (f *realRuntimeFixture) dialTLS(ctx context.Context, port uint32) (*tls.Conn, error) {
	return f.dial(ctx, port, &tls.Config{}) //nolint:gosec // 见 dial
}

func (f *realRuntimeFixture) client(port uint32, timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialTLSContext:    func(ctx context.Context, _, _ string) (net.Conn, error) { return f.dialTLS(ctx, port) },
	}}
}

func (f *realRuntimeFixture) putConfig(t *testing.T, api *http.Client, body []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPut, "https://instance/v1/config", bytes.NewReader(body))
	resp, err := api.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		t.Fatalf("put config: %d", resp.StatusCode)
	}
}

func TestRealRuntimeIDE(t *testing.T) {
	f := startRealRuntimeContainer(t, "set OPENGENT_TEST_RUNTIME_IMAGE to run the real Runtime IDE test")
	ctx, prov, spec, name, dial := f.ctx, f.prov, f.spec, f.name, f.dial
	api := f.client(7444, 70*time.Second)
	f.putConfig(t, api, []byte(`{"env":{},"files":[]}`))

	startIDE := func() runtimeagent.IDEStatus {
		t.Helper()
		resp, err := api.Post("https://instance/v1/ide", "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var st runtimeagent.IDEStatus
		_ = json.NewDecoder(resp.Body).Decode(&st)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("start ide: %d", resp.StatusCode)
		}
		return st
	}
	if st := startIDE(); st != (runtimeagent.IDEStatus{Running: true, Port: oginit.IDEPort, Started: true}) {
		t.Fatalf("first start: %+v", st)
	}
	if st := startIDE(); st != (runtimeagent.IDEStatus{Running: true, Port: oginit.IDEPort}) {
		t.Fatalf("second start must be idempotent: %+v", st)
	}

	if c, err := prov.Dial(ctx, spec.InstanceID, oginit.IDEPort); err == nil {
		_ = c.Close()
		t.Fatal("code-server must listen on loopback only")
	}
	get := func(path string) (string, string) {
		t.Helper()
		c, err := dial(ctx, 7443, &tls.Config{ //nolint:gosec // 见 dial
			NextProtos: []string{runtimeagent.PreviewALPN}, ServerName: runtimeagent.PreviewServerName(oginit.IDEPort),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if c.ConnectionState().NegotiatedProtocol != runtimeagent.PreviewALPN {
			t.Fatal("the runtime agent must negotiate the preview protocol")
		}
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		_, _ = c.Write([]byte("GET " + path + " HTTP/1.1\r\nHost: localhost:13337\r\nX-Forwarded-Host: 13337-" + spec.InstanceID +
			".preview.example.test\r\nConnection: close\r\n\r\n"))
		r, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatalf("read code-server response: %v", err)
		}
		defer func() { _ = r.Body.Close() }()
		var b bytes.Buffer
		_, _ = b.ReadFrom(r.Body)
		return r.Status + " " + r.Header.Get("Location"), b.String()
	}
	if status, _ := get("/"); status != "302 Found ./?folder=/workspace" {
		t.Fatalf("code-server must open the workspace: %s", status)
	}
	status, body := get("/?folder=/workspace")
	if !strings.HasPrefix(status, "200") || !strings.Contains(body, "vscode") {
		t.Fatalf("code-server home through the preview path: %s\n%.300s", status, body)
	}
	t.Logf("code-server home: %s (%d bytes)", status, len(body))

	ps, _ := dockerOutput("exec", name, "ps", "-eo", "user:12=,args=")
	found := false
	for _, line := range strings.Split(string(ps), "\n") {
		if strings.Contains(line, "--auth none") {
			found = true
			if !strings.HasPrefix(line, "agent ") || !strings.Contains(line, "--disable-telemetry") || !strings.Contains(line, "--bind-addr 127.0.0.1:13337") {
				t.Fatalf("code-server process: %s", line)
			}
		}
	}
	if !found {
		t.Fatal("code-server process not found")
	}
	if out, err := dockerOutput("exec", "-u", "10001", name, "test", "-d", "/home/agent/.opengent/code-server/data"); err != nil {
		t.Fatalf("user data directory: %v %s", err, out)
	}
}
