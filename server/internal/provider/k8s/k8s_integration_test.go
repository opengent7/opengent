//go:build integration

package k8s

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/yaml"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

var (
	crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	aiGVR  = schema.GroupVersionResource{Group: "opengent.io", Version: "v1alpha1", Resource: "agentinstances"}
)

// 需设置 OPENGENT_TEST_KUBECONTEXT 在真实集群运行。
func TestRenderedResourcesOnARealAPIServer(t *testing.T) {
	cfg := testClusterConfig(t)
	kube := kubernetes.NewForConfigOrDie(cfg)
	dyn := dynamic.NewForConfigOrDie(cfg)
	ctx := context.Background()

	tenant, project, instance := ids.New(ids.Tenant), ids.New(ids.Project), ids.New(ids.Instance)
	nsRes, err := RenderNamespace(tenant, project, NamespaceQuota{Instances: 2, CPUMillis: 4000, MemoryBytes: 8 << 30, DiskBytes: 50 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kube.CoreV1().Namespaces().Create(ctx, nsRes.Namespace, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	ns := nsRes.Namespace.Name
	t.Cleanup(func() { _ = kube.CoreV1().Namespaces().Delete(context.Background(), ns, metav1.DeleteOptions{}) })
	if _, err := kube.CoreV1().ResourceQuotas(ns).Create(ctx, nsRes.ResourceQuota, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	name, _ := InstanceName(instance)
	ai := &v1alpha1.AgentInstance{
		TypeMeta:   metav1.TypeMeta{APIVersion: "opengent.io/v1alpha1", Kind: "AgentInstance"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: v1alpha1.AgentInstanceSpec{
			InstanceID: instance, TenantID: tenant, ProjectID: project,
			Image:               "registry.example/opengent/runtime@sha256:" + strings.Repeat("b", 64),
			Resources:           v1alpha1.InstanceResources{CPUMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30},
			StopGraceSeconds:    30,
			BootstrapSecretName: name + "-bootstrap",
		},
	}
	t.Run("the CRD accepts a valid instance and rejects an invalid one", func(t *testing.T) {
		if _, err := dyn.Resource(aiGVR).Namespace(ns).Create(ctx, toUnstructured(t, ai), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		bad := ai.DeepCopy()
		bad.Name, bad.Spec.InstanceID = "bad", "not-an-id"
		if _, err := dyn.Resource(aiGVR).Namespace(ns).Create(ctx, toUnstructured(t, bad), metav1.CreateOptions{}); !apierrors.IsInvalid(err) {
			t.Fatalf("invalid instance ID: err = %v, want a validation error", err)
		}
	})

	out, err := RenderInstance(ai)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("rendered resources are accepted", func(t *testing.T) {
		boot, err := RenderBootstrapSecret(tenant, project, instance, map[string]string{"OPENGENT_INSTANCE_ID": instance})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kube.CoreV1().Secrets(ns).Create(ctx, boot, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := kube.CoreV1().PersistentVolumeClaims(ns).Create(ctx, out.PVC, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := kube.CoreV1().Services(ns).Create(ctx, out.Service, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := kube.NetworkingV1().NetworkPolicies(ns).Create(ctx, out.NetworkPolicy, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := kube.AppsV1().StatefulSets(ns).Create(ctx, out.StatefulSet, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("the pod passes the namespace's Pod Security level", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-0", Namespace: ns, Labels: out.StatefulSet.Spec.Template.Labels},
			Spec:       out.StatefulSet.Spec.Template.Spec,
		}
		if _, err := kube.CoreV1().Pods(ns).Create(ctx, pod, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err != nil {
			t.Fatalf("pod rejected: %v", err)
		}
	})
	t.Run("start and stop change only the replica count", func(t *testing.T) {
		running := ai.DeepCopy()
		running.Spec.Running = true
		next, err := RenderInstance(running)
		if err != nil {
			t.Fatal(err)
		}
		var got *appsv1.StatefulSet
		err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
			cur, err := kube.AppsV1().StatefulSets(ns).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return err
			}
			cur.Spec.Replicas = next.StatefulSet.Spec.Replicas
			got, err = kube.AppsV1().StatefulSets(ns).Update(ctx, cur, metav1.UpdateOptions{DryRun: []string{metav1.DryRunAll}})
			return err
		})
		if err != nil || *got.Spec.Replicas != 1 {
			t.Fatalf("scale to 1: %v", err)
		}
	})
	t.Run("ephemeral bare pod and shared network policy are accepted and spec.ephemeral is immutable", func(t *testing.T) {
		ephID := ids.New(ids.Instance)
		ephName, _ := InstanceName(ephID)
		ephAI := ai.DeepCopy()
		ephAI.Name = ephName
		ephAI.Spec.InstanceID = ephID
		ephAI.Spec.Ephemeral = true
		ephAI.Spec.Running = true
		ephAI.Spec.AttemptID = "op_eph_int.1"
		ephAI.Spec.BootstrapSecretName = ephName + "-bootstrap"
		created, err := dyn.Resource(aiGVR).Namespace(ns).Create(ctx, toUnstructured(t, ephAI), metav1.CreateOptions{})
		if err != nil {
			t.Fatalf("create ephemeral AgentInstance: %v", err)
		}
		// 服务端 CRD CEL transition rule 必须拒绝将 spec.ephemeral 从 true 改为 false。
		flipped := created.DeepCopy()
		if err := unstructured.SetNestedField(flipped.Object, false, "spec", "ephemeral"); err != nil {
			t.Fatal(err)
		}
		if _, err := dyn.Resource(aiGVR).Namespace(ns).Update(ctx, flipped, metav1.UpdateOptions{}); !apierrors.IsInvalid(err) {
			t.Fatalf("flipping spec.ephemeral true -> false: err = %v, want Invalid", err)
		}
		ephOut, err := RenderInstance(ephAI)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kube.NetworkingV1().NetworkPolicies(ns).Create(ctx, ephOut.NetworkPolicy, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err != nil {
			t.Fatalf("ephemeral network policy rejected: %v", err)
		}
		if _, err := kube.CoreV1().Pods(ns).Create(ctx, ephOut.Pod, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err != nil {
			t.Fatalf("ephemeral bare pod rejected: %v", err)
		}
	})
}

func testClusterConfig(t *testing.T) *rest.Config {
	t.Helper()
	kubeContext := os.Getenv("OPENGENT_TEST_KUBECONTEXT")
	if kubeContext == "" {
		t.Skip("set OPENGENT_TEST_KUBECONTEXT to a disposable cluster context")
	}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{CurrentContext: kubeContext}).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	dyn := dynamic.NewForConfigOrDie(cfg)
	ctx := context.Background()

	raw, err := os.ReadFile("crd/opengent.io_agentinstances.yaml")
	if err != nil {
		t.Fatal(err)
	}
	crd := &unstructured.Unstructured{}
	if err := yaml.Unmarshal(raw, &crd.Object); err != nil {
		t.Fatal(err)
	}
	// 上一个测试删除的 CRD 可能仍在删除中：等它消失后重新安装。
	deadline := time.Now().Add(time.Minute)
	for {
		cur, err := dyn.Resource(crdGVR).Get(ctx, crd.GetName(), metav1.GetOptions{})
		if apierrors.IsNotFound(err) || (err == nil && cur.GetDeletionTimestamp() == nil) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("CRD %s is still being deleted: %v", crd.GetName(), err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if _, err := dyn.Resource(crdGVR).Create(ctx, crd, metav1.CreateOptions{}); err == nil {
		t.Cleanup(func() { _ = dyn.Resource(crdGVR).Delete(context.Background(), crd.GetName(), metav1.DeleteOptions{}) })
	} else if !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	waitCRDEstablished(t, dyn, crd.GetName())
	return cfg
}

func toUnstructured(t *testing.T, obj runtime.Object) *unstructured.Unstructured {
	t.Helper()
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		t.Fatal(err)
	}
	return &unstructured.Unstructured{Object: m}
}

func waitCRDEstablished(t *testing.T, dyn dynamic.Interface, name string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		obj, err := dyn.Resource(crdGVR).Get(context.Background(), name, metav1.GetOptions{})
		if err == nil {
			conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
			for _, c := range conds {
				m, _ := c.(map[string]any)
				if m["type"] == "Established" && m["status"] == "True" {
					return
				}
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("CRD %s not established", name)
}
