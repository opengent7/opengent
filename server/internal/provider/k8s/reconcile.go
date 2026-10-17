package k8s

import (
	"context"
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

// pendingRequeue 是阶段未定时的兜底重查间隔；正常情况下由 StatefulSet / Pod 的变化事件触发调和。
const pendingRequeue = 5 * time.Second

// Reconciler 把 AgentInstance 调和为实例资源并回写阶段（plan-execution-runtime.md 第 3 节）。Operator（模式 A）与
// 控制面（模式 B）共用；它只依赖 client.Client。
type Reconciler struct {
	Client client.Client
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
	phase, msg := observePhase(ai.Spec, sts, pod)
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
	objs := []client.Object{res.Secret, res.PVC, res.Service, res.NetworkPolicy, res.StatefulSet}
	for _, o := range objs {
		o.SetOwnerReferences([]metav1.OwnerReference{owner})
		if err := Apply(ctx, r.Client, o); err != nil {
			return nil, fmt.Errorf("apply %T %s: %w", o, o.GetName(), err)
		}
	}
	return res.StatefulSet, nil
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
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return err
	}
	u := &unstructured.Unstructured{Object: raw}
	unstructured.RemoveNestedField(u.Object, "metadata", "creationTimestamp")
	unstructured.RemoveNestedField(u.Object, "status")
	if err := c.Apply(ctx, client.ApplyConfigurationFromUnstructured(u), client.FieldOwner(FieldOwner), client.ForceOwnership); err != nil {
		return err
	}
	return runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, obj)
}

var _ reconcile.Reconciler = (*Reconciler)(nil)
