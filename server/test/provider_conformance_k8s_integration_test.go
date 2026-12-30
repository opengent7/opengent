//go:build integration

package test

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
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
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"

	"github.com/opengent7/opengent/server/internal/app/operatorapp"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/node"
	"github.com/opengent7/opengent/server/internal/provider/providertest"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

type k8sHarness struct {
	p           lifecycle.Provider
	kube        kubernetes.Interface
	dyn         dynamic.Interface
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
	if h.dyn != nil {
		aiGVR := schema.GroupVersionResource{Group: "opengent.io", Version: "v1alpha1", Resource: "agentinstances"}
		if _, err := h.dyn.Resource(aiGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{}); err == nil {
			o.Exists = true
		} else if !apierrors.IsNotFound(err) {
			return o, err
		}
	}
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
	if pod, err := h.kube.CoreV1().Pods(ns).Get(ctx, name+"-0", metav1.GetOptions{}); err == nil {
		o.Exists = true
		if pod.DeletionTimestamp == nil {
			for _, c := range pod.Status.Conditions {
				if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
					o.Running = true
				}
			}
		}
	} else if !apierrors.IsNotFound(err) {
		return o, err
	}
	return o, nil
}

func (h *k8sHarness) exec(inst provider.Instance, script string) (string, error) {
	ns, name := h.names(inst)
	out, err := exec.Command("kubectl", "--context", h.kubeContext, "-n", ns, "exec", name+"-0", "-c", "runtime", "--", //nolint:gosec // test-owned names
		"su", "-s", "/bin/sh", "agent", "-c", script).Output()
	if err != nil {
		return "", fmt.Errorf("exec in runtime: %w", err)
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

func TestProviderConformanceKubernetesAPI(t *testing.T) {
	runKubernetesAPIMode(t, false)
}

func TestProviderConformanceKubernetesOperator(t *testing.T) {
	kubeContext := os.Getenv("OPENGENT_TEST_KUBECONTEXT")
	if kubeContext == "" {
		t.Skip("set OPENGENT_TEST_KUBECONTEXT to a disposable cluster context")
	}
	restCfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{CurrentContext: kubeContext}).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	kube := kubernetes.NewForConfigOrDie(restCfg)
	installCRD(t, restCfg)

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

	allowRuntimeAgentIngress(t, kube, w.tenantA, w.p1)
	startChartOperator(t, lp, kube, restCfg, token, "conformance")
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
	p := &k8s.APIBootstrap{NodeProvider: node.New(lp.hub), Client: lp.built.Targets.K8sAPIClient}
	harness := &k8sHarness{
		p: p, kube: kube, dyn: dynamic.NewForConfigOrDie(restCfg), kubeContext: kubeContext, cert: cert, image: image,
		tenantID: w.tenantA, projectID: w.p1, nodeID: nodeID, targetID: target,
		caPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: lp.built.CA.Certificate().Raw})),
	}
	providertest.Run(t, harness)
	testBootstrapOnlyInSecret(t, harness, restCfg)
}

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
		t.Fatal("the agent instance carries the bootstrap env")
	}
	if err := h.p.Delete(ctx, provider.DeleteRequest{AttemptID: ids.New(ids.Operation) + ".1", Instance: req.Instance}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "bootstrap secret deleted with the instance", func() bool {
		_, err := h.kube.CoreV1().Secrets(ns).Get(ctx, name+"-bootstrap", metav1.GetOptions{})
		return apierrors.IsNotFound(err)
	})
}

func allowRuntimeAgentIngress(t *testing.T, kube kubernetes.Interface, tenantID, projectID string) {
	t.Helper()
	ctx := context.Background()
	nsObj, err := k8s.RenderNamespace(tenantID, projectID, k8s.NamespaceQuota{})
	if err != nil {
		t.Fatal(err)
	}
	createInstanceNamespace(t, kube, nsObj.Namespace)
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

func startChartOperator(t *testing.T, lp *lifecyclePlatform, admin kubernetes.Interface, cfg *rest.Config, token, name string) {
	t.Helper()
	id := ids.New(ids.Node)
	ns := "og-operator-" + id[len(id)-12:]
	cluster, local := chartOperatorRules(t)
	t.Cleanup(func() {
		eventuallyFor(t, 2*time.Minute, "operator namespace removed", func() bool {
			_, err := admin.CoreV1().Namespaces().Get(context.Background(), ns, metav1.GetOptions{})
			return apierrors.IsNotFound(err)
		})
	})
	restricted := operatorServiceAccount(t, admin, cfg, ns, ns, cluster, local)
	startTestOperator(t, lp, restricted, token, config.OperatorEntrypoint{
		Namespace: ns, IdentitySecret: "identity", ClusterName: name, Builds: config.OperatorBuildsOff,
	})
}

func startTestOperator(t *testing.T, lp *lifecyclePlatform, cfg *rest.Config, token string, opts config.OperatorEntrypoint) {
	t.Helper()
	opts.TokenFile = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(opts.TokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	opts.EnrollAddr, opts.HubAddr, opts.ServerName = lp.enrollAddr, lp.hubAddr, "localhost"
	opts.CAFingerprint = tunnel.CertificateFingerprint(lp.built.CA.Certificate())
	opts.HealthAddr, opts.MetricsAddr = "0", "0"
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- operatorapp.RunOperatorWithConfig(ctx, cfg, opts, discard) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("operator exited: %v", err)
		}
	})
}

