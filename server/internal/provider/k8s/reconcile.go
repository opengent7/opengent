package k8s

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

const FieldOwner = "opengent"

const BootstrapFieldOwner = "opengent-bootstrap"

const pendingRequeue = 5 * time.Second

const DefaultMaxConcurrentReconciles = 16

const defaultSecretOwnerCacheTTL = 30 * time.Second

type attachedSecretEntry struct {
	attemptID  string
	verifiedAt time.Time
}

type Reconciler struct {
	Client                  client.Client
	Reader                  client.Reader
	ScheduleTimeout         time.Duration
	MaxConcurrentReconciles int

	secretOwnerTTL time.Duration
	nowFunc        func() time.Time

	secretMu        sync.Mutex
	attachedSecrets map[types.UID]attachedSecretEntry
}

func (r *Reconciler) now() time.Time {
	if r.nowFunc != nil {
		return r.nowFunc()
	}
	return time.Now()
}

func (r *Reconciler) secretOwnerCacheTTL() time.Duration {
	if r.secretOwnerTTL > 0 {
		return r.secretOwnerTTL
	}
	return defaultSecretOwnerCacheTTL
}

func (r *Reconciler) isSecretOwnerAttached(ai *v1alpha1.AgentInstance) bool {
	if ai == nil || ai.UID == "" || ai.Spec.AttemptID == "" {
		return false
	}
	ttl := r.secretOwnerCacheTTL()
	now := r.now()
	r.secretMu.Lock()
	entry, ok := r.attachedSecrets[ai.UID]
	r.secretMu.Unlock()
	return ok && entry.attemptID == ai.Spec.AttemptID && now.Sub(entry.verifiedAt) < ttl
}

func (r *Reconciler) markSecretOwnerAttached(ai *v1alpha1.AgentInstance) {
	if ai == nil || ai.UID == "" || ai.Spec.AttemptID == "" {
		return
	}
	now := r.now()
	r.secretMu.Lock()
	if r.attachedSecrets == nil {
		r.attachedSecrets = make(map[types.UID]attachedSecretEntry)
	}
	if len(r.attachedSecrets) >= maxCachedInstanceKeys {
		clear(r.attachedSecrets)
	}
	r.attachedSecrets[ai.UID] = attachedSecretEntry{
		attemptID:  ai.Spec.AttemptID,
		verifiedAt: now,
	}
	r.secretMu.Unlock()
}

func (r *Reconciler) forgetSecretOwnerAttached(uid types.UID) {
	if uid == "" {
		return
	}
	r.secretMu.Lock()
	delete(r.attachedSecrets, uid)
	r.secretMu.Unlock()
}

func (r *Reconciler) maxConcurrentReconciles() int {
	if r.MaxConcurrentReconciles > 0 {
		return r.MaxConcurrentReconciles
	}
	return DefaultMaxConcurrentReconciles
}

func (r *Reconciler) reader() client.Reader {
	if r.Reader != nil {
		return r.Reader
	}
	return r.Client
}

type reconcilePodSnapshot struct {
	managed        bool
	instanceID     string
	phase          corev1.PodPhase
	deleting       bool
	ready          bool
	unschedulable  bool
	unschedMsg     string
	waitFail       string
	revHash        string
	specHash       string
	attemptID      string
	statusReason   string
	statusMsg      string
	controllerUID  types.UID
	controllerKind string
	controllerName string
}

func snapshotReconcilePod(o client.Object) (reconcilePodSnapshot, bool) {
	pod, ok := o.(*corev1.Pod)
	if !ok || pod == nil {
		return reconcilePodSnapshot{}, false
	}
	snap := reconcilePodSnapshot{
		managed:      pod.Labels[LabelManagedBy] == ManagedBy,
		instanceID:   pod.Labels[LabelInstance],
		phase:        pod.Status.Phase,
		deleting:     pod.DeletionTimestamp != nil,
		revHash:      pod.Labels[appsv1.ControllerRevisionHashLabelKey],
		specHash:     pod.Annotations[AnnotationPodSpecHash],
		attemptID:    pod.Annotations[AnnotationPodAttempt],
		statusReason: pod.Status.Reason,
		statusMsg:    pod.Status.Message,
	}
	if owner := metav1.GetControllerOf(pod); owner != nil {
		snap.controllerUID = owner.UID
		snap.controllerKind = owner.Kind
		snap.controllerName = owner.Name
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			snap.ready = true
		}
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable {
			snap.unschedulable = true
			snap.unschedMsg = c.Message
		}
	}
	for _, cs := range pod.Status.InitContainerStatuses {
		if w := cs.State.Waiting; w != nil && podFailureReasons[w.Reason] {
			snap.waitFail = w.Reason + ":" + w.Message
			break
		}
	}
	if snap.waitFail == "" {
		for _, cs := range pod.Status.ContainerStatuses {
			if w := cs.State.Waiting; w != nil && podFailureReasons[w.Reason] {
				snap.waitFail = w.Reason + ":" + w.Message
				break
			}
		}
	}
	return snap, true
}

