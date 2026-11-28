//go:build integration

package test

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dockerclient "github.com/moby/moby/client"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/node"
	"github.com/opengent7/opengent/server/internal/provider/providertest"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// k8sHarness 让节点型 Provider 经真实的 Tunnel Hub 驱动 Operator（模式 A），Operator 在真实集群上调和实例，从集群侧观察
// 结果（M2 U2 的 K8s 部分）。Operator 在测试进程中运行（集群外），因此测试为实例命名空间额外放行 Runtime Agent 端口的入站。
type k8sHarness struct {
	p           lifecycle.Provider
	kube        kubernetes.Interface
	kubeContext string
	cert        tls.Certificate
	image       string
	tenantID    string
	projectID   string
	nodeID      string
	targetID    string
	caPEM       string
}

func (h *k8sHarness) Provider() lifecycle.Provider  { return h.p }
func (h *k8sHarness) PlatformCert() tls.Certificate { return h.cert }
func (h *k8sHarness) Timeout() time.Duration        { return 3 * time.Minute }

func (h *k8sHarness) NewInstance(_ *testing.T) provider.EnsureRequest {
	id := ids.New(ids.Instance)
	return provider.EnsureRequest{
		Instance:  provider.Instance{ID: id, TenantID: h.tenantID, ProjectID: h.projectID, NodeID: h.nodeID, TargetID: h.targetID},
		Image:     h.image,
		Resources: provider.Resources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
		Env:       map[string]string{"OPENGENT_PLATFORM_CA": h.caPEM, "OPENGENT_INSTANCE_ID": id},
	}
}

func (h *k8sHarness) names(inst provider.Instance) (ns, name string) {
	ns, _ = k8s.NamespaceName(h.tenantID, h.projectID)
	name, _ = k8s.InstanceName(inst.ID)
	return ns, name
}

func (h *k8sHarness) Observe(ctx context.Context, inst provider.Instance) (providertest.Observation, error) {
	ns, name := h.names(inst)
	var o providertest.Observation
	if _, err := h.kube.AppsV1().StatefulSets(ns).Get(ctx, name, metav1.GetOptions{}); err == nil {
		o.Exists = true
	} else if !apierrors.IsNotFound(err) {
		return o, err
	}
	if _, err := h.kube.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name+"-home", metav1.GetOptions{}); err == nil {
		o.Exists = true
	} else if !apierrors.IsNotFound(err) {
		return o, err
	}
	if pod, err := h.kube.CoreV1().Pods(ns).Get(ctx, name+"-0", metav1.GetOptions{}); err == nil && pod.DeletionTimestamp == nil {
		for _, c := range pod.Status.Conditions {
			if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
				o.Running = true
			}
		}
	}
	return o, nil
}

