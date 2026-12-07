// Package operator 是 K8s / K3s Operator（模式 A，需求文档 §8.3；M2 K2）的隧道侧逻辑：以整个集群为一个节点接入 Tunnel
// Hub，复用 Node Agent 的控制消息（Ensure / Stop / Delete / 对账 / 心跳），把指令写成 AgentInstance 的期望状态，由
// provider/k8s 的 Reconciler 调和为集群资源，再按尝试编号回报结果。
package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// Instances 是 Operator 需要的实例操作（*k8s.Cluster 满足该接口）。
type Instances interface {
	Ensure(ctx context.Context, s k8s.EnsureSpec) (*v1alpha1.AgentInstance, error)
	Stop(ctx context.Context, instanceID, attemptID string, grace time.Duration) (*v1alpha1.AgentInstance, error)
	WithdrawAttempt(ctx context.Context, instanceID, expectedAttemptID, resourceVersion, withdrawAttemptID string) (*v1alpha1.AgentInstance, bool, error)
	Delete(ctx context.Context, instanceID, attemptID string) error
	WaitResult(ctx context.Context, instanceID, attemptID string, progress func(*v1alpha1.AgentInstance)) (k8s.Result, error)
	WaitStopped(ctx context.Context, instanceID, attemptID string) (k8s.Result, error)
	WaitGone(ctx context.Context, instanceID string) error
	Find(ctx context.Context, instanceID string) (*v1alpha1.AgentInstance, error)
	FindDirect(ctx context.Context, instanceID string) (*v1alpha1.AgentInstance, error)
	List(ctx context.Context) ([]v1alpha1.AgentInstance, error)
	Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error)
}

// fencedStopper 由 *k8s.Cluster 实现，在乐观锁重试循环内对每次要 Patch 的同一份 CR 校验 expectedRunOpID 与 fenceSeq（D-126）。
type fencedStopper interface {
	StopWithFence(ctx context.Context, instanceID, attemptID, expectedRunOpID string, fenceSeq uint64, grace time.Duration) (*v1alpha1.AgentInstance, error)
}

// expectedRunStopper 兼容仅实现 StopWithExpectedRun 的测试替身。
type expectedRunStopper interface {
	StopWithExpectedRun(ctx context.Context, instanceID, attemptID, expectedRunOpID string, grace time.Duration) (*v1alpha1.AgentInstance, error)
}

// fencedDeleter 由 *k8s.Cluster 实现，优先按数据库单调 fenceSeq 校验删除先后（D-126）。
type fencedDeleter interface {
	DeleteWithFence(ctx context.Context, instanceID, attemptID string, fenceSeq uint64) error
}

// Sender 经隧道发送消息（*tunnel.Agent 满足该接口）。
type Sender interface {
	Send(ctx context.Context, msg *tunnelv1.AgentMessage) error
}

// 实例在隧道协议中的状态（与 Node Agent 一致）。
const (
	// StateRunning 表示实例已达到运行期望状态。
	StateRunning = "running"
	// StateStopped 表示实例未处于运行状态。
	StateStopped = "stopped"
	// StateMissing 表示集群中已找不到实例资源。
	StateMissing = "missing"
)

// operationTimeout 是单个实例操作的上限（含拉取镜像），与 Node Agent 一致。
const operationTimeout = 15 * time.Minute

type inFlightEnsure struct {
	attemptID string
	fenceSeq  uint64
	cancel    context.CancelFunc
	preempted bool
}

type pendingWithdrawal struct {
	attemptID string
	fenceSeq  uint64
}

const maxTrackedOperatorResults = 4096

type trackedOperatorResult struct {
	res                   *tunnelv1.OperationResult
	fenceSeq              uint64
	persisted             bool
	storeHasPending       bool
	durableRequired       bool
	ambiguousStopErr      bool
	requireDurableStopAck bool
}

func isDefinitiveStopRejection(code string) bool {
	return code == provider.CodeStaleStop || code == provider.CodeStopNotDispatched || code == "ATTEMPT_SUPERSEDED"
}

// isStoppedAttemptCR 检查 CR 是否已针对 opID 进入 PhaseStopped 终态（含正在前台删除中的 CR），
// 用于将停机/含糊错误确认为 Ok=true（D-126）。
func isStoppedAttemptCR(ai *v1alpha1.AgentInstance, opID string) bool {
	return ai != nil &&
		!ai.Spec.Running &&
		opID != "" &&
		ai.Spec.AttemptID == opID &&
		ai.Status.Phase == v1alpha1.PhaseStopped &&
		ai.Status.ObservedAttemptID == opID
}

// isSettledStoppedCR 在 isStoppedAttemptCR 基础上进一步要求 DeletionTimestamp 为零，
// 仅未进入删除流程的 CR 才能在断线或重启后由 Reconcile 持久背书 [stopped_attempt=<opID>]（D-126）。
func isSettledStoppedCR(ai *v1alpha1.AgentInstance, opID string) bool {
	return isStoppedAttemptCR(ai, opID) && ai.DeletionTimestamp.IsZero()
}

type operatorReplayItem struct {
	instanceID string
	res        *tunnelv1.OperationResult
}

// Agent 处理控制消息。同一实例的操作串行执行，不同实例并行。
type Agent struct {
	inst      Instances
	info      func(ctx context.Context) *tunnelv1.NodeInfo
	logger    *slog.Logger
	opTimeout time.Duration

	// storeMu 串行化 ResultStore（ConfigMap）写入；锁序严格为 reconcileMu -> storeMu -> mu。
	storeMu     sync.Mutex
	resultStore ResultStore

	mu        sync.Mutex
	leaderCtx context.Context //nolint:containedctx // leader-lease lifecycle context cancelled when leadership is lost
	sender    Sender
	locks     map[string]*sync.Mutex
	// ensuring 记录各实例已入队或进行中的启动尝试（attemptID 与取消函数）：停止、删除或同一操作的更新尝试到达时在同一把锁下判断抢占资格，
	// 既避免等待调度的旧启动阻塞合法停止（D-115），又防止迟到的旧序号 Stop / Delete 误取消更新的启动。
	ensuring map[string][]*inFlightEnsure
	// pendingWithdrawals 记录内联撤回尚未确认完成的超时启动尝试（instanceID -> attemptID + fenceSeq）：
	// 在向控制面返回终态错误之前持久保留待撤回意图，即使其后容量恢复导致阶段变化，仍由对账与心跳收敛停止。
	pendingWithdrawals map[string]pendingWithdrawal
	// pendingResults 与 lastResults 维护有界的操作结果重放缓存，并可经 ResultStore 持久化到集群 ConfigMap，
	// 避免隧道断线丢包、Pod 重启或选主切换导致控制面永久卡在 await_stop（例如 ErrNotFound / STALE_STOP，D-126）。
	pendingResults map[string]*trackedOperatorResult
	lastResults    map[string]*trackedOperatorResult
	resultOrder    []string
	wgMu           sync.Mutex
	wg             sync.WaitGroup
	// reconcileMu 与 Node Agent 相同：保证全量对账快照不会排在更新的操作结果之后（见 nodeagent.Agent）。
	reconcileMu sync.RWMutex

	// egressPolicy 接收控制面下发的出站策略，egressProxy 返回实例 DNS 指向的出站代理地址（M2 N1）；为空时不启用出站。
	egressPolicy func(*tunnelv1.EgressPolicy)
	egressProxy  func(context.Context) string

	// builds 执行自定义镜像构建（CI7a，见 build.go）；为空时集群不是构建机。
	builds *buildRunner
	// buildRetryDelay 是构建消息重发的间隔（测试缩短），默认 3 秒。
	buildRetryDelay time.Duration
}

// SetEgress 启用出站代理：策略交给 setPolicy（写入代理读取的 ConfigMap），新实例的 DNS 指向 proxy 返回的地址。
func (a *Agent) SetEgress(setPolicy func(*tunnelv1.EgressPolicy), proxy func(context.Context) string) {
	a.egressPolicy, a.egressProxy = setPolicy, proxy
}

// New 创建 Agent。info 返回 Hello 中上报的集群信息。
func New(inst Instances, info func(ctx context.Context) *tunnelv1.NodeInfo, logger *slog.Logger) *Agent {
	return &Agent{
		inst: inst, info: info, logger: logger, opTimeout: operationTimeout,
		locks: map[string]*sync.Mutex{}, ensuring: map[string][]*inFlightEnsure{},
		pendingWithdrawals: map[string]pendingWithdrawal{},
		pendingResults:     map[string]*trackedOperatorResult{},
		lastResults:        map[string]*trackedOperatorResult{},
	}
}

// SetResultStore 配置并立即加载持久化的未送达及最近 durable OperationResult，并绑定选主生命周期 ctx（须在连接隧道前调用，D-126）。
func (a *Agent) SetResultStore(ctx context.Context, store ResultStore) error {
	a.mu.Lock()
	a.leaderCtx = ctx
	a.mu.Unlock()

	a.storeMu.Lock()
	defer a.storeMu.Unlock()
	a.resultStore = store
	if store == nil {
		return nil
	}
	loaded, err := store.Load(ctx)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(loaded.Last) > 0 {
		lastIDs := make([]string, 0, len(loaded.Last))
		for id := range loaded.Last {
			lastIDs = append(lastIDs, id)
		}
		sort.Strings(lastIDs)
		for _, id := range lastIDs {
			st := loaded.Last[id]
			if id == "" || st.OperationID == "" {
				continue
			}
			entry := &trackedOperatorResult{res: st.toProto(), fenceSeq: st.FenceSeq, persisted: true, durableRequired: true}
			a.putResultLocked(id, entry, false)
		}
	}
	if len(loaded.Pending) > 0 {
		pendIDs := make([]string, 0, len(loaded.Pending))
		for id := range loaded.Pending {
			pendIDs = append(pendIDs, id)
		}
		sort.Strings(pendIDs)
		for _, id := range pendIDs {
			st := loaded.Pending[id]
			if id == "" || st.OperationID == "" {
				continue
			}
			entry := &trackedOperatorResult{res: st.toProto(), fenceSeq: st.FenceSeq, persisted: true, storeHasPending: true, durableRequired: st.Durable}
			a.putResultLocked(id, entry, true)
		}
	}
	return nil
}

func (a *Agent) leaderContext() context.Context {
	a.mu.Lock()
	lctx := a.leaderCtx
	a.mu.Unlock()
	if lctx == nil {
		return context.Background()
	}
	return lctx
}

// OnConnected 在隧道重连成功后异步重放未送达与最近完成的操作结果（纳入 wg 跟踪、持 reconcileMu.RLock 并遵循选主生命周期 ctx，D-126）。
func (a *Agent) OnConnected() {
	lctx := a.leaderContext()
	a.wgMu.Lock()
	if lctx.Err() != nil {
		a.wgMu.Unlock()
		return
	}
	a.wg.Add(1)
	a.wgMu.Unlock()
	go func() {
		defer a.wg.Done()
		// 先获取 reconcileMu.RLock 再启动 15s 重放超时，避免并发慢速 Reconcile 耗尽超时导致 OnConnected 丢弃唯一一次 LastResult 重放（D-126）。
		a.reconcileMu.RLock()
		defer a.reconcileMu.RUnlock()
		if lctx.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(lctx, 15*time.Second)
		defer cancel()
		a.ReplayResults(ctx, true)
	}()
}

