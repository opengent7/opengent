package operator

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/opengent7/opengent/server/internal/provider/k8s"
)

func TestClusterInfoReportsPodRequests(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	node := func(name string, ready bool) *corev1.Node {
		status := corev1.ConditionFalse
		if ready {
			status = corev1.ConditionTrue
		}
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Status: corev1.NodeStatus{
				Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi")},
				Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: status}},
			},
		}
	}
	req := func(cpu, mem string) corev1.ResourceRequirements {
		return corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(mem)}}
	}
	always := corev1.ContainerRestartPolicyAlways
	pod := func(name, nodeName string, labels map[string]string, phase corev1.PodPhase, spec corev1.PodSpec) *corev1.Pod {
		spec.NodeName = nodeName
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: labels}, Spec: spec, Status: corev1.PodStatus{Phase: phase}}
	}
	instance := map[string]string{k8s.LabelManagedBy: k8s.ManagedBy, k8s.LabelInstance: "ins_a"}
	objs := []client.Object{
		node("a", true), node("b", false),
		pod("inst", "a", instance, corev1.PodRunning, corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: req("1", "2Gi")}}}),
		pod("db", "a", nil, corev1.PodRunning, corev1.PodSpec{
			InitContainers: []corev1.Container{
				{Name: "sidecar", RestartPolicy: &always, Resources: req("250m", "256Mi")},
				{Name: "migrate", Resources: req("1500m", "512Mi")},
			},
			Containers: []corev1.Container{{Name: "c", Resources: req("500m", "1Gi")}},
			Overhead:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("64Mi")},
		}),
		pod("podlevel", "a", nil, corev1.PodRunning, corev1.PodSpec{
			Resources: &corev1.ResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse("400m"), corev1.ResourceMemory: resource.MustParse("64Mi"),
			}},
			Containers: []corev1.Container{{Name: "c", Resources: req("100m", "128Mi")}},
		}),
		pod("done", "a", nil, corev1.PodSucceeded, corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: req("2", "2Gi")}}}),
		pod("pending", "", nil, corev1.PodPending, corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: req("2", "2Gi")}}}),
		pod("other", "b", nil, corev1.PodRunning, corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: req("1", "1Gi")}}}),
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	n := (&ClusterInfo{Reader: c, Logger: slog.New(slog.DiscardHandler)}).NodeInfo(context.Background())
	const mi = int64(1 << 20)
	if got := n.GetExternal(); got.GetCpuMillis() != 2250 || got.GetMemoryBytes() != (1344+128)*mi {
		t.Fatalf("external = %v", got)
	}
	for _, cn := range n.GetCluster().GetNodes() {
		switch cn.GetName() {
		case "a":
			if cn.GetRequested().GetCpuMillis() != 3250 || cn.GetRequested().GetMemoryBytes() != (2048+1344+128)*mi {
				t.Fatalf("node a requested = %v", cn.GetRequested())
			}
		case "b":
			if cn.GetRequested().GetCpuMillis() != 1000 {
				t.Fatalf("node b requested = %v", cn.GetRequested())
			}
		}
	}
}

func TestClusterInfoReportsReadyNodeArchitectures(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	node := func(name, arch, kernel string, ready bool) *corev1.Node {
		status := corev1.ConditionFalse
		if ready {
			status = corev1.ConditionTrue
		}
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Status: corev1.NodeStatus{
				NodeInfo:    corev1.NodeSystemInfo{Architecture: arch, KernelVersion: kernel},
				Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi")},
				Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: status}},
			},
		}
	}

	t.Run("mixed-arch ready cluster reports sorted distinct architectures", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			node("arm-1", "arm64", "6.8.0-arm", true),
			node("amd-1", "amd64", "6.8.0-amd", true),
		).Build()
		n := (&ClusterInfo{Reader: c, Logger: slog.New(slog.DiscardHandler)}).NodeInfo(context.Background())
		if n.GetArch() != "amd64,arm64" {
			t.Fatalf("arch = %q, want amd64,arm64", n.GetArch())
		}
	})

	t.Run("not-ready first node does not mask ready node architecture", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			node("arm-down", "arm64", "6.1.0-down", false),
			node("amd-ready", "amd64", "6.8.0-ready", true),
		).Build()
		n := (&ClusterInfo{Reader: c, Logger: slog.New(slog.DiscardHandler)}).NodeInfo(context.Background())
		if n.GetArch() != "amd64" || n.GetKernel() != "6.8.0-ready" {
			t.Fatalf("arch=%q kernel=%q, want amd64 / 6.8.0-ready", n.GetArch(), n.GetKernel())
		}
	})
}

