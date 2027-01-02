package k8s

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

var (
	ErrNotFound                = errors.New("agent instance not found")
	ErrNoRuntimeClass          = errors.New("no runtime class for the requested sandbox runtime")
	ErrRegistrySecretForbidden = errors.New("the in-cluster component is not allowed to write the " + RegistrySecretName +
		" image pull secret; re-apply the RBAC manifest of this cluster (API mode) or upgrade the operator chart")
	ErrAttemptSuperseded         = errors.New("instance operation attempt superseded by a newer command")
	ErrImmutableField            = errors.New("immutable agent instance field cannot be changed")
	ErrUserNamespacesUnsupported = errors.New("cluster AgentInstance CRD does not support spec.hostUsers (upgrade the CRD before enabling L1 user namespaces)")
)

const LabelArch = corev1.LabelArchStable

// external: Kubernetes pod deletion can only shorten terminationGracePeriodSeconds, never extend it beyond the template value.
const DefaultStopGrace = 120

const WithdrawSuffix = "-withdraw"

const (
	pollInterval            = 250 * time.Millisecond
	waitPollMaxInterval     = 1 * time.Second
	waitDirectFallbackDelay = 5 * time.Second
	maxCachedInstanceKeys   = 16384
)

type cachedInstanceKey struct {
	key           types.NamespacedName
	authoritative bool
	gen           uint64
	elem          *list.Element
}

type Cluster struct {
	c          client.Client
	apiReader  client.Reader
	tunnelOnly bool
	logger     *slog.Logger

	waitPollInitial time.Duration
	waitPollMax     time.Duration
	waitDirectMax   time.Duration

	crdSupportsData      atomic.Bool
	crdSupportsHostUsers atomic.Bool

	keysMu  sync.RWMutex
	keys    map[string]cachedInstanceKey
	keysLRU *list.List
	keyGen  uint64
}

func (k *Cluster) pollInitial() time.Duration {
	if k.waitPollInitial > 0 {
		return k.waitPollInitial
	}
	return pollInterval
}

func (k *Cluster) pollMax() time.Duration {
	if k.waitPollMax > 0 {
		return k.waitPollMax
	}
	return waitPollMaxInterval
}

func (k *Cluster) directFallback() time.Duration {
	if k.waitDirectMax > 0 {
		return k.waitDirectMax
	}
	return waitDirectFallbackDelay
}

func nextWaitBackoff(cur, maxD time.Duration) time.Duration {
	if maxD < cur {
		return cur
	}
	next := cur * 2
	if next <= 0 || next > maxD {
		return maxD
	}
	return next
}

