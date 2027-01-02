package k8s

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

func BenchmarkK8sReconcileSteadyState(b *testing.B) {
	ctx := context.Background()
	scheme, err := ClientScheme()
	if err != nil {
		b.Fatal(err)
	}
	ai := sample()
	ai.UID = "uid-bench-1"
	ai.Labels = instanceLabels(ai.Spec)
	res, err := RenderInstance(ai)
	if err != nil {
		b.Fatal(err)
	}
	owner := *metav1.NewControllerRef(ai, v1alpha1.GroupVersion.WithKind("AgentInstance"))
	res.PVC.UID = "pvc-bench-1"
	res.PVC.OwnerReferences = []metav1.OwnerReference{owner}
	res.Service.OwnerReferences = []metav1.OwnerReference{owner}
	res.NetworkPolicy.OwnerReferences = []metav1.OwnerReference{owner}
	res.StatefulSet.OwnerReferences = []metav1.OwnerReference{owner}
	res.StatefulSet.Generation = 1
	res.StatefulSet.Status.ObservedGeneration = 1
	res.StatefulSet.Status.ReadyReplicas = 1
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ai.Namespace,
			Name:      res.StatefulSet.Name + "-0",
			Labels:    instanceLabels(ai.Spec),
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			PodIP: "10.244.0.10",
			Conditions: []corev1.PodCondition{{
				Type:   corev1.PodReady,
				Status: corev1.ConditionTrue,
			}},
		},
	}
	sec, err := RenderBootstrapSecret(tenant, project, instance, map[string]string{"OPENGENT_TUNNEL_TOKEN": "tok"})
	if err != nil {
		b.Fatal(err)
	}
	sec.OwnerReferences = []metav1.OwnerReference{owner}
	ai.Status.HomePVCUID = string(res.PVC.UID)
	ai.Status.DataCreationConsumed = true
	ai.Status.Phase = v1alpha1.PhaseRunning
	ai.Status.ObservedAttemptID = ai.Spec.AttemptID

	var apiCalls atomic.Int64
	fc := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.AgentInstance{}).
		WithObjects(ai, res.PVC, res.Service, res.NetworkPolicy, res.StatefulSet, pod, sec).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				apiCalls.Add(1)
				return cl.Get(ctx, key, obj, opts...)
			},
			Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				apiCalls.Add(1)
				return cl.Patch(ctx, obj, patch, opts...)
			},
			Apply: func(ctx context.Context, cl client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
				apiCalls.Add(1)
				return cl.Apply(ctx, obj, opts...)
			},
		}).Build()

	rec := &Reconciler{Client: fc, Reader: fc}
	req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ai)}
	if _, err := rec.Reconcile(ctx, req); err != nil {
		b.Fatal(err)
	}
	apiCalls.Store(0)
	b.ResetTimer()
	for range b.N {
		if _, err := rec.Reconcile(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(apiCalls.Load())/float64(b.N), "api_calls/op")
}

func BenchmarkK8sWaitGoneFor(b *testing.B) {
	ctx := context.Background()
	scheme, err := ClientScheme()
	if err != nil {
		b.Fatal(err)
	}
	objs := make([]client.Object, 0, 1500)
	for nsIdx := range 50 {
		ns := fmt.Sprintf("og-tnt%02d-prj%02d", nsIdx, nsIdx)
		for i := range 10 {
			id := fmt.Sprintf("ins_other_%02d_%02d", nsIdx, i)
			lbls := map[string]string{LabelManagedBy: ManagedBy, LabelInstance: id}
			objs = append(objs,
				&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: id + "-0", Labels: lbls}},
				&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: id, Labels: lbls}},
				&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: id + "-home", Labels: lbls}},
			)
		}
	}
	var clusterLists, totalCalls atomic.Int64
	fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			totalCalls.Add(1)
			return cl.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			totalCalls.Add(1)
			var lo client.ListOptions
			for _, o := range opts {
				o.ApplyToList(&lo)
			}
			if lo.Namespace == "" {
				clusterLists.Add(1)
			}
			return cl.List(ctx, list, opts...)
		},
		Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			totalCalls.Add(1)
			return cl.Patch(ctx, obj, patch, opts...)
		},
	}).Build()

	cl := NewCluster(fc)
	b.ResetTimer()
	for range b.N {
		verified, err := cl.WaitGoneFor(ctx, tenant, project, instance)
		if err != nil || !verified {
			b.Fatalf("WaitGoneFor = (%v, %v)", verified, err)
		}
	}
	b.ReportMetric(float64(clusterLists.Load())/float64(b.N), "cluster_lists/op")
	b.ReportMetric(float64(totalCalls.Load())/float64(b.N), "api_calls/op")
}