func createInstanceNamespace(t *testing.T, admin kubernetes.Interface, ns *corev1.Namespace) {
	t.Helper()
	namespaces := admin.CoreV1().Namespaces()
	created, err := namespaces.Create(t.Context(), ns, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		if err := namespaces.Delete(ctx, created.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &created.UID}}); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("delete instance namespace: %v", err)
			return
		}
		eventuallyFor(t, 2*time.Minute, "instance namespace removed", func() bool {
			_, err := namespaces.Get(ctx, created.Name, metav1.GetOptions{})
			return apierrors.IsNotFound(err)
		})
	})
}

func installCRD(t *testing.T, cfg *rest.Config) {
	t.Helper()
	installKubernetesManifest(t, cfg, false)
}

func installKubernetesManifest(t *testing.T, cfg *rest.Config, apiMode bool) {
	t.Helper()
	dyn := dynamic.NewForConfigOrDie(cfg)
	for _, doc := range strings.Split(k8s.RBACManifest(), "\n---\n") {
		obj := &unstructured.Unstructured{}
		if err := yaml.Unmarshal([]byte(doc), &obj.Object); err != nil {
			t.Fatal(err)
		}
		if !apiMode && obj.GetName() != "agentinstances.opengent.io" {
			continue
		}
		gvr, _ := meta.UnsafeGuessKindToResource(obj.GroupVersionKind())
		resource := dyn.Resource(gvr).Namespace(obj.GetNamespace())
		created, err := resource.Create(t.Context(), obj, metav1.CreateOptions{})
		isCRD := obj.GetKind() == "CustomResourceDefinition"
		if err == nil && obj.GetNamespace() == "" {
			cleanupKubeObject(t, dyn, resource, created)
		} else if err != nil && (!isCRD || !apierrors.IsAlreadyExists(err)) {
			t.Fatalf("need a disposable cluster, create %s %s: %v", obj.GetKind(), obj.GetName(), err)
		}
		if isCRD {
			eventually(t, obj.GetName()+" established", func() bool {
				current, err := resource.Get(t.Context(), obj.GetName(), metav1.GetOptions{})
				if err != nil || current.GetDeletionTimestamp() != nil {
					return false
				}
				conds, _, _ := unstructured.NestedSlice(current.Object, "status", "conditions")
				for _, c := range conds {
					if m, _ := c.(map[string]any); m["type"] == "Established" && m["status"] == "True" {
						return true
					}
				}
				return false
			})
		}
	}
}

func cleanupKubeObject(t *testing.T, dyn dynamic.Interface, resource dynamic.ResourceInterface, obj *unstructured.Unstructured) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		name, uid := obj.GetName(), obj.GetUID()
		if obj.GetKind() == "CustomResourceDefinition" {
			plural, group, _ := strings.Cut(name, ".")
			gvr := schema.GroupVersionResource{Group: group, Version: "v1alpha1", Resource: plural}
			remaining, err := dyn.Resource(gvr).List(ctx, metav1.ListOptions{Limit: 1})
			if err != nil || len(remaining.Items) != 0 {
				t.Errorf("cannot confirm %s is empty for cleanup: %v", name, err)
				return
			}
		}
		if err := resource.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("delete %s %s: %v", obj.GetKind(), name, err)
			return
		}
		eventuallyFor(t, 90*time.Second, "removed "+name, func() bool {
			_, err := resource.Get(ctx, name, metav1.GetOptions{})
			return apierrors.IsNotFound(err)
		})
	})
}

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