func hasMatchingLabels(got, want map[string]string) bool {
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

func (k *Cluster) ensureNamespace(ctx context.Context, want *corev1.Namespace) error {
	if !k.tunnelOnly {
		existing := &corev1.Namespace{}
		if err := k.c.Get(ctx, client.ObjectKey{Name: want.Name}, existing); err == nil &&
			existing.DeletionTimestamp == nil &&
			existing.Status.Phase != corev1.NamespaceTerminating &&
			hasMatchingLabels(existing.Labels, want.Labels) {
			return nil
		}
	}
	return Apply(ctx, k.c, want)
}

func NewCluster(c client.Client) *Cluster {
	return &Cluster{
		c:       c,
		logger:  slog.New(slog.DiscardHandler),
		keys:    make(map[string]cachedInstanceKey),
		keysLRU: list.New(),
	}
}

func matchesInstanceIdentity(instanceID string, ai *v1alpha1.AgentInstance) bool {
	if ai == nil || instanceID == "" {
		return false
	}
	if ai.Spec.InstanceID != "" && ai.Spec.InstanceID != instanceID {
		return false
	}
	if lbl := ai.Labels[LabelInstance]; lbl != "" && lbl != instanceID {
		return false
	}
	return ai.Spec.InstanceID == instanceID || ai.Labels[LabelInstance] == instanceID
}

func isCanonicalObjectKey(ai *v1alpha1.AgentInstance) bool {
	if ai == nil {
		return false
	}
	name, err := InstanceName(ai.Spec.InstanceID)
	if err != nil || ai.Name != name {
		return false
	}
	ns, err := NamespaceName(ai.Spec.TenantID, ai.Spec.ProjectID)
	return err == nil && ai.Namespace == ns
}

func (k *Cluster) rememberObject(ai *v1alpha1.AgentInstance, verifiedDirect bool) {
	if ai == nil || ai.Namespace == "" || ai.Name == "" {
		return
	}
	instanceID := ai.Spec.InstanceID
	if instanceID == "" {
		instanceID = ai.Labels[LabelInstance]
	}
	if !matchesInstanceIdentity(instanceID, ai) {
		return
	}
	key := types.NamespacedName{Namespace: ai.Namespace, Name: ai.Name}
	authoritative := verifiedDirect && isCanonicalObjectKey(ai)

	k.keysMu.Lock()
	defer k.keysMu.Unlock()
	if k.keys == nil {
		k.keys = make(map[string]cachedInstanceKey)
	}
	if k.keysLRU == nil {
		k.keysLRU = list.New()
	}
	if cur, exists := k.keys[instanceID]; exists {
		if cur.key == key && cur.authoritative {
			authoritative = true
		}
		if cur.elem != nil {
			k.keysLRU.MoveToFront(cur.elem)
		} else {
			cur.elem = k.keysLRU.PushFront(instanceID)
		}
		gen := cur.gen
		if cur.key != key || cur.authoritative != authoritative {
			k.keyGen++
			gen = k.keyGen
		}
		k.keys[instanceID] = cachedInstanceKey{
			key: key, authoritative: authoritative, gen: gen, elem: cur.elem,
		}
		return
	}
	for len(k.keys) >= maxCachedInstanceKeys {
		back := k.keysLRU.Back()
		if back == nil {
			clear(k.keys)
			break
		}
		k.keysLRU.Remove(back)
		if oldID, ok := back.Value.(string); ok {
			delete(k.keys, oldID)
		}
	}
	k.keyGen++
	elem := k.keysLRU.PushFront(instanceID)
	k.keys[instanceID] = cachedInstanceKey{
		key: key, authoritative: authoritative, gen: k.keyGen, elem: elem,
	}
}

func (k *Cluster) forgetKeyIf(instanceID string, entry cachedInstanceKey) bool {
	if instanceID == "" {
		return false
	}
	k.keysMu.Lock()
	defer k.keysMu.Unlock()
	cur, ok := k.keys[instanceID]
	if !ok || cur.key != entry.key || cur.gen != entry.gen {
		return false
	}
	if cur.elem != nil && k.keysLRU != nil {
		k.keysLRU.Remove(cur.elem)
	}
	delete(k.keys, instanceID)
	return true
}

func (k *Cluster) cachedKey(instanceID string) (cachedInstanceKey, bool) {
	if instanceID == "" {
		return cachedInstanceKey{}, false
	}
	k.keysMu.RLock()
	entry, ok := k.keys[instanceID]
	k.keysMu.RUnlock()
	return entry, ok
}

func (k *Cluster) WithAPIReader(r client.Reader) *Cluster {
	k.apiReader = r
	return k
}

func (k *Cluster) WithTunnelOnly(tunnelOnly bool) *Cluster {
	k.tunnelOnly = tunnelOnly
	return k
}

func (k *Cluster) reader() client.Reader {
	if k.apiReader != nil {
		return k.apiReader
	}
	return k.c
}

func (k *Cluster) WithLogger(l *slog.Logger) *Cluster {
	k.logger = l
	return k
}

type EnsureSpec struct {
	AttemptID       string
	FenceSeq        uint64
	InstanceID      string
	TenantID        string
	ProjectID       string
	Image           string
	Resources       v1alpha1.InstanceResources
	SandboxRuntime  string
	Env             map[string]string
	EgressProxy     string
	Registry        *RegistryCredential
	Arch            string
	Ephemeral       bool
	HostUsers       *bool
	AllowCreateData *bool
	DataGeneration  int32
	DataOwnerOpID   string
}

type RegistryCredential struct {
	Server   string
	Username string
	Password string
}

type Result struct {
	Phase   string
	Message string
}

func (r Result) OK() bool { return r.Phase != v1alpha1.PhaseFailed }

func (k *Cluster) Ensure(ctx context.Context, s EnsureSpec) (*v1alpha1.AgentInstance, error) {
	if err := validateDataRequest(s); err != nil {
		return nil, err
	}
	if k.tunnelOnly && s.AllowCreateData != nil && len(s.Env) > 0 {
		return nil, provider.ErrDataProtectionUnsupported
	}
	ns, err := RenderNamespace(s.TenantID, s.ProjectID, NamespaceQuota{})
	if err != nil {
		return nil, err
	}
	name, err := InstanceName(s.InstanceID)
	if err != nil {
		return nil, err
	}
	preExisting := &v1alpha1.AgentInstance{}
	preErr := k.reader().Get(ctx, client.ObjectKey{Namespace: ns.Namespace.Name, Name: name}, preExisting)
	if preErr != nil && !apierrors.IsNotFound(preErr) {
		return nil, fmt.Errorf("get agent instance %s: %w", name, preErr)
	}
	if preErr == nil {
		if ai, done, err := k.checkEnsureTarget(preExisting, s); done {
			return ai, err
		}
	}

	if preErr != nil && s.AllowCreateData != nil && !*s.AllowCreateData {
		return nil, errHomeMissing
	}
	if err := k.ensureNamespace(ctx, ns.Namespace); err != nil {
		return nil, fmt.Errorf("apply namespace %s: %w", ns.Namespace.Name, err)
	}
	rc, err := k.runtimeClassFor(ctx, s.SandboxRuntime)
	if err != nil {
		return nil, err
	}
	if s.AllowCreateData != nil && !k.tunnelOnly {
		if err := preflightHomeWithExisting(ctx, k.reader(), s, preExisting, preErr); err != nil {
			return nil, err
		}
	}
	var pullSecret string
	if r := s.Registry; r != nil {
		sec, err := RenderRegistrySecret(s.TenantID, s.ProjectID, r.Server, r.Username, r.Password)
		if err != nil {
			return nil, err
		}
		if err := Apply(ctx, k.c, sec); err != nil {
			if apierrors.IsForbidden(err) {
				return nil, fmt.Errorf("%w (namespace %s): %v", ErrRegistrySecretForbidden, ns.Namespace.Name, err)
			}
			return nil, fmt.Errorf("apply registry secret in %s: %w", ns.Namespace.Name, err)
		}
		pullSecret = sec.Name
	}
	secretName, err := BootstrapSecretName(s.InstanceID)
	if err != nil {
		return nil, err
	}
	spec := v1alpha1.AgentInstanceSpec{
		InstanceID: s.InstanceID, TenantID: s.TenantID, ProjectID: s.ProjectID, Image: s.Image, Resources: s.Resources,
		Running: true, AttemptID: s.AttemptID, RuntimeClassName: rc, StopGraceSeconds: DefaultStopGrace, BootstrapSecretName: secretName,
		EgressProxy: s.EgressProxy, ImagePullSecret: pullSecret, Ephemeral: s.Ephemeral,
		AllowCreateData: s.AllowCreateData, DataGeneration: s.DataGeneration, DataOwnerOpID: s.DataOwnerOpID,
	}
	if rc == "" && s.HostUsers != nil && !*s.HostUsers {
		spec.HostUsers = ptr(false)
	}
	if k.tunnelOnly && len(s.Env) > 0 {
		spec.BootstrapEnv = s.Env
	} else if len(s.Env) > 0 {
		if err := applyBootstrapSecretForAttemptWithOwnerAndFence(ctx, k.c, k.reader(), s.TenantID, s.ProjectID, s.InstanceID, s.AttemptID, s.FenceSeq, s.Env, nil, nil, &s.Ephemeral); err != nil {
			if s.AllowCreateData != nil || !apierrors.IsForbidden(err) {
				return nil, err
			}
			k.logger.WarnContext(ctx, "not allowed to write the bootstrap secret; falling back to spec.bootstrapEnv "+
				"(upgrade the control plane so that it writes the secret itself)", "instance_id", s.InstanceID, "error", err)
			spec.BootstrapEnv = s.Env
		}
	}
	if s.Arch != "" {
		spec.NodeSelector = map[string]string{LabelArch: s.Arch}
	}
	var patchedExisting, retriedConflict bool
	for {
		existing := &v1alpha1.AgentInstance{}
		getErr := k.reader().Get(ctx, client.ObjectKey{Namespace: ns.Namespace.Name, Name: name}, existing)
		if getErr != nil && !apierrors.IsNotFound(getErr) {
			return nil, fmt.Errorf("get agent instance %s: %w", name, getErr)
		}
		if getErr == nil {
			if preErr == nil && existing.UID != preExisting.UID {
				return nil, ErrAttemptSuperseded
			}
			if ai, done, err := k.checkEnsureTarget(existing, s); done {
				return ai, err
			}
		}

		var ai *v1alpha1.AgentInstance
		if apierrors.IsNotFound(getErr) {
			if preErr == nil || retriedConflict || s.AllowCreateData != nil && !*s.AllowCreateData {
				return nil, fmt.Errorf("%w: original AgentInstance is missing; restore its data before starting", provider.ErrDataAuthorization)
			}
			ann := map[string]string{}
			if !spec.Ephemeral {
				if spec.AllowCreateData == nil {
					ann[initialDataAttempt] = spec.AttemptID
				} else {
					ann[protectedData] = "true"
				}
			}
			if s.FenceSeq > 0 && s.AttemptID != "" {
				ann[AnnotationFenceSeq] = FormatFenceSeqAnnotation(s.FenceSeq, s.AttemptID)
			}
			if spec.Ephemeral {
				ann[AnnotationEphemeralDesired] = "true"
			}
			ai = &v1alpha1.AgentInstance{
				TypeMeta:   metav1.TypeMeta{APIVersion: v1alpha1.GroupVersion.String(), Kind: "AgentInstance"},
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns.Namespace.Name, Labels: instanceLabels(spec), Annotations: ann},
				Spec:       spec,
			}
			err = k.createAgentInstance(ctx, ai, s.InstanceID)
			if apierrors.IsAlreadyExists(err) {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				retriedConflict = true
				continue
			}
		} else {
			patchedExisting = true
			ai, err = k.patchExistingAgentInstance(ctx, existing, spec, s.InstanceID, s.FenceSeq)
			if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				retriedConflict = true
				continue
			}
		}
		if err != nil {
			return nil, fmt.Errorf("apply agent instance %s: %w", name, err)
		}
		k.rememberObject(ai, true)
		var ownerRef *metav1.OwnerReference
		if !k.tunnelOnly && len(spec.BootstrapEnv) == 0 && ai.UID != "" {
			ownerRef = metav1.NewControllerRef(ai, v1alpha1.GroupVersion.WithKind("AgentInstance"))
		}
		if (patchedExisting || retriedConflict) && len(s.Env) > 0 && len(spec.BootstrapEnv) == 0 {
			if err := applyBootstrapSecretForAttemptWithOwnerAndFence(ctx, k.c, k.reader(), s.TenantID, s.ProjectID, s.InstanceID, s.AttemptID, s.FenceSeq, s.Env, ownerRef, nil, &s.Ephemeral); err != nil {
				return nil, err
			}
		} else if ownerRef != nil {
			if err := attachBootstrapSecretOwner(ctx, k.c, k.reader(), ai, *ownerRef, len(s.Env) > 0); err != nil {
				return nil, err
			}
		}
		return ai, nil
	}
}

func checkEphemeralImmutability(existing *v1alpha1.AgentInstance, wantEphemeral bool) (effectiveEphemeral, fallback bool, err error) {
	if existing == nil || existing.Spec.Ephemeral == wantEphemeral {
		return wantEphemeral, false, nil
	}
	if !existing.Spec.Ephemeral && wantEphemeral &&
		(existing.Annotations[AnnotationEphemeralFallback] == "true" || existing.Annotations[AnnotationEphemeralDesired] == "true") {
		return false, true, nil
	}
	return existing.Spec.Ephemeral, false, fmt.Errorf("%w: cannot change spec.ephemeral from %t to %t", ErrImmutableField, existing.Spec.Ephemeral, wantEphemeral)
}

