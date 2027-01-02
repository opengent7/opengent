package k8s

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

type perf10WHCountingReader struct {
	inner     client.Reader
	gets      atomic.Int64
	lists     atomic.Int64
	qpsTicker <-chan time.Time
}

func (r *perf10WHCountingReader) throttle(ctx context.Context) error {
	if r.qpsTicker == nil {
		return nil
	}
	select {
	case <-r.qpsTicker:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *perf10WHCountingReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := r.throttle(ctx); err != nil {
		return err
	}
	r.gets.Add(1)
	return r.inner.Get(ctx, key, obj, opts...)
}

func (r *perf10WHCountingReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if err := r.throttle(ctx); err != nil {
		return err
	}
	r.lists.Add(1)
	return r.inner.List(ctx, list, opts...)
}

func BenchmarkPerf10WHWaitStopped(b *testing.B) {
	runCase := func(b *testing.B, concurrency int, qpsLimit int) {
		ctx := context.Background()
		scheme, err := ClientScheme()
		if err != nil {
			b.Fatal(err)
		}
		ns, err := NamespaceName(tenant, project)
		if err != nil {
			b.Fatal(err)
		}
		var totalDirectRPCs, totalCachedRPCs atomic.Int64
		var totalWallNS atomic.Int64

		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			instIDs := make([]string, concurrency)
			objs := make([]client.Object, 0, concurrency)
			for i := range concurrency {
				id := ids.New(ids.Instance)
				name, err := InstanceName(id)
				if err != nil {
					b.Fatal(err)
				}
				instIDs[i] = id
				ai := &v1alpha1.AgentInstance{
					ObjectMeta: metav1.ObjectMeta{
						Name:      name,
						Namespace: ns,
						UID:       types.UID(fmt.Sprintf("uid-ws-%d", i)),
						Labels:    instanceLabels(v1alpha1.AgentInstanceSpec{InstanceID: id, TenantID: tenant, ProjectID: project}),
					},
					Spec: v1alpha1.AgentInstanceSpec{
						InstanceID: id,
						TenantID:   tenant,
						ProjectID:  project,
						Running:    false,
						AttemptID:  "op_stop.1",
					},
					Status: v1alpha1.AgentInstanceStatus{
						Phase:   v1alpha1.PhasePending,
						Message: "stopping",
					},
				}
				objs = append(objs, ai)
			}
			var cachedRPCs atomic.Int64
			backing := fake.NewClientBuilder().WithScheme(scheme).
				WithStatusSubresource(&v1alpha1.AgentInstance{}).
				WithObjects(objs...).Build()
			cachedCli := interceptor.NewClient(backing, interceptor.Funcs{
				Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					cachedRPCs.Add(1)
					return cl.Get(ctx, key, obj, opts...)
				},
				List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					cachedRPCs.Add(1)
					return cl.List(ctx, list, opts...)
				},
			})
			var qpsTicker *time.Ticker
			var qpsCh <-chan time.Time
			if qpsLimit > 0 {
				qpsTicker = time.NewTicker(time.Second / time.Duration(qpsLimit))
				qpsCh = qpsTicker.C
			}
			directReader := &perf10WHCountingReader{inner: backing, qpsTicker: qpsCh}
			cl := NewCluster(cachedCli).WithAPIReader(directReader)
			for _, obj := range objs {
				cl.rememberObject(obj.(*v1alpha1.AgentInstance), true)
			}

			settleDone := make(chan struct{})
			go func() {
				defer close(settleDone)
				time.Sleep(900 * time.Millisecond)
				for _, obj := range objs {
					key := client.ObjectKeyFromObject(obj)
					cur := &v1alpha1.AgentInstance{}
					if err := backing.Get(ctx, key, cur); err == nil {
						cur.Status.Phase = v1alpha1.PhaseStopped
						cur.Status.ObservedAttemptID = "op_stop.1"
						cur.Status.Message = ""
						_ = backing.Status().Update(ctx, cur)
					}
				}
			}()

			b.StartTimer()
			t0 := time.Now()
			var wg sync.WaitGroup
			errCh := make(chan error, concurrency)
			wg.Add(concurrency)
			for _, id := range instIDs {
				go func(instID string) {
					defer wg.Done()
					res, err := cl.WaitStopped(ctx, instID, "op_stop.1")
					if err != nil {
						errCh <- err
						return
					}
					if res.Phase != v1alpha1.PhaseStopped {
						errCh <- fmt.Errorf("got phase %q", res.Phase)
					}
				}(id)
			}
			wg.Wait()
			totalWallNS.Add(time.Since(t0).Nanoseconds())
			b.StopTimer()
			<-settleDone
			if qpsTicker != nil {
				qpsTicker.Stop()
			}
			close(errCh)
			for err := range errCh {
				b.Fatal(err)
			}
			totalDirectRPCs.Add(directReader.gets.Load() + directReader.lists.Load())
			totalCachedRPCs.Add(cachedRPCs.Load())
		}
		b.ReportMetric(float64(totalDirectRPCs.Load())/float64(b.N), "direct_rpcs/op")
		b.ReportMetric(float64(totalCachedRPCs.Load())/float64(b.N), "cached_rpcs/op")
		b.ReportMetric(float64(totalWallNS.Load())/float64(b.N)/1e6, "wall_ms/op")
	}

	b.Run("Normal_50Concurrent_900msSettle", func(b *testing.B) {
		runCase(b, 50, 0)
	})
	b.Run("Bad_50Concurrent_QPSLimited80", func(b *testing.B) {
		runCase(b, 50, 80)
	})
}