func TestClusterInfoPodRequestsUsesFieldSelectorPaginationAndExpiredRetry(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	req := func(cpu, mem string) corev1.ResourceRequirements {
		return corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(mem)}}
	}
	p1 := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "p1", Namespace: "ns"},
		Spec:       corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "c", Resources: req("500m", "256Mi")}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	p2 := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "p2", Namespace: "ns"},
		Spec:       corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "c", Resources: req("750m", "512Mi")}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}

	var mu sync.Mutex
	var fieldSelectors []string
	var limits []string
	expiredOnce := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/pods" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		mu.Lock()
		fieldSelectors = append(fieldSelectors, q.Get("fieldSelector"))
		limits = append(limits, q.Get("limit"))
		cont := q.Get("continue")
		switch cont {
		case "":
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(&corev1.PodList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
				ListMeta: metav1.ListMeta{Continue: "tok-page-2"},
				Items:    []corev1.Pod{p1},
			})
		case "tok-page-2":
			if !expiredOnce {
				expiredOnce = true
				mu.Unlock()
				w.WriteHeader(http.StatusGone)
				st := apierrors.NewResourceExpired("continue token expired").ErrStatus
				st.APIVersion, st.Kind = "v1", "Status"
				_ = json.NewEncoder(w).Encode(&st)
				return
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(&corev1.PodList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
				Items:    []corev1.Pod{p2},
			})
		default:
			mu.Unlock()
			http.Error(w, "unexpected continue", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{corev1.SchemeGroupVersion})
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Pod"), meta.RESTScopeNamespace)
	cli, err := client.New(&rest.Config{Host: srv.URL}, client.Options{Scheme: scheme, Mapper: mapper})
	if err != nil {
		t.Fatal(err)
	}
	ci := &ClusterInfo{Reader: cli, PodListPageSize: 1, Logger: slog.New(slog.DiscardHandler)}
	requested, external, ok := ci.podRequests(context.Background())
	if !ok {
		t.Fatal("expected podRequests ok=true after 410 retry")
	}

	const mi = int64(1 << 20)
	if got := requested["n1"]; got == nil || got.GetCpuMillis() != 1250 || got.GetMemoryBytes() != 768*mi {
		t.Fatalf("requested[n1] = %v, want 1250m / 768Mi (no double-count after 410 retry)", got)
	}
	if got := external["n1"]; got == nil || got.GetCpuMillis() != 1250 || got.GetMemoryBytes() != 768*mi {
		t.Fatalf("external[n1] = %v, want 1250m / 768Mi", got)
	}
	if len(fieldSelectors) != 4 {
		t.Fatalf("expected 4 paginated requests (page1, 410 page2, retry page1, page2), got %d", len(fieldSelectors))
	}
	wantFS := activePodsFieldSelector.String()
	for i, fs := range fieldSelectors {
		if fs != wantFS || limits[i] != "1" {
			t.Fatalf("req %d: fieldSelector=%q limit=%q, want %q / 1", i, fs, limits[i], wantFS)
		}
	}
}

func TestClusterInfoPodRequestsMidPaginationFailureUsesConservativeOrLastGoodSnapshot(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	req := func(cpu, mem string) corev1.ResourceRequirements {
		return corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(mem)}}
	}
	nodeObj := corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "n1"},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi")},
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
	p1 := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "p1", Namespace: "ns"},
		Spec:       corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "c", Resources: req("500m", "256Mi")}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	p2 := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "p2", Namespace: "ns"},
		Spec:       corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "c", Resources: req("1500m", "768Mi")}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}

	var mu sync.Mutex
	failPage2 := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/nodes":
			_ = json.NewEncoder(w).Encode(&corev1.NodeList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "NodeList"},
				Items:    []corev1.Node{nodeObj},
			})
		case "/api/v1/pods":
			switch r.URL.Query().Get("continue") {
			case "":
				_ = json.NewEncoder(w).Encode(&corev1.PodList{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
					ListMeta: metav1.ListMeta{Continue: "p2"},
					Items:    []corev1.Pod{p1},
				})
			case "p2":
				mu.Lock()
				fail := failPage2
				mu.Unlock()
				if fail {
					w.WriteHeader(http.StatusInternalServerError)
					st := apierrors.NewInternalError(apierrors.NewServiceUnavailable("boom")).ErrStatus
					st.APIVersion, st.Kind = "v1", "Status"
					_ = json.NewEncoder(w).Encode(&st)
					return
				}
				_ = json.NewEncoder(w).Encode(&corev1.PodList{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
					Items:    []corev1.Pod{p2},
				})
			}
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "List", "items": []any{}})
		}
	}))
	defer srv.Close()

	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{corev1.SchemeGroupVersion})
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Node"), meta.RESTScopeRoot)
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Pod"), meta.RESTScopeNamespace)
	cli, err := client.New(&rest.Config{Host: srv.URL}, client.Options{Scheme: scheme, Mapper: mapper})
	if err != nil {
		t.Fatal(err)
	}
	ci := &ClusterInfo{Reader: cli, PodListPageSize: 1, Logger: slog.New(slog.DiscardHandler)}

	// 1. First collection fails mid-pagination -> conservative capacity (full allocatable reported as requested/external, NOT partial 500m).
	first := ci.NodeInfo(context.Background())
	if first.GetExternal().GetCpuMillis() != 4000 || first.GetCluster().GetNodes()[0].GetRequested().GetCpuMillis() != 4000 {
		t.Fatalf("first mid-page failure must report conservative full requested/external (4000m), got external=%v nodeReq=%v",
			first.GetExternal(), first.GetCluster().GetNodes()[0].GetRequested())
	}

	// 2. Full collection succeeds -> 2000m / 1024Mi saved as last-good snapshot.
	mu.Lock()
	failPage2 = false
	mu.Unlock()
	good := ci.NodeInfo(context.Background())
	if good.GetExternal().GetCpuMillis() != 2000 || good.GetCluster().GetNodes()[0].GetRequested().GetCpuMillis() != 2000 {
		t.Fatalf("full collection external=%v nodeReq=%v, want 2000m",
			good.GetExternal(), good.GetCluster().GetNodes()[0].GetRequested())
	}

	// 3. Subsequent mid-pagination failure reuses last-good full snapshot (2000m), NOT partial page 1 (500m).
	mu.Lock()
	failPage2 = true
	mu.Unlock()
	fallback := ci.NodeInfo(context.Background())
	if fallback.GetExternal().GetCpuMillis() != 2000 || fallback.GetCluster().GetNodes()[0].GetRequested().GetCpuMillis() != 2000 {
		t.Fatalf("subsequent mid-page failure must reuse last-good snapshot (2000m), got external=%v nodeReq=%v",
			fallback.GetExternal(), fallback.GetCluster().GetNodes()[0].GetRequested())
	}
}
