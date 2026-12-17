package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/yaml"

	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

type applyRecorder struct {
	kinds  []string
	forbid map[string]bool
}

func (r *applyRecorder) client(t *testing.T) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			kind := obj.GetObjectKind().GroupVersionKind().Kind
			if kind == "" {
				if _, ok := obj.(*v1alpha1.AgentInstance); ok {
					kind = "AgentInstance"
				}
			}
			r.kinds = append(r.kinds, kind)
			return c.Create(ctx, obj, opts...)
		},
		Apply: func(_ context.Context, _ client.WithWatch, obj runtime.ApplyConfiguration, _ ...client.ApplyOption) error {
			u, ok := obj.(interface {
				GetKind() string
				GetName() string
			})
			if !ok {
				t.Fatalf("unexpected apply configuration %T", obj)
			}
			if r.forbid[u.GetKind()] {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, u.GetName(),
					errors.New(`User "system:serviceaccount:opengent-system:opengent-tunnel" cannot patch resource "secrets"`))
			}
			r.kinds = append(r.kinds, u.GetKind())
			return nil
		},
	}).Build()
}

func ensureSpec(arch string, registry bool) EnsureSpec {
	s := EnsureSpec{
		AttemptID: "op_1.1", InstanceID: instance, TenantID: tenant, ProjectID: project, Image: "registry.example.com/t/img@sha256:abc",
		Resources: v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30}, Arch: arch,
	}
	if registry {
		s.Registry = &RegistryCredential{Server: "registry.example.com", Username: "robot", Password: "pw"}
	}
	return s
}

func TestEnsureSelectsTheImageArchitecture(t *testing.T) {
	ctx := context.Background()
	rec := &applyRecorder{}
	ai, err := NewCluster(rec.client(t)).Ensure(ctx, ensureSpec("arm64", true))
	if err != nil {
		t.Fatal(err)
	}
	if got := ai.Spec.NodeSelector; len(got) != 1 || got[LabelArch] != "arm64" || LabelArch != "kubernetes.io/arch" {
		t.Fatalf("node selector = %v", got)
	}
	if ai.Spec.ImagePullSecret != RegistrySecretName {
		t.Fatalf("image pull secret = %q", ai.Spec.ImagePullSecret)
	}
	if want := []string{"Namespace", "Secret", "AgentInstance"}; len(rec.kinds) != 3 || rec.kinds[0] != want[0] || rec.kinds[1] != want[1] || rec.kinds[2] != want[2] {
		t.Fatalf("applied %v, want %v", rec.kinds, want)
	}
	res, err := RenderInstance(ai)
	if err != nil {
		t.Fatal(err)
	}
	pod := res.StatefulSet.Spec.Template.Spec
	if pod.NodeSelector[LabelArch] != "arm64" || len(pod.ImagePullSecrets) != 1 || pod.ImagePullSecrets[0].Name != RegistrySecretName {
		t.Fatalf("pod: nodeSelector %v, imagePullSecrets %v", pod.NodeSelector, pod.ImagePullSecrets)
	}

	ai, err = NewCluster((&applyRecorder{}).client(t)).Ensure(ctx, ensureSpec("", false))
	if err != nil {
		t.Fatal(err)
	}
	res, err = RenderInstance(ai)
	if err != nil {
		t.Fatal(err)
	}
	if ai.Spec.NodeSelector != nil || res.StatefulSet.Spec.Template.Spec.NodeSelector != nil || ai.Spec.ImagePullSecret != "" {
		t.Fatalf("standard image: nodeSelector %v, pull secret %q", res.StatefulSet.Spec.Template.Spec.NodeSelector, ai.Spec.ImagePullSecret)
	}
}

func TestEnsureReportsAForbiddenRegistrySecret(t *testing.T) {
	rec := &applyRecorder{forbid: map[string]bool{"Secret": true}}
	_, err := NewCluster(rec.client(t)).Ensure(context.Background(), ensureSpec("amd64", true))
	if !errors.Is(err, ErrRegistrySecretForbidden) {
		t.Fatalf("err = %v, want ErrRegistrySecretForbidden", err)
	}
	for _, k := range rec.kinds {
		if k == "AgentInstance" {
			t.Fatal("the agent instance must not be applied without its pull secret")
		}
	}
	if errors.Is(errors.New("apply registry secret: timeout"), ErrRegistrySecretForbidden) {
		t.Fatal("unexpected match")
	}
}

func TestWaitStoppedConfirmsDisappearingResourceWhileWaitResultKeepsWaiting(t *testing.T) {
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	fc := fake.NewClientBuilder().WithScheme(s).Build()
	cl := NewCluster(fc)

	stopCtx, stopCancel := context.WithCancel(context.Background())
	defer stopCancel()
	res, err := cl.WaitStopped(stopCtx, instance, "op_stop.1")
	if err != nil || res.Phase != v1alpha1.PhaseStopped {
		t.Fatalf("WaitStopped on absent CR = (%+v, %v), want PhaseStopped", res, err)
	}

	ensureCtx, ensureCancel := context.WithCancel(context.Background())
	ensureCancel()
	if _, err := cl.WaitResult(ensureCtx, instance, "op_ensure.1", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("WaitResult on absent CR with canceled ctx = %v, want context.Canceled", err)
	}

	oldSpec := ensureSpec("", false)
	oldSpec.AttemptID = "op_old.1"
	oldAI, err := cl.Ensure(context.Background(), oldSpec)
	if err != nil {
		t.Fatal(err)
	}
	newSpec := ensureSpec("", false)
	newSpec.AttemptID = "op_new.1"
	if _, err := cl.Ensure(context.Background(), newSpec); err != nil {
		t.Fatal(err)
	}
	cur, withdrawn, err := cl.WithdrawAttempt(context.Background(), instance, "op_old.1", oldAI.ResourceVersion, "op_old.1-withdraw")
	if err != nil || withdrawn || cur == nil || !cur.Spec.Running || cur.Spec.AttemptID != "op_new.1" {
		t.Fatalf("WithdrawAttempt with stale attempt = (%+v, %v, %v), want untouched op_new.1", cur, withdrawn, err)
	}
	cur, withdrawn, err = cl.WithdrawAttempt(context.Background(), instance, "op_new.1", cur.ResourceVersion, "op_new.1-withdraw")
	if err != nil || !withdrawn || cur == nil || cur.Spec.Running || cur.Spec.AttemptID != "op_new.1-withdraw" {
		t.Fatalf("WithdrawAttempt with matching attempt = (%+v, %v, %v), want Running=false op_new.1-withdraw", cur, withdrawn, err)
	}
}

