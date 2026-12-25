package operator

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"

	"github.com/opengent7/opengent/server/internal/provider/k8s"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func benchmarkEgressSetup(b *testing.B, nPods int) (*Egress, []*corev1.Pod) {
	b.Helper()
	scheme, err := k8s.ClientScheme()
	if err != nil {
		b.Fatal(err)
	}
	objs := make([]client.Object, 0, nPods)
	pods := make([]*corev1.Pod, 0, nPods)
	instances := make([]*tunnelv1.EgressInstance, 0, nPods)
	for i := range nPods {
		id := fmt.Sprintf("ins_%04d", i)
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "og-tnt-prj",
				Name:      fmt.Sprintf("og-inst-%04d-0", i),
				Labels: map[string]string{
					k8s.LabelManagedBy: k8s.ManagedBy,
					k8s.LabelInstance:  id,
				},
				ResourceVersion: "1",
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				PodIP: fmt.Sprintf("10.244.%d.%d", (i/250)+1, (i%250)+2),
			},
		}
		objs = append(objs, pod)
		pods = append(pods, pod)
		instances = append(instances, &tunnelv1.EgressInstance{
			InstanceId: id,
			TenantId:   "tnt_bench",
			Policy:     "tnt_bench/prj_bench",
		})
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	e := NewEgress(c, k8s.SystemNamespace, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.SetPolicy(&tunnelv1.EgressPolicy{
		Version:   "v1",
		Instances: instances,
		Policies: map[string]*tunnelv1.EgressRules{
			"tnt_bench/prj_bench": {
				Rules: []*tunnelv1.EgressRule{{Domain: "api.example.com", Ports: []uint32{443}, Action: "allow"}},
			},
		},
	})
	if err := e.write(context.Background()); err != nil {
		b.Fatal(err)
	}
	return e, pods
}

func BenchmarkEgressPodStatusChurn(b *testing.B) {
	e, pods := benchmarkEgressSetup(b, 200)
	pred := e.podPredicate()
	basePod := pods[0]
	statusUpdates := make([]event.UpdateEvent, 500)
	for i := range statusUpdates {
		oldP := basePod.DeepCopy()
		oldP.ResourceVersion = fmt.Sprintf("%d", i+1)
		newP := basePod.DeepCopy()
		newP.ResourceVersion = fmt.Sprintf("%d", i+2)
		newP.Status.Conditions = []corev1.PodCondition{{
			Type:    corev1.PodReady,
			Status:  corev1.ConditionTrue,
			Message: fmt.Sprintf("heartbeat-%d", i),
		}}
		statusUpdates[i] = event.UpdateEvent{ObjectOld: oldP, ObjectNew: newP}
	}
	ctx := context.Background()
	var rebuilds int64
	b.ResetTimer()
	for range b.N {
		for _, ev := range statusUpdates {
			if pred.Update(ev) {
				if err := e.write(ctx); err != nil {
					b.Fatal(err)
				}
				rebuilds++
			}
		}
	}
	b.ReportMetric(float64(rebuilds)/float64(b.N), "rebuilds/op")
}

func BenchmarkEgressProxyIP(b *testing.B) {
	scheme, err := k8s.ClientScheme()
	if err != nil {
		b.Fatal(err)
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: k8s.SystemNamespace, Name: k8s.EgressService},
		Spec:       corev1.ServiceSpec{ClusterIP: "10.96.0.53"},
	}
	var gets atomic.Int64
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(svc).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			gets.Add(1)
			return cl.Get(ctx, key, obj, opts...)
		},
	}).Build()
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		e := NewEgress(c, k8s.SystemNamespace, slog.New(slog.NewTextHandler(io.Discard, nil)))
		for range 500 {
			if ip := e.ProxyIP(ctx, c); ip != "10.96.0.53" {
				b.Fatalf("ProxyIP = %q, want 10.96.0.53", ip)
			}
		}
	}
	b.ReportMetric(float64(gets.Load())/float64(b.N), "gets/op")
}

