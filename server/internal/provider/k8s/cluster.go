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
	ErrAttemptSuperseded         = errors.New("instance operation attempt superseded by a newer command")
	ErrImmutableField            = errors.New("immutable agent instance field cannot be changed")
	ErrUserNamespacesUnsupported = errors.New("cluster AgentInstance CRD does not support spec.hostUsers (upgrade the CRD before enabling L1 user namespaces)")
)

const LabelArch = corev1.LabelArchStable

// K8s 删除 Pod 时宽限只能缩短不能延长，模板取各停止宽限的上限。
const DefaultStopGrace = 120

const WithdrawSuffix = "-withdraw"

const (
	pollInterval          = 250 * time.Millisecond
	maxCachedInstanceKeys = 16384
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

	keysMu  sync.RWMutex
	keys    map[string]cachedInstanceKey
	keysLRU *list.List
	keyGen  uint64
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
		// 严格 O(1) 有界 LRU：淘汰最久未使用的活跃键并同步摘链，高周转下队列与 map 均不超过上限。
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

// forgetKeyIf 仅在缓存仍处于同一 (key, gen) 时摘除，返回是否实际删除，供权威 404 绑定 CAS 结果。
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

// WithTunnelOnly 标记模式 B 集群内隧道组件（无集群级 PVC 读权限，依赖 CR 前台级联删除与 Pod 直连校验）。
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
	Ephemeral   bool
	// 仅对 L1（runc，未设置 RuntimeClass）生效：为 false 时在 Pod 启用 hostUsers: false（User Namespaces）。
	HostUsers *bool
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
		k.rememberObject(preExisting, true)
		if IsSupersededAttempt(s.AttemptID, s.FenceSeq, preExisting.Spec.AttemptID, fenceSeqForAttempt(preExisting.Annotations, preExisting.Spec.AttemptID)) {
			return preExisting, fmt.Errorf("%w: %s superseded by %s", ErrAttemptSuperseded, s.AttemptID, preExisting.Spec.AttemptID)
		}
		if _, _, immErr := checkEphemeralImmutability(preExisting, s.Ephemeral); immErr != nil {
			return preExisting, immErr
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
		EgressProxy: s.EgressProxy, ImagePullSecret: pullSecret, Ephemeral: s.Ephemeral,
	}
	if rc == "" && s.HostUsers != nil && !*s.HostUsers {
		spec.HostUsers = ptr(false)
	}
	// 引导 Secret 先于 AgentInstance 写入：Pod 创建时读取的就是本次启动的引导变量。
	if len(s.Env) > 0 {
		if err := applyBootstrapSecretForAttemptWithOwnerAndFence(ctx, k.c, k.reader(), s.TenantID, s.ProjectID, s.InstanceID, s.AttemptID, s.FenceSeq, s.Env, nil, nil, &s.Ephemeral); err != nil {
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
			k.rememberObject(existing, true)
			if IsSupersededAttempt(s.AttemptID, s.FenceSeq, existing.Spec.AttemptID, fenceSeqForAttempt(existing.Annotations, existing.Spec.AttemptID)) {
				return existing, fmt.Errorf("%w: %s superseded by %s", ErrAttemptSuperseded, s.AttemptID, existing.Spec.AttemptID)
			}
			if _, _, immErr := checkEphemeralImmutability(existing, s.Ephemeral); immErr != nil {
				return existing, immErr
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
			if spec.Ephemeral {
				if ann == nil {
					ann = map[string]string{}
				}
				// 原子记录原始 ephemeral 意图，避免 Warn 裁剪后二次 Patch 失败或进程崩溃丢失旧 CRD 降级依据。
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
		if (patchedExisting || retriedConflict) && len(s.Env) > 0 && len(spec.BootstrapEnv) == 0 {
			if err := applyBootstrapSecretForAttemptWithOwnerAndFence(ctx, k.c, k.reader(), s.TenantID, s.ProjectID, s.InstanceID, s.AttemptID, s.FenceSeq, s.Env, nil, nil, &s.Ephemeral); err != nil {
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
		// 旧 CRD 拒绝或静默裁剪 spec.ephemeral 后降级到 StatefulSet 布局的临时实例在重试/重启时保持原布局，避免永久撞不可变校验。
		return false, true, nil
	}
	return existing.Spec.Ephemeral, false, fmt.Errorf("%w: cannot change spec.ephemeral from %t to %t", ErrImmutableField, existing.Spec.Ephemeral, wantEphemeral)
}

func (k *Cluster) createAgentInstance(ctx context.Context, ai *v1alpha1.AgentInstance, instanceID string) error {
	wantEphemeral := ai.Spec.Ephemeral
	wantHostUsersDisabled := ai.Spec.HostUsers != nil && !*ai.Spec.HostUsers
	for range 4 {
		// 显式开启 L1 User Namespaces 时先经 DryRunAll 核验服务端未拒绝且未静默裁剪 spec.hostUsers，避免误落盘启动宿主机用户命名空间 Pod。
		if wantHostUsersDisabled {
			dry := ai.DeepCopy()
			if derr := k.c.Create(ctx, dry, client.FieldOwner(FieldOwner), client.DryRunAll); derr != nil {
				if unknownSpecField(derr, "hostUsers") {
					return fmt.Errorf("%w: %v", ErrUserNamespacesUnsupported, derr)
				}
				if k.stripUnknownOptionalSpecFields(ctx, ai, &ai.Spec, derr, instanceID) {
					continue
				}
				return derr
			}
			if dry.Spec.HostUsers == nil || *dry.Spec.HostUsers {
				return ErrUserNamespacesUnsupported
			}
		}
		err := k.c.Create(ctx, ai, client.FieldOwner(FieldOwner))
		if err == nil {
			if wantHostUsersDisabled && (ai.Spec.HostUsers == nil || *ai.Spec.HostUsers) {
				// 防御纵深：若 dry-run 与真实 Create 之间 CRD 被降级导致静默裁剪，带 UID+RV 前置条件删除并报错。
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
			if wantEphemeral && !ai.Spec.Ephemeral && ai.Annotations[AnnotationEphemeralFallback] != "true" {
				// 默认 fieldValidation=Warn 下旧 CRD 静默裁剪了 spec.ephemeral；Create 已原子写入 AnnotationEphemeralDesired，
				// 此处尽力同步补齐 AnnotationEphemeralFallback 与组件标签。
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
		if wantHostUsersDisabled && unknownSpecField(err, "hostUsers") {
			return fmt.Errorf("%w: %v", ErrUserNamespacesUnsupported, err)
		}
		if !k.stripUnknownOptionalSpecFields(ctx, ai, &ai.Spec, err, instanceID) {
			return err
		}
	}
	return fmt.Errorf("create agent instance %s: exceeded optional field strip retries", ai.Name)
}

// 携实时 RV 的 JSON Merge Patch：MergeFrom 对清空的可选字段发显式 null，同时保留集群侧原有 spec.storageClassName。
func (k *Cluster) patchExistingAgentInstance(ctx context.Context, existing *v1alpha1.AgentInstance, desiredSpec v1alpha1.AgentInstanceSpec, instanceID string, fenceSeq uint64) (*v1alpha1.AgentInstance, error) {
	effectiveEphemeral, fallback, immErr := checkEphemeralImmutability(existing, desiredSpec.Ephemeral)
	if immErr != nil {
		return nil, immErr
	}
	desiredSpec.Ephemeral = effectiveEphemeral
	wantHostUsersDisabled := desiredSpec.HostUsers != nil && !*desiredSpec.HostUsers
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
		updated.Spec = spec
		return updated, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
	}
	spec := desiredSpec
	var (
		updated *v1alpha1.AgentInstance
		err     error
	)
	for range 4 {
		// 先经 DryRunAll 核验服务端保留 spec.hostUsers=false，防止已运行或已停止 CR 在错误返回前被部分改写。
		if wantHostUsersDisabled {
			dryUpdated, dryPatch := buildTarget(spec)
			if derr := k.c.Patch(ctx, dryUpdated, dryPatch, client.FieldOwner(FieldOwner), client.DryRunAll); derr != nil {
				if unknownSpecField(derr, "hostUsers") {
					return nil, fmt.Errorf("%w: %v", ErrUserNamespacesUnsupported, derr)
				}
				if k.stripUnknownOptionalSpecFields(ctx, nil, &spec, derr, instanceID) {
					continue
				}
				return dryUpdated, derr
			}
			if dryUpdated.Spec.HostUsers == nil || *dryUpdated.Spec.HostUsers {
				return nil, ErrUserNamespacesUnsupported
			}
		}
		var patch client.Patch
		updated, patch = buildTarget(spec)
		err = k.c.Patch(ctx, updated, patch, client.FieldOwner(FieldOwner))
		if err == nil {
			if wantHostUsersDisabled && (updated.Spec.HostUsers == nil || *updated.Spec.HostUsers) {
				// 防御纵深：若 dry-run 与真实 Patch 之间 CRD 降级，尝试将整个对象恢复为 existing 快照。
				revertBase := updated.DeepCopy()
				reverted := existing.DeepCopy()
				reverted.ResourceVersion = updated.ResourceVersion
				if rerr := k.c.Patch(ctx, reverted, client.MergeFromWithOptions(revertBase, client.MergeFromWithOptimisticLock{}), client.FieldOwner(FieldOwner)); rerr != nil {
					return nil, fmt.Errorf("%w (rollback failed: %v)", ErrUserNamespacesUnsupported, rerr)
				}
				return nil, ErrUserNamespacesUnsupported
			}
			return updated, nil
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

// N-1 兼容：集群 CRD 早于新增功能性可选字段且开启严格字段校验时，记录 Warn 并清空对应字段重试；
// 安全开关（如 spec.hostUsers）严禁静默降级，由调用方直接 fail-closed。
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
			if err := k.deleteStoppedPod(ctx, instanceID, ai.Namespace, ai.Name, ai.UID, seconds, attemptID); err != nil {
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

		// 线性一致性顺序：先读 Pod UID/RV，再直连确认 CR 仍是原 UID 且在 expectedStoppedAttemptID（Running=false），
		// 临时实例还须核验 Pod 属主属于当前 CR，叠加 UID+RV 前置条件防误删异主或新一代 Pod。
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

// WaitGone 需通过直连 API 同时确认 CR 与底层 Pod（以及模式 A 持久路径 PVC）全部消失，防宽限期内提前判定清理完成（D-144）。
func (k *Cluster) WaitGone(ctx context.Context, instanceID string) error {
	var (
		lastKey           types.NamespacedName
		observedEphemeral *bool
	)
	// 仅信任已直连核实的规范 key 作为精确检查坐标；未验证的 informer key 不带入后续依赖检查。
	if entry, ok := k.cachedKey(instanceID); ok && entry.authoritative {
		lastKey = entry.key
	}
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		ai, err := k.findDirect(ctx, instanceID)
		switch {
		case err == nil && ai != nil:
			if isCanonicalObjectKey(ai) {
				lastKey = client.ObjectKeyFromObject(ai)
			} else {
				lastKey = types.NamespacedName{}
			}
			eph := ai.Spec.Ephemeral
			observedEphemeral = &eph
		case errors.Is(err, ErrNotFound):
			gone, depErr := k.instanceDependentsGone(ctx, instanceID, lastKey, observedEphemeral)
			if depErr != nil {
				return depErr
			}
			if gone {
				return nil
			}
		case err != nil:
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// HasInstanceResources 通过直连 API 复核实例是否仍有残留 Pod（以及模式 A 的 PVC），供 CR 已消失时的状态上报复核。
func (k *Cluster) HasInstanceResources(ctx context.Context, instanceID string) (bool, error) {
	var key types.NamespacedName
	if entry, ok := k.cachedKey(instanceID); ok && entry.authoritative {
		key = entry.key
	}
	gone, err := k.instanceDependentsGone(ctx, instanceID, key, nil)
	if err != nil {
		return false, err
	}
	return !gone, nil
}

// ListResidualInstanceIDs 列出本地缓存中仍存在托管 Pod（以及模式 A 托管 PVC）的实例 ID，
// 供全量 Reconcile 在 CR 已消失但底层资源仍在终止期时补报 StateDeleting（防 D-144 提前标为 missing）。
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

func (k *Cluster) instanceDependentsGone(ctx context.Context, instanceID string, key types.NamespacedName, observedEphemeral *bool) (bool, error) {
	checkPVC := !k.tunnelOnly && (observedEphemeral == nil || !*observedEphemeral)
	if key.Namespace != "" && key.Name != "" {
		pod := &corev1.Pod{}
		if err := k.reader().Get(ctx, client.ObjectKey{Namespace: key.Namespace, Name: key.Name + "-0"}, pod); err == nil {
			return false, nil
		} else if !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("check pod %s-0 gone: %w", key.Name, err)
		}
		if checkPVC {
			pvc := &corev1.PersistentVolumeClaim{}
			if err := k.reader().Get(ctx, client.ObjectKey{Namespace: key.Namespace, Name: key.Name + "-home"}, pvc); err == nil {
				return false, nil
			} else if !apierrors.IsNotFound(err) {
				return false, fmt.Errorf("check pvc %s-home gone: %w", key.Name, err)
			}
		}
		return true, nil
	}
	pods := &corev1.PodList{}
	if err := k.reader().List(ctx, pods, client.MatchingLabels{LabelInstance: instanceID}); err != nil {
		return false, fmt.Errorf("check pods gone for %s: %w", instanceID, err)
	}
	if len(pods.Items) > 0 {
		return false, nil
	}
	if checkPVC {
		pvcs := &corev1.PersistentVolumeClaimList{}
		if err := k.reader().List(ctx, pvcs, client.MatchingLabels{LabelInstance: instanceID}); err != nil {
			return false, fmt.Errorf("check pvcs gone for %s: %w", instanceID, err)
		}
		if len(pvcs.Items) > 0 {
			return false, nil
		}
	}
	return true, nil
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

// 优先按缓存的 (Namespace, Name) 直连精确 Get，避免 WaitStopped / WaitGone 等高频轮询退化为全集群 LIST。
func (k *Cluster) findDirect(ctx context.Context, instanceID string) (*v1alpha1.AgentInstance, error) {
	if entry, ok := k.cachedKey(instanceID); ok {
		ai, done, err := k.getDirectByKey(ctx, instanceID, entry)
		if done {
			return ai, err
		}
	}
	// 当配置了直连 APIReader 时，先查本地 informer 缓存（k.c）解析 (Namespace, Name)，再经 APIReader 直连精确 Get。
	// 来自本地 informer 的非直连核实 key 不作为权威 404 依据：若直连 404 会回退到直连标签 LIST 复核。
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
	// 仅当已直连核实的规范 key 未被并发更新（CAS 删除命中同一代次）时，精确 Get 404 才可确认不存在。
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