func reconcilePodPredicate() predicate.Predicate {
	tracked := func(o client.Object) bool {
		if o == nil {
			return false
		}
		return o.GetLabels()[LabelManagedBy] == ManagedBy && o.GetLabels()[LabelInstance] != ""
	}
	return predicate.Funcs{
		CreateFunc:  func(ev event.CreateEvent) bool { return tracked(ev.Object) },
		DeleteFunc:  func(ev event.DeleteEvent) bool { return tracked(ev.Object) },
		GenericFunc: func(ev event.GenericEvent) bool { return tracked(ev.Object) },
		UpdateFunc: func(ev event.UpdateEvent) bool {
			oldSnap, ok1 := snapshotReconcilePod(ev.ObjectOld)
			newSnap, ok2 := snapshotReconcilePod(ev.ObjectNew)
			if !ok1 || !ok2 {
				return false
			}
			oldTracked := oldSnap.managed && oldSnap.instanceID != ""
			newTracked := newSnap.managed && newSnap.instanceID != ""
			if !oldTracked && !newTracked {
				return false
			}
			return oldSnap != newSnap
		},
	}
}

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("agentinstance").
		WithOptions(controller.Options{MaxConcurrentReconciles: r.maxConcurrentReconciles()}).
		For(&v1alpha1.AgentInstance{}).
		Owns(&appsv1.StatefulSet{}).
		Owns(&corev1.PersistentVolumeClaim{}).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(podToInstance),
			builder.WithPredicates(reconcilePodPredicate())).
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
		r.forgetSecretOwnerAttached(ai.UID)
		return reconcile.Result{}, nil
	}
	if !ai.Spec.Running {
		r.forgetSecretOwnerAttached(ai.UID)
	}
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
	if !ai.Spec.Running {
		return r.stopDurable(ctx, ai)
	}
	sts, err := r.applyResources(ctx, ai)
	if err != nil {
		if errors.Is(err, ErrAttemptSuperseded) {
			return reconcile.Result{}, nil
		}
		if errors.Is(err, provider.ErrDataAuthorization) || errors.Is(err, provider.ErrDataProtectionUnsupported) || apierrors.IsInvalid(err) || apierrors.IsForbidden(err) {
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

func (r *Reconciler) reconcileEphemeral(ctx context.Context, ai *v1alpha1.AgentInstance, timeout time.Duration) (reconcile.Result, error) {
	res, err := RenderInstance(ai)
	if err != nil {
		return reconcile.Result{}, r.setStatus(ctx, ai, v1alpha1.PhaseFailed, err.Error())
	}
	podKey := client.ObjectKey{Namespace: ai.Namespace, Name: res.Pod.Name}
	wantHash := res.Pod.Annotations[AnnotationPodSpecHash]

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

	pod, err := r.getEphemeralPod(ctx, podKey, false)
	if err != nil {
		return reconcile.Result{}, err
	}
	needWorkloadCreate := pod == nil
	needWorkloadReplace := pod != nil && podOwnedBy(pod, ai) && pod.DeletionTimestamp == nil &&
		(pod.Annotations[AnnotationPodSpecHash] != wantHash || (ai.Spec.AttemptID != "" && pod.Annotations[AnnotationPodAttempt] != ai.Spec.AttemptID))
	needWorkloadChange := needWorkloadCreate || needWorkloadReplace

	owner := *metav1.NewControllerRef(ai, v1alpha1.GroupVersion.WithKind("AgentInstance"))
	settledRunning := ai.Status.Phase == v1alpha1.PhaseRunning && ai.Status.ObservedAttemptID == ai.Spec.AttemptID
	if len(ai.Spec.BootstrapEnv) > 0 || !settledRunning || needWorkloadChange {
		if err := r.bootstrapSecret(ctx, ai, res.BootstrapSecret, owner, needWorkloadChange); err != nil {
			if errors.Is(err, ErrAttemptSuperseded) {
				return reconcile.Result{}, nil
			}
			if apierrors.IsInvalid(err) || apierrors.IsForbidden(err) {
				return reconcile.Result{}, r.setStatus(ctx, ai, v1alpha1.PhaseFailed, err.Error())
			}
			return reconcile.Result{}, err
		}
	}
	npReady := false
	if needWorkloadChange {
		npReady = r.liveNetworkPolicyMatches(ctx, res.NetworkPolicy, nil)
	} else {
		npReady = r.cachedNetworkPolicyMatches(ctx, res.NetworkPolicy, nil)
	}
	if !npReady {
		if err := Apply(ctx, r.Client, res.NetworkPolicy); err != nil {
			if apierrors.IsInvalid(err) || apierrors.IsForbidden(err) {
				return reconcile.Result{}, r.setStatus(ctx, ai, v1alpha1.PhaseFailed, fmt.Errorf("apply ephemeral network policy %s: %w", res.NetworkPolicy.Name, err).Error())
			}
			return reconcile.Result{}, fmt.Errorf("apply ephemeral network policy %s: %w", res.NetworkPolicy.Name, err)
		}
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
				if strings.Contains(strings.ToLower(err.Error()), "exceeded quota") {
					if serr := r.setStatus(ctx, ai, v1alpha1.PhasePending, fmt.Sprintf("waiting for namespace quota: %v", err)); serr != nil {
						return reconcile.Result{}, serr
					}
					return reconcile.Result{RequeueAfter: pendingRequeue}, nil
				}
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

func ptrEqual[T comparable](a, b *T) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func hasExactControllerOwner(obj client.Object, want metav1.OwnerReference) bool {
	if obj == nil {
		return false
	}
	for _, ref := range obj.GetOwnerReferences() {
		if ref.Controller != nil && *ref.Controller {
			if ref.APIVersion != want.APIVersion || ref.Kind != want.Kind ||
				ref.Name != want.Name || ref.UID != want.UID {
				return false
			}
			return ptrEqual(ref.BlockOwnerDeletion, want.BlockOwnerDeletion)
		}
	}
	return false
}

func servicePortsEqual(got, want []corev1.ServicePort) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Name != w.Name || g.Port != w.Port || g.TargetPort != w.TargetPort ||
			g.Protocol != w.Protocol || g.NodePort != w.NodePort || !ptrEqual(g.AppProtocol, w.AppProtocol) {
			return false
		}
	}
	return true
}

func serviceMatches(got, want *corev1.Service, owner metav1.OwnerReference) bool {
	if got == nil || want == nil || got.DeletionTimestamp != nil {
		return false
	}
	if !hasMatchingLabels(got.Labels, want.Labels) || !hasExactControllerOwner(got, owner) {
		return false
	}
	if got.Spec.ClusterIP != want.Spec.ClusterIP {
		return false
	}
	if got.Spec.Type != "" && got.Spec.Type != corev1.ServiceTypeClusterIP {
		return false
	}
	if !maps.Equal(got.Spec.Selector, want.Spec.Selector) {
		return false
	}
	return servicePortsEqual(got.Spec.Ports, want.Spec.Ports)
}

func networkPolicyMatches(got, want *networkingv1.NetworkPolicy, owner *metav1.OwnerReference) bool {
	if got == nil || want == nil || got.DeletionTimestamp != nil {
		return false
	}
	if !hasMatchingLabels(got.Labels, want.Labels) {
		return false
	}
	if owner != nil {
		if !hasExactControllerOwner(got, *owner) {
			return false
		}
	} else if len(got.OwnerReferences) != 0 {
		return false
	}
	return apiequality.Semantic.DeepEqual(got.Spec, want.Spec)
}

func containerMatches(got, want *corev1.Container) bool {
	if got.Name != want.Name || got.Image != want.Image || got.ImagePullPolicy != want.ImagePullPolicy ||
		got.WorkingDir != want.WorkingDir || got.Stdin != want.Stdin || got.TTY != want.TTY {
		return false
	}
	if !slices.Equal(got.Command, want.Command) || !slices.Equal(got.Args, want.Args) {
		return false
	}
	if !apiequality.Semantic.DeepEqual(got.Ports, want.Ports) ||
		!apiequality.Semantic.DeepEqual(got.Env, want.Env) ||
		!apiequality.Semantic.DeepEqual(got.EnvFrom, want.EnvFrom) ||
		!apiequality.Semantic.DeepEqual(got.Resources, want.Resources) ||
		!apiequality.Semantic.DeepEqual(got.SecurityContext, want.SecurityContext) ||
		!apiequality.Semantic.DeepEqual(got.VolumeMounts, want.VolumeMounts) ||
		!apiequality.Semantic.DeepEqual(got.LivenessProbe, want.LivenessProbe) ||
		!apiequality.Semantic.DeepEqual(got.ReadinessProbe, want.ReadinessProbe) ||
		!apiequality.Semantic.DeepEqual(got.StartupProbe, want.StartupProbe) ||
		!apiequality.Semantic.DeepEqual(got.Lifecycle, want.Lifecycle) {
		return false
	}
	return true
}

func containersMatch(got, want []corev1.Container) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if !containerMatches(&got[i], &want[i]) {
			return false
		}
	}
	return true
}

