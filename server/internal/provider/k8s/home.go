package k8s

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

const (
	initialDataAttempt       = "opengent.io/initial-data-attempt"
	protectedData            = "opengent.io/protected-data"
	legacyData               = "opengent.io/legacy-home"
	dataOwner                = "opengent.io/data-owner-op-id"
	dataGeneration           = "opengent.io/data-generation"
	AnnotationLegacyHome     = legacyData
	AnnotationDataOwner      = dataOwner
	AnnotationDataGeneration = dataGeneration
)

var (
	errUpgradeDataCRD = fmt.Errorf("%w: upgrade the AgentInstance CRD and reconciler before retrying", provider.ErrDataProtectionUnsupported)
	errHomeMissing    = fmt.Errorf("%w: home PVC missing or creation outcome unknown; verify and restore the original volume", provider.ErrDataAuthorization)
	errHomeMismatch   = fmt.Errorf("%w: check home PVC ownership, generation and UID before retrying", provider.ErrDataAuthorization)
)

func unknownDataField(err error) bool {
	return unknownSpecField(err, "allowCreateData") || unknownSpecField(err, "dataGeneration") || unknownSpecField(err, "dataOwnerOpID")
}

func sameDataSpec(a, b v1alpha1.AgentInstanceSpec) bool {
	return a.AllowCreateData != nil && b.AllowCreateData != nil && *a.AllowCreateData == *b.AllowCreateData &&
		a.DataGeneration == b.DataGeneration && a.DataOwnerOpID == b.DataOwnerOpID
}

func validateDataRequest(s EnsureSpec) error {
	if s.AllowCreateData == nil {
		if s.DataGeneration != 0 || s.DataOwnerOpID != "" {
			return provider.ErrDataAuthorization
		}
		return nil
	}
	base, _, ok := parseAttemptSeq(s.AttemptID)
	if s.Ephemeral || !ok || strings.HasSuffix(s.AttemptID, WithdrawSuffix) || s.DataGeneration < 0 ||
		(s.DataOwnerOpID != "" && !ids.Valid(ids.Operation, s.DataOwnerOpID)) ||
		(*s.AllowCreateData && (s.DataOwnerOpID == "" || base != s.DataOwnerOpID)) {
		return provider.ErrDataAuthorization
	}
	return nil
}

func sameInitialOperation(initial, attempt string) bool {
	if initial == attempt {
		return true
	}
	first, _, firstOK := parseAttemptSeq(initial)
	current, _, currentOK := parseAttemptSeq(attempt)
	return firstOK && currentOK && first == current && !IsOlderSameOperation(attempt, initial)
}

func validateDataTransition(ai *v1alpha1.AgentInstance, s EnsureSpec) error {
	if ai.DeletionTimestamp != nil || ai.Spec.InstanceID != s.InstanceID || ai.Spec.TenantID != s.TenantID || ai.Spec.ProjectID != s.ProjectID {
		return ErrAttemptSuperseded
	}
	if ai.Spec.AllowCreateData == nil {
		if ai.Annotations[protectedData] != "" || ai.Spec.DataOwnerOpID != "" || ai.Spec.DataGeneration != 0 ||
			ai.Status.DataOwnerOpID != "" || ai.Status.DataGeneration != 0 {
			return provider.ErrDataAuthorization
		}
		if s.AllowCreateData == nil {
			return nil
		}
		base, _, ok := parseAttemptSeq(s.AttemptID)
		if !ok || s.DataOwnerOpID != "" && base != s.DataOwnerOpID || *s.AllowCreateData && s.DataGeneration == 0 {
			return provider.ErrDataAuthorization
		}
		return nil
	}
	if s.AllowCreateData == nil {
		return provider.ErrDataAuthorization
	}
	if ai.Spec.DataGeneration != s.DataGeneration {
		if !*s.AllowCreateData || s.DataGeneration <= ai.Spec.DataGeneration {
			return provider.ErrDataAuthorization
		}
		return nil
	}
	if ai.Spec.DataOwnerOpID != s.DataOwnerOpID || *s.AllowCreateData && (!*ai.Spec.AllowCreateData || !ai.Spec.Running) {
		return provider.ErrDataAuthorization
	}
	if ai.Status.HomePVCUID == "" && !*s.AllowCreateData && ai.Spec.AttemptID != s.AttemptID && ai.Annotations[legacyData] != "true" && !ai.Status.DataCreationConsumed {
		return errHomeMissing
	}
	return nil
}

