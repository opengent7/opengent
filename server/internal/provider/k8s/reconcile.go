package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

// FieldOwner 是 server-side apply 的字段管理者。
const FieldOwner = "opengent"

// BootstrapFieldOwner 是引导 Secret 内容的字段管理者。它与 FieldOwner 分开：旧版本的调和器以 FieldOwner apply 不带内容的
// 引导 Secret 时（新旧组件混跑），不会删除写入方以这个管理者写入的引导变量。
const BootstrapFieldOwner = "opengent-bootstrap"

// pendingRequeue 是阶段未定时的兜底重查间隔；正常情况下由 StatefulSet / Pod 的变化事件触发调和。
const pendingRequeue = 5 * time.Second

// Reconciler 把 AgentInstance 调和为实例资源并回写阶段（plan-execution-runtime.md 第 3 节）。Operator（模式 A）与
// 控制面（模式 B）共用；它只依赖 client.Client。
type Reconciler struct {
	Client client.Client
	// ScheduleTimeout 是实例 Pod 无法调度时等待的时间；为 0 时使用 DefaultScheduleTimeout。
	ScheduleTimeout time.Duration
}

// SetupWithManager 注册控制器：监听 AgentInstance、它拥有的 StatefulSet，以及实例 Pod（Pod 归 StatefulSet 所有，按
// 实例标签映射回 AgentInstance）。
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("agentinstance").
		For(&v1alpha1.AgentInstance{}).
		Owns(&appsv1.StatefulSet{}).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(podToInstance),
			builder.WithPredicates(predicate.NewPredicateFuncs(func(o client.Object) bool {
				return o.GetLabels()[LabelManagedBy] == ManagedBy && o.GetLabels()[LabelInstance] != ""
			}))).
		Complete(r)
}

func podToInstance(_ context.Context, o client.Object) []reconcile.Request {
	name, err := InstanceName(o.GetLabels()[LabelInstance])
	if err != nil {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: o.GetNamespace(), Name: name}}}
}

// Reconcile 应用渲染结果并更新阶段。删除中的 AgentInstance 不再应用资源，由属主引用级联删除。
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	ai := &v1alpha1.AgentInstance{}
	if err := r.Client.Get(ctx, req.NamespacedName, ai); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	if !ai.DeletionTimestamp.IsZero() {
		return reconcile.Result{}, nil
	}
	sts, err := r.applyResources(ctx, ai)
	if err != nil {
		if apierrors.IsInvalid(err) || apierrors.IsForbidden(err) {
			// 规格无法应用（例如缩小卷、配额拒绝）：重试不会成功，回报失败让控制面处理。
			return reconcile.Result{}, r.setStatus(ctx, ai, v1alpha1.PhaseFailed, err.Error())
		}
		return reconcile.Result{}, err
	}
	pod := &corev1.Pod{}
	if err := r.Client.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: sts.Name + "-0"}, pod); err != nil {
		if !apierrors.IsNotFound(err) {
			return reconcile.Result{}, err
		}
		pod = nil
	}
	timeout := r.ScheduleTimeout
	if timeout <= 0 {
		timeout = DefaultScheduleTimeout
	}
	phase, msg := observePhase(ai.Spec, sts, pod, time.Now(), timeout)
	if err := r.setStatus(ctx, ai, phase, msg); err != nil {
		return reconcile.Result{}, err
	}
	if !settled(ai.Spec, phase) {
		return reconcile.Result{RequeueAfter: pendingRequeue}, nil
	}
	return reconcile.Result{}, nil
}

// applyResources 以 server-side apply 应用实例资源（属主为 AgentInstance），返回 apply 响应中的 StatefulSet。
func (r *Reconciler) applyResources(ctx context.Context, ai *v1alpha1.AgentInstance) (*appsv1.StatefulSet, error) {
	res, err := RenderInstance(ai)
	if err != nil {
		return nil, err
	}
	gvk := v1alpha1.GroupVersion.WithKind("AgentInstance")
	owner := metav1.OwnerReference{
		APIVersion: gvk.GroupVersion().String(), Kind: gvk.Kind, Name: ai.Name, UID: ai.UID,
		Controller: ptr(true), BlockOwnerDeletion: ptr(true),
	}
	if err := r.bootstrapSecret(ctx, ai, res.BootstrapSecret, owner); err != nil {
		return nil, err
	}
	objs := []client.Object{res.PVC, res.Service, res.NetworkPolicy, res.StatefulSet}
	for _, o := range objs {
		o.SetOwnerReferences([]metav1.OwnerReference{owner})
		if err := Apply(ctx, r.Client, o); err != nil {
			return nil, fmt.Errorf("apply %T %s: %w", o, o.GetName(), err)
		}
	}
	return res.StatefulSet, nil
}

