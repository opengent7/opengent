package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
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

const FieldOwner = "opengent"

// 与 FieldOwner 分离，防混部旧调和器以 FieldOwner apply 空内容 Secret 时清掉引导变量。
const BootstrapFieldOwner = "opengent-bootstrap"

const pendingRequeue = 5 * time.Second

type Reconciler struct {
	Client          client.Client
	Reader          client.Reader
	ScheduleTimeout time.Duration
}

func (r *Reconciler) reader() client.Reader {
	if r.Reader != nil {
		return r.Reader
	}
	return r.Client
}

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

func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	ai := &v1alpha1.AgentInstance{}
	if err := r.Client.Get(ctx, req.NamespacedName, ai); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	if !ai.DeletionTimestamp.IsZero() {
		return reconcile.Result{}, nil
	}
	// 调度超时终态须在任何资源操作前锁存，防被后续 403 或容量恢复覆盖撤回依据。
	if ai.Spec.Running && ai.Status.Phase == v1alpha1.PhaseFailed &&
		ai.Status.ObservedAttemptID == ai.Spec.AttemptID && strings.HasPrefix(ai.Status.Message, MessageUnschedulable) {
		return reconcile.Result{}, nil
	}
	timeout := r.ScheduleTimeout
	if timeout <= 0 {
		timeout = DefaultScheduleTimeout
	}
	if ai.Spec.Ephemeral {
		return r.reconcileEphemeral(ctx, ai, timeout)
	}
	sts, err := r.applyResources(ctx, ai)
	if err != nil {
		if errors.Is(err, ErrAttemptSuperseded) {
			return reconcile.Result{}, nil
		}
		if apierrors.IsInvalid(err) || apierrors.IsForbidden(err) {
			// 永久规格错误（如缩卷、配额拒绝）不再重试，直接回报失败。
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
	phase, msg := observePhase(ai.Spec, sts, pod, time.Now(), timeout)
	if err := r.setStatus(ctx, ai, phase, msg); err != nil {
		return reconcile.Result{}, err
	}
	if !settled(ai.Spec, phase) {
		return reconcile.Result{RequeueAfter: pendingRequeue}, nil
	}
	return reconcile.Result{}, nil
}

// 轻量临时实例路径（D-144）：跳过 StatefulSet / PVC / 单实例 Service，直接管理裸 Pod 与命名空间共享 NetworkPolicy。
func (r *Reconciler) reconcileEphemeral(ctx context.Context, ai *v1alpha1.AgentInstance, timeout time.Duration) (reconcile.Result, error) {
	res, err := RenderInstance(ai)
	if err != nil {
		return reconcile.Result{}, r.setStatus(ctx, ai, v1alpha1.PhaseFailed, err.Error())
	}
	podKey := client.ObjectKey{Namespace: ai.Namespace, Name: res.Pod.Name}
	wantHash := res.Pod.Annotations[AnnotationPodSpecHash]

	// 停机/撤回优先于引导 Secret 与共享 NetworkPolicy 写入，避免启动前置资源错误阻断停机。
	if !ai.Spec.Running {
		pod, err := r.getEphemeralPod(ctx, podKey, true)
		if err != nil {
			return reconcile.Result{}, err
		}
		if pod != nil {
			if !podOwnedBy(pod, ai) {
				return reconcile.Result{}, r.setStatus(ctx, ai, v1alpha1.PhaseFailed,
					fmt.Sprintf("ephemeral pod %s is owned by another resource", pod.Name))
			}
			if pod.DeletionTimestamp == nil {
				ok, err := r.verifyLiveEphemeralCR(ctx, ai)
				if err != nil {
					return reconcile.Result{}, err
				}
				if !ok {
					return reconcile.Result{}, nil
				}
				grace := int64(ai.Spec.StopGraceSeconds)
				if grace <= 0 {
					grace = DefaultStopGrace
				}
				opts := append([]client.DeleteOption{client.GracePeriodSeconds(grace)}, podDeletePreconditions(pod)...)
				if err := r.Client.Delete(ctx, pod, opts...); err != nil && !apierrors.IsNotFound(err) {
					if apierrors.IsConflict(err) {
						return reconcile.Result{RequeueAfter: pendingRequeue}, nil
					}
					if apierrors.IsForbidden(err) {
						return reconcile.Result{}, r.setStatus(ctx, ai, v1alpha1.PhaseFailed, err.Error())
					}
					return reconcile.Result{}, fmt.Errorf("delete ephemeral pod %s: %w", pod.Name, err)
				}
			}
		}
		phase, msg := observeEphemeralPhase(ai.Spec, wantHash, pod, time.Now(), timeout)
		if err := r.setStatus(ctx, ai, phase, msg); err != nil {
			return reconcile.Result{}, err
		}
		if !settled(ai.Spec, phase) {
			return reconcile.Result{RequeueAfter: pendingRequeue}, nil
		}
		return reconcile.Result{}, nil
	}

	gvk := v1alpha1.GroupVersion.WithKind("AgentInstance")
	owner := metav1.OwnerReference{
		APIVersion: gvk.GroupVersion().String(), Kind: gvk.Kind, Name: ai.Name, UID: ai.UID,
		Controller: ptr(true), BlockOwnerDeletion: ptr(true),
	}
	if err := r.bootstrapSecret(ctx, ai, res.BootstrapSecret, owner); err != nil {
		if errors.Is(err, ErrAttemptSuperseded) {
			return reconcile.Result{}, nil
		}
		if apierrors.IsInvalid(err) || apierrors.IsForbidden(err) {
			return reconcile.Result{}, r.setStatus(ctx, ai, v1alpha1.PhaseFailed, err.Error())
		}
		return reconcile.Result{}, err
	}
	// 命名空间级共享 NetworkPolicy 不绑定单个实例的 OwnerReference，避免删一个临时实例误删同命名空间其他临时实例的隔离策略。
	if err := Apply(ctx, r.Client, res.NetworkPolicy); err != nil {
		if apierrors.IsInvalid(err) || apierrors.IsForbidden(err) {
			return reconcile.Result{}, r.setStatus(ctx, ai, v1alpha1.PhaseFailed, fmt.Errorf("apply ephemeral network policy %s: %w", res.NetworkPolicy.Name, err).Error())
		}
		return reconcile.Result{}, fmt.Errorf("apply ephemeral network policy %s: %w", res.NetworkPolicy.Name, err)
	}

	pod, err := r.getEphemeralPod(ctx, podKey, false)
	if err != nil {
		return reconcile.Result{}, err
	}
	if pod == nil {
		ok, err := r.verifyLiveEphemeralCR(ctx, ai)
		if err != nil {
			return reconcile.Result{}, err
		}
		if !ok {
			return reconcile.Result{}, nil
		}
		res.Pod.SetOwnerReferences([]metav1.OwnerReference{owner})
		if err := r.Client.Create(ctx, res.Pod, client.FieldOwner(FieldOwner)); err != nil {
			switch {
			case apierrors.IsAlreadyExists(err):
				existing := &corev1.Pod{}
				if gerr := r.reader().Get(ctx, podKey, existing); gerr != nil {
					if !apierrors.IsNotFound(gerr) {
						return reconcile.Result{}, gerr
					}
				} else {
					pod = existing
				}
			case apierrors.IsForbidden(err):
				msg := fmt.Sprintf("the cluster does not allow creating ephemeral instance pods (upgrade the operator chart or re-apply the RBAC manifest): %v", err)
				return reconcile.Result{}, r.setStatus(ctx, ai, v1alpha1.PhaseFailed, msg)
			case apierrors.IsInvalid(err):
				return reconcile.Result{}, r.setStatus(ctx, ai, v1alpha1.PhaseFailed, err.Error())
			default:
				return reconcile.Result{}, fmt.Errorf("create ephemeral pod %s: %w", res.Pod.Name, err)
			}
		} else {
			pod = res.Pod
		}
	}
	if pod != nil {
		if !podOwnedBy(pod, ai) {
			if pod.DeletionTimestamp != nil {
				if err := r.setStatus(ctx, ai, v1alpha1.PhasePending, "waiting for previous pod to terminate"); err != nil {
					return reconcile.Result{}, err
				}
				return reconcile.Result{RequeueAfter: pendingRequeue}, nil
			}
			return reconcile.Result{}, r.setStatus(ctx, ai, v1alpha1.PhaseFailed,
				fmt.Sprintf("ephemeral pod %s is owned by another resource", pod.Name))
		}
		specMismatch := pod.Annotations[AnnotationPodSpecHash] != wantHash
		attemptMismatch := ai.Spec.AttemptID != "" && pod.Annotations[AnnotationPodAttempt] != ai.Spec.AttemptID
		if pod.DeletionTimestamp == nil && (specMismatch || attemptMismatch) {
			ok, err := r.verifyLiveEphemeralCR(ctx, ai)
			if err != nil {
				return reconcile.Result{}, err
			}
			if !ok {
				return reconcile.Result{}, nil
			}
			opts := podDeletePreconditions(pod)
			if err := r.Client.Delete(ctx, pod, opts...); err != nil && !apierrors.IsNotFound(err) {
				if apierrors.IsConflict(err) {
					return reconcile.Result{RequeueAfter: pendingRequeue}, nil
				}
				return reconcile.Result{}, fmt.Errorf("recreate ephemeral pod %s: %w", pod.Name, err)
			}
		}
	}
	phase, msg := observeEphemeralPhase(ai.Spec, wantHash, pod, time.Now(), timeout)
	if err := r.setStatus(ctx, ai, phase, msg); err != nil {
		return reconcile.Result{}, err
	}
	if !settled(ai.Spec, phase) {
		return reconcile.Result{RequeueAfter: pendingRequeue}, nil
	}
	return reconcile.Result{}, nil
}

func (r *Reconciler) getEphemeralPod(ctx context.Context, podKey client.ObjectKey, fallbackDirect bool) (*corev1.Pod, error) {
	pod := &corev1.Pod{}
	if err := r.Client.Get(ctx, podKey, pod); err != nil {
		if !apierrors.IsNotFound(err) {
			return nil, err
		}
		pod = nil
	}
	if fallbackDirect && pod == nil && r.Reader != nil {
		livePod := &corev1.Pod{}
		if err := r.Reader.Get(ctx, podKey, livePod); err == nil {
			pod = livePod
		} else if !apierrors.IsNotFound(err) {
			return nil, err
		}
	}
	return pod, nil
}

func (r *Reconciler) verifyLiveEphemeralCR(ctx context.Context, ai *v1alpha1.AgentInstance) (bool, error) {
	live := &v1alpha1.AgentInstance{}
	if err := r.reader().Get(ctx, client.ObjectKeyFromObject(ai), live); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("get live agent instance %s: %w", ai.Name, err)
	}
	if !live.DeletionTimestamp.IsZero() || !live.Spec.Ephemeral ||
		(ai.UID != "" && live.UID != ai.UID) ||
		live.Spec.Running != ai.Spec.Running ||
		live.Spec.AttemptID != ai.Spec.AttemptID {
		return false, nil
	}
	return true, nil
}