func TestReconcilerLatchesUnschedulableFailedStatusForSameAttempt(t *testing.T) {
	fc := fakeCluster(t, true)
	cl := NewCluster(fc)

	spec := ensureSpec("", false)
	spec.AttemptID = "op_latch.1"
	spec.Env = map[string]string{"OPENGENT_INSTANCE_ID": instance}
	ai, err := cl.Ensure(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	ai.Status = v1alpha1.AgentInstanceStatus{
		Phase:             v1alpha1.PhaseFailed,
		ObservedAttemptID: "op_latch.1",
		Message:           MessageUnschedulable + "0/2 nodes available",
	}
	if err := fc.Status().Update(context.Background(), ai); err != nil {
		t.Fatal(err)
	}

	rec := &Reconciler{Client: fc}
	if _, err := rec.Reconcile(context.Background(), clientObjectKeyRequest(ai)); err != nil {
		t.Fatal(err)
	}
	fresh, err := cl.Find(context.Background(), instance)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Status.Phase != v1alpha1.PhaseFailed || fresh.Status.ObservedAttemptID != "op_latch.1" ||
		fresh.Status.Message != MessageUnschedulable+"0/2 nodes available" {
		t.Fatalf("Reconciler overwrote terminal unschedulable failure for same attempt: %+v", fresh.Status)
	}
}

func TestWithdrawAttemptNeverDeletesReplacementPodWhenCacheLagsOrAttemptRaces(t *testing.T) {
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}

	live := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&v1alpha1.AgentInstance{}).Build()
	staleCache := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&v1alpha1.AgentInstance{}).Build()

	liveCluster := NewCluster(live)
	staleCluster := NewCluster(staleCache)

	spec1 := ensureSpec("", false)
	spec1.AttemptID = "op_1.1"
	staleAI, err := staleCluster.Ensure(context.Background(), spec1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := staleCluster.WithdrawAttempt(context.Background(), instance, "op_1.1", staleAI.ResourceVersion, "op_1.1-withdraw"); err != nil {
		t.Fatal(err)
	}

	spec2 := ensureSpec("", false)
	spec2.AttemptID = "op_2.1"
	liveAI, err := liveCluster.Ensure(context.Background(), spec2)
	if err != nil {
		t.Fatal(err)
	}
	stalePod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: liveAI.Namespace, Name: liveAI.Name + "-0", UID: "uid-op1"}}
	if err := staleCache.Create(context.Background(), stalePod); err != nil {
		t.Fatal(err)
	}
	newPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: liveAI.Namespace, Name: liveAI.Name + "-0", UID: "uid-op2"}}
	if err := live.Create(context.Background(), newPod); err != nil {
		t.Fatal(err)
	}

	laggingClient := &splitReadWriteClient{Client: live, reader: staleCache}
	cl := NewCluster(laggingClient).WithAPIReader(live)

	cur, withdrawn, err := cl.WithdrawAttempt(context.Background(), instance, "op_1.1", "", "op_1.1-withdraw")
	if err != nil || withdrawn || cur == nil || !cur.Spec.Running || cur.Spec.AttemptID != "op_2.1" {
		t.Fatalf("WithdrawAttempt with lagging cache = (%+v, %v, %v), want untouched op_2.1", cur, withdrawn, err)
	}
	gotPod := &corev1.Pod{}
	if err := live.Get(context.Background(), client.ObjectKeyFromObject(newPod), gotPod); err != nil {
		t.Fatalf("replacement pod for op_2.1 was deleted by stale withdrawal: %v", err)
	}
	if gotPod.UID != "uid-op2" {
		t.Fatalf("pod UID = %q, want uid-op2", gotPod.UID)
	}

	spec3 := ensureSpec("", false)
	spec3.AttemptID = "op_3.1"
	ai3, err := liveCluster.Ensure(context.Background(), spec3)
	if err != nil {
		t.Fatal(err)
	}
	_ = live.Delete(context.Background(), newPod)
	oldPod3 := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ai3.Namespace, Name: ai3.Name + "-0", UID: "uid-op3"}}
	if err := live.Create(context.Background(), oldPod3); err != nil {
		t.Fatal(err)
	}
	racingDeleteClient := &swapPodBeforeDeleteClient{
		Client: live,
		onDeletePod: func(ctx context.Context) {
			_ = live.Delete(ctx, oldPod3)
			spec4 := ensureSpec("", false)
			spec4.AttemptID = "op_4.1"
			_, _ = liveCluster.Ensure(ctx, spec4)
			_ = live.Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ai3.Namespace, Name: ai3.Name + "-0", UID: "uid-op4"}})
		},
	}
	racingCluster := NewCluster(racingDeleteClient).WithAPIReader(live)
	if _, _, err := racingCluster.WithdrawAttempt(context.Background(), instance, "op_3.1", ai3.ResourceVersion, "op_3.1-withdraw"); err != nil {
		t.Fatalf("WithdrawAttempt under UID race returned error: %v", err)
	}
	gotPod4 := &corev1.Pod{}
	if err := live.Get(context.Background(), client.ObjectKey{Namespace: ai3.Namespace, Name: ai3.Name + "-0"}, gotPod4); err != nil {
		t.Fatalf("replacement pod uid-op4 was deleted despite UID precondition: %v", err)
	}
	if gotPod4.UID != "uid-op4" {
		t.Fatalf("surviving pod UID = %q, want uid-op4", gotPod4.UID)
	}

	emptyCache := fake.NewClientBuilder().WithScheme(s).Build()
	spec5 := ensureSpec("", false)
	spec5.AttemptID = "op_5.1"
	ai5, err := liveCluster.Ensure(context.Background(), spec5)
	if err != nil {
		t.Fatal(err)
	}
	w5, _, err := liveCluster.WithdrawAttempt(context.Background(), instance, "op_5.1", ai5.ResourceVersion, "op_5.1-withdraw")
	if err != nil {
		t.Fatal(err)
	}
	w5.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhasePending, Message: "stopping"}
	if err := live.Status().Update(context.Background(), w5); err != nil {
		t.Fatal(err)
	}
	cacheMissCluster := NewCluster(&splitReadWriteClient{Client: live, reader: emptyCache}).WithAPIReader(live)
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer shortCancel()
	if got, err := cacheMissCluster.WaitStopped(shortCtx, instance, "op_5.1-withdraw"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitStopped with empty cache while live CR is Pending = (%+v, %v), want DeadlineExceeded", got, err)
	}

	replayed, err := liveCluster.Ensure(context.Background(), spec5)
	if err != nil {
		t.Fatalf("replay Ensure(op_5.1) returned error: %v", err)
	}
	if replayed.Spec.Running || replayed.Spec.AttemptID != "op_5.1-withdraw" {
		t.Fatalf("replay Ensure(op_5.1) resurrected withdrawn CR: %+v", replayed.Spec)
	}
	liveAfterReplay, err := liveCluster.FindDirect(context.Background(), instance)
	if err != nil {
		t.Fatal(err)
	}
	if liveAfterReplay.Spec.Running || liveAfterReplay.Spec.AttemptID != "op_5.1-withdraw" {
		t.Fatalf("live CR after replay Ensure(op_5.1) = %+v, want Running=false op_5.1-withdraw", liveAfterReplay.Spec)
	}

	spec6 := ensureSpec("", false)
	spec6.AttemptID = "op_6.1"
	ai6, err := liveCluster.Ensure(context.Background(), spec6)
	if err != nil {
		t.Fatal(err)
	}
	intercepted := false
	triggerConcurrentWithdraw := func(ctx context.Context, c client.WithWatch) {
		if intercepted {
			return
		}
		intercepted = true
		cur := &v1alpha1.AgentInstance{}
		if err := c.Get(ctx, client.ObjectKey{Namespace: ai6.Namespace, Name: ai6.Name}, cur); err == nil {
			patch := client.MergeFromWithOptions(cur.DeepCopy(), client.MergeFromWithOptimisticLock{})
			cur.Spec.Running, cur.Spec.AttemptID = false, "op_6.1-withdraw"
			_ = c.Patch(ctx, cur, patch)
		}
	}
	racingApply := fake.NewClientBuilder().WithScheme(s).WithObjects(ai6.DeepCopy()).WithStatusSubresource(&v1alpha1.AgentInstance{}).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if _, ok := obj.(*v1alpha1.AgentInstance); ok {
				triggerConcurrentWithdraw(ctx, c)
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
		Apply: func(ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
			if u, ok := obj.(interface{ GetKind() string }); ok && u.GetKind() == "AgentInstance" {
				triggerConcurrentWithdraw(ctx, c)
			}
			return c.Apply(ctx, obj, opts...)
		},
	}).Build()
	racedAI, err := NewCluster(racingApply).Ensure(context.Background(), spec6)
	if err != nil {
		t.Fatalf("Ensure under concurrent WithdrawAttempt failed: %v", err)
	}
	if racedAI.Spec.Running || racedAI.Spec.AttemptID != "op_6.1-withdraw" {
		t.Fatalf("Ensure overwrote concurrent withdrawal: %+v", racedAI.Spec)
	}

	specNext := ensureSpec("", false)
	specNext.AttemptID = "op_5.2"
	specNext.Env = map[string]string{"BOOTSTRAP_TOKEN": "tok-op5-2"}
	startedNext, err := liveCluster.Ensure(context.Background(), specNext)
	if err != nil {
		t.Fatalf("Ensure(op_5.2) failed: %v", err)
	}
	if !startedNext.Spec.Running || startedNext.Spec.AttemptID != "op_5.2" {
		t.Fatalf("Ensure(op_5.2) = %+v, want Running=true AttemptID=op_5.2", startedNext.Spec)
	}

	staleReplay := ensureSpec("", false)
	staleReplay.AttemptID = "op_5.1"
	staleReplay.Env = map[string]string{"BOOTSTRAP_TOKEN": "tok-stale-5-1"}
	if _, err := liveCluster.Ensure(context.Background(), staleReplay); !errors.Is(err, ErrAttemptSuperseded) {
		t.Fatalf("stale Ensure(op_5.1) while op_5.2 running = %v, want ErrAttemptSuperseded", err)
	}
	bootName, _ := BootstrapSecretName(instance)
	bootSec := &corev1.Secret{}
	if err := live.Get(context.Background(), client.ObjectKey{Namespace: startedNext.Namespace, Name: bootName}, bootSec); err != nil {
		t.Fatal(err)
	}
	if string(bootSec.Data["BOOTSTRAP_TOKEN"]) != "tok-op5-2" {
		t.Fatalf("stale Ensure(op_5.1) overwrote op_5.2 bootstrap secret: %q", string(bootSec.Data["BOOTSTRAP_TOKEN"]))
	}

	if _, _, err := liveCluster.WithdrawAttempt(context.Background(), instance, "op_5.2", startedNext.ResourceVersion, "op_5.2-withdraw"); err != nil {
		t.Fatal(err)
	}
	if _, err := liveCluster.Ensure(context.Background(), staleReplay); !errors.Is(err, ErrAttemptSuperseded) {
		t.Fatalf("stale Ensure(op_5.1) after op_5.2-withdraw = %v, want ErrAttemptSuperseded", err)
	}
	afterStale, err := liveCluster.FindDirect(context.Background(), instance)
	if err != nil {
		t.Fatal(err)
	}
	if afterStale.Spec.Running || afterStale.Spec.AttemptID != "op_5.2-withdraw" {
		t.Fatalf("stale Ensure(op_5.1) resurrected op_5.2-withdraw: %+v", afterStale.Spec)
	}

	specRun := ensureSpec("", false)
	specRun.AttemptID = "op_7.1"
	if _, err := liveCluster.Ensure(context.Background(), specRun); err != nil {
		t.Fatal(err)
	}
	stoppedAI, err := cacheMissCluster.Stop(context.Background(), instance, "op_stop_7.1", 10*time.Second)
	if err != nil {
		t.Fatalf("Stop with empty cache failed: %v", err)
	}
	if stoppedAI.Spec.Running || stoppedAI.Spec.AttemptID != "op_stop_7.1" {
		t.Fatalf("Stop result = %+v, want Running=false op_stop_7.1", stoppedAI.Spec)
	}
	liveStopped, err := liveCluster.FindDirect(context.Background(), instance)
	if err != nil || liveStopped.Spec.Running || liveStopped.Spec.AttemptID != "op_stop_7.1" {
		t.Fatalf("live CR after Stop with empty cache = (%+v, %v), want Running=false op_stop_7.1", liveStopped, err)
	}
}