func buildNReconcileFixtures(tb testing.TB, count int, apiDelay time.Duration) (*Reconciler, []reconcile.Request) {
	tb.Helper()
	scheme, err := ClientScheme()
	if err != nil {
		tb.Fatal(err)
	}
	ns, err := NamespaceName(tenant, project)
	if err != nil {
		tb.Fatal(err)
	}
	objs := make([]client.Object, 0, count*3)
	reqs := make([]reconcile.Request, 0, count)
	for i := range count {
		instID := ids.New(ids.Instance)
		name, err := InstanceName(instID)
		if err != nil {
			tb.Fatal(err)
		}
		ai := &v1alpha1.AgentInstance{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: ns,
				UID:       types.UID(fmt.Sprintf("uid-conc-%03d", i)),
			},
			Spec: v1alpha1.AgentInstanceSpec{
				InstanceID: instID,
				TenantID:   tenant,
				ProjectID:  project,
				Image:      "registry.example/runtime:v1",
				Resources:  v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
				Running:    true,
				AttemptID:  fmt.Sprintf("op_%03d.1", i),
			},
		}
		ai.Labels = instanceLabels(ai.Spec)
		res, err := RenderInstance(ai)
		if err != nil {
			tb.Fatal(err)
		}
		owner := *metav1.NewControllerRef(ai, v1alpha1.GroupVersion.WithKind("AgentInstance"))
		res.PVC.UID = types.UID(fmt.Sprintf("pvc-conc-%03d", i))
		res.PVC.OwnerReferences = []metav1.OwnerReference{owner}
		ai.Status.HomePVCUID = string(res.PVC.UID)
		ai.Status.DataCreationConsumed = true
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name + "-0", Labels: instanceLabels(ai.Spec)},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				PodIP: fmt.Sprintf("10.244.1.%d", (i%250)+2),
				Conditions: []corev1.PodCondition{{
					Type:   corev1.PodReady,
					Status: corev1.ConditionTrue,
				}},
			},
		}
		objs = append(objs, ai, res.PVC, pod)
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ai)})
	}
	builder := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.AgentInstance{}).
		WithObjects(objs...).
		WithInterceptorFuncs(interceptor.Funcs{
			Apply: func(ctx context.Context, cl client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
				if apiDelay > 0 {
					time.Sleep(apiDelay)
				}
				if u, ok := obj.(interface{ UnstructuredContent() map[string]any }); ok && u.UnstructuredContent()["kind"] == "NetworkPolicy" {
					np := &networkingv1.NetworkPolicy{}
					if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.UnstructuredContent(), np); err != nil {
						return err
					}
					if err := cl.Create(ctx, np); err != nil && !apierrors.IsAlreadyExists(err) {
						return err
					}
					return nil
				}
				return cl.Apply(ctx, obj, opts...)
			},
		})
	fc := builder.Build()
	return &Reconciler{Client: fc, Reader: fc}, reqs
}

