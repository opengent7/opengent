package operator

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const k8sStorageSealMode = "k8s_readonly_probe"

type K8sStorageSealProber struct {
	reader    client.Reader
	clientset kubernetes.Interface
}

var _ StorageSealProber = (*K8sStorageSealProber)(nil)

func NewK8sStorageSealProber(reader client.Reader, clientset kubernetes.Interface) *K8sStorageSealProber {
	return &K8sStorageSealProber{
		reader:    reader,
		clientset: clientset,
	}
}

func (p *K8sStorageSealProber) InspectInstanceResourcesReadOnly(
	ctx context.Context,
	req *tunnelv1.ProbeInstanceStorageSealRequest,
) (*tunnelv1.ProbeInstanceStorageSealResponse, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if p == nil || p.reader == nil {
		return nil, errors.New("k8s API reader is not configured")
	}
	if req == nil || strings.TrimSpace(req.GetInstanceId()) == "" {
		return nil, errors.New("instance_id is required")
	}
	instanceID := req.GetInstanceId()
	instName, err := k8s.InstanceName(instanceID)
	if err != nil {
		return nil, err
	}
	var targetNS string
	if req.GetTenantId() != "" || req.GetProjectId() != "" {
		targetNS, err = k8s.NamespaceName(req.GetTenantId(), req.GetProjectId())
		if err != nil {
			return nil, err
		}
	}
	if req.GetExpectedDataGeneration() < 0 {
		return nil, errors.New("expected_data_generation must be non-negative")
	}

	crs, err := p.readAgentInstances(ctx, targetNS, instName, instanceID)
	if err != nil {
		return nil, err
	}
	if len(crs) > 1 {
		return nil, fmt.Errorf("multiple agent instances match %s", instanceID)
	}
	var cr *v1alpha1.AgentInstance
	if len(crs) == 1 {
		cr = &crs[0]
	}

	lookupNS := targetNS
	if lookupNS == "" && cr != nil {
		lookupNS = cr.Namespace
	}

	pvcs, err := p.readPVCs(ctx, lookupNS, instName, instanceID)
	if err != nil {
		return nil, err
	}
	pods, err := p.readPods(ctx, lookupNS, instName, instanceID)
	if err != nil {
		return nil, err
	}
	sets, err := p.readStatefulSets(ctx, lookupNS, instName, instanceID)
	if err != nil {
		return nil, err
	}

	resolvedNS := resolveProbeNamespace(targetNS, cr, pvcs, pods, sets)
	primaryPVC := selectPrimaryPVC(pvcs, resolvedNS, instName+"-home")
	primarySTS := selectPrimaryStatefulSet(sets, resolvedNS, instName)
	activePod := selectActivePod(pods, resolvedNS, instName+"-0")

	crExists := cr != nil
	pvcExists := len(pvcs) > 0
	podExists := len(pods) > 0
	stsExists := len(sets) > 0
	allObjectsAbsent := !crExists && !pvcExists && !podExists && !stsExists

	secretDeletePermitted, err := p.checkSecretDeletePermitted(ctx, resolvedNS)
	if err != nil {
		return nil, err
	}

	resp := &tunnelv1.ProbeInstanceStorageSealResponse{
		RequestId:             req.GetRequestId(),
		Ok:                    true,
		StorageSealMode:       k8sStorageSealMode,
		SecretDeletePermitted: secretDeletePermitted,
		CrExists:              crExists,
		PvcExists:             pvcExists,
		AllObjectsAbsent:      allObjectsAbsent,
		OwnershipVerified:     verifyK8sInstanceOwnership(req, targetNS, instName, cr, pvcs, primaryPVC, pods, sets, primarySTS),
	}
	if cr != nil {
		resp.CrUid = string(cr.UID)
		resp.CrDataGeneration = cr.Spec.DataGeneration
		if resp.CrDataGeneration == 0 && cr.Status.DataGeneration != 0 {
			resp.CrDataGeneration = cr.Status.DataGeneration
		}
		resp.CrDataOwnerOpId = cr.Spec.DataOwnerOpID
		if resp.CrDataOwnerOpId == "" && cr.Status.DataOwnerOpID != "" {
			resp.CrDataOwnerOpId = cr.Status.DataOwnerOpID
		}
	}
	if primaryPVC != nil {
		resp.PvcUid = string(primaryPVC.UID)
		resp.PvcAccessModes = pvcAccessModes(primaryPVC)
		for i := range pvcs {
			if !pvcs[i].DeletionTimestamp.IsZero() {
				resp.PvcDeleting = true
				break
			}
		}
	}
	if activePod != nil {
		resp.CurrentPodUid = string(activePod.UID)
	}
	return resp, nil
}