func TestEnsureFirstCreateAlreadyExistsRaceOnRealRESTWireServer(t *testing.T) {
	var mu sync.Mutex
	var stored *v1alpha1.AgentInstance
	getCount := 0
	nsName, _ := NamespaceName(tenant, project)
	instName, _ := InstanceName(instance)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/api/v1/namespaces") {
			_ = json.NewEncoder(w).Encode(&corev1.Namespace{
				TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
				ObjectMeta: metav1.ObjectMeta{Name: nsName, ResourceVersion: "1"},
			})
			return
		}
		aiPath := "/apis/opengent.io/v1alpha1/namespaces/" + nsName + "/agentinstances"
		switch {
		case r.Method == http.MethodGet && r.URL.Path == aiPath+"/"+instName:
			mu.Lock()
			getCount++
			if getCount <= 2 && stored == nil {
				if getCount == 2 {
					stored = &v1alpha1.AgentInstance{
						TypeMeta:   metav1.TypeMeta{APIVersion: v1alpha1.GroupVersion.String(), Kind: "AgentInstance"},
						ObjectMeta: metav1.ObjectMeta{Name: instName, Namespace: nsName, ResourceVersion: "5", Labels: map[string]string{LabelInstance: instance}},
						Spec: v1alpha1.AgentInstanceSpec{
							InstanceID: instance, TenantID: tenant, ProjectID: project,
							Running: false, AttemptID: "op_race.1" + WithdrawSuffix,
						},
					}
				}
				mu.Unlock()
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(&apierrors.NewNotFound(schema.GroupResource{Group: "opengent.io", Resource: "agentinstances"}, instName).ErrStatus)
				return
			}
			cp := stored.DeepCopy()
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(cp)
		case r.Method == http.MethodPost && r.URL.Path == aiPath:
			mu.Lock()
			if stored != nil {
				mu.Unlock()
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(&apierrors.NewAlreadyExists(schema.GroupResource{Group: "opengent.io", Resource: "agentinstances"}, instName).ErrStatus)
				return
			}
			body, _ := io.ReadAll(r.Body)
			created := &v1alpha1.AgentInstance{}
			_ = json.Unmarshal(body, created)
			created.ResourceVersion = "1"
			stored = created
			cp := created.DeepCopy()
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(cp)
		case r.Method == http.MethodPatch && r.URL.Path == aiPath+"/"+instName:
			body, _ := io.ReadAll(r.Body)
			incoming := &v1alpha1.AgentInstance{}
			_ = yaml.Unmarshal(body, incoming)
			if incoming.ResourceVersion == "0" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(&metav1.Status{
					Status:  metav1.StatusFailure,
					Code:    http.StatusUnprocessableEntity,
					Reason:  metav1.StatusReasonInvalid,
					Message: "metadata.resourceVersion: Invalid value: 0: must be specified for an update",
				})
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{corev1.SchemeGroupVersion, v1alpha1.GroupVersion})
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Namespace"), meta.RESTScopeRoot)
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Pod"), meta.RESTScopeNamespace)
	mapper.Add(v1alpha1.GroupVersion.WithKind("AgentInstance"), meta.RESTScopeNamespace)
	restClient, err := client.New(&rest.Config{Host: srv.URL}, client.Options{Scheme: s, Mapper: mapper})
	if err != nil {
		t.Fatal(err)
	}
	spec := ensureSpec("", false)
	spec.AttemptID = "op_race.1"
	got, err := NewCluster(restClient).Ensure(context.Background(), spec)
	if err != nil {
		t.Fatalf("Ensure on real REST wire server under AlreadyExists race failed: %v", err)
	}
	if got.Spec.Running || got.Spec.AttemptID != "op_race.1-withdraw" {
		t.Fatalf("got = %+v, want Running=false AttemptID=op_race.1-withdraw", got.Spec)
	}
}

type splitReadWriteClient struct {
	client.Client
	reader client.Reader
}

func (c *splitReadWriteClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	return c.reader.Get(ctx, key, obj, opts...)
}

func (c *splitReadWriteClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	return c.reader.List(ctx, list, opts...)
}

type swapPodBeforeDeleteClient struct {
	client.Client
	once        bool
	onDeletePod func(context.Context)
}

func (c *swapPodBeforeDeleteClient) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	if _, ok := obj.(*corev1.Pod); ok && !c.once && c.onDeletePod != nil {
		c.once = true
		c.onDeletePod(ctx)
	}
	// fakeClient 不校验 Preconditions.UID，此处补齐。
	delOpts := &client.DeleteOptions{}
	delOpts.ApplyOptions(opts)
	if pod, ok := obj.(*corev1.Pod); ok && delOpts.Preconditions != nil && delOpts.Preconditions.UID != nil {
		cur := &corev1.Pod{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(pod), cur); err == nil && cur.UID != *delOpts.Preconditions.UID {
			return apierrors.NewConflict(schema.GroupResource{Resource: "pods"}, pod.Name, errors.New("UID precondition failed"))
		}
	}
	return c.Client.Delete(ctx, obj, opts...)
}

func clientObjectKeyRequest(ai *v1alpha1.AgentInstance) reconcile.Request {
	return reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ai)}
}

func TestEnsureClearsOptionalFieldsWhenSwitchingCustomArchToStandardImage(t *testing.T) {
	ctx := context.Background()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithReturnManagedFields().WithStatusSubresource(&v1alpha1.AgentInstance{}).
		WithInterceptorFuncs(interceptor.Funcs{Apply: func(ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
			if u, ok := obj.(interface{ UnstructuredContent() map[string]any }); ok && u.UnstructuredContent()["kind"] == "NetworkPolicy" {
				return nil
			}
			return c.Apply(ctx, obj, opts...)
		}}).Build()
	k := NewCluster(c)

	s1 := ensureSpec("arm64", true)
	s1.AttemptID = "op_arch.1"
	s1.EgressProxy = "10.96.0.53"
	if _, err := k.Ensure(ctx, s1); err != nil {
		t.Fatalf("first Ensure(arm64): %v", err)
	}
	ai1 := getInstance(t, c)
	if ai1.Spec.NodeSelector[LabelArch] != "arm64" || ai1.Spec.ImagePullSecret != RegistrySecretName || ai1.Spec.EgressProxy != "10.96.0.53" {
		t.Fatalf("after first Ensure spec = %+v", ai1.Spec)
	}
	scPatch := client.MergeFrom(ai1.DeepCopy())
	ai1.Spec.StorageClassName = "fast-ssd"
	if err := c.Patch(ctx, ai1, scPatch); err != nil {
		t.Fatal(err)
	}
	reconcileInstance(t, c)

	nsName, _ := NamespaceName(tenant, project)
	instName, _ := InstanceName(instance)
	sts1 := &appsv1.StatefulSet{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: nsName, Name: instName}, sts1); err != nil {
		t.Fatal(err)
	}
	if sts1.Spec.Template.Spec.NodeSelector[LabelArch] != "arm64" || len(sts1.Spec.Template.Spec.ImagePullSecrets) != 1 {
		t.Fatalf("after first reconcile pod spec: nodeSelector=%v imagePullSecrets=%v",
			sts1.Spec.Template.Spec.NodeSelector, sts1.Spec.Template.Spec.ImagePullSecrets)
	}

	s2 := ensureSpec("", false)
	s2.AttemptID = "op_arch.2"
	if _, err := k.Ensure(ctx, s2); err != nil {
		t.Fatalf("second Ensure(standard multi-arch): %v", err)
	}
	ai2 := getInstance(t, c)
	if len(ai2.Spec.NodeSelector) != 0 {
		t.Fatalf("stale nodeSelector remained on AgentInstance after switching to standard image: %v", ai2.Spec.NodeSelector)
	}
	if ai2.Spec.ImagePullSecret != "" || ai2.Spec.EgressProxy != "" {
		t.Fatalf("stale optional fields remained on AgentInstance: imagePullSecret=%q egressProxy=%q", ai2.Spec.ImagePullSecret, ai2.Spec.EgressProxy)
	}
	if ai2.Spec.StorageClassName != "fast-ssd" {
		t.Fatalf("storageClassName = %q, want preserved fast-ssd", ai2.Spec.StorageClassName)
	}

	reconcileInstance(t, c)
	sts2 := &appsv1.StatefulSet{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: nsName, Name: instName}, sts2); err != nil {
		t.Fatal(err)
	}
	if len(sts2.Spec.Template.Spec.NodeSelector) != 0 || len(sts2.Spec.Template.Spec.ImagePullSecrets) != 0 {
		t.Fatalf("after second reconcile pod spec kept stale fields: nodeSelector=%v imagePullSecrets=%v",
			sts2.Spec.Template.Spec.NodeSelector, sts2.Spec.Template.Spec.ImagePullSecrets)
	}
}

