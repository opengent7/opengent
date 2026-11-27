package k8s

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

// 实例操作的错误。
var (
	// ErrNotFound 表示集群中找不到对应实例 ID 的 AgentInstance。
	ErrNotFound = errors.New("agent instance not found")
	// ErrNoRuntimeClass 表示集群没有 handler 匹配的 RuntimeClass（例如未安装 gVisor）。
	ErrNoRuntimeClass = errors.New("no runtime class for the requested sandbox runtime")
	// ErrRegistrySecretForbidden 表示集群内组件的 ServiceAccount 不能写入实例命名空间的 og-registry Secret（模式 B 的 RBAC
	// 清单早于自定义镜像 CI2 的修正，或模式 A 的 Chart 权限被改动）。只影响使用平台仓库镜像的实例。
	ErrRegistrySecretForbidden = errors.New("the in-cluster component is not allowed to write the " + RegistrySecretName +
		" image pull secret; re-apply the RBAC manifest of this cluster (API mode) or upgrade the operator chart")
)

// LabelArch 是节点架构标签（kubelet 设置）。实例使用按单一架构构建的自定义镜像时，Pod 以它选择节点。
const LabelArch = corev1.LabelArchStable

// DefaultStopGrace 是 Pod 模板的 terminationGracePeriodSeconds。停止时按请求的宽限时间删除 Pod（只能缩短不能延长），
// 因此模板取各停止请求宽限时间的上限。
const DefaultStopGrace = 120

// pollInterval 是等待操作结果时读取 AgentInstance 状态的间隔（读取走 informer 缓存）。
const pollInterval = time.Second

// Cluster 在一个集群上执行实例操作：把期望状态写入 AgentInstance，由 Reconciler 调和为资源，再按尝试编号等待结果。
// Operator（模式 A）与控制面（模式 B）共用。
type Cluster struct {
	c      client.Client
	logger *slog.Logger
}

// NewCluster 创建 Cluster。c 的读取可以走缓存。
func NewCluster(c client.Client) *Cluster {
	return &Cluster{c: c, logger: slog.New(slog.DiscardHandler)}
}

// WithLogger 设置日志（兼容路径的告警）。
func (k *Cluster) WithLogger(l *slog.Logger) *Cluster {
	k.logger = l
	return k
}

// EnsureSpec 是让实例运行所需的期望状态。
type EnsureSpec struct {
	AttemptID      string
	InstanceID     string
	TenantID       string
	ProjectID      string
	Image          string
	Resources      v1alpha1.InstanceResources
	SandboxRuntime string
	// Env 是启动引导变量（含一次性引导令牌）：非空时写入实例的引导 Secret（模式 A）；为空表示控制面已经直接写入（模式 B，
	// WriteBootstrapSecret）。它不写进 AgentInstance。
	Env map[string]string
	// EgressProxy 是出站代理 Service 的地址（实例 Pod 的 DNS 指向它）；为空时实例没有出站。
	EgressProxy string
	// Registry 是镜像在平台仓库时的机器人凭据（自定义镜像 CI2）：写入命名空间的 og-registry Secret，Pod 以它拉取。
	Registry *RegistryCredential
	// Arch 是镜像的架构（amd64、arm64）：自定义镜像按单一架构构建，Pod 只能调度到该架构的节点（nodeSelector
	// kubernetes.io/arch）。为空时不限制（标准镜像是多架构的）。
	Arch string
}

// RegistryCredential 是平台仓库的机器人凭据。
type RegistryCredential struct {
	Server   string
	Username string
	Password string
}

// Result 是一次尝试的结果。
type Result struct {
	Phase   string
	Message string
}

// OK 表示尝试成功。
func (r Result) OK() bool { return r.Phase != v1alpha1.PhaseFailed }

// Ensure 确保命名空间存在并以 server-side apply 写入运行中的 AgentInstance（幂等：同名资源只会被更新）。
func (k *Cluster) Ensure(ctx context.Context, s EnsureSpec) (*v1alpha1.AgentInstance, error) {
	ns, err := RenderNamespace(s.TenantID, s.ProjectID, NamespaceQuota{})
	if err != nil {
		return nil, err
	}
	if err := Apply(ctx, k.c, ns.Namespace); err != nil {
		return nil, fmt.Errorf("apply namespace %s: %w", ns.Namespace.Name, err)
	}
	name, err := InstanceName(s.InstanceID)
	if err != nil {
		return nil, err
	}
	rc, err := k.runtimeClassFor(ctx, s.SandboxRuntime)
	if err != nil {
		return nil, err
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
		EgressProxy: s.EgressProxy, ImagePullSecret: pullSecret,
	}
	// 引导 Secret 先于 AgentInstance 写入：Pod 创建时读取的就是本次启动的引导变量。
	if len(s.Env) > 0 {
		if err := applyBootstrapSecret(ctx, k.c, s.TenantID, s.ProjectID, s.InstanceID, s.Env); err != nil {
			if !apierrors.IsForbidden(err) {
				return nil, err
			}
			// 兼容一个版本：模式 B 的旧控制面仍把引导变量随 Ensure 下发，而隧道组件没有写入引导 Secret 的权限（只有控制面
			// 有）。此时退回旧做法写进 spec.bootstrapEnv，由调和器移入 Secret 并从资源中清除。下一个版本删除。
			k.logger.WarnContext(ctx, "not allowed to write the bootstrap secret; falling back to spec.bootstrapEnv "+
				"(upgrade the control plane so that it writes the secret itself)", "instance_id", s.InstanceID, "error", err)
			spec.BootstrapEnv = s.Env
		}
	}
	if s.Arch != "" {
		spec.NodeSelector = map[string]string{LabelArch: s.Arch}
	}
	ai := &v1alpha1.AgentInstance{
		TypeMeta:   metav1.TypeMeta{APIVersion: v1alpha1.GroupVersion.String(), Kind: "AgentInstance"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns.Namespace.Name, Labels: instanceLabels(spec)},
		Spec:       spec,
	}
	err = Apply(ctx, k.c, ai)
	if err != nil && unknownSpecField(err, "bootstrapSecretName") {
		// 集群中的 CRD 早于 bootstrapSecretName（Operator Chart 升级不会更新 crds/，模式 B 的 CRD 随 RBAC 清单由管理员执行），
		// server-side apply 拒绝未声明的字段。不写该字段重试：调和器按约定的名字引用引导 Secret，行为相同。
		k.logger.WarnContext(ctx, "the AgentInstance CRD in this cluster predates spec.bootstrapSecretName; "+
			"apply the CRDs of the operator chart (or re-apply the RBAC manifest in API mode)", "instance_id", s.InstanceID)
		ai.Spec.BootstrapSecretName = ""
		err = Apply(ctx, k.c, ai)
	}
	if err != nil {
		return nil, fmt.Errorf("apply agent instance %s: %w", name, err)
	}
	return ai, nil
}