// kubectl exec 以容器的 root 进入（og-init 只保留 SETUID / SETGID），再以 agent 身份读写，与 Docker 目标的 exec -u 10001 一致。
func (h *k8sHarness) exec(inst provider.Instance, script string) (string, error) {
	ns, name := h.names(inst)
	out, err := exec.Command("kubectl", "--context", h.kubeContext, "-n", ns, "exec", name+"-0", "--", //nolint:gosec // test-owned names
		"su", "-s", "/bin/sh", "agent", "-c", script).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func (h *k8sHarness) WriteFile(_ context.Context, inst provider.Instance, path, content string) error {
	_, err := h.exec(inst, fmt.Sprintf("printf %%s %q > %q", content, path))
	return err
}

func (h *k8sHarness) ReadFile(_ context.Context, inst provider.Instance, path string) (string, error) {
	return h.exec(inst, fmt.Sprintf("cat %q", path))
}

func TestProviderConformanceKubernetesOperator(t *testing.T) {
	runK8sConformance(t, false)
}

// TestProviderConformanceKubernetesAPI 对模式 B（API 直连，D-060）运行同一套一致性测试（完成标准第 4 项）：集群内的
// 隧道组件是以 TunnelOnly 运行的 Operator（只写期望状态、回报结果、连到实例），调和由控制面的 RunPlatformReconciler
// 完成（与 K8sAPIRunner 相同），两者都在测试进程中运行。
func TestProviderConformanceKubernetesAPI(t *testing.T) {
	runK8sConformance(t, true)
}

func runK8sConformance(t *testing.T, tunnelOnly bool) {
	kubeContext := os.Getenv("OPENGENT_TEST_KUBECONTEXT")
	if kubeContext == "" {
		t.Skip("set OPENGENT_TEST_KUBECONTEXT to a disposable cluster context")
	}
	ctx := context.Background()
	restCfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{CurrentContext: kubeContext}).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	kube := kubernetes.NewForConfigOrDie(restCfg)
	installCRD(t, restCfg)

	// 测试 Runtime 镜像：OrbStack 的 K8s 与本机 Docker 共用镜像存储，固定 digest 的本地仓库引用不需要从集群拉取。
	cli, err := dockerclient.New(dockerclient.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	buildRuntimeTestImage(t, cli, goarchOfDocker(t, cli))
	image := pushToLocalRegistry(t, runtimeTestImage)

	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "conformance-k8s", "type": "kubernetes"}, bearer(w.adminA), h).str("id")
	token := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.adminA), h).str("token")

	// Operator 的身份与选主放在一次性的命名空间中。
	opNS := "og-conformance-" + strings.ToLower(ids.New(ids.Node)[len(ids.New(ids.Node))-8:])
	if _, err := kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: opNS}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	instNS, _ := k8s.NamespaceName(w.tenantA, w.p1)
	t.Cleanup(func() {
		for _, ns := range []string{opNS, instNS} {
			_ = kube.CoreV1().Namespaces().Delete(context.Background(), ns, metav1.DeleteOptions{})
		}
	})
	allowRuntimeAgentIngress(t, kube, w.tenantA, w.p1)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		_ = app.RunOperatorWithConfig(runCtx, rest.CopyConfig(restCfg), config.OperatorEntrypoint{
			Namespace: opNS, IdentitySecret: "identity", EnrollAddr: lp.enrollAddr, HubAddr: lp.hubAddr, ServerName: "localhost",
			CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()), TokenFile: tokenFile, ClusterName: "conformance",
			HealthAddr: "0", MetricsAddr: "0", TunnelOnly: tunnelOnly,
		}, discard)
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
	if tunnelOnly {
		reconciled := make(chan struct{})
		go func() {
			_ = k8s.RunPlatformReconciler(runCtx, rest.CopyConfig(restCfg), opNS, 0, discard)
			close(reconciled)
		}()
		t.Cleanup(func() { cancel(); <-reconciled })
	}
	var nodeID string
	eventually(t, "operator connected", func() bool {
		items, _ := c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
		if len(items) == 1 {
			nodeID, _ = items[0].(map[string]any)["id"].(string)
		}
		return nodeID != "" && lp.hub.Connected(nodeID)
	})

	cert, err := lp.built.CA.IssuePlatformClient("conformance", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// 模式 B 与生产一致：控制面先写入引导 Secret，再经隧道下发不带引导变量的 Ensure（k8s.APIBootstrap）。
	p := &k8s.APIBootstrap{NodeProvider: node.New(lp.hub)}
	if tunnelOnly {
		admin, err := ctrlclient.New(rest.CopyConfig(restCfg), ctrlclient.Options{})
		if err != nil {
			t.Fatal(err)
		}
		p.Client = func(context.Context, string, string) (ctrlclient.Client, error) { return admin, nil }
	}
	harness := &k8sHarness{
		p: p, kube: kube, kubeContext: kubeContext, cert: cert, image: image,
		tenantID: w.tenantA, projectID: w.p1, nodeID: nodeID, targetID: target,
		caPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: lp.built.CA.Certificate().Raw})),
	}
	providertest.Run(t, harness)
	testBootstrapOnlyInSecret(t, harness, restCfg)
}