func TestDeleteRejectsSupersededRebuildAttemptAndRechecksOnPreconditionConflict(t *testing.T) {
	ctx := context.Background()
	c := fakeCluster(t, false)
	k := NewCluster(c)

	s3 := ensureSpec("", false)
	s3.AttemptID = "op_rebuild.3"
	if _, err := k.Ensure(ctx, s3); err != nil {
		t.Fatal(err)
	}
	err := k.Delete(ctx, instance, "op_rebuild.2")
	if !errors.Is(err, ErrAttemptSuperseded) {
		t.Fatalf("Delete(op_rebuild.2) on op_rebuild.3 err = %v, want ErrAttemptSuperseded", err)
	}
	stillThere, findErr := k.FindDirect(ctx, instance)
	if findErr != nil || stillThere.Spec.AttemptID != "op_rebuild.3" {
		t.Fatalf("FindDirect after stale Delete = (%+v, %v), want op_rebuild.3 intact", stillThere, findErr)
	}

	cRace := fakeCluster(t, false)
	s1 := ensureSpec("", false)
	s1.AttemptID = "op_rebuild_race.1"
	initialAI, err := NewCluster(cRace).Ensure(ctx, s1)
	if err != nil {
		t.Fatal(err)
	}
	uidPatch1 := client.MergeFrom(initialAI.DeepCopy())
	initialAI.UID = "uid-gen-1"
	if err := cRace.Patch(ctx, initialAI, uidPatch1); err != nil {
		t.Fatal(err)
	}
	swapped := false
	raceClient := interceptor.NewClient(cRace.(client.WithWatch), interceptor.Funcs{
		Delete: func(ctx context.Context, cli client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if ai, ok := obj.(*v1alpha1.AgentInstance); ok && !swapped {
				swapped = true
				_ = cli.Delete(ctx, &v1alpha1.AgentInstance{ObjectMeta: metav1.ObjectMeta{Namespace: ai.Namespace, Name: ai.Name}})
				sNext := ensureSpec("", false)
				sNext.AttemptID = "op_rebuild_race.3"
				newAI, err := NewCluster(cli).Ensure(ctx, sNext)
				if err != nil {
					return err
				}
				uidPatch3 := client.MergeFrom(newAI.DeepCopy())
				newAI.UID = "uid-gen-3"
				if err := cli.Patch(ctx, newAI, uidPatch3); err != nil {
					return err
				}
				delOpts := &client.DeleteOptions{}
				delOpts.ApplyOptions(opts)
				if delOpts.Preconditions != nil && delOpts.Preconditions.UID != nil && *delOpts.Preconditions.UID != newAI.UID {
					return apierrors.NewConflict(schema.GroupResource{Group: "opengent.io", Resource: "agentinstances"}, ai.Name, errors.New("UID precondition failed"))
				}
			}
			return cli.Delete(ctx, obj, opts...)
		},
	})
	raceErr := NewCluster(raceClient).WithAPIReader(cRace).Delete(ctx, instance, "op_rebuild_race.2")
	if !errors.Is(raceErr, ErrAttemptSuperseded) {
		t.Fatalf("Delete under concurrent rebuild replacement err = %v, want ErrAttemptSuperseded", raceErr)
	}
	afterRace, err := NewCluster(cRace).FindDirect(ctx, instance)
	if err != nil || afterRace.Spec.AttemptID != "op_rebuild_race.3" {
		t.Fatalf("FindDirect after conflict recheck = (%+v, %v), want op_rebuild_race.3 intact", afterRace, err)
	}
}

func TestWithdrawAttemptPreservesBoundFenceSeq(t *testing.T) {
	ctx := context.Background()
	makeOpAt := func(ms uint64, fill byte) string {
		var u ulid.ULID
		_ = u.SetTime(ms)
		for i := 6; i < len(u); i++ {
			u[i] = fill
		}
		return "op_" + strings.ToLower(u.String())
	}
	nowMS := uint64(time.Now().UTC().UnixMilli()) //nolint:gosec // 当前时间戳必为正数
	opInitial := makeOpAt(nowMS, 0x22)
	opLaterSkewed := makeOpAt(nowMS-1, 0x11)
	opStaleFuture := makeOpAt(nowMS+5, 0x33)

	c := fakeCluster(t, false)
	cl := NewCluster(c).WithAPIReader(c)

	sInit := ensureSpec("", false)
	sInit.AttemptID = opInitial + ".1"
	sInit.FenceSeq = 12
	if _, err := cl.Ensure(ctx, sInit); err != nil {
		t.Fatalf("initial Ensure: %v", err)
	}

	withdrawID := opInitial + ".1" + WithdrawSuffix
	got, changed, err := cl.WithdrawAttempt(ctx, instance, opInitial+".1", "", withdrawID)
	if err != nil || !changed {
		t.Fatalf("WithdrawAttempt = (%+v, changed=%v, err=%v), want changed=true nil err", got, changed, err)
	}
	if got.Spec.Running || got.Spec.AttemptID != withdrawID {
		t.Fatalf("withdrawn CR spec = (running=%v, attempt=%q), want false & %q", got.Spec.Running, got.Spec.AttemptID, withdrawID)
	}
	if seq := fenceSeqForAttempt(got.Annotations, got.Spec.AttemptID); seq != 12 {
		t.Fatalf("readable fence_seq after WithdrawAttempt = %d (ann=%q), want 12", seq, got.Annotations[AnnotationFenceSeq])
	}

	sStale := ensureSpec("", false)
	sStale.AttemptID = opStaleFuture + ".1"
	sStale.FenceSeq = 11
	if _, err := cl.Ensure(ctx, sStale); !errors.Is(err, ErrAttemptSuperseded) {
		t.Fatalf("stale Ensure(fence_seq=11) after WithdrawAttempt err = %v, want ErrAttemptSuperseded", err)
	}

	sNext := ensureSpec("", false)
	sNext.AttemptID = opLaterSkewed + ".1"
	sNext.FenceSeq = 13
	ensured, err := cl.Ensure(ctx, sNext)
	if err != nil {
		t.Fatalf("legitimate Ensure(fence_seq=13, -1ms ULID) after WithdrawAttempt failed: %v", err)
	}
	if !ensured.Spec.Running || ensured.Spec.AttemptID != opLaterSkewed+".1" {
		t.Fatalf("ensured CR = (running=%v, attempt=%q), want true & %q", ensured.Spec.Running, ensured.Spec.AttemptID, opLaterSkewed+".1")
	}
	if seq := fenceSeqForAttempt(ensured.Annotations, ensured.Spec.AttemptID); seq != 13 {
		t.Fatalf("fence_seq after subsequent Ensure = %d (ann=%q), want 13", seq, ensured.Annotations[AnnotationFenceSeq])
	}
}