func BenchmarkPerf10WHWaitGoneFor(b *testing.B) {
	runCase := func(b *testing.B, concurrency int, qpsLimit int) {
		ctx := context.Background()
		scheme, err := ClientScheme()
		if err != nil {
			b.Fatal(err)
		}
		ns, err := NamespaceName(tenant, project)
		if err != nil {
			b.Fatal(err)
		}
		var totalDirectRPCs, totalCachedRPCs atomic.Int64
		var totalWallNS atomic.Int64

		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			instIDs := make([]string, concurrency)
			pods := make([]*corev1.Pod, concurrency)
			pvcs := make([]*corev1.PersistentVolumeClaim, concurrency)
			objs := make([]client.Object, 0, concurrency*2)
			for i := range concurrency {
				id := ids.New(ids.Instance)
				name, err := InstanceName(id)
				if err != nil {
					b.Fatal(err)
				}
				instIDs[i] = id
				lbls := map[string]string{LabelManagedBy: ManagedBy, LabelInstance: id}
				pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name + "-0", Labels: lbls}}
				pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name + "-home", Labels: lbls}}
				pods[i] = pod
				pvcs[i] = pvc
				objs = append(objs, pod, pvc)
			}
			var cachedRPCs atomic.Int64
			backing := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
			cachedCli := interceptor.NewClient(backing, interceptor.Funcs{
				Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					cachedRPCs.Add(1)
					return cl.Get(ctx, key, obj, opts...)
				},
				List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					cachedRPCs.Add(1)
					return cl.List(ctx, list, opts...)
				},
			})
			var qpsTicker *time.Ticker
			var qpsCh <-chan time.Time
			if qpsLimit > 0 {
				qpsTicker = time.NewTicker(time.Second / time.Duration(qpsLimit))
				qpsCh = qpsTicker.C
			}
			directReader := &perf10WHCountingReader{inner: backing, qpsTicker: qpsCh}
			cl := NewCluster(cachedCli).WithAPIReader(directReader)

			deleteDone := make(chan struct{})
			go func() {
				defer close(deleteDone)
				time.Sleep(450 * time.Millisecond)
				for _, pod := range pods {
					_ = backing.Delete(ctx, pod)
				}
				time.Sleep(450 * time.Millisecond)
				for _, pvc := range pvcs {
					_ = backing.Delete(ctx, pvc)
				}
			}()

			b.StartTimer()
			t0 := time.Now()
			var wg sync.WaitGroup
			errCh := make(chan error, concurrency)
			wg.Add(concurrency)
			for _, id := range instIDs {
				go func(instID string) {
					defer wg.Done()
					verified, err := cl.WaitGoneFor(ctx, tenant, project, instID)
					if err != nil {
						errCh <- err
						return
					}
					if !verified {
						errCh <- fmt.Errorf("WaitGoneFor(%s) verified=false", instID)
					}
				}(id)
			}
			wg.Wait()
			totalWallNS.Add(time.Since(t0).Nanoseconds())
			b.StopTimer()
			<-deleteDone
			if qpsTicker != nil {
				qpsTicker.Stop()
			}
			close(errCh)
			for err := range errCh {
				b.Fatal(err)
			}
			totalDirectRPCs.Add(directReader.gets.Load() + directReader.lists.Load())
			totalCachedRPCs.Add(cachedRPCs.Load())
		}
		b.ReportMetric(float64(totalDirectRPCs.Load())/float64(b.N), "direct_rpcs/op")
		b.ReportMetric(float64(totalCachedRPCs.Load())/float64(b.N), "cached_rpcs/op")
		b.ReportMetric(float64(totalWallNS.Load())/float64(b.N)/1e6, "wall_ms/op")
	}

	b.Run("Normal_50Concurrent_900msDelete", func(b *testing.B) {
		runCase(b, 50, 0)
	})
	b.Run("Bad_50Concurrent_QPSLimited120", func(b *testing.B) {
		runCase(b, 50, 120)
	})
}

func BenchmarkPerf10WHClusterEnsure(b *testing.B) {
	ctx := context.Background()
	scheme, err := ClientScheme()
	if err != nil {
		b.Fatal(err)
	}
	nsObj, err := RenderNamespace(tenant, project, NamespaceQuota{})
	if err != nil {
		b.Fatal(err)
	}
	var totalDryRuns, totalNSApplies, totalWrites atomic.Int64

	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		var dryRuns, nsApplies, writes atomic.Int64
		fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(nsObj.Namespace.DeepCopy()).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					co := &client.CreateOptions{}
					for _, o := range opts {
						o.ApplyToCreate(co)
					}
					if len(co.DryRun) > 0 {
						dryRuns.Add(1)
					} else {
						writes.Add(1)
					}
					return cl.Create(ctx, obj, opts...)
				},
				Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					po := &client.PatchOptions{}
					for _, o := range opts {
						o.ApplyToPatch(po)
					}
					if len(po.DryRun) > 0 {
						dryRuns.Add(1)
					} else {
						writes.Add(1)
					}
					return cl.Patch(ctx, obj, patch, opts...)
				},
				Apply: func(ctx context.Context, cl client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
					writes.Add(1)
					if u, ok := obj.(interface{ UnstructuredContent() map[string]any }); ok && u.UnstructuredContent()["kind"] == "Namespace" {
						nsApplies.Add(1)
					}
					return cl.Apply(ctx, obj, opts...)
				},
			}).Build()
		cl := NewCluster(fc).WithAPIReader(fc)
		specs := make([]EnsureSpec, 50)
		for i := range specs {
			opID := ids.New(ids.Operation)
			specs[i] = EnsureSpec{
				AttemptID:       opID + ".1",
				FenceSeq:        1,
				InstanceID:      ids.New(ids.Instance),
				TenantID:        tenant,
				ProjectID:       project,
				Image:           "registry.example/runtime:v1",
				Resources:       v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
				HostUsers:       ptr(false),
				AllowCreateData: ptr(true),
				DataOwnerOpID:   opID,
			}
		}
		b.StartTimer()
		for _, spec := range specs {
			if _, err := cl.Ensure(ctx, spec); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		totalDryRuns.Add(dryRuns.Load())
		totalNSApplies.Add(nsApplies.Load())
		totalWrites.Add(writes.Load())
	}
	b.ReportMetric(float64(totalDryRuns.Load())/float64(b.N), "dryruns/op")
	b.ReportMetric(float64(totalNSApplies.Load())/float64(b.N), "ns_applies/op")
	b.ReportMetric(float64(totalWrites.Load())/float64(b.N), "writes/op")
}

func BenchmarkPerf10WHReconcileDurable(b *testing.B) {
	ctx := context.Background()
	scheme, err := ClientScheme()
	if err != nil {
		b.Fatal(err)
	}
	ns, err := NamespaceName(tenant, project)
	if err != nil {
		b.Fatal(err)
	}
	const instanceCount = 200
	const ticks = 10

	objs := make([]client.Object, 0, instanceCount*7)
	reqs := make([]reconcile.Request, 0, instanceCount)
	for i := range instanceCount {
		instID := ids.New(ids.Instance)
		name, err := InstanceName(instID)
		if err != nil {
			b.Fatal(err)
		}
		opID := ids.New(ids.Operation)
		ai := &v1alpha1.AgentInstance{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: ns,
				UID:       types.UID(fmt.Sprintf("uid-dur-%03d", i)),
			},
			Spec: v1alpha1.AgentInstanceSpec{
				InstanceID:      instID,
				TenantID:        tenant,
				ProjectID:       project,
				Image:           "registry.example/runtime:v1",
				Resources:       v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
				Running:         true,
				AttemptID:       opID + ".1",
				AllowCreateData: ptr(true),
				DataOwnerOpID:   opID,
			},
		}
		ai.Labels = instanceLabels(ai.Spec)
		res, err := RenderInstance(ai)
		if err != nil {
			b.Fatal(err)
		}
		owner := *metav1.NewControllerRef(ai, v1alpha1.GroupVersion.WithKind("AgentInstance"))
		res.PVC.UID = types.UID(fmt.Sprintf("pvc-dur-%03d", i))
		res.PVC.OwnerReferences = []metav1.OwnerReference{owner}
		res.PVC.Annotations = homeAnnotations(ai)
		res.Service.OwnerReferences = []metav1.OwnerReference{owner}
		res.NetworkPolicy.OwnerReferences = []metav1.OwnerReference{owner}
		res.StatefulSet.OwnerReferences = []metav1.OwnerReference{owner}
		res.StatefulSet.Generation = 1
		res.StatefulSet.Status.ObservedGeneration = 1
		ai.Status.HomePVCUID = string(res.PVC.UID)
		ai.Status.DataCreationConsumed = true
		ai.Status.DataOwnerOpID = opID
		ai.Status.Phase = v1alpha1.PhasePending
		ai.Status.Message = "starting"

		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name + "-0", Labels: instanceLabels(ai.Spec)},
			Status:     corev1.PodStatus{Phase: corev1.PodPending},
		}
		sec, err := RenderBootstrapSecretForAttempt(tenant, project, instID, ai.Spec.AttemptID, map[string]string{"OPENGENT_TUNNEL_TOKEN": "tok"})
		if err != nil {
			b.Fatal(err)
		}
		sec.OwnerReferences = []metav1.OwnerReference{owner}
		objs = append(objs, ai, res.PVC, res.Service, res.NetworkPolicy, res.StatefulSet, pod, sec)
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ai)})
	}

	var totalCalls, ssaPatches, secretPatches atomic.Int64
	backing := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.AgentInstance{}).
		WithObjects(objs...).Build()
	cachedCli := interceptor.NewClient(backing, interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			totalCalls.Add(1)
			return cl.Get(ctx, key, obj, opts...)
		},
		Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			totalCalls.Add(1)
			if _, ok := obj.(*corev1.Secret); ok {
				secretPatches.Add(1)
			}
			return cl.Patch(ctx, obj, patch, opts...)
		},
		Apply: func(ctx context.Context, cl client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
			totalCalls.Add(1)
			ssaPatches.Add(1)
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
	directReader := &perf10WHCountingReader{inner: backing}

	b.ResetTimer()
	for range b.N {
		rec := &Reconciler{Client: cachedCli, Reader: directReader}
		for range ticks {
			for _, req := range reqs {
				if _, err := rec.Reconcile(ctx, req); err != nil {
					b.Fatal(err)
				}
			}
		}
	}
	b.ReportMetric(float64(totalCalls.Load()+directReader.gets.Load())/float64(b.N), "api_calls/op")
	b.ReportMetric(float64(ssaPatches.Load())/float64(b.N), "ssa_patches/op")
	b.ReportMetric(float64(secretPatches.Load())/float64(b.N), "secret_patches/op")
	b.ReportMetric(float64(directReader.gets.Load())/float64(b.N), "direct_gets/op")
}

