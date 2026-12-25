package k8s

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func ClientScheme() (*runtime.Scheme, error) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, err
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	return scheme, nil
}

func WriteBootstrapSecretForAttempt(ctx context.Context, c client.Client, tenantID, projectID, instanceID, attemptID string, env map[string]string) error {
	return WriteBootstrapSecretForAttemptWithFence(ctx, c, tenantID, projectID, instanceID, attemptID, 0, env)
}

func WriteBootstrapSecretForAttemptWithFence(ctx context.Context, c client.Client, tenantID, projectID, instanceID, attemptID string, fenceSeq uint64, env map[string]string) error {
	return writeBootstrapSecretForAttemptWithFence(ctx, c, tenantID, projectID, instanceID, attemptID, fenceSeq, env, nil)
}

func writeBootstrapSecretForAttemptWithFence(ctx context.Context, c client.Client, tenantID, projectID, instanceID, attemptID string, fenceSeq uint64, env map[string]string, wantEphemeral *bool) error {
	ns, err := RenderNamespace(tenantID, projectID, NamespaceQuota{})
	if err != nil {
		return err
	}
	if err := clearSupersededLegacyBootstrapEnv(ctx, c, ns.Namespace.Name, instanceID, attemptID, fenceSeq, wantEphemeral); err != nil {
		return err
	}
	if err := Apply(ctx, c, ns.Namespace); err != nil {
		return fmt.Errorf("apply namespace %s: %w", ns.Namespace.Name, err)
	}
	return applyBootstrapSecretForAttemptWithOwnerAndFence(ctx, c, c, tenantID, projectID, instanceID, attemptID, fenceSeq, env, nil, nil, wantEphemeral)
}

func clearSupersededLegacyBootstrapEnv(ctx context.Context, c client.Client, namespace, instanceID, attemptID string, fenceSeq uint64, wantEphemeral *bool) error {
	instName, err := InstanceName(instanceID)
	if err != nil {
		return err
	}
	for {
		existing := &v1alpha1.AgentInstance{}
		if err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: instName}, existing); err != nil {
			if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
				return nil
			}
			return fmt.Errorf("get agent instance %s: %w", instName, err)
		}
		if attemptID != "" && IsSupersededAttempt(attemptID, fenceSeq, existing.Spec.AttemptID, fenceSeqForAttempt(existing.Annotations, existing.Spec.AttemptID)) {
			return fmt.Errorf("%w: %s superseded by %s", ErrAttemptSuperseded, attemptID, existing.Spec.AttemptID)
		}
		if wantEphemeral != nil {
			if _, _, immErr := checkEphemeralImmutability(existing, *wantEphemeral); immErr != nil {
				return immErr
			}
		}
		if len(existing.Spec.BootstrapEnv) == 0 || (attemptID != "" && existing.Spec.AttemptID == attemptID) {
			return nil
		}
		base := existing.DeepCopy()
		updated := existing.DeepCopy()
		updated.Spec.BootstrapEnv = nil
		if err := c.Patch(ctx, updated, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}), client.FieldOwner(FieldOwner)); err != nil {
			if apierrors.IsConflict(err) {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				continue
			}
			if apierrors.IsNotFound(err) {
				return nil
			}
			return fmt.Errorf("clear legacy bootstrap env on %s: %w", instName, err)
		}
		return nil
	}
}

func checkInstanceAttemptNotSuperseded(ctx context.Context, r client.Reader, namespace, instanceID, attemptID string, fenceSeq uint64, wantEphemeral *bool) error {
	if attemptID == "" && wantEphemeral == nil {
		return nil
	}
	instName, err := InstanceName(instanceID)
	if err != nil {
		return err
	}
	existing := &v1alpha1.AgentInstance{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: instName}, existing); err != nil {
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return nil
		}
		return fmt.Errorf("get agent instance %s: %w", instName, err)
	}
	if attemptID != "" && IsSupersededAttempt(attemptID, fenceSeq, existing.Spec.AttemptID, fenceSeqForAttempt(existing.Annotations, existing.Spec.AttemptID)) {
		return fmt.Errorf("%w: %s superseded by %s", ErrAttemptSuperseded, attemptID, existing.Spec.AttemptID)
	}
	if wantEphemeral != nil {
		if _, _, immErr := checkEphemeralImmutability(existing, *wantEphemeral); immErr != nil {
			return immErr
		}
	}
	return nil
}

func matchesBootstrapSecret(sec *corev1.Secret, namespace, instanceID string) bool {
	ns, err := NamespaceName(sec.Labels[LabelTenant], sec.Labels[LabelProject])
	return err == nil && ns == namespace && sec.Namespace == namespace &&
		sec.Labels[LabelManagedBy] == ManagedBy && sec.Labels[LabelInstance] == instanceID &&
		(sec.Type == "" || sec.Type == corev1.SecretTypeOpaque)
}