func TestFindDirectAndWaitStoppedUseGetInsteadOfClusterList(t *testing.T) {
	ctx := context.Background()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var apiLists, apiGets int
	live := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&v1alpha1.AgentInstance{}).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*v1alpha1.AgentInstanceList); ok {
				mu.Lock()
				apiLists++
				mu.Unlock()
			}
			return c.List(ctx, list, opts...)
		},
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*v1alpha1.AgentInstance); ok {
				mu.Lock()
				apiGets++
				mu.Unlock()
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()

	cl := NewCluster(live).WithAPIReader(live)
	spec := ensureSpec("", false)
	spec.AttemptID = "op_hot.1"
	ai, err := cl.Ensure(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	apiLists, apiGets = 0, 0
	mu.Unlock()

	if _, err := cl.FindDirect(ctx, instance); err != nil {
		t.Fatal(err)
	}
	ai.Spec.Running, ai.Spec.AttemptID = false, "op_stop_hot.1"
	if err := live.Update(ctx, ai); err != nil {
		t.Fatal(err)
	}
	ai.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: "op_stop_hot.1"}
	if err := live.Status().Update(ctx, ai); err != nil {
		t.Fatal(err)
	}
	if res, err := cl.WaitStopped(ctx, instance, "op_stop_hot.1"); err != nil || res.Phase != v1alpha1.PhaseStopped {
		t.Fatalf("WaitStopped = (%+v, %v)", res, err)
	}
	if err := live.Delete(ctx, ai); err != nil {
		t.Fatal(err)
	}
	if err := cl.WaitGone(ctx, instance); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	gotLists, gotGets := apiLists, apiGets
	mu.Unlock()
	if gotLists != 0 {
		t.Fatalf("expected 0 cluster-wide AgentInstance LIST calls after Ensure cached key, got %d", gotLists)
	}
	if gotGets < 3 {
		t.Fatalf("expected direct O(1) Get calls for FindDirect/WaitStopped/WaitGone, got %d", gotGets)
	}

	// Cold Cluster with warm informer cache resolves key from cache and performs 0 API LISTs.
	spec2 := ensureSpec("", false)
	spec2.AttemptID = "op_cold.1"
	ai2, err := NewCluster(live).Ensure(ctx, spec2)
	if err != nil {
		t.Fatal(err)
	}
	informerCache := fake.NewClientBuilder().WithScheme(s).WithObjects(ai2.DeepCopy()).Build()
	mu.Lock()
	apiLists, apiGets = 0, 0
	mu.Unlock()
	coldCl := NewCluster(informerCache).WithAPIReader(live)
	if got, err := coldCl.FindDirect(ctx, instance); err != nil || got.Spec.AttemptID != "op_cold.1" {
		t.Fatalf("cold FindDirect = (%+v, %v)", got, err)
	}
	mu.Lock()
	gotLists, gotGets = apiLists, apiGets
	mu.Unlock()
	if gotLists != 0 || gotGets != 1 {
		t.Fatalf("cold FindDirect with warm informer: lists=%d gets=%d, want lists=0 gets=1", gotLists, gotGets)
	}
}

func TestReconcileEphemeralLifecycle(t *testing.T) {
	ctx := context.Background()
	fc := fakeCluster(t, false)
	cl := NewCluster(fc)
	spec := ensureSpec("", false)
	spec.AttemptID = "op_eph.1"
	spec.Ephemeral = true
	spec.Env = map[string]string{"OPENGENT_INSTANCE_ID": instance}
	spec.HostUsers = ptr(false)

	ai, err := cl.Ensure(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if !ai.Spec.Ephemeral || ai.Spec.HostUsers == nil || *ai.Spec.HostUsers {
		t.Fatalf("ephemeral AgentInstance spec = %+v", ai.Spec)
	}

	rec := &Reconciler{Client: fc, Reader: fc}
	res, err := rec.Reconcile(ctx, clientObjectKeyRequest(ai))
	if err != nil || res.RequeueAfter == 0 {
		t.Fatalf("first ephemeral reconcile = (%+v, %v), want pending requeue", res, err)
	}
	// Verify ZERO StatefulSet / PVC / Service objects were created.
	stsList := &appsv1.StatefulSetList{}
	if err := fc.List(ctx, stsList); err != nil || len(stsList.Items) != 0 {
		t.Fatalf("ephemeral reconcile created StatefulSets: %v %v", len(stsList.Items), err)
	}
	pvcList := &corev1.PersistentVolumeClaimList{}
	if err := fc.List(ctx, pvcList); err != nil || len(pvcList.Items) != 0 {
		t.Fatalf("ephemeral reconcile created PVCs: %v %v", len(pvcList.Items), err)
	}
	svcList := &corev1.ServiceList{}
	if err := fc.List(ctx, svcList); err != nil || len(svcList.Items) != 0 {
		t.Fatalf("ephemeral reconcile created Services: %v %v", len(svcList.Items), err)
	}
	// Shared NetworkPolicy exists without single-instance OwnerReference.
	np := &networkingv1.NetworkPolicy{}
	if err := fc.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: EphemeralNetworkPolicyName}, np); err != nil {
		t.Fatalf("missing shared ephemeral NetworkPolicy: %v", err)
	}
	if len(np.OwnerReferences) != 0 {
		t.Fatalf("shared ephemeral NetworkPolicy must not have single-instance OwnerReferences: %+v", np.OwnerReferences)
	}
	// Bare Pod exists with OwnerReference to AgentInstance and hostUsers=false.
	pod := &corev1.Pod{}
	if err := fc.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-0"}, pod); err != nil {
		t.Fatalf("missing ephemeral bare Pod: %v", err)
	}
	if len(pod.OwnerReferences) != 1 || pod.OwnerReferences[0].Name != ai.Name {
		t.Fatalf("ephemeral pod OwnerReferences = %+v", pod.OwnerReferences)
	}
	if pod.Spec.HostUsers == nil || *pod.Spec.HostUsers {
		t.Fatalf("ephemeral L1 pod HostUsers = %v, want false", pod.Spec.HostUsers)
	}
	origHash := pod.Annotations[AnnotationPodSpecHash]

	// Mark Pod Ready -> Running.
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	if err := fc.Status().Update(ctx, pod); err != nil {
		t.Fatal(err)
	}
	res, err = rec.Reconcile(ctx, clientObjectKeyRequest(ai))
	if err != nil || res.RequeueAfter != 0 {
		t.Fatalf("ready reconcile = (%+v, %v), want settled", res, err)
	}
	liveAI, err := cl.FindDirect(ctx, instance)
	if err != nil || liveAI.Status.Phase != v1alpha1.PhaseRunning || liveAI.Status.ObservedAttemptID != "op_eph.1" {
		t.Fatalf("liveAI after ready = (%+v, %v)", liveAI, err)
	}

	// Update image -> Reconciler deletes stale pod, next reconcile recreates with new spec hash.
	specUpd := spec
	specUpd.AttemptID = "op_eph.2"
	specUpd.Image = "registry.example.com/t/img@sha256:def"
	if _, err := cl.Ensure(ctx, specUpd); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Reconcile(ctx, clientObjectKeyRequest(ai)); err != nil {
		t.Fatal(err)
	}
	if err := fc.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-0"}, &corev1.Pod{}); !apierrors.IsNotFound(err) {
		t.Fatalf("stale ephemeral pod should be deleted on spec hash change, err = %v", err)
	}
	if _, err := rec.Reconcile(ctx, clientObjectKeyRequest(ai)); err != nil {
		t.Fatal(err)
	}
	recreated := &corev1.Pod{}
	if err := fc.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-0"}, recreated); err != nil {
		t.Fatalf("recreated ephemeral pod missing: %v", err)
	}
	if recreated.Annotations[AnnotationPodSpecHash] == origHash {
		t.Fatal("recreated ephemeral pod did not update spec hash")
	}

	// Stop -> Reconciler deletes pod, next reconcile settles Stopped.
	if _, err := cl.Stop(ctx, instance, "op_stop_eph.1", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Reconcile(ctx, clientObjectKeyRequest(ai)); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Reconcile(ctx, clientObjectKeyRequest(ai)); err != nil {
		t.Fatal(err)
	}
	stoppedAI, err := cl.FindDirect(ctx, instance)
	if err != nil || stoppedAI.Status.Phase != v1alpha1.PhaseStopped || stoppedAI.Status.ObservedAttemptID != "op_stop_eph.1" {
		t.Fatalf("stopped ephemeral AI = (%+v, %v)", stoppedAI, err)
	}

	// Forbidden pod creation fails cleanly without infinite retry.
	forbidPods := interceptor.NewClient(fc.(client.WithWatch), interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*corev1.Pod); ok {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, obj.GetName(), errors.New("pods create forbidden"))
			}
			return c.Create(ctx, obj, opts...)
		},
	})
	specForbid := spec
	specForbid.AttemptID = "op_eph_forbid.1"
	if _, err := cl.Ensure(ctx, specForbid); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Reconciler{Client: forbidPods, Reader: fc}).Reconcile(ctx, clientObjectKeyRequest(ai)); err != nil {
		t.Fatalf("forbidden ephemeral pod create must record PhaseFailed, got err = %v", err)
	}
	failedAI, err := cl.FindDirect(ctx, instance)
	if err != nil || failedAI.Status.Phase != v1alpha1.PhaseFailed || !strings.Contains(failedAI.Status.Message, "RBAC") {
		t.Fatalf("failed ephemeral AI = (%+v, %v)", failedAI, err)
	}
}

