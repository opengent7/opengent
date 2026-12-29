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

	"github.com/opengent7/opengent/server/internal/migrationlease"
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

type homeVerifier interface {
	VerifyHome(ctx context.Context, s k8s.EnsureSpec, uid string) error
}

type fencedStopper interface {
	StopWithFence(ctx context.Context, instanceID, attemptID, expectedRunOpID string, fenceSeq uint64, grace time.Duration) (*v1alpha1.AgentInstance, error)
}

type expectedRunStopper interface {
	StopWithExpectedRun(ctx context.Context, instanceID, attemptID, expectedRunOpID string, grace time.Duration) (*v1alpha1.AgentInstance, error)
}

type scopedDeleter interface {
	DeleteFor(ctx context.Context, tenantID, projectID, instanceID, attemptID string, fenceSeq uint64) error
}

type fencedDeleter interface {
	DeleteWithFence(ctx context.Context, instanceID, attemptID string, fenceSeq uint64) error
}

type scopedGoneWaiter interface {
	WaitGoneFor(ctx context.Context, tenantID, projectID, instanceID string) (storageAbsentVerified bool, err error)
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

const maxMigrationControlConcurrency = 16

type migrationControlTask struct {
	run  func()
	done chan struct{}
}

type migrationInstanceQueue struct {
	tasks  []*migrationControlTask
	tail   chan struct{}
	active bool
}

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

	storeMu     sync.Mutex
	resultStore ResultStore

	mu                 sync.Mutex
	leaderCtx          context.Context //nolint:containedctx // leader-lease lifecycle context cancelled when leadership is lost
	sender             Sender
	locks              map[string]*instanceLock
	ensuring           map[string][]*inFlightEnsure
	pendingWithdrawals map[string]pendingWithdrawal
	pendingResults     map[string]*trackedOperatorResult
	lastResults        map[string]*trackedOperatorResult
	storePendingIDs    map[string]struct{}
	resultOrder        []string
	resultOrderSet     map[string]struct{}
	evictCursor0       int
	evictCursor1       int
	evictCursor2       int
	trackedPendLen     int
	trackedLastLen     int
	trackedOrderLen    int
	ambiguousStopIDs   map[string]struct{}
	maxTracked         int
	migrationLeases    *MigrationLeaseStore
	sealProber         StorageSealProber
	volumeSealer       SourceVolumeSealer
	migControlLimit    int
	migQueues          map[string]*migrationInstanceQueue
	migReady           []string
	migReadyHead       int
	migWorkers         int
	wgMu               sync.Mutex
	wg                 sync.WaitGroup
	reconcileMu        sync.RWMutex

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

func (a *Agent) ReplayResults(ctx context.Context, includeLast bool) {
	if ctx.Err() != nil {
		return
	}
	a.mu.Lock()
	hasSender := a.sender != nil
	a.mu.Unlock()
	if !hasSender {
		return
	}
	needPersist := false
	defer func() {
		if needPersist {
			a.persistPendingBestEffort(a.leaderContext())
		}
	}()
	first, ok := a.peekFirstReplayItem(includeLast)
	if !ok {
		return
	}
	if err := a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Result{Result: first.res}}); err != nil {
		return
	}
	if a.markResultDeliveredInMemory(first.instanceID, first.res) {
		needPersist = true
	}
	for _, entry := range a.snapshotReplayPlanAfter(includeLast, first.instanceID, first.res) {
		if ctx.Err() != nil {
			return
		}
		res, s := a.cloneReplayEntryWithSender(entry.instanceID, entry.fromPending, first.instanceID, first.res)
		if s == nil {
			return
		}
		if res == nil {
			continue
		}
		if err := a.sendToSender(ctx, s, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Result{Result: res}}); err != nil {
			return
		}
		if a.markResultDeliveredInMemory(entry.instanceID, res) {
			needPersist = true
		}
	}
}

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

func (a *Agent) migrationControlLimit() int {
	if a.migControlLimit > 0 {
		return a.migControlLimit
	}
	return maxMigrationControlConcurrency
}

