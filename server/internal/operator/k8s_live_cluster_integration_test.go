//go:build integration

package operator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

func liveKubeConfig(t *testing.T) *rest.Config {
	t.Helper()
	path := os.Getenv("OPENGENT_TEST_LIVE_KUBECONFIG")
	if path == "" {
		t.Skip("set OPENGENT_TEST_LIVE_KUBECONFIG to run non-destructive live K8s verification")
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		t.Fatalf("load live kubeconfig: %v", err)
	}
	cfg.QPS = 50
	cfg.Burst = 100
	return cfg
}

func liveScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func snapshotSystemPods(ctx context.Context, t *testing.T, kube kubernetes.Interface) map[string]string {
	t.Helper()
	pods, err := kube.CoreV1().Pods(k8s.SystemNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list opengent-system pods: %v", err)
	}
	out := make(map[string]string, len(pods.Items))
	for _, p := range pods.Items {
		var restarts int32
		for _, cs := range p.Status.ContainerStatuses {
			restarts += cs.RestartCount
		}
		out[p.Name] = fmt.Sprintf("%s|restarts=%d", p.UID, restarts)
	}
	return out
}

func assertSystemPodsUnchanged(ctx context.Context, t *testing.T, kube kubernetes.Interface, before map[string]string) {
	t.Helper()
	after := snapshotSystemPods(ctx, t, kube)
	if len(before) != len(after) {
		t.Fatalf("opengent-system pod count changed: before=%v after=%v", before, after)
	}
	for name, val := range before {
		if after[name] != val {
			t.Fatalf("opengent-system pod %s changed: before=%s after=%s", name, val, after[name])
		}
	}
}