// unknownSpecField 判断 server-side apply 因 CRD 未声明 spec.<field> 而失败（API Server 构造 typed patch 时报错，没有专门的
// 错误原因，只能按消息判断）。
func unknownSpecField(err error, field string) bool {
	return strings.Contains(err.Error(), ".spec."+field+": field not declared in schema")
}

// runtimeClassFor 把沙箱运行时（CRI handler，例如 runsc）映射为集群中的 RuntimeClass；空值与 runc 使用集群默认。
func (k *Cluster) runtimeClassFor(ctx context.Context, handler string) (string, error) {
	return RuntimeClassFor(ctx, k.c, handler)
}

// RuntimeClassFor 把沙箱运行时（CRI handler，例如 runsc）映射为集群中的 RuntimeClass；空值与 runc 使用集群默认
// （实例与构建 Pod 共用）。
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
	// kata-runtime 是 kata 沙箱等级的统一名字；kata-deploy 安装的集群用 kata-qemu、kata-clh 等 handler。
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

// Stop 把实例的期望状态改为停止（StatefulSet 缩到 0，卷保留），并按 grace 删除当前 Pod。
func (k *Cluster) Stop(ctx context.Context, instanceID, attemptID string, grace time.Duration) (*v1alpha1.AgentInstance, error) {
	ai, err := k.Find(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	patch := client.MergeFrom(ai.DeepCopy())
	ai.Spec.Running, ai.Spec.AttemptID = false, attemptID
	if err := k.c.Patch(ctx, ai, patch); err != nil {
		return nil, fmt.Errorf("stop %s: %w", ai.Name, err)
	}
	seconds := int64(grace / time.Second)
	if seconds <= 0 {
		seconds = 30
	}
	if seconds < int64(ai.Spec.StopGraceSeconds) || ai.Spec.StopGraceSeconds == 0 {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ai.Namespace, Name: ai.Name + "-0"}}
		if err := k.c.Delete(ctx, pod, client.GracePeriodSeconds(seconds)); err != nil && !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("delete pod %s: %w", pod.Name, err)
		}
	}
	return ai, nil
}

// Delete 删除 AgentInstance；前台级联删除保证它在 StatefulSet、Pod 与 PVC 都删除后才消失。已不存在时返回 nil。
func (k *Cluster) Delete(ctx context.Context, instanceID string) error {
	ai, err := k.Find(ctx, instanceID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := k.c.Delete(ctx, ai, client.PropagationPolicy(metav1.DeletePropagationForeground)); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete %s: %w", ai.Name, err)
	}
	return nil
}

// WaitResult 等待 AgentInstance 回报 attemptID 的结果，直到 ctx 结束。progress 非空时，期望状态仍是这次尝试、结果未定时
// 以当前阶段与消息调用它（每次轮询一次）。
func (k *Cluster) WaitResult(ctx context.Context, instanceID, attemptID string, progress func(*v1alpha1.AgentInstance)) (Result, error) {
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		ai, err := k.Find(ctx, instanceID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return Result{}, err
		}
		if ai != nil && ai.Status.ObservedAttemptID == attemptID && settled(ai.Spec, ai.Status.Phase) {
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

// WaitGone 等待 AgentInstance 被删除。
func (k *Cluster) WaitGone(ctx context.Context, instanceID string) error {
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		if _, err := k.Find(ctx, instanceID); errors.Is(err, ErrNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// Find 按实例 ID 标签查找 AgentInstance（Stop / Delete 消息不带租户与项目，因此跨命名空间查找）。
func (k *Cluster) Find(ctx context.Context, instanceID string) (*v1alpha1.AgentInstance, error) {
	list := &v1alpha1.AgentInstanceList{}
	if err := k.c.List(ctx, list, client.MatchingLabels{LabelInstance: instanceID}); err != nil {
		return nil, fmt.Errorf("find %s: %w", instanceID, err)
	}
	if len(list.Items) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, instanceID)
	}
	return &list.Items[0], nil
}

// List 返回集群中全部由 OpenGent 管理的实例。
func (k *Cluster) List(ctx context.Context) ([]v1alpha1.AgentInstance, error) {
	list := &v1alpha1.AgentInstanceList{}
	if err := k.c.List(ctx, list, client.MatchingLabels{LabelManagedBy: ManagedBy}); err != nil {
		return nil, fmt.Errorf("list agent instances: %w", err)
	}
	return list.Items, nil
}

// Dial 连到实例 Pod 的端口（Runtime Agent 的 mTLS 端口）。调用方需能直达 Pod 网络（Operator 在集群内运行）。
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