// ReplayResults 经当前隧道按 durable 优先顺序重放待确认的操作结果；includeLast 为真时同时幂等重放各实例最近一次完成结果，
// 且循环结束后仅合并执行一次 ConfigMap 持久化，避免 O(N) 同步写盘拖垮 OnConnected 超时或阻塞 Reconcile（D-126）。
func (a *Agent) ReplayResults(ctx context.Context, includeLast bool) {
	needPersist := false
	defer func() {
		if needPersist {
			a.persistPendingBestEffort(a.leaderContext())
		}
	}()
	for _, item := range a.snapshotReplay(includeLast) {
		if ctx.Err() != nil {
			return
		}
		if err := a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Result{Result: item.res}}); err == nil {
			if a.markResultDeliveredInMemory(item.instanceID, item.res) {
				needPersist = true
			}
		}
	}
}

// SetScheduleTimeout 根据 Pod 调度等待上限放宽单次实例操作的超时，避免 schedule_timeout 大于 15m 时提前按 TIMEOUT 中断而跳过撤回。
func (a *Agent) SetScheduleTimeout(d time.Duration) {
	if d > 0 {
		a.opTimeout = max(operationTimeout, d+5*time.Minute)
	}
}

// SetSender 设置回报结果用的发送方。
func (a *Agent) SetSender(s Sender) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sender = s
}

// Wait 等待进行中的操作结束（经 wgMu 与并发 HandleControl/startBuild/OnConnected 的 wg.Add 串行化，防止 WaitGroup 复用 panic，D-126）。
func (a *Agent) Wait() {
	a.wgMu.Lock()
	defer a.wgMu.Unlock()
	a.wg.Wait()
}

// ReconcileGuard 返回全量对账发送与实例操作共用的顺序锁。
func (a *Agent) ReconcileGuard() sync.Locker { return &a.reconcileMu }

func (a *Agent) lock(instanceID string) *sync.Mutex {
	a.mu.Lock()
	defer a.mu.Unlock()
	l, ok := a.locks[instanceID]
	if !ok {
		l = &sync.Mutex{}
		a.locks[instanceID] = l
	}
	return l
}

// HandleControl 实现 tunnel.ControlHandler：操作异步执行，完成后回报结果与实例状态。操作脱离隧道会话的取消信号，
// 连接中断不打断进行中的操作；期望状态写在 AgentInstance 中，重复下发同一尝试只会得到同一组资源。
func (a *Agent) HandleControl(sessionCtx context.Context, msg *tunnelv1.ControlMessage) {
	var (
		opID, instanceID, expectedRunOpID string
		fenceSeq                          uint64
		run                               func(ctx context.Context) error
		ensure, preempt                   bool
		isStop                            bool
		requireDurableStopAck             bool
		crBackedStopped                   bool
	)
	switch m := msg.GetPayload().(type) {
	case *tunnelv1.ControlMessage_Ensure:
		e := m.Ensure
		opID, instanceID, fenceSeq = e.GetOperationId(), e.GetInstanceId(), e.GetFenceSeq()
		spec := k8s.EnsureSpec{
			AttemptID: opID, FenceSeq: fenceSeq, InstanceID: instanceID, TenantID: e.GetTenantId(), ProjectID: e.GetProjectId(), Image: e.GetImage(),
			Resources: v1alpha1.InstanceResources{
				CPUMillis: e.GetLimits().GetCpuMillis(), MemoryBytes: e.GetLimits().GetMemoryBytes(), DiskBytes: e.GetLimits().GetDiskBytes(),
			},
			SandboxRuntime: e.GetSandboxRuntime(), Env: e.GetEnv(), Arch: e.GetArch(),
		}
		if ra := e.GetRegistryAuth(); ra.GetUsername() != "" {
			spec.Registry = &k8s.RegistryCredential{Server: ra.GetServer(), Username: ra.GetUsername(), Password: ra.GetPassword()}
		}
		ensure = true
		run = func(ctx context.Context) error {
			if a.egressProxy != nil {
				spec.EgressProxy = a.egressProxy(ctx)
			}
			ai, err := a.inst.Ensure(ctx, spec)
			if err != nil {
				return err
			}
			a.clearPendingWithdrawalIfNot(instanceID, opID, fenceSeq)
			if ai != nil && !ai.Spec.Running && ai.Spec.AttemptID == opID+withdrawSuffix {
				return a.finishWithdrawal(ctx, instanceID, opID, fenceSeq, "the pod was previously withdrawn after scheduling timeout")
			}
			return a.waitStarted(ctx, instanceID, opID, fenceSeq)
		}
	case *tunnelv1.ControlMessage_Stop:
		isStop = true
		opID, instanceID = m.Stop.GetOperationId(), m.Stop.GetInstanceId()
		expectedRunOpID = m.Stop.GetExpectedRunOpId()
		fenceSeq = m.Stop.GetFenceSeq()
		requireDurableStopAck = m.Stop.GetRequireDurableStopAck()
		grace := time.Duration(m.Stop.GetGraceSeconds()) * time.Second
		// 受保护 Stop 缺失 expected_run_op_id 将在派发前直接按 STOP_NOT_DISPATCHED 拒收，不得抢占/取消正在运行的 Ensure（D-126）。
		preempt = !requireDurableStopAck || expectedRunOpID != ""
		run = func(ctx context.Context) error {
			if requireDurableStopAck && expectedRunOpID == "" {
				return fmt.Errorf("%w: protected stop for %s requires expected_run_op_id", provider.ErrStopNotDispatched, instanceID)
			}
			var stopErr error
			if fs, ok := a.inst.(fencedStopper); ok {
				_, stopErr = fs.StopWithFence(ctx, instanceID, opID, expectedRunOpID, fenceSeq, grace)
			} else if es, ok := a.inst.(expectedRunStopper); ok {
				_, stopErr = es.StopWithExpectedRun(ctx, instanceID, opID, expectedRunOpID, grace)
			} else {
				if expectedRunOpID != "" {
					live, findErr := a.inst.FindDirect(ctx, instanceID)
					if findErr != nil && !errors.Is(findErr, k8s.ErrNotFound) {
						return fmt.Errorf("%w: inspect instance %s before stop: %w", provider.ErrStopNotDispatched, instanceID, findErr)
					}
					if findErr == nil && live != nil && live.Spec.Running && live.Spec.AttemptID != "" {
						if liveBase, _, hasSep := strings.Cut(live.Spec.AttemptID, "."); hasSep && liveBase != "" && liveBase != expectedRunOpID {
							return fmt.Errorf("%w: instance %s is running %s (expected %s)", provider.ErrStaleStop, instanceID, liveBase, expectedRunOpID)
						}
					}
				}
				_, stopErr = a.inst.Stop(ctx, instanceID, opID, grace)
			}
			if stopErr != nil {
				if errors.Is(stopErr, k8s.ErrNotFound) {
					a.clearPendingWithdrawal(instanceID, "")
					return nil // 直连 API 已确认实例不存在，视为已停止（与 Docker 目标一致）
				}
				return stopErr
			}
			a.clearPendingWithdrawal(instanceID, "")
			if err := a.waitStopped(ctx, instanceID, opID); err != nil {
				return err
			}
			fctx, fcancel := context.WithTimeout(a.leaderContext(), 5*time.Second)
			live, findErr := a.inst.FindDirect(fctx, instanceID)
			fcancel()
			if errors.Is(findErr, k8s.ErrNotFound) {
				return nil
			}
			if findErr != nil {
				return fmt.Errorf("confirm stopped %s: %w", instanceID, findErr)
			}
			if live == nil || live.Spec.Running || (opID != "" && live.Spec.AttemptID != opID) ||
				live.Status.Phase != v1alpha1.PhaseStopped || live.Status.ObservedAttemptID != opID {
				return fmt.Errorf("instance %s stop %s is not yet settled", instanceID, opID)
			}
			// 仅未进入 DeletionTimestamp 删除流程的 CR 才可视为 CR 持久背书；前台删除中的 CR 仍须走 ConfigMapResultStore 持久化（D-126）。
			crBackedStopped = isSettledStoppedCR(live, opID)
			return nil
		}
	case *tunnelv1.ControlMessage_Delete:
		opID, instanceID, fenceSeq = m.Delete.GetOperationId(), m.Delete.GetInstanceId(), m.Delete.GetFenceSeq()
		preempt = true
		run = func(ctx context.Context) error {
			var err error
			if fd, ok := a.inst.(fencedDeleter); ok {
				err = fd.DeleteWithFence(ctx, instanceID, opID, fenceSeq)
			} else {
				err = a.inst.Delete(ctx, instanceID, opID)
			}
			if err != nil {
				return err
			}
			a.clearPendingWithdrawal(instanceID, "")
			return a.inst.WaitGone(ctx, instanceID)
		}
	case *tunnelv1.ControlMessage_RunImageBuild:
		a.startBuild(sessionCtx, m.RunImageBuild)
		return
	case *tunnelv1.ControlMessage_CancelImageBuild:
		a.cancelBuild(m.CancelImageBuild.GetBuildId(), m.CancelImageBuild.GetReason())
		return
	case *tunnelv1.ControlMessage_NodeSettings:
		// 节点设置（镜像回收阈值）只用于 Docker / SSH 节点：K8s 节点的镜像由 kubelet 回收。
		a.logger.Debug("node settings ignored on kubernetes", "version", m.NodeSettings.GetVersion())
		return
	case *tunnelv1.ControlMessage_EgressPolicy:
		if a.egressPolicy == nil {
			a.logger.Debug("egress policy ignored: the egress proxy is not enabled", "version", m.EgressPolicy.GetVersion())
			return
		}
		a.egressPolicy(m.EgressPolicy)
		return
	default:
		a.logger.Warn("ignoring unknown control message", "type", fmt.Sprintf("%T", msg.GetPayload()))
		return
	}
	if preempt && isStop && opID != "" {
		if cached, _, staleReason := a.checkCachedStop(instanceID, opID, expectedRunOpID, fenceSeq); cached != nil || staleReason != "" {
			// 已存在确定性结果（Ok=true 或确定性拒收）或已被更高围栏/尝试淘汰的重复/迟到 Stop 将直接短路返回，
			// 绝不得抢占/取消更新的进行中 Ensure（D-126）。
			preempt = false
		}
	}
	if preempt {
		a.preemptEnsure(instanceID, opID, expectedRunOpID, fenceSeq, false)
	} else if ensure {
		a.preemptEnsure(instanceID, opID, "", fenceSeq, true)
	}
	// 脱离单次隧道会话 sessionCtx 取消，同时绑定选主生命周期 leaderCtx：
	// 隧道闪断不打断在途操作，但选主丢失或滚动停机立即中止等待，防止卡死 agent.Wait() 拖延 Lease 释放或失主后继续改写 CR（D-126）。
	opParentCtx := a.leaderContext()
	if opParentCtx.Err() != nil {
		return
	}
	baseCtx, baseCancel := context.WithCancel(opParentCtx)
	var (
		untrack     func()
		ensureEntry *inFlightEnsure
	)
	if ensure {
		ensureEntry, untrack = a.trackEnsure(instanceID, opID, fenceSeq, baseCancel)
	}
	a.wgMu.Lock()
	if opParentCtx.Err() != nil {
		a.wgMu.Unlock()
		if untrack != nil {
			untrack()
		}
		baseCancel()
		return
	}
	a.wg.Add(1)
	a.wgMu.Unlock()
	go func() {
		defer a.wg.Done()
		defer baseCancel()
		if untrack != nil {
			defer untrack()
		}
		l := a.lock(instanceID)
		l.Lock()
		defer l.Unlock()
		if opParentCtx.Err() != nil {
			return
		}
		if isStop && opID != "" {
			// 同一 Stop 尝试编号若已存在确定性结果（Ok=true 或 STALE_STOP/STOP_NOT_DISPATCHED/ATTEMPT_SUPERSEDED），
			// 或已被缓存中更高围栏/更新尝试淘汰（例如 op_R.1 晚于已记录的 op_R.2 STOP_NOT_DISPATCHED 到达，而 CR 仍保持运行未改写），
			// 绝不再次执行集群 Stop 变更（避免误停已解除排空的存活实例），直接回报权威结果或 ATTEMPT_SUPERSEDED（D-126）。
			if cached, durable, staleReason := a.checkCachedStop(instanceID, opID, expectedRunOpID, fenceSeq); cached != nil {
				a.reportOperationWithRun(opParentCtx, instanceID, expectedRunOpID, fenceSeq, cached, requireDurableStopAck, !durable, false, false)
				return
			} else if staleReason != "" {
				staleRes := &tunnelv1.OperationResult{OperationId: opID, Ok: false, ErrorCode: "ATTEMPT_SUPERSEDED", Message: staleReason}
				a.reportOperationWithRun(opParentCtx, instanceID, expectedRunOpID, fenceSeq, staleRes, requireDurableStopAck, false, false, false)
				return
			}
		}
		timeout := a.opTimeout
		if timeout <= 0 {
			timeout = operationTimeout
		}
		ctx, cancel := context.WithTimeout(baseCtx, timeout)
		defer cancel()
		err := run(ctx)
		if opParentCtx.Err() != nil {
			return
		}
		wasPreempted := false
		if ensureEntry != nil {
			a.mu.Lock()
			wasPreempted = ensureEntry.preempted
			a.mu.Unlock()
		}
		res := &tunnelv1.OperationResult{OperationId: opID, Ok: err == nil}
		if err != nil {
			res.ErrorCode, res.Message = errorCode(err), err.Error()
			a.logger.Warn("instance operation failed", "operation_id", opID, "instance_id", instanceID, "error", err)
		}
		ambiguousStopErr := isStop && !res.GetOk() && !isDefinitiveStopRejection(res.GetErrorCode())
		a.reportOperationWithRun(opParentCtx, instanceID, expectedRunOpID, fenceSeq, res, requireDurableStopAck, crBackedStopped, wasPreempted, ambiguousStopErr)
	}()
}

