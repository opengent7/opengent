//go:build integration

package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

func clusterRuntime(t *testing.T) (image, ca string) {
	t.Helper()
	image = os.Getenv("OPENGENT_TEST_RUNTIME_IMAGE")
	if image == "" {
		image = "registry.cn-hangzhou.aliyuncs.com/opengent/runtime@sha256:5f3ecbfa13d7c19cef4f980da3caabd1fc65f6a006fbbcf3c910f238bfcde272"
	}
	_, cert, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	return image, string(cert)
}

func TestClusterLifecycleOnARealAPIServer(t *testing.T) {
	cfg := testClusterConfig(t)
	kube := kubernetes.NewForConfigOrDie(cfg)
	mgr := startTestReconciler(t, cfg, 0)
	k := NewCluster(mgr.GetClient()).WithAPIReader(mgr.GetAPIReader())
	image, ca := clusterRuntime(t)
	tenant, project, instance := ids.New(ids.Tenant), ids.New(ids.Project), ids.New(ids.Instance)
	ns, _ := NamespaceName(tenant, project)
	name, _ := InstanceName(instance)
	t.Cleanup(func() { _ = kube.CoreV1().Namespaces().Delete(context.Background(), ns, metav1.DeleteOptions{}) })
	spec := EnsureSpec{
		InstanceID: instance, TenantID: tenant, ProjectID: project, Image: image,
		Resources: v1alpha1.InstanceResources{CPUMillis: 100, MemoryBytes: 256 << 20, DiskBytes: 1 << 30},
		Env:       map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_PLATFORM_CA": ca},
	}
	wait := func(t *testing.T, attempt string, timeout time.Duration) Result {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		r, err := k.WaitResult(ctx, instance, attempt, nil)
		if err != nil {
			ai, _ := k.Find(context.Background(), instance)
			if ai != nil {
				t.Logf("phase %s, observed attempt %s", ai.Status.Phase, ai.Status.ObservedAttemptID)
			}
			t.Fatalf("attempt %s: %v", attempt, err)
		}
		return r
	}
	ctx := context.Background()

	t.Run("ensure creates the namespace and a running pod", func(t *testing.T) {
		spec.AttemptID = "op_1.1"
		if _, err := k.Ensure(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if r := wait(t, "op_1.1", 3*time.Minute); r.Phase != v1alpha1.PhaseRunning {
			t.Fatalf("result %+v", r)
		}
		nsObj, err := kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
		if err != nil || nsObj.Labels["pod-security.kubernetes.io/enforce"] != "baseline" {
			t.Fatalf("namespace: %v %v", nsObj.GetLabels(), err)
		}
		sec, err := kube.CoreV1().Secrets(ns).Get(ctx, name+"-bootstrap", metav1.GetOptions{})
		if err != nil {
			t.Fatalf("bootstrap secret: %v", err)
		}
		if string(sec.Data["OPENGENT_INSTANCE_ID"]) != instance || len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].Kind != "AgentInstance" {
			t.Fatalf("bootstrap secret: keys %d, owners %+v", len(sec.Data), sec.OwnerReferences)
		}
		raw, err := kube.RESTClient().Get().AbsPath("/apis/opengent.io/v1alpha1/namespaces", ns, "agentinstances", name).DoRaw(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "bootstrapEnv") {
			t.Fatal("agent instance contains bootstrapEnv")
		}
	})

	t.Run("a legacy agent instance with bootstrapEnv is moved into the secret", func(t *testing.T) {
		legacyID := ids.New(ids.Instance)
		legacyName, _ := InstanceName(legacyID)
		const marker = "legacy-bootstrap-marker"
		ai := &v1alpha1.AgentInstance{
			ObjectMeta: metav1.ObjectMeta{Name: legacyName, Namespace: ns},
			Spec: v1alpha1.AgentInstanceSpec{
				InstanceID: legacyID, TenantID: tenant, ProjectID: project, Image: image,
				Resources: v1alpha1.InstanceResources{CPUMillis: 100, MemoryBytes: 64 << 20, DiskBytes: 1 << 30},
				AttemptID: "op_legacy.1", BootstrapEnv: map[string]string{"OPENGENT_INSTANCE_ID": legacyID, "LEGACY_MARKER": marker},
			},
		}
		ai.Labels = instanceLabels(ai.Spec)
		if err := mgr.GetClient().Create(ctx, ai); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(time.Minute)
		for {
			sec, err := kube.CoreV1().Secrets(ns).Get(ctx, legacyName+"-bootstrap", metav1.GetOptions{})
			raw, _ := kube.RESTClient().Get().AbsPath("/apis/opengent.io/v1alpha1/namespaces", ns, "agentinstances", legacyName).DoRaw(ctx)
			if err == nil && string(sec.Data["LEGACY_MARKER"]) == marker && len(sec.OwnerReferences) == 1 && len(raw) > 0 &&
				!strings.Contains(string(raw), marker) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("legacy bootstrap env not moved: secret err %v", err)
			}
			time.Sleep(time.Second)
		}
		if err := k.Delete(ctx, legacyID, "op_legacy_del.1"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a repeated attempt after reconnecting does not create anything new", func(t *testing.T) {
		pod, err := kube.CoreV1().Pods(ns).Get(ctx, name+"-0", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		spec.AttemptID = "op_1.2"
		if _, err := k.Ensure(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if r := wait(t, "op_1.2", time.Minute); r.Phase != v1alpha1.PhaseRunning {
			t.Fatalf("result %+v", r)
		}
		again, err := kube.CoreV1().Pods(ns).Get(ctx, name+"-0", metav1.GetOptions{})
		if err != nil || again.UID != pod.UID {
			t.Fatalf("pod was replaced: %v", err)
		}
		list, err := k.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, ai := range list {
			if ai.Spec.InstanceID == instance {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("got %d agent instances, want 1", n)
		}
	})

	var pvcUID string
	t.Run("stop scales to zero and keeps the volume", func(t *testing.T) {
		pvc, err := kube.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name+"-home", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		pvcUID = string(pvc.UID)
		if _, err := k.Stop(ctx, instance, "op_2.1", 5*time.Second); err != nil {
			t.Fatal(err)
		}
		if r := wait(t, "op_2.1", 2*time.Minute); r.Phase != v1alpha1.PhaseStopped {
			t.Fatalf("result %+v", r)
		}
		if _, err := kube.CoreV1().Pods(ns).Get(ctx, name+"-0", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("pod still exists: %v", err)
		}
		pvc, err = kube.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name+"-home", metav1.GetOptions{})
		if err != nil || string(pvc.UID) != pvcUID {
			t.Fatalf("volume not kept: %v", err)
		}
	})

	t.Run("start again reuses the volume", func(t *testing.T) {
		spec.AttemptID = "op_3.1"
		if _, err := k.Ensure(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if r := wait(t, "op_3.1", 2*time.Minute); r.Phase != v1alpha1.PhaseRunning {
			t.Fatalf("result %+v", r)
		}
		pvc, err := kube.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name+"-home", metav1.GetOptions{})
		if err != nil || string(pvc.UID) != pvcUID {
			t.Fatalf("volume replaced: %v", err)
		}
	})

	t.Run("an image that cannot be pulled is reported as failed", func(t *testing.T) {
		bad := spec
		bad.AttemptID = "op_4.1"
		bad.Image = "docker.io/opengent/does-not-exist@sha256:" + "0000000000000000000000000000000000000000000000000000000000000000"
		if _, err := k.Ensure(ctx, bad); err != nil {
			t.Fatal(err)
		}
		if r := wait(t, "op_4.1", 3*time.Minute); r.Phase != v1alpha1.PhaseFailed || r.OK() {
			t.Fatalf("result %+v", r)
		}
	})

	t.Run("delete removes every instance resource", func(t *testing.T) {
		if err := k.Delete(ctx, instance, "op_5.1"); err != nil {
			t.Fatal(err)
		}
		wctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		if err := k.WaitGone(wctx, instance); err != nil {
			t.Fatal(err)
		}
		sel := metav1.ListOptions{LabelSelector: LabelInstance + "=" + instance}
		deadline := time.Now().Add(time.Minute)
		for {
			sts, _ := kube.AppsV1().StatefulSets(ns).List(ctx, sel)
			pvcs, _ := kube.CoreV1().PersistentVolumeClaims(ns).List(ctx, sel)
			svcs, _ := kube.CoreV1().Services(ns).List(ctx, sel)
			if len(sts.Items)+len(pvcs.Items)+len(svcs.Items) == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("left behind: %d statefulsets, %d pvcs, %d services", len(sts.Items), len(pvcs.Items), len(svcs.Items))
			}
			time.Sleep(time.Second)
		}
		if err := k.Delete(ctx, instance, "op_5.2"); err != nil {
			t.Fatalf("deleting again must be a no-op: %v", err)
		}
		if _, err := k.Stop(ctx, instance, "op_6.1", 0); !errors.Is(err, ErrNotFound) {
			t.Fatalf("stop after delete: %v", err)
		}
	})
}

func TestCapacityAcceptanceOnARealAPIServer(t *testing.T) {
	cfg := testClusterConfig(t)
	kube := kubernetes.NewForConfigOrDie(cfg)
	const scheduleTimeout = 20 * time.Second
	mgr := startTestReconciler(t, cfg, scheduleTimeout)
	k := NewCluster(mgr.GetClient()).WithAPIReader(mgr.GetAPIReader())
	image, ca := clusterRuntime(t)
	tenant, project := ids.New(ids.Tenant), ids.New(ids.Project)
	ns, _ := NamespaceName(tenant, project)
	t.Cleanup(func() { _ = kube.CoreV1().Namespaces().Delete(context.Background(), ns, metav1.DeleteOptions{}) })
	ctx := context.Background()
	newSpec := func(cpuMillis int64) EnsureSpec {
		id := ids.New(ids.Instance)
		return EnsureSpec{
			InstanceID: id, TenantID: tenant, ProjectID: project, Image: image,
			Resources: v1alpha1.InstanceResources{CPUMillis: cpuMillis, MemoryBytes: 256 << 20, DiskBytes: 1 << 30},
			Env:       map[string]string{"OPENGENT_INSTANCE_ID": id, "OPENGENT_PLATFORM_CA": ca},
		}
	}
	ensure := func(t *testing.T, s EnsureSpec, attempt string, timeout time.Duration, progress func(*v1alpha1.AgentInstance)) Result {
		t.Helper()
		s.AttemptID = attempt
		if _, err := k.Ensure(ctx, s); err != nil {
			t.Fatal(err)
		}
		wctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		r, err := k.WaitResult(wctx, s.InstanceID, attempt, progress)
		if err != nil {
			t.Fatalf("attempt %s: %v", attempt, err)
		}
		return r
	}
	pvcOf := func(t *testing.T, instanceID string) string {
		t.Helper()
		name, _ := InstanceName(instanceID)
		pvc, err := kube.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name+"-home", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return string(pvc.UID)
	}

	a, b := newSpec(100), newSpec(100)
	pvcs := map[string]string{}
	t.Run("two instances each get their own pod and volume", func(t *testing.T) {
		for i, s := range []EnsureSpec{a, b} {
			if r := ensure(t, s, fmt.Sprintf("op_two.%d", i+1), 3*time.Minute, nil); r.Phase != v1alpha1.PhaseRunning {
				t.Fatalf("instance %d: %+v", i, r)
			}
		}
		for _, s := range []EnsureSpec{a, b} {
			name, _ := InstanceName(s.InstanceID)
			pod, err := kube.CoreV1().Pods(ns).Get(ctx, name+"-0", metav1.GetOptions{})
			if err != nil || pod.Labels[LabelInstance] != s.InstanceID {
				t.Fatalf("pod of %s: %v", s.InstanceID, err)
			}
			pvcs[s.InstanceID] = pvcOf(t, s.InstanceID)
		}
		if pvcs[a.InstanceID] == pvcs[b.InstanceID] {
			t.Fatal("the instances share a volume")
		}
	})

	t.Run("hibernate and wake reuse the volume", func(t *testing.T) {
		if _, err := k.Stop(ctx, a.InstanceID, "op_hibernate.1", 5*time.Second); err != nil {
			t.Fatal(err)
		}
		wctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		if r, err := k.WaitResult(wctx, a.InstanceID, "op_hibernate.1", nil); err != nil || r.Phase != v1alpha1.PhaseStopped {
			t.Fatalf("hibernate: %+v %v", r, err)
		}
		if r := ensure(t, a, "op_wake.1", 2*time.Minute, nil); r.Phase != v1alpha1.PhaseRunning {
			t.Fatalf("wake: %+v", r)
		}
		if got := pvcOf(t, a.InstanceID); got != pvcs[a.InstanceID] {
			t.Fatalf("volume replaced: %s -> %s", pvcs[a.InstanceID], got)
		}
		if got := pvcOf(t, b.InstanceID); got != pvcs[b.InstanceID] {
			t.Fatal("the other instance's volume changed")
		}
	})

	t.Run("an unschedulable pod waits and then fails", func(t *testing.T) {
		huge := newSpec(1_000_000)
		start := time.Now()
		var waiting string
		r := ensure(t, huge, "op_huge.1", scheduleTimeout+2*time.Minute, func(ai *v1alpha1.AgentInstance) {
			if strings.HasPrefix(ai.Status.Message, MessageWaitingForScheduling) {
				waiting = ai.Status.Message
			}
		})
		if !r.Unschedulable() {
			t.Fatalf("result %+v, want unschedulable", r)
		}
		if waiting == "" {
			t.Fatal("the pod never reported that it was waiting for scheduling")
		}
		if elapsed := time.Since(start); elapsed < scheduleTimeout {
			t.Fatalf("failed after %s, before the %s schedule timeout", elapsed, scheduleTimeout)
		}
		t.Logf("waited %s; waiting message %q; failure %q", time.Since(start).Round(time.Second), waiting, r.Message)
	})
}

func startTestReconciler(t *testing.T, cfg *rest.Config, scheduleTimeout time.Duration) ctrl.Manager {
	t.Helper()
	ctrl.SetLogger(logr.FromSlogHandler(slog.New(slog.NewTextHandler(io.Discard, nil)).Handler()))
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	managed := labels.SelectorFromSet(labels.Set{LabelManagedBy: ManagedBy})
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:  scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
		Cache: cache.Options{ByObject: map[client.Object]cache.ByObject{
			&corev1.Pod{}: {Label: managed}, &appsv1.StatefulSet{}: {Label: managed},
			&corev1.PersistentVolumeClaim{}: {Label: managed},
		}},
		Client:     client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}}},
		Controller: ctrlconfig.Controller{SkipNameValidation: ptr(true)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := (&Reconciler{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), ScheduleTimeout: scheduleTimeout}).SetupWithManager(mgr); err != nil {
		t.Fatal(err)
	}
	mctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- mgr.Start(mctx) }()
	t.Cleanup(func() { stop(); <-done })
	if !mgr.GetCache().WaitForCacheSync(mctx) {
		t.Fatal("cache did not sync")
	}
	return mgr
}