func attachBootstrapSecretOwner(ctx context.Context, c client.Client, reader client.Reader, ai *v1alpha1.AgentInstance, owner metav1.OwnerReference, mustExist bool) error {
	name, err := BootstrapSecretName(ai.Spec.InstanceID)
	if err != nil {
		return err
	}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ai.Namespace, Name: name}}
	if err := c.Patch(ctx, sec, client.RawPatch(types.MergePatchType, []byte("{}"))); err != nil {
		if apierrors.IsNotFound(err) && !mustExist {
			return nil
		}
		return fmt.Errorf("probe bootstrap secret %s: %w", name, err)
	}
	if !matchesBootstrapSecret(sec, ai.Namespace, ai.Spec.InstanceID) || sec.ResourceVersion == "" || sec.DeletionTimestamp != nil {
		return fmt.Errorf("cannot verify ownership of bootstrap secret %s", name)
	}
	if len(sec.OwnerReferences) > 0 {
		if len(sec.OwnerReferences) == 1 && hasInstanceController(sec, ai) {
			return nil
		}
		return fmt.Errorf("bootstrap secret %s has a different owner", name)
	}
	live := &v1alpha1.AgentInstance{}
	if err := reader.Get(ctx, client.ObjectKeyFromObject(ai), live); err != nil {
		return err
	}
	if live.UID != owner.UID || live.Spec.AttemptID != ai.Spec.AttemptID || live.DeletionTimestamp != nil {
		return ErrAttemptSuperseded
	}
	base := sec.DeepCopy()
	sec.OwnerReferences = []metav1.OwnerReference{owner}
	return c.Patch(ctx, sec, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}), client.FieldOwner(BootstrapFieldOwner))
}

func applyBootstrapSecretForAttemptWithOwner(
	ctx context.Context,
	c client.Client,
	r client.Reader,
	tenantID, projectID, instanceID, attemptID string,
	env map[string]string,
	owner *metav1.OwnerReference,
	guard func(ctx context.Context, current *corev1.Secret) error,
) error {
	return applyBootstrapSecretForAttemptWithOwnerAndFence(ctx, c, r, tenantID, projectID, instanceID, attemptID, 0, env, owner, guard, nil)
}

func applyBootstrapSecretForAttemptWithOwnerAndFence(
	ctx context.Context,
	c client.Client,
	r client.Reader,
	tenantID, projectID, instanceID, attemptID string,
	fenceSeq uint64,
	env map[string]string,
	owner *metav1.OwnerReference,
	guard func(ctx context.Context, current *corev1.Secret) error,
	wantEphemeral *bool,
) error {
	if r == nil {
		r = c
	}
	desired, err := RenderBootstrapSecretForAttempt(tenantID, projectID, instanceID, attemptID, env)
	if err != nil {
		return err
	}
	if fenceSeq > 0 && attemptID != "" {
		if desired.Annotations == nil {
			desired.Annotations = map[string]string{}
		}
		desired.Annotations[AnnotationFenceSeq] = FormatFenceSeqAnnotation(fenceSeq, attemptID)
	}
	if owner != nil {
		desired.SetOwnerReferences([]metav1.OwnerReference{*owner})
	}
	for {
		if err := checkInstanceAttemptNotSuperseded(ctx, r, desired.Namespace, instanceID, attemptID, fenceSeq, wantEphemeral); err != nil {
			return err
		}
		if guard != nil {
			if err := guard(ctx, nil); err != nil {
				return err
			}
		}
		toCreate := desired.DeepCopy()
		createErr := c.Create(ctx, toCreate, client.FieldOwner(BootstrapFieldOwner))
		if createErr == nil {
			return nil
		}
		if !apierrors.IsAlreadyExists(createErr) {
			return fmt.Errorf("create bootstrap secret %s/%s: %w", desired.Namespace, desired.Name, createErr)
		}

		current := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: desired.Namespace, Name: desired.Name}}
		if err := c.Patch(ctx, current, client.RawPatch(types.MergePatchType, []byte("{}"))); err != nil {
			if apierrors.IsNotFound(err) {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				continue
			}
			return fmt.Errorf("probe bootstrap secret %s/%s: %w", desired.Namespace, desired.Name, err)
		}
		if !matchesBootstrapSecret(current, desired.Namespace, instanceID) || current.DeletionTimestamp != nil {
			return fmt.Errorf("cannot verify ownership of bootstrap secret %s", desired.Name)
		}
		if len(current.OwnerReferences) > 0 {
			key, err := scopedInstanceKey(tenantID, projectID, instanceID)
			if err != nil {
				return err
			}
			ai := &v1alpha1.AgentInstance{}
			if err := r.Get(ctx, key, ai); err != nil {
				return err
			}
			if len(current.OwnerReferences) != 1 || !hasInstanceController(current, ai) || ai.DeletionTimestamp != nil || owner != nil && owner.UID != ai.UID {
				return ErrAttemptSuperseded
			}
		}
		existingAttempt := current.Annotations[AnnotationBootstrapAttempt]
		curFenceSeq := fenceSeqForAttempt(current.Annotations, existingAttempt)
		if IsSupersededAttempt(attemptID, fenceSeq, existingAttempt, curFenceSeq) {
			return fmt.Errorf("%w: bootstrap secret %s superseded by %s", ErrAttemptSuperseded, attemptID, existingAttempt)
		}
		if err := checkInstanceAttemptNotSuperseded(ctx, r, desired.Namespace, instanceID, attemptID, fenceSeq, wantEphemeral); err != nil {
			return err
		}
		if guard != nil {
			if err := guard(ctx, current); err != nil {
				return err
			}
		}
		if owner == nil && attemptID != "" && current.Annotations[AnnotationBootstrapAttempt] == attemptID &&
			(fenceSeq == 0 || curFenceSeq >= fenceSeq) &&
			maps.EqualFunc(current.Data, desired.Data, bytes.Equal) {
			return nil
		}

		base := current.DeepCopy()
		updated := current.DeepCopy()
		if updated.Labels == nil {
			updated.Labels = map[string]string{}
		}
		maps.Copy(updated.Labels, desired.Labels)
		if attemptID != "" {
			if updated.Annotations == nil {
				updated.Annotations = map[string]string{}
			}
			updated.Annotations[AnnotationBootstrapAttempt] = attemptID
			if fenceSeq > 0 {
				updated.Annotations[AnnotationFenceSeq] = FormatFenceSeqAnnotation(fenceSeq, attemptID)
			} else {
				delete(updated.Annotations, AnnotationFenceSeq)
			}
		}
		if owner != nil {
			updated.SetOwnerReferences([]metav1.OwnerReference{*owner})
		}
		updated.Data = maps.Clone(desired.Data)
		patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
		if err := c.Patch(ctx, updated, patch, client.FieldOwner(BootstrapFieldOwner)); err != nil {
			if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				continue
			}
			return fmt.Errorf("patch bootstrap secret %s/%s: %w", desired.Namespace, desired.Name, err)
		}
		return nil
	}
}

