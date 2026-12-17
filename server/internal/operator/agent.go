package operator

import (
	"context"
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

type residualInstanceLister interface {
	ListResidualInstanceIDs(ctx context.Context) ([]string, error)
}

type instanceResourceChecker interface {
	HasInstanceResources(ctx context.Context, instanceID string) (bool, error)
}

type Sender interface {
	Send(ctx context.Context, msg *tunnelv1.AgentMessage) error
}

const (
	StateRunning  = "running"
	StateStopped  = "stopped"
	StateDeleting = "deleting"
	StateMissing  = "missing"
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

type instanceLock struct {
	mu   sync.Mutex
	refs int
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
	locks     map[string]*instanceLock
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

	builds           *buildRunner
	buildRetryDelay  time.Duration
	l1UserNamespaces bool
}

func (a *Agent) SetL1UserNamespaces(enabled bool) {
	a.mu.Lock()
	a.l1UserNamespaces = enabled
	a.mu.Unlock()
}

func (a *Agent) l1UserNamespacesEnabled() bool {
	a.mu.Lock()
	enabled := a.l1UserNamespaces
	a.mu.Unlock()
	return enabled
}

func (a *Agent) SetEgress(setPolicy func(*tunnelv1.EgressPolicy), proxy func(context.Context) string) {
	a.egressPolicy, a.egressProxy = setPolicy, proxy
}

func New(inst Instances, info func(ctx context.Context) *tunnelv1.NodeInfo, logger *slog.Logger) *Agent {
	return &Agent{
		inst: inst, info: info, logger: logger, opTimeout: operationTimeout,
		locks: map[string]*instanceLock{}, ensuring: map[string][]*inFlightEnsure{},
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

func (a *Agent) acquireLock(instanceID string) (*instanceLock, func()) {
	a.mu.Lock()
	if a.locks == nil {
		a.locks = map[string]*instanceLock{}
	}
	l, ok := a.locks[instanceID]
	if !ok {
		l = &instanceLock{}
		a.locks[instanceID] = l
	}
	l.refs++
	a.mu.Unlock()
	return l, func() {
		a.mu.Lock()
		l.refs--
		if l.refs == 0 && a.locks[instanceID] == l {
			delete(a.locks, instanceID)
		}
		a.mu.Unlock()
	}
}

func (a *Agent) lockInstance(instanceID string) func() {
	l, release := a.acquireLock(instanceID)
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		release()
	}
}

func (a *Agent) tryLockInstance(instanceID string) (func(), bool) {
	l, release := a.acquireLock(instanceID)
	if !l.mu.TryLock() {
		release()
		return nil, false
	}
	return func() {
		l.mu.Unlock()
		release()
	}, true
}

func (a *Agent) HandleControl(sessionCtx context.Context, msg *tunnelv1.ControlMessage) {
	var (
		opID, instanceID, expectedRunOpID string
		fenceSeq                          uint64
		run                               func(ctx context.Context) error
		ensure, preempt                   bool
		isStop, isDelete                  bool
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
			SandboxRuntime: e.GetSandboxRuntime(), Env: e.GetEnv(), Arch: e.GetArch(), Ephemeral: e.GetEphemeral(),
		}
		if a.l1UserNamespacesEnabled() {
			f := false
			spec.HostUsers = &f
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
		isDelete = true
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
		unlock := a.lockInstance(instanceID)
		defer unlock()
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
		a.reportOperationFull(opParentCtx, instanceID, expectedRunOpID, fenceSeq, res, requireDurableStopAck, crBackedStopped, wasPreempted, ambiguousStopErr, isDelete && !res.GetOk())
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