func runReconcilePool(ctx context.Context, rec *Reconciler, reqs []reconcile.Request, workers int) error {
	ch := make(chan reconcile.Request, len(reqs))
	for _, req := range reqs {
		ch <- req
	}
	close(ch)
	var firstErr error
	var errMu sync.Mutex
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for req := range ch {
				if _, err := rec.Reconcile(ctx, req); err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					errMu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	return firstErr
}

func BenchmarkK8sReconcile100Instances(b *testing.B) {
	ctx := context.Background()
	b.Run("serial_1_worker", func(b *testing.B) {
		rec, reqs := buildNReconcileFixtures(b, 100, 2*time.Millisecond)
		b.ResetTimer()
		for range b.N {
			if err := runReconcilePool(ctx, rec, reqs, 1); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("concurrent_16_workers", func(b *testing.B) {
		rec, reqs := buildNReconcileFixtures(b, 100, 2*time.Millisecond)
		workers := rec.maxConcurrentReconciles()
		b.ResetTimer()
		for range b.N {
			if err := runReconcilePool(ctx, rec, reqs, workers); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestK8sConcurrentReconciles100Instances(t *testing.T) {
	rec, reqs := buildNReconcileFixtures(t, 100, 0)
	if got := rec.maxConcurrentReconciles(); got != DefaultMaxConcurrentReconciles {
		t.Fatalf("default maxConcurrentReconciles = %d, want %d", got, DefaultMaxConcurrentReconciles)
	}
	if err := runReconcilePool(context.Background(), rec, reqs, rec.maxConcurrentReconciles()); err != nil {
		t.Fatalf("concurrent reconciles failed: %v", err)
	}
	for _, req := range reqs {
		sts := &appsv1.StatefulSet{}
		if err := rec.Client.Get(context.Background(), req.NamespacedName, sts); err != nil {
			t.Fatalf("StatefulSet %s missing after concurrent reconcile: %v", req.NamespacedName, err)
		}
	}
}

func TestK8sWaitGoneForCancellationAndNamespaceScoping(t *testing.T) {
	scheme, err := ClientScheme()
	if err != nil {
		t.Fatal(err)
	}
	ns, err := NamespaceName(tenant, project)
	if err != nil {
		t.Fatal(err)
	}
	name, err := InstanceName(instance)
	if err != nil {
		t.Fatal(err)
	}
	lingeringPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name + "-0",
			Labels:    map[string]string{LabelManagedBy: ManagedBy, LabelInstance: instance},
		},
	}
	var clusterLists, totalCalls atomic.Int64
	fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(lingeringPod).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			totalCalls.Add(1)
			return cl.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			totalCalls.Add(1)
			var lo client.ListOptions
			for _, o := range opts {
				o.ApplyToList(&lo)
			}
			if lo.Namespace == "" {
				clusterLists.Add(1)
			}
			return cl.List(ctx, list, opts...)
		},
	}).Build()

	cl := NewCluster(fc)

	preCanceled, cancelPre := context.WithCancel(context.Background())
	cancelPre()
	if verified, err := cl.WaitGoneFor(preCanceled, tenant, project, instance); !errors.Is(err, context.Canceled) || verified {
		t.Fatalf("WaitGoneFor(pre-canceled) = (%v, %v), want (false, context.Canceled)", verified, err)
	}
	if totalCalls.Load() != 0 {
		t.Fatalf("pre-canceled WaitGoneFor made %d API calls, want 0", totalCalls.Load())
	}

	pollCtx, cancelPoll := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancelPoll()
	if verified, err := cl.WaitGoneFor(pollCtx, tenant, project, instance); !errors.Is(err, context.DeadlineExceeded) || verified {
		t.Fatalf("WaitGoneFor(lingering pod) = (%v, %v), want (false, DeadlineExceeded)", verified, err)
	}
	if clusterLists.Load() != 0 {
		t.Fatalf("scoped WaitGoneFor performed %d cluster-wide LIST calls, want 0", clusterLists.Load())
	}
}

func TestK8sReconcilePodPredicateFiltersNoopStatusChurn(t *testing.T) {
	pred := reconcilePodPredicate()
	base := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "og-tnt-prj",
			Name:      "ins-1-0",
			Labels:    map[string]string{LabelManagedBy: ManagedBy, LabelInstance: instance},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			Conditions: []corev1.PodCondition{{
				Type:   corev1.PodReady,
				Status: corev1.ConditionTrue,
			}},
		},
	}
	noop := base.DeepCopy()
	noop.ResourceVersion = "999"
	noop.Status.Conditions[0].LastTransitionTime = metav1.Now()
	if pred.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: noop}) {
		t.Fatal("noop status heartbeat should be filtered out")
	}

	unready := base.DeepCopy()
	unready.Status.Conditions[0].Status = corev1.ConditionFalse
	if !pred.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: unready}) {
		t.Fatal("PodReady transition must trigger reconcile")
	}

	unschedEmptyMsg := base.DeepCopy()
	unschedEmptyMsg.Status.Conditions = append(unschedEmptyMsg.Status.Conditions, corev1.PodCondition{
		Type:   corev1.PodScheduled,
		Status: corev1.ConditionFalse,
		Reason: corev1.PodReasonUnschedulable,
	})
	if !pred.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: unschedEmptyMsg}) {
		t.Fatal("Unschedulable condition with empty Message must trigger reconcile")
	}

	ctrlTrue := true
	owned := base.DeepCopy()
	owned.OwnerReferences = []metav1.OwnerReference{{
		APIVersion: v1alpha1.GroupVersion.String(),
		Kind:       "AgentInstance",
		Name:       "ins-1",
		UID:        "uid-owner-a",
		Controller: &ctrlTrue,
	}}
	if !pred.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: owned}) {
		t.Fatal("adding controller OwnerReference must trigger reconcile")
	}
	reowned := owned.DeepCopy()
	reowned.OwnerReferences[0].UID = "uid-owner-b"
	if !pred.Update(event.UpdateEvent{ObjectOld: owned, ObjectNew: reowned}) {
		t.Fatal("changing controller OwnerReference UID must trigger reconcile")
	}
	if !pred.Update(event.UpdateEvent{ObjectOld: owned, ObjectNew: base}) {
		t.Fatal("removing controller OwnerReference must trigger reconcile")
	}
}