func dnsPolicyMatches(got, want corev1.DNSPolicy) bool {
	if want == "" {
		return got == "" || got == corev1.DNSClusterFirst
	}
	return got == want
}

func podSpecMatches(got, want *corev1.PodSpec) bool {
	if !containersMatch(got.InitContainers, want.InitContainers) ||
		!containersMatch(got.Containers, want.Containers) {
		return false
	}
	if !ptrEqual(got.AutomountServiceAccountToken, want.AutomountServiceAccountToken) ||
		!ptrEqual(got.EnableServiceLinks, want.EnableServiceLinks) ||
		!ptrEqual(got.TerminationGracePeriodSeconds, want.TerminationGracePeriodSeconds) ||
		got.Hostname != want.Hostname ||
		got.HostNetwork != want.HostNetwork ||
		got.HostPID != want.HostPID ||
		got.HostIPC != want.HostIPC ||
		got.ServiceAccountName != want.ServiceAccountName ||
		!ptrEqual(got.RuntimeClassName, want.RuntimeClassName) ||
		!ptrEqual(got.HostUsers, want.HostUsers) ||
		!dnsPolicyMatches(got.DNSPolicy, want.DNSPolicy) {
		return false
	}
	if !maps.Equal(got.NodeSelector, want.NodeSelector) {
		return false
	}
	return apiequality.Semantic.DeepEqual(got.SecurityContext, want.SecurityContext) &&
		apiequality.Semantic.DeepEqual(got.Volumes, want.Volumes) &&
		apiequality.Semantic.DeepEqual(got.ImagePullSecrets, want.ImagePullSecrets) &&
		apiequality.Semantic.DeepEqual(got.DNSConfig, want.DNSConfig)
}