func (k *Cluster) createAgentInstance(ctx context.Context, ai *v1alpha1.AgentInstance, instanceID string) error {
	wantEphemeral := ai.Spec.Ephemeral
	wantHostUsersDisabled := ai.Spec.HostUsers != nil && !*ai.Spec.HostUsers
	wantProtectedData := ai.Spec.AllowCreateData != nil
	wantSpec := ai.Spec
	for range 4 {
		needDryRun := (wantProtectedData && !k.crdSupportsData.Load()) ||
			(wantHostUsersDisabled && !k.crdSupportsHostUsers.Load())
		if needDryRun {
			dry := ai.DeepCopy()
			if derr := k.c.Create(ctx, dry, client.FieldOwner(FieldOwner), client.DryRunAll); derr != nil {
				if wantProtectedData && unknownDataField(derr) {
					return errUpgradeDataCRD
				}
				if unknownSpecField(derr, "hostUsers") {
					return fmt.Errorf("%w: %v", ErrUserNamespacesUnsupported, derr)
				}
				if k.stripUnknownOptionalSpecFields(ctx, ai, &ai.Spec, derr, instanceID) {
					continue
				}
				return derr
			}
			if wantProtectedData && !sameDataSpec(dry.Spec, ai.Spec) {
				return errUpgradeDataCRD
			}
			if wantHostUsersDisabled && (dry.Spec.HostUsers == nil || *dry.Spec.HostUsers) {
				return ErrUserNamespacesUnsupported
			}
			if wantProtectedData {
				k.crdSupportsData.Store(true)
			}
			if wantHostUsersDisabled {
				k.crdSupportsHostUsers.Store(true)
			}
		}
		err := k.c.Create(ctx, ai, client.FieldOwner(FieldOwner))
		if err == nil {
			if wantProtectedData && !sameDataSpec(ai.Spec, wantSpec) {
				k.crdSupportsData.Store(false)
				return errUpgradeDataCRD
			}
			if wantHostUsersDisabled && (ai.Spec.HostUsers == nil || *ai.Spec.HostUsers) {
				k.crdSupportsHostUsers.Store(false)
				var delOpts []client.DeleteOption
				if ai.UID != "" || ai.ResourceVersion != "" {
					precond := client.Preconditions{}
					if ai.UID != "" {
						uid := ai.UID
						precond.UID = &uid
					}
					if ai.ResourceVersion != "" {
						rv := ai.ResourceVersion
						precond.ResourceVersion = &rv
					}
					delOpts = append(delOpts, precond)
				}
				if delErr := k.c.Delete(ctx, ai, delOpts...); delErr != nil && !apierrors.IsNotFound(delErr) {
					return fmt.Errorf("%w (cleanup failed: %v)", ErrUserNamespacesUnsupported, delErr)
				}
				return ErrUserNamespacesUnsupported
			}
			if wantProtectedData {
				k.crdSupportsData.Store(true)
			}
			if wantHostUsersDisabled {
				k.crdSupportsHostUsers.Store(true)
			}
			if wantEphemeral && !ai.Spec.Ephemeral && ai.Annotations[AnnotationEphemeralFallback] != "true" {
				k.logger.WarnContext(ctx, "the AgentInstance CRD in this cluster pruned spec.ephemeral; "+
					"marking instance for StatefulSet fallback until CRDs are updated", "instance_id", instanceID)
				base := ai.DeepCopy()
				if ai.Annotations == nil {
					ai.Annotations = map[string]string{}
				}
				ai.Annotations[AnnotationEphemeralFallback] = "true"
				if ai.Labels == nil {
					ai.Labels = map[string]string{}
				}
				maps.Copy(ai.Labels, instanceLabels(ai.Spec))
				if perr := k.c.Patch(ctx, ai, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}), client.FieldOwner(FieldOwner)); perr != nil {
					k.logger.WarnContext(ctx, "failed to record ephemeral fallback annotation on pruned AgentInstance",
						"instance_id", instanceID, "error", perr)
				}
			}
			return nil
		}
		if !apierrors.IsAlreadyExists(err) && !apierrors.IsConflict(err) {
			if wantProtectedData {
				k.crdSupportsData.Store(false)
			}
			if wantHostUsersDisabled {
				k.crdSupportsHostUsers.Store(false)
			}
		}
		if wantProtectedData && unknownDataField(err) {
			return errUpgradeDataCRD
		}
		if wantHostUsersDisabled && unknownSpecField(err, "hostUsers") {
			return fmt.Errorf("%w: %v", ErrUserNamespacesUnsupported, err)
		}
		if !k.stripUnknownOptionalSpecFields(ctx, ai, &ai.Spec, err, instanceID) {
			return err
		}
	}
	return fmt.Errorf("create agent instance %s: exceeded optional field strip retries", ai.Name)
}

func (k *Cluster) patchExistingAgentInstance(ctx context.Context, existing *v1alpha1.AgentInstance, desiredSpec v1alpha1.AgentInstanceSpec, instanceID string, fenceSeq uint64) (*v1alpha1.AgentInstance, error) {
	effectiveEphemeral, fallback, immErr := checkEphemeralImmutability(existing, desiredSpec.Ephemeral)
	if immErr != nil {
		return nil, immErr
	}
	desiredSpec.Ephemeral = effectiveEphemeral
	wantHostUsersDisabled := desiredSpec.HostUsers != nil && !*desiredSpec.HostUsers
	wantProtectedData := desiredSpec.AllowCreateData != nil
	buildTarget := func(spec v1alpha1.AgentInstanceSpec) (*v1alpha1.AgentInstance, client.Patch) {
		if spec.StorageClassName == "" {
			spec.StorageClassName = existing.Spec.StorageClassName
		}
		base := existing.DeepCopy()
		updated := existing.DeepCopy()
		if updated.Labels == nil {
			updated.Labels = map[string]string{}
		}
		maps.Copy(updated.Labels, instanceLabels(spec))
		if fallback {
			if updated.Annotations == nil {
				updated.Annotations = map[string]string{}
			}
			updated.Annotations[AnnotationEphemeralFallback] = "true"
		}
		if fenceSeq > 0 && spec.AttemptID != "" {
			if updated.Annotations == nil {
				updated.Annotations = map[string]string{}
			}
			updated.Annotations[AnnotationFenceSeq] = FormatFenceSeqAnnotation(fenceSeq, spec.AttemptID)
		} else {
			delete(updated.Annotations, AnnotationFenceSeq)
		}
		if spec.AllowCreateData != nil {
			if updated.Annotations == nil {
				updated.Annotations = map[string]string{}
			}
			if *spec.AllowCreateData {
				delete(updated.Annotations, legacyData)
			} else if existing.Spec.AllowCreateData == nil {
				updated.Annotations[legacyData] = "true"
			}
			updated.Annotations[protectedData] = "true"
			delete(updated.Annotations, initialDataAttempt)
		}
		updated.Spec = spec
		return updated, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
	}
	spec := desiredSpec
	var (
		updated *v1alpha1.AgentInstance
		err     error
	)
	for range 4 {
		needDryRun := (wantProtectedData && !k.crdSupportsData.Load()) ||
			(wantHostUsersDisabled && !k.crdSupportsHostUsers.Load())
		if needDryRun {
			dryUpdated, dryPatch := buildTarget(spec)
			if derr := k.c.Patch(ctx, dryUpdated, dryPatch, client.FieldOwner(FieldOwner), client.DryRunAll); derr != nil {
				if wantProtectedData && unknownDataField(derr) {
					return nil, errUpgradeDataCRD
				}
				if unknownSpecField(derr, "hostUsers") {
					return nil, fmt.Errorf("%w: %v", ErrUserNamespacesUnsupported, derr)
				}
				if k.stripUnknownOptionalSpecFields(ctx, nil, &spec, derr, instanceID) {
					continue
				}
				return dryUpdated, derr
			}
			if wantProtectedData && !sameDataSpec(dryUpdated.Spec, spec) {
				return nil, errUpgradeDataCRD
			}
			if wantHostUsersDisabled && (dryUpdated.Spec.HostUsers == nil || *dryUpdated.Spec.HostUsers) {
				return nil, ErrUserNamespacesUnsupported
			}
			if wantProtectedData {
				k.crdSupportsData.Store(true)
			}
			if wantHostUsersDisabled {
				k.crdSupportsHostUsers.Store(true)
			}
		}
		var patch client.Patch
		updated, patch = buildTarget(spec)
		err = k.c.Patch(ctx, updated, patch, client.FieldOwner(FieldOwner))
		if err == nil {
			if wantProtectedData && !sameDataSpec(updated.Spec, spec) {
				k.crdSupportsData.Store(false)
				return nil, errUpgradeDataCRD
			}
			if wantHostUsersDisabled && (updated.Spec.HostUsers == nil || *updated.Spec.HostUsers) {
				k.crdSupportsHostUsers.Store(false)
				revertBase := updated.DeepCopy()
				reverted := existing.DeepCopy()
				reverted.ResourceVersion = updated.ResourceVersion
				if rerr := k.c.Patch(ctx, reverted, client.MergeFromWithOptions(revertBase, client.MergeFromWithOptimisticLock{}), client.FieldOwner(FieldOwner)); rerr != nil {
					return nil, fmt.Errorf("%w (rollback failed: %v)", ErrUserNamespacesUnsupported, rerr)
				}
				return nil, ErrUserNamespacesUnsupported
			}
			if wantProtectedData {
				k.crdSupportsData.Store(true)
			}
			if wantHostUsersDisabled {
				k.crdSupportsHostUsers.Store(true)
			}
			return updated, nil
		}
		if !apierrors.IsConflict(err) && !apierrors.IsNotFound(err) {
			if wantProtectedData {
				k.crdSupportsData.Store(false)
			}
			if wantHostUsersDisabled {
				k.crdSupportsHostUsers.Store(false)
			}
		}
		if wantProtectedData && unknownDataField(err) {
			return nil, errUpgradeDataCRD
		}
		if wantHostUsersDisabled && unknownSpecField(err, "hostUsers") {
			return nil, fmt.Errorf("%w: %v", ErrUserNamespacesUnsupported, err)
		}
		if !k.stripUnknownOptionalSpecFields(ctx, nil, &spec, err, instanceID) {
			return updated, err
		}
	}
	return updated, err
}