func (r *Reconciler) writeHomeStatus(ctx context.Context, ai *v1alpha1.AgentInstance, consumed bool, uid string) error {
	next := ai.DeepCopy()
	next.Status.DataCreationConsumed = consumed
	next.Status.HomePVCUID = uid
	next.Status.DataGeneration = ai.Spec.DataGeneration
	next.Status.DataOwnerOpID = ai.Spec.DataOwnerOpID
	if err := r.Client.Status().Update(ctx, next); err != nil {
		return err
	}
	if next.Status.DataCreationConsumed != consumed || next.Status.HomePVCUID != uid || next.Status.DataGeneration != ai.Spec.DataGeneration || next.Status.DataOwnerOpID != ai.Spec.DataOwnerOpID {
		return errUpgradeDataCRD
	}
	*ai = *next
	return nil
}

func (r *Reconciler) checkCurrent(ctx context.Context, ai *v1alpha1.AgentInstance) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	live := &v1alpha1.AgentInstance{}
	if err := r.reader().Get(ctx, client.ObjectKeyFromObject(ai), live); err != nil {
		if apierrors.IsNotFound(err) {
			return ErrAttemptSuperseded
		}
		return err
	}
	if live.UID != ai.UID || live.ResourceVersion != ai.ResourceVersion || live.DeletionTimestamp != nil {
		return ErrAttemptSuperseded
	}
	return nil
}

func homeAnnotations(ai *v1alpha1.AgentInstance) map[string]string {
	return map[string]string{dataGeneration: strconv.FormatInt(int64(ai.Spec.DataGeneration), 10), dataOwner: ai.Spec.DataOwnerOpID}
}

func hasInstanceController(obj client.Object, ai *v1alpha1.AgentInstance) bool {
	owner := metav1.GetControllerOf(obj)
	return owner != nil && ai.UID != "" && owner.UID == ai.UID && owner.Kind == "AgentInstance" &&
		owner.Name == ai.Name && owner.APIVersion == v1alpha1.GroupVersion.String()
}

func ownedByInstance(obj client.Object, ai *v1alpha1.AgentInstance) bool {
	if !hasInstanceController(obj, ai) {
		return false
	}
	for key, value := range instanceLabels(ai.Spec) {
		if obj.GetLabels()[key] != value {
			return false
		}
	}
	return true
}

func readHome(ctx context.Context, reader client.Reader, ai *v1alpha1.AgentInstance) (*corev1.PersistentVolumeClaim, error) {
	pvc, err := readOwnedHome(ctx, reader, ai)
	if err != nil {
		return nil, err
	}
	if pvc.DeletionTimestamp != nil || pvc.Status.Phase == corev1.ClaimLost {
		return nil, errHomeMismatch
	}
	return pvc, nil
}

func readOwnedHome(ctx context.Context, reader client.Reader, ai *v1alpha1.AgentInstance) (*corev1.PersistentVolumeClaim, error) {
	pvc := &corev1.PersistentVolumeClaim{}
	key := client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-home"}
	if err := reader.Get(ctx, key, pvc); err != nil {
		return nil, err
	}
	if pvc.UID == "" || !ownedByInstance(pvc, ai) ||
		ai.Status.HomePVCUID != "" && ai.Status.HomePVCUID != string(pvc.UID) {
		return nil, errHomeMismatch
	}
	_, hasGeneration := pvc.Annotations[dataGeneration]
	_, hasOwner := pvc.Annotations[dataOwner]
	if hasGeneration || hasOwner {
		if !hasGeneration || !hasOwner || pvc.Annotations[dataGeneration] != strconv.FormatInt(int64(ai.Spec.DataGeneration), 10) || pvc.Annotations[dataOwner] != ai.Spec.DataOwnerOpID {
			return nil, errHomeMismatch
		}
	} else if ai.Spec.AllowCreateData != nil && (ai.Annotations[legacyData] != "true" || *ai.Spec.AllowCreateData || ai.Status.DataOwnerOpID != "") {
		return nil, errHomeMismatch
	}
	return pvc, nil
}