func TestEnsureRejectsEphemeralImmutabilityAndHandlesOldCRD(t *testing.T) {
	ctx := context.Background()
	fc := fakeCluster(t, false)
	cl := NewCluster(fc)

	durable := ensureSpec("", false)
	durable.AttemptID = "op_imm.1"
	durable.Env = map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": "tok-1"}
	if _, err := cl.Ensure(ctx, durable); err != nil {
		t.Fatal(err)
	}

	// Flipping durable -> ephemeral must be rejected BEFORE overwriting the bootstrap Secret.
	flip := durable
	flip.AttemptID = "op_imm.2"
	flip.Ephemeral = true
	flip.Env = map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": "tok-should-not-write"}
	if _, err := cl.Ensure(ctx, flip); !errors.Is(err, ErrImmutableField) {
		t.Fatalf("durable -> ephemeral err = %v, want ErrImmutableField", err)
	}
	sec, err := getBootstrapSecret(t, fc)
	if err != nil {
		t.Fatal(err)
	}
	if string(sec.Data["OPENGENT_TUNNEL_TOKEN"]) != "tok-1" || sec.Annotations[AnnotationBootstrapAttempt] != "op_imm.1" {
		t.Fatalf("rejected immutable Ensure modified bootstrap secret: data=%q ann=%v",
			string(sec.Data["OPENGENT_TUNNEL_TOKEN"]), sec.Annotations)
	}

	// Strict old CRD rejecting spec.ephemeral falls back to StatefulSet with fallback marker,
	// and subsequent Ensure(Ephemeral=true) retries keep succeeding instead of failing with ErrImmutableField.
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = v1alpha1.AddToScheme(s)
	strictOldCRD := fake.NewClientBuilder().WithScheme(s).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if ai, ok := obj.(*v1alpha1.AgentInstance); ok {
				if ai.Spec.Ephemeral {
					return apierrors.NewBadRequest(`AgentInstance in version "v1alpha1" cannot be handled: strict decoding error: unknown field "spec.ephemeral"`)
				}
				if ai.Spec.HostUsers != nil {
					return apierrors.NewBadRequest(`AgentInstance in version "v1alpha1" cannot be handled: strict decoding error: unknown field "spec.hostUsers"`)
				}
			}
			return c.Create(ctx, obj, opts...)
		},
	}).Build()
	oldCl := NewCluster(strictOldCRD)
	specOld := ensureSpec("", false)
	specOld.AttemptID = "op_oldcrd.1"
	specOld.Ephemeral = true
	created, err := oldCl.Ensure(ctx, specOld)
	if err != nil {
		t.Fatalf("old CRD ephemeral fallback failed: %v", err)
	}
	if created.Spec.Ephemeral || created.Annotations[AnnotationEphemeralFallback] != "true" {
		t.Fatalf("expected fallback marker on old CRD, got spec=%+v ann=%v", created.Spec, created.Annotations)
	}
	specOldRetry := specOld
	specOldRetry.AttemptID = "op_oldcrd.2"
	retried, err := oldCl.Ensure(ctx, specOldRetry)
	if err != nil {
		t.Fatalf("retry on old-CRD ephemeral fallback instance must succeed, got %v", err)
	}
	if retried.Spec.Ephemeral || retried.Annotations[AnnotationEphemeralFallback] != "true" {
		t.Fatalf("retried fallback instance = spec=%+v ann=%v", retried.Spec, retried.Annotations)
	}

	// Silent Warn-mode pruning of spec.ephemeral STILL recovers even if follow-up Patch fails,
	// because AnnotationEphemeralDesired is persisted atomically on the initial Create.
	pruningEphemeralPatchFails := fake.NewClientBuilder().WithScheme(s).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if ai, ok := obj.(*v1alpha1.AgentInstance); ok {
				ai.Spec.Ephemeral = false
			}
			return c.Create(ctx, obj, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if ai, ok := obj.(*v1alpha1.AgentInstance); ok && ai.Spec.AttemptID == "op_prune.1" {
				return apierrors.NewConflict(schema.GroupResource{Group: "opengent.io", Resource: "agentinstances"}, ai.Name, errors.New("follow-up patch conflict"))
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	pruneCl := NewCluster(pruningEphemeralPatchFails)
	specPrune := ensureSpec("", false)
	specPrune.AttemptID = "op_prune.1"
	specPrune.Ephemeral = true
	prunedCreated, err := pruneCl.Ensure(ctx, specPrune)
	if err != nil {
		t.Fatalf("warn-pruned ephemeral create failed: %v", err)
	}
	if prunedCreated.Annotations[AnnotationEphemeralDesired] != "true" {
		t.Fatalf("warn-pruned ephemeral create must atomically retain ephemeral-desired annotation: %v", prunedCreated.Annotations)
	}
	specPrune.AttemptID = "op_prune.2"
	if _, err := pruneCl.Ensure(ctx, specPrune); err != nil {
		t.Fatalf("retry after warn-pruned ephemeral create (even when follow-up patch failed) must succeed, got %v", err)
	}

	// Explicit L1 User Namespaces (hostUsers=false) MUST fail closed via DryRunAll BEFORE mutating etcd
	// on Create, Patch (Stopped CR), AND Patch (Running CR).
	specUserNS := ensureSpec("", false)
	specUserNS.AttemptID = "op_userns.1"
	specUserNS.HostUsers = ptr(false)
	strictOnlyUserNS := fake.NewClientBuilder().WithScheme(s).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if ai, ok := obj.(*v1alpha1.AgentInstance); ok && ai.Spec.HostUsers != nil {
				return apierrors.NewBadRequest(`unknown field "spec.hostUsers"`)
			}
			return c.Create(ctx, obj, opts...)
		},
	}).Build()
	if _, err := NewCluster(strictOnlyUserNS).Ensure(ctx, specUserNS); !errors.Is(err, ErrUserNamespacesUnsupported) {
		t.Fatalf("strict unknown spec.hostUsers err = %v, want ErrUserNamespacesUnsupported", err)
	}

	var realCreateCalls, realPatchCalls int
	warnPruneUserNS := fake.NewClientBuilder().WithScheme(s).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			isDryRun := false
			co := &client.CreateOptions{}
			for _, o := range opts {
				o.ApplyToCreate(co)
			}
			if len(co.DryRun) > 0 {
				isDryRun = true
			}
			if ai, ok := obj.(*v1alpha1.AgentInstance); ok {
				if !isDryRun && ai.Spec.HostUsers != nil {
					realCreateCalls++
				}
				ai.Spec.HostUsers = nil
			}
			return c.Create(ctx, obj, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			po := &client.PatchOptions{}
			for _, o := range opts {
				o.ApplyToPatch(po)
			}
			if _, ok := obj.(*v1alpha1.AgentInstance); ok && len(po.DryRun) == 0 {
				realPatchCalls++
			}
			err := c.Patch(ctx, obj, patch, opts...)
			if ai, ok := obj.(*v1alpha1.AgentInstance); ok && err == nil {
				ai.Spec.HostUsers = nil
			}
			return err
		},
	}).Build()
	if _, err := NewCluster(warnPruneUserNS).Ensure(ctx, specUserNS); !errors.Is(err, ErrUserNamespacesUnsupported) {
		t.Fatalf("warn-pruned Create spec.hostUsers err = %v, want ErrUserNamespacesUnsupported", err)
	}
	if realCreateCalls != 0 {
		t.Fatalf("DryRunAll must reject warn-pruned Create before persisting CR, got %d real Create calls", realCreateCalls)
	}
	nsName, _ := NamespaceName(tenant, project)
	instName, _ := InstanceName(instance)
	if err := warnPruneUserNS.Get(ctx, client.ObjectKey{Namespace: nsName, Name: instName}, &v1alpha1.AgentInstance{}); !apierrors.IsNotFound(err) {
		t.Fatalf("warn-pruned Create must leave no CR behind, got err=%v", err)
	}
	// Existing Stopped AND already-Running CR patched with hostUsers=false pruned -> DryRunAll rejects with ZERO real Patch calls!
	for _, initiallyRunning := range []bool{false, true} {
		existingCR := &v1alpha1.AgentInstance{
			ObjectMeta: metav1.ObjectMeta{Name: instName, Namespace: nsName, Labels: map[string]string{LabelManagedBy: ManagedBy, LabelInstance: instance}},
			Spec: v1alpha1.AgentInstanceSpec{
				InstanceID: instance, TenantID: tenant, ProjectID: project,
				Image: "registry.example.com/t/img@sha256:abc", Running: initiallyRunning, AttemptID: "op_old.1",
				Resources: v1alpha1.InstanceResources{CPUMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30},
			},
		}
		_ = warnPruneUserNS.Delete(ctx, existingCR)
		if err := warnPruneUserNS.Create(ctx, existingCR); err != nil {
			t.Fatal(err)
		}
		realPatchCalls = 0
		if _, err := NewCluster(warnPruneUserNS).Ensure(ctx, specUserNS); !errors.Is(err, ErrUserNamespacesUnsupported) {
			t.Fatalf("running=%v warn-pruned Patch err = %v, want ErrUserNamespacesUnsupported", initiallyRunning, err)
		}
		if realPatchCalls != 0 {
			t.Fatalf("running=%v DryRunAll must reject warn-pruned Patch before mutating CR, got %d real Patch calls", initiallyRunning, realPatchCalls)
		}
		afterPatch := &v1alpha1.AgentInstance{}
		if err := warnPruneUserNS.Get(ctx, client.ObjectKey{Namespace: nsName, Name: instName}, afterPatch); err != nil {
			t.Fatal(err)
		}
		if afterPatch.Spec.Running != initiallyRunning || afterPatch.Spec.AttemptID != "op_old.1" {
			t.Fatalf("running=%v CR was mutated despite ErrUserNamespacesUnsupported: %+v", initiallyRunning, afterPatch.Spec)
		}
	}
}