func (k *Cluster) stripUnknownOptionalSpecFields(ctx context.Context, metaObj *v1alpha1.AgentInstance, spec *v1alpha1.AgentInstanceSpec, err error, instanceID string) bool {
	stripped := false
	if spec.BootstrapSecretName != "" && unknownSpecField(err, "bootstrapSecretName") {
		k.logger.WarnContext(ctx, "the AgentInstance CRD in this cluster predates spec.bootstrapSecretName; "+
			"apply the CRDs of the operator chart (or re-apply the RBAC manifest in API mode)", "instance_id", instanceID)
		spec.BootstrapSecretName = ""
		stripped = true
	}
	if spec.Ephemeral && unknownSpecField(err, "ephemeral") {
		k.logger.WarnContext(ctx, "the AgentInstance CRD in this cluster predates spec.ephemeral; "+
			"falling back to standard StatefulSet until CRDs are updated", "instance_id", instanceID)
		spec.Ephemeral = false
		if metaObj != nil {
			if metaObj.Annotations == nil {
				metaObj.Annotations = map[string]string{}
			}
			metaObj.Annotations[AnnotationEphemeralFallback] = "true"
			if metaObj.Labels == nil {
				metaObj.Labels = map[string]string{}
			}
			maps.Copy(metaObj.Labels, instanceLabels(*spec))
		}
		stripped = true
	}
	return stripped
}

func isAlreadyWithdrawnOrLatchedSameAttempt(existing *v1alpha1.AgentInstance, attemptID string) bool {
	if existing == nil || attemptID == "" {
		return false
	}
	if !existing.Spec.Running && existing.Spec.AttemptID == attemptID+WithdrawSuffix {
		return true
	}
	return existing.Spec.Running && existing.Spec.AttemptID == attemptID &&
		existing.Status.Phase == v1alpha1.PhaseFailed && existing.Status.ObservedAttemptID == attemptID &&
		strings.HasPrefix(existing.Status.Message, MessageUnschedulable)
}

func FormatFenceSeqAnnotation(fenceSeq uint64, attemptID string) string {
	if fenceSeq == 0 || attemptID == "" {
		return ""
	}
	return strconv.FormatUint(fenceSeq, 10) + "@" + attemptID
}

func FenceSeqForAttempt(ann map[string]string, currentAttemptID string) uint64 {
	return fenceSeqForAttempt(ann, currentAttemptID)
}

func fenceSeqForAttempt(ann map[string]string, currentAttemptID string) uint64 {
	if len(ann) == 0 || currentAttemptID == "" {
		return 0
	}
	raw := ann[AnnotationFenceSeq]
	if raw == "" {
		return 0
	}
	seqStr, boundAttempt, hasAt := strings.Cut(raw, "@")
	if !hasAt || boundAttempt != currentAttemptID {
		return 0
	}
	v, err := strconv.ParseUint(seqStr, 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func IsOlderSameOperation(incomingAttempt, existingAttempt string) bool {
	inOp, inSeq, inOK := parseAttemptSeq(incomingAttempt)
	curOp, curSeq, curOK := parseAttemptSeq(existingAttempt)
	return inOK && curOK && inOp == curOp && inSeq < curSeq
}

func (k *Cluster) checkEnsureTarget(existing *v1alpha1.AgentInstance, s EnsureSpec) (*v1alpha1.AgentInstance, bool, error) {
	k.rememberObject(existing, true)
	if IsSupersededAttempt(s.AttemptID, s.FenceSeq, existing.Spec.AttemptID, fenceSeqForAttempt(existing.Annotations, existing.Spec.AttemptID)) {
		return existing, true, fmt.Errorf("%w: %s superseded by %s", ErrAttemptSuperseded, s.AttemptID, existing.Spec.AttemptID)
	}
	if _, _, immErr := checkEphemeralImmutability(existing, s.Ephemeral); immErr != nil {
		return existing, true, immErr
	}
	if err := validateDataTransition(existing, s); err != nil {
		return nil, true, err
	}
	if isAlreadyWithdrawnOrLatchedSameAttempt(existing, s.AttemptID) {
		return existing, true, nil
	}
	return nil, false, nil
}

func IsSupersededAttempt(incomingAttempt string, incomingFenceSeq uint64, existingAttempt string, existingFenceSeq uint64) bool {
	if IsOlderSameOperation(incomingAttempt, existingAttempt) {
		return true
	}
	if incomingFenceSeq > 0 && existingFenceSeq > 0 {
		return incomingFenceSeq < existingFenceSeq
	}
	return IsSupersededSameOperation(incomingAttempt, existingAttempt)
}

func IsSupersededSameOperation(incomingAttempt, existingAttempt string) bool {
	inOp, inSeq, inOK := parseAttemptSeq(incomingAttempt)
	curOp, curSeq, curOK := parseAttemptSeq(existingAttempt)
	if !inOK || !curOK {
		return false
	}
	if inOp == curOp {
		return inSeq < curSeq
	}
	return ids.Valid(ids.Operation, inOp) && ids.Valid(ids.Operation, curOp) && inOp[:13] < curOp[:13]
}

func parseAttemptSeq(attemptID string) (string, int64, bool) {
	base := strings.TrimSuffix(attemptID, WithdrawSuffix)
	dot := strings.LastIndexByte(base, '.')
	if dot <= 0 || dot == len(base)-1 {
		return "", 0, false
	}
	seq, err := strconv.ParseInt(base[dot+1:], 10, 64)
	if err != nil || seq <= 0 {
		return "", 0, false
	}
	return base[:dot], seq, true
}

func unknownSpecField(err error, field string) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, ".spec."+field+": field not declared in schema") ||
		strings.Contains(msg, `unknown field "spec.`+field+`"`)
}

func (k *Cluster) runtimeClassFor(ctx context.Context, handler string) (string, error) {
	return RuntimeClassFor(ctx, k.c, handler)
}