func TestEgressPodPredicateFilters500StatusUpdatesVs1PodIPChange(t *testing.T) {
	scheme, err := k8s.ClientScheme()
	if err != nil {
		t.Fatal(err)
	}
	basePod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "og-tnt-prj",
			Name:      "og-inst-1-0",
			Labels: map[string]string{
				k8s.LabelManagedBy: k8s.ManagedBy,
				k8s.LabelInstance:  "ins_1",
			},
			ResourceVersion: "1",
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			PodIP: "10.244.0.10",
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(basePod).Build()
	e := NewEgress(c, k8s.SystemNamespace, slog.New(slog.NewTextHandler(io.Discard, nil)))
	pred := e.podPredicate()

	triggered := 0
	for i := range 500 {
		oldP := basePod.DeepCopy()
		oldP.ResourceVersion = fmt.Sprintf("%d", i+1)
		newP := basePod.DeepCopy()
		newP.ResourceVersion = fmt.Sprintf("%d", i+2)
		newP.Status.Conditions = []corev1.PodCondition{{
			Type:    corev1.PodReady,
			Status:  corev1.ConditionTrue,
			Message: fmt.Sprintf("probe-%d", i),
		}}
		if pred.Update(event.UpdateEvent{ObjectOld: oldP, ObjectNew: newP}) {
			triggered++
		}
	}
	if triggered != 0 {
		t.Fatalf("500 status-only pod updates triggered %d reconciles, want 0", triggered)
	}

	ipChanged := basePod.DeepCopy()
	ipChanged.Status.PodIP = "10.244.0.11"
	if !pred.Update(event.UpdateEvent{ObjectOld: basePod, ObjectNew: ipChanged}) {
		t.Fatal("PodIP change was filtered out by egress predicate")
	}

	deleting := basePod.DeepCopy()
	now := metav1.Now()
	deleting.DeletionTimestamp = &now
	if !pred.Update(event.UpdateEvent{ObjectOld: basePod, ObjectNew: deleting}) {
		t.Fatal("DeletionTimestamp change was filtered out by egress predicate")
	}

	failed := basePod.DeepCopy()
	failed.Status.Phase = corev1.PodFailed
	if !pred.Update(event.UpdateEvent{ObjectOld: basePod, ObjectNew: failed}) {
		t.Fatal("terminal phase transition was filtered out by egress predicate")
	}

	relabeled := basePod.DeepCopy()
	relabeled.Labels[k8s.LabelInstance] = "ins_2"
	if !pred.Update(event.UpdateEvent{ObjectOld: basePod, ObjectNew: relabeled}) {
		t.Fatal("instance label change was filtered out by egress predicate")
	}

	noIP := basePod.DeepCopy()
	noIP.Status.PodIP = ""
	if pred.Create(event.CreateEvent{Object: noIP}) {
		t.Fatal("create without PodIP should not trigger")
	}
	if !pred.Create(event.CreateEvent{Object: basePod}) {
		t.Fatal("create with active PodIP must trigger")
	}
	if !pred.Delete(event.DeleteEvent{Object: basePod}) {
		t.Fatal("delete with PodIP must trigger")
	}
	if pred.Delete(event.DeleteEvent{Object: noIP}) {
		t.Fatal("delete without PodIP should not trigger")
	}
}

func TestEgressProxyIPCacheAndInvalidation(t *testing.T) {
	scheme, err := k8s.ClientScheme()
	if err != nil {
		t.Fatal(err)
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: k8s.SystemNamespace, Name: k8s.EgressService},
		Spec:       corev1.ServiceSpec{ClusterIP: "10.96.0.53"},
	}
	var gets atomic.Int64
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(svc).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			gets.Add(1)
			return cl.Get(ctx, key, obj, opts...)
		},
	}).Build()

	curTime := time.Date(2026, 12, 26, 5, 0, 0, 0, time.UTC)
	var timeMu sync.Mutex
	e := NewEgress(c, k8s.SystemNamespace, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.now = func() time.Time {
		timeMu.Lock()
		defer timeMu.Unlock()
		return curTime
	}

	ctx := context.Background()
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				if ip := e.ProxyIP(ctx, c); ip != "10.96.0.53" {
					t.Errorf("ProxyIP = %q, want 10.96.0.53", ip)
				}
			}
		}()
	}
	wg.Wait()
	if got := gets.Load(); got != 1 {
		t.Fatalf("500 ProxyIP calls performed %d GETs, want 1", got)
	}

	svc.Spec.ClusterIP = "10.96.0.99"
	if err := c.Update(ctx, svc); err != nil {
		t.Fatal(err)
	}
	proxyPodOld := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: k8s.SystemNamespace, Name: "opengent-egress-abc",
			Labels: map[string]string{"app.kubernetes.io/name": k8s.EgressProxyApp},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.0.2"},
	}
	proxyPodNew := proxyPodOld.DeepCopy()
	proxyPodNew.Status.PodIP = "10.244.0.3"
	if e.podPredicate().Update(event.UpdateEvent{ObjectOld: proxyPodOld, ObjectNew: proxyPodNew}) {
		t.Fatal("proxy pod update should invalidate ProxyIP without enqueueing egress policy rebuild")
	}
	if ip := e.ProxyIP(ctx, c); ip != "10.96.0.99" {
		t.Fatalf("ProxyIP after proxy pod invalidation = %q, want 10.96.0.99", ip)
	}
	if got := gets.Load(); got != 2 {
		t.Fatalf("GET count after invalidation = %d, want 2", got)
	}

	svc.Spec.ClusterIP = "10.96.0.100"
	if err := c.Update(ctx, svc); err != nil {
		t.Fatal(err)
	}
	timeMu.Lock()
	curTime = curTime.Add(defaultProxyIPTTL + time.Second)
	timeMu.Unlock()
	if ip := e.ProxyIP(ctx, c); ip != "10.96.0.100" {
		t.Fatalf("ProxyIP after TTL expiry = %q, want 10.96.0.100", ip)
	}
	if got := gets.Load(); got != 3 {
		t.Fatalf("GET count after TTL expiry = %d, want 3", got)
	}
}

