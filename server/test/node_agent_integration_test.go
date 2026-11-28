//go:build integration

// Node Agent（Docker 模式）的端到端集成测试（M1a 任务 B3）：控制面 + 注册服务 + Tunnel Hub + 真实的
// opengent-node 运行逻辑 + 本机 Docker。平台经隧道下发 EnsureInstance 创建容器，数据流经隧道到达容器端口，
// Node Agent 重启后实例不受影响并自动对账，随后停止与删除实例。
package test

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/netip"
	"sync"
	"testing"
	"time"

	dockerclient "github.com/moby/moby/client"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const echoImage = "opengent-test-echo:latest"

// testSubnetPool 固定租户网络的地址池：Docker 默认池在部分开发机（macOS 上的 OrbStack 等）分配到宿主机无法路由的网段。
var testSubnetPool = netip.MustParsePrefix("10.213.0.0/16")

// testNodeScope 返回测试 Node Agent 独有的 Docker Scope（docker.Options.Scope）：同一主机上其他实例容器（测试超时中断时
// 没有清理的遗留容器、本机开发环境的实例）不计入本节点的实例列表与已分配量。
func testNodeScope() string { return "it-" + ids.New(ids.Node) }

// buildEchoImage 在本机构建测试镜像：默认命令在 7443 端口回显（模拟 Runtime Agent 的转发端口）。
func buildEchoImage(t *testing.T, cli *dockerclient.Client) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	df := []byte("FROM busybox:1.36\nCMD [\"sh\", \"-c\", \"while true; do nc -l -p 7443 -e cat; done\"]\n")
	_ = tw.WriteHeader(&tar.Header{Name: "Dockerfile", Mode: 0o644, Size: int64(len(df))})
	_, _ = tw.Write(df)
	_ = tw.Close()
	resp, err := cli.ImageBuild(context.Background(), &buf, dockerclient.ImageBuildOptions{Tags: []string{echoImage}, Remove: true})
	if err != nil {
		t.Fatalf("build echo image: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

// teeHandler 把节点事件转给 NodeService，并把消息复制给测试。
type teeHandler struct {
	tunnel.NodeHandler
	msgs chan *tunnelv1.AgentMessage
}

func (h teeHandler) NodeMessage(ctx context.Context, nodeID string, m *tunnelv1.AgentMessage) error {
	err := h.NodeHandler.NodeMessage(ctx, nodeID, m)
	select {
	case h.msgs <- m:
	default:
	}
	return err
}

func waitMsg(t *testing.T, ch chan *tunnelv1.AgentMessage, what string, match func(*tunnelv1.AgentMessage) bool) *tunnelv1.AgentMessage {
	t.Helper()
	deadline := time.After(90 * time.Second)
	for {
		select {
		case m := <-ch:
			if match(m) {
				return m
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
			return nil
		}
	}
}

func TestNodeAgentRunsInstancesThroughTheTunnel(t *testing.T) {
	cli, err := dockerclient.New(dockerclient.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	buildEchoImage(t, cli)

	c, built := newNodeClient(t)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	msgs := make(chan *tunnelv1.AgentMessage, 256)
	np := startNodePlatformWith(t, built, teeHandler{NodeHandler: built.Nodes, msgs: msgs})
	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "local-docker", "type": "docker"}, bearer(w.adminA), h).str("id")
	token := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.adminA), h).str("token")

	// 注册：与安装脚本执行的 `opengent-node register` 相同。
	stateDir := t.TempDir()
	ctx := context.Background()
	nodeID, err := app.RegisterNode(ctx, app.NodeRegistration{
		EnrollAddr: np.enrollAddr, HubAddr: np.hubAddr, ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(built.CA.Certificate()), Token: token, StateDir: stateDir,
	}, discard)
	if err != nil {
		t.Fatal(err)
	}

	// 运行：与 systemd 单元执行的 `opengent-node run` 相同。
	scope := testNodeScope()
	var runMu sync.Mutex
	var stopRun func()
	var runErr <-chan error
	startRun := func() {
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		errs := make(chan error, 1)
		go func() {
			errs <- app.RunNode(runCtx, app.NodeOptions{StateDir: stateDir, SubnetPool: testSubnetPool, Egress: app.EgressOpen, Development: true, Scope: scope}, discard)
			close(done)
		}()
		runMu.Lock()
		stopRun = func() { cancel(); <-done }
		runErr = errs
		runMu.Unlock()
	}
	startRun()
	t.Cleanup(func() { runMu.Lock(); s := stopRun; runMu.Unlock(); s() })

	eventually(t, "node ready", func() bool {
		runMu.Lock()
		errs := runErr
		runMu.Unlock()
		select {
		case err := <-errs:
			t.Fatalf("run node: %v", err)
		default:
		}
		items := c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
		return len(items) == 1 && items[0].(map[string]any)["status"] == "ready"
	})
	node := c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)[0].(map[string]any)
	if node["id"] != nodeID || len(node["sandbox_runtimes"].([]any)) == 0 || node["capacity"].(map[string]any)["cpu_millis"] == float64(0) {
		t.Fatalf("node must report real docker capabilities: %v", node)
	}

	// 平台经隧道下发 EnsureInstance。
	instanceID := ids.New(ids.Instance)
	t.Cleanup(func() {
		_, _ = cli.ContainerRemove(ctx, "og-"+instanceID, dockerclient.ContainerRemoveOptions{Force: true})
		for _, v := range []string{"og-" + instanceID + "-home", "og-" + instanceID + "-workspace"} {
			_, _ = cli.VolumeRemove(ctx, v, dockerclient.VolumeRemoveOptions{Force: true})
		}
		_, _ = cli.NetworkRemove(ctx, "og-"+w.tenantA, dockerclient.NetworkRemoveOptions{})
	})
	send := func(m *tunnelv1.ControlMessage) {
		t.Helper()
		if err := np.hub.Send(ctx, nodeID, m); err != nil {
			t.Fatal(err)
		}
	}
	send(&tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: "op_ensure", InstanceId: instanceID, TenantId: w.tenantA, Image: echoImage,
		Limits: &tunnelv1.Resources{CpuMillis: 500, MemoryBytes: 128 << 20},
		Env:    map[string]string{"OPENGENT_INSTANCE_ID": instanceID},
	}}})
	res := waitMsg(t, msgs, "ensure result", func(m *tunnelv1.AgentMessage) bool { return m.GetResult().GetOperationId() == "op_ensure" })
	if !res.GetResult().GetOk() {
		t.Fatalf("ensure failed: %v", res.GetResult())
	}
	waitMsg(t, msgs, "running status", func(m *tunnelv1.AgentMessage) bool {
		return m.GetStatus().GetInstanceId() == instanceID && m.GetStatus().GetState() == "running"
	})

	// 数据流：Hub → 隧道 → 节点 → 租户网络 → 容器端口。
	tunnelEcho(t, np, nodeID, instanceID)
	eventually(t, "heartbeat reports the running instance", func() bool {
		items := c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
		return items[0].(map[string]any)["running_instances"] == float64(1)
	})

	// Node Agent 重启：实例不受影响，重连后的全量对账报告该实例。
	runMu.Lock()
	s := stopRun
	runMu.Unlock()
	s()
	insp, err := cli.ContainerInspect(ctx, "og-"+instanceID, dockerclient.ContainerInspectOptions{})
	if err != nil || !insp.Container.State.Running {
		t.Fatalf("instance must keep running while the node agent is down: %v", err)
	}
	startRun()
	waitMsg(t, msgs, "reconcile after restart", func(m *tunnelv1.AgentMessage) bool {
		for _, st := range m.GetReconcile().GetInstances() {
			if st.GetInstanceId() == instanceID && st.GetState() == "running" {
				return true
			}
		}
		return false
	})
	eventually(t, "hub reconnected", func() bool { return np.hub.Connected(nodeID) })
	tunnelEcho(t, np, nodeID, instanceID)

	// 停止与删除。
	send(&tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: "op_stop", InstanceId: instanceID, GraceSeconds: 2,
	}}})
	waitMsg(t, msgs, "stopped status", func(m *tunnelv1.AgentMessage) bool {
		return m.GetStatus().GetInstanceId() == instanceID && m.GetStatus().GetState() == "stopped"
	})
	send(&tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Delete{Delete: &tunnelv1.DeleteInstance{
		OperationId: "op_delete", InstanceId: instanceID,
	}}})
	waitMsg(t, msgs, "missing status", func(m *tunnelv1.AgentMessage) bool {
		return m.GetStatus().GetInstanceId() == instanceID && m.GetStatus().GetState() == "missing"
	})
	if _, err := cli.VolumeInspect(ctx, "og-"+instanceID+"-home", dockerclient.VolumeInspectOptions{}); err == nil {
		t.Fatal("delete without keep_volume must remove the volumes")
	}
}

// tunnelEcho 经 Hub 打开到实例端口的数据流并验证回显。
func tunnelEcho(t *testing.T, np *nodePlatform, nodeID, instanceID string) {
	t.Helper()
	var lastErr error
	for range 30 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		conn, err := np.hub.OpenStream(ctx, nodeID, instanceID, 7443)
		if err == nil {
			_, _ = conn.Write([]byte("hello through the tunnel\n"))
			buf := make([]byte, len("hello through the tunnel\n"))
			_, err = io.ReadFull(conn, buf)
			_ = conn.Close()
			if err == nil && string(buf) == "hello through the tunnel\n" {
				cancel()
				return
			}
		}
		cancel()
		lastErr = err
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatalf("echo through the tunnel failed: %v", lastErr)
}
