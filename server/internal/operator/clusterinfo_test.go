package operator

import (
	"context"
	"log/slog"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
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