func TestEgressProxyServicePredicateInvalidatesWithoutPodEvents(t *testing.T) {
	scheme, err := k8s.ClientScheme()
	if err != nil {
		t.Fatal(err)
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: k8s.SystemNamespace, Name: k8s.EgressService},
		Spec:       corev1.ServiceSpec{ClusterIP: "10.96.0.53"},
	}
	var gets atomic.Int64
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(svc).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			gets.Add(1)
			return cl.Get(ctx, key, obj, opts...)
		},
	}).Build()

	e := NewEgress(c, k8s.SystemNamespace, slog.New(slog.NewTextHandler(io.Discard, nil)))
	pred := e.servicePredicate()
	ctx := context.Background()

	if ip := e.ProxyIP(ctx, c); ip != "10.96.0.53" || gets.Load() != 1 {
		t.Fatalf("initial ProxyIP = %q gets=%d, want 10.96.0.53 / 1", ip, gets.Load())
	}

	otherSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: k8s.SystemNamespace, Name: "unrelated-svc"},
		Spec:       corev1.ServiceSpec{ClusterIP: "10.96.9.9"},
	}
	if pred.Update(event.UpdateEvent{ObjectOld: otherSvc, ObjectNew: otherSvc}) {
		t.Fatal("unrelated service update must not enqueue policy rebuild")
	}
	if ip := e.ProxyIP(ctx, c); ip != "10.96.0.53" || gets.Load() != 1 {
		t.Fatalf("unrelated service invalidated cache: ip=%q gets=%d", ip, gets.Load())
	}

	updatedSvc := svc.DeepCopy()
	updatedSvc.Spec.ClusterIP = "10.96.0.88"
	if err := c.Update(ctx, updatedSvc); err != nil {
		t.Fatal(err)
	}
	if pred.Update(event.UpdateEvent{ObjectOld: svc, ObjectNew: updatedSvc}) {
		t.Fatal("proxy service update should invalidate ProxyIP without enqueueing policy rebuild")
	}
	if ip := e.ProxyIP(ctx, c); ip != "10.96.0.88" || gets.Load() != 2 {
		t.Fatalf("ProxyIP after service update = %q gets=%d, want 10.96.0.88 / 2", ip, gets.Load())
	}

	if err := c.Delete(ctx, updatedSvc); err != nil {
		t.Fatal(err)
	}
	if pred.Delete(event.DeleteEvent{Object: updatedSvc}) {
		t.Fatal("proxy service delete should invalidate ProxyIP without enqueueing policy rebuild")
	}
	if ip := e.ProxyIP(ctx, c); ip != "" || gets.Load() != 3 {
		t.Fatalf("ProxyIP after service delete = %q gets=%d, want empty / 3", ip, gets.Load())
	}

	recreated := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: k8s.SystemNamespace, Name: k8s.EgressService},
		Spec:       corev1.ServiceSpec{ClusterIP: "10.96.0.123"},
	}
	if err := c.Create(ctx, recreated); err != nil {
		t.Fatal(err)
	}
	if pred.Create(event.CreateEvent{Object: recreated}) {
		t.Fatal("proxy service create should invalidate ProxyIP without enqueueing policy rebuild")
	}
	if ip := e.ProxyIP(ctx, c); ip != "10.96.0.123" || gets.Load() != 4 {
		t.Fatalf("ProxyIP after service recreate = %q gets=%d, want 10.96.0.123 / 4", ip, gets.Load())
	}
}