func statefulSetMatches(got, want *appsv1.StatefulSet, owner metav1.OwnerReference) bool {
	if got == nil || want == nil || got.DeletionTimestamp != nil {
		return false
	}
	if !hasMatchingLabels(got.Labels, want.Labels) || !hasExactControllerOwner(got, owner) {
		return false
	}
	if !ptrEqual(got.Spec.Replicas, want.Spec.Replicas) ||
		got.Spec.ServiceName != want.Spec.ServiceName ||
		got.Spec.PodManagementPolicy != want.Spec.PodManagementPolicy ||
		len(got.Spec.VolumeClaimTemplates) != len(want.Spec.VolumeClaimTemplates) {
		return false
	}
	if !apiequality.Semantic.DeepEqual(got.Spec.Selector, want.Spec.Selector) {
		return false
	}
	if !maps.Equal(got.Spec.Template.Labels, want.Spec.Template.Labels) ||
		!maps.Equal(got.Spec.Template.Annotations, want.Spec.Template.Annotations) {
		return false
	}
	return podSpecMatches(&got.Spec.Template.Spec, &want.Spec.Template.Spec)
}

func cachedHomeReady(ctx context.Context, reader client.Reader, ai *v1alpha1.AgentInstance, want *corev1.PersistentVolumeClaim) bool {
	if !isCanonicalObjectKey(ai) || ai.UID == "" {
		return false
	}
	s, st := ai.Spec, ai.Status
	if len(s.BootstrapEnv) > 0 || st.HomePVCUID == "" || !st.DataCreationConsumed {
		return false
	}
	if s.AllowCreateData == nil && (ai.Annotations[protectedData] != "" || s.DataOwnerOpID != "" || s.DataGeneration != 0) {
		return false
	}
	if st.DataOwnerOpID != s.DataOwnerOpID || st.DataGeneration != s.DataGeneration {
		return false
	}
	if s.AllowCreateData != nil && s.Running {
		if err := validateDataRequest(EnsureSpec{
			AttemptID:       s.AttemptID,
			AllowCreateData: s.AllowCreateData,
			DataGeneration:  s.DataGeneration,
			DataOwnerOpID:   s.DataOwnerOpID,
		}); err != nil {
			return false
		}
	}
	pvc, err := readHome(ctx, reader, ai)
	if err != nil {
		return false
	}
	if s.AllowCreateData != nil {
		if _, marked := pvc.Annotations[dataGeneration]; !marked {
			return false
		}
	}
	if s.Running && want != nil && want.Spec.Resources.Requests.Storage().Cmp(*pvc.Spec.Resources.Requests.Storage()) > 0 {
		return false
	}
	return true
}

