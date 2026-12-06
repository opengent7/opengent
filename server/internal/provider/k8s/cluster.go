package k8s

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"strconv"
	"strings"
	"time"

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
	// ErrAttemptSuperseded 表示同一操作的更高命令序号已写入集群，迟到的旧尝试不得修改凭据或实例资源。
	ErrAttemptSuperseded = errors.New("instance operation attempt superseded by a newer command")
)

// LabelArch 是节点架构标签（kubelet 设置）。实例使用按单一架构构建的自定义镜像时，Pod 以它选择节点。
const LabelArch = corev1.LabelArchStable

// DefaultStopGrace 是 Pod 模板的 terminationGracePeriodSeconds。停止时按请求的宽限时间删除 Pod（只能缩短不能延长），
// 因此模板取各停止请求宽限时间的上限。
const DefaultStopGrace = 120

// WithdrawSuffix 是调度等待超时后撤回启动写回 AgentInstance.Spec.AttemptID 的后缀（<原尝试编号>-withdraw）。
const WithdrawSuffix = "-withdraw"

// pollInterval 是等待操作结果时读取 AgentInstance 状态的间隔（读取走 informer 缓存）。
const pollInterval = time.Second

// Cluster 在一个集群上执行实例操作：把期望状态写入 AgentInstance，由 Reconciler 调和为资源，再按尝试编号等待结果。
// Operator（模式 A）与控制面（模式 B）共用。
type Cluster struct {
	c         client.Client
	apiReader client.Reader
	logger    *slog.Logger
}

// NewCluster 创建 Cluster。c 的读取可以走缓存；需要强一致直连确认（如撤回旧尝试与按 UID 清理旧 Pod）时通过 WithAPIReader 注入直连读取器。
func NewCluster(c client.Client) *Cluster {
	return &Cluster{c: c, logger: slog.New(slog.DiscardHandler)}
}

// WithAPIReader 设置绕过 informer 缓存的直连 API 读取器（生产 Operator 传入 mgr.GetAPIReader()）。
func (k *Cluster) WithAPIReader(r client.Reader) *Cluster {
	k.apiReader = r
	return k
}

func (k *Cluster) reader() client.Reader {
	if k.apiReader != nil {
		return k.apiReader
	}
	return k.c
}

// WithLogger 设置日志（兼容路径的告警）。
func (k *Cluster) WithLogger(l *slog.Logger) *Cluster {
	k.logger = l
	return k
}