func TestReconcileEphemeralAttemptRetryFencingAndOwnership(t *testing.T) {
	ctx := context.Background()
	fc := fakeCluster(t, false)
	cl := NewCluster(fc)
	rec := &Reconciler{Client: fc, Reader: fc}

	spec := ensureSpec("", false)
	spec.Ephemeral = true
	spec.AttemptID = "op_retry.1"
	spec.Env = map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": "tok-1"}
	ai, err := cl.Ensure(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Reconcile(ctx, clientObjectKeyRequest(ai)); err != nil {
		t.Fatal(err)
	}

	// Mark pod Failed on op_retry.1.
	pod := &corev1.Pod{}
	if err := fc.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-0"}, pod); err != nil {
		t.Fatal(err)
	}
	if pod.Annotations[AnnotationPodAttempt] != "op_retry.1" {
		t.Fatalf("pod attempt annotation = %q, want op_retry.1", pod.Annotations[AnnotationPodAttempt])
	}
	pod.Status.Phase = corev1.PodFailed
	pod.Status.Reason = "OOMKilled"
	if err := fc.Status().Update(ctx, pod); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Reconcile(ctx, clientObjectKeyRequest(ai)); err != nil {
		t.Fatal(err)
	}
	gotAI, _ := cl.FindDirect(ctx, instance)
	if gotAI.Status.Phase != v1alpha1.PhaseFailed {
		t.Fatalf("same-attempt failed pod phase = %q, want Failed", gotAI.Status.Phase)
	}
	// Idempotent replay of the SAME attempt does NOT delete the pod.
	if _, err := rec.Reconcile(ctx, clientObjectKeyRequest(ai)); err != nil {
		t.Fatal(err)
	}
	if err := fc.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-0"}, &corev1.Pod{}); err != nil {
		t.Fatalf("same-attempt reconcile must keep pod: %v", err)
	}

	// New attempt (op_retry.2) with identical image/spec MUST delete old failed pod and recreate fresh pod.
	spec2 := spec
	spec2.AttemptID = "op_retry.2"
	spec2.Env = map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": "tok-2"}
	if _, err := cl.Ensure(ctx, spec2); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Reconcile(ctx, clientObjectKeyRequest(ai)); err != nil {
		t.Fatal(err)
	}
	if err := fc.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-0"}, &corev1.Pod{}); !apierrors.IsNotFound(err) {
		t.Fatalf("new attempt must delete old pod, got err=%v", err)
	}
	midAI, _ := cl.FindDirect(ctx, instance)
	if midAI.Status.Phase != v1alpha1.PhasePending {
		t.Fatalf("while recreating old attempt pod, phase = %q, want Pending (must not inherit old Failed)", midAI.Status.Phase)
	}
	if _, err := rec.Reconcile(ctx, clientObjectKeyRequest(ai)); err != nil {
		t.Fatal(err)
	}
	freshPod := &corev1.Pod{}
	if err := fc.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-0"}, freshPod); err != nil {
		t.Fatalf("fresh pod for op_retry.2 missing: %v", err)
	}
	if freshPod.Annotations[AnnotationPodAttempt] != "op_retry.2" {
		t.Fatalf("fresh pod attempt = %q, want op_retry.2", freshPod.Annotations[AnnotationPodAttempt])
	}

	// Stop precedes start-resource writes: use full DefaultStopGrace (120s) so Stop leaves the Pod for Reconciler,
	// and intercept Apply (not Patch) on NetworkPolicy to prove Stop succeeds even when NetworkPolicy Apply is forbidden.
	if _, err := cl.Stop(ctx, instance, "op_stop_first.1", DefaultStopGrace*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := fc.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-0"}, &corev1.Pod{}); err != nil {
		t.Fatalf("expected pod to remain until Reconciler runs with full grace, got err=%v", err)
	}
	forbidNP := interceptor.NewClient(fc.(client.WithWatch), interceptor.Funcs{
		Apply: func(ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
			if u, ok := obj.(interface{ GetKind() string }); ok && u.GetKind() == "NetworkPolicy" {
				return apierrors.NewForbidden(schema.GroupResource{Group: "networking.k8s.io", Resource: "networkpolicies"}, "opengent-ephemeral", errors.New("np apply forbidden"))
			}
			return c.Apply(ctx, obj, opts...)
		},
	})
	if _, err := (&Reconciler{Client: forbidNP, Reader: fc}).Reconcile(ctx, clientObjectKeyRequest(ai)); err != nil {
		t.Fatalf("stop reconcile must not fail on NetworkPolicy Apply error: %v", err)
	}
	if err := fc.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-0"}, &corev1.Pod{}); !apierrors.IsNotFound(err) {
		t.Fatalf("stop reconcile must delete pod even when NetworkPolicy Apply would fail, err=%v", err)
	}

	// Foreign-owned pod (e.g., owned by a StatefulSet) must NEVER be adopted or deleted by Reconciler, Stop, or Withdraw.
	foreignPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ai.Name + "-0",
			Namespace: ai.Namespace,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "StatefulSet", Name: ai.Name, UID: "sts-foreign-uid", Controller: ptr(true),
			}},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "runtime", Image: "img"}}},
	}
	if err := fc.Create(ctx, foreignPod); err != nil {
		t.Fatal(err)
	}
	spec3 := spec
	spec3.AttemptID = "op_foreign.1"
	if _, err := cl.Ensure(ctx, spec3); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Reconcile(ctx, clientObjectKeyRequest(ai)); err != nil {
		t.Fatal(err)
	}
	gotForeign := &corev1.Pod{}
	if err := fc.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-0"}, gotForeign); err != nil {
		t.Fatalf("foreign pod must not be deleted by Reconciler: %v", err)
	}
	foreignAI, _ := cl.FindDirect(ctx, instance)
	if foreignAI.Status.Phase != v1alpha1.PhaseFailed || !strings.Contains(foreignAI.Status.Message, "owned by another resource") {
		t.Fatalf("foreign pod conflict AI = %+v, want PhaseFailed ownership error", foreignAI.Status)
	}
	// Short-grace Stop and WithdrawAttempt must ALSO refuse to delete the foreign-owned ephemeral pod.
	if _, err := cl.Stop(ctx, instance, "op_foreign_stop.1", 5*time.Second); err == nil || !strings.Contains(err.Error(), "owned by another resource") {
		t.Fatalf("short-grace Stop on foreign ephemeral pod err = %v, want ownership error", err)
	}
	if err := fc.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-0"}, &corev1.Pod{}); err != nil {
		t.Fatalf("foreign pod must survive short-grace Stop: %v", err)
	}
	specWithdraw := spec
	specWithdraw.AttemptID = "op_foreign_wd.1"
	wdAI, err := cl.Ensure(ctx, specWithdraw)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cl.WithdrawAttempt(ctx, instance, "op_foreign_wd.1", wdAI.ResourceVersion, "op_foreign_wd.1"+WithdrawSuffix); err == nil || !strings.Contains(err.Error(), "owned by another resource") {
		t.Fatalf("WithdrawAttempt on foreign ephemeral pod err = %v, want ownership error", err)
	}
	if err := fc.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-0"}, &corev1.Pod{}); err != nil {
		t.Fatalf("foreign pod must survive WithdrawAttempt: %v", err)
	}
	_ = fc.Delete(ctx, foreignPod)

	// Stale cached CR with Running=true must NOT create a pod if live CR has DeletionTimestamp.
	liveAI, _ := cl.FindDirect(ctx, instance)
	staleCacheAI := liveAI.DeepCopy()
	staleCache := fakeCluster(t, false, staleCacheAI)
	deletingLive := liveAI.DeepCopy()
	now := metav1.Now()
	deletingLive.DeletionTimestamp = &now
	deletingLive.Finalizers = []string{"foregroundDeletion"}
	deletingReader := fake.NewClientBuilder().WithScheme(fc.Scheme()).WithObjects(deletingLive).Build()
	if _, err := (&Reconciler{Client: staleCache, Reader: deletingReader}).Reconcile(ctx, clientObjectKeyRequest(staleCacheAI)); err != nil {
		t.Fatalf("reconcile with deleting live CR returned err: %v", err)
	}
	if err := staleCache.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-0"}, &corev1.Pod{}); !apierrors.IsNotFound(err) {
		t.Fatalf("stale Running=true reconcile must NOT create pod when live CR is deleting, got err=%v", err)
	}
}