func RuntimeClassFor(ctx context.Context, c client.Reader, handler string) (string, error) {
	if handler == "" || handler == "runc" {
		return "", nil
	}
	list := &nodev1.RuntimeClassList{}
	if err := c.List(ctx, list); err != nil {
		return "", fmt.Errorf("list runtime classes: %w", err)
	}
	handlers := make([]string, 0, len(list.Items))
	for _, rc := range list.Items {
		if rc.Handler == handler {
			return rc.Name, nil
		}
		handlers = append(handlers, rc.Handler)
	}
	// external: kata-deploy registers handler names such as kata-qemu and kata-clh, requiring prefix matching.
	if handler == domain.SandboxRuntimeFor("kata") {
		if h := domain.PreferredKataHandler(handlers); h != "" {
			for _, rc := range list.Items {
				if rc.Handler == h {
					return rc.Name, nil
				}
			}
		}
	}
	return "", fmt.Errorf("%w %q", ErrNoRuntimeClass, handler)
}

func (k *Cluster) Stop(ctx context.Context, instanceID, attemptID string, grace time.Duration) (*v1alpha1.AgentInstance, error) {
	return k.StopWithFence(ctx, instanceID, attemptID, "", 0, grace)
}

func (k *Cluster) StopWithExpectedRun(ctx context.Context, instanceID, attemptID, expectedRunOpID string, grace time.Duration) (*v1alpha1.AgentInstance, error) {
	return k.StopWithFence(ctx, instanceID, attemptID, expectedRunOpID, 0, grace)
}

func (k *Cluster) StopWithFence(ctx context.Context, instanceID, attemptID, expectedRunOpID string, fenceSeq uint64, grace time.Duration) (*v1alpha1.AgentInstance, error) {
	for {
		ai, err := k.findDirect(ctx, instanceID)
		if err != nil {
			if expectedRunOpID != "" && !errors.Is(err, ErrNotFound) {
				return nil, fmt.Errorf("%w: inspect instance %s before stop: %w", provider.ErrStopNotDispatched, instanceID, err)
			}
			return nil, err
		}
		var liveBase string
		if ai.Spec.AttemptID != "" {
			if b, _, hasSep := strings.Cut(ai.Spec.AttemptID, "."); hasSep {
				liveBase = b
			}
		}
		if expectedRunOpID != "" && ai.Spec.Running && liveBase != "" && liveBase != expectedRunOpID {
			return ai, fmt.Errorf("%w: instance %s is running %s (expected %s)", provider.ErrStaleStop, instanceID, liveBase, expectedRunOpID)
		}
		existingSeq := fenceSeqForAttempt(ai.Annotations, ai.Spec.AttemptID)
		targetsLiveRun := expectedRunOpID != "" && ai.Spec.Running && liveBase == expectedRunOpID
		var superseded bool
		switch {
		case IsOlderSameOperation(attemptID, ai.Spec.AttemptID):
			superseded = true
		case fenceSeq > 0 && existingSeq > 0:
			superseded = fenceSeq < existingSeq
		case targetsLiveRun:
			superseded = false
		default:
			superseded = IsSupersededSameOperation(attemptID, ai.Spec.AttemptID)
		}
		if superseded {
			if expectedRunOpID != "" {
				return ai, fmt.Errorf("%w: %s superseded by %s", provider.ErrStaleStop, attemptID, ai.Spec.AttemptID)
			}
			return ai, fmt.Errorf("%w: %s superseded by %s", ErrAttemptSuperseded, attemptID, ai.Spec.AttemptID)
		}
		patch := client.MergeFromWithOptions(ai.DeepCopy(), client.MergeFromWithOptimisticLock{})
		ai.Spec.Running, ai.Spec.AttemptID = false, attemptID
		if fenceSeq > 0 && attemptID != "" {
			if ai.Annotations == nil {
				ai.Annotations = map[string]string{}
			}
			ai.Annotations[AnnotationFenceSeq] = FormatFenceSeqAnnotation(fenceSeq, attemptID)
		} else {
			delete(ai.Annotations, AnnotationFenceSeq)
		}
		if err := k.c.Patch(ctx, ai, patch); err != nil {
			if apierrors.IsConflict(err) {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				continue
			}
			if apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("%w: %s", ErrNotFound, instanceID)
			}
			return nil, fmt.Errorf("stop %s: %w", ai.Name, err)
		}
		seconds := int64(grace / time.Second)
		if seconds <= 0 {
			seconds = 30
		}
		if seconds < int64(ai.Spec.StopGraceSeconds) || ai.Spec.StopGraceSeconds == 0 {
			if err := k.deleteStoppedPod(ctx, instanceID, ai.Namespace, ai.Name, ai.UID, seconds, attemptID); err != nil {
				return nil, err
			}
		}
		return ai, nil
	}
}

func (k *Cluster) WithdrawAttempt(ctx context.Context, instanceID, expectedAttemptID, resourceVersion, withdrawAttemptID string) (*v1alpha1.AgentInstance, bool, error) {
	for {
		ai, err := k.findDirect(ctx, instanceID)
		if err != nil {
			return nil, false, err
		}
		if !ai.Spec.Running && withdrawAttemptID != "" && ai.Spec.AttemptID == withdrawAttemptID {
			if err := k.deleteWithdrawPod(ctx, instanceID, ai.Namespace, ai.Name, ai.UID, ai.Spec.StopGraceSeconds, withdrawAttemptID); err != nil {
				return nil, true, err
			}
			return ai, false, nil
		}
		if ai.Spec.AttemptID != expectedAttemptID {
			return ai, false, nil
		}
		base := ai.DeepCopy()
		if resourceVersion != "" {
			base.ResourceVersion = resourceVersion
		}
		patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
		existingFenceSeq := fenceSeqForAttempt(ai.Annotations, ai.Spec.AttemptID)
		ai.Spec.Running, ai.Spec.AttemptID = false, withdrawAttemptID
		if existingFenceSeq > 0 && withdrawAttemptID != "" {
			if ai.Annotations == nil {
				ai.Annotations = map[string]string{}
			}
			ai.Annotations[AnnotationFenceSeq] = FormatFenceSeqAnnotation(existingFenceSeq, withdrawAttemptID)
		} else {
			delete(ai.Annotations, AnnotationFenceSeq)
		}
		if err := k.c.Patch(ctx, ai, patch); err != nil {
			if apierrors.IsConflict(err) {
				resourceVersion = ""
				continue
			}
			if apierrors.IsNotFound(err) {
				return nil, false, fmt.Errorf("%w: %s", ErrNotFound, instanceID)
			}
			return nil, false, fmt.Errorf("withdraw %s (%s): %w", ai.Name, expectedAttemptID, err)
		}
		if err := k.deleteWithdrawPod(ctx, instanceID, ai.Namespace, ai.Name, ai.UID, ai.Spec.StopGraceSeconds, withdrawAttemptID); err != nil {
			return nil, true, err
		}
		return ai, true, nil
	}
}

func (k *Cluster) deleteWithdrawPod(ctx context.Context, instanceID, namespace, name string, expectedCRUID types.UID, stopGraceSeconds int32, withdrawAttemptID string) error {
	seconds := int64(30)
	if stopGraceSeconds > 0 && int64(stopGraceSeconds) < seconds {
		seconds = int64(stopGraceSeconds)
	}
	return k.deleteStoppedPod(ctx, instanceID, namespace, name, expectedCRUID, seconds, withdrawAttemptID)
}

func (k *Cluster) deleteStoppedPod(ctx context.Context, instanceID, namespace, name string, expectedCRUID types.UID, graceSeconds int64, expectedStoppedAttemptID string) error {
	var initialUID types.UID
	pinned := false
	for {
		pod := &corev1.Pod{}
		if err := k.reader().Get(ctx, client.ObjectKey{Namespace: namespace, Name: name + "-0"}, pod); err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			return fmt.Errorf("get pod %s-0: %w", name, err)
		}
		if pod.DeletionTimestamp != nil {
			return nil
		}
		if !pinned {
			initialUID = pod.UID
			pinned = true
		} else if pod.UID != initialUID {
			return nil
		}

		liveAI, err := k.findDirect(ctx, instanceID)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if (expectedCRUID != "" && liveAI.UID != expectedCRUID) ||
			liveAI.Spec.Running || (expectedStoppedAttemptID != "" && liveAI.Spec.AttemptID != expectedStoppedAttemptID) {
			return nil
		}
		if liveAI.Spec.Ephemeral && !podOwnedBy(pod, liveAI) {
			return fmt.Errorf("ephemeral pod %s-0 is owned by another resource", name)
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
		target := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name + "-0"}}
		err = k.c.Delete(ctx, target, client.GracePeriodSeconds(graceSeconds), precond)
		if err == nil || apierrors.IsNotFound(err) {
			return nil
		}
		if apierrors.IsConflict(err) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		return fmt.Errorf("delete pod %s-0: %w", name, err)
	}
}