// trackEnsure 登记实例已入队或进行中的启动尝试，返回条目与注销函数。
func (a *Agent) trackEnsure(instanceID, attemptID string, fenceSeq uint64, cancel context.CancelFunc) (*inFlightEnsure, func()) {
	entry := &inFlightEnsure{attemptID: attemptID, fenceSeq: fenceSeq, cancel: cancel}
	a.mu.Lock()
	a.ensuring[instanceID] = append(a.ensuring[instanceID], entry)
	a.mu.Unlock()
	return entry, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		list := a.ensuring[instanceID]
		for i, e := range list {
			if e == entry {
				list = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(list) == 0 {
			delete(a.ensuring, instanceID)
		} else {
			a.ensuring[instanceID] = list
		}
	}
}

// preemptEnsure 在同一把锁下按围栏序号与命令序号判断是否有权结束进行中的启动：
//   - Stop / Delete（sameOpNewerOnly=false）仅在自身未被当前启动覆盖时取消它；
//   - Ensure（sameOpNewerOnly=true）仅在自身覆盖当前启动时取消上一轮卡住的启动。
func (a *Agent) preemptEnsure(instanceID, incomingAttemptID, expectedRunOpID string, incomingFenceSeq uint64, sameOpNewerOnly bool) {
	var cancels []context.CancelFunc
	a.mu.Lock()
	for _, entry := range a.ensuring[instanceID] {
		if sameOpNewerOnly {
			if k8s.IsSupersededAttempt(entry.attemptID, entry.fenceSeq, incomingAttemptID, incomingFenceSeq) {
				entry.preempted = true
				cancels = append(cancels, entry.cancel)
			}
		} else {
			entryBase, _, hasSep := strings.Cut(entry.attemptID, ".")
			if expectedRunOpID != "" && hasSep && entryBase != "" && entryBase != expectedRunOpID {
				continue
			}
			// 先校验同操作尝试序号与权威 fenceSeq：旧序号或旧 fenceSeq 绝不可抢占取消较新的 Ensure（D-126）。
			if k8s.IsOlderSameOperation(incomingAttemptID, entry.attemptID) {
				continue
			}
			if incomingFenceSeq > 0 && entry.fenceSeq > 0 {
				if incomingFenceSeq < entry.fenceSeq {
					continue
				}
				entry.preempted = true
				cancels = append(cancels, entry.cancel)
				continue
			}
			targetsEntry := expectedRunOpID != "" && hasSep && entryBase == expectedRunOpID
			if targetsEntry || !k8s.IsSupersededSameOperation(incomingAttemptID, entry.attemptID) {
				entry.preempted = true
				cancels = append(cancels, entry.cancel)
			}
		}
	}
	a.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// errFailed 包装 AgentInstance 回报的失败阶段。
var errFailed = errors.New("instance failed")

// errUnschedulable 表示实例 Pod 在等待时间内没有被调度，且已确认撤回完成。
var errUnschedulable = errors.New("instance pod was not scheduled in time")

// errUnschedulableWithdrawFailed 表示实例 Pod 等待调度超时后，撤回或确认停止失败。
var errUnschedulableWithdrawFailed = errors.New("instance pod was not scheduled in time and withdrawal could not be confirmed")

func (a *Agent) wait(ctx context.Context, instanceID, attemptID string, progress func(*v1alpha1.AgentInstance)) error {
	r, err := a.inst.WaitResult(ctx, instanceID, attemptID, progress)
	if err != nil {
		return err
	}
	if r.Unschedulable() {
		return fmt.Errorf("%w: %s", errUnschedulable, r.Message)
	}
	if !r.OK() {
		return fmt.Errorf("%w: %s", errFailed, r.Message)
	}
	return nil
}

func (a *Agent) waitStopped(ctx context.Context, instanceID, attemptID string) error {
	r, err := a.inst.WaitStopped(ctx, instanceID, attemptID)
	if errors.Is(err, k8s.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !r.OK() {
		return fmt.Errorf("%w: %s", errFailed, r.Message)
	}
	return nil
}

// waitStarted 等待启动结果。Pod 进入或离开调度等待时立即回报一次实例状态，控制面据此及时显示和清除等待原因。
// 等待超时后撤回这次启动并确认停止（StatefulSet 缩到 0，卷保留）：撤回确认成功后附带 DetailUnschedulableWithdrawn 回报
// UNSCHEDULABLE；撤回或确认失败时回报带 [withdraw_pending] 的 UNSCHEDULABLE（新版控制面持久转入停止阶段重试，且集群侧在对账/心跳中自愈收敛）。
func (a *Agent) waitStarted(ctx context.Context, instanceID, attemptID string, fenceSeq uint64) error {
	reported := ""
	wasWaiting := false
	err := a.wait(ctx, instanceID, attemptID, func(ai *v1alpha1.AgentInstance) {
		waiting := strings.HasPrefix(ai.Status.Message, k8s.MessageWaitingForScheduling)
		if waiting {
			if ai.Status.Message == reported {
				return
			}
			reported, wasWaiting = ai.Status.Message, true
			_ = a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: statusOf(ai)}})
			return
		}
		if wasWaiting {
			reported, wasWaiting = "", false
			_ = a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: statusOf(ai)}})
		}
	})
	if !errors.Is(err, errUnschedulable) {
		return err
	}
	diag := strings.TrimSpace(strings.TrimPrefix(err.Error(), errUnschedulable.Error()+":"))
	return a.finishWithdrawal(ctx, instanceID, attemptID, fenceSeq, diag)
}

func (a *Agent) finishWithdrawal(_ context.Context, instanceID, attemptID string, fenceSeq uint64, diag string) error {
	withdrawID := attemptID + withdrawSuffix
	wctx, cancel := context.WithTimeout(a.leaderContext(), 30*time.Second)
	defer cancel()
	cur, _, stopErr := a.inst.WithdrawAttempt(wctx, instanceID, attemptID, "", withdrawID)
	if stopErr != nil {
		if errors.Is(stopErr, k8s.ErrNotFound) {
			a.clearPendingWithdrawal(instanceID, attemptID)
			return fmt.Errorf("%w: %s%s", errUnschedulable, provider.DetailUnschedulableWithdrawn, diag)
		}
		a.rememberPendingWithdrawal(instanceID, attemptID, fenceSeq)
		return fmt.Errorf("%w: [withdraw_pending] withdraw the unscheduled pod (%s): %v", errUnschedulable, diag, stopErr)
	}
	// 仅当实时 CR 已被真正的新尝试接管（优先按绑定 fence_seq 判定，兼容回退 ULID，且既不是原 attemptID 也不是本次 withdrawID）时才跳过停止等待并保护新 Pod；
	// 若实时 CR 仍处于本次 withdrawID 或原 attemptID，一律经统一停止判定在直连读取上复核。
	if cur != nil && cur.Spec.AttemptID != attemptID && cur.Spec.AttemptID != withdrawID &&
		!k8s.IsSupersededAttempt(cur.Spec.AttemptID, k8s.FenceSeqForAttempt(cur.Annotations, cur.Spec.AttemptID), attemptID, fenceSeq) {
		a.clearPendingWithdrawal(instanceID, attemptID)
		return fmt.Errorf("%w: %s%s", errUnschedulable, provider.DetailUnschedulableWithdrawn, diag)
	}
	waitErr := a.waitStopped(wctx, instanceID, withdrawID)
	fctx, fcancel := context.WithTimeout(a.leaderContext(), 5*time.Second)
	live, findErr := a.inst.FindDirect(fctx, instanceID)
	fcancel()
	if errors.Is(findErr, k8s.ErrNotFound) {
		a.clearPendingWithdrawal(instanceID, attemptID)
		return fmt.Errorf("%w: %s%s", errUnschedulable, provider.DetailUnschedulableWithdrawn, diag)
	}
	if findErr != nil || live == nil {
		a.rememberPendingWithdrawal(instanceID, attemptID, fenceSeq)
		if waitErr != nil {
			return fmt.Errorf("%w: [withdraw_pending] confirm withdrawal of the unscheduled pod (%s): %v", errUnschedulable, diag, waitErr)
		}
		return fmt.Errorf("%w: [withdraw_pending] verify withdrawn state (%s): %v", errUnschedulable, diag, findErr)
	}
	if live.Spec.AttemptID != attemptID && live.Spec.AttemptID != withdrawID &&
		!k8s.IsSupersededAttempt(live.Spec.AttemptID, k8s.FenceSeqForAttempt(live.Annotations, live.Spec.AttemptID), attemptID, fenceSeq) {
		a.clearPendingWithdrawal(instanceID, attemptID)
		return fmt.Errorf("%w: %s%s", errUnschedulable, provider.DetailUnschedulableWithdrawn, diag)
	}
	if withdrawalSettledStopped(live, withdrawID) {
		a.clearPendingWithdrawal(instanceID, attemptID)
		return fmt.Errorf("%w: %s%s", errUnschedulable, provider.DetailUnschedulableWithdrawn, diag)
	}
	a.rememberPendingWithdrawal(instanceID, attemptID, fenceSeq)
	if waitErr != nil {
		return fmt.Errorf("%w: [withdraw_pending] confirm withdrawal of the unscheduled pod (%s): %v", errUnschedulable, diag, waitErr)
	}
	return fmt.Errorf("%w: [withdraw_pending] withdrawal still settling (%s): spec_attempt=%s phase=%s observed=%s",
		errUnschedulable, diag, live.Spec.AttemptID, live.Status.Phase, live.Status.ObservedAttemptID)
}

func withdrawalSettledStopped(ai *v1alpha1.AgentInstance, withdrawID string) bool {
	return ai != nil &&
		!ai.Spec.Running &&
		ai.Spec.AttemptID == withdrawID &&
		ai.Status.Phase == v1alpha1.PhaseStopped &&
		ai.Status.ObservedAttemptID == withdrawID
}