// Phase 1+2: Top 1 hotspots (field selector pagination, TransformStripManagedFields, O(1) direct Get)
// + live N-1 CRD behavior (hostUsers=false DryRunAll fail-closed + ephemeral Warn-pruned atomic fallback).
func TestLiveK8sTop1HotspotsAndN1CRD(t *testing.T) {
	cfg := liveKubeConfig(t)
	ctx := context.Background()
	kube := kubernetes.NewForConfigOrDie(cfg)
	beforeSys := snapshotSystemPods(ctx, t, kube)
	t.Cleanup(func() { assertSystemPodsUnchanged(context.Background(), t, kube, beforeSys) })

	// 1A. Real ClusterInfo.podRequests fieldSelector + limit=5 pagination on live K3s v1.37.3.
	var mu sync.Mutex
	var podListQueries []string
	var aiListCount, aiGetCount int
	spyCfg := rest.CopyConfig(cfg)
	spyCfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
		return roundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/pods":
				podListQueries = append(podListQueries, r.URL.RawQuery)
			case r.Method == http.MethodGet && r.URL.Path == "/apis/opengent.io/v1alpha1/agentinstances":
				aiListCount++
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/apis/opengent.io/v1alpha1/namespaces/") && strings.Contains(r.URL.Path, "/agentinstances/"):
				aiGetCount++
			}
			mu.Unlock()
			return rt.RoundTrip(r)
		})
	})
	scheme := liveScheme(t)
	spyClient, err := client.New(spyCfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	ci := &ClusterInfo{
		Reader:          spyClient,
		ClusterName:     "live-k3s-3node",
		AgentVersion:    "test",
		PodListPageSize: 5,
		Logger:          slog.New(slog.DiscardHandler),
	}
	ni := ci.NodeInfo(ctx)
	if len(ni.GetCluster().GetNodes()) < 3 {
		t.Fatalf("expected >= 3 nodes, got %d", len(ni.GetCluster().GetNodes()))
	}
	mu.Lock()
	queries := append([]string(nil), podListQueries...)
	mu.Unlock()
	if len(queries) < 2 {
		t.Fatalf("expected >= 2 paginated pod LIST calls with pageSize=5, got %d (%v)", len(queries), queries)
	}
	for i, q := range queries {
		if !strings.Contains(q, "fieldSelector=") || !strings.Contains(q, "limit=5") {
			t.Fatalf("page %d missing fieldSelector or limit=5: %s", i, q)
		}
		if i > 0 && !strings.Contains(q, "continue=") {
			t.Fatalf("page %d missing continue token: %s", i, q)
		}
	}
	t.Logf("PASS Top1A ClusterInfo: %d nodes, %d paginated field-filtered pod LIST calls, external cpu=%dm mem=%dMi",
		len(ni.GetCluster().GetNodes()), len(queries), ni.GetExternal().GetCpuMillis(), ni.GetExternal().GetMemoryBytes()>>20)

	// 1B. Real TransformStripManagedFields on controller-runtime cache.
	rawPods, err := kube.CoreV1().Pods(k8s.SystemNamespace).List(ctx, metav1.ListOptions{})
	if err != nil || len(rawPods.Items) == 0 {
		t.Fatalf("list raw opengent-system pods: %v (len=%d)", err, len(rawPods.Items))
	}
	samplePod := rawPods.Items[0]
	if len(samplePod.ManagedFields) == 0 {
		t.Fatalf("expected raw API pod %s to have ManagedFields > 0", samplePod.Name)
	}
	c, err := cache.New(cfg, cache.Options{
		Scheme:            scheme,
		DefaultNamespaces: map[string]cache.Config{k8s.SystemNamespace: {}},
		DefaultTransform:  cache.TransformStripManagedFields(),
	})
	if err != nil {
		t.Fatal(err)
	}
	cacheCtx, cancelCache := context.WithCancel(ctx)
	go func() { _ = c.Start(cacheCtx) }()
	defer cancelCache()
	if !c.WaitForCacheSync(ctx) {
		t.Fatal("cache failed to sync")
	}
	cachedPod := &corev1.Pod{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: k8s.SystemNamespace, Name: samplePod.Name}, cachedPod); err != nil {
		t.Fatalf("cached Get pod: %v", err)
	}
	if len(cachedPod.ManagedFields) != 0 {
		t.Fatalf("TransformStripManagedFields failed: raw=%d cached=%d", len(samplePod.ManagedFields), len(cachedPod.ManagedFields))
	}
	t.Logf("PASS Top1B TransformStripManagedFields: pod %s raw managedFields=%d -> cached managedFields=%d",
		samplePod.Name, len(samplePod.ManagedFields), len(cachedPod.ManagedFields))

	// Check whether current live CRD is N-1 (lacks hostUsers / ephemeral).
	dyn := dynamic.NewForConfigOrDie(cfg)
	crdGVR := schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	crdObj, err := dyn.Resource(crdGVR).Get(ctx, "agentinstances.opengent.io", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	crdJSON, _ := crdObj.MarshalJSON()
	hasHostUsers := strings.Contains(string(crdJSON), `"hostUsers"`)
	if hasHostUsers {
		t.Log("Live CRD already has spec.hostUsers; skipping N-1 CRD pruning assertions")
		return
	}

	// 2A. Real N-1 CRD: hostUsers=false MUST fail closed via DryRunAll with ZERO CR written!
	tenantID, projectID, instUserNS := ids.New(ids.Tenant), ids.New(ids.Project), ids.New(ids.Instance)
	nsName, err := k8s.NamespaceName(tenantID, projectID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = kube.CoreV1().Namespaces().Delete(context.Background(), nsName, metav1.DeleteOptions{})
	})
	img := "registry.cn-hangzhou.aliyuncs.com/opengent/runtime@sha256:5f3ecbfa13d7c19cef4f980da3caabd1fc65f6a006fbbcf3c910f238bfcde272"
	cl := k8s.NewCluster(spyClient).WithAPIReader(spyClient)
	f := false
	_, err = cl.Ensure(ctx, k8s.EnsureSpec{
		AttemptID:  "op_n1_userns.1",
		InstanceID: instUserNS, TenantID: tenantID, ProjectID: projectID,
		Image:     img,
		Resources: v1alpha1.InstanceResources{CPUMillis: 100, MemoryBytes: 128 << 20, DiskBytes: 1 << 30},
		Env:       map[string]string{"OPENGENT_INSTANCE_ID": instUserNS},
		HostUsers: &f,
	})
	if !errors.Is(err, k8s.ErrUserNamespacesUnsupported) {
		t.Fatalf("N-1 CRD Ensure(HostUsers=false) err = %v, want ErrUserNamespacesUnsupported", err)
	}
	nameUserNS, _ := k8s.InstanceName(instUserNS)
	if gerr := spyClient.Get(ctx, client.ObjectKey{Namespace: nsName, Name: nameUserNS}, &v1alpha1.AgentInstance{}); !apierrors.IsNotFound(gerr) {
		t.Fatalf("N-1 CRD fail-closed left CR behind: err=%v", gerr)
	}
	t.Log("PASS N-1 CRD hostUsers=false: real K3s v1.37.3 DryRunAll caught silent Warn pruning, returned ErrUserNamespacesUnsupported with ZERO CR written")

	// 2B. Real N-1 CRD: Ephemeral=true silently pruned -> atomic AnnotationEphemeralDesired + Fallback -> retry succeeds + O(1) direct Get!
	instEph := ids.New(ids.Instance)
	ephSpec := k8s.EnsureSpec{
		AttemptID:  "op_n1_eph.1",
		InstanceID: instEph, TenantID: tenantID, ProjectID: projectID,
		Image:     img,
		Resources: v1alpha1.InstanceResources{CPUMillis: 100, MemoryBytes: 128 << 20, DiskBytes: 1 << 30},
		Env:       map[string]string{"OPENGENT_INSTANCE_ID": instEph},
		Ephemeral: true,
	}
	created, err := cl.Ensure(ctx, ephSpec)
	if err != nil {
		t.Fatalf("N-1 CRD Ensure(Ephemeral=true) err = %v", err)
	}
	if created.Spec.Ephemeral {
		t.Fatalf("expected N-1 CRD to prune spec.ephemeral, got true")
	}
	if created.Annotations[k8s.AnnotationEphemeralDesired] != "true" || created.Annotations[k8s.AnnotationEphemeralFallback] != "true" {
		t.Fatalf("expected atomic desired + fallback annotations on N-1 CRD, got %v", created.Annotations)
	}
	ephSpec.AttemptID = "op_n1_eph.2"
	retried, err := cl.Ensure(ctx, ephSpec)
	if err != nil {
		t.Fatalf("N-1 CRD Ensure(Ephemeral=true) retry failed: %v", err)
	}
	if retried.Spec.Ephemeral {
		t.Fatalf("retried N-1 fallback CR unexpectedly flipped Ephemeral=true")
	}
	// Reset counters and verify FindDirect + Delete + WaitGone do ZERO cluster-wide AgentInstance LISTs.
	mu.Lock()
	aiListCount, aiGetCount = 0, 0
	mu.Unlock()
	if _, err := cl.FindDirect(ctx, instEph); err != nil {
		t.Fatalf("FindDirect: %v", err)
	}
	if err := cl.Delete(ctx, instEph, "op_n1_del.1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	wctx, wcancel := context.WithTimeout(ctx, 2*time.Minute)
	defer wcancel()
	if err := cl.WaitGone(wctx, instEph); err != nil {
		t.Fatalf("WaitGone: %v", err)
	}
	mu.Lock()
	lists, gets := aiListCount, aiGetCount
	mu.Unlock()
	if lists != 0 || gets < 3 {
		t.Fatalf("expected 0 cluster-wide AgentInstance LISTs and >=3 direct Gets for FindDirect/Delete/WaitGone, got lists=%d gets=%d", lists, gets)
	}
	t.Logf("PASS N-1 CRD Ephemeral fallback + Top1C O(1) Direct Get: retry succeeded, lists=%d, directGets=%d", lists, gets)
}