func (k *Cluster) Delete(ctx context.Context, instanceID, attemptID string) error {
	return k.DeleteWithFence(ctx, instanceID, attemptID, 0)
}

func (k *Cluster) DeleteWithFence(ctx context.Context, instanceID, attemptID string, fenceSeq uint64) error {
	return k.DeleteFor(ctx, "", "", instanceID, attemptID, fenceSeq)
}

func checkDelete(ctx context.Context, volumeReader client.Reader, ai *v1alpha1.AgentInstance, tenantID, projectID, instanceID, attemptID string, fenceSeq uint64) error {
	if tenantID != "" && (!isCanonicalObjectKey(ai) || ai.Spec.TenantID != tenantID || ai.Spec.ProjectID != projectID || ai.Spec.InstanceID != instanceID) {
		return errHomeMismatch
	}
	if IsSupersededAttempt(attemptID, fenceSeq, ai.Spec.AttemptID, fenceSeqForAttempt(ai.Annotations, ai.Spec.AttemptID)) {
		return fmt.Errorf("%w: %s superseded by %s", ErrAttemptSuperseded, attemptID, ai.Spec.AttemptID)
	}
	if volumeReader != nil && (ai.Spec.AllowCreateData != nil || ai.Status.HomePVCUID != "") {
		if _, err := readOwnedHome(ctx, volumeReader, ai); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func (k *Cluster) DeleteFor(ctx context.Context, tenantID, projectID, instanceID, attemptID string, fenceSeq uint64) error {
	var initialUID types.UID
	var volumeReader client.Reader
	if !k.tunnelOnly {
		volumeReader = k.reader()
	}
	var key client.ObjectKey
	if tenantID != "" || projectID != "" {
		var err error
		key, err = scopedInstanceKey(tenantID, projectID, instanceID)
		if err != nil {
			return err
		}
	}
	for {
		var err error
		ai := &v1alpha1.AgentInstance{}
		if key.Namespace != "" {
			err = k.reader().Get(ctx, key, ai)
		} else {
			ai, err = k.findDirect(ctx, instanceID)
		}
		if apierrors.IsNotFound(err) || errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if initialUID != "" && ai.UID != initialUID {
			return ErrAttemptSuperseded
		}
		initialUID = ai.UID
		if err := checkDelete(ctx, volumeReader, ai, tenantID, projectID, instanceID, attemptID, fenceSeq); err != nil {
			return err
		}
		precond := client.Preconditions{}
		if ai.UID != "" {
			uid := ai.UID
			precond.UID = &uid
		}
		if ai.ResourceVersion != "" {
			rv := ai.ResourceVersion
			precond.ResourceVersion = &rv
		}
		err = k.c.Delete(ctx, ai, client.PropagationPolicy(metav1.DeletePropagationForeground), precond)
		if err == nil || apierrors.IsNotFound(err) {
			return nil
		}
		if apierrors.IsConflict(err) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		return fmt.Errorf("delete %s: %w", ai.Name, err)
	}
}

func (k *Cluster) WaitResult(ctx context.Context, instanceID, attemptID string, progress func(*v1alpha1.AgentInstance)) (Result, error) {
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		ai, err := k.Find(ctx, instanceID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return Result{}, err
		}
		if ai != nil && ai.Spec.AttemptID == attemptID && ai.Status.ObservedAttemptID == attemptID && settled(ai.Spec, ai.Status.Phase) {
			return Result{Phase: ai.Status.Phase, Message: ai.Status.Message}, nil
		}
		if ai != nil && progress != nil && ai.Spec.AttemptID == attemptID {
			progress(ai)
		}
		select {
		case <-ctx.Done():
			return Result{}, ctx.Err()
		case <-t.C:
		}
	}
}

func waitStoppedSettled(ai *v1alpha1.AgentInstance, attemptID string) bool {
	if ai == nil {
		return false
	}
	matchesAttempt := ai.Spec.AttemptID == attemptID && ai.Status.ObservedAttemptID == attemptID
	if attemptID == "" {
		matchesAttempt = ai.Status.ObservedAttemptID == ai.Spec.AttemptID
	}
	return matchesAttempt && settled(ai.Spec, ai.Status.Phase)
}

func (k *Cluster) findCachedNoForget(ctx context.Context, instanceID string) (*v1alpha1.AgentInstance, error) {
	if entry, ok := k.cachedKey(instanceID); ok {
		ai := &v1alpha1.AgentInstance{}
		err := k.c.Get(ctx, entry.key, ai)
		if err == nil {
			if matchesInstanceIdentity(instanceID, ai) {
				return ai, nil
			}
		} else if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, instanceID)
		} else {
			return nil, fmt.Errorf("find %s: %w", instanceID, err)
		}
	}
	ai, err := findByLabel(ctx, k.c, instanceID)
	if err == nil {
		k.rememberObject(ai, false)
	}
	return ai, err
}

func (k *Cluster) WaitStopped(ctx context.Context, instanceID, attemptID string) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	delay := k.pollInitial()
	maxDelay := k.pollMax()
	directInterval := k.directFallback()
	lastDirect := time.Now()
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		needDirect := k.apiReader == nil || time.Since(lastDirect) >= directInterval
		if !needDirect {
			cached, err := k.findCachedNoForget(ctx, instanceID)
			switch {
			case errors.Is(err, ErrNotFound):
				needDirect = true
			case err != nil:
				return Result{}, err
			case waitStoppedSettled(cached, attemptID):
				needDirect = true
			}
		}
		if needDirect {
			lastDirect = time.Now()
			ai, err := k.findDirect(ctx, instanceID)
			if errors.Is(err, ErrNotFound) {
				return Result{Phase: v1alpha1.PhaseStopped}, nil
			}
			if err != nil {
				return Result{}, err
			}
			if waitStoppedSettled(ai, attemptID) {
				return Result{Phase: ai.Status.Phase, Message: ai.Status.Message}, nil
			}
		}
		if timer == nil {
			timer = time.NewTimer(delay)
		} else {
			timer.Reset(delay)
		}
		delay = nextWaitBackoff(delay, maxDelay)
		select {
		case <-ctx.Done():
			return Result{}, ctx.Err()
		case <-timer.C:
		}
	}
}

func scopedInstanceKey(tenantID, projectID, instanceID string) (client.ObjectKey, error) {
	ns, err := NamespaceName(tenantID, projectID)
	if err != nil {
		return client.ObjectKey{}, err
	}
	name, err := InstanceName(instanceID)
	return client.ObjectKey{Namespace: ns, Name: name}, err
}

func (k *Cluster) WaitGone(ctx context.Context, instanceID string) error {
	_, err := k.WaitGoneFor(ctx, "", "", instanceID)
	return err
}