func (a *Agent) rememberPendingWithdrawal(instanceID, attemptID string, fenceSeq uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if cur, ok := a.pendingWithdrawals[instanceID]; ok && cur.attemptID == attemptID && fenceSeq == 0 {
		fenceSeq = cur.fenceSeq
	}
	a.pendingWithdrawals[instanceID] = pendingWithdrawal{attemptID: attemptID, fenceSeq: fenceSeq}
}

func (a *Agent) clearPendingWithdrawal(instanceID, attemptID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if attemptID == "" || a.pendingWithdrawals[instanceID].attemptID == attemptID {
		delete(a.pendingWithdrawals, instanceID)
	}
}

func (a *Agent) clearPendingWithdrawalIfNot(instanceID, activeAttemptID string, activeFenceSeq uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if cur, ok := a.pendingWithdrawals[instanceID]; ok && cur.attemptID != "" && cur.attemptID != activeAttemptID &&
		!k8s.IsSupersededAttempt(activeAttemptID, activeFenceSeq, cur.attemptID, cur.fenceSeq) {
		delete(a.pendingWithdrawals, instanceID)
	}
}

func (a *Agent) pendingWithdrawalEntry(instanceID string) pendingWithdrawal {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pendingWithdrawals[instanceID]
}

func (a *Agent) pendingWithdrawal(instanceID string) string {
	return a.pendingWithdrawalEntry(instanceID).attemptID
}

func (a *Agent) pendingWithdrawalIDs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.pendingWithdrawals) == 0 {
		return nil
	}
	ids := make([]string, 0, len(a.pendingWithdrawals))
	for id := range a.pendingWithdrawals {
		ids = append(ids, id)
	}
	return ids
}

// withdrawSuffix 区分撤回启动的尝试编号与控制面下发的尝试编号。
const withdrawSuffix = k8s.WithdrawSuffix

// statusTimeout 限制操作结束后读取实例状态的时间。
const statusTimeout = 10 * time.Second

func (a *Agent) reportOperation(ctx context.Context, instanceID string, fenceSeq uint64, res *tunnelv1.OperationResult, requireDurableStopAck, crBackedStopped, wasPreempted, ambiguousStopErr bool) {
	a.reportOperationWithRun(ctx, instanceID, "", fenceSeq, res, requireDurableStopAck, crBackedStopped, wasPreempted, ambiguousStopErr)
}

func (a *Agent) reportOperationWithRun(ctx context.Context, instanceID, expectedRunOpID string, fenceSeq uint64, res *tunnelv1.OperationResult, requireDurableStopAck, crBackedStopped, wasPreempted, ambiguousStopErr bool) {
	a.reconcileMu.RLock()
	defer a.reconcileMu.RUnlock()
	if ctx.Err() != nil {
		return
	}
	var (
		prefetchedStatus *tunnelv1.InstanceStatus
		hasPrefetched    bool
	)
	var alreadyPersistedDurable bool
	if res.GetOperationId() != "" {
		// 统一核对同一尝试编号是否已有不可降级的权威结果（Ok=true 或确定性拒收 STALE_STOP/STOP_NOT_DISPATCHED/ATTEMPT_SUPERSEDED）：
		//  - 若新结果不可覆盖既有权威结果（canReplaceOperatorResult==false），改用既有权威结果（防低优先级错误写死 PG node_result）；
		//  - 若既有权威结果已以 durableRequired && persisted 落盘 ConfigMap，跳过重复强制写盘，防止瞬态 ConfigMap 503 降级为 STATE_PERSIST_ERROR（D-126）。
		a.mu.Lock()
		var (
			existing      *trackedOperatorResult
			isUndelivered bool
		)
		pr := a.pendingResults[instanceID]
		lr := a.lastResults[instanceID]
		if pr != nil && pr.res != nil && pr.res.GetOperationId() == res.GetOperationId() {
			existing = pr
			isUndelivered = true
		} else if lr != nil && lr.res != nil && lr.res.GetOperationId() == res.GetOperationId() {
			existing = lr
		}
		if existing != nil && !existing.ambiguousStopErr {
			sameOutcome := existing.res.GetOk() == res.GetOk() && existing.res.GetErrorCode() == res.GetErrorCode()
			lastAlsoPersisted := lr != nil && lr.res != nil && !lr.ambiguousStopErr &&
				lr.res.GetOperationId() == existing.res.GetOperationId() &&
				lr.res.GetOk() == existing.res.GetOk() &&
				lr.res.GetErrorCode() == existing.res.GetErrorCode() &&
				lr.durableRequired && lr.persisted
			existingPersistedDurable := (existing.durableRequired && existing.persisted) || lastAlsoPersisted
			if !canReplaceOperatorResult(existing, res.GetOperationId(), fenceSeq, res, wasPreempted, isUndelivered) {
				res = cloneOperationResult(existing.res)
				crBackedStopped = !existing.durableRequired
				alreadyPersistedDurable = existingPersistedDurable
				ambiguousStopErr = false
			} else if sameOutcome && existingPersistedDurable {
				crBackedStopped = false
				alreadyPersistedDurable = true
				ambiguousStopErr = false
			}
		}
		a.mu.Unlock()
	}
	var crStoppingOrDeleting bool
	if ambiguousStopErr && res.GetOperationId() != "" {
		statusCtx, cancel := context.WithTimeout(ctx, statusTimeout)
		ai, err := a.inst.FindDirect(statusCtx, instanceID)
		cancel()
		switch {
		case errors.Is(err, k8s.ErrNotFound):
			prefetchedStatus = &tunnelv1.InstanceStatus{InstanceId: instanceID, State: StateMissing}
			hasPrefetched = true
			// 直连 API 已确认 CR 不存在，升级为 Ok=true（非 CR 支撑：当 requireDurableStopAck 为真时须经 ConfigMap 持久化再发送，D-126）。
			res = &tunnelv1.OperationResult{OperationId: res.GetOperationId(), Ok: true}
			crBackedStopped = false
			ambiguousStopErr = false
			a.clearPendingWithdrawal(instanceID, "")
		case err == nil && ai != nil:
			prefetchedStatus = statusOf(ai)
			hasPrefetched = true
			if isStoppedAttemptCR(ai, res.GetOperationId()) {
				res = &tunnelv1.OperationResult{OperationId: res.GetOperationId(), Ok: true}
				crBackedStopped = ai.DeletionTimestamp.IsZero()
				ambiguousStopErr = false
				a.clearPendingWithdrawal(instanceID, "")
			} else if !ai.DeletionTimestamp.IsZero() || (!ai.Spec.Running && ai.Spec.AttemptID == res.GetOperationId()) {
				// CR 正在前台删除中，或 Stop 补丁已写入 CR 且 Pod 正在停机收敛中：
				// 暂不把含糊错误写死 PG 一次性 node_result 槽位，留待后续 Reconcile 确认停机/删除后升级为 Ok=true（D-126）。
				crStoppingOrDeleting = true
			}
		}
	}
	// 仅对明确的非 CR 支撑 Stop 结果（Ok=true 且无 CR 支撑，或 STALE_STOP/STOP_NOT_DISPATCHED/ATTEMPT_SUPERSEDED 确定性拒收）要求发送前落盘 ConfigMap；
	// 含糊的停机后错误（TIMEOUT/PROVIDER_ERROR）既不占 durable 预算，也不先于 Reconcile 重放，待 CR 收敛后直接升级为 Ok=true（D-126）。
	needPreSendPersist := requireDurableStopAck && !crBackedStopped && !wasPreempted && !ambiguousStopErr && !alreadyPersistedDurable && a.hasResultStore()
	recorded, persisted, perr := a.recordResultForReplayWithRun(a.leaderContext(), instanceID, expectedRunOpID, fenceSeq, res, needPreSendPersist, wasPreempted, ambiguousStopErr, requireDurableStopAck)
	if ctx.Err() != nil || errors.Is(perr, ErrResultStoreFenced) {
		// 选主已取消或已被新 Leader 围栏接管：绝不降级发送 STATE_PERSIST_ERROR 或 InstanceStatus，避免写死控制面一次性 node_result 槽位（D-126）。
		a.logger.Warn("suppressing operation report after leader loss or result store fence",
			"operation_id", res.GetOperationId(), "instance_id", instanceID, "ctx_err", ctx.Err(), "persist_err", perr)
		return
	}
	if needPreSendPersist && (perr != nil || !persisted) {
		// 仅当结果是 STALE_STOP / ATTEMPT_SUPERSEDED 且 ConfigMap 中已持久落盘更高围栏/更新尝试覆盖该 opID 时，才允许跳过重复落盘直接回报；
		// 其余任何未能落盘（含 !canPend 返回 persisted=false, perr=nil）的受保护 Stop 一律 fail-closed 降级为 STATE_PERSIST_ERROR，
		// 严禁对外发送未落盘且未缓存的 STOP_NOT_DISPATCHED / Ok=true（D-126）。
		durablyCoveredStale := perr == nil && !res.GetOk() &&
			(res.GetErrorCode() == provider.CodeStaleStop || res.GetErrorCode() == "ATTEMPT_SUPERSEDED") &&
			a.isDurablySupersededInStore(instanceID, res.GetOperationId(), expectedRunOpID, fenceSeq)
		if !durablyCoveredStale {
			a.logger.Error("persist durable operator stop result failed; downgrading to STATE_PERSIST_ERROR",
				"operation_id", res.GetOperationId(), "instance_id", instanceID, "persisted", persisted, "error", perr)
			reason := "result not persisted to operator result store"
			if perr != nil {
				reason = perr.Error()
			}
			res = &tunnelv1.OperationResult{
				OperationId: res.GetOperationId(),
				Ok:          false,
				ErrorCode:   "STATE_PERSIST_ERROR",
				Message:     fmt.Sprintf("failed to persist durable stop result (%s): %s", res.GetErrorCode(), reason),
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	// 若 FindDirect 也瞬态失败未能确认 CR 状态（!hasPrefetched），或 CR 正在删除/受保护停机收敛中（crStoppingOrDeleting），
	// 暂不把含糊停机错误写入 PG 一次性 node_result 槽位，留待后续 Reconcile 核实升级（仅转发最新状态，D-126）。
	if ambiguousStopErr && (!hasPrefetched || crStoppingOrDeleting) {
		if hasPrefetched {
			_ = a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: prefetchedStatus}})
		}
		return
	}
	if err := a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Result{Result: res}}); err == nil {
		if recorded {
			a.markResultDelivered(instanceID, res)
		}
	} else if recorded && !persisted && !ambiguousStopErr && a.hasResultStore() {
		a.persistPendingBestEffort(a.leaderContext())
	}
	if ctx.Err() != nil {
		return
	}
	if hasPrefetched {
		_ = a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: prefetchedStatus}})
		return
	}
	statusCtx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	ai, err := a.inst.FindDirect(statusCtx, instanceID)
	var st *tunnelv1.InstanceStatus
	switch {
	case errors.Is(err, k8s.ErrNotFound):
		st = &tunnelv1.InstanceStatus{InstanceId: instanceID, State: StateMissing}
	case err != nil:
		return
	default:
		st = statusOf(ai)
	}
	_ = a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: st}})
}