func (p *K8sStorageSealProber) readAgentInstances(ctx context.Context, targetNS, instName, instanceID string) ([]v1alpha1.AgentInstance, error) {
	seen := map[types.NamespacedName]v1alpha1.AgentInstance{}
	if targetNS != "" {
		ai := &v1alpha1.AgentInstance{}
		err := p.reader.Get(ctx, client.ObjectKey{Namespace: targetNS, Name: instName}, ai)
		if err == nil {
			seen[client.ObjectKeyFromObject(ai)] = *ai
		} else if !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("get agent instance %s/%s: %w", targetNS, instName, err)
		}
	}
	list := &v1alpha1.AgentInstanceList{}
	if err := p.reader.List(ctx, list, client.MatchingLabels{k8s.LabelInstance: instanceID}); err != nil {
		return nil, fmt.Errorf("list agent instances for %s: %w", instanceID, err)
	}
	for i := range list.Items {
		seen[client.ObjectKeyFromObject(&list.Items[i])] = list.Items[i]
	}
	out := make([]v1alpha1.AgentInstance, 0, len(seen))
	for _, item := range seen {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (p *K8sStorageSealProber) readPVCs(ctx context.Context, lookupNS, instName, instanceID string) ([]corev1.PersistentVolumeClaim, error) {
	seen := map[types.NamespacedName]corev1.PersistentVolumeClaim{}
	if lookupNS != "" {
		pvc := &corev1.PersistentVolumeClaim{}
		err := p.reader.Get(ctx, client.ObjectKey{Namespace: lookupNS, Name: instName + "-home"}, pvc)
		if err == nil {
			seen[client.ObjectKeyFromObject(pvc)] = *pvc
		} else if !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("get pvc %s/%s-home: %w", lookupNS, instName, err)
		}
	}
	list := &corev1.PersistentVolumeClaimList{}
	if err := p.reader.List(ctx, list, client.MatchingLabels{k8s.LabelInstance: instanceID}); err != nil {
		return nil, fmt.Errorf("list pvcs for %s: %w", instanceID, err)
	}
	for i := range list.Items {
		seen[client.ObjectKeyFromObject(&list.Items[i])] = list.Items[i]
	}
	out := make([]corev1.PersistentVolumeClaim, 0, len(seen))
	for _, item := range seen {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (p *K8sStorageSealProber) readPods(ctx context.Context, lookupNS, instName, instanceID string) ([]corev1.Pod, error) {
	seen := map[types.NamespacedName]corev1.Pod{}
	if lookupNS != "" {
		pod := &corev1.Pod{}
		err := p.reader.Get(ctx, client.ObjectKey{Namespace: lookupNS, Name: instName + "-0"}, pod)
		if err == nil {
			seen[client.ObjectKeyFromObject(pod)] = *pod
		} else if !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("get pod %s/%s-0: %w", lookupNS, instName, err)
		}
	}
	list := &corev1.PodList{}
	if err := p.reader.List(ctx, list, client.MatchingLabels{k8s.LabelInstance: instanceID}); err != nil {
		return nil, fmt.Errorf("list pods for %s: %w", instanceID, err)
	}
	for i := range list.Items {
		seen[client.ObjectKeyFromObject(&list.Items[i])] = list.Items[i]
	}
	out := make([]corev1.Pod, 0, len(seen))
	for _, item := range seen {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (p *K8sStorageSealProber) readStatefulSets(ctx context.Context, lookupNS, instName, instanceID string) ([]appsv1.StatefulSet, error) {
	seen := map[types.NamespacedName]appsv1.StatefulSet{}
	if lookupNS != "" {
		sts := &appsv1.StatefulSet{}
		err := p.reader.Get(ctx, client.ObjectKey{Namespace: lookupNS, Name: instName}, sts)
		if err == nil {
			seen[client.ObjectKeyFromObject(sts)] = *sts
		} else if !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("get statefulset %s/%s: %w", lookupNS, instName, err)
		}
	}
	list := &appsv1.StatefulSetList{}
	if err := p.reader.List(ctx, list, client.MatchingLabels{k8s.LabelInstance: instanceID}); err != nil {
		return nil, fmt.Errorf("list statefulsets for %s: %w", instanceID, err)
	}
	for i := range list.Items {
		seen[client.ObjectKeyFromObject(&list.Items[i])] = list.Items[i]
	}
	out := make([]appsv1.StatefulSet, 0, len(seen))
	for _, item := range seen {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (p *K8sStorageSealProber) checkSecretDeletePermitted(ctx context.Context, namespace string) (bool, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
	if p.clientset == nil {
		return false, nil
	}
	review, err := p.clientset.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Group:     "",
				Resource:  "secrets",
				Verb:      "delete",
				Namespace: namespace,
			},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, nil
	}
	return review != nil && review.Status.Allowed && !review.Status.Denied, nil
}

func resolveProbeNamespace(
	targetNS string,
	cr *v1alpha1.AgentInstance,
	pvcs []corev1.PersistentVolumeClaim,
	pods []corev1.Pod,
	sets []appsv1.StatefulSet,
) string {
	if targetNS != "" {
		return targetNS
	}
	if cr != nil && cr.Namespace != "" {
		return cr.Namespace
	}
	if len(pvcs) > 0 && pvcs[0].Namespace != "" {
		return pvcs[0].Namespace
	}
	if len(pods) > 0 && pods[0].Namespace != "" {
		return pods[0].Namespace
	}
	if len(sets) > 0 && sets[0].Namespace != "" {
		return sets[0].Namespace
	}
	return ""
}

func selectPrimaryPVC(pvcs []corev1.PersistentVolumeClaim, resolvedNS, canonicalName string) *corev1.PersistentVolumeClaim {
	if len(pvcs) == 0 {
		return nil
	}
	for i := range pvcs {
		if pvcs[i].Name == canonicalName && (resolvedNS == "" || pvcs[i].Namespace == resolvedNS) {
			return &pvcs[i]
		}
	}
	return &pvcs[0]
}

func selectPrimaryStatefulSet(sets []appsv1.StatefulSet, resolvedNS, canonicalName string) *appsv1.StatefulSet {
	if len(sets) == 0 {
		return nil
	}
	for i := range sets {
		if sets[i].Name == canonicalName && (resolvedNS == "" || sets[i].Namespace == resolvedNS) {
			return &sets[i]
		}
	}
	return &sets[0]
}

func selectActivePod(pods []corev1.Pod, resolvedNS, canonicalName string) *corev1.Pod {
	var fallback *corev1.Pod
	for i := range pods {
		pod := &pods[i]
		if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		isCanonical := pod.Name == canonicalName && (resolvedNS == "" || pod.Namespace == resolvedNS)
		if isCanonical && pod.DeletionTimestamp.IsZero() {
			return pod
		}
		if fallback == nil {
			fallback = pod
			continue
		}
		fallbackCanonical := fallback.Name == canonicalName && (resolvedNS == "" || fallback.Namespace == resolvedNS)
		if (isCanonical && !fallbackCanonical) || (isCanonical == fallbackCanonical && pod.DeletionTimestamp.IsZero() && !fallback.DeletionTimestamp.IsZero()) {
			fallback = pod
		}
	}
	return fallback
}

func pvcAccessModes(pvc *corev1.PersistentVolumeClaim) []string {
	if pvc == nil {
		return nil
	}
	modes := pvc.Status.AccessModes
	if len(modes) == 0 {
		modes = pvc.Spec.AccessModes
	}
	if len(modes) == 0 {
		return nil
	}
	out := make([]string, 0, len(modes))
	seen := make(map[string]struct{}, len(modes))
	for _, m := range modes {
		s := string(m)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func verifyK8sInstanceOwnership(
	req *tunnelv1.ProbeInstanceStorageSealRequest,
	targetNS, instName string,
	cr *v1alpha1.AgentInstance,
	pvcs []corev1.PersistentVolumeClaim,
	primaryPVC *corev1.PersistentVolumeClaim,
	pods []corev1.Pod,
	sets []appsv1.StatefulSet,
	primarySTS *appsv1.StatefulSet,
) bool {
	if cr == nil || cr.UID == "" || cr.Name != instName || cr.Spec.InstanceID != req.GetInstanceId() {
		return false
	}
	wantNS, err := k8s.NamespaceName(cr.Spec.TenantID, cr.Spec.ProjectID)
	if err != nil || cr.Namespace != wantNS {
		return false
	}
	if targetNS != "" && cr.Namespace != targetNS {
		return false
	}
	if req.GetTenantId() != "" && cr.Spec.TenantID != req.GetTenantId() {
		return false
	}
	if req.GetProjectId() != "" && cr.Spec.ProjectID != req.GetProjectId() {
		return false
	}
	if !matchesK8sInstanceLabels(cr.Labels, cr.Spec.InstanceID, cr.Spec.TenantID, cr.Spec.ProjectID) {
		return false
	}
	if cr.Status.DataOwnerOpID != "" && cr.Spec.DataOwnerOpID != cr.Status.DataOwnerOpID {
		return false
	}
	if cr.Status.DataGeneration != 0 && cr.Spec.DataGeneration != cr.Status.DataGeneration {
		return false
	}
	if cr.Status.DataCreationConsumed && (cr.Spec.DataGeneration != cr.Status.DataGeneration || cr.Spec.DataOwnerOpID != cr.Status.DataOwnerOpID) {
		return false
	}
	if req.GetExpectedDataGeneration() > 0 && cr.Spec.DataGeneration != req.GetExpectedDataGeneration() {
		return false
	}
	if req.GetExpectedDataOwnerOpId() != "" && cr.Spec.DataOwnerOpID != req.GetExpectedDataOwnerOpId() {
		return false
	}
	if len(pvcs) > 1 {
		return false
	}
	if primaryPVC != nil {
		if cr.Spec.Ephemeral || primaryPVC.UID == "" || primaryPVC.Namespace != cr.Namespace || primaryPVC.Name != instName+"-home" {
			return false
		}
		if !matchesK8sInstanceLabels(primaryPVC.Labels, cr.Spec.InstanceID, cr.Spec.TenantID, cr.Spec.ProjectID) {
			return false
		}
		if !hasAgentInstanceController(primaryPVC, cr) {
			return false
		}
		if cr.Status.HomePVCUID != "" && cr.Status.HomePVCUID != string(primaryPVC.UID) {
			return false
		}
		genAnn, hasGen := primaryPVC.Annotations[k8s.AnnotationDataGeneration]
		ownerAnn, hasOwner := primaryPVC.Annotations[k8s.AnnotationDataOwner]
		if hasGen || hasOwner {
			if !hasGen || !hasOwner || genAnn != strconv.FormatInt(int64(cr.Spec.DataGeneration), 10) || ownerAnn != cr.Spec.DataOwnerOpID {
				return false
			}
		} else if cr.Spec.AllowCreateData != nil && (cr.Annotations[k8s.AnnotationLegacyHome] != "true" || *cr.Spec.AllowCreateData || cr.Status.DataOwnerOpID != "") {
			return false
		}
	}
	if len(sets) > 1 {
		return false
	}
	if primarySTS != nil {
		if cr.Spec.Ephemeral || primarySTS.Namespace != cr.Namespace || primarySTS.Name != instName {
			return false
		}
		if !matchesK8sInstanceLabels(primarySTS.Labels, cr.Spec.InstanceID, cr.Spec.TenantID, cr.Spec.ProjectID) {
			return false
		}
		if !hasAgentInstanceController(primarySTS, cr) {
			return false
		}
	}
	for i := range pods {
		pod := &pods[i]
		if pod.Namespace != cr.Namespace {
			return false
		}
		if !matchesK8sInstanceLabels(pod.Labels, cr.Spec.InstanceID, cr.Spec.TenantID, cr.Spec.ProjectID) {
			return false
		}
		if !podOwnedByCRorSTS(pod, cr, primarySTS, instName) {
			return false
		}
	}
	return true
}

func matchesK8sInstanceLabels(labels map[string]string, instanceID, tenantID, projectID string) bool {
	return labels[k8s.LabelManagedBy] == k8s.ManagedBy &&
		labels[k8s.LabelInstance] == instanceID &&
		labels[k8s.LabelTenant] == tenantID &&
		labels[k8s.LabelProject] == projectID
}

func hasAgentInstanceController(obj metav1.Object, cr *v1alpha1.AgentInstance) bool {
	owner := metav1.GetControllerOf(obj)
	return owner != nil &&
		cr != nil &&
		cr.UID != "" &&
		owner.UID == cr.UID &&
		owner.Kind == "AgentInstance" &&
		owner.Name == cr.Name &&
		owner.APIVersion == v1alpha1.GroupVersion.String()
}

func podOwnedByCRorSTS(pod *corev1.Pod, cr *v1alpha1.AgentInstance, sts *appsv1.StatefulSet, instName string) bool {
	owner := metav1.GetControllerOf(pod)
	if owner == nil {
		return false
	}
	if hasAgentInstanceController(pod, cr) {
		return true
	}
	if !cr.Spec.Ephemeral &&
		owner.Kind == "StatefulSet" &&
		owner.APIVersion == appsv1.SchemeGroupVersion.String() &&
		owner.Name == instName &&
		owner.UID != "" {
		if sts != nil && sts.UID != "" {
			return owner.UID == sts.UID
		}
		return true
	}
	return false
}