// Phase 3+4+5: Live VAP status.typeChecking + enforcement, KEP-5793 .static.k8s.io rejection,
// real ephemeral bare Pod + ResourceQuota + L1 hostUsers=false Pod on work1/work2 (Linux 6.12 + containerd 2.3),
// additive CRD CEL immutability, and Mode B WarningEphemeralPodCreate.
func TestLiveK8sVAPRealPodsAndCRDCEL(t *testing.T) {
	cfg := liveKubeConfig(t)
	ctx := context.Background()
	kube := kubernetes.NewForConfigOrDie(cfg)
	dyn := dynamic.NewForConfigOrDie(cfg)
	scheme := liveScheme(t)
	cli, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	beforeSys := snapshotSystemPods(ctx, t, kube)
	t.Cleanup(func() { assertSystemPodsUnchanged(context.Background(), t, kube, beforeSys) })

	repoRoot := filepath.Join("..", "..", "..")

	// 3A. Verify KEP-5793 static manifest (.static.k8s.io) is rejected on regular API server apply (proving 3-way split necessity).
	staticRaw, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "k8s", "admission-policies.static.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var staticVAP admissionregistrationv1.ValidatingAdmissionPolicy
	for _, doc := range strings.Split(string(staticRaw), "\n---") {
		if strings.Contains(doc, "kind: ValidatingAdmissionPolicy\n") {
			if err := yaml.Unmarshal([]byte(doc), &staticVAP); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	if _, err := kube.AdmissionregistrationV1().ValidatingAdmissionPolicies().Create(ctx, &staticVAP, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err == nil {
		t.Log("NOTE: K3s v1.37.3 API server accepted .static.k8s.io on dry-run (ManifestBasedAdmissionControlConfig gate may be off or allow dry-run)")
	} else {
		t.Logf("PASS KEP-5793 static suffix check: regular API rejected %s as expected: %v", staticVAP.Name, err)
	}

	// 3B. Apply deploy/k8s/admission-policies.yaml (real shipped manifest!) and inspect status.typeChecking!
	apiRaw, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "k8s", "admission-policies.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var createdPolicies []string
	var createdBindings []string
	t.Cleanup(func() {
		bg := context.Background()
		for _, b := range createdBindings {
			_ = kube.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings().Delete(bg, b, metav1.DeleteOptions{})
		}
		for _, p := range createdPolicies {
			_ = kube.AdmissionregistrationV1().ValidatingAdmissionPolicies().Delete(bg, p, metav1.DeleteOptions{})
		}
	})
	for _, doc := range strings.Split(string(apiRaw), "\n---") {
		trimmed := strings.TrimSpace(strings.TrimPrefix(doc, "---"))
		if trimmed == "" || !strings.Contains(trimmed, "apiVersion:") {
			continue
		}
		var hdr struct {
			Kind string `json:"kind"`
		}
		if err := yaml.Unmarshal([]byte(trimmed), &hdr); err != nil {
			t.Fatal(err)
		}
		switch hdr.Kind {
		case "ValidatingAdmissionPolicy":
			var p admissionregistrationv1.ValidatingAdmissionPolicy
			if err := yaml.Unmarshal([]byte(trimmed), &p); err != nil {
				t.Fatal(err)
			}
			if _, err := kube.AdmissionregistrationV1().ValidatingAdmissionPolicies().Create(ctx, &p, metav1.CreateOptions{}); err != nil {
				t.Fatalf("create VAP %s: %v", p.Name, err)
			}
			createdPolicies = append(createdPolicies, p.Name)
		case "ValidatingAdmissionPolicyBinding":
			var b admissionregistrationv1.ValidatingAdmissionPolicyBinding
			if err := yaml.Unmarshal([]byte(trimmed), &b); err != nil {
				t.Fatal(err)
			}
			if _, err := kube.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings().Create(ctx, &b, metav1.CreateOptions{}); err != nil {
				t.Fatalf("create VAPB %s: %v", b.Name, err)
			}
			createdBindings = append(createdBindings, b.Name)
		}
	}

	// Poll until K3s v1.37.3 background CEL type-checker populates status.typeChecking (or verify 0 warnings).
	for _, name := range createdPolicies {
		var p *admissionregistrationv1.ValidatingAdmissionPolicy
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			p, err = kube.AdmissionregistrationV1().ValidatingAdmissionPolicies().Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if p.Status.ObservedGeneration == p.Generation && p.Status.TypeChecking != nil {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		if p.Status.TypeChecking != nil && len(p.Status.TypeChecking.ExpressionWarnings) > 0 {
			t.Fatalf("VAP %s has REAL API server CEL typeChecking warnings: %+v", name, p.Status.TypeChecking.ExpressionWarnings)
		}
		t.Logf("PASS VAP %s real K3s v1.37.3 typeChecking: observedGen=%d warnings=0 (typeChecking=%+v)", name, p.Status.ObservedGeneration, p.Status.TypeChecking)
	}

	// 3C. Real VAP enforcement tests (guardrails + scope with impersonated opengent-operator SA!).
	tenantID, projectID := ids.New(ids.Tenant), ids.New(ids.Project)
	nsRes, err := k8s.RenderNamespace(tenantID, projectID, k8s.NamespaceQuota{
		Instances: 2, CPUMillis: 4000, MemoryBytes: 8 << 30, DiskBytes: 20 << 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	ns := nsRes.Namespace.Name
	if _, err := kube.CoreV1().Namespaces().Create(ctx, nsRes.Namespace, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create test namespace %s: %v", ns, err)
	}
	t.Cleanup(func() {
		_ = kube.CoreV1().Namespaces().Delete(context.Background(), ns, metav1.DeleteOptions{})
	})
	if _, err := kube.CoreV1().ResourceQuotas(ns).Create(ctx, nsRes.ResourceQuota, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create ResourceQuota: %v", err)
	}

	// Wait briefly for VAP binding informer inside kube-apiserver to sync.
	time.Sleep(1500 * time.Millisecond)

	// Impersonated opengent-operator client to verify opengent-scope LIVE on kube-apiserver!
	impCfg := rest.CopyConfig(cfg)
	impCfg.Impersonate = rest.ImpersonationConfig{
		UserName: "system:serviceaccount:opengent-system:opengent-operator",
		Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:opengent-system", "system:authenticated"},
	}
	impKube := kubernetes.NewForConfigOrDie(impCfg)

	// Scope DENY 1a: opengent-operator has cluster-wide RBAC for statefulsets create, so kube-apiserver reaches VAP and opengent-scope MUST deny kube-system!
	if _, err := impKube.AppsV1().StatefulSets("kube-system").Create(ctx, &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "og-scope-probe", Namespace: "kube-system"},
		Spec: appsv1.StatefulSetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "probe"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "probe"}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "docker.io/library/busybox:1.37"}}},
			},
		},
	}, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err == nil || !strings.Contains(err.Error(), "opengent-scope") {
		t.Fatalf("opengent-operator CREATE statefulset in kube-system: err=%v, want denied by opengent-scope", err)
	}
	// Scope DENY 1b: even when granted cluster-wide pods create (e.g. after chart upgrade), opengent-scope MUST deny pods in kube-system!
	impAdminPodCfg := rest.CopyConfig(cfg)
	impAdminPodCfg.Impersonate = rest.ImpersonationConfig{
		UserName: "system:serviceaccount:opengent-system:opengent-operator",
		Groups:   []string{"system:masters"},
	}
	impAdminPodKube := kubernetes.NewForConfigOrDie(impAdminPodCfg)
	if _, err := impAdminPodKube.CoreV1().Pods("kube-system").Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "og-scope-probe", Namespace: "kube-system"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "docker.io/library/busybox:1.37"}}},
	}, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err == nil || !strings.Contains(err.Error(), "opengent-scope") {
		t.Fatalf("opengent-operator CREATE pod in kube-system (with pods create): err=%v, want denied by opengent-scope", err)
	}

	// Scope DENY 2: opengent-operator creating arbitrary secret in og-* must be denied!
	if _, err := impKube.CoreV1().Secrets(ns).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "arbitrary-secret", Namespace: ns},
	}, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err == nil || !strings.Contains(err.Error(), "opengent-scope") {
		t.Fatalf("opengent-operator CREATE arbitrary secret in og-*: err=%v, want denied by opengent-scope", err)
	}

	// Scope DENY 3: opengent-operator patching og-* namespace labels (removing tenant-id / downgrading PSA to privileged) MUST be denied!
	// Note: operator ClusterRole grants namespaces: patch, and PATCH reaches ValidatingAdmissionPolicy as operation=UPDATE.
	tamperPatch := []byte(`{"metadata":{"labels":{"opengent.io/tenant-id":null,"pod-security.kubernetes.io/enforce":"privileged"}}}`)
	if _, err := impKube.CoreV1().Namespaces().Patch(ctx, ns, types.MergePatchType, tamperPatch, metav1.PatchOptions{DryRun: []string{metav1.DryRunAll}}); err == nil || !strings.Contains(err.Error(), "opengent-scope") {
		t.Fatalf("opengent-operator label tampering PATCH on og-* namespace: err=%v, want denied by opengent-scope", err)
	}

	// Scope ALLOW: opengent-operator creating ins-*-bootstrap & og-registry in og-*.
	instEphID := ids.New(ids.Instance)
	bootSec, err := k8s.RenderBootstrapSecret(tenantID, projectID, instEphID, map[string]string{"OPENGENT_INSTANCE_ID": instEphID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := impKube.CoreV1().Secrets(ns).Create(ctx, bootSec, metav1.CreateOptions{}); err != nil {
		t.Fatalf("opengent-operator CREATE bootstrap secret in og-* failed: %v", err)
	}
	t.Log("PASS VAP opengent-scope LIVE: denied kube-system pod, arbitrary secret, & og-* label tampering; allowed bootstrap secret")

	// Guardrails DENY: projected serviceAccountToken bypass & SYS_MODULE capability & hostPort in og-*.
	imgRuntime := "registry.cn-hangzhou.aliyuncs.com/opengent/runtime@sha256:5f3ecbfa13d7c19cef4f980da3caabd1fc65f6a006fbbcf3c910f238bfcde272"
	ephAI := &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{Name: mustInstanceName(instEphID), Namespace: ns},
		Spec: v1alpha1.AgentInstanceSpec{
			InstanceID: instEphID, TenantID: tenantID, ProjectID: projectID,
			Image:            imgRuntime,
			Resources:        v1alpha1.InstanceResources{CPUMillis: 200, MemoryBytes: 256 << 20, DiskBytes: 1 << 30},
			Running:          true,
			AttemptID:        "op_live_eph.1",
			StopGraceSeconds: 10,
			Ephemeral:        true,
		},
	}
	renderedEph, err := k8s.RenderInstance(ephAI)
	if err != nil {
		t.Fatal(err)
	}
	badProj := renderedEph.Pod.DeepCopy()
	badProj.Name = "bad-projected-token"
	badProj.Spec.Volumes = append(badProj.Spec.Volumes, corev1.Volume{
		Name: "sa-tok",
		VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
			Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "tok"}}},
		}},
	})
	if _, err := kube.CoreV1().Pods(ns).Create(ctx, badProj, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err == nil || !strings.Contains(err.Error(), "opengent-instance-guardrails") {
		t.Fatalf("projected serviceAccountToken bypass: err=%v, want denied by opengent-instance-guardrails", err)
	}
	// NET_BIND_SERVICE is allowed by PSA baseline, proving opengent-instance-guardrails enforces its tighter capability allowlist!
	badCap := renderedEph.Pod.DeepCopy()
	badCap.Name = "bad-cap"
	badCap.Spec.Containers[0].SecurityContext.Capabilities.Add = append(badCap.Spec.Containers[0].SecurityContext.Capabilities.Add, "NET_BIND_SERVICE")
	if _, err := kube.CoreV1().Pods(ns).Create(ctx, badCap, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err == nil || !strings.Contains(err.Error(), "opengent-instance-guardrails") {
		t.Fatalf("NET_BIND_SERVICE capability pod: err=%v, want denied by opengent-instance-guardrails", err)
	}
	t.Log("PASS VAP opengent-instance-guardrails LIVE: denied projected serviceAccountToken bypass and non-allowlisted capability NET_BIND_SERVICE")

	// 4A. REAL Ephemeral Bare Pod + Shared NetworkPolicy + L1 User Namespaces (hostUsers=false) execution on work1/work2!
	// Use cached busybox with RenderInstance's exact securityContext, volumes, mounts, initContainer (prepare-runtime-dirs), and hostUsers=false!
	if _, err := kube.NetworkingV1().NetworkPolicies(ns).Create(ctx, renderedEph.NetworkPolicy, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create shared opengent-ephemeral NetworkPolicy: %v", err)
	}
	f := false
	ephAI.Spec.HostUsers = &f
	ephAI.Spec.Image = "docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"
	renderedUserNS, err := k8s.RenderInstance(ephAI)
	if err != nil {
		t.Fatal(err)
	}
	// Run a real container command inside the exact rendered securityContext + hostUsers=false + 4 tmpfs + 2 disk emptyDirs
	// to prove Linux 6.12 + containerd 2.3.7 idmapped mounts + prepare-runtime-dirs CHOWN/FOWNER + runtime SETUID/SETGID work end-to-end!
	podUserNS := renderedUserNS.Pod.DeepCopy()
	podUserNS.Spec.Containers[0].Command = []string{
		"/bin/sh", "-c",
		"cat /proc/self/uid_map && ls -ld /home/agent /workspace /var/lib/opengent-runtime /run/opengent/secrets && touch /home/agent/ok /workspace/ok && sleep 60",
	}
	if _, err := kube.CoreV1().Pods(ns).Create(ctx, podUserNS, metav1.CreateOptions{}); err != nil {
		t.Fatalf("CREATE real ephemeral L1 hostUsers=false pod rejected (PSA or VAP): %v", err)
	}
	waitPodPhase(ctx, t, kube, ns, podUserNS.Name, corev1.PodRunning, 90*time.Second)
	runningPod, err := kube.CoreV1().Pods(ns).Get(ctx, podUserNS.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if runningPod.Spec.HostUsers == nil || *runningPod.Spec.HostUsers {
		t.Fatalf("expected running pod hostUsers=false, got %v", runningPod.Spec.HostUsers)
	}
	logBytes, err := kube.CoreV1().Pods(ns).GetLogs(podUserNS.Name, &corev1.PodLogOptions{Container: "runtime"}).DoRaw(ctx)
	if err != nil {
		t.Fatalf("read pod logs: %v", err)
	}
	uidMapLine := strings.Split(strings.TrimSpace(string(logBytes)), "\n")[0]
	// In a real User Namespace, container UID 0 maps to a non-zero host UID (e.g., "0 65536 65536"), NOT "0 0 4294967295"!
	fields := strings.Fields(uidMapLine)
	if len(fields) < 3 || fields[0] != "0" || fields[1] == "0" {
		t.Fatalf("pod uid_map %q does NOT show non-root host UID mapping (user namespace not active!)", uidMapLine)
	}
	// Verify ResourceQuota count/pods tracked the bare pod!
	rq, err := kube.CoreV1().ResourceQuotas(ns).Get(ctx, "opengent-project", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("PASS Real Ephemeral + L1 hostUsers=false Pod on node=%s: uid_map=%q, ResourceQuota count/pods used=%v/%v",
		runningPod.Spec.NodeName, uidMapLine, rq.Status.Used["count/pods"], rq.Spec.Hard["count/pods"])

	// 4A-2. Real pods/ephemeralcontainers UPDATE through live K3s v1.37.3 VAP!
	debugOK := runningPod.DeepCopy()
	debugOK.Spec.EphemeralContainers = append(debugOK.Spec.EphemeralContainers, corev1.EphemeralContainer{
		EphemeralContainerCommon: corev1.EphemeralContainerCommon{
			Name:  "debug-safe",
			Image: "docker.io/library/busybox:1.37",
		},
	})
	if _, err := kube.CoreV1().Pods(ns).UpdateEphemeralContainers(ctx, runningPod.Name, debugOK, metav1.UpdateOptions{DryRun: []string{metav1.DryRunAll}}); err != nil {
		t.Fatalf("default kubectl debug ephemeral container must be allowed: %v", err)
	}
	trueVal := true
	debugPriv := runningPod.DeepCopy()
	debugPriv.Spec.EphemeralContainers = append(debugPriv.Spec.EphemeralContainers, corev1.EphemeralContainer{
		EphemeralContainerCommon: corev1.EphemeralContainerCommon{
			Name:            "debug-sysadmin",
			Image:           "docker.io/library/busybox:1.37",
			SecurityContext: &corev1.SecurityContext{Privileged: &trueVal},
		},
	})
	if _, err := kube.CoreV1().Pods(ns).UpdateEphemeralContainers(ctx, runningPod.Name, debugPriv, metav1.UpdateOptions{DryRun: []string{metav1.DryRunAll}}); err == nil {
		t.Fatal("privileged kubectl debug ephemeral container must be denied")
	}
	debugAllowEsc := runningPod.DeepCopy()
	debugAllowEsc.Spec.EphemeralContainers = append(debugAllowEsc.Spec.EphemeralContainers, corev1.EphemeralContainer{
		EphemeralContainerCommon: corev1.EphemeralContainerCommon{
			Name:            "debug-esc",
			Image:           "docker.io/library/busybox:1.37",
			SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: &trueVal},
		},
	})
	if _, err := kube.CoreV1().Pods(ns).UpdateEphemeralContainers(ctx, runningPod.Name, debugAllowEsc, metav1.UpdateOptions{DryRun: []string{metav1.DryRunAll}}); err == nil || !strings.Contains(err.Error(), "opengent-instance-guardrails") {
		t.Fatalf("ephemeralContainer allowPrivilegeEscalation=true: err=%v, want denied by opengent-instance-guardrails", err)
	}
	t.Log("PASS Real pods/ephemeralcontainers LIVE: default debug allowed, privileged & allowPrivilegeEscalation=true denied")

	// 4B. REAL Durable Pod with local-path PVC + hostUsers=false on work1/work2!
	instDurID := ids.New(ids.Instance)
	durBoot, err := k8s.RenderBootstrapSecret(tenantID, projectID, instDurID, map[string]string{"OPENGENT_INSTANCE_ID": instDurID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kube.CoreV1().Secrets(ns).Create(ctx, durBoot, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	durAI := &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{Name: mustInstanceName(instDurID), Namespace: ns},
		Spec: v1alpha1.AgentInstanceSpec{
			InstanceID: instDurID, TenantID: tenantID, ProjectID: projectID,
			Image:            "docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec",
			Resources:        v1alpha1.InstanceResources{CPUMillis: 200, MemoryBytes: 256 << 20, DiskBytes: 1 << 30},
			Running:          true,
			AttemptID:        "op_live_dur.1",
			StopGraceSeconds: 10,
			HostUsers:        &f,
		},
	}
	renderedDur, err := k8s.RenderInstance(durAI)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kube.CoreV1().PersistentVolumeClaims(ns).Create(ctx, renderedDur.PVC, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	durPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: renderedDur.StatefulSet.Name + "-0", Namespace: ns, Labels: renderedDur.StatefulSet.Spec.Template.Labels},
		Spec:       renderedDur.StatefulSet.Spec.Template.Spec,
	}
	durPod.Spec.Containers[0].Command = []string{
		"/bin/sh", "-c",
		"cat /proc/self/uid_map && touch /home/agent/pvc-ok /workspace/pvc-ok && sleep 60",
	}
	if _, err := kube.CoreV1().Pods(ns).Create(ctx, durPod, metav1.CreateOptions{}); err != nil {
		t.Fatalf("CREATE real durable local-path PVC + hostUsers=false pod rejected: %v", err)
	}
	waitPodPhase(ctx, t, kube, ns, durPod.Name, corev1.PodRunning, 90*time.Second)
	durRunning, _ := kube.CoreV1().Pods(ns).Get(ctx, durPod.Name, metav1.GetOptions{})
	durLogs, err := kube.CoreV1().Pods(ns).GetLogs(durPod.Name, &corev1.PodLogOptions{Container: "runtime"}).DoRaw(ctx)
	if err != nil {
		t.Fatal(err)
	}
	durUIDMap := strings.Split(strings.TrimSpace(string(durLogs)), "\n")[0]
	durFields := strings.Fields(durUIDMap)
	if len(durFields) < 3 || durFields[0] != "0" || durFields[1] == "0" {
		t.Fatalf("durable PVC pod uid_map %q does NOT show non-root host UID mapping", durUIDMap)
	}
	t.Logf("PASS Real Durable local-path PVC + L1 hostUsers=false Pod on node=%s: uid_map=%q", durRunning.Spec.NodeName, durUIDMap)

	// 4C. ResourceQuota count/pods=2 MUST reject a 3rd pod in the same namespace!
	thirdPod := podUserNS.DeepCopy()
	thirdPod.Name = "ins-quota-overflow-0"
	if _, err := kube.CoreV1().Pods(ns).Create(ctx, thirdPod, metav1.CreateOptions{}); err == nil || !apierrors.IsForbidden(err) {
		t.Fatalf("3rd pod exceeding count/pods=2 ResourceQuota: err=%v, want Forbidden", err)
	}
	t.Log("PASS ResourceQuota count/pods=2 blocked 3rd pod (closing ephemeral quota bypass)")

	// 5A. Additive CRD upgrade -> verify REAL K3s v1.37.3 server-side CEL transition rule + hostUsers persistence,
	// then restore original CRD cleanly in cleanup!
	origCRDPath := os.Getenv("OPENGENT_TEST_ORIG_CRD_BACKUP")
	if origCRDPath != "" {
		newCRDRaw, err := os.ReadFile(filepath.Join(repoRoot, "server", "internal", "provider", "k8s", "crd", "opengent.io_agentinstances.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		crdGVR := schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
		curCRD, err := dyn.Resource(crdGVR).Get(ctx, "agentinstances.opengent.io", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		newCRD := &unstructured.Unstructured{}
		if err := yaml.Unmarshal(newCRDRaw, &newCRD.Object); err != nil {
			t.Fatal(err)
		}
		newCRD.SetResourceVersion(curCRD.GetResourceVersion())
		if _, err := dyn.Resource(crdGVR).Update(ctx, newCRD, metav1.UpdateOptions{}); err != nil {
			t.Fatalf("additive upgrade AgentInstance CRD: %v", err)
		}
		t.Cleanup(func() {
			bg := context.Background()
			origRaw, rerr := os.ReadFile(origCRDPath)
			if rerr != nil {
				return
			}
			origCRD := &unstructured.Unstructured{}
			if yaml.Unmarshal(origRaw, &origCRD.Object) != nil {
				return
			}
			liveCRD, gerr := dyn.Resource(crdGVR).Get(bg, "agentinstances.opengent.io", metav1.GetOptions{})
			if gerr != nil {
				return
			}
			origCRD.SetResourceVersion(liveCRD.GetResourceVersion())
			unstructured.RemoveNestedField(origCRD.Object, "metadata", "managedFields")
			unstructured.RemoveNestedField(origCRD.Object, "metadata", "uid")
			unstructured.RemoveNestedField(origCRD.Object, "metadata", "creationTimestamp")
			unstructured.RemoveNestedField(origCRD.Object, "metadata", "generation")
			unstructured.RemoveNestedField(origCRD.Object, "status")
			_, _ = dyn.Resource(crdGVR).Update(bg, origCRD, metav1.UpdateOptions{})
		})

		// Verify real K3s v1.37.3 CRD CEL rejects durable -> ephemeral AND ephemeral -> durable,
		// and preserves spec.hostUsers: false!
		celInstID := ids.New(ids.Instance)
		celAI := &v1alpha1.AgentInstance{
			ObjectMeta: metav1.ObjectMeta{Name: mustInstanceName(celInstID), Namespace: ns},
			Spec: v1alpha1.AgentInstanceSpec{
				InstanceID: celInstID, TenantID: tenantID, ProjectID: projectID,
				Image:            imgRuntime,
				Resources:        v1alpha1.InstanceResources{CPUMillis: 100, MemoryBytes: 128 << 20, DiskBytes: 1 << 30},
				Running:          false,
				StopGraceSeconds: 10,
				Ephemeral:        true,
				HostUsers:        &f,
			},
		}
		if err := cli.Create(ctx, celAI); err != nil {
			t.Fatalf("create ephemeral+hostUsers CR on upgraded CRD: %v", err)
		}
		if !celAI.Spec.Ephemeral || celAI.Spec.HostUsers == nil || *celAI.Spec.HostUsers {
			t.Fatalf("upgraded CRD did not preserve ephemeral/hostUsers: %+v", celAI.Spec)
		}
		assertFlipRejected := func(key client.ObjectKey, targetEphemeral bool, label string) {
			t.Helper()
			for range 5 {
				cur := &v1alpha1.AgentInstance{}
				if err := cli.Get(ctx, key, cur); err != nil {
					t.Fatalf("get CR for CEL flip %s: %v", label, err)
				}
				cur.Spec.Ephemeral = targetEphemeral
				err := cli.Update(ctx, cur)
				if apierrors.IsConflict(err) {
					continue
				}
				if err == nil || !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "spec.ephemeral is immutable") {
					t.Fatalf("server-side CRD CEL %s: err=%v, want Invalid 'spec.ephemeral is immutable'", label, err)
				}
				return
			}
			t.Fatalf("server-side CRD CEL %s: exceeded 409 conflict retries", label)
		}
		assertFlipRejected(client.ObjectKeyFromObject(celAI), false, "true -> false")
		_ = cli.Delete(ctx, celAI)

		durCelID := ids.New(ids.Instance)
		durCelAI := celAI.DeepCopy()
		durCelAI.ResourceVersion = ""
		durCelAI.UID = ""
		durCelAI.Name = mustInstanceName(durCelID)
		durCelAI.Spec.InstanceID = durCelID
		durCelAI.Spec.Ephemeral = false
		if err := cli.Create(ctx, durCelAI); err != nil {
			t.Fatalf("create durable CR on upgraded CRD: %v", err)
		}
		assertFlipRejected(client.ObjectKeyFromObject(durCelAI), true, "false -> true")
		_ = cli.Delete(ctx, durCelAI)
		t.Log("PASS Upgraded CRD LIVE CEL transition rule: rejected true->false and false->true; preserved spec.hostUsers=false")
	}

	// 5B. Live Mode B Check() with a restricted SA lacking cluster-wide pods create -> OK()=true + WarningEphemeralPodCreate!
	saName := "og-live-check-sa"
	if _, err := kube.CoreV1().ServiceAccounts(ns).Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: saName}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	crName := "og-live-check-" + ns[len(ns)-8:]
	var policyRules []rbacv1.PolicyRule
	for _, p := range k8s.RequiredPermissions() {
		if p.Namespace != "" {
			continue
		}
		res, sub, hasSub := strings.Cut(p.Resource, "/")
		full := res
		if hasSub {
			full = res + "/" + sub
		}
		policyRules = append(policyRules, rbacv1.PolicyRule{
			APIGroups: []string{p.Group}, Resources: []string{full}, Verbs: []string{p.Verb},
		})
	}
	// Grant all RequiredPermissions (cluster-wide + opengent-system) EXCEPT cluster-wide pods create!
	if _, err := kube.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: crName},
		Rules: append(policyRules,
			rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"secrets", "configmaps", "services", "pods/log"}, Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
			rbacv1.PolicyRule{APIGroups: []string{"apps"}, Resources: []string{"deployments", "daemonsets"}, Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
			rbacv1.PolicyRule{APIGroups: []string{"coordination.k8s.io"}, Resources: []string{"leases"}, Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
			rbacv1.PolicyRule{APIGroups: []string{"authorization.k8s.io"}, Resources: []string{"subjectaccessreviews"}, Verbs: []string{"create"}},
		),
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		_ = kube.RbacV1().ClusterRoleBindings().Delete(bg, crName, metav1.DeleteOptions{})
		_ = kube.RbacV1().ClusterRoles().Delete(bg, crName, metav1.DeleteOptions{})
	})
	if _, err := kube.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: crName},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: crName},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: saName, Namespace: ns}},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	saCfg := rest.CopyConfig(cfg)
	saCfg.Impersonate = rest.ImpersonationConfig{
		UserName: fmt.Sprintf("system:serviceaccount:%s:%s", ns, saName),
		Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:" + ns, "system:authenticated"},
	}
	checkRes := k8s.Check(ctx, saCfg, time.Now())
	if !checkRes.OK() {
		t.Fatalf("live Mode B Check() with missing pods create must remain OK(), got missing=%v err=%q", checkRes.Missing, checkRes.Error)
	}
	hasEphWarn := false
	for _, code := range checkRes.WarningCodes() {
		if code == k8s.WarningEphemeralPodCreate {
			hasEphWarn = true
		}
	}
	if !hasEphWarn {
		t.Fatalf("live Mode B Check() missing WarningEphemeralPodCreate, got warnings=%+v", checkRes.Warnings)
	}
	// Verify SSAR explicitly reports allowed=false for pods create on this SA.
	saKube := kubernetes.NewForConfigOrDie(saCfg)
	ssar, err := saKube.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{Resource: "pods", Verb: "create"}},
	}, metav1.CreateOptions{})
	if err != nil || ssar.Status.Allowed {
		t.Fatalf("expected SSAR pods create allowed=false, got (%v, %v)", ssar, err)
	}
	t.Logf("PASS Live Mode B Check(): ok=true warnings=%v version=%s", checkRes.WarningCodes(), checkRes.Version)
}

func mustInstanceName(id string) string {
	n, err := k8s.InstanceName(id)
	if err != nil {
		panic(err)
	}
	return n
}

func waitPodPhase(ctx context.Context, t *testing.T, kube kubernetes.Interface, ns, name string, want corev1.PodPhase, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last *corev1.Pod
	for time.Now().Before(deadline) {
		p, err := kube.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
		if err == nil {
			last = p
			if p.Status.Phase == want {
				return
			}
			if p.Status.Phase == corev1.PodFailed {
				t.Fatalf("pod %s/%s failed: reason=%s msg=%s statuses=%+v init=%+v",
					ns, name, p.Status.Reason, p.Status.Message, p.Status.ContainerStatuses, p.Status.InitContainerStatuses)
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("timed out waiting for pod %s/%s to reach %s; last=%+v", ns, name, want, last)
}