func BenchmarkPerf10WHReconcileEphemeral(b *testing.B) {
	ctx := context.Background()
	scheme, err := ClientScheme()
	if err != nil {
		b.Fatal(err)
	}
	ns, err := NamespaceName(tenant, project)
	if err != nil {
		b.Fatal(err)
	}
	const podCount = 100
	const ticks = 10

	objCap := podCount*3 + 1
	objs := make([]client.Object, 0, objCap)
	reqs := make([]reconcile.Request, 0, podCount)
	objs = append(objs, renderEphemeralNetworkPolicy(ns))
	for i := range podCount {
		instID := ids.New(ids.Instance)
		name, err := InstanceName(instID)
		if err != nil {
			b.Fatal(err)
		}
		ai := &v1alpha1.AgentInstance{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: ns,
				UID:       types.UID(fmt.Sprintf("uid-eph-%03d", i)),
			},
			Spec: v1alpha1.AgentInstanceSpec{
				InstanceID: instID,
				TenantID:   tenant,
				ProjectID:  project,
				Image:      "registry.example/runtime:v1",
				Resources:  v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
				Running:    true,
				Ephemeral:  true,
				AttemptID:  fmt.Sprintf("op_eph_%03d.1", i),
			},
		}
		ai.Labels = instanceLabels(ai.Spec)
		res, err := RenderInstance(ai)
		if err != nil {
			b.Fatal(err)
		}
		owner := *metav1.NewControllerRef(ai, v1alpha1.GroupVersion.WithKind("AgentInstance"))
		res.Pod.OwnerReferences = []metav1.OwnerReference{owner}
		res.Pod.Status.Phase = corev1.PodPending
		ai.Status.Phase = v1alpha1.PhasePending
		ai.Status.Message = "starting"
		sec, err := RenderBootstrapSecretForAttempt(tenant, project, instID, ai.Spec.AttemptID, map[string]string{"OPENGENT_TUNNEL_TOKEN": "tok"})
		if err != nil {
			b.Fatal(err)
		}
		sec.OwnerReferences = []metav1.OwnerReference{owner}
		objs = append(objs, ai, res.Pod, sec)
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ai)})
	}

	var totalCalls, npApplies, secretPatches atomic.Int64
	backing := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.AgentInstance{}).
		WithObjects(objs...).Build()
	cachedCli := interceptor.NewClient(backing, interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			totalCalls.Add(1)
			return cl.Get(ctx, key, obj, opts...)
		},
		Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			totalCalls.Add(1)
			if _, ok := obj.(*corev1.Secret); ok {
				secretPatches.Add(1)
			}
			return cl.Patch(ctx, obj, patch, opts...)
		},
		Apply: func(ctx context.Context, cl client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
			totalCalls.Add(1)
			if u, ok := obj.(interface{ UnstructuredContent() map[string]any }); ok && u.UnstructuredContent()["kind"] == "NetworkPolicy" {
				npApplies.Add(1)
				return nil
			}
			return cl.Apply(ctx, obj, opts...)
		},
	})
	directReader := &perf10WHCountingReader{inner: backing}

	b.ResetTimer()
	for range b.N {
		rec := &Reconciler{Client: cachedCli, Reader: directReader}
		for range ticks {
			for _, req := range reqs {
				if _, err := rec.Reconcile(ctx, req); err != nil {
					b.Fatal(err)
				}
			}
		}
	}
	b.ReportMetric(float64(totalCalls.Load()+directReader.gets.Load())/float64(b.N), "api_calls/op")
	b.ReportMetric(float64(npApplies.Load())/float64(b.N), "np_applies/op")
	b.ReportMetric(float64(secretPatches.Load())/float64(b.N), "secret_patches/op")
}

