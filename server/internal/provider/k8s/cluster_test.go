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

// applyRecorder 记录 Cluster.Ensure 以 server-side apply 写入的对象种类；forbid 中的种类返回 403（模拟 RBAC 拒绝）。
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

// TestEnsureSelectsTheImageArchitecture：使用按单一架构构建的自定义镜像时，AgentInstance 带 kubernetes.io/arch 选择器，
// 共用的渲染把它写入 Pod（模式 A / B 相同）；标准镜像不限制架构。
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

// TestEnsureReportsAForbiddenRegistrySecret：集群内组件不能写入 og-registry（RBAC 清单未更新）时返回可判定的错误，且不写入
// AgentInstance（Pod 不会以缺失的拉取凭据反复拉取失败）。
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
	// 其他错误不归为权限问题。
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

	// 1. Stop 等待期间资源已不存在：WaitStopped 立即返回 PhaseStopped，不吞掉 ErrNotFound 空等超时。
	stopCtx, stopCancel := context.WithCancel(context.Background())
	defer stopCancel()
	res, err := cl.WaitStopped(stopCtx, instance, "op_stop.1")
	if err != nil || res.Phase != v1alpha1.PhaseStopped {
		t.Fatalf("WaitStopped on absent CR = (%+v, %v), want PhaseStopped", res, err)
	}

	// 2. Ensure 等待期间资源尚未创建：WaitResult 保留等待新建资源出现的语义，直到 ctx 取消。
	ensureCtx, ensureCancel := context.WithCancel(context.Background())
	ensureCancel()
	if _, err := cl.WaitResult(ensureCtx, instance, "op_ensure.1", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("WaitResult on absent CR with canceled ctx = %v, want context.Canceled", err)
	}

	// 3. WithdrawAttempt 核对期望尝试与乐观并发版本：仅撤回匹配的尝试，绝不覆盖更新的 op_new.1。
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
	// forbidSecrets=true 模拟模式 B 引导 Secret 403：一旦已锁存 Failed: unschedulable，后续调和不得被 applyResources 的 403 覆盖终态原因。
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

	// live 代表真实 apiserver；staleCache 模拟滞后停留在 op_1.1-withdraw 的 informer 缓存。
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

	// 真实 apiserver 已推进到 Running=true, AttemptID=op_2.1，且已创建新 Pod（uid-op2）；滞后缓存里仍是旧 Pod（uid-op1）。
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

	// Client 读走滞后缓存、写操作落到 live，但通过 WithAPIReader(live) 直连确认真实状态。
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

	// 再测 UID 前置条件保护：即使读取旧 Pod（uid-op1）后、Delete 送达前新尝试替换成了 uid-op2，Preconditions{UID} 也必须拒绝删除 uid-op2。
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

	// 滞后缓存查不到 CR（NotFound），但真实 apiserver 仍有 Pending 状态的撤回中 CR 时，WaitStopped 绝不误判 Stopped。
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

	// 对已撤回的同一尝试重放 Ensure(op_5.1) 必须保持 Running=false, AttemptID=op_5.1-withdraw；真正的新尝试 op_5.2 才能重新启动。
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

	// 并发窗口：Ensure(op_6.1) 读取旧版本后、Apply 送达前并发发生 WithdrawAttempt(op_6.1)，ResourceVersion 冲突重试后仍保持停止。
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

	// 真正的新尝试编号 op_5.2 可以正常将已撤回实例重新启动。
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

	// 更高命令序号 op_5.2 正在运行时重放旧的 Ensure(op_5.1)，必须返回 ErrAttemptSuperseded 且不改动 CR 或引导 Secret。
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

	// 撤回 op_5.2（CR 为 op_5.2-withdraw / Running=false）后再重放旧的 Ensure(op_5.1)，同样必须拒绝且保持停止。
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

	// informer 缓存为空（未命中）而实时 apiserver 中实例仍在运行时，Cluster.Stop 必须经直连 API 停止真实 CR。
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
	// 通过真实 HTTP REST 客户端模拟真实 kube-apiserver 行为：
	//   - PATCH 若对已存在对象携带 resourceVersion="0" 立即返回 422 Invalid；
	//   - POST Create 在首次 GET 返回 404 后遇到并发已创建并撤回的对象时返回 409 AlreadyExists，
	//     Cluster.Ensure 直连重读后识别 op_race.1-withdraw 并保持停止，不报错。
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
					// 模拟在第二次创建循环首次 GET 返回 404 后、POST Create 送达前，另一并发请求已创建并撤回了同一尝试。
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
	// controller-runtime fakeClient 只实现了 Preconditions.ResourceVersion 且 Create 固定从 "1" 起算，这里补齐真实 apiserver 的 Preconditions.UID 语义校验。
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
	// 同一实例首次 Create 带单架构自定义镜像（nodeSelector=arm64、imagePullSecret=og-registry、egressProxy），
	// 下一次 Ensure 切换为无架构限制的标准镜像并关闭可选字段时，开启真实 managedFields 跟踪的 CR 与调和出的 StatefulSet
	// 均必须清除旧选择器与拉取凭据，同时保留集群原有的 storageClassName。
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
	// 模拟集群准入或管理员在 CR 上保留了 storageClassName。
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
	// 重建已进入 op_rebuild.3 后重放旧的 Delete(op_rebuild.2)，必须返回 ErrAttemptSuperseded 且绝不删除新一代 CR；
	// 若 Delete(op_rebuild.2) 直读时尚为 op_rebuild.2，但在发送 Delete 前已被并发替换为新一代 op_rebuild.3（UID/RV 变化），
	// Preconditions 触发 409 Conflict 后重读同样必须拒绝删除新一代 CR。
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

	// 进一步验证直读通过后、Delete 送达前发生世代替换时的 UID/ResourceVersion 前置条件冲突重判。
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
				// 模拟真实 apiserver 语义校验 Preconditions.UID 与全局递增 ResourceVersion。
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

// TestWithdrawAttemptPreservesBoundFenceSeq 覆盖 v37 P2-4：
// WithdrawAttempt 将 Spec.AttemptID 改为 <op>.<n>-withdraw 时必须在同一乐观锁 Patch 中将已核验的数据库 fence_seq
// 重新绑定到 withdrawAttemptID，确保后续携带更高 fence_seq=13 但 ULID 早 1ms 的合法 Ensure 不会被误判 ATTEMPT_SUPERSEDED，
// 同时携带更旧 fence_seq=11 但 ULID 晚 5ms 的过期 Ensure 仍被拒收。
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
	opLaterSkewed := makeOpAt(nowMS-1, 0x11) // 合法新操作，但签发副本时钟早 1ms
	opStaleFuture := makeOpAt(nowMS+5, 0x33) // 过期操作，但 ULID 时间戳晚 5ms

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

	// 1) 过期 Ensure（fence_seq=11 < 12，尽管 ULID 晚 5ms）必须被拒绝。
	sStale := ensureSpec("", false)
	sStale.AttemptID = opStaleFuture + ".1"
	sStale.FenceSeq = 11
	if _, err := cl.Ensure(ctx, sStale); !errors.Is(err, ErrAttemptSuperseded) {
		t.Fatalf("stale Ensure(fence_seq=11) after WithdrawAttempt err = %v, want ErrAttemptSuperseded", err)
	}

	// 2) 合法新 Ensure（fence_seq=13 > 12，尽管签发副本 ULID 早 1ms）必须成功并绑定 13@opLaterSkewed.1。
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
