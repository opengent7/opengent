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

func TestRealRuntimeIDE(t *testing.T) {
	image := os.Getenv("OPENGENT_TEST_RUNTIME_IMAGE")
	if image == "" {
		t.Skip("set OPENGENT_TEST_RUNTIME_IMAGE to run the real Runtime IDE test")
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
	dial := func(ctx context.Context, port uint32, cfg *tls.Config) (*tls.Conn, error) {
		dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		raw, err := prov.Dial(dctx, spec.InstanceID, port)
		if err != nil {
			return nil, err
		}
		cfg.MinVersion, cfg.InsecureSkipVerify, cfg.Certificates = tls.VersionTLS13, true, []tls.Certificate{platform} //nolint:gosec // D-020
		c := tls.Client(raw, cfg)
		return c, c.HandshakeContext(ctx)
	}
	api := &http.Client{Timeout: 70 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialTLSContext:    func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx, 7444, &tls.Config{}) }, //nolint:gosec // 见 dial
	}}
	eventually(t, "runtime agent answering", func() bool { return statusOK(api) })
	req, _ := http.NewRequest(http.MethodPut, "https://instance/v1/config", bytes.NewReader([]byte(`{"env":{},"files":[]}`)))
	resp, err := api.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		t.Fatalf("put config: %d", resp.StatusCode)
	}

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
		t.Fatalf("code-server process not found:\n%s", ps)
	}
	if out, err := dockerOutput("exec", "-u", "10001", name, "test", "-d", "/home/agent/.opengent/code-server/data"); err != nil {
		t.Fatalf("user data directory: %v %s", err, out)
	}
}