// EnsureSpec 是让实例运行所需的期望状态。
type EnsureSpec struct {
	AttemptID      string
	FenceSeq       uint64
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

// Ensure 确保命名空间存在并写入运行中的 AgentInstance：
//   - 在修改任何凭据 Secret 或 CR 之前先经直连 API 检查：若同一操作已被更高命令序号接管（ErrAttemptSuperseded）或同一尝试已撤回/锁存失败，立即返回不改写；
//   - 首次创建使用严格仅创建语义（Create），遇 AlreadyExists 直连重读复核；更新已有对象时携带实时 ResourceVersion 乐观锁，遇冲突直连重读复核。
func (k *Cluster) Ensure(ctx context.Context, s EnsureSpec) (*v1alpha1.AgentInstance, error) {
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
		if IsSupersededAttempt(s.AttemptID, s.FenceSeq, preExisting.Spec.AttemptID, fenceSeqForAttempt(preExisting.Annotations, preExisting.Spec.AttemptID)) {
			return preExisting, fmt.Errorf("%w: %s superseded by %s", ErrAttemptSuperseded, s.AttemptID, preExisting.Spec.AttemptID)
		}
		if isAlreadyWithdrawnOrLatchedSameAttempt(preExisting, s.AttemptID) {
			return preExisting, nil
		}
	}

	if err := Apply(ctx, k.c, ns.Namespace); err != nil {
		return nil, fmt.Errorf("apply namespace %s: %w", ns.Namespace.Name, err)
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
		if err := applyBootstrapSecretForAttemptWithFence(ctx, k.c, k.reader(), s.TenantID, s.ProjectID, s.InstanceID, s.AttemptID, s.FenceSeq, s.Env); err != nil {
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
	var patchedExisting, retriedConflict bool
	for {
		existing := &v1alpha1.AgentInstance{}
		getErr := k.reader().Get(ctx, client.ObjectKey{Namespace: ns.Namespace.Name, Name: name}, existing)
		if getErr != nil && !apierrors.IsNotFound(getErr) {
			return nil, fmt.Errorf("get agent instance %s: %w", name, getErr)
		}
		if getErr == nil {
			if IsSupersededAttempt(s.AttemptID, s.FenceSeq, existing.Spec.AttemptID, fenceSeqForAttempt(existing.Annotations, existing.Spec.AttemptID)) {
				return existing, fmt.Errorf("%w: %s superseded by %s", ErrAttemptSuperseded, s.AttemptID, existing.Spec.AttemptID)
			}
			if isAlreadyWithdrawnOrLatchedSameAttempt(existing, s.AttemptID) {
				return existing, nil
			}
		}

		var ai *v1alpha1.AgentInstance
		if apierrors.IsNotFound(getErr) {
			var ann map[string]string
			if s.FenceSeq > 0 && s.AttemptID != "" {
				ann = map[string]string{AnnotationFenceSeq: FormatFenceSeqAnnotation(s.FenceSeq, s.AttemptID)}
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
		if (patchedExisting || retriedConflict) && len(s.Env) > 0 && len(spec.BootstrapEnv) == 0 {
			if err := applyBootstrapSecretForAttemptWithFence(ctx, k.c, k.reader(), s.TenantID, s.ProjectID, s.InstanceID, s.AttemptID, s.FenceSeq, s.Env); err != nil {
				return nil, err
			}
		}
		return ai, nil
	}
}

func (k *Cluster) createAgentInstance(ctx context.Context, ai *v1alpha1.AgentInstance, instanceID string) error {
	err := k.c.Create(ctx, ai, client.FieldOwner(FieldOwner))
	if err != nil && unknownSpecField(err, "bootstrapSecretName") {
		k.logger.WarnContext(ctx, "the AgentInstance CRD in this cluster predates spec.bootstrapSecretName; "+
			"apply the CRDs of the operator chart (or re-apply the RBAC manifest in API mode)", "instance_id", instanceID)
		ai.Spec.BootstrapSecretName = ""
		err = k.c.Create(ctx, ai, client.FieldOwner(FieldOwner))
	}
	return err
}

// patchExistingAgentInstance 使用携带实时 ResourceVersion 乐观锁的 JSON Merge Patch 更新已有 AgentInstance：
//   - 与首次 Create 同属 Update 字段管理操作，任何退出期望规格的平台可选字段（如从单架构自定义镜像切回标准多架构镜像时清空的
//     nodeSelector、imagePullSecret、runtimeClassName、egressProxy、bootstrapEnv）都会由 MergeFrom 生成显式 null 清除；
//   - 保留集群侧原有的 spec.storageClassName。
func (k *Cluster) patchExistingAgentInstance(ctx context.Context, existing *v1alpha1.AgentInstance, desiredSpec v1alpha1.AgentInstanceSpec, instanceID string, fenceSeq uint64) (*v1alpha1.AgentInstance, error) {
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
		if fenceSeq > 0 && spec.AttemptID != "" {
			if updated.Annotations == nil {
				updated.Annotations = map[string]string{}
			}
			updated.Annotations[AnnotationFenceSeq] = FormatFenceSeqAnnotation(fenceSeq, spec.AttemptID)
		} else {
			delete(updated.Annotations, AnnotationFenceSeq)
		}
		updated.Spec = spec
		return updated, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
	}
	updated, patch := buildTarget(desiredSpec)
	err := k.c.Patch(ctx, updated, patch, client.FieldOwner(FieldOwner))
	if err != nil && unknownSpecField(err, "bootstrapSecretName") {
		k.logger.WarnContext(ctx, "the AgentInstance CRD in this cluster predates spec.bootstrapSecretName; "+
			"apply the CRDs of the operator chart (or re-apply the RBAC manifest in API mode)", "instance_id", instanceID)
		fallbackSpec := desiredSpec
		fallbackSpec.BootstrapSecretName = ""
		updated, patch = buildTarget(fallbackSpec)
		err = k.c.Patch(ctx, updated, patch, client.FieldOwner(FieldOwner))
	}
	return updated, err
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

// FormatFenceSeqAnnotation 将数据库单调围栏序号与写入它的完整 attempt_id 绑定为 "<seq>@<attempt_id>"，
// 防止混部旧版控制面更新 Spec.AttemptID 后遗留的旧注解序号被误当作新一代实例的序号（D-126）。
func FormatFenceSeqAnnotation(fenceSeq uint64, attemptID string) string {
	if fenceSeq == 0 || attemptID == "" {
		return ""
	}
	return strconv.FormatUint(fenceSeq, 10) + "@" + attemptID
}

// FenceSeqForAttempt 仅当 AnnotationFenceSeq 明确绑定于当前对象上的 currentAttemptID 时才返回其序号；
// 旧版覆盖 AttemptID 留下的陈旧或不匹配注解一律返回 0 退回兼容判定（D-126）。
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

// IsOlderSameOperation 报告 incomingAttempt 与 existingAttempt 是否属于同一操作且序号严格更小（始终拒绝，不受围栏序号覆盖）。
func IsOlderSameOperation(incomingAttempt, existingAttempt string) bool {
	inOp, inSeq, inOK := parseAttemptSeq(incomingAttempt)
	curOp, curSeq, curOK := parseAttemptSeq(existingAttempt)
	return inOK && curOK && inOp == curOp && inSeq < curSeq
}

// IsSupersededAttempt 始终先拒绝同一操作内更小的尝试编号，再优先按绑定于当前 attempt_id 的数据库单调围栏序号 fenceSeq 判定跨操作因果先后
// （容忍跨副本时钟偏差），仅在任一方缺少绑定 fenceSeq（如 N-1 混部或历史 CR）时回退到 IsSupersededSameOperation（D-126）。
func IsSupersededAttempt(incomingAttempt string, incomingFenceSeq uint64, existingAttempt string, existingFenceSeq uint64) bool {
	if IsOlderSameOperation(incomingAttempt, existingAttempt) {
		return true
	}
	if incomingFenceSeq > 0 && existingFenceSeq > 0 {
		if incomingFenceSeq < existingFenceSeq {
			return true
		}
		if incomingFenceSeq > existingFenceSeq {
			return false
		}
		return false
	}
	return IsSupersededSameOperation(incomingAttempt, existingAttempt)
}

// IsSupersededSameOperation 判断 incomingAttempt 是否已被同一操作的更高命令序号（含对应 -withdraw 后缀）或时间戳更晚的生产操作接管。
func IsSupersededSameOperation(incomingAttempt, existingAttempt string) bool {
	inOp, inSeq, inOK := parseAttemptSeq(incomingAttempt)
	curOp, curSeq, curOK := parseAttemptSeq(existingAttempt)
	if !inOK || !curOK {
		return false
	}
	if inOp == curOp {
		return inSeq < curSeq
	}
	// 生产操作 ID 为 op_<26 位小写 ULID>，前 10 位 Crockford Base32 编码 48 位毫秒时间戳：严格更早的操作不得覆盖后续新操作。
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

// unknownSpecField 判断因 CRD 未声明 spec.<field> 而被 API Server 拒绝（含 server-side apply 的 field not declared in schema
// 与严格字段校验下 Create / Merge Patch 的 strict decoding error: unknown field "spec.<field>"）。
func unknownSpecField(err error, field string) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, ".spec."+field+": field not declared in schema") ||
		strings.Contains(msg, `unknown field "spec.`+field+`"`)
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

// Stop 经直连 API 查找实例并将期望状态改为停止（StatefulSet 缩到 0，卷保留），再按 grace 安全删除属于本次停止的旧 Pod。
func (k *Cluster) Stop(ctx context.Context, instanceID, attemptID string, grace time.Duration) (*v1alpha1.AgentInstance, error) {
	return k.StopWithFence(ctx, instanceID, attemptID, "", 0, grace)
}

// StopWithExpectedRun 与 Stop 相同，但在乐观锁冲突重试循环的每一次读取后都对当前要 Patch 的同一份 CR 复核 expectedRunOpID，
// 防止第一次 Patch 冲突后新一代 Ensure 已推进 CR 时误把新一代 CR 改为 Running=false（D-126）。
func (k *Cluster) StopWithExpectedRun(ctx context.Context, instanceID, attemptID, expectedRunOpID string, grace time.Duration) (*v1alpha1.AgentInstance, error) {
	return k.StopWithFence(ctx, instanceID, attemptID, expectedRunOpID, 0, grace)
}

// StopWithFence 在乐观锁冲突重试循环的每一次读取后先校验 expectedRunOpID，再按数据库单调 fenceSeq（兼容回退 ULID）判定先后：
//   - 若实时 CR 已切换到不同运行代次，优先返回 provider.ErrStaleStop（使控制器清除本次未决标记）；
//   - 若 Stop 携带权威 fenceSeq 或精确命中当前运行代次，绝不因控制面多副本毫秒级时钟偏差被误判过期（D-126）。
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
		// 优先校验期望运行代次：在 409 乐观锁冲突后重读到新一代运行 CR 时，无论生产 ULID 顺序如何都必须明确回报 STALE_STOP（D-126）。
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
			// Stop 精确瞄准当前正在运行的代次且不是同操作的更旧尝试：绝不因另一副本时钟早 1ms 拒绝合法 Stop（D-126）。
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
			if err := k.deleteStoppedPod(ctx, instanceID, ai.Namespace, ai.Name, seconds, attemptID); err != nil {
				return nil, err
			}
		}
		return ai, nil
	}
}

// WithdrawAttempt 通过直连 API 读取核对期望尝试编号、运行意图与乐观锁资源版本，撤回未调度的启动（StatefulSet 缩到 0，卷保留）：
//   - 若实时 API 中当前资源已停止或已被更新的尝试（如新一次 Ensure）接替，即使本地 informer 缓存滞后也绝不覆盖新启动或误删新 Pod；
//   - 显式删除旧 Pod 前先从直连 API 读取当前 Pod UID，再复核实时 CR 仍处于本次 withdrawAttemptID 且未恢复运行，并以 UID 前置条件约束 Delete。
func (k *Cluster) WithdrawAttempt(ctx context.Context, instanceID, expectedAttemptID, resourceVersion, withdrawAttemptID string) (*v1alpha1.AgentInstance, bool, error) {
	for {
		ai, err := k.findDirect(ctx, instanceID)
		if err != nil {
			return nil, false, err
		}
		if !ai.Spec.Running && withdrawAttemptID != "" && ai.Spec.AttemptID == withdrawAttemptID {
			if err := k.deleteWithdrawPod(ctx, instanceID, ai.Namespace, ai.Name, ai.Spec.StopGraceSeconds, withdrawAttemptID); err != nil {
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
			// 在同一乐观锁 Patch 中将已核验的数据库围栏序号重新绑定到 withdrawAttemptID，
			// 避免后续更高 fence_seq 但 ULID 早 1ms 的合法 Ensure 退回时间戳比较被误拒（D-126）。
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
		if err := k.deleteWithdrawPod(ctx, instanceID, ai.Namespace, ai.Name, ai.Spec.StopGraceSeconds, withdrawAttemptID); err != nil {
			return nil, true, err
		}
		return ai, true, nil
	}
}

func (k *Cluster) deleteWithdrawPod(ctx context.Context, instanceID, namespace, name string, stopGraceSeconds int32, withdrawAttemptID string) error {
	seconds := int64(30)
	if stopGraceSeconds > 0 && int64(stopGraceSeconds) < seconds {
		seconds = int64(stopGraceSeconds)
	}
	return k.deleteStoppedPod(ctx, instanceID, namespace, name, seconds, withdrawAttemptID)
}

func (k *Cluster) deleteStoppedPod(ctx context.Context, instanceID, namespace, name string, graceSeconds int64, expectedStoppedAttemptID string) error {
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
			// 原目标 Pod 已消失并被同名新 Pod 替代：绝不触碰替代 Pod。
			return nil
		}

		// 先取得待删 Pod 的 UID 与 ResourceVersion，再通过直连 API 确认 AgentInstance 仍停留在本次 expectedStoppedAttemptID（Running=false）：
		// 根据线性一致性，任何属于后续新尝试（如 op.2）的替代 Pod 只能在 AgentInstance 离开 expectedStoppedAttemptID 之后创建，
		// 同时叠加 UID + ResourceVersion 前置条件，确保真实 apiserver 与测试客户端都不会误删替代 Pod。
		liveAI, err := k.findDirect(ctx, instanceID)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if liveAI.Spec.Running || (expectedStoppedAttemptID != "" && liveAI.Spec.AttemptID != expectedStoppedAttemptID) {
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

// Delete 经直连 API 查找并按尝试序号保护地删除 AgentInstance：
//   - 若实时 CR 已属于同一操作的更高命令序号（例如重建已进入新一轮 Ensure），返回 ErrAttemptSuperseded 保护新一代 CR 与 PVC；
//   - 删除请求携带已核对的 UID 与 ResourceVersion 前置条件（前台级联删除保证 StatefulSet、Pod 与 PVC 都删除后才消失），发生冲突时重新读取判断。
//
// 已不存在时返回 nil。
func (k *Cluster) Delete(ctx context.Context, instanceID, attemptID string) error {
	return k.DeleteWithFence(ctx, instanceID, attemptID, 0)
}

// DeleteWithFence 与 Delete 相同，优先按数据库单调围栏序号 fenceSeq 判定删除是否已被更新指令覆盖（D-126）。
func (k *Cluster) DeleteWithFence(ctx context.Context, instanceID, attemptID string, fenceSeq uint64) error {
	for {
		ai, err := k.findDirect(ctx, instanceID)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if IsSupersededAttempt(attemptID, fenceSeq, ai.Spec.AttemptID, fenceSeqForAttempt(ai.Annotations, ai.Spec.AttemptID)) {
			return fmt.Errorf("%w: %s superseded by %s", ErrAttemptSuperseded, attemptID, ai.Spec.AttemptID)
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

// WaitStopped 经直连 API 等待 Stop 或撤回指令对应的尝试结算，或确认 AgentInstance 在真实 apiserver 中确已消失
// （绕过滞后或尚未同步的 informer 缓存，防止缓存未命中时误报 Stopped，并同时要求 Spec.AttemptID 匹配）。
func (k *Cluster) WaitStopped(ctx context.Context, instanceID, attemptID string) (Result, error) {
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		ai, err := k.findDirect(ctx, instanceID)
		if errors.Is(err, ErrNotFound) {
			return Result{Phase: v1alpha1.PhaseStopped}, nil
		}
		if err != nil {
			return Result{}, err
		}
		if (attemptID == "" || ai.Spec.AttemptID == attemptID) && ai.Status.ObservedAttemptID == attemptID && settled(ai.Spec, ai.Status.Phase) {
			return Result{Phase: ai.Status.Phase, Message: ai.Status.Message}, nil
		}
		select {
		case <-ctx.Done():
			return Result{}, ctx.Err()
		case <-t.C:
		}
	}
}

// WaitGone 经直连 API 等待 AgentInstance 被删除。
func (k *Cluster) WaitGone(ctx context.Context, instanceID string) error {
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		if _, err := k.findDirect(ctx, instanceID); errors.Is(err, ErrNotFound) {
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
	return findByLabel(ctx, k.c, instanceID)
}

// FindDirect 绕过 informer 缓存直连 apiserver 按实例 ID 标签查找 AgentInstance。
func (k *Cluster) FindDirect(ctx context.Context, instanceID string) (*v1alpha1.AgentInstance, error) {
	return k.findDirect(ctx, instanceID)
}

func (k *Cluster) findDirect(ctx context.Context, instanceID string) (*v1alpha1.AgentInstance, error) {
	return findByLabel(ctx, k.reader(), instanceID)
}

func findByLabel(ctx context.Context, r client.Reader, instanceID string) (*v1alpha1.AgentInstance, error) {
	list := &v1alpha1.AgentInstanceList{}
	if err := r.List(ctx, list, client.MatchingLabels{LabelInstance: instanceID}); err != nil {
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
