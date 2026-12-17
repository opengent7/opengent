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
)

// 引导令牌仅写入引导 Secret（先于 AgentInstance 写入），防止只读 CR 的集群用户抢先兑换。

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

// 按尝试序号受保护写入引导 Secret；若 CR 残留旧 spec.bootstrapEnv 先乐观锁清空，阻断滞后调和器回写旧凭据。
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

// 仅依赖 secrets [create,patch]（无 get）：首次严格 Create，已存在时以空 MergePatch 取实时 RV 与注解，
// 核对实时 AgentInstance 与 guard 未被接管后再带 RV 乐观锁更新。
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

// 模式 B 集群在经隧道下发 Ensure 前先由控制面直写引导 Secret 并剥离 Env；其余目标透传。
type APIBootstrap struct {
	NodeProvider
	Client func(ctx context.Context, tenantID, targetID string) (client.Client, error)
}

func (p *APIBootstrap) Ensure(ctx context.Context, r provider.EnsureRequest) error {
	if p.Client != nil && r.Instance.TargetID != "" {
		c, err := p.Client(ctx, r.Instance.TenantID, r.Instance.TargetID)
		if err != nil {
			return fmt.Errorf("kubernetes api client for target %s: %w", r.Instance.TargetID, err)
		}
		if c != nil {
			wantEphemeral := r.Instance.DataClass == domain.DataClassEphemeral
			wctx, cancel := context.WithTimeout(ctx, bootstrapWriteTimeout)
			err := writeBootstrapSecretForAttemptWithFence(wctx, c, r.Instance.TenantID, r.Instance.ProjectID, r.Instance.ID, r.AttemptID, r.FenceSeq, r.Env, &wantEphemeral)
			cancel()
			if err != nil {
				return err
			}
			r.Env = nil
		}
	}
	return p.NodeProvider.Ensure(ctx, r)
}