func (r *Reconciler) ensureHome(ctx context.Context, ai *v1alpha1.AgentInstance, want *corev1.PersistentVolumeClaim) error {
	if !isCanonicalObjectKey(ai) || ai.UID == "" {
		return errHomeMismatch
	}
	s, st := ai.Spec, ai.Status
	if s.AllowCreateData == nil && (ai.Annotations[protectedData] != "" || s.DataOwnerOpID != "" || s.DataGeneration != 0) {
		return errUpgradeDataCRD
	}
	statusMismatch := st.DataOwnerOpID != s.DataOwnerOpID || st.DataGeneration != s.DataGeneration
	initialLatch := s.AllowCreateData != nil && *s.AllowCreateData && st.DataOwnerOpID == "" &&
		st.HomePVCUID == "" && !st.DataCreationConsumed && st.DataGeneration == s.DataGeneration
	newGeneration := s.AllowCreateData != nil && *s.AllowCreateData && s.DataGeneration > st.DataGeneration
	legacyClaim := s.AllowCreateData != nil && !*s.AllowCreateData && ai.Annotations[legacyData] == "true" &&
		st.DataOwnerOpID == "" && st.DataGeneration == 0
	if statusMismatch && !initialLatch && !newGeneration && !legacyClaim {
		return errHomeMismatch
	}
	if s.AllowCreateData != nil && s.Running {
		if err := validateDataRequest(EnsureSpec{AttemptID: s.AttemptID, AllowCreateData: s.AllowCreateData, DataGeneration: s.DataGeneration, DataOwnerOpID: s.DataOwnerOpID}); err != nil {
			return err
		}
	}
	pvc, err := readHome(ctx, r.reader(), ai)
	if apierrors.IsNotFound(err) {
		if !s.Running || !newGeneration && (st.DataCreationConsumed || st.HomePVCUID != "" ||
			st.Phase == v1alpha1.PhaseStopped || st.Phase == v1alpha1.PhaseRunning) {
			return errHomeMissing
		}
		if s.AllowCreateData == nil {
			if initial, ok := ai.Annotations[initialDataAttempt]; !ok || !sameInitialOperation(initial, s.AttemptID) {
				return errHomeMissing
			}
		} else if !*s.AllowCreateData || ai.Annotations[legacyData] != "" {
			return errHomeMissing
		}
		return r.createHome(ctx, ai, want)
	}
	if err != nil {
		return err
	}
	if statusMismatch && !legacyClaim {
		return errHomeMismatch
	}
	if s.AllowCreateData != nil && st.HomePVCUID == "" && !st.DataCreationConsumed && ai.Annotations[legacyData] != "true" {
		return errHomeMismatch
	}
	_, marked := pvc.Annotations[dataGeneration]
	upgrade := s.AllowCreateData != nil && !marked
	grow := s.Running && want != nil && want.Spec.Resources.Requests.Storage().Cmp(*pvc.Spec.Resources.Requests.Storage()) > 0
	needStatusWrite := st.HomePVCUID == "" || !st.DataCreationConsumed || statusMismatch
	if upgrade || grow || needStatusWrite {
		if err := r.checkCurrent(ctx, ai); err != nil {
			return err
		}
	}
	if upgrade || grow {
		base := pvc.DeepCopy()
		if upgrade {
			if pvc.Annotations == nil {
				pvc.Annotations = map[string]string{}
			}
			maps.Copy(pvc.Annotations, homeAnnotations(ai))
		}
		if grow {
			pvc.Spec.Resources.Requests = want.Spec.Resources.Requests
		}
		if err := r.Client.Patch(ctx, pvc, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
	}
	if needStatusWrite {
		return r.writeHomeStatus(ctx, ai, true, string(pvc.UID))
	}
	return nil
}

func (r *Reconciler) createHome(ctx context.Context, ai *v1alpha1.AgentInstance, want *corev1.PersistentVolumeClaim) error {
	if ai.Spec.AllowCreateData != nil {
		want.Annotations = homeAnnotations(ai)
	}
	probe := ai.DeepCopy()
	probe.Status.DataCreationConsumed = true
	probe.Status.DataGeneration = ai.Spec.DataGeneration
	probe.Status.DataOwnerOpID = ai.Spec.DataOwnerOpID
	probe.Status.HomePVCUID = "dry-run"
	if err := r.Client.Status().Update(ctx, probe, client.DryRunAll); err != nil {
		return err
	}
	if !probe.Status.DataCreationConsumed || probe.Status.HomePVCUID != "dry-run" || probe.Status.DataGeneration != ai.Spec.DataGeneration || probe.Status.DataOwnerOpID != ai.Spec.DataOwnerOpID {
		return errUpgradeDataCRD
	}
	if err := r.Client.Create(ctx, want.DeepCopy(), client.FieldOwner(FieldOwner), client.DryRunAll); err != nil {
		return err
	}
	ai.Status.Phase = v1alpha1.PhasePending
	ai.Status.ObservedAttemptID = ""
	ai.Status.Message = ""
	if err := r.writeHomeStatus(ctx, ai, true, ""); err != nil {
		return err
	}
	if err := r.checkCurrent(ctx, ai); err != nil {
		return err
	}
	if err := r.Client.Create(ctx, want, client.FieldOwner(FieldOwner)); err != nil {
		if apierrors.IsInvalid(err) || apierrors.IsForbidden(err) || apierrors.IsTooManyRequests(err) {
			if resetErr := r.writeHomeStatus(ctx, ai, false, ""); resetErr != nil {
				return resetErr
			}
		}
		return err
	}
	pvc, err := readHome(ctx, r.reader(), ai)
	if err != nil {
		return err
	}
	if want.UID != pvc.UID {
		return errHomeMismatch
	}
	return r.writeHomeStatus(ctx, ai, true, string(pvc.UID))
}

func (r *Reconciler) stopDurable(ctx context.Context, ai *v1alpha1.AgentInstance) (reconcile.Result, error) {
	key := client.ObjectKeyFromObject(ai)
	sts := &appsv1.StatefulSet{}
	err := r.reader().Get(ctx, key, sts)
	if err != nil && !apierrors.IsNotFound(err) {
		return reconcile.Result{}, err
	}
	if err == nil {
		if !ownedByInstance(sts, ai) {
			return reconcile.Result{}, r.setStatus(ctx, ai, v1alpha1.PhaseFailed, "StatefulSet ownership mismatch")
		}
		if sts.Spec.Replicas == nil || *sts.Spec.Replicas != 0 {
			if err := r.checkCurrent(ctx, ai); err != nil {
				return reconcile.Result{}, err
			}
			base := sts.DeepCopy()
			sts.Spec.Replicas = ptr(int32(0))
			if err := r.Client.Patch(ctx, sts, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
				return reconcile.Result{}, err
			}
		}
	}
	key.Name += "-0"
	err = r.reader().Get(ctx, key, &corev1.Pod{})
	if err != nil && !apierrors.IsNotFound(err) {
		return reconcile.Result{}, err
	}
	if err == nil || sts.Status.Replicas != 0 || sts.Status.ObservedGeneration < sts.Generation {
		return reconcile.Result{RequeueAfter: pendingRequeue}, r.setStatus(ctx, ai, v1alpha1.PhasePending, "stopping")
	}
	if len(ai.Spec.BootstrapEnv) > 0 {
		if !isCanonicalObjectKey(ai) || ai.UID == "" {
			return reconcile.Result{}, errHomeMismatch
		}
		name, err := BootstrapSecretName(ai.Spec.InstanceID)
		if err != nil {
			return reconcile.Result{}, err
		}
		owner := metav1.NewControllerRef(ai, v1alpha1.GroupVersion.WithKind("AgentInstance"))
		if err := r.bootstrapSecret(ctx, ai, name, *owner, true); err != nil {
			return reconcile.Result{}, err
		}
	}
	msg := ""
	if err := r.ensureHome(ctx, ai, nil); err != nil {
		if !errors.Is(err, provider.ErrDataAuthorization) && !errors.Is(err, provider.ErrDataProtectionUnsupported) {
			return reconcile.Result{}, err
		}
		msg = err.Error()
	}
	return reconcile.Result{}, r.setStatus(ctx, ai, v1alpha1.PhaseStopped, msg)
}

func (k *Cluster) VerifyHome(ctx context.Context, s EnsureSpec, uid string) error {
	ai, err := k.FindDirect(ctx, s.InstanceID)
	if err != nil {
		return err
	}
	if uid == "" || string(ai.UID) != uid || ai.DeletionTimestamp != nil || !isCanonicalObjectKey(ai) ||
		ai.Spec.TenantID != s.TenantID || ai.Spec.ProjectID != s.ProjectID || ai.Spec.InstanceID != s.InstanceID ||
		!ai.Spec.Running || ai.Spec.Ephemeral || ai.Spec.AttemptID != s.AttemptID ||
		ai.Status.Phase != v1alpha1.PhaseRunning || ai.Status.ObservedAttemptID != s.AttemptID ||
		FenceSeqForAttempt(ai.Annotations, s.AttemptID) != s.FenceSeq {
		return ErrAttemptSuperseded
	}
	if !sameDataSpec(ai.Spec, v1alpha1.AgentInstanceSpec{AllowCreateData: s.AllowCreateData, DataGeneration: s.DataGeneration, DataOwnerOpID: s.DataOwnerOpID}) ||
		!ai.Status.DataCreationConsumed || ai.Status.HomePVCUID == "" || ai.Status.DataGeneration != s.DataGeneration || ai.Status.DataOwnerOpID != s.DataOwnerOpID {
		return errHomeMismatch
	}
	if !k.tunnelOnly {
		_, err = readHome(ctx, k.reader(), ai)
	}
	return err
}

func preflightAPIHome(ctx context.Context, c client.Client, r provider.EnsureRequest) error {
	s := EnsureSpec{
		AttemptID: r.AttemptID, FenceSeq: r.FenceSeq, InstanceID: r.Instance.ID, TenantID: r.Instance.TenantID, ProjectID: r.Instance.ProjectID,
		AllowCreateData: &r.AllowCreateData, DataGeneration: r.DataGeneration, DataOwnerOpID: r.DataOwnerOpID, Ephemeral: r.Instance.IsEphemeral(),
	}
	if err := validateDataRequest(s); err != nil {
		return err
	}
	ns, err := NamespaceName(s.TenantID, s.ProjectID)
	if err != nil {
		return err
	}
	return preflightHome(ctx, c, s, ns)
}

func preflightHome(ctx context.Context, r client.Reader, s EnsureSpec, namespace string) error {
	name, err := InstanceName(s.InstanceID)
	if err != nil {
		return err
	}
	ai := &v1alpha1.AgentInstance{}
	err = r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, ai)
	return preflightHomeWithExisting(ctx, r, s, ai, err)
}

func preflightHomeWithExisting(ctx context.Context, r client.Reader, s EnsureSpec, ai *v1alpha1.AgentInstance, getErr error) error {
	if apierrors.IsNotFound(getErr) {
		if !*s.AllowCreateData {
			return errHomeMissing
		}
		return nil
	}
	if getErr != nil {
		return getErr
	}
	if err := validateDataTransition(ai, s); err != nil {
		return err
	}
	_, err := readHome(ctx, r, ai)
	if err == nil {
		if *s.AllowCreateData && s.DataGeneration != ai.Spec.DataGeneration {
			return errHomeMismatch
		}
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	if !*s.AllowCreateData || s.DataGeneration <= ai.Status.DataGeneration && (ai.Status.HomePVCUID != "" || ai.Status.DataCreationConsumed) {
		return errHomeMissing
	}
	return nil
}