func TestWaitGoneWaitsForLingeringPodAndPVCAndReportsResidualIDs(t *testing.T) {
	ctx := context.Background()
	fc := fakeCluster(t, false)
	cl := NewCluster(fc)

	spec := ensureSpec("", false)
	spec.Ephemeral = true
	spec.AttemptID = "op_wg.1"
	ai, err := cl.Ensure(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: ai.Name + "-0", Namespace: ai.Namespace,
			Labels: map[string]string{LabelManagedBy: ManagedBy, LabelInstance: instance},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "runtime", Image: "img"}}},
	}
	if err := fc.Create(ctx, pod); err != nil {
		t.Fatal(err)
	}
	// Delete CR while Pod still lingers (e.g., background delete or GC race).
	if err := fc.Delete(ctx, ai); err != nil {
		t.Fatal(err)
	}

	// Residual lister and HasInstanceResources both detect the lingering Pod even after CR is gone.
	ids, err := cl.ListResidualInstanceIDs(ctx)
	if err != nil || len(ids) != 1 || ids[0] != instance {
		t.Fatalf("ListResidualInstanceIDs = (%v, %v), want [%s]", ids, err, instance)
	}
	if has, err := cl.HasInstanceResources(ctx, instance); err != nil || !has {
		t.Fatalf("HasInstanceResources = (%v, %v), want (true, nil)", has, err)
	}

	shortCtx, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
	defer cancel()
	if err := cl.WaitGone(shortCtx, instance); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitGone must block while pod still exists after CR deletion, got %v", err)
	}

	if err := fc.Delete(ctx, pod); err != nil {
		t.Fatal(err)
	}
	if err := cl.WaitGone(ctx, instance); err != nil {
		t.Fatalf("WaitGone after pod deleted = %v, want nil", err)
	}

	// Cold Cluster (no cached key) MUST also check lingering PVC (e.g., old-CRD fallback) in Mode A,
	// while Mode B (WithTunnelOnly(true)) skips PVC reads.
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: ai.Name + "-home", Namespace: ai.Namespace,
			Labels: map[string]string{LabelManagedBy: ManagedBy, LabelInstance: instance},
		},
	}
	if err := fc.Create(ctx, pvc); err != nil {
		t.Fatal(err)
	}
	coldModeA := NewCluster(fc)
	shortPVC, cancelPVC := context.WithTimeout(ctx, 350*time.Millisecond)
	defer cancelPVC()
	if err := coldModeA.WaitGone(shortPVC, instance); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cold Mode A WaitGone must wait while lingering PVC exists, got %v", err)
	}
	if err := NewCluster(fc).WithTunnelOnly(true).WaitGone(ctx, instance); err != nil {
		t.Fatalf("Mode B tunnel-only WaitGone should not fail on PVC check, got %v", err)
	}
	_ = fc.Delete(ctx, pvc)
	if err := coldModeA.WaitGone(ctx, instance); err != nil {
		t.Fatalf("cold Mode A WaitGone after PVC deleted = %v, want nil", err)
	}
}

func TestClusterKeyCacheIdentityLRUAndLabelMismatchRejection(t *testing.T) {
	ctx := context.Background()
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = v1alpha1.AddToScheme(s)

	realNS, _ := NamespaceName(tenant, project)
	instName, _ := InstanceName(instance)
	realAI := &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{
			Name: instName, Namespace: realNS,
			Labels: map[string]string{LabelManagedBy: ManagedBy, LabelInstance: instance},
		},
		Spec: v1alpha1.AgentInstanceSpec{InstanceID: instance, TenantID: tenant, ProjectID: project, AttemptID: "op_real.1"},
	}

	// 1. Stale informer holds wrong namespace -> live Get 404 is non-authoritative -> falls back to live label LIST and finds realAI!
	wrongNSAI := realAI.DeepCopy()
	wrongNSAI.Namespace = "og-stale-wrong-namespace"
	wrongNSAI.Spec.TenantID = "tnt_01m53qq6ecc85a2rp0000000zz"
	informerCache := fake.NewClientBuilder().WithScheme(s).WithObjects(wrongNSAI).Build()
	live := fake.NewClientBuilder().WithScheme(s).WithObjects(realAI).Build()

	cl := NewCluster(informerCache).WithAPIReader(live)
	got, err := cl.FindDirect(ctx, instance)
	if err != nil {
		t.Fatalf("non-authoritative informer 404 must fall back to live label LIST, got err=%v", err)
	}
	if got.Namespace != realNS || got.Spec.AttemptID != "op_real.1" {
		t.Fatalf("FindDirect returned %s/%s (%s), want %s/%s", got.Namespace, got.Name, got.Spec.AttemptID, realNS, instName)
	}

	// 2. Cached non-canonical key whose resource name was reused by another instance must fail identity check and fall back.
	otherID := "ins_01m53qq6ecc85a2rp0000000dd"
	reusedOther := &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{
			Name: "legacy-reused", Namespace: "default",
			Labels: map[string]string{LabelManagedBy: ManagedBy, LabelInstance: otherID},
		},
		Spec: v1alpha1.AgentInstanceSpec{InstanceID: otherID, TenantID: tenant, ProjectID: project},
	}
	liveWithReuse := fake.NewClientBuilder().WithScheme(s).WithObjects(realAI, reusedOther).Build()
	clReuse := NewCluster(liveWithReuse).WithAPIReader(liveWithReuse)
	clReuse.keys[instance] = cachedInstanceKey{
		key:           client.ObjectKey{Namespace: "default", Name: "legacy-reused"},
		authoritative: false,
	}
	found, err := clReuse.FindDirect(ctx, instance)
	if err != nil || found.Spec.InstanceID != instance || found.Namespace != realNS {
		t.Fatalf("identity mismatch on cached key must fall back to real instance, got (%+v, %v)", found, err)
	}

	// 3. Final label LIST must ALSO reject an object whose LabelInstance disagrees with Spec.InstanceID.
	mismatched := &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{
			Name: "mismatched-obj", Namespace: "default",
			Labels: map[string]string{LabelManagedBy: ManagedBy, LabelInstance: instance},
		},
		Spec: v1alpha1.AgentInstanceSpec{InstanceID: otherID, TenantID: tenant, ProjectID: project},
	}
	liveMismatch := fake.NewClientBuilder().WithScheme(s).WithObjects(mismatched).Build()
	if gotBad, err := NewCluster(liveMismatch).FindDirect(ctx, instance); err == nil || gotBad != nil {
		t.Fatalf("findByLabel must reject object with mismatched Spec.InstanceID, got (%+v, %v)", gotBad, err)
	}

	// 4. Bounded LRU removes forgotten entries immediately so create/delete churn never grows keysLRU unboundedly.
	lruCl := NewCluster(live)
	for i := range 200 {
		aiCopy := realAI.DeepCopy()
		aiCopy.Spec.InstanceID = instance
		aiCopy.Labels[LabelInstance] = instance
		lruCl.rememberObject(aiCopy, true)
		entry, ok := lruCl.cachedKey(instance)
		if !ok {
			t.Fatalf("iter %d: missing cached key", i)
		}
		if !lruCl.forgetKeyIf(instance, entry) {
			t.Fatalf("iter %d: forgetKeyIf returned false", i)
		}
	}
	if len(lruCl.keys) != 0 || lruCl.keysLRU.Len() != 0 {
		t.Fatalf("LRU leaked entries after churn: map=%d lru=%d", len(lruCl.keys), lruCl.keysLRU.Len())
	}
}