func TestK8sReconcileChecksHomePVCBeforeStatefulSetApply(t *testing.T) {
	for _, mode := range []string{"deleted", "replaced_uid", "claim_lost"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			ai := sample()
			ai.UID = "uid-b3"
			ai.Labels = instanceLabels(ai.Spec)
			ai.Spec.BootstrapEnv = nil
			pvc := ownedTestHome(t, ai)
			ai.Status.HomePVCUID = string(pvc.UID)
			ai.Status.DataCreationConsumed = true
			ai.Status.Phase = v1alpha1.PhaseRunning
			ai.Status.ObservedAttemptID = ai.Spec.AttemptID

			base := fakeCluster(t, false, ai, pvc).(client.WithWatch)
			var pvcReads atomic.Int32
			var stsApplied atomic.Bool
			c := interceptor.NewClient(base, interceptor.Funcs{
				Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					_, isPVC := obj.(*corev1.PersistentVolumeClaim)
					err := cl.Get(ctx, key, obj, opts...)
					if isPVC && key.Name == pvc.Name {
						if pvcReads.Add(1) == 1 && err == nil {
							gotPVC := obj.(*corev1.PersistentVolumeClaim)
							switch mode {
							case "deleted":
								if derr := cl.Delete(ctx, gotPVC.DeepCopy()); derr != nil {
									return derr
								}
							case "replaced_uid":
								updated := gotPVC.DeepCopy()
								updated.UID = "uid-replaced-pvc"
								if uerr := cl.Update(ctx, updated); uerr != nil {
									return uerr
								}
							case "claim_lost":
								updated := gotPVC.DeepCopy()
								updated.Status.Phase = corev1.ClaimLost
								if uerr := cl.Status().Update(ctx, updated); uerr != nil {
									return uerr
								}
							}
						}
					}
					return err
				},
				Apply: func(ctx context.Context, cl client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
					if u, ok := obj.(interface{ UnstructuredContent() map[string]any }); ok && u.UnstructuredContent()["kind"] == "StatefulSet" {
						stsApplied.Store(true)
					}
					return cl.Apply(ctx, obj, opts...)
				},
			})

			rec := &Reconciler{Client: c, Reader: c}
			_, err := rec.Reconcile(ctx, clientObjectKeyRequest(ai))
			if mode == "deleted" && err == nil {
				t.Fatal("expected Reconcile error when PVC is deleted before StatefulSet apply")
			}
			if stsApplied.Load() {
				t.Fatalf("StatefulSet must NOT be applied when PVC became %s between ensureHome and apply", mode)
			}
			if pvcReads.Load() < 2 {
				t.Fatalf("expected >= 2 real-time PVC reads, got %d", pvcReads.Load())
			}
			if mode != "deleted" {
				gotAI := getInstance(t, base)
				if gotAI.Status.Phase != v1alpha1.PhaseFailed {
					t.Fatalf("mode=%s status phase = %q, want Failed", mode, gotAI.Status.Phase)
				}
			}
		})
	}
}