func TestPerf10WHWaitStoppedCachedQuorumAndStalledWatchFallback(t *testing.T) {
	ctx := context.Background()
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
	makeAI := func(phase, obsAttempt string) *v1alpha1.AgentInstance {
		return &v1alpha1.AgentInstance{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: ns,
				UID:       "uid-ws-test",
				Labels:    instanceLabels(v1alpha1.AgentInstanceSpec{InstanceID: instance, TenantID: tenant, ProjectID: project}),
			},
			Spec: v1alpha1.AgentInstanceSpec{
				InstanceID: instance,
				TenantID:   tenant,
				ProjectID:  project,
				Running:    false,
				AttemptID:  "op_stop.1",
			},
			Status: v1alpha1.AgentInstanceStatus{
				Phase:             phase,
				ObservedAttemptID: obsAttempt,
			},
		}
	}

	t.Run("zero_direct_rpcs_while_pending_then_single_quorum_confirm", func(t *testing.T) {
		backing := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.AgentInstance{}).
			WithObjects(makeAI(v1alpha1.PhasePending, "")).Build()
		direct := &perf10WHCountingReader{inner: backing}
		cl := NewCluster(backing).WithAPIReader(direct)
		cl.waitPollInitial = 10 * time.Millisecond
		cl.waitPollMax = 20 * time.Millisecond
		cl.waitDirectMax = 5 * time.Second
		cl.rememberObject(makeAI(v1alpha1.PhasePending, ""), true)

		go func() {
			time.Sleep(45 * time.Millisecond)
			cur := &v1alpha1.AgentInstance{}
			if gerr := backing.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, cur); gerr == nil {
				cur.Status.Phase = v1alpha1.PhaseStopped
				cur.Status.ObservedAttemptID = "op_stop.1"
				_ = backing.Status().Update(ctx, cur)
			}
		}()

		res, werr := cl.WaitStopped(ctx, instance, "op_stop.1")
		if werr != nil || res.Phase != v1alpha1.PhaseStopped {
			t.Fatalf("WaitStopped = (%+v, %v), want PhaseStopped", res, werr)
		}
		if got := direct.gets.Load() + direct.lists.Load(); got != 1 {
			t.Fatalf("expected exactly 1 final direct quorum RPC, got %d", got)
		}
	})

	t.Run("stale_cached_stopped_rejected_until_live_settles", func(t *testing.T) {
		cacheCli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(makeAI(v1alpha1.PhaseStopped, "op_stop.1")).Build()
		liveCli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.AgentInstance{}).
			WithObjects(makeAI(v1alpha1.PhasePending, "")).Build()
		direct := &perf10WHCountingReader{inner: liveCli}
		cl := NewCluster(cacheCli).WithAPIReader(direct)
		cl.waitPollInitial = 10 * time.Millisecond
		cl.waitPollMax = 20 * time.Millisecond
		cl.waitDirectMax = 5 * time.Second
		cl.rememberObject(makeAI(v1alpha1.PhasePending, ""), true)

		shortCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
		defer cancel()
		if res, werr := cl.WaitStopped(shortCtx, instance, "op_stop.1"); !errors.Is(werr, context.DeadlineExceeded) {
			t.Fatalf("stale cache stopped returned (%+v, %v), want DeadlineExceeded", res, werr)
		}
		if direct.gets.Load() == 0 {
			t.Fatal("expected direct quorum confirmation to reject stale cache")
		}
	})

	t.Run("stalled_watch_recovers_via_slow_direct_fallback", func(t *testing.T) {
		staleCache := fake.NewClientBuilder().WithScheme(scheme).WithObjects(makeAI(v1alpha1.PhasePending, "")).Build()
		liveCli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(makeAI(v1alpha1.PhaseStopped, "op_stop.1")).Build()
		direct := &perf10WHCountingReader{inner: liveCli}
		cl := NewCluster(staleCache).WithAPIReader(direct)
		cl.waitPollInitial = 5 * time.Millisecond
		cl.waitPollMax = 10 * time.Millisecond
		cl.waitDirectMax = 35 * time.Millisecond
		cl.rememberObject(makeAI(v1alpha1.PhasePending, ""), true)

		waitCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		res, werr := cl.WaitStopped(waitCtx, instance, "op_stop.1")
		if werr != nil || res.Phase != v1alpha1.PhaseStopped {
			t.Fatalf("stalled watch WaitStopped = (%+v, %v), want PhaseStopped", res, werr)
		}
		if direct.gets.Load() != 1 {
			t.Fatalf("expected 1 direct fallback RPC, got %d", direct.gets.Load())
		}
	})
}

func TestPerf10WHWaitGoneForCachedPollingQuorumAndOrphanSecretWipe(t *testing.T) {
	ctx := context.Background()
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
	secName, err := BootstrapSecretName(instance)
	if err != nil {
		t.Fatal(err)
	}
	lbls := instanceLabels(v1alpha1.AgentInstanceSpec{InstanceID: instance, TenantID: tenant, ProjectID: project})

	t.Run("skips_direct_while_pvc_cached_then_quorum_verifies_and_wipes_secret", func(t *testing.T) {
		pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name + "-home", Labels: lbls}}
		orphan := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: secName, Labels: lbls},
			Data:       map[string][]byte{"OPENGENT_TUNNEL_TOKEN": []byte("tok")},
		}
		backing := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pvc, orphan).Build()
		direct := &perf10WHCountingReader{inner: backing}
		cl := NewCluster(backing).WithAPIReader(direct)
		cl.waitPollInitial = 10 * time.Millisecond
		cl.waitPollMax = 20 * time.Millisecond
		cl.waitDirectMax = 5 * time.Second

		go func() {
			time.Sleep(45 * time.Millisecond)
			_ = backing.Delete(ctx, pvc)
		}()

		verified, werr := cl.WaitGoneFor(ctx, tenant, project, instance)
		if werr != nil || !verified {
			t.Fatalf("WaitGoneFor = (%v, %v), want (true, nil)", verified, werr)
		}
		if direct.gets.Load() == 0 {
			t.Fatal("expected final direct quorum verification")
		}
		probe := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: secName}}
		if perr := backing.Patch(ctx, probe, client.RawPatch(types.MergePatchType, []byte("{}"))); perr != nil {
			t.Fatal(perr)
		}
		if len(probe.Data) != 0 {
			t.Fatalf("orphan secret not wiped: %v", probe.Data)
		}
	})

	t.Run("stale_empty_cache_blocked_by_direct_quorum_pvc", func(t *testing.T) {
		emptyCache := fake.NewClientBuilder().WithScheme(scheme).Build()
		livePVC := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name + "-home", Labels: lbls}}
		liveCli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(livePVC).Build()
		cl := NewCluster(emptyCache).WithAPIReader(liveCli)
		cl.waitPollInitial = 10 * time.Millisecond
		cl.waitPollMax = 20 * time.Millisecond
		cl.waitDirectMax = 5 * time.Second

		shortCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
		defer cancel()
		if verified, werr := cl.WaitGoneFor(shortCtx, tenant, project, instance); !errors.Is(werr, context.DeadlineExceeded) || verified {
			t.Fatalf("stale empty cache WaitGoneFor = (%v, %v), want (false, DeadlineExceeded)", verified, werr)
		}
	})

	t.Run("stalled_cache_recovers_via_slow_direct_fallback", func(t *testing.T) {
		stalePVC := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name + "-home", Labels: lbls}}
		staleCache := fake.NewClientBuilder().WithScheme(scheme).WithObjects(stalePVC).Build()
		liveCli := fake.NewClientBuilder().WithScheme(scheme).Build()
		cl := NewCluster(staleCache).WithAPIReader(liveCli)
		cl.waitPollInitial = 5 * time.Millisecond
		cl.waitPollMax = 10 * time.Millisecond
		cl.waitDirectMax = 35 * time.Millisecond

		waitCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		verified, werr := cl.WaitGoneFor(waitCtx, tenant, project, instance)
		if werr != nil || !verified {
			t.Fatalf("stalled cache WaitGoneFor = (%v, %v), want (true, nil)", verified, werr)
		}
	})

	t.Run("stale_cache_namespace_a_never_hides_live_cr_in_namespace_b", func(t *testing.T) {
		tenantA := "tnt_01m53qq6ecc85a2rp0000000aa"
		projectA := "prj_01m53qq6ecc85a2rp0000000aa"
		tenantB := "tnt_01m53qq6ecc85a2rp0000000bb"
		projectB := "prj_01m53qq6ecc85a2rp0000000bb"
		nsA, err := NamespaceName(tenantA, projectA)
		if err != nil {
			t.Fatal(err)
		}
		nsB, err := NamespaceName(tenantB, projectB)
		if err != nil {
			t.Fatal(err)
		}
		instID := ids.New(ids.Instance)
		instName, err := InstanceName(instID)
		if err != nil {
			t.Fatal(err)
		}
		staleAI := &v1alpha1.AgentInstance{
			ObjectMeta: metav1.ObjectMeta{
				Name:      instName,
				Namespace: nsA,
				Labels:    instanceLabels(v1alpha1.AgentInstanceSpec{InstanceID: instID, TenantID: tenantA, ProjectID: projectA}),
			},
			Spec: v1alpha1.AgentInstanceSpec{InstanceID: instID, TenantID: tenantA, ProjectID: projectA},
		}
		liveAI := &v1alpha1.AgentInstance{
			ObjectMeta: metav1.ObjectMeta{
				Name:      instName,
				Namespace: nsB,
				Labels:    instanceLabels(v1alpha1.AgentInstanceSpec{InstanceID: instID, TenantID: tenantB, ProjectID: projectB}),
			},
			Spec: v1alpha1.AgentInstanceSpec{InstanceID: instID, TenantID: tenantB, ProjectID: projectB},
		}
		staleCache := fake.NewClientBuilder().WithScheme(scheme).WithObjects(staleAI).Build()
		liveCli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(liveAI).Build()
		cl := NewCluster(staleCache).WithAPIReader(liveCli)
		cl.waitPollInitial = 10 * time.Millisecond
		cl.waitPollMax = 15 * time.Millisecond
		cl.waitDirectMax = 5 * time.Second

		go func() {
			time.Sleep(25 * time.Millisecond)
			_ = staleCache.Delete(ctx, staleAI)
		}()

		shortCtx, cancel := context.WithTimeout(ctx, 90*time.Millisecond)
		defer cancel()
		verified, werr := cl.WaitGoneFor(shortCtx, "", "", instID)
		if !errors.Is(werr, context.DeadlineExceeded) || verified {
			t.Fatalf("WaitGoneFor with stale cache nsA and live CR in nsB = (%v, %v), want (false, DeadlineExceeded)", verified, werr)
		}
	})
}