func (k *Cluster) cachedResourcesPresent(ctx context.Context, instanceID string, lastKey *types.NamespacedName) (bool, error) {
	if lastKey.Namespace != "" && lastKey.Name != "" {
		ai := &v1alpha1.AgentInstance{}
		if err := k.c.Get(ctx, *lastKey, ai); err == nil {
			return true, nil
		} else if !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("get %s: %w", instanceID, err)
		}
	} else {
		ai, err := k.findCachedNoForget(ctx, instanceID)
		if err == nil && ai != nil {
			if isCanonicalObjectKey(ai) {
				*lastKey = client.ObjectKeyFromObject(ai)
			}
			return true, nil
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			return false, err
		}
	}
	listOpts := []client.ListOption{client.MatchingLabels{LabelInstance: instanceID}}
	if lastKey.Namespace != "" {
		listOpts = append(listOpts, client.InNamespace(lastKey.Namespace))
	}
	if lastKey.Namespace != "" && lastKey.Name != "" {
		if err := k.c.Get(ctx, client.ObjectKey{Namespace: lastKey.Namespace, Name: lastKey.Name + "-0"}, &corev1.Pod{}); err == nil {
			return true, nil
		} else if !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("check cached pod %s-0 gone: %w", lastKey.Name, err)
		}
	}
	pods := &corev1.PodList{}
	if err := k.c.List(ctx, pods, listOpts...); err != nil {
		return false, fmt.Errorf("check cached pods gone for %s: %w", instanceID, err)
	}
	if len(pods.Items) > 0 {
		return true, nil
	}
	if k.tunnelOnly {
		return false, nil
	}
	if lastKey.Namespace != "" && lastKey.Name != "" {
		if err := k.c.Get(ctx, *lastKey, &appsv1.StatefulSet{}); err == nil {
			return true, nil
		} else if !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("check cached statefulset %s gone: %w", *lastKey, err)
		}
	}
	sets := &appsv1.StatefulSetList{}
	if err := k.c.List(ctx, sets, listOpts...); err != nil {
		return false, fmt.Errorf("check cached statefulsets gone for %s: %w", instanceID, err)
	}
	if len(sets.Items) > 0 {
		return true, nil
	}
	if lastKey.Namespace != "" && lastKey.Name != "" {
		if err := k.c.Get(ctx, client.ObjectKey{Namespace: lastKey.Namespace, Name: lastKey.Name + "-home"}, &corev1.PersistentVolumeClaim{}); err == nil {
			return true, nil
		} else if !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("check cached pvc %s-home gone: %w", lastKey.Name, err)
		}
	}
	pvcs := &corev1.PersistentVolumeClaimList{}
	if err := k.c.List(ctx, pvcs, listOpts...); err != nil {
		return false, fmt.Errorf("check cached pvcs gone for %s: %w", instanceID, err)
	}
	return len(pvcs.Items) > 0, nil
}

func (k *Cluster) WaitGoneFor(ctx context.Context, tenantID, projectID, instanceID string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var lastKey types.NamespacedName
	if tenantID != "" || projectID != "" {
		key, err := scopedInstanceKey(tenantID, projectID, instanceID)
		if err != nil {
			return false, err
		}
		lastKey = key
	} else if entry, ok := k.cachedKey(instanceID); ok && entry.authoritative {
		lastKey = entry.key
	}
	delay := k.pollInitial()
	maxDelay := k.pollMax()
	directInterval := k.directFallback()
	lastDirect := time.Now()
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		needDirect := k.apiReader == nil || time.Since(lastDirect) >= directInterval
		if !needDirect {
			present, cerr := k.cachedResourcesPresent(ctx, instanceID, &lastKey)
			if cerr != nil {
				return false, cerr
			}
			if !present {
				needDirect = true
			}
		}
		if needDirect {
			lastDirect = time.Now()
			var (
				ai            *v1alpha1.AgentInstance
				err           error
				crAlreadyGone bool
			)
			if lastKey.Namespace != "" && lastKey.Name != "" {
				got := &v1alpha1.AgentInstance{}
				gerr := k.reader().Get(ctx, lastKey, got)
				switch {
				case gerr == nil:
					ai = got
				case apierrors.IsNotFound(gerr):
					if entry, ok := k.cachedKey(instanceID); ok {
						k.forgetKeyIf(instanceID, entry)
					}
					err = ErrNotFound
					crAlreadyGone = true
				default:
					err = fmt.Errorf("get %s: %w", instanceID, gerr)
				}
			} else {
				ai, err = k.findDirect(ctx, instanceID)
			}
			switch {
			case err == nil && ai != nil:
				if lastKey.Namespace == "" && isCanonicalObjectKey(ai) {
					lastKey = client.ObjectKeyFromObject(ai)
				}
			case errors.Is(err, ErrNotFound):
				gone, verified, depErr := k.verifyDependentsGone(ctx, instanceID, lastKey, true, crAlreadyGone)
				if depErr != nil {
					return false, depErr
				}
				if gone {
					if k.tunnelOnly {
						return false, nil
					}
					return verified, nil
				}
			case err != nil:
				return false, err
			}
		}
		if timer == nil {
			timer = time.NewTimer(delay)
		} else {
			timer.Reset(delay)
		}
		delay = nextWaitBackoff(delay, maxDelay)
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-timer.C:
		}
	}
}

func VerifyInstanceAbsent(ctx context.Context, c client.Client, tenantID, projectID, instanceID string) (bool, error) {
	if c == nil || tenantID == "" || projectID == "" || instanceID == "" {
		return false, nil
	}
	key, err := scopedInstanceKey(tenantID, projectID, instanceID)
	if err != nil {
		return false, err
	}
	cluster := NewCluster(c)
	if err := cluster.reader().Get(ctx, key, &v1alpha1.AgentInstance{}); err == nil {
		return false, nil
	} else if !apierrors.IsNotFound(err) {
		return false, err
	}
	gone, verified, err := cluster.verifyDependentsGone(ctx, instanceID, key, true, true)
	if err != nil {
		return false, err
	}
	return gone && verified, nil
}

func (k *Cluster) HasInstanceResources(ctx context.Context, instanceID string) (bool, error) {
	var key types.NamespacedName
	if entry, ok := k.cachedKey(instanceID); ok && entry.authoritative {
		key = entry.key
	}
	gone, _, err := k.verifyDependentsGone(ctx, instanceID, key, false, false)
	if err != nil {
		return false, err
	}
	return !gone, nil
}