func newHTTP2CheckBenchServer(tb testing.TB, rtt time.Duration, rpcs *atomic.Int64) (*rest.Config, *atomic.Int64) {
	tb.Helper()
	var protoH2 atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rpcs != nil {
			rpcs.Add(1)
		}
		if r.ProtoMajor == 2 {
			protoH2.Add(1)
		}
		if rtt > 0 {
			timer := time.NewTimer(rtt)
			select {
			case <-timer.C:
			case <-r.Context().Done():
				timer.Stop()
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"31","gitVersion":"v1.31.2"}`)
		case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
			var review authorizationv1.SelfSubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
			review.Status.Allowed = true
			_ = json.NewEncoder(w).Encode(review)
		case strings.HasSuffix(r.URL.Path, "/subjectaccessreviews"):
			var review authorizationv1.SubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SubjectAccessReview"
			review.Status.Allowed = true
			_ = json.NewEncoder(w).Encode(review)
		case strings.HasSuffix(r.URL.Path, "/storageclasses"):
			_, _ = io.WriteString(w, `{"kind":"StorageClassList","apiVersion":"storage.k8s.io/v1","items":[{"metadata":{"name":"standard"},"provisioner":"x"}]}`)
		case strings.HasSuffix(r.URL.Path, "/runtimeclasses"):
			_, _ = io.WriteString(w, `{"kind":"RuntimeClassList","apiVersion":"node.k8s.io/v1","items":[{"metadata":{"name":"gvisor"},"handler":"runsc"}]}`)
		case r.URL.Path == "/apis/opengent.io/v1alpha1":
			_, _ = io.WriteString(w, `{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"opengent.io/v1alpha1","resources":[{"name":"imagebuilds","namespaced":true,"kind":"ImageBuild","verbs":["get","list","watch"]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	tb.Cleanup(srv.Close)

	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	parsed, err := Parse(Credential{
		Kind:      CredentialToken,
		APIServer: srv.URL,
		Token:     "bench-token-1234",
		CAPEM:     caPEM,
	}, false)
	if err != nil {
		tb.Fatal(err)
	}
	parsed.Config.ContentType = "application/json"
	parsed.Config.AcceptContentTypes = "application/json"
	return parsed.Config, &protoH2
}

func BenchmarkK8sCheck(b *testing.B) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		rtt  time.Duration
	}{
		{"rtt_0ms", 0},
		{"rtt_20ms", 20 * time.Millisecond},
		{"rtt_100ms", 100 * time.Millisecond},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var rpcs atomic.Int64
			cfg, protoH2 := newHTTP2CheckBenchServer(b, tc.rtt, &rpcs)
			now := time.Now()
			warm := Check(ctx, cfg, now)
			if !warm.OK() {
				b.Fatalf("warmup Check failed: %+v", warm)
			}
			if protoH2.Load() == 0 {
				b.Fatal("expected HTTP/2 transport negotiation")
			}
			rpcs.Store(0)
			b.ResetTimer()
			for range b.N {
				res := Check(ctx, cfg, now)
				if !res.OK() {
					b.Fatalf("Check failed: %+v", res)
				}
			}
			b.ReportMetric(float64(rpcs.Load())/float64(b.N), "rpcs/op")
		})
	}
}