// bootstrapSecret 让引导 Secret 归 AgentInstance 所有（随实例级联删除）。写入方在 AgentInstance 存在之前写入 Secret，
// 不知道它的 UID，因此由调和器补上属主引用：用 merge patch 只改 ownerReferences，不涉及 Secret 的内容，也不需要读取权限。
//
// 兼容旧版本的写入方（一个版本）：AgentInstance 仍带 spec.bootstrapEnv 时，先把它写入 Secret，再从 AgentInstance 中清除，
// 令牌不再留在自定义资源里。
func (r *Reconciler) bootstrapSecret(ctx context.Context, ai *v1alpha1.AgentInstance, name string, owner metav1.OwnerReference) error {
	if len(ai.Spec.BootstrapEnv) > 0 {
		sec, err := RenderBootstrapSecret(ai.Spec.TenantID, ai.Spec.ProjectID, ai.Spec.InstanceID, ai.Spec.BootstrapEnv)
		if err != nil {
			return err
		}
		sec.SetOwnerReferences([]metav1.OwnerReference{owner})
		if err := ApplyAs(ctx, r.Client, sec, BootstrapFieldOwner); err != nil {
			return fmt.Errorf("apply bootstrap secret %s: %w", name, err)
		}
		// bootstrapSecretName 在 CRD 早于本版本时被裁剪，不影响引用（为空即约定的名字）。
		patch, err := json.Marshal(map[string]any{"spec": map[string]any{"bootstrapEnv": nil, "bootstrapSecretName": name}})
		if err != nil {
			return err
		}
		if err := r.Client.Patch(ctx, ai, client.RawPatch(types.MergePatchType, patch), client.FieldOwner(FieldOwner)); err != nil {
			return fmt.Errorf("remove bootstrap env from %s: %w", ai.Name, err)
		}
		return nil
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"ownerReferences": []metav1.OwnerReference{owner}}})
	if err != nil {
		return err
	}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ai.Namespace, Name: name}}
	if err := r.Client.Patch(ctx, sec, client.RawPatch(types.MergePatchType, patch), client.FieldOwner(FieldOwner)); err != nil {
		if apierrors.IsNotFound(err) {
			// 没有引导 Secret（写入方尚未写入或已被删除）：Pod 以配置错误失败并回报，这里不重试。
			return nil
		}
		return fmt.Errorf("adopt bootstrap secret %s: %w", name, err)
	}
	return nil
}

// setStatus 在阶段变化时更新状态；阶段是期望状态的最终结果时记录对应的尝试。
func (r *Reconciler) setStatus(ctx context.Context, ai *v1alpha1.AgentInstance, phase, msg string) error {
	next := ai.Status.DeepCopy()
	next.Phase, next.Message = phase, msg
	if settled(ai.Spec, phase) {
		next.ObservedAttemptID = ai.Spec.AttemptID
	}
	cond := metav1.Condition{Type: "Ready", Status: metav1.ConditionFalse, Reason: phase, Message: msg, ObservedGeneration: ai.Generation}
	if phase == v1alpha1.PhaseRunning {
		cond.Status = metav1.ConditionTrue
	}
	meta.SetStatusCondition(&next.Conditions, cond)
	if next.Phase == ai.Status.Phase && next.Message == ai.Status.Message && next.ObservedAttemptID == ai.Status.ObservedAttemptID &&
		meta.IsStatusConditionPresentAndEqual(ai.Status.Conditions, "Ready", cond.Status) {
		return nil
	}
	ai.Status = *next
	if err := r.Client.Status().Update(ctx, ai); err != nil {
		if apierrors.IsConflict(err) {
			return nil // 已有更新的版本，随后的事件会再次调和
		}
		return fmt.Errorf("update status of %s: %w", ai.Name, err)
	}
	return nil
}

// Apply 以 server-side apply 应用一个渲染出的对象，并把服务端返回的结果写回 obj。对象必须带 TypeMeta。
func Apply(ctx context.Context, c client.Client, obj client.Object) error {
	return ApplyAs(ctx, c, obj, FieldOwner)
}

// ApplyAs 与 Apply 相同，但以 owner 作为字段管理者。
func ApplyAs(ctx context.Context, c client.Client, obj client.Object, owner string) error {
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return err
	}
	u := &unstructured.Unstructured{Object: raw}
	unstructured.RemoveNestedField(u.Object, "metadata", "creationTimestamp")
	unstructured.RemoveNestedField(u.Object, "status")
	if err := c.Apply(ctx, client.ApplyConfigurationFromUnstructured(u), client.FieldOwner(owner), client.ForceOwnership); err != nil {
		return err
	}
	return runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, obj)
}

var _ reconcile.Reconciler = (*Reconciler)(nil)
