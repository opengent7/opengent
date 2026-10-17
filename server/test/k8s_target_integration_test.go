//go:build integration

package test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// TestKubernetesTargetClusterInfo 覆盖 K8s / K3s 机器（M2 K5）：Operator 以整个集群为一个节点接入，Hello 中的集群信息
// （版本、节点、StorageClass、RuntimeClass）经节点接口返回，容量为就绪节点之和；Docker 节点没有集群信息。
func TestKubernetesTargetClusterInfo(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "k3s", "type": "kubernetes"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	token := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.adminA), h).str("token")

	info := &tunnelv1.NodeInfo{
		Hostname: "k3s-prod", AgentVersion: "0.1.0-test", Os: "linux", Arch: "arm64", FormFactor: "kubernetes",
		SandboxRuntimes: []string{"runc", "runsc"},
		Capacity:        &tunnelv1.Resources{CpuMillis: 8000, MemoryBytes: 32 << 30},
		Cluster: &tunnelv1.ClusterInfo{
			Version: "v1.36.2+k3s1",
			Nodes: []*tunnelv1.ClusterNode{
				{
					Name: "a", Ready: true, Arch: "arm64", OsImage: "Ubuntu 24.04", Kernel: "6.8.0", ContainerRuntime: "containerd://2.1",
					Allocatable: &tunnelv1.Resources{CpuMillis: 8000, MemoryBytes: 32 << 30}, Labels: map[string]string{"zone": "a"},
				},
				{Name: "b", Ready: false, Arch: "arm64", Allocatable: &tunnelv1.Resources{CpuMillis: 4000, MemoryBytes: 16 << 30}},
			},
			StorageClasses: []*tunnelv1.StorageClass{{Name: "local-path", Provisioner: "rancher.io/local-path", IsDefault: true}},
			RuntimeClasses: []*tunnelv1.RuntimeClass{{Name: "gvisor", Handler: "runsc"}},
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e, err := tunnel.Enroll(ctx, lp.enrollAddr, "localhost", tunnel.CertificateFingerprint(lp.built.CA.Certificate()), token, info)
	if err != nil {
		t.Fatal(err)
	}
	agent := tunnel.NewAgent(tunnel.AgentConfig{
		Address: lp.hubAddr, ServerName: "localhost", CA: e.CA, Certs: tunnel.NewMemoryCertStore(e.Cert),
		Node: func() *tunnelv1.NodeInfo { return info },
		Heartbeat: func() *tunnelv1.Heartbeat {
			return &tunnelv1.Heartbeat{HostFirewall: &tunnelv1.HostFirewallStatus{Healthy: true, TransitionSequence: 1}}
		},
		Handler: ignoreControls{}, Logger: discard,
		Backoff: tunnel.Backoff{Initial: 50 * time.Millisecond, Max: 300 * time.Millisecond},
	})
	actx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = agent.Run(actx); close(done) }()
	t.Cleanup(func() { stop(); <-done })

	var node map[string]any
	eventually(t, "operator connected", func() bool {
		items, _ := c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
		if len(items) != 1 {
			return false
		}
		node, _ = items[0].(map[string]any)
		return node["status"] == "ready" && node["cluster"] != nil
	})
	cluster := node["cluster"].(map[string]any)
	nodes, _ := cluster["nodes"].([]any)
	scs, _ := cluster["storage_classes"].([]any)
	rcs, _ := cluster["runtime_classes"].([]any)
	if cluster["version"] != "v1.36.2+k3s1" || len(nodes) != 2 || len(scs) != 1 || len(rcs) != 1 {
		t.Fatalf("cluster: %v", cluster)
	}
	first := nodes[0].(map[string]any)
	if first["name"] != "a" || first["ready"] != true || first["os_image"] != "Ubuntu 24.04" ||
		first["allocatable"].(map[string]any)["cpu_millis"] != float64(8000) || first["labels"].(map[string]any)["zone"] != "a" {
		t.Fatalf("cluster node: %v", first)
	}
	if sc := scs[0].(map[string]any); sc["name"] != "local-path" || sc["is_default"] != true {
		t.Fatalf("storage class: %v", sc)
	}
	if rc := rcs[0].(map[string]any); rc["handler"] != "runsc" {
		t.Fatalf("runtime class: %v", rc)
	}
	if node["form_factor"] != "kubernetes" || node["capacity"].(map[string]any)["cpu_millis"] != float64(8000) {
		t.Fatalf("node: %v", node)
	}

	// Docker 节点不带集群信息。
	_, docker, _ := lp.setupFakeNode(t)
	items, _ := c.do(http.MethodGet, "/targets/"+docker+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["cluster"] != nil {
		t.Fatalf("docker node must not report a cluster: %v", items)
	}
}

type ignoreControls struct{}

func (ignoreControls) HandleControl(context.Context, *tunnelv1.ControlMessage) {}