func BenchmarkK8sBuildsReady(b *testing.B) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		rtt  time.Duration
	}{
		{"rtt_0ms", 0},
		{"rtt_20ms", 20 * time.Millisecond},
		{"rtt_100ms", 100 * time.Millisecond},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var rpcs atomic.Int64
			cfg, protoH2 := newHTTP2CheckBenchServer(b, tc.rtt, &rpcs)
			if reason, err := BuildsReady(ctx, cfg); err != nil || reason != "" {
				b.Fatalf("warmup BuildsReady = (%q, %v)", reason, err)
			}
			if protoH2.Load() == 0 {
				b.Fatal("expected HTTP/2 transport negotiation")
			}
			rpcs.Store(0)
			b.ResetTimer()
			for range b.N {
				if reason, err := BuildsReady(ctx, cfg); err != nil || reason != "" {
					b.Fatalf("BuildsReady = (%q, %v)", reason, err)
				}
			}
			b.ReportMetric(float64(rpcs.Load())/float64(b.N), "rpcs/op")
		})
	}
}

func BenchmarkK8sMissingBuildAccess(b *testing.B) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		rtt  time.Duration
	}{
		{"rtt_0ms", 0},
		{"rtt_20ms", 20 * time.Millisecond},
		{"rtt_100ms", 100 * time.Millisecond},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var rpcs atomic.Int64
			cfg, protoH2 := newHTTP2CheckBenchServer(b, tc.rtt, &rpcs)
			cfg = rest.CopyConfig(cfg)
			cfg.QPS = -1
			hc, err := rest.HTTPClientFor(cfg)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { utilnet.CloseIdleConnectionsFor(hc.Transport) })
			cs, err := kubernetes.NewForConfigAndClient(cfg, hc)
			if err != nil {
				b.Fatal(err)
			}
			reviews := cs.AuthorizationV1().SelfSubjectAccessReviews()
			if reason, err := missingBuildAccess(ctx, reviews, reconcilerBuildAccess); err != nil || reason != "" {
				b.Fatalf("warmup missingBuildAccess = (%q, %v)", reason, err)
			}
			if protoH2.Load() == 0 {
				b.Fatal("expected HTTP/2 transport negotiation")
			}
			rpcs.Store(0)
			b.ResetTimer()
			for range b.N {
				if reason, err := missingBuildAccess(ctx, reviews, reconcilerBuildAccess); err != nil || reason != "" {
					b.Fatalf("missingBuildAccess = (%q, %v)", reason, err)
				}
			}
			b.ReportMetric(float64(rpcs.Load())/float64(b.N), "rpcs/op")
		})
	}
}

func countHTTPTransportGoroutines() int {
	buf := make([]byte, 64<<10)
	for {
		n := goruntime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, len(buf)*2)
	}
	count := 0
	for block := range strings.SplitSeq(string(buf), "\n\n") {
		if strings.Contains(block, "net/http/internal/http2.(*ClientConn).readLoop") ||
			strings.Contains(block, "net/http.(*http2ClientConn).readLoop") ||
			strings.Contains(block, "golang.org/x/net/http2.(*ClientConn).readLoop") ||
			strings.Contains(block, "net/http.(*persistConn).readLoop") ||
			strings.Contains(block, "net/http.(*persistConn).writeLoop") {
			count++
		}
	}
	return count
}