func podOwnedBy(pod *corev1.Pod, ai *v1alpha1.AgentInstance) bool {
	if pod == nil || ai == nil {
		return false
	}
	if ai.UID != "" {
		return metav1.IsControlledBy(pod, ai)
	}
	for _, ref := range pod.OwnerReferences {
		if ref.Controller != nil && *ref.Controller && ref.Kind == "AgentInstance" && ref.Name == ai.Name {
			return true
		}
	}
	return false
}

func podDeletePreconditions(pod *corev1.Pod) []client.DeleteOption {
	if pod == nil || (pod.UID == "" && pod.ResourceVersion == "") {
		return nil
	}
	precond := client.Preconditions{}
	if pod.UID != "" {
		uid := pod.UID
		precond.UID = &uid
	}
	if pod.ResourceVersion != "" {
		rv := pod.ResourceVersion
		precond.ResourceVersion = &rv
	}
	return []client.DeleteOption{precond}
}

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

// 仅以 MergePatch 补 ownerReferences（不涉及 Data 且无需 Secret 读权限）。
// N-1 兼容：若 CR 仍带 spec.bootstrapEnv，先迁入 Secret 再从 CR 清除。
func (r *Reconciler) bootstrapSecret(ctx context.Context, ai *v1alpha1.AgentInstance, name string, owner metav1.OwnerReference) error {
	if len(ai.Spec.BootstrapEnv) > 0 {
		expectedUID := ai.UID
		expectedAttempt := ai.Spec.AttemptID
		expectedEnv := maps.Clone(ai.Spec.BootstrapEnv)
		guard := func(ctx context.Context, _ *corev1.Secret) error {
			live := &v1alpha1.AgentInstance{}
			if err := r.reader().Get(ctx, client.ObjectKeyFromObject(ai), live); err != nil {
				if apierrors.IsNotFound(err) {
					return ErrAttemptSuperseded
				}
				return fmt.Errorf("get live agent instance %s: %w", ai.Name, err)
			}
			if live.UID != expectedUID || live.Spec.AttemptID != expectedAttempt ||
				len(live.Spec.BootstrapEnv) == 0 || !maps.Equal(live.Spec.BootstrapEnv, expectedEnv) {
				return ErrAttemptSuperseded
			}
			*ai = *live
			return nil
		}
		if err := applyBootstrapSecretForAttemptWithOwner(
			ctx, r.Client, r.reader(), ai.Spec.TenantID, ai.Spec.ProjectID, ai.Spec.InstanceID, expectedAttempt, expectedEnv, &owner, guard,
		); err != nil {
			if errors.Is(err, ErrAttemptSuperseded) {
				return err
			}
			return fmt.Errorf("apply bootstrap secret %s: %w", name, err)
		}
		// 清理旧 spec.bootstrapEnv 时须带 ai.ResourceVersion 乐观锁，防滞后调和覆盖新尝试。
		clearEnv := func(secretRef string) error {
			base := ai.DeepCopy()
			updated := ai.DeepCopy()
			updated.Spec.BootstrapEnv = nil
			updated.Spec.BootstrapSecretName = secretRef
			p := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
			if err := r.Client.Patch(ctx, updated, p, client.FieldOwner(FieldOwner)); err != nil {
				return err
			}
			*ai = *updated
			return nil
		}
		err := clearEnv(name)
		if err != nil && unknownSpecField(err, "bootstrapSecretName") {
			err = clearEnv("")
		}
		if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
			return ErrAttemptSuperseded
		}
		if err != nil {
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
			return nil
		}
		return fmt.Errorf("update status of %s: %w", ai.Name, err)
	}
	return nil
}

func Apply(ctx context.Context, c client.Client, obj client.Object) error {
	return ApplyAs(ctx, c, obj, FieldOwner)
}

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
