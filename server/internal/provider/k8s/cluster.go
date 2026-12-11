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

var (
	ErrNotFound                = errors.New("agent instance not found")
	ErrNoRuntimeClass          = errors.New("no runtime class for the requested sandbox runtime")
	ErrRegistrySecretForbidden = errors.New("the in-cluster component is not allowed to write the " + RegistrySecretName +
		" image pull secret; re-apply the RBAC manifest of this cluster (API mode) or upgrade the operator chart")
	ErrAttemptSuperseded = errors.New("instance operation attempt superseded by a newer command")
)

const LabelArch = corev1.LabelArchStable

// K8s 删除 Pod 时宽限只能缩短不能延长，模板取各停止宽限的上限。
const DefaultStopGrace = 120

const WithdrawSuffix = "-withdraw"

const pollInterval = 250 * time.Millisecond

type Cluster struct {
	c         client.Client
	apiReader client.Reader
	logger    *slog.Logger
}

func NewCluster(c client.Client) *Cluster {
	return &Cluster{c: c, logger: slog.New(slog.DiscardHandler)}
}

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

func (k *Cluster) WithLogger(l *slog.Logger) *Cluster {
	k.logger = l
	return k
}

type EnsureSpec struct {
	AttemptID      string
	FenceSeq       uint64
	InstanceID     string
	TenantID       string
	ProjectID      string
	Image          string
	Resources      v1alpha1.InstanceResources
	SandboxRuntime string
	// 非空时写入引导 Secret（模式 A），为空表示模式 B 已由控制面直写；绝不写入 AgentInstance。
	Env         map[string]string
	EgressProxy string
	Registry    *RegistryCredential
	Arch        string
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

// 改写 Secret/CR 前直连 API 复核未被接管或已撤回/锁存失败；首建用严格 Create，更新带实时 RV 乐观锁。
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
			// N-1 兼容：旧模式 B 控制面仍下发 Env 且隧道无 Secret 写权限时，退回写 spec.bootstrapEnv 由调和器迁移清除。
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

// 携实时 RV 的 JSON Merge Patch：MergeFrom 对清空的可选字段发显式 null，同时保留集群侧原有 spec.storageClassName。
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

// 绑定为 "<seq>@<attempt_id>"，防混部旧版改写 AttemptID 后遗留的旧注解序号被误认。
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

// 同操作更小序号始终拒绝，不受围栏序号覆盖。
func IsOlderSameOperation(incomingAttempt, existingAttempt string) bool {
	inOp, inSeq, inOK := parseAttemptSeq(incomingAttempt)
	curOp, curSeq, curOK := parseAttemptSeq(existingAttempt)
	return inOK && curOK && inOp == curOp && inSeq < curSeq
}

// 先拒同操作更小序号，再按绑定 fenceSeq 判跨操作先后（容忍时钟偏差），缺失时回退 ULID 比较。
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

func IsSupersededSameOperation(incomingAttempt, existingAttempt string) bool {
	inOp, inSeq, inOK := parseAttemptSeq(incomingAttempt)
	curOp, curSeq, curOK := parseAttemptSeq(existingAttempt)
	if !inOK || !curOK {
		return false
	}
	if inOp == curOp {
		return inSeq < curSeq
	}
	// op_ + 前 10 位 ULID 为 48 位毫秒时间戳，更早操作不得覆盖新操作。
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
	// kata-deploy 使用 kata-qemu、kata-clh 等 handler 名，需按前缀兼容。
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

// 每次 409 重试均重检 expectedRunOpID（已切代次返 ErrStaleStop）再按 fenceSeq 判先后，防误停新一代 CR。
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
			// 精确命中当前运行代次且非同操作旧尝试，不因多副本时钟偏差误拒合法 Stop。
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

// 直连 API 按 RV 撤回未调度启动；删旧 Pod 前取 UID 并复核实时 CR 仍在 withdrawAttemptID，防误删新 Pod。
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
			// 重绑定围栏序号至 withdrawAttemptID，防止后续高 fence_seq 但时钟早的合法 Ensure 退回 ULID 比较被误拒。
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
			return nil
		}

		// 线性一致性顺序：先读 Pod UID/RV，再直连确认 CR 仍在 expectedStoppedAttemptID（Running=false），
		// 后续新尝试的替代 Pod 只能在此后创建；叠加 UID+RV 前置条件防误删。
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

// 直连 API 按尝试序号保护执行前台级联删除（带 UID+RV 前置条件）；已被更高尝试接管返 ErrAttemptSuperseded。
func (k *Cluster) Delete(ctx context.Context, instanceID, attemptID string) error {
	return k.DeleteWithFence(ctx, instanceID, attemptID, 0)
}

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

// 须经直连 API 绕过 informer 缓存，防缓存滞后/未命中时误报 Stopped，且要求 Spec.AttemptID 匹配。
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

func (k *Cluster) Find(ctx context.Context, instanceID string) (*v1alpha1.AgentInstance, error) {
	return findByLabel(ctx, k.c, instanceID)
}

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

func (k *Cluster) List(ctx context.Context) ([]v1alpha1.AgentInstance, error) {
	list := &v1alpha1.AgentInstanceList{}
	if err := k.c.List(ctx, list, client.MatchingLabels{LabelManagedBy: ManagedBy}); err != nil {
		return nil, fmt.Errorf("list agent instances: %w", err)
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