func waitHTTPTransportGoroutineDelta(before int, timeout time.Duration) int {
	deadline := time.Now().Add(timeout)
	for {
		goruntime.GC()
		goruntime.Gosched()
		delta := countHTTPTransportGoroutines() - before
		if delta <= 0 || time.Now().After(deadline) {
			return delta
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func baselineHTTPTransportGoroutines(t *testing.T, timeout time.Duration) int {
	t.Helper()
	if tr, ok := http.DefaultTransport.(*http.Transport); ok {
		tr.CloseIdleConnections()
	}
	if leftover := waitHTTPTransportGoroutineDelta(0, timeout); leftover > 0 {
		t.Fatalf("unexpected %d lingering HTTP transport goroutines before test baseline", leftover)
	}
	return 0
}

func TestCountHTTPTransportGoroutinesSelfCheck(t *testing.T) {
	t.Run("detects live HTTP/2 ClientConn readLoop and drops to zero on CloseIdleConnections", func(t *testing.T) {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		srv.EnableHTTP2 = true
		srv.StartTLS()
		defer srv.Close()

		tr := srv.Client().Transport.(*http.Transport).Clone()
		cl := &http.Client{Transport: tr}
		before := baselineHTTPTransportGoroutines(t, 2*time.Second)
		resp, err := cl.Get(srv.URL)
		if err != nil {
			tr.CloseIdleConnections()
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.ProtoMajor != 2 {
			tr.CloseIdleConnections()
			t.Fatalf("expected HTTP/2, got %s", resp.Proto)
		}
		if live := countHTTPTransportGoroutines() - before; live < 1 {
			tr.CloseIdleConnections()
			t.Fatalf("scoped stack counter did not detect live HTTP/2 ClientConn loop: delta=%d", live)
		}
		tr.CloseIdleConnections()
		if delta := waitHTTPTransportGoroutineDelta(before, 2*time.Second); delta > 0 {
			t.Fatalf("HTTP/2 ClientConn loop did not exit after CloseIdleConnections: delta=%d", delta)
		}
	})

	t.Run("detects live HTTP/1.1 persistConn loops and drops to zero on CloseIdleConnections", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		tr := &http.Transport{}
		cl := &http.Client{Transport: tr}
		before := baselineHTTPTransportGoroutines(t, 2*time.Second)
		resp, err := cl.Get(srv.URL)
		if err != nil {
			tr.CloseIdleConnections()
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if live := countHTTPTransportGoroutines() - before; live < 2 {
			tr.CloseIdleConnections()
			t.Fatalf("scoped stack counter did not detect live HTTP/1.1 persistConn read/write loops: delta=%d", live)
		}
		tr.CloseIdleConnections()
		if delta := waitHTTPTransportGoroutineDelta(before, 2*time.Second); delta > 0 {
			t.Fatalf("HTTP/1.1 persistConn loops did not exit after CloseIdleConnections: delta=%d", delta)
		}
	})
}

func TestK8sCheckGoroutineLeak25Calls(t *testing.T) {
	cfg, protoH2 := newHTTP2CheckBenchServer(t, 0, nil)
	ctx := context.Background()
	now := time.Now()
	before := baselineHTTPTransportGoroutines(t, 2*time.Second)
	for range 25 {
		res := Check(ctx, cfg, now)
		if !res.OK() {
			t.Fatalf("Check failed: %+v", res)
		}
	}
	if protoH2.Load() == 0 {
		t.Fatal("expected HTTP/2 transport negotiation")
	}
	delta := waitHTTPTransportGoroutineDelta(before, 2*time.Second)
	t.Logf("25 Check() calls HTTP transport goroutine delta: before=%d after=%d delta=%+d", before, before+delta, delta)
	if delta > 0 {
		t.Fatalf("25 Check() calls leaked %d HTTP transport goroutines (before=%d after=%d)", delta, before, before+delta)
	}
}

func TestK8sBuildsReadyGoroutineLeak25Calls(t *testing.T) {
	cfg, protoH2 := newHTTP2CheckBenchServer(t, 0, nil)
	ctx := context.Background()
	before := baselineHTTPTransportGoroutines(t, 2*time.Second)
	for range 25 {
		reason, err := BuildsReady(ctx, cfg)
		if err != nil || reason != "" {
			t.Fatalf("BuildsReady = (%q, %v)", reason, err)
		}
	}
	if protoH2.Load() == 0 {
		t.Fatal("expected HTTP/2 transport negotiation")
	}
	delta := waitHTTPTransportGoroutineDelta(before, 2*time.Second)
	t.Logf("25 BuildsReady() calls HTTP transport goroutine delta: before=%d after=%d delta=%+d", before, before+delta, delta)
	if delta > 0 {
		t.Fatalf("25 BuildsReady() calls leaked %d HTTP transport goroutines (before=%d after=%d)", delta, before, before+delta)
	}
}

func TestK8sImageBuildsInstalledGoroutineLeak25Calls(t *testing.T) {
	cfg, protoH2 := newHTTP2CheckBenchServer(t, 0, nil)
	before := baselineHTTPTransportGoroutines(t, 2*time.Second)
	for range 25 {
		ok, err := ImageBuildsInstalled(cfg)
		if err != nil || !ok {
			t.Fatalf("ImageBuildsInstalled = (%v, %v)", ok, err)
		}
	}
	if protoH2.Load() == 0 {
		t.Fatal("expected HTTP/2 transport negotiation")
	}
	delta := waitHTTPTransportGoroutineDelta(before, 2*time.Second)
	t.Logf("25 ImageBuildsInstalled() calls HTTP transport goroutine delta: before=%d after=%d delta=%+d", before, before+delta, delta)
	if delta > 0 {
		t.Fatalf("25 ImageBuildsInstalled() calls leaked %d HTTP transport goroutines (before=%d after=%d)", delta, before, before+delta)
	}
}

func TestK8sCheckCanceledMidFlightNoLeak(t *testing.T) {
	var ssarHits atomic.Int32
	blocked := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"31","gitVersion":"v1.31.2"}`)
		case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
			if ssarHits.Add(1) >= 3 {
				select {
				case blocked <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
				case <-release:
				}
				return
			}
			var review authorizationv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&review)
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
			review.Status.Allowed = true
			_ = json.NewEncoder(w).Encode(review)
		default:
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer func() {
		close(release)
		srv.Close()
	}()

	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	parsed, err := Parse(Credential{
		Kind:      CredentialToken,
		APIServer: srv.URL,
		Token:     "cancel-token-1234",
		CAPEM:     caPEM,
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	before := baselineHTTPTransportGoroutines(t, 2*time.Second)

	for range 10 {
		ssarHits.Store(0)
		select {
		case <-blocked:
		default:
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan CheckResult, 1)
		start := time.Now()
		go func() {
			done <- Check(ctx, parsed.Config, time.Now())
		}()

		select {
		case <-blocked:
		case <-time.After(3 * time.Second):
			cancel()
			t.Fatal("Check did not reach blocked SSAR")
		}
		cancelStart := time.Now()
		cancel()

		select {
		case res := <-done:
			abortElapsed := time.Since(cancelStart)
			if res.OK() || res.Error == "" {
				t.Fatalf("canceled mid-flight Check must report error, got %+v", res)
			}
			if abortElapsed > time.Second {
				t.Fatalf("canceled Check took too long to abort: %v (total=%v)", abortElapsed, time.Since(start))
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Check ignored mid-flight context cancellation")
		}
	}

	delta := waitHTTPTransportGoroutineDelta(before, 2*time.Second)
	t.Logf("10 canceled mid-flight Check() calls HTTP transport goroutine delta: before=%d after=%d delta=%+d", before, before+delta, delta)
	if delta > 0 {
		t.Fatalf("10 canceled mid-flight Check() calls leaked %d HTTP transport goroutines (before=%d after=%d)", delta, before, before+delta)
	}
}