// testBootstrapOnlyInSecret（待确认第 199 项回归）：实例的引导变量只在引导 Secret 中，AgentInstance（含 managedFields）里
// 没有它们；Secret 归 AgentInstance 所有，随实例删除。
func testBootstrapOnlyInSecret(t *testing.T, h *k8sHarness, cfg *rest.Config) {
	t.Helper()
	ctx := context.Background()
	const marker = "og-bootstrap-marker-must-stay-in-the-secret"
	req := h.NewInstance(t)
	req.AttemptID = ids.New(ids.Operation) + ".1"
	req.Env["OPENGENT_CONFORMANCE_BOOTSTRAP_MARKER"] = marker
	if err := h.p.Ensure(ctx, req); err != nil {
		t.Fatal(err)
	}
	ns, name := h.names(req.Instance)
	dyn := dynamic.NewForConfigOrDie(cfg)
	aiGVR := schema.GroupVersionResource{Group: "opengent.io", Version: "v1alpha1", Resource: "agentinstances"}
	var sec *corev1.Secret
	eventually(t, "bootstrap secret owned by the agent instance", func() bool {
		var err error
		sec, err = h.kube.CoreV1().Secrets(ns).Get(ctx, name+"-bootstrap", metav1.GetOptions{})
		return err == nil && len(sec.OwnerReferences) == 1 && sec.OwnerReferences[0].Kind == "AgentInstance"
	})
	if string(sec.Data["OPENGENT_CONFORMANCE_BOOTSTRAP_MARKER"]) != marker {
		t.Fatal("the bootstrap secret does not carry the bootstrap env")
	}
	ai, err := dyn.Resource(aiGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := ai.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), marker) || strings.Contains(string(raw), "bootstrapEnv") {
		t.Fatalf("the agent instance carries the bootstrap env: %s", raw)
	}
	if err := h.p.Delete(ctx, provider.DeleteRequest{AttemptID: ids.New(ids.Operation) + ".1", Instance: req.Instance}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "bootstrap secret deleted with the instance", func() bool {
		_, err := h.kube.CoreV1().Secrets(ns).Get(ctx, name+"-bootstrap", metav1.GetOptions{})
		return apierrors.IsNotFound(err)
	})
}

// allowRuntimeAgentIngress 预先创建实例命名空间，并放行任意来源到 Runtime Agent 端口的入站（Operator 在集群外运行）。
// NetworkPolicy 取并集，实例渲染出的策略不变。
func allowRuntimeAgentIngress(t *testing.T, kube kubernetes.Interface, tenantID, projectID string) {
	t.Helper()
	ctx := context.Background()
	nsObj, err := k8s.RenderNamespace(tenantID, projectID, k8s.NamespaceQuota{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kube.CoreV1().Namespaces().Create(ctx, nsObj.Namespace, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	tcp := corev1.ProtocolTCP
	port := func(p int32) networkingv1.NetworkPolicyPort {
		v := intstr.FromInt32(p)
		return networkingv1.NetworkPolicyPort{Port: &v, Protocol: &tcp}
	}
	np := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "conformance-operator-outside-cluster", Namespace: nsObj.Namespace.Name},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{k8s.LabelManagedBy: k8s.ManagedBy}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{{
				From:  []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: "0.0.0.0/0"}}},
				Ports: []networkingv1.NetworkPolicyPort{port(k8s.ForwardPort), port(k8s.ControlPort)},
			}},
		},
	}
	if _, err := kube.NetworkingV1().NetworkPolicies(nsObj.Namespace.Name).Create(ctx, np, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// installCRD 安装 controller-gen 生成的 AgentInstance CRD（已存在时保留）。
func installCRD(t *testing.T, cfg *rest.Config) {
	t.Helper()
	ctx := context.Background()
	raw, err := os.ReadFile("../internal/provider/k8s/crd/opengent.io_agentinstances.yaml")
	if err != nil {
		t.Fatal(err)
	}
	crd := &unstructured.Unstructured{}
	if err := yaml.Unmarshal(raw, &crd.Object); err != nil {
		t.Fatal(err)
	}
	dyn := dynamic.NewForConfigOrDie(cfg)
	gvr := schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	if _, err := dyn.Resource(gvr).Create(ctx, crd, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	eventually(t, "CRD established", func() bool {
		obj, err := dyn.Resource(gvr).Get(ctx, crd.GetName(), metav1.GetOptions{})
		if err != nil {
			return false
		}
		conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
		for _, c := range conds {
			if m, _ := c.(map[string]any); m["type"] == "Established" && m["status"] == "True" {
				return true
			}
		}
		return false
	})
}

// goarchOfDocker 返回本机 Docker 的 Go 架构名（测试 Runtime 镜像按它交叉编译）。
func goarchOfDocker(t *testing.T, cli *dockerclient.Client) string {
	t.Helper()
	info, err := cli.Info(context.Background(), dockerclient.InfoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	arch := map[string]string{"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64"}[info.Info.Architecture]
	if arch == "" {
		t.Skipf("unsupported docker architecture %q", info.Info.Architecture)
	}
	return arch
}