// isSupersededByExistingResult 判断 incoming (opID, fenceSeq) 是否已被 existing 淘汰：
// 与 k8s.Cluster.StopWithFence（targetsLiveRun）及 preemptEnsure（targetsEntry）保持一致：
// 当 incoming 明确瞄准 existing 的运行代次（expectedRunOpID == opBaseFromAttempt(existingOpID) 且非同操作旧尝试）时，
// 仅在双方均携带非零 fenceSeq 且 incomingFenceSeq < existingFenceSeq 时才视作过期，避免 N-1(fence=0) 跨副本时钟偏差下按 ULID 误拒合法 Stop（D-126）。
func isSupersededByExistingResult(incomingOpID, expectedRunOpID string, incomingFenceSeq uint64, existingOpID string, existingFenceSeq uint64) bool {
	if expectedRunOpID != "" && opBaseFromAttempt(existingOpID) == expectedRunOpID && opBaseFromAttempt(incomingOpID) != expectedRunOpID {
		if incomingFenceSeq > 0 && existingFenceSeq > 0 {
			return incomingFenceSeq < existingFenceSeq
		}
		return false
	}
	return k8s.IsSupersededAttempt(incomingOpID, incomingFenceSeq, existingOpID, existingFenceSeq)
}

// checkCachedStop 在执行 Stop 之前核对内存/ConfigMap 重载缓存：
//  1. 若存在同一 opID 的确定性结果（Ok=true 或确定性拒收），直接返回该缓存结果；
//  2. 若缓存中已存在淘汰该 (opID, fenceSeq) 的更高围栏/更新尝试记录（且并非本 Stop 明确瞄准的 expectedRunOpID），返回 staleReason 以 ATTEMPT_SUPERSEDED 拦下迟到 Stop（D-126）。
func (a *Agent) checkCachedStop(instanceID, opID, expectedRunOpID string, fenceSeq uint64) (cached *tunnelv1.OperationResult, durable bool, staleReason string) {
	if instanceID == "" || opID == "" {
		return nil, false, ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	checkExact := func(tr *trackedOperatorResult) (*tunnelv1.OperationResult, bool) {
		if tr == nil || tr.res == nil || tr.ambiguousStopErr || tr.res.GetOperationId() != opID {
			return nil, false
		}
		if tr.res.GetOk() || isDefinitiveStopRejection(tr.res.GetErrorCode()) {
			return cloneOperationResult(tr.res), tr.durableRequired
		}
		return nil, false
	}
	if res, dur := checkExact(a.pendingResults[instanceID]); res != nil {
		return res, dur, ""
	}
	if res, dur := checkExact(a.lastResults[instanceID]); res != nil {
		return res, dur, ""
	}
	for _, tr := range []*trackedOperatorResult{a.pendingResults[instanceID], a.lastResults[instanceID]} {
		if tr == nil || tr.res == nil || tr.res.GetOperationId() == "" || tr.res.GetOperationId() == opID {
			continue
		}
		if isSupersededByExistingResult(opID, expectedRunOpID, fenceSeq, tr.res.GetOperationId(), tr.fenceSeq) {
			return nil, false, fmt.Sprintf("stop %s (fence=%d) superseded by cached %s (fence=%d)",
				opID, fenceSeq, tr.res.GetOperationId(), tr.fenceSeq)
		}
	}
	return nil, false, ""
}

// isDurablySupersededInStore 判断 ConfigMapResultStore 中是否已有已持久落盘的更高围栏/更新尝试记录覆盖该 (opID, fenceSeq)，
// 用于确认被淘汰的 STALE_STOP / ATTEMPT_SUPERSEDED 即使在 Operator 重启后仍必然被 checkCachedStop 拒收（D-126）。
func (a *Agent) isDurablySupersededInStore(instanceID, opID, expectedRunOpID string, fenceSeq uint64) bool {
	if instanceID == "" || opID == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, tr := range []*trackedOperatorResult{a.pendingResults[instanceID], a.lastResults[instanceID]} {
		if tr == nil || tr.res == nil || !tr.persisted || tr.res.GetOperationId() == "" || tr.res.GetOperationId() == opID {
			continue
		}
		if isSupersededByExistingResult(opID, expectedRunOpID, fenceSeq, tr.res.GetOperationId(), tr.fenceSeq) {
			return true
		}
	}
	return false
}

func (a *Agent) hasResultStore() bool {
	a.storeMu.Lock()
	ok := a.resultStore != nil
	a.storeMu.Unlock()
	return ok
}

func cloneOperationResult(res *tunnelv1.OperationResult) *tunnelv1.OperationResult {
	if res == nil {
		return nil
	}
	return &tunnelv1.OperationResult{
		OperationId: res.GetOperationId(),
		Ok:          res.GetOk(),
		ErrorCode:   res.GetErrorCode(),
		Message:     res.GetMessage(),
	}
}

func opBaseFromAttempt(attemptID string) string {
	if base, _, ok := strings.Cut(attemptID, "."); ok && base != "" {
		return base
	}
	return attemptID
}

func isStrictlyNewerOperatorOp(incomingOpID string, incomingFenceSeq uint64, existingOpID string, existingFenceSeq uint64) bool {
	if incomingFenceSeq > 0 && existingFenceSeq > 0 {
		return incomingFenceSeq > existingFenceSeq
	}
	return k8s.IsSupersededSameOperation(existingOpID, incomingOpID)
}

func canReplaceOperatorResult(existing *trackedOperatorResult, incomingOpID string, incomingFenceSeq uint64, incoming *tunnelv1.OperationResult, wasPreempted, isUndelivered bool) bool {
	return canReplaceOperatorResultForRun(existing, incomingOpID, "", incomingFenceSeq, incoming, wasPreempted, isUndelivered)
}

func canReplaceOperatorResultForRun(existing *trackedOperatorResult, incomingOpID, expectedRunOpID string, incomingFenceSeq uint64, incoming *tunnelv1.OperationResult, wasPreempted, isUndelivered bool) bool {
	if existing == nil || existing.res == nil || existing.res.GetOperationId() == "" {
		return true
	}
	if existing.res.GetOperationId() == incomingOpID {
		// 同一尝试编号的重复交付：绝不允许瞬态失败覆盖已成功的 Ok=true，也不允许非同类错误覆盖已确认的 STALE_STOP / ATTEMPT_SUPERSEDED（D-126）。
		if existing.res.GetOk() && !incoming.GetOk() {
			return false
		}
		if !existing.res.GetOk() && isDefinitiveStopRejection(existing.res.GetErrorCode()) {
			// 已确认的确定性拒收（STALE_STOP / STOP_NOT_DISPATCHED / ATTEMPT_SUPERSEDED）不得被同尝试的其他错误或反转 Ok=true 覆写（D-126）。
			return !incoming.GetOk() && incoming.GetErrorCode() == existing.res.GetErrorCode()
		}
		return true
	}
	if isSupersededByExistingResult(incomingOpID, expectedRunOpID, incomingFenceSeq, existing.res.GetOperationId(), existing.fenceSeq) {
		return false
	}
	if opBaseFromAttempt(incomingOpID) == opBaseFromAttempt(existing.res.GetOperationId()) {
		// IsSupersededAttempt 已排除了 inSeq < exSeq；同一多阶段操作内更高序号的尝试（如 Stop .1 -> Ensure .2 或 Ensure .1 -> Stop .2）允许替换。
		return true
	}
	if wasPreempted {
		return false
	}
	if expectedRunOpID != "" && opBaseFromAttempt(existing.res.GetOperationId()) == expectedRunOpID {
		// Stop 明确瞄准既有运行代次（由控制面 agent_instances.last_ensure_op_id 派生，因果上必晚于该 Ensure；
		// 且上方 isSupersededByExistingResult 已拦住非零围栏倒退与同操作旧尝试）：无论既有 Ensure 是否已送达或伴随 N-1 时钟偏差，均允许替换（D-126）。
		return true
	}
	// 无围栏 N-1 结果绝不得覆盖带围栏的未送达结果；对已送达带围栏结果须 ULID 严格更新（D-126）。
	if incomingFenceSeq == 0 && existing.fenceSeq > 0 {
		if isUndelivered {
			return false
		}
		return k8s.IsSupersededSameOperation(existing.res.GetOperationId(), incomingOpID)
	}
	if !incoming.GetOk() && isDefinitiveStopRejection(incoming.GetErrorCode()) {
		if incomingFenceSeq > 0 && existing.fenceSeq == 0 && !isUndelivered {
			// 带围栏的确定性拒收（STALE_STOP/STOP_NOT_DISPATCHED/ATTEMPT_SUPERSEDED）可替换已送达的同毫秒 N-1 结果，
			// 但不得覆盖未送达 pendingResults，且仍拒绝早于其 ULID 的迟到请求（D-126）。
			return !k8s.IsSupersededSameOperation(incomingOpID, existing.res.GetOperationId())
		}
		return isStrictlyNewerOperatorOp(incomingOpID, incomingFenceSeq, existing.res.GetOperationId(), existing.fenceSeq)
	}
	return true
}

func (a *Agent) promoteResultOrderLocked(instanceID string) {
	for i, id := range a.resultOrder {
		if id == instanceID {
			a.resultOrder = append(append(a.resultOrder[:i], a.resultOrder[i+1:]...), instanceID)
			return
		}
	}
	for len(a.resultOrder) >= maxTrackedOperatorResults {
		evicted := false
		// 第一轮：优先淘汰最旧的非待送达且非 durableRequired 的条目，禁止普通 Ensure 风暴或日常轮转挤掉受保护 Stop 回执（D-126）。
		for i, id := range a.resultOrder {
			if _, isPending := a.pendingResults[id]; isPending {
				continue
			}
			if lr := a.lastResults[id]; lr != nil && lr.durableRequired {
				continue
			}
			a.resultOrder = append(a.resultOrder[:i], a.resultOrder[i+1:]...)
			delete(a.lastResults, id)
			evicted = true
			break
		}
		if evicted {
			continue
		}
		// 第二轮：仅当 durableRequired 已送达条目自身达到容量上限时，才淘汰最旧的 durableRequired 非待送达条目；
		// 断线风暴产生的非 durable 待送达条目不得挤掉任何 durableRequired 已送达回执（D-126）。
		durableLastCount := 0
		oldestDurableIdx := -1
		for i, id := range a.resultOrder {
			if _, isPending := a.pendingResults[id]; isPending {
				continue
			}
			if lr := a.lastResults[id]; lr != nil && lr.durableRequired {
				durableLastCount++
				if oldestDurableIdx < 0 {
					oldestDurableIdx = i
				}
			}
		}
		if durableLastCount >= maxTrackedOperatorResults && oldestDurableIdx >= 0 {
			id := a.resultOrder[oldestDurableIdx]
			a.resultOrder = append(a.resultOrder[:oldestDurableIdx], a.resultOrder[oldestDurableIdx+1:]...)
			delete(a.lastResults, id)
			continue
		}
		break
	}
	a.resultOrder = append(a.resultOrder, instanceID)
}

func (a *Agent) putResultLocked(instanceID string, entry *trackedOperatorResult, setPending bool) {
	a.promoteResultOrderLocked(instanceID)
	a.lastResults[instanceID] = entry
	if setPending {
		a.pendingResults[instanceID] = entry
	}
}

func (a *Agent) recordResultForReplay(ctx context.Context, instanceID string, fenceSeq uint64, res *tunnelv1.OperationResult, persistBeforeSend, wasPreempted bool) (recorded, persisted bool, err error) {
	return a.recordResultForReplayOpts(ctx, instanceID, fenceSeq, res, persistBeforeSend, wasPreempted, false, false)
}

func (a *Agent) recordResultForReplayOpts(ctx context.Context, instanceID string, fenceSeq uint64, res *tunnelv1.OperationResult, persistBeforeSend, wasPreempted, ambiguousStopErr, requireDurableStopAck bool) (recorded, persisted bool, err error) {
	return a.recordResultForReplayWithRun(ctx, instanceID, "", fenceSeq, res, persistBeforeSend, wasPreempted, ambiguousStopErr, requireDurableStopAck)
}

func (a *Agent) recordResultForReplayWithRun(ctx context.Context, instanceID, expectedRunOpID string, fenceSeq uint64, res *tunnelv1.OperationResult, persistBeforeSend, wasPreempted, ambiguousStopErr, requireDurableStopAck bool) (recorded, persisted bool, err error) {
	if instanceID == "" || res == nil || res.GetOperationId() == "" {
		return false, false, nil
	}
	cp := cloneOperationResult(res)
	opID := cp.GetOperationId()
	if persistBeforeSend {
		a.storeMu.Lock()
		defer a.storeMu.Unlock()
		if a.resultStore != nil {
			a.mu.Lock()
			canPend := canReplaceOperatorResultForRun(a.pendingResults[instanceID], opID, expectedRunOpID, fenceSeq, cp, wasPreempted, true)
			if canPend && a.pendingResults[instanceID] == nil {
				canPend = canReplaceOperatorResultForRun(a.lastResults[instanceID], opID, expectedRunOpID, fenceSeq, cp, wasPreempted, false)
			}
			if !canPend {
				a.mu.Unlock()
				return false, false, nil
			}
			candidate := &trackedOperatorResult{res: cp, fenceSeq: fenceSeq, persisted: true, storeHasPending: true, durableRequired: true}
			snap, berr := a.buildBoundedStoreSnapshotLocked(instanceID, candidate)
			a.mu.Unlock()
			if berr != nil {
				return false, false, berr
			}

			if serr := a.resultStore.Save(ctx, snap); serr != nil {
				return false, false, serr
			}
			a.mu.Lock()
			a.putResultLocked(instanceID, candidate, true)
			drifted := a.reconcileSavedSnapshotLocked(snap, instanceID)
			a.mu.Unlock()
			if drifted {
				a.convergeStoreLocked(ctx)
			}
			return true, true, nil
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	canPend := canReplaceOperatorResultForRun(a.pendingResults[instanceID], opID, expectedRunOpID, fenceSeq, cp, wasPreempted, true)
	if canPend && a.pendingResults[instanceID] == nil {
		canPend = canReplaceOperatorResultForRun(a.lastResults[instanceID], opID, expectedRunOpID, fenceSeq, cp, wasPreempted, false)
	}
	canLast := canReplaceOperatorResultForRun(a.lastResults[instanceID], opID, expectedRunOpID, fenceSeq, cp, wasPreempted, false) &&
		(a.pendingResults[instanceID] == nil || a.pendingResults[instanceID].res.GetOperationId() == opID || canPend)
	if !canPend && !canLast {
		return false, false, nil
	}
	// 同尝试编号且结果完全一致（Ok 与 ErrorCode 相同）时才继承既有条目的 durableRequired / persisted 标志；
	// storeHasPending 在替换任何已入盘 Pending 槽位时始终保留，确保送达清除时同步刷新 ConfigMap 清除陈旧错误条目（D-126）。
	preserveDurable := false
	preservePendPersisted := false
	preserveStoreHasPending := false
	preserveLastPersisted := false
	if cur := a.pendingResults[instanceID]; cur != nil {
		preserveStoreHasPending = cur.storeHasPending || cur.persisted
		if !ambiguousStopErr && cur.res != nil &&
			cur.res.GetOperationId() == opID && cur.res.GetOk() == cp.GetOk() && cur.res.GetErrorCode() == cp.GetErrorCode() {
			preserveDurable = preserveDurable || cur.durableRequired
			preservePendPersisted = cur.persisted
		}
	}
	if !ambiguousStopErr {
		if cur := a.lastResults[instanceID]; cur != nil && cur.res != nil &&
			cur.res.GetOperationId() == opID && cur.res.GetOk() == cp.GetOk() && cur.res.GetErrorCode() == cp.GetErrorCode() {
			preserveDurable = preserveDurable || cur.durableRequired
			preserveLastPersisted = cur.persisted
		}
	}
	a.promoteResultOrderLocked(instanceID)
	if canPend {
		a.pendingResults[instanceID] = &trackedOperatorResult{
			res:                   cp,
			fenceSeq:              fenceSeq,
			persisted:             preservePendPersisted,
			storeHasPending:       preserveStoreHasPending,
			durableRequired:       preserveDurable,
			ambiguousStopErr:      ambiguousStopErr,
			requireDurableStopAck: requireDurableStopAck,
		}
	}
	if canLast {
		a.lastResults[instanceID] = &trackedOperatorResult{
			res:                   cp,
			fenceSeq:              fenceSeq,
			persisted:             preserveLastPersisted,
			durableRequired:       preserveDurable,
			ambiguousStopErr:      ambiguousStopErr,
			requireDurableStopAck: requireDurableStopAck,
		}
	}
	return canPend, preservePendPersisted, nil
}

// buildBoundedStoreSnapshotLocked 按严格优先级构造不超过 maxResultStorePayloadBytes 的 ConfigMap 快照（D-126）：
//  1. 优先全量纳入所有 durableRequired 的待送达条目（含待提交 candidate），仅当此核心集合本身超限时返回 ErrResultStoreQuotaExceeded；
//  2. 再按 MRU 从新到旧纳入 durableRequired 的已送达 lastResults（防半开 TCP 连接丢包 + Pod 重启/选主切换）；
//  3. 最后按 MRU 从新到旧尽力纳入普通非 durableRequired 待送达条目，防止大面积 Ensure 失败风暴挤垮受保护 Stop 持久化。
func (a *Agent) buildBoundedStoreSnapshotLocked(candidateID string, candidate *trackedOperatorResult) (ResultSnapshot, error) {
	snap := ResultSnapshot{
		Pending: map[string]StoredOperatorResult{},
		Last:    map[string]StoredOperatorResult{},
	}

	addPending := func(id string, tr *trackedOperatorResult) {
		if id == "" || tr == nil || tr.res == nil || tr.res.GetOperationId() == "" {
			return
		}
		snap.Pending[id] = toStoredOperatorResult(tr.res, tr.fenceSeq, tr.durableRequired)
	}

	// 1) 核心必保集：所有 durableRequired 的 pendingResults + 待提交 candidate（含糊停机错误绝不入盘）。
	for id, pr := range a.pendingResults {
		if id == candidateID || pr == nil || !pr.durableRequired || pr.ambiguousStopErr {
			continue
		}
		addPending(id, pr)
	}
	if candidateID != "" && candidate != nil {
		addPending(candidateID, candidate)
	}
	// 用安全估算 epoch（19 位）与 32 字节 fence_id 校验编码体积，保证最终写入必不超限。
	const (
		estEpoch   = int64(1 << 60)
		estFenceID = "00000000000000000000000000000000"
	)
	baseRaw, err := marshalResultSnapshot(estEpoch, estFenceID, snap)
	if err != nil {
		return ResultSnapshot{}, err
	}
	if len(baseRaw) > maxResultStorePayloadBytes {
		return ResultSnapshot{}, fmt.Errorf("%w: durable pending results %d bytes > %d",
			ErrResultStoreQuotaExceeded, len(baseRaw), maxResultStorePayloadBytes)
	}
	curSize := len(baseRaw)

	// 2) 次优先级：按 MRU 逆序纳入已送达的 durableRequired lastResults（已包含在 Pending 中的跳过）。
	for i := len(a.resultOrder) - 1; i >= 0; i-- {
		id := a.resultOrder[i]
		if _, inPend := snap.Pending[id]; inPend {
			continue
		}
		lr := a.lastResults[id]
		if lr == nil || lr.res == nil || !lr.durableRequired || lr.ambiguousStopErr || lr.res.GetOperationId() == "" {
			continue
		}
		st := toStoredOperatorResult(lr.res, lr.fenceSeq, true)
		entryRaw, merr := json.Marshal(st)
		if merr != nil {
			continue
		}
		estDelta := len(id) + len(entryRaw) + 8
		if curSize+estDelta > maxResultStorePayloadBytes {
			break
		}
		snap.Last[id] = st
		curSize += estDelta
	}

	// 3) 最低优先级：按 MRU 逆序尽力纳入非 durableRequired 的普通待送达条目。
	for i := len(a.resultOrder) - 1; i >= 0; i-- {
		id := a.resultOrder[i]
		if _, inPend := snap.Pending[id]; inPend {
			continue
		}
		pr := a.pendingResults[id]
		if pr == nil || pr.res == nil || pr.durableRequired || pr.ambiguousStopErr || pr.res.GetOperationId() == "" {
			continue
		}
		st := toStoredOperatorResult(pr.res, pr.fenceSeq, false)
		entryRaw, merr := json.Marshal(st)
		if merr != nil {
			continue
		}
		estDelta := len(id) + len(entryRaw) + 8
		if curSize+estDelta > maxResultStorePayloadBytes {
			break
		}
		snap.Pending[id] = st
		curSize += estDelta
	}

	// 精确体积复核：若估算误差导致超出上限，依次裁剪普通 pending 与最旧 Last 直到严格满足预算。
	for {
		exact, merr := marshalResultSnapshot(estEpoch, estFenceID, snap)
		if merr != nil {
			return ResultSnapshot{}, merr
		}
		if len(exact) <= maxResultStorePayloadBytes {
			break
		}
		trimmed := false
		for i := 0; i < len(a.resultOrder); i++ {
			id := a.resultOrder[i]
			if st, ok := snap.Pending[id]; ok && !st.Durable {
				delete(snap.Pending, id)
				trimmed = true
				break
			}
		}
		if trimmed {
			continue
		}
		for i := 0; i < len(a.resultOrder); i++ {
			id := a.resultOrder[i]
			if _, ok := snap.Last[id]; ok {
				delete(snap.Last, id)
				trimmed = true
				break
			}
		}
		if !trimmed {
			return ResultSnapshot{}, fmt.Errorf("%w: %d bytes > %d",
				ErrResultStoreQuotaExceeded, len(exact), maxResultStorePayloadBytes)
		}
	}
	return snap, nil
}

// reconcileSavedSnapshotLocked 在 Save 返回后重新持 a.mu 同步 pendingResults 与 lastResults 的 persisted/storeHasPending 状态
// （清除被 512 KiB 预算省略/裁剪条目的过期 persisted=true），并按 (OperationID, Ok, ErrorCode) 精确检测解锁窗口内的并发投递/升级漂移（D-126）。
func (a *Agent) reconcileSavedSnapshotLocked(snap ResultSnapshot, skipDriftID string) bool {
	drifted := false
	for id, saved := range snap.Pending {
		if id == skipDriftID {
			continue
		}
		cur, ok := a.pendingResults[id]
		if !ok || cur == nil || cur.res == nil ||
			cur.res.GetOperationId() != saved.OperationID ||
			cur.res.GetOk() != saved.Ok ||
			cur.res.GetErrorCode() != saved.ErrorCode {
			drifted = true
		}
	}
	for id, pr := range a.pendingResults {
		if pr == nil || pr.res == nil {
			continue
		}
		st, ok := snap.Pending[id]
		pr.storeHasPending = ok
		pr.persisted = ok && st.OperationID == pr.res.GetOperationId() && st.Ok == pr.res.GetOk() && st.ErrorCode == pr.res.GetErrorCode()
	}
	for id, lr := range a.lastResults {
		if lr == nil || lr.res == nil {
			continue
		}
		stLast, okLast := snap.Last[id]
		inLast := okLast && stLast.OperationID == lr.res.GetOperationId() && stLast.Ok == lr.res.GetOk() && stLast.ErrorCode == lr.res.GetErrorCode()
		stPend, okPend := snap.Pending[id]
		inPend := okPend && stPend.OperationID == lr.res.GetOperationId() && stPend.Ok == lr.res.GetOk() && stPend.ErrorCode == lr.res.GetErrorCode()
		lr.persisted = inLast || inPend
	}
	return drifted
}

func (a *Agent) convergeStoreLocked(ctx context.Context) {
	if a.resultStore == nil {
		return
	}
	for iter := 0; iter < 4; iter++ {
		a.mu.Lock()
		snap, berr := a.buildBoundedStoreSnapshotLocked("", nil)
		a.mu.Unlock()
		if berr != nil {
			a.logger.Warn("build bounded operator result snapshot failed", "error", berr)
			return
		}
		if err := a.resultStore.Save(ctx, snap); err != nil {
			a.logger.Warn("persist pending operator results failed", "error", err)
			return
		}
		a.mu.Lock()
		drifted := a.reconcileSavedSnapshotLocked(snap, "")
		a.mu.Unlock()
		if !drifted {
			return
		}
	}
}

func (a *Agent) persistPendingBestEffort(ctx context.Context) {
	a.storeMu.Lock()
	defer a.storeMu.Unlock()
	a.convergeStoreLocked(ctx)
}

func (a *Agent) markResultDeliveredInMemory(instanceID string, res *tunnelv1.OperationResult) bool {
	if instanceID == "" || res == nil || res.GetOperationId() == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	cur, ok := a.pendingResults[instanceID]
	if !ok || cur == nil || cur.res == nil {
		return false
	}
	if cur.res.GetOperationId() != res.GetOperationId() ||
		cur.res.GetOk() != res.GetOk() ||
		cur.res.GetErrorCode() != res.GetErrorCode() {
		return false
	}
	needFlush := cur.persisted || cur.storeHasPending
	delete(a.pendingResults, instanceID)
	return needFlush
}

func (a *Agent) markResultDelivered(instanceID string, res *tunnelv1.OperationResult) {
	if a.markResultDeliveredInMemory(instanceID, res) {
		a.persistPendingBestEffort(a.leaderContext())
	}
}

func (a *Agent) snapshotReplay(includeLast bool) []operatorReplayItem {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.pendingResults) == 0 && (!includeLast || len(a.lastResults) == 0) {
		return nil
	}
	var (
		durablePendIDs []string
		durableLastIDs []string
		otherPendIDs   []string
		otherLastIDs   []string
	)
	for id, pr := range a.pendingResults {
		if pr == nil || pr.res == nil || pr.ambiguousStopErr {
			continue
		}
		if pr.durableRequired {
			durablePendIDs = append(durablePendIDs, id)
		} else {
			otherPendIDs = append(otherPendIDs, id)
		}
	}
	if includeLast {
		for id, lr := range a.lastResults {
			if lr == nil || lr.res == nil || lr.ambiguousStopErr {
				continue
			}
			if _, inPend := a.pendingResults[id]; inPend {
				continue
			}
			if lr.durableRequired {
				durableLastIDs = append(durableLastIDs, id)
			} else {
				otherLastIDs = append(otherLastIDs, id)
			}
		}
	}
	sort.Strings(durablePendIDs)
	sort.Strings(durableLastIDs)
	sort.Strings(otherPendIDs)
	sort.Strings(otherLastIDs)
	out := make([]operatorReplayItem, 0, len(durablePendIDs)+len(durableLastIDs)+len(otherPendIDs)+len(otherLastIDs))
	appendFrom := func(ids []string, src map[string]*trackedOperatorResult) {
		for _, id := range ids {
			if tr := src[id]; tr != nil && tr.res != nil {
				out = append(out, operatorReplayItem{instanceID: id, res: cloneOperationResult(tr.res)})
			}
		}
	}
	// 严格按优先级重放：durable Pending -> durable Last -> 普通 Pending -> 普通 Last，
	// 避免大量非 durable 历史条目在 OnConnected 15s 预算内饿死受保护 Stop 回执（D-126）。
	appendFrom(durablePendIDs, a.pendingResults)
	appendFrom(durableLastIDs, a.lastResults)
	appendFrom(otherPendIDs, a.pendingResults)
	appendFrom(otherLastIDs, a.lastResults)
	return out
}

func (a *Agent) sendWithErr(parent context.Context, msg *tunnelv1.AgentMessage) error {
	if err := parent.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	s := a.sender
	a.mu.Unlock()
	if s == nil {
		return errors.New("operator sender is not connected")
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	if err := s.Send(ctx, msg); err != nil {
		a.logger.Debug("message not delivered; reconcile/replay will catch up", "error", err)
		return err
	}
	return nil
}

// reconcileTimeout 限制一次全量对账的读取时间。
const reconcileTimeout = 30 * time.Second

// sweepPendingWithdrawals 收敛此前因调度等待超时进入待撤回状态但尚未确认 Spec.Running=false 的 AgentInstance：
//   - 同时检查 CR 持久终态（Failed + unschedulable + ObservedAttemptID == Spec.AttemptID）与本进程已锁存的 pendingWithdrawals，
//     绝不根据旧快照列表清除新的待撤回记录；
//   - 使用 TryLock 获取实例锁（避免持有 reconcileMu 写锁的对账与持有实例锁等待 reconcileMu 读锁的操作回报反向互锁），忙实例保留待撤回记录交下一轮处理；
//   - 通过带期望 AttemptID、Running=true 与乐观锁 ResourceVersion 前置条件的 WithdrawAttempt 写入，仅在按实时集群状态确认撤回或该尝试已不再运行后才清理对应记录。
func (a *Agent) sweepPendingWithdrawals(ctx context.Context, list []v1alpha1.AgentInstance) {
	seen := make(map[string]struct{}, len(list))
	for i := range list {
		ai := &list[i]
		seen[ai.Spec.InstanceID] = struct{}{}
		if !ai.DeletionTimestamp.IsZero() {
			continue
		}
		crAttempt := unfinishedWithdrawAttempt(ai)
		pendingAttempt := a.pendingWithdrawal(ai.Spec.InstanceID)
		if crAttempt == "" && pendingAttempt == "" {
			continue
		}
		a.tryWithdrawInstance(ctx, ai.Spec.InstanceID, ai, &list[i])
	}
	for _, instanceID := range a.pendingWithdrawalIDs() {
		if _, ok := seen[instanceID]; ok {
			continue
		}
		a.tryWithdrawInstance(ctx, instanceID, nil, nil)
	}
}

// unfinishedWithdrawAttempt 从持久化的 AgentInstance 识别尚未收敛完成的调度超时撤回原尝试编号：
//  1. Spec.Running=true 且 Status 已锁存 Failed + unschedulable（尚未写出 Running=false）；
//  2. Spec.Running=false 且 Spec.AttemptID 带 "-withdraw" 后缀，但 Status 尚未就该 withdraw 尝试收敛到 Stopped
//     （例如首次已写出 *-withdraw 但删除旧 Pod 临时失败，或两次心跳之间 Operator 再次重启）。
func unfinishedWithdrawAttempt(ai *v1alpha1.AgentInstance) string {
	if ai == nil {
		return ""
	}
	if ai.Spec.Running && ai.Status.Phase == v1alpha1.PhaseFailed &&
		strings.HasPrefix(ai.Status.Message, k8s.MessageUnschedulable) && ai.Status.ObservedAttemptID == ai.Spec.AttemptID {
		return ai.Spec.AttemptID
	}
	if !ai.Spec.Running && strings.HasSuffix(ai.Spec.AttemptID, withdrawSuffix) {
		if withdrawalSettledStopped(ai, ai.Spec.AttemptID) {
			return ""
		}
		return strings.TrimSuffix(ai.Spec.AttemptID, withdrawSuffix)
	}
	return ""
}

func (a *Agent) tryWithdrawInstance(ctx context.Context, instanceID string, snapshotAI *v1alpha1.AgentInstance, slot *v1alpha1.AgentInstance) {
	a.mu.Lock()
	inFlight := len(a.ensuring[instanceID]) > 0
	a.mu.Unlock()
	if inFlight {
		return
	}
	l := a.lock(instanceID)
	if !l.TryLock() {
		return
	}
	defer l.Unlock()

	pendingEntry := a.pendingWithdrawalEntry(instanceID)
	expectedAttempt := pendingEntry.attemptID
	expectedFenceSeq := pendingEntry.fenceSeq
	resourceVersion := ""
	if expectedAttempt != "" {
		if snapshotAI != nil && snapshotAI.Spec.Running && snapshotAI.Spec.AttemptID == expectedAttempt {
			resourceVersion = snapshotAI.ResourceVersion
			if expectedFenceSeq == 0 {
				expectedFenceSeq = k8s.FenceSeqForAttempt(snapshotAI.Annotations, snapshotAI.Spec.AttemptID)
			}
		} else if snapshotAI != nil && expectedFenceSeq == 0 && snapshotAI.Spec.AttemptID == expectedAttempt+withdrawSuffix {
			expectedFenceSeq = k8s.FenceSeqForAttempt(snapshotAI.Annotations, snapshotAI.Spec.AttemptID)
		}
	} else if crAttempt := unfinishedWithdrawAttempt(snapshotAI); crAttempt != "" {
		expectedAttempt = crAttempt
		expectedFenceSeq = k8s.FenceSeqForAttempt(snapshotAI.Annotations, snapshotAI.Spec.AttemptID)
		if snapshotAI.Spec.Running && snapshotAI.Spec.AttemptID == expectedAttempt {
			resourceVersion = snapshotAI.ResourceVersion
		}
	} else {
		return
	}

	withdrawID := expectedAttempt + withdrawSuffix
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	updated, _, err := a.inst.WithdrawAttempt(sctx, instanceID, expectedAttempt, resourceVersion, withdrawID)
	cancel()
	if errors.Is(err, k8s.ErrNotFound) {
		a.clearPendingWithdrawal(instanceID, expectedAttempt)
		return
	}
	if err != nil {
		a.rememberPendingWithdrawal(instanceID, expectedAttempt, expectedFenceSeq)
		a.logger.Warn("retry pending unschedulable withdrawal", "instance_id", instanceID, "attempt_id", expectedAttempt, "error", err)
		return
	}
	fctx, fcancel := context.WithTimeout(ctx, 5*time.Second)
	live, findErr := a.inst.FindDirect(fctx, instanceID)
	fcancel()
	if errors.Is(findErr, k8s.ErrNotFound) {
		a.clearPendingWithdrawal(instanceID, expectedAttempt)
		return
	}
	if findErr != nil || live == nil {
		a.rememberPendingWithdrawal(instanceID, expectedAttempt, expectedFenceSeq)
		if updated != nil && slot != nil {
			*slot = *updated
		}
		return
	}
	if slot != nil {
		*slot = *live
	}
	if withdrawalSettledStopped(live, withdrawID) ||
		(live.Spec.AttemptID != expectedAttempt && live.Spec.AttemptID != withdrawID &&
			!k8s.IsSupersededAttempt(live.Spec.AttemptID, k8s.FenceSeqForAttempt(live.Annotations, live.Spec.AttemptID), expectedAttempt, expectedFenceSeq)) {
		a.clearPendingWithdrawal(instanceID, expectedAttempt)
		return
	}
	a.rememberPendingWithdrawal(instanceID, expectedAttempt, expectedFenceSeq)
}

// reconcileSettledStops 在全量对账时检查已收敛至 PhaseStopped（含正在删除的 CR）或已消失（k8s.ErrNotFound）的实例，
// 将对应尚未确认的含糊停机错误（TIMEOUT/PROVIDER_ERROR）升级为 Ok=true（对无 CR 持久背书的受保护 Stop 先落盘 ConfigMap），
// 使随后重放的回执与真实集群状态一致（D-126）。
func (a *Agent) reconcileSettledStops(ctx context.Context, list []v1alpha1.AgentInstance) {
	type promoItem struct {
		instanceID  string
		opID        string
		fenceSeq    uint64
		needDurable bool
	}
	seen := make(map[string]struct{}, len(list))
	var (
		readyPromos   []promoItem
		missingProbes []promoItem
	)
	a.mu.Lock()
	for i := range list {
		ai := &list[i]
		id := ai.Spec.InstanceID
		seen[id] = struct{}{}
		if !isStoppedAttemptCR(ai, ai.Spec.AttemptID) {
			continue
		}
		opID := ai.Spec.AttemptID
		pr := a.pendingResults[id]
		lr := a.lastResults[id]
		matchPend := pr != nil && pr.ambiguousStopErr && pr.res != nil && pr.res.GetOperationId() == opID
		matchLast := lr != nil && lr.ambiguousStopErr && lr.res != nil && lr.res.GetOperationId() == opID
		if !matchPend && !matchLast {
			continue
		}
		var (
			fence      uint64
			reqDurable bool
			crBacked   = ai.DeletionTimestamp.IsZero()
		)
		if matchPend {
			fence = pr.fenceSeq
			reqDurable = pr.requireDurableStopAck
		}
		if matchLast {
			if fence == 0 {
				fence = lr.fenceSeq
			}
			reqDurable = reqDurable || lr.requireDurableStopAck
		}
		if fence == 0 {
			fence = k8s.FenceSeqForAttempt(ai.Annotations, opID)
		}
		if reqDurable && crBacked {
			// informer 缓存可能落后于 apiserver 删除事件：对受保护 Stop 且缓存看似未删除的 CR，
			// 交由解锁后的 FindDirect 直连核实是否已进入删除/消失，绝不凭陈旧缓存跳过 ConfigMap 持久化（D-126）。
			missingProbes = append(missingProbes, promoItem{
				instanceID:  id,
				opID:        opID,
				fenceSeq:    fence,
				needDurable: true,
			})
			continue
		}
		readyPromos = append(readyPromos, promoItem{
			instanceID:  id,
			opID:        opID,
			fenceSeq:    fence,
			needDurable: reqDurable && !crBacked,
		})
	}
	// 收集未出现在 list 中、但内存仍有含糊停机错误的实例，待解锁后经 FindDirect 核实是否已删除（ErrNotFound）。
	checkedMissing := make(map[string]struct{})
	collectMissing := func(src map[string]*trackedOperatorResult) {
		for id, tr := range src {
			if _, ok := seen[id]; ok {
				continue
			}
			if _, dup := checkedMissing[id]; dup {
				continue
			}
			if tr == nil || !tr.ambiguousStopErr || tr.res == nil || tr.res.GetOperationId() == "" {
				continue
			}
			checkedMissing[id] = struct{}{}
			reqDurable := tr.requireDurableStopAck
			if other := a.lastResults[id]; other != nil && other.ambiguousStopErr && other.res.GetOperationId() == tr.res.GetOperationId() {
				reqDurable = reqDurable || other.requireDurableStopAck
			}
			missingProbes = append(missingProbes, promoItem{
				instanceID:  id,
				opID:        tr.res.GetOperationId(),
				fenceSeq:    tr.fenceSeq,
				needDurable: reqDurable,
			})
		}
	}
	collectMissing(a.pendingResults)
	collectMissing(a.lastResults)
	a.mu.Unlock()

	sort.Slice(missingProbes, func(i, j int) bool { return missingProbes[i].instanceID < missingProbes[j].instanceID })
	for _, p := range missingProbes {
		if ctx.Err() != nil {
			break
		}
		fctx, fcancel := context.WithTimeout(ctx, 5*time.Second)
		ai, err := a.inst.FindDirect(fctx, p.instanceID)
		fcancel()
		switch {
		case errors.Is(err, k8s.ErrNotFound):
			a.clearPendingWithdrawal(p.instanceID, "")
			readyPromos = append(readyPromos, promoItem{
				instanceID:  p.instanceID,
				opID:        p.opID,
				fenceSeq:    p.fenceSeq,
				needDurable: p.needDurable,
			})
		case err == nil && ai != nil && isStoppedAttemptCR(ai, p.opID):
			a.clearPendingWithdrawal(p.instanceID, "")
			readyPromos = append(readyPromos, promoItem{
				instanceID:  p.instanceID,
				opID:        p.opID,
				fenceSeq:    p.fenceSeq,
				needDurable: p.needDurable && !ai.DeletionTimestamp.IsZero(),
			})
		}
	}

	hasStore := a.hasResultStore()
	for _, item := range readyPromos {
		if ctx.Err() != nil {
			return
		}
		okRes := &tunnelv1.OperationResult{OperationId: item.opID, Ok: true}
		if item.needDurable && hasStore {
			if _, _, err := a.recordResultForReplayOpts(a.leaderContext(), item.instanceID, item.fenceSeq, okRes, true, false, false, true); err != nil {
				a.logger.Warn("persist promoted durable operator stop result failed; keeping pending until next reconcile",
					"instance_id", item.instanceID, "operation_id", item.opID, "error", err)
			}
			continue
		}
		a.mu.Lock()
		preserveStoreHasPending := false
		if cur := a.pendingResults[item.instanceID]; cur != nil {
			preserveStoreHasPending = cur.storeHasPending || cur.persisted
		}
		promoted := &trackedOperatorResult{
			res:             okRes,
			fenceSeq:        item.fenceSeq,
			storeHasPending: preserveStoreHasPending,
		}
		a.promoteResultOrderLocked(item.instanceID)
		a.pendingResults[item.instanceID] = promoted
		a.lastResults[item.instanceID] = promoted
		a.mu.Unlock()
	}
}

// Reconcile 返回集群中全部实例的实际状态（以 AgentInstance 为准），并在本轮对账结束时重放未送达的 OperationResult（D-126）。
func (a *Agent) Reconcile(ctx context.Context) *tunnelv1.ReconcileReport {
	listCtx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()
	list, err := a.inst.List(listCtx)
	if err != nil {
		a.logger.WarnContext(ctx, "reconcile", "error", err)
		replayCtx, replayCancel := context.WithTimeout(ctx, statusTimeout)
		a.ReplayResults(replayCtx, false)
		replayCancel()
		return nil
	}
	a.sweepPendingWithdrawals(listCtx, list)
	a.reconcileSettledStops(listCtx, list)
	r := &tunnelv1.ReconcileReport{Instances: make([]*tunnelv1.InstanceStatus, 0, len(list))}
	for i := range list {
		if !list[i].DeletionTimestamp.IsZero() {
			continue
		}
		r.Instances = append(r.Instances, statusOf(&list[i]))
	}
	replayCtx, replayCancel := context.WithTimeout(ctx, statusTimeout)
	a.ReplayResults(replayCtx, false)
	replayCancel()
	return r
}

// Heartbeat 返回运行中实例的已分配资源与数量。集群没有宿主防火墙，出站隔离由 NetworkPolicy 保证，因此防火墙状态
// 报告为不需要（与 Node Agent 的 internal 网络模式相同）。
func (a *Agent) Heartbeat() *tunnelv1.Heartbeat {
	hb := &tunnelv1.Heartbeat{HostFirewall: &tunnelv1.HostFirewallStatus{Healthy: true, TransitionSequence: 1}, ActiveBuilds: a.activeBuilds()}
	ctx, cancel := context.WithTimeout(a.leaderContext(), 5*time.Second)
	defer cancel()
	list, err := a.inst.List(ctx)
	if err != nil {
		a.logger.Warn("collect usage", "error", err)
		return hb
	}
	a.sweepPendingWithdrawals(ctx, list)
	used := &tunnelv1.Resources{}
	var running int32
	for i := range list {
		if list[i].Status.Phase == v1alpha1.PhaseRunning && list[i].Spec.Running && list[i].DeletionTimestamp.IsZero() &&
			(list[i].Spec.AttemptID == "" || a.pendingWithdrawal(list[i].Spec.InstanceID) != list[i].Spec.AttemptID) {
			used.CpuMillis += list[i].Spec.Resources.CPUMillis
			used.MemoryBytes += list[i].Spec.Resources.MemoryBytes
			running++
		}
	}
	hb.Used, hb.RunningInstances = used, running
	return hb
}

// NodeInfo 返回 Hello 中上报的集群信息（绑定选主生命周期 leaderCtx，失主/停机立即中止避免阻塞 20s 拖延 Lease 释放，D-126）。
func (a *Agent) NodeInfo() *tunnelv1.NodeInfo {
	lctx := a.leaderContext()
	if lctx.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(lctx, 20*time.Second)
	defer cancel()
	n := a.info(ctx)
	if n != nil {
		n.DurableStopAck = true
	}
	return n
}

// Dial 连到实例 Pod 的端口（供隧道 OpenStream 使用）。
func (a *Agent) Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
	return a.inst.Dial(ctx, instanceID, port)
}

func statusOf(ai *v1alpha1.AgentInstance) *tunnelv1.InstanceStatus {
	st := &tunnelv1.InstanceStatus{InstanceId: ai.Spec.InstanceID, State: StateStopped, Detail: ai.Status.Phase}
	if !ai.Spec.Running && strings.HasSuffix(ai.Spec.AttemptID, withdrawSuffix) {
		if origAttempt := strings.TrimSuffix(ai.Spec.AttemptID, withdrawSuffix); origAttempt != "" {
			if withdrawalSettledStopped(ai, ai.Spec.AttemptID) {
				st.Detail = v1alpha1.PhaseStopped + ": [withdrawn_attempt=" + origAttempt + "]"
				return st
			}
			st.Detail = ai.Status.Phase + ": [withdrawing_attempt=" + origAttempt + "]"
			if ai.Status.Message != "" {
				st.Detail += " " + ai.Status.Message
			}
			return st
		}
	}
	if !ai.Spec.Running && ai.Status.Phase == v1alpha1.PhaseStopped &&
		ai.Spec.AttemptID != "" && ai.Status.ObservedAttemptID == ai.Spec.AttemptID {
		// CR 已持久化确认该次 Stop 尝试到达 Stopped 终态：在重连对账中附带 [stopped_attempt=<op>.<n>] 标签，
		// 即使此前 OperationResult 因断线丢失，控制面也能安全收敛而不会永久卡在 await_stop（D-126）。
		st.Detail = provider.FormatStopAttemptDetail(ai.Spec.AttemptID, ai.Status.Message)
		return st
	}
	if ai.Status.Message != "" {
		if ai.Status.Phase == v1alpha1.PhaseFailed && strings.HasPrefix(ai.Status.Message, k8s.MessageUnschedulable) && ai.Status.ObservedAttemptID != "" {
			st.Detail += ": [attempt=" + ai.Status.ObservedAttemptID + "] " + ai.Status.Message
		} else {
			st.Detail += ": " + ai.Status.Message
		}
	}
	if ai.Spec.Running && ai.Status.Phase == v1alpha1.PhaseRunning {
		st.State = StateRunning
	}
	return st
}

func errorCode(err error) string {
	switch {
	case errors.Is(err, errUnschedulableWithdrawFailed):
		return provider.CodeUnschedulableWithdrawFailed
	case errors.Is(err, errUnschedulable):
		return provider.CodeUnschedulable
	case errors.Is(err, provider.ErrStaleStop):
		return provider.CodeStaleStop
	case errors.Is(err, provider.ErrStopNotDispatched):
		return provider.CodeStopNotDispatched
	case errors.Is(err, k8s.ErrAttemptSuperseded):
		return "ATTEMPT_SUPERSEDED"
	case errors.Is(err, k8s.ErrNotFound):
		return "INSTANCE_NOT_FOUND"
	case errors.Is(err, k8s.ErrRegistrySecretForbidden):
		return provider.CodeRegistrySecretForbidden
	case errors.Is(err, context.DeadlineExceeded):
		return "TIMEOUT"
	}
	return "PROVIDER_ERROR"
}
