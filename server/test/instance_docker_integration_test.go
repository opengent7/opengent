//go:build integration

package test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	dockerclient "github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func pushToLocalRegistry(t *testing.T, image string) string {
	t.Helper()
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "registry:2",
			ExposedPorts: []string{"5000/tcp"},
			WaitingFor:   wait.ForHTTP("/v2/").WithPort("5000/tcp").WithStartupTimeout(60 * time.Second),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("start registry: %v", err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(ctr) })
	port, err := ctr.MappedPort(ctx, "5000/tcp")
	if err != nil {
		t.Fatal(err)
	}
	repo := fmt.Sprintf("localhost:%s/opengent-runtime-test", port.Port())
	for _, args := range [][]string{{"tag", image, repo + ":e2e"}, {"push", "-q", repo + ":e2e"}} {
		if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil { //nolint:gosec // arguments contain only fixed verbs and the test-owned local repository
			t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	out, err := exec.Command("docker", "image", "inspect", "--format", "{{range .RepoDigests}}{{println .}}{{end}}", repo+":e2e").Output() //nolint:gosec // repository is generated from the test container's mapped localhost port
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range strings.Fields(string(out)) {
		if strings.HasPrefix(d, repo+"@sha256:") {
			return d
		}
	}
	t.Fatalf("no digest for %s in %q", repo, out)
	return ""
}

func TestInstanceLifecycleOnDocker(t *testing.T) {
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

	enrollListen, enrollPublic := reachableFromContainers(t)
	credListen, credPublic := reachableFromContainers(t)
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Tunnel.EnrollListenAddr, cfg.Tunnel.EnrollPublicAddr = enrollListen, enrollPublic
		cfg.Tunnel.CredentialPublicAddr = credPublic
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, image)
	const realKey = "sk-real-docker-e2e-key"
	modelSeen := make(chan string, 4)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelSeen <- r.URL.Path + " " + r.Header.Get("Authorization")
		_, _ = io.WriteString(w, "model-ok")
	}))
	defer model.Close()
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	pr := c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "openai", "name": "e2e", "base_url": model.URL + "/v1", "api_key": realKey, "models": []map[string]any{{"slug": "gpt-e2e"}},
	}, bearer(w.adminA), h)
	expect(t, pr, http.StatusCreated, "")
	stopCred, _, err := app.ServeCredentials(&config.Gateway{
		Tunnel:  config.Tunnel{CredentialListenAddr: credListen, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets: config.Secrets{MasterKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
	}, db, lp.built.CA, clock.Real{}, discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stopCred)
	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "local-docker", "type": "docker"}, bearer(w.adminA), h).str("id")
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
	runErr := make(chan error, 1)
	go func() {
		runErr <- app.RunNode(runCtx, app.NodeOptions{StateDir: stateDir, SubnetPool: reachableSubnetPool, Egress: app.EgressOpen, Development: true, Scope: testNodeScope()}, discard)
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, "node ready", func() bool {
		select {
		case err := <-runErr:
			t.Fatalf("run node: %v", err)
		default:
		}
		items, _ := c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
		return len(items) == 1 && items[0].(map[string]any)["status"] == "ready"
	})

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "e2e", "project_id": w.p1, "instance_class": "small-1c2g"}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	name := "og-" + id
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := dockerLogs(name)
			t.Logf("container logs:\n%s", out)
		}
		_, _ = cli.ContainerRemove(ctx, name, dockerclient.ContainerRemoveOptions{Force: true})
		for _, v := range []string{name + "-home", name + "-workspace"} {
			_, _ = cli.VolumeRemove(ctx, v, dockerclient.VolumeRemoveOptions{Force: true})
		}
		_, _ = cli.NetworkRemove(ctx, "og-"+w.tenantA, dockerclient.NetworkRemoveOptions{})
	})
	lp.waitState(t, id, "running")

	eventually(t, "instance certificate issued", func() bool {
		return strings.TrimSpace(dockerExec(t, "10002", name, "stat", "-c", "%a %u", "/var/lib/opengent-runtime/identity")) == "700 10002"
	})
	if out := dockerExec(t, "10001", name, "cat", "/var/lib/opengent-runtime/identity/instance-key.pem"); strings.Contains(out, "PRIVATE KEY") {
		t.Fatal("the agent user must not read the instance key")
	}
	if lp.instanceCertSerial(t, id) == "" {
		t.Fatal("the control plane must record the instance certificate")
	}

	t3env := dockerExec(t, "10001", name, "sh", "-c", `tr '\0' '\n' < /proc/$(pgrep -f /usr/local/bin/t3 | head -1)/environ`)
	if strings.Contains(t3env, realKey) || !strings.Contains(t3env, "OPENAI_API_KEY=og-ph-") {
		t.Fatalf("T3 environment must hold only the placeholder:\n%s", t3env)
	}
	if out := dockerExec(t, "10001", name, "sh", "-c",
		`wget -q -O - --header "Authorization: Bearer $(tr '\0' '\n' < /proc/$(pgrep -f /usr/local/bin/t3 | head -1)/environ | sed -n 's/^OPENAI_API_KEY=//p')" http://127.0.0.1:7447/p/`+pr.str("id")+`/chat/completions`); out != "model-ok" {
		t.Fatalf("request through the local model endpoint: %q", out)
	}
	if got := <-modelSeen; got != "/v1/chat/completions Bearer "+realKey {
		t.Fatalf("model provider saw %q", got)
	}
	insp, err := cli.ContainerInspect(ctx, name, dockerclient.ContainerInspectOptions{})
	if err != nil || !insp.Container.State.Running || insp.Container.Config.Image != image {
		t.Fatalf("container must run the pinned image: %v", err)
	}

	gw := startGateway(t, lp)
	resp, body := gwRequest(t, gw, http.MethodGet, id+"."+envDomain, "/api/ping",
		map[string]string{"X-OpenGent-Authorization": "Bearer " + w.memberA})
	if resp.StatusCode != http.StatusOK || body["t3"] != true || body["path"] != "/api/ping" || body["platform_auth"] != false {
		t.Fatalf("request through the gateway: %d %v", resp.StatusCode, body)
	}

	startedAt := insp.Container.State.StartedAt
	if _, err := cli.ContainerKill(ctx, name, dockerclient.ContainerKillOptions{Signal: "SIGKILL"}); err != nil {
		t.Fatalf("kill instance container: %v", err)
	}
	eventually(t, "unexpectedly stopped instance recovered on the live tunnel", func() bool {
		current, err := cli.ContainerInspect(ctx, name, dockerclient.ContainerInspectOptions{})
		return err == nil && current.Container.State.Running && current.Container.State.StartedAt != startedAt &&
			lp.hub.Connected(nodeID) && auditCount(t, "restartInstance", id, "success") == 1
	})
	// Wait for the control-plane operation so the next user action does not race post-start Runtime setup.
	lp.waitState(t, id, "running")

	expect(t, c.do(http.MethodPost, "/instances/"+id+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "stopped")
	if insp, err = cli.ContainerInspect(ctx, name, dockerclient.ContainerInspectOptions{}); err != nil || insp.Container.State.Running {
		t.Fatalf("container must be stopped: %v", err)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":start", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")

	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")
	if insp, err = cli.ContainerInspect(ctx, name, dockerclient.ContainerInspectOptions{}); err != nil || insp.Container.State.Running {
		t.Fatalf("hibernated container must be stopped: %v", err)
	}
	if _, err := cli.VolumeInspect(ctx, name+"-home", dockerclient.VolumeInspectOptions{}); err != nil {
		t.Fatalf("hibernation must keep the volumes: %v", err)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":restart", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	resp, body = gwRequest(t, gw, http.MethodGet, id+"."+envDomain, "/api/ping",
		map[string]string{"X-OpenGent-Authorization": "Bearer " + w.memberA})
	if resp.StatusCode != http.StatusOK || body["t3"] != true {
		t.Fatalf("request after wake and restart: %d %v", resp.StatusCode, body)
	}

	expect(t, c.do(http.MethodDelete, "/instances/"+id+"?force=true", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	eventually(t, "instance purged", func() bool { return lp.instance(w.adminA, id).status == http.StatusNotFound })
	if _, err := cli.ContainerInspect(ctx, name, dockerclient.ContainerInspectOptions{}); err == nil {
		t.Fatal("purge must remove the container")
	}
	if _, err := cli.VolumeInspect(ctx, name+"-home", dockerclient.VolumeInspectOptions{}); err == nil {
		t.Fatal("purge must remove the volumes")
	}
}

// 与默认池（10.213.0.0/16）隔离，避免宿主机其他节点的防火墙丢弃访问测试进程的流量。
var reachableSubnetPool = netip.MustParsePrefix("10.218.0.0/16")

// Linux 走 Docker 默认网桥宿主机地址；macOS（Docker Desktop/OrbStack）运行在 VM 中，容器须经 host.docker.internal 访问宿主机。
func reachableFromContainers(t *testing.T) (listen, public string) {
	t.Helper()
	host := "host.docker.internal"
	if runtime.GOOS == "linux" {
		host = dockerBridgeGateway(t)
	}
	lis, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	port := lis.Addr().(*net.TCPAddr).Port
	_ = lis.Close()
	return fmt.Sprintf("0.0.0.0:%d", port), net.JoinHostPort(host, strconv.Itoa(port))
}

// 容器发布端口在 Docker 默认网桥网关上对宿主机与容器均可达（含 macOS）。
func dockerBridgeGateway(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("docker", "network", "inspect", "bridge", "--format", "{{(index .IPAM.Config 0).Gateway}}").Output()
	if err != nil {
		t.Fatalf("docker bridge gateway: %v", err)
	}
	return strings.TrimSpace(string(out))
}
