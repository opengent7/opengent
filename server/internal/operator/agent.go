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

type fencedStopper interface {
	StopWithFence(ctx context.Context, instanceID, attemptID, expectedRunOpID string, fenceSeq uint64, grace time.Duration) (*v1alpha1.AgentInstance, error)
}

type expectedRunStopper interface {
	StopWithExpectedRun(ctx context.Context, instanceID, attemptID, expectedRunOpID string, grace time.Duration) (*v1alpha1.AgentInstance, error)
}

type fencedDeleter interface {
	DeleteWithFence(ctx context.Context, instanceID, attemptID string, fenceSeq uint64) error
}

type Sender interface {
	Send(ctx context.Context, msg *tunnelv1.AgentMessage) error
}

const (
	StateRunning = "running"
	StateStopped = "stopped"
	StateMissing = "missing"
)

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

func isStoppedAttemptCR(ai *v1alpha1.AgentInstance, opID string) bool {
	return ai != nil &&
		!ai.Spec.Running &&
		opID != "" &&
		ai.Spec.AttemptID == opID &&
		ai.Status.Phase == v1alpha1.PhaseStopped &&
		ai.Status.ObservedAttemptID == opID
}

// 进一步要求 DeletionTimestamp 为零：仅未进入删除流程的 CR 才可由 Reconcile 持久背书 [stopped_attempt=<opID>]。
func isSettledStoppedCR(ai *v1alpha1.AgentInstance, opID string) bool {
	return isStoppedAttemptCR(ai, opID) && ai.DeletionTimestamp.IsZero()
}

type operatorReplayItem struct {
	instanceID string
	res        *tunnelv1.OperationResult
}

type Agent struct {
	inst      Instances
	info      func(ctx context.Context) *tunnelv1.NodeInfo
	logger    *slog.Logger
	opTimeout time.Duration

	// 串行化 ResultStore 写入；锁序严格为 reconcileMu -> storeMu -> mu。
	storeMu     sync.Mutex
	resultStore ResultStore

	mu        sync.Mutex
	leaderCtx context.Context //nolint:containedctx // leader-lease lifecycle context cancelled when leadership is lost
	sender    Sender
	locks     map[string]*sync.Mutex
	// 进行中的启动尝试，同锁内判抢占以防旧启动阻塞合法停止或迟到 Stop/Delete 误杀新启动。
	ensuring map[string][]*inFlightEnsure
	// 内联撤回未确认的超时启动意图，持续留待对账与心跳收敛停止（即使期间扩容恢复）。
	pendingWithdrawals map[string]pendingWithdrawal
	pendingResults     map[string]*trackedOperatorResult
	lastResults        map[string]*trackedOperatorResult
	storePendingIDs    map[string]struct{}
	resultOrder        []string
	maxTracked         int
	wgMu               sync.Mutex
	wg                 sync.WaitGroup
	// 保证全量对账快照不晚于更新的操作结果送达（语义同 nodeagent.Agent）。
	reconcileMu sync.RWMutex

	egressPolicy func(*tunnelv1.EgressPolicy)
	egressProxy  func(context.Context) string

	builds          *buildRunner
	buildRetryDelay time.Duration
}

func (a *Agent) SetEgress(setPolicy func(*tunnelv1.EgressPolicy), proxy func(context.Context) string) {
	a.egressPolicy, a.egressProxy = setPolicy, proxy
}

func New(inst Instances, info func(ctx context.Context) *tunnelv1.NodeInfo, logger *slog.Logger) *Agent {
	return &Agent{
		inst: inst, info: info, logger: logger, opTimeout: operationTimeout,
		locks: map[string]*sync.Mutex{}, ensuring: map[string][]*inFlightEnsure{},
		pendingWithdrawals: map[string]pendingWithdrawal{},
		pendingResults:     map[string]*trackedOperatorResult{},
		lastResults:        map[string]*trackedOperatorResult{},
		storePendingIDs:    map[string]struct{}{},
	}
}

// 须在连接隧道前调用，以加载持久化回执并绑定选主 ctx。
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
		if a.storePendingIDs == nil {
			a.storePendingIDs = make(map[string]struct{}, len(loaded.Pending))
		}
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
			a.storePendingIDs[id] = struct{}{}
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
		// 先获取 reconcileMu.RLock 再启动 15s 超时，避免并发慢速 Reconcile 耗尽超时导致丢失唯一一次 LastResult 重放。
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

// 按 durable 优先重放，循环结束后合并一次 ConfigMap 写盘避免 O(N) 阻塞。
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