func (k *Cluster) ListResidualInstanceIDs(ctx context.Context) ([]string, error) {
	seen := map[string]struct{}{}
	pods := &corev1.PodList{}
	if err := k.c.List(ctx, pods, client.MatchingLabels{LabelManagedBy: ManagedBy}); err != nil {
		return nil, fmt.Errorf("list managed pods: %w", err)
	}
	for i := range pods.Items {
		if id := pods.Items[i].Labels[LabelInstance]; id != "" {
			seen[id] = struct{}{}
		}
	}
	if !k.tunnelOnly {
		sets := &appsv1.StatefulSetList{}
		if err := k.c.List(ctx, sets, client.MatchingLabels{LabelManagedBy: ManagedBy}); err != nil {
			return nil, fmt.Errorf("list managed statefulsets: %w", err)
		}
		for i := range sets.Items {
			if id := sets.Items[i].Labels[LabelInstance]; id != "" {
				seen[id] = struct{}{}
			}
		}
		pvcs := &corev1.PersistentVolumeClaimList{}
		if err := k.c.List(ctx, pvcs, client.MatchingLabels{LabelManagedBy: ManagedBy}); err != nil {
			return nil, fmt.Errorf("list managed pvcs: %w", err)
		}
		for i := range pvcs.Items {
			if id := pvcs.Items[i].Labels[LabelInstance]; id != "" {
				seen[id] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	slices.Sort(out)
	return out, nil
}

func (k *Cluster) verifyDependentsGone(ctx context.Context, instanceID string, key types.NamespacedName, cleanup, crAlreadyGone bool) (gone bool, verified bool, err error) {
	listOpts := []client.ListOption{client.MatchingLabels{LabelInstance: instanceID}}
	if key.Namespace != "" {
		listOpts = append(listOpts, client.InNamespace(key.Namespace))
	}
	if key.Namespace != "" && key.Name != "" {
		if !crAlreadyGone {
			ai := &v1alpha1.AgentInstance{}
			if gerr := k.reader().Get(ctx, key, ai); gerr == nil {
				return false, false, nil
			} else if !apierrors.IsNotFound(gerr) {
				return false, false, fmt.Errorf("check agent instance %s/%s gone: %w", key.Namespace, key.Name, gerr)
			}
		}
		pod := &corev1.Pod{}
		if gerr := k.reader().Get(ctx, client.ObjectKey{Namespace: key.Namespace, Name: key.Name + "-0"}, pod); gerr == nil {
			return false, false, nil
		} else if !apierrors.IsNotFound(gerr) {
			return false, false, fmt.Errorf("check pod %s-0 gone: %w", key.Name, gerr)
		}
	}
	pods := &corev1.PodList{}
	if lerr := k.reader().List(ctx, pods, listOpts...); lerr != nil {
		return false, false, fmt.Errorf("check pods gone for %s: %w", instanceID, lerr)
	}
	if len(pods.Items) > 0 {
		return false, false, nil
	}
	if k.tunnelOnly {
		return true, false, nil
	}
	sets := &appsv1.StatefulSetList{}
	if err := k.reader().List(ctx, sets, listOpts...); err != nil {
		return false, false, fmt.Errorf("check statefulsets gone for %s: %w", instanceID, err)
	}
	if len(sets.Items) > 0 {
		return false, false, nil
	}
	if key.Namespace != "" && key.Name != "" {
		if err := k.reader().Get(ctx, key, &appsv1.StatefulSet{}); err == nil {
			return false, false, nil
		} else if !apierrors.IsNotFound(err) {
			return false, false, fmt.Errorf("check statefulset %s gone: %w", key, err)
		}
		pvc := &corev1.PersistentVolumeClaim{}
		if gerr := k.reader().Get(ctx, client.ObjectKey{Namespace: key.Namespace, Name: key.Name + "-home"}, pvc); gerr == nil {
			return false, false, nil
		} else if !apierrors.IsNotFound(gerr) {
			return false, false, fmt.Errorf("check pvc %s-home gone: %w", key.Name, gerr)
		}
	}
	pvcs := &corev1.PersistentVolumeClaimList{}
	if lerr := k.reader().List(ctx, pvcs, listOpts...); lerr != nil {
		return false, false, fmt.Errorf("check pvcs gone for %s: %w", instanceID, lerr)
	}
	if len(pvcs.Items) > 0 {
		return false, false, nil
	}
	if key.Namespace == "" {
		return true, false, nil
	}
	secName, err := BootstrapSecretName(instanceID)
	if err != nil {
		return true, false, nil
	}
	probe := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: secName}}
	perr := k.c.Patch(ctx, probe, client.RawPatch(types.MergePatchType, []byte("{}")))
	if apierrors.IsNotFound(perr) {
		return true, true, nil
	}
	if perr != nil {
		return false, false, fmt.Errorf("verify bootstrap secret %s/%s absent: %w", key.Namespace, secName, perr)
	}
	if !matchesBootstrapSecret(probe, key.Namespace, instanceID) || probe.ResourceVersion == "" {
		return false, false, fmt.Errorf("cannot verify ownership of bootstrap secret %s/%s", key.Namespace, secName)
	}
	if len(probe.OwnerReferences) > 0 {
		return false, false, nil
	}
	if !cleanup {
		return len(probe.Data) == 0, false, nil
	}
	if err := k.reader().Get(ctx, key, &v1alpha1.AgentInstance{}); !apierrors.IsNotFound(err) {
		return false, false, err
	}
	wiped := probe.DeepCopy()
	wiped.Data = nil
	wiped.StringData = nil
	patch := client.MergeFromWithOptions(probe, client.MergeFromWithOptimisticLock{})
	if werr := k.c.Patch(ctx, wiped, patch, client.FieldOwner(BootstrapFieldOwner)); werr != nil {
		if apierrors.IsNotFound(werr) {
			return true, true, nil
		}
		return false, false, fmt.Errorf("wipe orphan bootstrap secret %s/%s: %w", key.Namespace, secName, werr)
	}
	if len(wiped.Data) != 0 {
		return false, false, nil
	}
	return true, true, nil
}

func (k *Cluster) Find(ctx context.Context, instanceID string) (*v1alpha1.AgentInstance, error) {
	if entry, ok := k.cachedKey(instanceID); ok {
		ai := &v1alpha1.AgentInstance{}
		err := k.c.Get(ctx, entry.key, ai)
		if err == nil {
			if matchesInstanceIdentity(instanceID, ai) {
				return ai, nil
			}
			k.forgetKeyIf(instanceID, entry)
		} else if apierrors.IsNotFound(err) {
			k.forgetKeyIf(instanceID, entry)
		} else {
			return nil, fmt.Errorf("find %s: %w", instanceID, err)
		}
	}
	ai, err := findByLabel(ctx, k.c, instanceID)
	if err == nil {
		k.rememberObject(ai, k.apiReader == nil)
	}
	return ai, err
}

func (k *Cluster) FindDirect(ctx context.Context, instanceID string) (*v1alpha1.AgentInstance, error) {
	return k.findDirect(ctx, instanceID)
}

func (k *Cluster) findDirect(ctx context.Context, instanceID string) (*v1alpha1.AgentInstance, error) {
	if entry, ok := k.cachedKey(instanceID); ok {
		ai, done, err := k.getDirectByKey(ctx, instanceID, entry)
		if done {
			return ai, err
		}
	}
	if k.apiReader != nil && k.c != nil {
		if cached, err := findByLabel(ctx, k.c, instanceID); err == nil && matchesInstanceIdentity(instanceID, cached) {
			k.rememberObject(cached, false)
			entry, ok := k.cachedKey(instanceID)
			if !ok {
				entry = cachedInstanceKey{key: client.ObjectKeyFromObject(cached), authoritative: false}
			}
			entry.authoritative = false
			ai, done, gerr := k.getDirectByKey(ctx, instanceID, entry)
			if done {
				return ai, gerr
			}
		}
	}
	ai, err := findByLabel(ctx, k.reader(), instanceID)
	if err == nil {
		k.rememberObject(ai, true)
	}
	return ai, err
}

func (k *Cluster) getDirectByKey(ctx context.Context, instanceID string, entry cachedInstanceKey) (*v1alpha1.AgentInstance, bool, error) {
	ai := &v1alpha1.AgentInstance{}
	err := k.reader().Get(ctx, entry.key, ai)
	if err == nil {
		if matchesInstanceIdentity(instanceID, ai) {
			k.rememberObject(ai, true)
			return ai, true, nil
		}
		k.forgetKeyIf(instanceID, entry)
		return nil, false, nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, true, fmt.Errorf("get %s: %w", instanceID, err)
	}
	removed := k.forgetKeyIf(instanceID, entry)
	if entry.authoritative && removed {
		return nil, true, fmt.Errorf("%w: %s", ErrNotFound, instanceID)
	}
	return nil, false, nil
}

func findByLabel(ctx context.Context, r client.Reader, instanceID string) (*v1alpha1.AgentInstance, error) {
	list := &v1alpha1.AgentInstanceList{}
	if err := r.List(ctx, list, client.MatchingLabels{LabelInstance: instanceID}); err != nil {
		return nil, fmt.Errorf("find %s: %w", instanceID, err)
	}
	var match *v1alpha1.AgentInstance
	for i := range list.Items {
		if !matchesInstanceIdentity(instanceID, &list.Items[i]) {
			continue
		}
		if match != nil {
			return nil, fmt.Errorf("multiple agent instances match %s", instanceID)
		}
		match = &list.Items[i]
	}
	if match == nil {
		if len(list.Items) > 0 {
			return nil, fmt.Errorf("agent instance identity mismatch for %s", instanceID)
		}
		return nil, fmt.Errorf("%w: %s", ErrNotFound, instanceID)
	}
	return match, nil
}

func (k *Cluster) List(ctx context.Context) ([]v1alpha1.AgentInstance, error) {
	list := &v1alpha1.AgentInstanceList{}
	if err := k.c.List(ctx, list, client.MatchingLabels{LabelManagedBy: ManagedBy}); err != nil {
		return nil, fmt.Errorf("list agent instances: %w", err)
	}
	direct := k.apiReader == nil
	for i := range list.Items {
		k.rememberObject(&list.Items[i], direct)
	}
	return list.Items, nil
}

func (k *Cluster) Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
	ai, err := k.Find(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	pod := &corev1.Pod{}
	if err := k.c.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-0"}, pod); err != nil {
		return nil, fmt.Errorf("instance %s has no pod: %w", instanceID, err)
	}
	if pod.Status.Phase != corev1.PodRunning || pod.Status.PodIP == "" {
		return nil, fmt.Errorf("instance %s is not running", instanceID)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", net.JoinHostPort(pod.Status.PodIP, strconv.FormatUint(uint64(port), 10)))
}
