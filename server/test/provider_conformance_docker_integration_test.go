//go:build integration

package test

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	dockerclient "github.com/moby/moby/client"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/provider/node"
	"github.com/opengent7/opengent/server/internal/provider/providertest"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// dockerHarness 让节点型 Provider 经真实的 Tunnel Hub 驱动一个真实的 Node Agent（Docker），从 Docker 侧观察结果（M2 U2）。
type dockerHarness struct {
	p        lifecycle.Provider
	cli      *dockerclient.Client
	cert     tls.Certificate
	image    string
	tenantID string
	nodeID   string
	caPEM    string
}

func (h *dockerHarness) Provider() lifecycle.Provider  { return h.p }
func (h *dockerHarness) PlatformCert() tls.Certificate { return h.cert }
func (h *dockerHarness) Timeout() time.Duration        { return 2 * time.Minute }

func (h *dockerHarness) NewInstance(t *testing.T) provider.EnsureRequest {
	id := ids.New(ids.Instance)
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = h.cli.ContainerRemove(ctx, "og-"+id, dockerclient.ContainerRemoveOptions{Force: true})
		for _, v := range []string{"og-" + id + "-home", "og-" + id + "-workspace"} {
			_, _ = h.cli.VolumeRemove(ctx, v, dockerclient.VolumeRemoveOptions{Force: true})
		}
	})
	return provider.EnsureRequest{
		Instance:  provider.Instance{ID: id, TenantID: h.tenantID, NodeID: h.nodeID},
		Image:     h.image,
		Resources: provider.Resources{CPUMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 5 << 30},
		Env:       map[string]string{"OPENGENT_PLATFORM_CA": h.caPEM, "OPENGENT_INSTANCE_ID": id},
	}
}

func (h *dockerHarness) Observe(ctx context.Context, inst provider.Instance) (providertest.Observation, error) {
	var o providertest.Observation
	if c, err := h.cli.ContainerInspect(ctx, "og-"+inst.ID, dockerclient.ContainerInspectOptions{}); err == nil {
		o.Exists, o.Running = true, c.Container.State.Running
	}
	for _, v := range []string{"og-" + inst.ID + "-home", "og-" + inst.ID + "-workspace"} {
		if _, err := h.cli.VolumeInspect(ctx, v, dockerclient.VolumeInspectOptions{}); err == nil {
			o.Exists = true
		}
	}
	return o, nil
}

func (h *dockerHarness) WriteFile(_ context.Context, inst provider.Instance, path, content string) error {
	out, err := dockerOutput("exec", "-u", "10001", "og-"+inst.ID, "sh", "-c", fmt.Sprintf("printf %%s %q > %q", content, path))
	if err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}

func (h *dockerHarness) ReadFile(_ context.Context, inst provider.Instance, path string) (string, error) {
	out, err := dockerOutput("exec", "-u", "10001", "og-"+inst.ID, "cat", path)
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func TestProviderConformanceDockerNode(t *testing.T) {
	ctx := context.Background()
	prov, err := docker.New(docker.Options{SubnetPool: testSubnetPool})
	if err != nil {
		t.Fatal(err)
	}
	info, err := prov.Info(ctx)
	_ = prov.Close()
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
	image := pushToLocalRegistry(t, runtimeTestImage)

	// 真实的注册与隧道：Node Agent 只按收到的指令行事，实例不需要存在于数据库中（对账只更新已知实例）。
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "conformance-docker", "type": "docker"}, bearer(w.adminA), h).str("id")
	token := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.adminA), h).str("token")
	stateDir := t.TempDir()
	nodeID, err := app.RegisterNode(ctx, app.NodeRegistration{
		EnrollAddr: lp.enrollAddr, HubAddr: lp.hubAddr, ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()), Token: token, StateDir: stateDir,
	}, discard)
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		_ = app.RunNode(runCtx, app.NodeOptions{StateDir: stateDir, SubnetPool: testSubnetPool, Egress: app.EgressOpen, Development: true, Scope: testNodeScope()}, discard)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		_, _ = cli.NetworkRemove(context.Background(), "og-"+w.tenantA, dockerclient.NetworkRemoveOptions{})
	})
	eventually(t, "node connected", func() bool { return lp.hub.Connected(nodeID) })

	cert, err := lp.built.CA.IssuePlatformClient("conformance", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	providertest.Run(t, &dockerHarness{
		p: node.New(lp.hub), cli: cli, cert: cert, image: image, tenantID: w.tenantA, nodeID: nodeID,
		caPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: lp.built.CA.Certificate().Raw})),
	})
}