// 按 Pod 调度上限放宽操作超时，防 schedule_timeout > 15m 时提前 TIMEOUT 跳过撤回。
func (a *Agent) SetScheduleTimeout(d time.Duration) {
	if d > 0 {
		a.opTimeout = max(operationTimeout, d+5*time.Minute)
	}
}

func (a *Agent) SetSender(s Sender) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sender = s
}

// 经 wgMu 与并发 wg.Add 串行化，防止 WaitGroup 复用 panic。
func (a *Agent) Wait() {
	a.wgMu.Lock()
	defer a.wgMu.Unlock()
	a.wg.Wait()
}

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
		// 受保护 Stop 缺失 expected_run_op_id 将直接按 STOP_NOT_DISPATCHED 拒收，不得抢占进行中的 Ensure。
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
					return nil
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
			// 前台删除中的 CR 不能作为持久背书，仍须落盘 ConfigMap。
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
			// 已有确定性结果或已被淘汰的迟到 Stop 会直接短路，绝不得抢占更新的进行中 Ensure。
			preempt = false
		}
	}
	if preempt {
		a.preemptEnsure(instanceID, opID, expectedRunOpID, fenceSeq, false)
	} else if ensure {
		a.preemptEnsure(instanceID, opID, "", fenceSeq, true)
	}
	// 脱离 sessionCtx 仅绑 leaderCtx：隧道闪断不中断操作，失主/停机立即中止防改写 CR 或拖延 Lease 释放。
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
			if cached, _, staleReason := a.checkCachedStop(instanceID, opID, expectedRunOpID, fenceSeq); cached != nil {
				// 禁止将非 durable 缓存视作 CR 背书而跳过 ConfigMap 落盘：
				// 已落盘 durable 结果在 reportOperationWithRun 内经 alreadyPersistedDurable 免重写，未落盘则按 requireDurableStopAck 落盘。
				a.reportOperationWithRun(opParentCtx, instanceID, expectedRunOpID, fenceSeq, cached, requireDurableStopAck, false, false, false)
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

// 同锁内判抢占：Stop/Delete 取消未被覆盖的 Ensure；Ensure(sameOpNewerOnly) 仅取消被自身覆盖的旧启动。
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

var errFailed = errors.New("instance failed")

var errUnschedulable = errors.New("instance pod was not scheduled in time")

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

// 调度超时后撤回启动（缩容保卷）：确认停机报 DetailUnschedulableWithdrawn，否则报 [withdraw_pending] 交控制面与对账收敛。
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
	// 仅实时 CR 已被新尝试接管（优先按 fence_seq）才跳过等待保护新 Pod，否则一律直连复核停止态。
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

const withdrawSuffix = k8s.WithdrawSuffix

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
		// 核对既有权威结果防低优先级错误写死 PG node_result；
		// 已落盘 durable 权威结果跳过重写，防瞬态 ConfigMap 503 误降级为 STATE_PERSIST_ERROR。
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
				crBackedStopped = false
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
			// 直连确认 CR 不存在升级 Ok，无 CR 背书故受保护 Stop 须先落盘 ConfigMap。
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
				// CR 删除或停机收敛中，暂不发含糊错误写死 PG node_result，待 Reconcile 升级 Ok。
				crStoppingOrDeleting = true
			}
		}
	}
	// 仅非 CR 背书的确定性 Stop 须发前落盘；含糊错误不占 durable 预算，待收敛升级 Ok。
	needPreSendPersist := requireDurableStopAck && !crBackedStopped && !wasPreempted && !ambiguousStopErr && !alreadyPersistedDurable && a.hasResultStore()
	recorded, persisted, perr := a.recordResultForReplayWithRun(a.leaderContext(), instanceID, expectedRunOpID, fenceSeq, res, needPreSendPersist, wasPreempted, ambiguousStopErr, requireDurableStopAck)
	if ctx.Err() != nil || errors.Is(perr, ErrResultStoreFenced) {
		// 选主已取消或已被新 Leader 接管：禁止降级发送 STATE_PERSIST_ERROR 或 InstanceStatus，避免污染控制面 node_result。
		a.logger.Warn("suppressing operation report after leader loss or result store fence",
			"operation_id", res.GetOperationId(), "instance_id", instanceID, "ctx_err", ctx.Err(), "persist_err", perr)
		return
	}
	if needPreSendPersist && (perr != nil || !persisted) {
		// 仅 ConfigMap 已落盘更高围栏覆盖时 STALE_STOP/ATTEMPT_SUPERSEDED 可免重写；
		// 其余未落盘受保护 Stop 一律 fail-closed 降级 STATE_PERSIST_ERROR，禁发未落盘结果。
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

// 明确瞄准 existing 代次且非旧尝试时，仅双方 fenceSeq 非零且倒退才判过期，防 N-1 时钟偏差误拒。
func isSupersededByExistingResult(incomingOpID, expectedRunOpID string, incomingFenceSeq uint64, existingOpID string, existingFenceSeq uint64) bool {
	if expectedRunOpID != "" && opBaseFromAttempt(existingOpID) == expectedRunOpID && opBaseFromAttempt(incomingOpID) != expectedRunOpID {
		if incomingFenceSeq > 0 && existingFenceSeq > 0 {
			return incomingFenceSeq < existingFenceSeq
		}
		return false
	}
	return k8s.IsSupersededAttempt(incomingOpID, incomingFenceSeq, existingOpID, existingFenceSeq)
}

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
			return cloneOperationResult(tr.res), tr.durableRequired && tr.persisted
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
		if existing.res.GetOk() && !incoming.GetOk() {
			return false
		}
		if !existing.res.GetOk() && isDefinitiveStopRejection(existing.res.GetErrorCode()) {
			return !incoming.GetOk() && incoming.GetErrorCode() == existing.res.GetErrorCode()
		}
		return true
	}
	if isSupersededByExistingResult(incomingOpID, expectedRunOpID, incomingFenceSeq, existing.res.GetOperationId(), existing.fenceSeq) {
		return false
	}
	if opBaseFromAttempt(incomingOpID) == opBaseFromAttempt(existing.res.GetOperationId()) {
		// 同操作多阶段更高序号尝试（如 Stop.1→Ensure.2）允许替换。
		return true
	}
	if wasPreempted {
		return false
	}
	if expectedRunOpID != "" && opBaseFromAttempt(existing.res.GetOperationId()) == expectedRunOpID {
		// 明确瞄准既有运行代次的 Stop 因果更晚，忽略 N-1 时钟偏差允许替换。
		return true
	}
	// 无围栏 N-1 结果绝不得覆盖带围栏的未送达结果；对已送达带围栏结果须 ULID 严格更新。
	if incomingFenceSeq == 0 && existing.fenceSeq > 0 {
		if isUndelivered {
			return false
		}
		return k8s.IsSupersededSameOperation(existing.res.GetOperationId(), incomingOpID)
	}
	if !incoming.GetOk() && isDefinitiveStopRejection(incoming.GetErrorCode()) {
		if incomingFenceSeq > 0 && existing.fenceSeq == 0 && !isUndelivered {
			// 带围栏的确定性拒收可替换已送达的同毫秒 N-1 结果，但不得覆盖未送达 pendingResults，且仍拒绝更早 ULID。
			return !k8s.IsSupersededSameOperation(incomingOpID, existing.res.GetOperationId())
		}
		return isStrictlyNewerOperatorOp(incomingOpID, incomingFenceSeq, existing.res.GetOperationId(), existing.fenceSeq)
	}
	return true
}