func (a *Agent) migrationTaskContext(sessionCtx context.Context) (context.Context, func()) {
	if sessionCtx == nil {
		sessionCtx = context.Background()
	}
	lctx := a.leaderContext()
	if lctx == nil || lctx == context.Background() || lctx == sessionCtx {
		return sessionCtx, func() {}
	}
	ctx, cancel := context.WithCancel(sessionCtx)
	stop := context.AfterFunc(lctx, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

func (a *Agent) migrationBarrier(instanceID string) <-chan struct{} {
	a.mu.Lock()
	var ch <-chan struct{}
	if q := a.migQueues[instanceID]; q != nil {
		ch = q.tail
	}
	a.mu.Unlock()
	return ch
}

func (a *Agent) enqueueMigrationControl(sessionCtx context.Context, instanceID string, fn func(context.Context)) {
	if sessionCtx == nil {
		sessionCtx = context.Background()
	}
	lctx := a.leaderContext()
	if lctx.Err() != nil || sessionCtx.Err() != nil {
		return
	}
	task := &migrationControlTask{
		done: make(chan struct{}),
		run: func() {
			taskCtx, cleanup := a.migrationTaskContext(sessionCtx)
			defer cleanup()
			if taskCtx.Err() != nil {
				return
			}
			fn(taskCtx)
		},
	}
	a.wgMu.Lock()
	if lctx.Err() != nil || sessionCtx.Err() != nil {
		a.wgMu.Unlock()
		close(task.done)
		return
	}
	a.mu.Lock()
	if a.migQueues == nil {
		a.migQueues = map[string]*migrationInstanceQueue{}
	}
	q := a.migQueues[instanceID]
	if q == nil {
		q = &migrationInstanceQueue{}
		a.migQueues[instanceID] = q
	}
	q.tasks = append(q.tasks, task)
	q.tail = task.done
	if !q.active {
		q.active = true
		a.migReady = append(a.migReady, instanceID)
	}
	readyCount := len(a.migReady) - a.migReadyHead
	limit := a.migrationControlLimit()
	spawnWorker := a.migWorkers < limit && readyCount > 0
	if spawnWorker {
		a.migWorkers++
		a.wg.Add(1)
	}
	a.mu.Unlock()
	a.wgMu.Unlock()
	if spawnWorker {
		go a.runMigrationControlWorker()
	}
}

func (a *Agent) runMigrationControlWorker() {
	exitedCleanly := false
	var prevInstanceID string
	defer func() {
		if !exitedCleanly {
			a.mu.Lock()
			if prevInstanceID != "" {
				if cur := a.migQueues[prevInstanceID]; cur != nil {
					if len(cur.tasks) > 0 {
						a.migReady = append(a.migReady, prevInstanceID)
					} else {
						delete(a.migQueues, prevInstanceID)
					}
				}
			}
			a.migWorkers--
			a.mu.Unlock()
		}
		a.wg.Done()
	}()
	for {
		a.mu.Lock()
		if prevInstanceID != "" {
			if cur := a.migQueues[prevInstanceID]; cur != nil {
				if len(cur.tasks) > 0 {
					a.migReady = append(a.migReady, prevInstanceID)
				} else {
					delete(a.migQueues, prevInstanceID)
				}
			}
			prevInstanceID = ""
		}
		if a.migReadyHead >= len(a.migReady) {
			a.migReady = a.migReady[:0]
			a.migReadyHead = 0
			a.migWorkers--
			exitedCleanly = true
			a.mu.Unlock()
			return
		}
		instanceID := a.migReady[a.migReadyHead]
		a.migReady[a.migReadyHead] = ""
		a.migReadyHead++
		if a.migReadyHead >= len(a.migReady) {
			a.migReady = a.migReady[:0]
			a.migReadyHead = 0
		} else if a.migReadyHead >= 64 && a.migReadyHead*2 >= len(a.migReady) {
			n := copy(a.migReady, a.migReady[a.migReadyHead:])
			clear(a.migReady[n:])
			a.migReady = a.migReady[:n]
			a.migReadyHead = 0
		}
		q := a.migQueues[instanceID]
		if q == nil || len(q.tasks) == 0 {
			delete(a.migQueues, instanceID)
			a.mu.Unlock()
			continue
		}
		task := q.tasks[0]
		q.tasks[0] = nil
		q.tasks = q.tasks[1:]
		if len(q.tasks) == 0 {
			q.tasks = nil
		}
		prevInstanceID = instanceID
		a.mu.Unlock()

		func() {
			defer close(task.done)
			task.run()
		}()
	}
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
		storageAbsentVerified             bool
		verifiedHome                      *k8s.EnsureSpec
		migID                             string
		migRole                           tunnelv1.MigrationLeaseRole
		migFenceSeq                       uint64
	)
	switch m := msg.GetPayload().(type) {
	case *tunnelv1.ControlMessage_Ensure:
		e := m.Ensure
		opID, instanceID, fenceSeq = e.GetOperationId(), e.GetInstanceId(), e.GetFenceSeq()
		migID, migRole, migFenceSeq = e.GetMigrationId(), e.GetMigrationLeaseRole(), e.GetMigrationFenceSeq()
		spec := k8s.EnsureSpec{
			AttemptID: opID, FenceSeq: fenceSeq, InstanceID: instanceID, TenantID: e.GetTenantId(), ProjectID: e.GetProjectId(), Image: e.GetImage(),
			Resources: v1alpha1.InstanceResources{
				CPUMillis: e.GetLimits().GetCpuMillis(), MemoryBytes: e.GetLimits().GetMemoryBytes(), DiskBytes: e.GetLimits().GetDiskBytes(),
			},
			SandboxRuntime: e.GetSandboxRuntime(), Env: e.GetEnv(), Arch: e.GetArch(), Ephemeral: e.GetEphemeral(),
			AllowCreateData: e.AllowCreateData, DataGeneration: e.GetDataGeneration(), DataOwnerOpID: e.GetDataOwnerOpId(),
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
			if e.GetInPlaceIdentityRepair() {
				return fmt.Errorf("%w: Kubernetes does not support in-place identity repair", provider.ErrDataProtectionUnsupported)
			}
			verifier, ok := a.inst.(homeVerifier)
			if spec.AllowCreateData != nil && !ok {
				return provider.ErrDataProtectionUnsupported
			}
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
			if err := a.waitStarted(ctx, instanceID, opID, fenceSeq); err != nil {
				return err
			}
			if spec.AllowCreateData != nil {
				if ai == nil {
					return provider.ErrDataAuthorization
				}
				if err := verifier.VerifyHome(ctx, spec, string(ai.UID)); err != nil {
					return err
				}
				verifiedHome = &spec
			}
			return nil
		}
	case *tunnelv1.ControlMessage_Stop:
		isStop = true
		opID, instanceID = m.Stop.GetOperationId(), m.Stop.GetInstanceId()
		expectedRunOpID = m.Stop.GetExpectedRunOpId()
		fenceSeq = m.Stop.GetFenceSeq()
		migID, migRole, migFenceSeq = m.Stop.GetMigrationId(), m.Stop.GetMigrationLeaseRole(), m.Stop.GetMigrationFenceSeq()
		requireDurableStopAck = m.Stop.GetRequireDurableStopAck()
		grace := time.Duration(m.Stop.GetGraceSeconds()) * time.Second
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
			crBackedStopped = isSettledStoppedCR(live, opID)
			return nil
		}
	case *tunnelv1.ControlMessage_Delete:
		isDelete = true
		opID, instanceID, fenceSeq = m.Delete.GetOperationId(), m.Delete.GetInstanceId(), m.Delete.GetFenceSeq()
		tenantID, projectID := m.Delete.GetTenantId(), m.Delete.GetProjectId()
		migID, migRole, migFenceSeq = m.Delete.GetMigrationId(), m.Delete.GetMigrationLeaseRole(), m.Delete.GetMigrationFenceSeq()
		delReq := m.Delete
		preempt = true
		var prevMigDone <-chan struct{}
		if delReq.GetMigrationLeaseId() != "" || migID != "" {
			prevMigDone = a.migrationBarrier(instanceID)
		}
		run = func(ctx context.Context) error {
			if delReq.GetMigrationLeaseId() != "" || migID != "" {
				if prevMigDone != nil {
					select {
					case <-prevMigDone:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				leases := a.ensureMigrationLeases()
				unlockMigOp := leases.LockInstanceOp(instanceID)
				defer unlockMigOp()
				if code, aerr := leases.AuthorizeDelete(delReq); aerr != nil {
					return &migrationlease.AuthError{Code: code, Msg: aerr.Error()}
				}
			}
			if delReq.GetKeepVolume() {
				return provider.ErrDataNotProtected
			}
			var err error
			if sd, ok := a.inst.(scopedDeleter); ok {
				err = sd.DeleteFor(ctx, tenantID, projectID, instanceID, opID, fenceSeq)
			} else if fd, ok := a.inst.(fencedDeleter); ok {
				err = fd.DeleteWithFence(ctx, instanceID, opID, fenceSeq)
			} else {
				err = a.inst.Delete(ctx, instanceID, opID)
			}
			if err != nil {
				return err
			}
			a.clearPendingWithdrawal(instanceID, "")
			if sw, ok := a.inst.(scopedGoneWaiter); ok {
				verified, werr := sw.WaitGoneFor(ctx, tenantID, projectID, instanceID)
				if werr != nil {
					return werr
				}
				storageAbsentVerified = verified
				return nil
			}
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
	case *tunnelv1.ControlMessage_SyncMigrationLease:
		if m.SyncMigrationLease == nil {
			return
		}
		req := m.SyncMigrationLease
		a.enqueueMigrationControl(sessionCtx, req.GetInstanceId(), func(ctx context.Context) {
			a.handleSyncMigrationLease(ctx, req)
		})
		return
	case *tunnelv1.ControlMessage_ProbeInstanceStorageSeal:
		if m.ProbeInstanceStorageSeal == nil {
			return
		}
		req := m.ProbeInstanceStorageSeal
		a.enqueueMigrationControl(sessionCtx, req.GetInstanceId(), func(ctx context.Context) {
			a.handleProbeInstanceStorageSeal(ctx, req)
		})
		return
	case *tunnelv1.ControlMessage_VerifySourceVolumeSeal:
		if m.VerifySourceVolumeSeal == nil {
			return
		}
		req := m.VerifySourceVolumeSeal
		a.enqueueMigrationControl(sessionCtx, req.GetInstanceId(), func(ctx context.Context) {
			a.handleVerifySourceVolumeSeal(ctx, req)
		})
		return
	default:
		a.logger.Warn("ignoring unknown control message", "type", fmt.Sprintf("%T", msg.GetPayload()))
		return
	}
	if preempt && isStop && opID != "" {
		if cached, _, staleReason := a.checkCachedStop(instanceID, opID, expectedRunOpID, fenceSeq); cached != nil || staleReason != "" {
			preempt = false
		}
	}
	if preempt {
		a.preemptEnsure(instanceID, opID, expectedRunOpID, fenceSeq, false)
	} else if ensure {
		a.preemptEnsure(instanceID, opID, "", fenceSeq, true)
	}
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
				cp := cloneOperationResult(cached)
				if cp.GetMigrationId() == "" {
					cp.MigrationId = migID
				}
				if cp.GetMigrationLeaseRole() == tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_UNSPECIFIED {
					cp.MigrationLeaseRole = migRole
				}
				if cp.GetMigrationFenceSeq() == 0 {
					cp.MigrationFenceSeq = migFenceSeq
				}
				a.reportOperationWithRun(opParentCtx, instanceID, expectedRunOpID, fenceSeq, cp, requireDurableStopAck, false, false, false)
				return
			} else if staleReason != "" {
				staleRes := &tunnelv1.OperationResult{
					OperationId: opID, Ok: false, ErrorCode: "ATTEMPT_SUPERSEDED", Message: staleReason,
					MigrationId: migID, MigrationLeaseRole: migRole, MigrationFenceSeq: migFenceSeq,
				}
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
		if verifiedHome != nil && wasPreempted {
			err = k8s.ErrAttemptSuperseded
		}
		res := &tunnelv1.OperationResult{
			OperationId:           opID,
			Ok:                    err == nil,
			StorageAbsentVerified: err == nil && isDelete && storageAbsentVerified,
			MigrationId:           migID,
			MigrationLeaseRole:    migRole,
			MigrationFenceSeq:     migFenceSeq,
		}
		if verifiedHome != nil && !wasPreempted {
			res.DataGeneration = verifiedHome.DataGeneration
			res.DataOwnerOpId = verifiedHome.DataOwnerOpID
			res.DataVerified = true
		}
		if err != nil {
			res.ErrorCode, res.Message = errorCode(err), err.Error()
			a.logger.Warn("instance operation failed", "operation_id", opID, "instance_id", instanceID, "error", err)
		}
		ambiguousStopErr := isStop && !res.GetOk() && !isDefinitiveStopRejection(res.GetErrorCode())
		a.reportOperationFull(opParentCtx, instanceID, expectedRunOpID, fenceSeq, res, requireDurableStopAck, crBackedStopped, wasPreempted, ambiguousStopErr, isDelete)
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

func (a *Agent) wait(ctx context.Context, instanceID, attemptID string, progress func(*v1alpha1.AgentInstance)) error {
	r, err := a.inst.WaitResult(ctx, instanceID, attemptID, progress)
	if err != nil {
		return err
	}
	if r.Unschedulable() {
		return fmt.Errorf("%w: %s", errUnschedulable, r.Message)
	}
	if !r.OK() {
		if strings.HasPrefix(r.Message, provider.CodeDataAuthorization+":") {
			return fmt.Errorf("%w: %s", provider.ErrDataAuthorization, r.Message)
		}
		if strings.HasPrefix(r.Message, provider.CodeDataProtectionUnsupported+":") {
			return provider.ErrDataProtectionUnsupported
		}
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
