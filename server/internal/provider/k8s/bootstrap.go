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

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

// 实例的启动引导变量（平台 CA、实例 ID、实例证书的一次性引导令牌等）只写进引导 Secret，不写进 AgentInstance（待确认第
// 199 项）：能读取 agentinstances、不能读取 Secret 的集群用户不能在 Pod 启动前抢先兑换令牌。写入方在写入 AgentInstance
// 之前写入 Secret——模式 A 是 Operator（Cluster.Ensure），模式 B 是控制面（APIBootstrap，隧道组件没有写入任意 Secret 的
// 权限，令牌也不经过它）；调和器只按名字引用 Secret 并补上属主引用。

// ClientScheme 返回同时注册了 Kubernetes 核心类型与 OpenGent v1alpha1 自定义资源的 Scheme，供模式 B 控制面客户端使用。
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

// WriteBootstrapSecret 确保命名空间存在并写入实例的引导 Secret（模式 B 的控制面使用；模式 A 由 Cluster.Ensure 写入）。
func WriteBootstrapSecret(ctx context.Context, c client.Client, tenantID, projectID, instanceID string, env map[string]string) error {
	return WriteBootstrapSecretForAttempt(ctx, c, tenantID, projectID, instanceID, "", env)
}

// WriteBootstrapSecretForAttempt 确保命名空间存在并按尝试序号受保护地写入实例引导 Secret：
// 若已被更新的操作尝试接管，返回 ErrAttemptSuperseded 且不改动现有凭据；
// 若实时 AgentInstance 仍残留上一轮旧写法的 spec.bootstrapEnv，先以乐观锁将其清空，阻断滞后调和器回写旧凭据。
func WriteBootstrapSecretForAttempt(ctx context.Context, c client.Client, tenantID, projectID, instanceID, attemptID string, env map[string]string) error {
	return WriteBootstrapSecretForAttemptWithFence(ctx, c, tenantID, projectID, instanceID, attemptID, 0, env)
}

// WriteBootstrapSecretForAttemptWithFence 与 WriteBootstrapSecretForAttempt 相同，并携带数据库单调围栏序号 fenceSeq 以容忍多副本时钟偏差（D-126）。
func WriteBootstrapSecretForAttemptWithFence(ctx context.Context, c client.Client, tenantID, projectID, instanceID, attemptID string, fenceSeq uint64, env map[string]string) error {
	ns, err := RenderNamespace(tenantID, projectID, NamespaceQuota{})
	if err != nil {
		return err
	}
	if err := clearSupersededLegacyBootstrapEnv(ctx, c, ns.Namespace.Name, instanceID, attemptID, fenceSeq); err != nil {
		return err
	}
	if err := Apply(ctx, c, ns.Namespace); err != nil {
		return fmt.Errorf("apply namespace %s: %w", ns.Namespace.Name, err)
	}
	return applyBootstrapSecretForAttemptWithFence(ctx, c, c, tenantID, projectID, instanceID, attemptID, fenceSeq, env)
}

func clearSupersededLegacyBootstrapEnv(ctx context.Context, c client.Client, namespace, instanceID, attemptID string, fenceSeq uint64) error {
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

func checkInstanceAttemptNotSuperseded(ctx context.Context, r client.Reader, namespace, instanceID, attemptID string, fenceSeq uint64) error {
	if attemptID == "" {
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
	if IsSupersededAttempt(attemptID, fenceSeq, existing.Spec.AttemptID, fenceSeqForAttempt(existing.Annotations, existing.Spec.AttemptID)) {
		return fmt.Errorf("%w: %s superseded by %s", ErrAttemptSuperseded, attemptID, existing.Spec.AttemptID)
	}
	return nil
}

func applyBootstrapSecretForAttemptWithFence(ctx context.Context, c client.Client, r client.Reader, tenantID, projectID, instanceID, attemptID string, fenceSeq uint64, env map[string]string) error {
	return applyBootstrapSecretForAttemptWithOwnerAndFence(ctx, c, r, tenantID, projectID, instanceID, attemptID, fenceSeq, env, nil, nil)
}

// applyBootstrapSecretForAttemptWithOwner 在仅依赖 secrets [create, patch] 与 agentinstances [get] 权限的前提下原子保护引导 Secret：
//   - 首次创建使用严格 Create，并发已被其他尝试抢先创建时收到 AlreadyExists 进入乐观锁更新分支；
//   - 已存在时先以空 MergePatch 取得实时 ResourceVersion 与 opengent.io/attempt-id 注解，同时核对实时 AgentInstance 与可选前置条件 guard，
//     确认未被更新尝试接管后再携带 ResourceVersion 乐观锁更新 Secret，遇冲突重新核对。
func applyBootstrapSecretForAttemptWithOwner(
	ctx context.Context,
	c client.Client,
	r client.Reader,
	tenantID, projectID, instanceID, attemptID string,
	env map[string]string,
	owner *metav1.OwnerReference,
	guard func(ctx context.Context, current *corev1.Secret) error,
) error {
	return applyBootstrapSecretForAttemptWithOwnerAndFence(ctx, c, r, tenantID, projectID, instanceID, attemptID, 0, env, owner, guard)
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
		if err := checkInstanceAttemptNotSuperseded(ctx, r, desired.Namespace, instanceID, attemptID, fenceSeq); err != nil {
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
		if err := checkInstanceAttemptNotSuperseded(ctx, r, desired.Namespace, instanceID, attemptID, fenceSeq); err != nil {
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

// bootstrapWriteTimeout 限制控制面写入引导 Secret（命名空间 + Secret 写入）的时间。
const bootstrapWriteTimeout = 30 * time.Second

// NodeProvider 是 APIBootstrap 包装的节点型 Provider（与 lifecycle.Provider 的方法相同）。
type NodeProvider interface {
	Ensure(ctx context.Context, r provider.EnsureRequest) error
	Stop(ctx context.Context, r provider.StopRequest) error
	Delete(ctx context.Context, r provider.DeleteRequest) error
	Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error)
	Capabilities() provider.Capabilities
}

// APIBootstrap 包装节点型 Provider：实例在模式 B（API 直连）的集群上时，控制面先以平台凭据写入引导 Secret，再经隧道下发
// 不带引导变量的 Ensure；其他目标原样转发。
type APIBootstrap struct {
	NodeProvider
	// Client 返回实例所在目标的 API 客户端；目标不是模式 B 的 K8s 目标时返回 nil。
	Client func(ctx context.Context, tenantID, targetID string) (client.Client, error)
}

// Ensure 实现 lifecycle.Provider。
func (p *APIBootstrap) Ensure(ctx context.Context, r provider.EnsureRequest) error {
	if p.Client != nil && r.Instance.TargetID != "" {
		c, err := p.Client(ctx, r.Instance.TenantID, r.Instance.TargetID)
		if err != nil {
			return fmt.Errorf("kubernetes api client for target %s: %w", r.Instance.TargetID, err)
		}
		if c != nil {
			wctx, cancel := context.WithTimeout(ctx, bootstrapWriteTimeout)
			err := WriteBootstrapSecretForAttemptWithFence(wctx, c, r.Instance.TenantID, r.Instance.ProjectID, r.Instance.ID, r.AttemptID, r.FenceSeq, r.Env)
			cancel()
			if err != nil {
				return err
			}
			r.Env = nil
		}
	}
	return p.NodeProvider.Ensure(ctx, r)
}