func (a *Agent) maxTrackedResults() int {
	if a.maxTracked > 0 {
		return a.maxTracked
	}
	return maxTrackedOperatorResults
}

func (a *Agent) promoteResultOrderLocked(instanceID string) {
	_ = a.promoteResultOrderForLocked(instanceID, false)
}

// 维护 MRU 顺序与严格有界 len(a.resultOrder) <= cap：
// 1) 优先淘汰已送达且非 durable 条目；
// 2) 其次淘汰未送达的非 durable 条目（防 Ensure 风暴撑爆 resultOrder 或挤掉受保护 Stop）；
// 3) 仅当新条目本身 durableRequired=true 时，允许淘汰已送达的 durable 条目；
// 绝不允许非 durable 条目淘汰 durable 条目，也绝不淘汰未送达的 durable 条目。
func (a *Agent) promoteResultOrderForLocked(instanceID string, incomingDurable bool) bool {
	capLimit := a.maxTrackedResults()
	for i, id := range a.resultOrder {
		if id == instanceID {
			a.resultOrder = append(append(a.resultOrder[:i], a.resultOrder[i+1:]...), instanceID)
			return true
		}
	}
	for len(a.resultOrder) >= capLimit {
		evicted := false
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
		for i, id := range a.resultOrder {
			pr := a.pendingResults[id]
			lr := a.lastResults[id]
			if (pr != nil && pr.durableRequired) || (lr != nil && lr.durableRequired) {
				continue
			}
			a.resultOrder = append(a.resultOrder[:i], a.resultOrder[i+1:]...)
			delete(a.pendingResults, id)
			delete(a.lastResults, id)
			evicted = true
			break
		}
		if evicted {
			continue
		}
		if incomingDurable {
			for i, id := range a.resultOrder {
				if _, isPending := a.pendingResults[id]; isPending {
					continue
				}
				if lr := a.lastResults[id]; lr != nil && lr.durableRequired {
					a.resultOrder = append(a.resultOrder[:i], a.resultOrder[i+1:]...)
					delete(a.lastResults, id)
					evicted = true
					break
				}
			}
		}
		if !evicted {
			return false
		}
	}
	a.resultOrder = append(a.resultOrder, instanceID)
	return true
}