const bootstrapWriteTimeout = 30 * time.Second

type NodeProvider interface {
	Ensure(ctx context.Context, r provider.EnsureRequest) error
	Stop(ctx context.Context, r provider.StopRequest) error
	Delete(ctx context.Context, r provider.DeleteRequest) error
	Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error)
	Capabilities() provider.Capabilities
}

type APIBootstrap struct {
	NodeProvider
	Client func(ctx context.Context, tenantID, targetID string) (client.Client, error)
}

func (p *APIBootstrap) Ensure(ctx context.Context, r provider.EnsureRequest) error {
	if err := p.prepareEnsure(ctx, &r); err != nil {
		if r.DataProtection {
			return fmt.Errorf("%w: %w", tunnel.ErrExplicitRejection, err)
		}
		return err
	}
	return p.NodeProvider.Ensure(ctx, r)
}

func (p *APIBootstrap) prepareEnsure(ctx context.Context, r *provider.EnsureRequest) error {
	if p.Client != nil && r.Instance.TargetID != "" {
		c, err := p.Client(ctx, r.Instance.TenantID, r.Instance.TargetID)
		if err != nil {
			return fmt.Errorf("kubernetes api client for target %s: %w", r.Instance.TargetID, err)
		}
		if c != nil {
			wantEphemeral := r.Instance.DataClass == domain.DataClassEphemeral
			wctx, cancel := context.WithTimeout(ctx, bootstrapWriteTimeout)
			if r.InPlaceIdentityRepair {
				cancel()
				return provider.ErrDataProtectionUnsupported
			}
			if r.DataProtection {
				err = preflightAPIHome(wctx, c, *r)
			}
			if err == nil {
				err = writeBootstrapSecretForAttemptWithFence(wctx, c, r.Instance.TenantID, r.Instance.ProjectID, r.Instance.ID, r.AttemptID, r.FenceSeq, r.Env, &wantEphemeral)
			}
			cancel()
			if err != nil {
				return err
			}
			r.Env = nil
		}
	}
	return nil
}

func (p *APIBootstrap) Delete(ctx context.Context, r provider.DeleteRequest) error {
	if r.KeepData {
		return provider.ErrDataNotProtected
	}
	inst := r.Instance
	if p.Client != nil && inst.TargetID != "" {
		c, err := p.Client(ctx, inst.TenantID, inst.TargetID)
		if err != nil {
			return fmt.Errorf("kubernetes api client for target %s: %w", inst.TargetID, err)
		}
		if c != nil {
			key, err := scopedInstanceKey(inst.TenantID, inst.ProjectID, inst.ID)
			if err != nil {
				return err
			}
			ai := &v1alpha1.AgentInstance{}
			if err := c.Get(ctx, key, ai); err == nil {
				if err := checkDelete(ctx, c, ai, inst.TenantID, inst.ProjectID, inst.ID, r.AttemptID, r.FenceSeq); err != nil {
					return err
				}
			} else if !apierrors.IsNotFound(err) {
				return err
			}
		}
	}
	return p.NodeProvider.Delete(ctx, r)
}