func TestPerf10WHClusterEnsureNamespaceSkipAndCRDCacheInvalidation(t *testing.T) {
	ctx := context.Background()
	scheme, err := ClientScheme()
	if err != nil {
		t.Fatal(err)
	}
	nsObj, err := RenderNamespace(tenant, project, NamespaceQuota{})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("skips_matching_namespace_reapplies_on_label_drift", func(t *testing.T) {
		var nsApplies atomic.Int64
		fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(nsObj.Namespace.DeepCopy()).
			WithInterceptorFuncs(interceptor.Funcs{
				Apply: func(ctx context.Context, cl client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
					if u, ok := obj.(interface{ UnstructuredContent() map[string]any }); ok && u.UnstructuredContent()["kind"] == "Namespace" {
						nsApplies.Add(1)
					}
					return cl.Apply(ctx, obj, opts...)
				},
			}).Build()
		cl := NewCluster(fc).WithAPIReader(fc)
		s1 := ensureSpec("", false)
		s1.InstanceID = ids.New(ids.Instance)
		if _, err := cl.Ensure(ctx, s1); err != nil {
			t.Fatal(err)
		}
		if nsApplies.Load() != 0 {
			t.Fatalf("matching cached Namespace triggered %d Apply calls, want 0", nsApplies.Load())
		}

		drifted := &corev1.Namespace{}
		if err := fc.Get(ctx, client.ObjectKey{Name: nsObj.Namespace.Name}, drifted); err != nil {
			t.Fatal(err)
		}
		delete(drifted.Labels, "pod-security.kubernetes.io/enforce")
		if err := fc.Update(ctx, drifted); err != nil {
			t.Fatal(err)
		}
		s2 := ensureSpec("", false)
		s2.InstanceID = ids.New(ids.Instance)
		if _, err := cl.Ensure(ctx, s2); err != nil {
			t.Fatal(err)
		}
		if nsApplies.Load() != 1 {
			t.Fatalf("drifted Namespace Apply count = %d, want 1", nsApplies.Load())
		}
	})

	t.Run("tunnel_only_never_gets_namespace", func(t *testing.T) {
		var nsGets atomic.Int64
		fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(nsObj.Namespace.DeepCopy()).
			WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*corev1.Namespace); ok {
						nsGets.Add(1)
						return apierrors.NewForbidden(schema.GroupResource{Resource: "namespaces"}, key.Name, errors.New("forbidden"))
					}
					return cl.Get(ctx, key, obj, opts...)
				},
			}).Build()
		cl := NewCluster(fc).WithAPIReader(fc).WithTunnelOnly(true)
		s := ensureSpec("", false)
		s.InstanceID = ids.New(ids.Instance)
		if _, err := cl.Ensure(ctx, s); err != nil {
			t.Fatalf("tunnelOnly Ensure failed: %v", err)
		}
		if nsGets.Load() != 0 {
			t.Fatalf("tunnelOnly Ensure issued %d Namespace Get calls, want 0", nsGets.Load())
		}
	})

	t.Run("protection_sensitive_ensure_preserves_prewrite_dryrun", func(t *testing.T) {
		var dryRuns, realCreates atomic.Int64
		var downgrade atomic.Bool
		fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(nsObj.Namespace.DeepCopy()).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					co := &client.CreateOptions{}
					for _, o := range opts {
						o.ApplyToCreate(co)
					}
					if len(co.DryRun) > 0 {
						dryRuns.Add(1)
					} else if _, ok := obj.(*v1alpha1.AgentInstance); ok {
						realCreates.Add(1)
					}
					if ai, ok := obj.(*v1alpha1.AgentInstance); ok && downgrade.Load() {
						ai.Spec.HostUsers = nil
					}
					return cl.Create(ctx, obj, opts...)
				},
			}).Build()
		cl := NewCluster(fc).WithAPIReader(fc)
		for range 3 {
			opID := ids.New(ids.Operation)
			s := EnsureSpec{
				AttemptID:       opID + ".1",
				FenceSeq:        1,
				InstanceID:      ids.New(ids.Instance),
				TenantID:        tenant,
				ProjectID:       project,
				Image:           "registry.example/runtime:v1",
				Resources:       v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
				HostUsers:       ptr(false),
				AllowCreateData: ptr(true),
				DataOwnerOpID:   opID,
			}
			if _, err := cl.Ensure(ctx, s); err != nil {
				t.Fatal(err)
			}
		}
		if dryRuns.Load() != 3 {
			t.Fatalf("expected pre-write DryRunAll on every protection-sensitive Ensure, got %d", dryRuns.Load())
		}

		downgrade.Store(true)
		realCreates.Store(0)
		opBad := ids.New(ids.Operation)
		sBad := EnsureSpec{
			AttemptID:       opBad + ".1",
			FenceSeq:        1,
			InstanceID:      ids.New(ids.Instance),
			TenantID:        tenant,
			ProjectID:       project,
			Image:           "registry.example/runtime:v1",
			Resources:       v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
			HostUsers:       ptr(false),
			AllowCreateData: ptr(true),
			DataOwnerOpID:   opBad,
		}
		if _, err := cl.Ensure(ctx, sBad); !errors.Is(err, ErrUserNamespacesUnsupported) {
			t.Fatalf("downgraded CRD Ensure = %v, want ErrUserNamespacesUnsupported", err)
		}
		if realCreates.Load() != 0 {
			t.Fatalf("pre-write DryRunAll must reject downgraded CRD before real Create, got %d real creates", realCreates.Load())
		}
	})
}