func (r *Reconciler) cachedServiceMatches(ctx context.Context, want *corev1.Service, owner metav1.OwnerReference) bool {
	got := &corev1.Service{}
	if err := r.Client.Get(ctx, client.ObjectKeyFromObject(want), got); err != nil {
		return false
	}
	return serviceMatches(got, want, owner)
}

func (r *Reconciler) networkPolicyMatchesFrom(ctx context.Context, reader client.Reader, want *networkingv1.NetworkPolicy, owner *metav1.OwnerReference) bool {
	got := &networkingv1.NetworkPolicy{}
	if err := reader.Get(ctx, client.ObjectKeyFromObject(want), got); err != nil {
		return false
	}
	return networkPolicyMatches(got, want, owner)
}

func (r *Reconciler) cachedNetworkPolicyMatches(ctx context.Context, want *networkingv1.NetworkPolicy, owner *metav1.OwnerReference) bool {
	return r.networkPolicyMatchesFrom(ctx, r.Client, want, owner)
}

func (r *Reconciler) liveNetworkPolicyMatches(ctx context.Context, want *networkingv1.NetworkPolicy, owner *metav1.OwnerReference) bool {
	if r.Reader == nil {
		return false
	}
	return r.networkPolicyMatchesFrom(ctx, r.Reader, want, owner)
}

func (r *Reconciler) cachedStatefulSetMatches(ctx context.Context, want *appsv1.StatefulSet, owner metav1.OwnerReference) (*appsv1.StatefulSet, bool) {
	got := &appsv1.StatefulSet{}
	if err := r.Client.Get(ctx, client.ObjectKeyFromObject(want), got); err != nil {
		return nil, false
	}
	if !statefulSetMatches(got, want, owner) {
		return nil, false
	}
	return got, true
}