func (a *Agent) putResultLocked(instanceID string, entry *trackedOperatorResult, setPending bool) {
	if !a.promoteResultOrderForLocked(instanceID, entry != nil && entry.durableRequired) {
		return
	}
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
	// 同尝试且 (Ok, ErrorCode) 完全一致时才继承 durableRequired/persisted；替换已入盘 Pending（或曾淘汰但仍在 ConfigMap Pending 中的 ID）时始终保留 storeHasPending，以便送达后清盘。
	preserveDurable := false
	preservePendPersisted := false
	_, preserveStoreHasPending := a.storePendingIDs[instanceID]
	preserveLastPersisted := false
	if cur := a.pendingResults[instanceID]; cur != nil {
		preserveStoreHasPending = preserveStoreHasPending || cur.storeHasPending || cur.persisted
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
	if !a.promoteResultOrderForLocked(instanceID, preserveDurable) {
		return false, false, nil
	}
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

// 按优先级裁剪至 maxResultStorePayloadBytes：1 全量 durable Pending（超限报 QuotaExceeded）；
// 2 按 MRU 纳 durable Last；3 按 MRU 尽力纳普通 Pending，防 Ensure 风暴挤垮受保护 Stop 持久化。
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

	for id, pr := range a.pendingResults {
		if id == candidateID || pr == nil || !pr.durableRequired || pr.ambiguousStopErr {
			continue
		}
		addPending(id, pr)
	}
	if candidateID != "" && candidate != nil {
		addPending(candidateID, candidate)
	}
	capLimit := a.maxTrackedResults()
	if len(snap.Pending) > capLimit {
		return ResultSnapshot{}, fmt.Errorf("%w: durable pending results count %d exceeds tracked cap %d",
			ErrResultStoreQuotaExceeded, len(snap.Pending), capLimit)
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

	for i := len(a.resultOrder) - 1; i >= 0; i-- {
		if len(snap.Pending)+len(snap.Last) >= capLimit {
			break
		}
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

	for i := len(a.resultOrder) - 1; i >= 0; i-- {
		if len(snap.Pending)+len(snap.Last) >= capLimit {
			break
		}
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

// Save 后同步 persisted/storeHasPending（清裁剪条目旧标记）并检测解锁窗口并发漂移。
func (a *Agent) reconcileSavedSnapshotLocked(snap ResultSnapshot, skipDriftID string) bool {
	drifted := false
	a.storePendingIDs = make(map[string]struct{}, len(snap.Pending))
	for id, saved := range snap.Pending {
		a.storePendingIDs[id] = struct{}{}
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
	// 按 durable Pending→Last→普通 Pending→Last 重放，防 15s 预算内饿死受保护 Stop。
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

const reconcileTimeout = 30 * time.Second

// 兼顾持久 CR 终态与内存 pendingWithdrawals 收敛超时撤回，仅按实时 CR 确认后清理。
// 须用 TryLock 取实例锁，防持 reconcileMu 写锁的对账与持实例锁等读锁的操作回报互锁。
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
			// 受保护 Stop 须直连核实 CR 仍处于匹配停机态，且无论是否删除中一律须落盘 ConfigMap。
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
			needDurable: reqDurable,
		})
	}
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
				needDurable: p.needDurable,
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
		_, preserveStoreHasPending := a.storePendingIDs[item.instanceID]
		if cur := a.pendingResults[item.instanceID]; cur != nil {
			preserveStoreHasPending = preserveStoreHasPending || cur.storeHasPending || cur.persisted
		}
		if a.promoteResultOrderForLocked(item.instanceID, item.needDurable) {
			promoted := &trackedOperatorResult{
				res:                   okRes,
				fenceSeq:              item.fenceSeq,
				storeHasPending:       preserveStoreHasPending,
				durableRequired:       item.needDurable,
				requireDurableStopAck: item.needDurable,
			}
			a.pendingResults[item.instanceID] = promoted
			a.lastResults[item.instanceID] = promoted
		}
		a.mu.Unlock()
	}
}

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

// K8s 靠 NetworkPolicy 隔离无宿主防火墙，防火墙状态固定报不需要。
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

// 绑定 leaderCtx，失主或停机时立即中止，避免阻塞 20s 拖延 Lease 释放。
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
		// 对账附带 [stopped_attempt] 标签，防 OperationResult 丢包令控制面卡在 await_stop。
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