func TestPerf10WHReconcileSkipAndDriftMatrix(t *testing.T) {
	ctx := context.Background()
	scheme, err := ClientScheme()
	if err != nil {
		t.Fatal(err)
	}
	ns, err := NamespaceName(tenant, project)
	if err != nil {
		t.Fatal(err)
	}

	buildFixture := func(t *testing.T, mutate func(ai *v1alpha1.AgentInstance, pvc *corev1.PersistentVolumeClaim, svc *corev1.Service, np *networkingv1.NetworkPolicy, sts *appsv1.StatefulSet)) (*Reconciler, reconcile.Request, *atomic.Int64, *atomic.Int64, *perf10WHCountingReader, client.Client) {
		t.Helper()
		instID := ids.New(ids.Instance)
		name, err := InstanceName(instID)
		if err != nil {
			t.Fatal(err)
		}
		opID := ids.New(ids.Operation)
		ai := &v1alpha1.AgentInstance{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: ns,
				UID:       types.UID("uid-" + name),
			},
			Spec: v1alpha1.AgentInstanceSpec{
				InstanceID:      instID,
				TenantID:        tenant,
				ProjectID:       project,
				Image:           "registry.example/runtime:v1",
				Resources:       v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
				Running:         true,
				AttemptID:       opID + ".1",
				AllowCreateData: ptr(true),
				DataOwnerOpID:   opID,
			},
		}
		ai.Labels = instanceLabels(ai.Spec)
		res, err := RenderInstance(ai)
		if err != nil {
			t.Fatal(err)
		}
		owner := *metav1.NewControllerRef(ai, v1alpha1.GroupVersion.WithKind("AgentInstance"))
		res.PVC.UID = types.UID("pvc-" + name)
		res.PVC.OwnerReferences = []metav1.OwnerReference{owner}
		res.PVC.Annotations = homeAnnotations(ai)
		res.Service.OwnerReferences = []metav1.OwnerReference{owner}
		res.Service.Spec.Type = corev1.ServiceTypeClusterIP
		res.NetworkPolicy.OwnerReferences = []metav1.OwnerReference{owner}
		res.StatefulSet.OwnerReferences = []metav1.OwnerReference{owner}
		res.StatefulSet.Generation = 2
		res.StatefulSet.Status.ObservedGeneration = 2
		res.StatefulSet.Spec.Template.Spec.DNSPolicy = corev1.DNSClusterFirst
		res.StatefulSet.Spec.Template.Spec.Containers[0].TerminationMessagePath = "/dev/termination-log"
		res.StatefulSet.Spec.Template.Spec.Containers[0].TerminationMessagePolicy = corev1.TerminationMessageReadFile
		ai.Status.HomePVCUID = string(res.PVC.UID)
		ai.Status.DataCreationConsumed = true
		ai.Status.DataOwnerOpID = opID
		ai.Status.Phase = v1alpha1.PhasePending
		ai.Status.Message = "starting"

		if mutate != nil {
			mutate(ai, res.PVC, res.Service, res.NetworkPolicy, res.StatefulSet)
		}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name + "-0", Labels: instanceLabels(ai.Spec)},
			Status:     corev1.PodStatus{Phase: corev1.PodPending},
		}
		sec, err := RenderBootstrapSecretForAttempt(tenant, project, instID, ai.Spec.AttemptID, map[string]string{"OPENGENT_TUNNEL_TOKEN": "tok"})
		if err != nil {
			t.Fatal(err)
		}
		sec.OwnerReferences = []metav1.OwnerReference{owner}
		backing := fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(&v1alpha1.AgentInstance{}).
			WithObjects(ai, res.PVC, res.Service, res.NetworkPolicy, res.StatefulSet, pod, sec).Build()
		var ssaApplies, secretPatches atomic.Int64
		cachedCli := interceptor.NewClient(backing, interceptor.Funcs{
			Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if _, ok := obj.(*corev1.Secret); ok {
					secretPatches.Add(1)
				}
				return cl.Patch(ctx, obj, patch, opts...)
			},
			Apply: func(ctx context.Context, cl client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
				ssaApplies.Add(1)
				if u, ok := obj.(interface{ UnstructuredContent() map[string]any }); ok && u.UnstructuredContent()["kind"] == "NetworkPolicy" {
					np := &networkingv1.NetworkPolicy{}
					if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.UnstructuredContent(), np); err != nil {
						return err
					}
					existing := &networkingv1.NetworkPolicy{}
					if gerr := cl.Get(ctx, client.ObjectKeyFromObject(np), existing); gerr == nil {
						np.ResourceVersion = existing.ResourceVersion
						return cl.Update(ctx, np)
					}
					return cl.Create(ctx, np)
				}
				return cl.Apply(ctx, obj, opts...)
			},
		})
		direct := &perf10WHCountingReader{inner: backing}
		rec := &Reconciler{Client: cachedCli, Reader: direct}
		return rec, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ai)}, &ssaApplies, &secretPatches, direct, backing
	}

	t.Run("unchanged_with_k8s_defaults_skips_all_ssa_and_direct_gets", func(t *testing.T) {
		rec, req, ssaApplies, secretPatches, direct, _ := buildFixture(t, nil)
		for range 5 {
			if _, err := rec.Reconcile(ctx, req); err != nil {
				t.Fatal(err)
			}
		}
		if ssaApplies.Load() != 0 {
			t.Fatalf("unchanged steady reconcile issued %d SSA Applies, want 0", ssaApplies.Load())
		}
		if direct.gets.Load() != 0 {
			t.Fatalf("unchanged steady reconcile issued %d direct gets, want 0", direct.gets.Load())
		}
		if secretPatches.Load() != 1 {
			t.Fatalf("expected 1 Secret owner probe across 5 pending ticks, got %d", secretPatches.Load())
		}
	})

	driftCases := []struct {
		name           string
		wantMinApplies int64
		wantMinDirect  int64
		mutate         func(*v1alpha1.AgentInstance, *corev1.PersistentVolumeClaim, *corev1.Service, *networkingv1.NetworkPolicy, *appsv1.StatefulSet)
	}{
		{
			name:           "np_egress_port_removed",
			wantMinApplies: 1,
			wantMinDirect:  1,
			mutate: func(_ *v1alpha1.AgentInstance, _ *corev1.PersistentVolumeClaim, _ *corev1.Service, np *networkingv1.NetworkPolicy, _ *appsv1.StatefulSet) {
				np.Spec.Egress[0].Ports = np.Spec.Egress[0].Ports[:1]
			},
		},
		{
			name:           "np_rogue_egress_rule_added",
			wantMinApplies: 1,
			wantMinDirect:  1,
			mutate: func(_ *v1alpha1.AgentInstance, _ *corev1.PersistentVolumeClaim, _ *corev1.Service, np *networkingv1.NetworkPolicy, _ *appsv1.StatefulSet) {
				np.Spec.Egress = append(np.Spec.Egress, networkingv1.NetworkPolicyEgressRule{})
			},
		},
		{
			name:           "np_selector_drifted",
			wantMinApplies: 1,
			wantMinDirect:  1,
			mutate: func(_ *v1alpha1.AgentInstance, _ *corev1.PersistentVolumeClaim, _ *corev1.Service, np *networkingv1.NetworkPolicy, _ *appsv1.StatefulSet) {
				np.Spec.PodSelector.MatchLabels["extra"] = "bad"
			},
		},
		{
			name:           "np_owner_removed",
			wantMinApplies: 1,
			wantMinDirect:  1,
			mutate: func(_ *v1alpha1.AgentInstance, _ *corev1.PersistentVolumeClaim, _ *corev1.Service, np *networkingv1.NetworkPolicy, _ *appsv1.StatefulSet) {
				np.OwnerReferences = nil
			},
		},
		{
			name:           "svc_port_drifted",
			wantMinApplies: 1,
			wantMinDirect:  1,
			mutate: func(_ *v1alpha1.AgentInstance, _ *corev1.PersistentVolumeClaim, svc *corev1.Service, _ *networkingv1.NetworkPolicy, _ *appsv1.StatefulSet) {
				svc.Spec.Ports[0].TargetPort = intstr.FromInt32(9999)
			},
		},
		{
			name:           "svc_selector_drifted",
			wantMinApplies: 1,
			wantMinDirect:  1,
			mutate: func(_ *v1alpha1.AgentInstance, _ *corev1.PersistentVolumeClaim, svc *corev1.Service, _ *networkingv1.NetworkPolicy, _ *appsv1.StatefulSet) {
				svc.Spec.Selector["hijack"] = "true"
			},
		},
		{
			name:           "sts_image_changed",
			wantMinApplies: 1,
			wantMinDirect:  3,
			mutate: func(_ *v1alpha1.AgentInstance, _ *corev1.PersistentVolumeClaim, _ *corev1.Service, _ *networkingv1.NetworkPolicy, sts *appsv1.StatefulSet) {
				sts.Spec.Template.Spec.Containers[0].Image = "registry.example/runtime:old"
			},
		},
		{
			name:           "sts_replicas_drifted",
			wantMinApplies: 1,
			wantMinDirect:  3,
			mutate: func(_ *v1alpha1.AgentInstance, _ *corev1.PersistentVolumeClaim, _ *corev1.Service, _ *networkingv1.NetworkPolicy, sts *appsv1.StatefulSet) {
				sts.Spec.Replicas = ptr(int32(0))
			},
		},
		{
			name:           "sts_env_drifted",
			wantMinApplies: 1,
			wantMinDirect:  3,
			mutate: func(_ *v1alpha1.AgentInstance, _ *corev1.PersistentVolumeClaim, _ *corev1.Service, _ *networkingv1.NetworkPolicy, sts *appsv1.StatefulSet) {
				sts.Spec.Template.Spec.Containers[0].Env = append(sts.Spec.Template.Spec.Containers[0].Env, corev1.EnvVar{Name: "EXTRA", Value: "1"})
			},
		},
		{
			name:           "sts_security_context_drifted",
			wantMinApplies: 1,
			wantMinDirect:  3,
			mutate: func(_ *v1alpha1.AgentInstance, _ *corev1.PersistentVolumeClaim, _ *corev1.Service, _ *networkingv1.NetworkPolicy, sts *appsv1.StatefulSet) {
				sts.Spec.Template.Spec.Containers[0].SecurityContext.AllowPrivilegeEscalation = ptr(true)
			},
		},
		{
			name:           "sts_resources_drifted",
			wantMinApplies: 1,
			wantMinDirect:  3,
			mutate: func(_ *v1alpha1.AgentInstance, _ *corev1.PersistentVolumeClaim, _ *corev1.Service, _ *networkingv1.NetworkPolicy, sts *appsv1.StatefulSet) {
				sts.Spec.Template.Spec.Containers[0].Resources.Limits[corev1.ResourceCPU] = resource.MustParse("2")
			},
		},
		{
			name:           "pvc_size_grew_runs_ensure_home",
			wantMinApplies: 0,
			wantMinDirect:  1,
			mutate: func(ai *v1alpha1.AgentInstance, _ *corev1.PersistentVolumeClaim, _ *corev1.Service, _ *networkingv1.NetworkPolicy, _ *appsv1.StatefulSet) {
				ai.Spec.Resources.DiskBytes = 2 << 30
			},
		},
	}

	for _, tc := range driftCases {
		t.Run(tc.name, func(t *testing.T) {
			rec, req, ssaApplies, _, direct, _ := buildFixture(t, tc.mutate)
			if _, err := rec.Reconcile(ctx, req); err != nil {
				t.Fatalf("Reconcile(%s) failed: %v", tc.name, err)
			}
			if ssaApplies.Load() < tc.wantMinApplies {
				t.Fatalf("%s: ssaApplies=%d, want >= %d", tc.name, ssaApplies.Load(), tc.wantMinApplies)
			}
			if direct.gets.Load() < tc.wantMinDirect {
				t.Fatalf("%s: direct gets=%d, want >= %d", tc.name, direct.gets.Load(), tc.wantMinDirect)
			}
		})
	}

	t.Run("ephemeral_network_policy_drift_reapplies_immediately", func(t *testing.T) {
		instID := ids.New(ids.Instance)
		name, err := InstanceName(instID)
		if err != nil {
			t.Fatal(err)
		}
		ai := &v1alpha1.AgentInstance{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, UID: "uid-eph-drift"},
			Spec: v1alpha1.AgentInstanceSpec{
				InstanceID: instID,
				TenantID:   tenant,
				ProjectID:  project,
				Image:      "registry.example/runtime:v1",
				Resources:  v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
				Running:    true,
				Ephemeral:  true,
				AttemptID:  "op_eph_drift.1",
			},
		}
		ai.Labels = instanceLabels(ai.Spec)
		res, err := RenderInstance(ai)
		if err != nil {
			t.Fatal(err)
		}
		owner := *metav1.NewControllerRef(ai, v1alpha1.GroupVersion.WithKind("AgentInstance"))
		res.Pod.OwnerReferences = []metav1.OwnerReference{owner}
		np := renderEphemeralNetworkPolicy(ns)
		backing := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.AgentInstance{}).
			WithObjects(ai, res.Pod, np).Build()
		var npApplies atomic.Int64
		cli := interceptor.NewClient(backing, interceptor.Funcs{
			Apply: func(ctx context.Context, cl client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
				if u, ok := obj.(interface{ UnstructuredContent() map[string]any }); ok && u.UnstructuredContent()["kind"] == "NetworkPolicy" {
					npApplies.Add(1)
					return nil
				}
				return cl.Apply(ctx, obj, opts...)
			},
		})
		rec := &Reconciler{Client: cli, Reader: backing}
		req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ai)}
		if _, err := rec.Reconcile(ctx, req); err != nil {
			t.Fatal(err)
		}
		if npApplies.Load() != 0 {
			t.Fatalf("matching ephemeral NetworkPolicy applied %d times, want 0", npApplies.Load())
		}

		driftedNP := &networkingv1.NetworkPolicy{}
		if err := backing.Get(ctx, client.ObjectKeyFromObject(np), driftedNP); err != nil {
			t.Fatal(err)
		}
		driftedNP.Spec.Ingress = nil
		if err := backing.Update(ctx, driftedNP); err != nil {
			t.Fatal(err)
		}
		if _, err := rec.Reconcile(ctx, req); err != nil {
			t.Fatal(err)
		}
		if npApplies.Load() != 1 {
			t.Fatalf("drifted ephemeral NetworkPolicy must re-apply immediately, got %d", npApplies.Load())
		}
		_ = provider.ErrDataAuthorization
	})

	t.Run("split_cache_live_network_policy_deleted_or_modified_blocks_stale_skip_before_workload_start", func(t *testing.T) {
		for _, mode := range []string{"durable_deleted", "durable_modified", "ephemeral_deleted", "ephemeral_modified"} {
			t.Run(mode, func(t *testing.T) {
				isEphemeral := mode == "ephemeral_deleted" || mode == "ephemeral_modified"
				isModified := mode == "durable_modified" || mode == "ephemeral_modified"
				instID := ids.New(ids.Instance)
				name, err := InstanceName(instID)
				if err != nil {
					t.Fatal(err)
				}
				opID := ids.New(ids.Operation)
				ai := &v1alpha1.AgentInstance{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, UID: types.UID("uid-split-" + mode)},
					Spec: v1alpha1.AgentInstanceSpec{
						InstanceID: instID,
						TenantID:   tenant,
						ProjectID:  project,
						Image:      "registry.example/runtime:v1",
						Resources:  v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
						Running:    true,
						Ephemeral:  isEphemeral,
						AttemptID:  opID + ".1",
					},
				}
				if !isEphemeral {
					ai.Spec.AllowCreateData = ptr(true)
					ai.Spec.DataOwnerOpID = opID
				}
				ai.Labels = instanceLabels(ai.Spec)
				res, err := RenderInstance(ai)
				if err != nil {
					t.Fatal(err)
				}
				owner := *metav1.NewControllerRef(ai, v1alpha1.GroupVersion.WithKind("AgentInstance"))
				sec, err := RenderBootstrapSecretForAttempt(tenant, project, instID, ai.Spec.AttemptID, map[string]string{"OPENGENT_TUNNEL_TOKEN": "tok"})
				if err != nil {
					t.Fatal(err)
				}
				sec.OwnerReferences = []metav1.OwnerReference{owner}

				staleNP := res.NetworkPolicy.DeepCopy()
				if !isEphemeral {
					staleNP.OwnerReferences = []metav1.OwnerReference{owner}
				}
				cacheObjs := []client.Object{ai.DeepCopy(), staleNP, sec.DeepCopy()}
				liveObjs := []client.Object{ai.DeepCopy(), sec.DeepCopy()}
				if !isEphemeral {
					res.PVC.UID = types.UID("pvc-split-" + mode)
					res.PVC.OwnerReferences = []metav1.OwnerReference{owner}
					res.PVC.Annotations = homeAnnotations(ai)
					ai.Status.HomePVCUID = string(res.PVC.UID)
					ai.Status.DataCreationConsumed = true
					ai.Status.DataOwnerOpID = opID
					cacheObjs[0] = ai.DeepCopy()
					liveObjs[0] = ai.DeepCopy()
					res.Service.OwnerReferences = []metav1.OwnerReference{owner}
					cacheObjs = append(cacheObjs, res.PVC.DeepCopy(), res.Service.DeepCopy())
					liveObjs = append(liveObjs, res.PVC.DeepCopy(), res.Service.DeepCopy())
				}
				if isModified {
					modNP := staleNP.DeepCopy()
					modNP.Spec.Egress = nil
					liveObjs = append(liveObjs, modNP)
				}

				staleCache := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.AgentInstance{}).WithObjects(cacheObjs...).Build()
				liveBacking := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.AgentInstance{}).WithObjects(liveObjs...).Build()
				var npApplyOrder, workloadOrder atomic.Int64
				var seq atomic.Int64
				writeCli := interceptor.NewClient(liveBacking, interceptor.Funcs{
					Get: func(ctx context.Context, _ client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						return staleCache.Get(ctx, key, obj, opts...)
					},
					Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
						if _, ok := obj.(*corev1.Pod); ok {
							workloadOrder.Store(seq.Add(1))
						}
						return cl.Create(ctx, obj, opts...)
					},
					Apply: func(ctx context.Context, cl client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
						if u, ok := obj.(interface{ UnstructuredContent() map[string]any }); ok {
							switch u.UnstructuredContent()["kind"] {
							case "NetworkPolicy":
								npApplyOrder.Store(seq.Add(1))
								np := &networkingv1.NetworkPolicy{}
								if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.UnstructuredContent(), np); err != nil {
									return err
								}
								existing := &networkingv1.NetworkPolicy{}
								if gerr := cl.Get(ctx, client.ObjectKeyFromObject(np), existing); gerr == nil {
									np.ResourceVersion = existing.ResourceVersion
									return cl.Update(ctx, np)
								}
								return cl.Create(ctx, np)
							case "StatefulSet":
								workloadOrder.Store(seq.Add(1))
							}
						}
						return cl.Apply(ctx, obj, opts...)
					},
				})

				rec := &Reconciler{Client: writeCli, Reader: liveBacking}
				if _, err := rec.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ai)}); err != nil {
					t.Fatalf("Reconcile(%s) failed: %v", mode, err)
				}
				if npApplyOrder.Load() == 0 {
					t.Fatalf("%s: stale cached NetworkPolicy skipped Apply despite live deletion/modification", mode)
				}
				if workloadOrder.Load() == 0 || npApplyOrder.Load() > workloadOrder.Load() {
					t.Fatalf("%s: NetworkPolicy apply (order=%d) must precede workload creation/apply (order=%d)", mode, npApplyOrder.Load(), workloadOrder.Load())
				}
			})
		}
	})

	t.Run("secret_owner_cache_revalidates_before_workload_replacement_and_after_ttl", func(t *testing.T) {
		rec, req, _, secretPatches, _, backing := buildFixture(t, nil)
		curTime := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		rec.secretOwnerTTL = 15 * time.Second
		rec.nowFunc = func() time.Time { return curTime }

		if _, err := rec.Reconcile(ctx, req); err != nil {
			t.Fatal(err)
		}
		if secretPatches.Load() != 1 {
			t.Fatalf("initial reconcile secretPatches = %d, want 1", secretPatches.Load())
		}

		ai := &v1alpha1.AgentInstance{}
		if err := backing.Get(ctx, req.NamespacedName, ai); err != nil {
			t.Fatal(err)
		}
		secName, err := BootstrapSecretName(ai.Spec.InstanceID)
		if err != nil {
			t.Fatal(err)
		}
		if err := backing.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ai.Namespace, Name: secName}}); err != nil {
			t.Fatal(err)
		}
		replaced, err := RenderBootstrapSecretForAttempt(tenant, project, ai.Spec.InstanceID, ai.Spec.AttemptID, map[string]string{"OPENGENT_TUNNEL_TOKEN": "new-tok"})
		if err != nil {
			t.Fatal(err)
		}
		if err := backing.Create(ctx, replaced); err != nil {
			t.Fatal(err)
		}

		curTime = curTime.Add(20 * time.Second)
		if _, err := rec.Reconcile(ctx, req); err != nil {
			t.Fatalf("reconcile after TTL expiry failed: %v", err)
		}
		gotSec := &corev1.Secret{}
		if err := backing.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: secName}, gotSec); err != nil {
			t.Fatal(err)
		}
		if len(gotSec.OwnerReferences) != 1 || !hasInstanceController(gotSec, ai) {
			t.Fatalf("TTL expiry failed to reattach owner to same-attempt replaced secret: %+v", gotSec.OwnerReferences)
		}

		foreign := gotSec.DeepCopy()
		foreign.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: v1alpha1.GroupVersion.String(),
			Kind:       "AgentInstance",
			Name:       "other",
			UID:        "uid-foreign",
			Controller: ptr(true),
		}}
		if err := backing.Update(ctx, foreign); err != nil {
			t.Fatal(err)
		}
		sts := &appsv1.StatefulSet{}
		if err := backing.Get(ctx, req.NamespacedName, sts); err != nil {
			t.Fatal(err)
		}
		sts.Spec.Template.Spec.Containers[0].Image = "registry.example/runtime:stale"
		if err := backing.Update(ctx, sts); err != nil {
			t.Fatal(err)
		}
		if _, err := rec.Reconcile(ctx, req); err == nil {
			t.Fatal("workload replacement must force-revalidate secret ownership even inside TTL and reject foreign owner")
		}
	})
}