func (r *Reconciler) applyResources(ctx context.Context, ai *v1alpha1.AgentInstance) (*appsv1.StatefulSet, error) {
	res, err := RenderInstance(ai)
	if err != nil {
		return nil, err
	}
	owner := *metav1.NewControllerRef(ai, v1alpha1.GroupVersion.WithKind("AgentInstance"))
	res.PVC.OwnerReferences = []metav1.OwnerReference{owner}

	svcMatched := r.cachedServiceMatches(ctx, res.Service, owner)
	npMatched := r.cachedNetworkPolicyMatches(ctx, res.NetworkPolicy, &owner)
	cachedSTS, stsMatched := r.cachedStatefulSetMatches(ctx, res.StatefulSet, owner)

	if svcMatched && npMatched && stsMatched && cachedHomeReady(ctx, r.Client, ai, res.PVC) {
		settledRunning := ai.Status.Phase == v1alpha1.PhaseRunning && ai.Status.ObservedAttemptID == ai.Spec.AttemptID
		if !settledRunning {
			if err := r.bootstrapSecret(ctx, ai, res.BootstrapSecret, owner, false); err != nil {
				return nil, err
			}
		}
		return cachedSTS, nil
	}

	if err := r.ensureHome(ctx, ai, res.PVC); err != nil {
		return nil, err
	}
	hadBootstrapEnv := len(ai.Spec.BootstrapEnv) > 0
	settledRunning := ai.Status.Phase == v1alpha1.PhaseRunning && ai.Status.ObservedAttemptID == ai.Spec.AttemptID
	needWorkloadApply := !stsMatched
	if hadBootstrapEnv || !settledRunning || needWorkloadApply {
		if err := r.bootstrapSecret(ctx, ai, res.BootstrapSecret, owner, needWorkloadApply); err != nil {
			return nil, err
		}
	}
	if !svcMatched {
		res.Service.SetOwnerReferences([]metav1.OwnerReference{owner})
		if err := Apply(ctx, r.Client, res.Service); err != nil {
			return nil, fmt.Errorf("apply %T %s: %w", res.Service, res.Service.GetName(), err)
		}
	}
	if needWorkloadApply && npMatched {
		npMatched = r.liveNetworkPolicyMatches(ctx, res.NetworkPolicy, &owner)
	}
	if !npMatched {
		res.NetworkPolicy.SetOwnerReferences([]metav1.OwnerReference{owner})
		if err := Apply(ctx, r.Client, res.NetworkPolicy); err != nil {
			return nil, fmt.Errorf("apply %T %s: %w", res.NetworkPolicy, res.NetworkPolicy.GetName(), err)
		}
	}
	if needWorkloadApply {
		if err := r.checkCurrent(ctx, ai); err != nil {
			return nil, err
		}
		if _, err := readHome(ctx, r.reader(), ai); err != nil {
			return nil, err
		}
		res.StatefulSet.SetOwnerReferences([]metav1.OwnerReference{owner})
		if err := Apply(ctx, r.Client, res.StatefulSet); err != nil {
			return nil, fmt.Errorf("apply %T %s: %w", res.StatefulSet, res.StatefulSet.GetName(), err)
		}
		return res.StatefulSet, nil
	}
	return cachedSTS, nil
}

func (r *Reconciler) bootstrapSecret(ctx context.Context, ai *v1alpha1.AgentInstance, name string, owner metav1.OwnerReference, forceRevalidate bool) error {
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
		if err := applyBootstrapSecretForAttemptWithOwnerAndFence(
			ctx, r.Client, r.reader(), ai.Spec.TenantID, ai.Spec.ProjectID, ai.Spec.InstanceID, expectedAttempt, 0, expectedEnv, &owner, guard, nil,
		); err != nil {
			if errors.Is(err, ErrAttemptSuperseded) {
				return err
			}
			return fmt.Errorf("apply bootstrap secret %s: %w", name, err)
		}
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
	if !forceRevalidate && r.isSecretOwnerAttached(ai) {
		return nil
	}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ai.Namespace, Name: name}}
	if err := r.Client.Patch(ctx, sec, client.RawPatch(types.MergePatchType, []byte("{}"))); err != nil {
		r.forgetSecretOwnerAttached(ai.UID)
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("probe bootstrap secret %s: %w", name, err)
	}
	if !matchesBootstrapSecret(sec, ai.Namespace, ai.Spec.InstanceID) || sec.ResourceVersion == "" || sec.DeletionTimestamp != nil {
		r.forgetSecretOwnerAttached(ai.UID)
		return fmt.Errorf("cannot verify ownership of bootstrap secret %s", name)
	}
	if len(sec.OwnerReferences) > 0 {
		if len(sec.OwnerReferences) == 1 && hasInstanceController(sec, ai) {
			r.markSecretOwnerAttached(ai)
			return nil
		}
		r.forgetSecretOwnerAttached(ai.UID)
		return fmt.Errorf("bootstrap secret %s has a different owner", name)
	}
	live := &v1alpha1.AgentInstance{}
	if err := r.reader().Get(ctx, client.ObjectKeyFromObject(ai), live); err != nil {
		r.forgetSecretOwnerAttached(ai.UID)
		return err
	}
	if live.UID != owner.UID || live.Spec.AttemptID != ai.Spec.AttemptID || live.DeletionTimestamp != nil {
		r.forgetSecretOwnerAttached(ai.UID)
		return ErrAttemptSuperseded
	}
	base := sec.DeepCopy()
	sec.OwnerReferences = []metav1.OwnerReference{owner}
	if err := r.Client.Patch(ctx, sec, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}), client.FieldOwner(BootstrapFieldOwner)); err != nil {
		r.forgetSecretOwnerAttached(ai.UID)
		return err
	}
	r.markSecretOwnerAttached(ai)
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
