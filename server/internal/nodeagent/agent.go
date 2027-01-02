package nodeagent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/opengent7/opengent/server/internal/migrationlease"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type Provider interface {
	Ensure(ctx context.Context, spec docker.Spec) error
	Stop(ctx context.Context, instanceID string, grace time.Duration) error
	Delete(ctx context.Context, instanceID string, keepVolume bool) error
	Status(ctx context.Context, instanceID string) (docker.Status, error)
	List(ctx context.Context) ([]docker.Status, error)
	Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error)
	Info(ctx context.Context) (docker.Capacity, error)
	RunningUsage(ctx context.Context) (cpuMillis, memoryBytes int64, running int, err error)
	ExternalUsage(ctx context.Context) (cpuMillis, memoryBytes int64, err error)
}

type ensureWithIDProvider interface {
	EnsureWithID(ctx context.Context, spec docker.Spec) (string, error)
}

type dataProtectionEnsurer interface {
	EnsureWithDataProtection(ctx context.Context, spec docker.Spec, generation int32, ownerOpID string, allowCreate bool) (containerID string, dataVerified bool, err error)
}

type containerStopper interface {
	StopContainer(ctx context.Context, instanceID, expectedContainerID string, grace time.Duration) error
}

type storageAbsenceVerifier interface {
	VerifyStorageAbsent(ctx context.Context, instanceID string) (bool, error)
}

type Sender interface {
	Send(ctx context.Context, msg *tunnelv1.AgentMessage) error
}

type sessionReconnector interface {
	Reconnect() bool
}

const (
	operationTimeout               = 15 * time.Minute
	reconcileTimeout               = 30 * time.Second
	maxMigrationControlConcurrency = 16
	maxMigrationPerInstanceQueue   = 64
	maxMigrationGlobalQueue        = 1024
	maxPendingRevokeFences         = 4096
	defaultMigrationRejectFallback = 50 * time.Millisecond
)

var (
	ErrHostFirewallUnhealthy = errors.New("host firewall is unhealthy")
	errMigrationTaskPanicked = errors.New("node migration control task panicked")
)

type migrationTaskKind uint8

const (
	migrationTaskNonCritical migrationTaskKind = iota
	migrationTaskLeaseSync
	migrationTaskLeaseRevoke
)

type migrationLeaseKey struct {
	instanceID string
	leaseID    string
}

type instanceRevokeOverflow struct {
	maxFence      uint64
	singleLeaseID string
	multiLease    bool
}

type walLoadedSummary struct {
	revokedFences      map[migrationLeaseKey]uint64
	activeMaxFence     map[migrationLeaseKey]uint64
	instActiveMinFence map[string]uint64
	globalActiveMin    uint64
}

type migrationBarrierHandle struct {
	leaseID string
	done    chan struct{}
	err     error
}

type migrationOpBarrier struct {
	tailDone   <-chan struct{}
	leaseSyncs []*migrationBarrierHandle
}

type migrationControlTask struct {
	kind       migrationTaskKind
	leaseID    string
	fenceSeq   uint64
	run        func() (*tunnelv1.AgentMessage, error)
	sendReply  func(*tunnelv1.AgentMessage)
	panicReply *tunnelv1.AgentMessage
	barrier    *migrationBarrierHandle
}

type migrationInstanceQueue struct {
	tasks      []*migrationControlTask
	tail       *migrationBarrierHandle
	leaseSyncs []*migrationBarrierHandle
	active     bool
}

type instanceLock struct {
	mu   sync.Mutex
	refs int
}

type Agent struct {
	prov    Provider
	version string
	logger  *slog.Logger

	mu          sync.Mutex
	sender      Sender
	senderGen   uint64
	locks       map[string]*instanceLock
	wgMu        sync.Mutex
	wg          sync.WaitGroup
	reconcileMu sync.RWMutex

	egress         *EgressWriter
	egressMu       sync.Mutex
	egressPolicy   *tunnelv1.EgressPolicy
	ensureGate     *EnsureGate
	firewallHealth func() FirewallHealth

	builds      *buildRunner
	buildEgress map[string]buildEgressEntry

	imageGC func(ImageGCPolicy)

	packages *PackageCache

	reconcileBudget time.Duration

	ops                      *opTracker
	migrationLeases          *MigrationLeaseStore
	sealProber               StorageSealProber
	volumeSealer             SourceVolumeSealer
	migControlLimit          int
	migPerInstanceLimit      int
	migGlobalLimit           int
	migRejectLimit           int
	migRejectFallbackTimeout time.Duration
	migQueues                map[string]*migrationInstanceQueue
	migReady                 []string
	migReadyHead             int
	migQueuedTotal           int
	migWorkers               int
	migRejectWorkers         int
	migRejectQueue           []func()
	migRejectHead            int
	migRejectSenderWedged    bool
	migRejectDrops           atomic.Int64
	pendingRevokeLimit       int
	pendingRevokeFences      map[migrationLeaseKey]uint64
	pendingRevokeOverflow    map[string]instanceRevokeOverflow
	pendingRevokeGlobalFence uint64
	pendingRevokeGlobalKey   migrationLeaseKey
	pendingRevokeGlobalMulti bool
	pendingStopCursor        string
	confirmedStopCursor      string

	formFactorMu     sync.Mutex
	cachedFormFactor atomic.Pointer[string]
	detectFormFactor func() string
	kvmDevicePath    string
}

func (a *Agent) SetStateDir(dir string) {
	if a.ops == nil {
		a.ops = newOpTracker()
	}
	if err := a.ops.loadFromDir(dir); err != nil {
		a.logger.Warn("load node op state", "dir", dir, "error", err)
	}
	if dir != "" {
		if err := a.SetMigrationLeaseStore(context.Background(), NewFileMigrationLeaseWALStore(dir)); err != nil {
			a.logger.Warn("load migration lease WAL", "dir", dir, "error", err)
		}
	}
}

func (a *Agent) OnConnected() {
	a.mu.Lock()
	a.migRejectSenderWedged = false
	a.mu.Unlock()
	a.wgMu.Lock()
	a.wg.Add(1)
	a.wgMu.Unlock()
	go func() {
		defer a.wg.Done()
		a.reconcileMu.RLock()
		defer a.reconcileMu.RUnlock()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		a.ReplayResults(ctx, true)
	}()
}

func (a *Agent) ReplayResults(ctx context.Context, includeLast bool) {
	if a.ops == nil {
		return
	}
	a.replayItems(ctx, a.ops.snapshotReplay(includeLast))
}

func (a *Agent) replayItems(ctx context.Context, items []replayItem) {
	if a.ops == nil || len(items) == 0 {
		return
	}
	delivered := make([]replayItem, 0, len(items))
	for _, item := range items {
		if ctx.Err() != nil {
			break
		}
		if err := a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Result{Result: item.res}}); err == nil {
			delivered = append(delivered, item)
		}
	}
	if len(delivered) > 0 {
		a.ops.markDeliveredBatch(delivered)
	}
}

func (a *Agent) SetPackageCache(c *PackageCache) { a.packages = c }

type EnsureGate struct {
	mu    sync.Mutex
	check func(context.Context) error
}

func NewEnsureGate(check func(context.Context) error) *EnsureGate { return &EnsureGate{check: check} }

func (a *Agent) SetEgress(w *EgressWriter) { a.egress = w }

func (a *Agent) SetEnsureGate(gate *EnsureGate) { a.ensureGate = gate }

func (g *EnsureGate) Exclusive(run func() error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return run()
}

func (g *EnsureGate) Check(ctx context.Context) error {
	if g.check == nil {
		return nil
	}
	if err := g.check(ctx); err != nil {
		return fmt.Errorf("%w: verify before starting instance: %v", ErrHostFirewallUnhealthy, err)
	}
	return nil
}

func (g *EnsureGate) Run(ctx context.Context, run func() error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.Check(ctx); err != nil {
		return err
	}
	return run()
}

func (a *Agent) SetFirewallHealth(snapshot func() FirewallHealth) { a.firewallHealth = snapshot }

func (a *Agent) applyEgress(ctx context.Context, p *tunnelv1.EgressPolicy) {
	if a.egress == nil {
		return
	}
	if err := a.renderEgress(ctx, p, false); err != nil {
		a.logger.Warn("write egress policy", "error", err)
	}
}

func (a *Agent) renderEgress(ctx context.Context, p *tunnelv1.EgressPolicy, force bool) error {
	a.egressMu.Lock()
	defer a.egressMu.Unlock()
	if p != nil {
		a.egressPolicy = p
	}
	if a.egressPolicy == nil && len(a.buildEgress) == 0 && !force {
		return nil
	}
	merged, static := mergeBuildEgress(a.egressPolicy, a.buildEgress)
	n, err := a.egress.RenderWith(ctx, merged, static)
	if err != nil {
		return fmt.Errorf("version %s: %w", merged.GetVersion(), err)
	}
	a.logger.Debug("egress policy written", "version", merged.GetVersion(), "clients", n)
	return nil
}

func New(prov Provider, version string, logger *slog.Logger) *Agent {
	return &Agent{prov: prov, version: version, logger: logger, locks: map[string]*instanceLock{}, ops: newOpTracker()}
}

func (a *Agent) SetSender(s Sender) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sender = s
	a.senderGen++
	a.migRejectSenderWedged = false
}

func (a *Agent) MigrationRejectDrops() int64 {
	return a.migRejectDrops.Load()
}

func (a *Agent) Wait() {
	a.wgMu.Lock()
	defer a.wgMu.Unlock()
	a.wg.Wait()
}

func (a *Agent) Close() error {
	if a == nil || a.ops == nil {
		return nil
	}
	return a.ops.Close()
}

func (a *Agent) ReconcileGuard() sync.Locker { return &a.reconcileMu }

func (a *Agent) lockInstance(instanceID string) func() {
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
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		a.mu.Lock()
		l.refs--
		if l.refs == 0 && a.locks[instanceID] == l {
			delete(a.locks, instanceID)
		}
		a.mu.Unlock()
	}
}

func (a *Agent) migrationControlLimit() int {
	if a.migControlLimit > 0 {
		return a.migControlLimit
	}
	return maxMigrationControlConcurrency
}

func (a *Agent) migrationPerInstanceQueueLimit() int {
	if a.migPerInstanceLimit > 0 {
		return a.migPerInstanceLimit
	}
	return maxMigrationPerInstanceQueue
}

func (a *Agent) migrationGlobalQueueLimit() int {
	if a.migGlobalLimit > 0 {
		return a.migGlobalLimit
	}
	return maxMigrationGlobalQueue
}

func (a *Agent) migrationRejectQueueLimit() int {
	if a.migRejectLimit > 0 {
		return a.migRejectLimit
	}
	return max(a.migrationControlLimit()*8, 64)
}

func (a *Agent) migrationRejectFallbackTimeout() time.Duration {
	if a.migRejectFallbackTimeout > 0 {
		return a.migRejectFallbackTimeout
	}
	return defaultMigrationRejectFallback
}

func (a *Agent) pendingRevokeCap() int {
	if a.pendingRevokeLimit > 0 {
		return a.pendingRevokeLimit
	}
	return maxPendingRevokeFences
}

func fenceCoversPending(fenceSeq, pendingFence uint64, isRevoke bool) bool {
	return (isRevoke && fenceSeq >= pendingFence) || (!isRevoke && fenceSeq > pendingFence)
}

func (a *Agent) recordPendingRevokeLocked(instanceID, leaseID string, fenceSeq uint64) {
	if instanceID == "" || leaseID == "" || fenceSeq == 0 {
		return
	}
	limit := a.pendingRevokeCap()
	if a.pendingRevokeFences == nil {
		a.pendingRevokeFences = map[migrationLeaseKey]uint64{}
	}
	key := migrationLeaseKey{instanceID: instanceID, leaseID: leaseID}
	if cur, exists := a.pendingRevokeFences[key]; exists {
		if fenceSeq > cur {
			a.pendingRevokeFences[key] = fenceSeq
		}
		return
	}
	if len(a.pendingRevokeFences) < limit {
		a.pendingRevokeFences[key] = fenceSeq
		return
	}
	if a.pendingRevokeOverflow == nil {
		a.pendingRevokeOverflow = map[string]instanceRevokeOverflow{}
	}
	if ov, exists := a.pendingRevokeOverflow[instanceID]; exists {
		if fenceSeq > ov.maxFence {
			ov.maxFence = fenceSeq
		}
		if !ov.multiLease && ov.singleLeaseID != leaseID {
			ov.singleLeaseID = ""
			ov.multiLease = true
		}
		a.pendingRevokeOverflow[instanceID] = ov
		return
	}
	if len(a.pendingRevokeOverflow) < limit {
		a.pendingRevokeOverflow[instanceID] = instanceRevokeOverflow{
			maxFence:      fenceSeq,
			singleLeaseID: leaseID,
		}
		return
	}
	if a.pendingRevokeGlobalFence == 0 {
		a.pendingRevokeGlobalFence = fenceSeq
		a.pendingRevokeGlobalKey = key
		a.pendingRevokeGlobalMulti = false
		return
	}
	if fenceSeq > a.pendingRevokeGlobalFence {
		a.pendingRevokeGlobalFence = fenceSeq
	}
	if !a.pendingRevokeGlobalMulti && a.pendingRevokeGlobalKey != key {
		a.pendingRevokeGlobalKey = migrationLeaseKey{}
		a.pendingRevokeGlobalMulti = true
	}
}

func (a *Agent) recordPendingRevoke(instanceID, leaseID string, fenceSeq uint64) {
	a.mu.Lock()
	a.recordPendingRevokeLocked(instanceID, leaseID, fenceSeq)
	a.mu.Unlock()
}

func (a *Agent) clearPendingRevokeIfCovered(instanceID, leaseID string, fenceSeq uint64, isRevoke bool) {
	if instanceID == "" || leaseID == "" || fenceSeq == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	key := migrationLeaseKey{instanceID: instanceID, leaseID: leaseID}
	if cur, ok := a.pendingRevokeFences[key]; ok && fenceCoversPending(fenceSeq, cur, isRevoke) {
		delete(a.pendingRevokeFences, key)
	}
	if ov, ok := a.pendingRevokeOverflow[instanceID]; ok && !ov.multiLease && ov.singleLeaseID == leaseID && fenceCoversPending(fenceSeq, ov.maxFence, isRevoke) {
		delete(a.pendingRevokeOverflow, instanceID)
	}
	if a.pendingRevokeGlobalFence > 0 && !a.pendingRevokeGlobalMulti && a.pendingRevokeGlobalKey == key && fenceCoversPending(fenceSeq, a.pendingRevokeGlobalFence, isRevoke) {
		a.pendingRevokeGlobalFence = 0
		a.pendingRevokeGlobalKey = migrationLeaseKey{}
		a.pendingRevokeGlobalMulti = false
	}
}

func (a *Agent) reconcilePendingRevokesFromWAL(summary walLoadedSummary) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, pendingFence := range a.pendingRevokeFences {
		if summary.revokedFences[key] >= pendingFence || summary.activeMaxFence[key] > pendingFence {
			delete(a.pendingRevokeFences, key)
		}
	}
	for instID, ov := range a.pendingRevokeOverflow {
		if !ov.multiLease {
			key := migrationLeaseKey{instanceID: instID, leaseID: ov.singleLeaseID}
			if summary.revokedFences[key] >= ov.maxFence || summary.activeMaxFence[key] > ov.maxFence {
				delete(a.pendingRevokeOverflow, instID)
			}
			continue
		}
		if minActive := summary.instActiveMinFence[instID]; minActive > 0 && minActive <= ov.maxFence {
			continue
		}
		hasPendingForInst := false
		for key := range a.pendingRevokeFences {
			if key.instanceID == instID {
				hasPendingForInst = true
				break
			}
		}
		if !hasPendingForInst {
			delete(a.pendingRevokeOverflow, instID)
		}
	}
	if a.pendingRevokeGlobalFence > 0 {
		if !a.pendingRevokeGlobalMulti {
			key := a.pendingRevokeGlobalKey
			if summary.revokedFences[key] >= a.pendingRevokeGlobalFence || summary.activeMaxFence[key] > a.pendingRevokeGlobalFence {
				a.pendingRevokeGlobalFence = 0
				a.pendingRevokeGlobalKey = migrationLeaseKey{}
				a.pendingRevokeGlobalMulti = false
			}
		} else if len(a.pendingRevokeFences) == 0 && len(a.pendingRevokeOverflow) == 0 &&
			(summary.globalActiveMin == 0 || summary.globalActiveMin > a.pendingRevokeGlobalFence) {
			a.pendingRevokeGlobalFence = 0
			a.pendingRevokeGlobalKey = migrationLeaseKey{}
			a.pendingRevokeGlobalMulti = false
		}
	}
}

func (a *Agent) pendingRevokeFenceLocked(instanceID, leaseID string) uint64 {
	var fence uint64
	if a.pendingRevokeGlobalFence > fence {
		fence = a.pendingRevokeGlobalFence
	}
	if ov, ok := a.pendingRevokeOverflow[instanceID]; ok && ov.maxFence > fence {
		fence = ov.maxFence
	}
	if leaseID != "" {
		if leaseFence := a.pendingRevokeFences[migrationLeaseKey{instanceID: instanceID, leaseID: leaseID}]; leaseFence > fence {
			fence = leaseFence
		}
	}
	return fence
}

func (a *Agent) pendingRevokeFence(instanceID, leaseID string) uint64 {
	a.mu.Lock()
	fence := a.pendingRevokeFenceLocked(instanceID, leaseID)
	a.mu.Unlock()
	return fence
}

func (a *Agent) pendingRevokeBlockReason(instanceID, leaseID string, fenceSeq uint64) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pendingRevokeGlobalFence > 0 && (fenceSeq == 0 || fenceSeq <= a.pendingRevokeGlobalFence) {
		return fmt.Sprintf("migration lease revocation global watermark overflow (fence %d); refusing operation", a.pendingRevokeGlobalFence)
	}
	if ov, ok := a.pendingRevokeOverflow[instanceID]; ok && ov.maxFence > 0 && (fenceSeq == 0 || fenceSeq <= ov.maxFence) {
		return fmt.Sprintf("migration lease revocation backlog overflow (fence %d) for instance %s; refusing operation", ov.maxFence, instanceID)
	}
	if leaseID != "" {
		if pendingFence := a.pendingRevokeFences[migrationLeaseKey{instanceID: instanceID, leaseID: leaseID}]; pendingFence > 0 && (fenceSeq == 0 || fenceSeq <= pendingFence) {
			return fmt.Sprintf("unpersisted migration lease revocation (fence %d) for lease %s; refusing operation", pendingFence, leaseID)
		}
	}
	return ""
}

func (a *Agent) migrationBarrier(instanceID string) migrationOpBarrier {
	a.mu.Lock()
	defer a.mu.Unlock()
	var b migrationOpBarrier
	if q := a.migQueues[instanceID]; q != nil {
		if q.tail != nil {
			b.tailDone = q.tail.done
		}
		if len(q.leaseSyncs) > 0 {
			b.leaseSyncs = append([]*migrationBarrierHandle(nil), q.leaseSyncs...)
		}
	}
	return b
}

func (a *Agent) logMigrationRejectDrop(ctx context.Context, reason string) {
	if a.logger != nil {
		a.logger.WarnContext(ctx, "migration control reject queue saturated; failed to deliver error response", "reason", reason, "drops", a.migRejectDrops.Load())
	}
}

func (a *Agent) sendToSenderSafe(ctx context.Context, s Sender, msg *tunnelv1.AgentMessage) (panicked bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			err = errMigrationTaskPanicked
			if a.logger != nil {
				logCtx := ctx
				if logCtx == nil {
					logCtx = context.Background()
				}
				a.logger.ErrorContext(logCtx, "migration control sender panicked", "panic_type", fmt.Sprintf("%T", r))
			}
		}
	}()
	return false, s.Send(ctx, msg)
}

func (a *Agent) reconnectSenderSafe(ctx context.Context, s Sender) {
	rc, ok := s.(sessionReconnector)
	if !ok {
		return
	}
	defer func() {
		if r := recover(); r != nil && a.logger != nil {
			logCtx := ctx
			if logCtx == nil {
				logCtx = context.Background()
			}
			a.logger.ErrorContext(logCtx, "migration control sender reconnect panicked", "panic_type", fmt.Sprintf("%T", r))
		}
	}()
	rc.Reconnect()
}

func (a *Agent) dispatchMigrationReject(sessionCtx context.Context, msg *tunnelv1.AgentMessage) {
	if msg == nil {
		return
	}
	if sessionCtx == nil {
		sessionCtx = context.Background()
	}
	if sessionCtx.Err() != nil {
		return
	}
	a.wgMu.Lock()
	if sessionCtx.Err() != nil {
		a.wgMu.Unlock()
		return
	}
	a.mu.Lock()
	limit := a.migrationControlLimit()
	maxRejectBacklog := a.migrationRejectQueueLimit()
	if len(a.migRejectQueue)-a.migRejectHead >= maxRejectBacklog {
		s := a.sender
		gen := a.senderGen
		wedged := a.migRejectSenderWedged
		fallbackTimeout := a.migrationRejectFallbackTimeout()
		a.mu.Unlock()
		a.wgMu.Unlock()
		if s == nil {
			a.migRejectDrops.Add(1)
			a.logMigrationRejectDrop(sessionCtx, "sender disconnected")
			return
		}
		if !wedged {
			err := func() error {
				fctx, fcancel := context.WithTimeout(sessionCtx, fallbackTimeout)
				defer fcancel()
				_, sendErr := a.sendToSenderSafe(fctx, s, msg)
				return sendErr
			}()
			if err == nil {
				return
			}
			a.mu.Lock()
			if a.senderGen == gen {
				a.migRejectSenderWedged = true
			}
			a.mu.Unlock()
			a.migRejectDrops.Add(1)
			a.logMigrationRejectDrop(sessionCtx, err.Error())
			a.reconnectSenderSafe(sessionCtx, s)
			return
		}
		a.migRejectDrops.Add(1)
		a.logMigrationRejectDrop(sessionCtx, "sender wedged while reject queue saturated")
		a.reconnectSenderSafe(sessionCtx, s)
		return
	}
	a.migRejectQueue = append(a.migRejectQueue, func() {
		if err := a.sendMigrationMsgErr(sessionCtx, msg); err == nil {
			a.mu.Lock()
			a.migRejectSenderWedged = false
			a.mu.Unlock()
		}
	})
	spawn := a.migRejectWorkers < limit
	if spawn {
		a.migRejectWorkers++
		a.wg.Add(1)
	}
	a.mu.Unlock()
	a.wgMu.Unlock()
	if spawn {
		go a.runMigrationRejectWorker()
	}
}

func (a *Agent) runMigrationRejectWorker() {
	exitedCleanly := false
	defer func() {
		if !exitedCleanly {
			a.mu.Lock()
			a.migRejectWorkers--
			a.mu.Unlock()
		}
		a.wg.Done()
	}()
	for {
		a.mu.Lock()
		if a.migRejectHead >= len(a.migRejectQueue) {
			a.migRejectQueue = a.migRejectQueue[:0]
			a.migRejectHead = 0
			a.migRejectSenderWedged = false
			a.migRejectWorkers--
			exitedCleanly = true
			a.mu.Unlock()
			return
		}
		fn := a.migRejectQueue[a.migRejectHead]
		a.migRejectQueue[a.migRejectHead] = nil
		a.migRejectHead++
		if a.migRejectHead >= len(a.migRejectQueue) {
			a.migRejectQueue = a.migRejectQueue[:0]
			a.migRejectHead = 0
		} else if a.migRejectHead >= 64 && a.migRejectHead*2 >= len(a.migRejectQueue) {
			n := copy(a.migRejectQueue, a.migRejectQueue[a.migRejectHead:])
			clear(a.migRejectQueue[n:])
			a.migRejectQueue = a.migRejectQueue[:n]
			a.migRejectHead = 0
		}
		a.mu.Unlock()
		func() {
			defer func() {
				if r := recover(); r != nil && a.logger != nil {
					a.logger.ErrorContext(context.Background(), "migration control reject task panicked",
						"panic_type", fmt.Sprintf("%T", r))
				}
			}()
			fn()
		}()
	}
}

func (a *Agent) enqueueMigrationControl(sessionCtx context.Context, instanceID, leaseID string, fenceSeq uint64, kind migrationTaskKind, fn func(syncCtx context.Context) (*tunnelv1.AgentMessage, error), panicReply *tunnelv1.AgentMessage) bool {
	if sessionCtx == nil {
		sessionCtx = context.Background()
	}
	if kind == migrationTaskNonCritical && sessionCtx.Err() != nil {
		return true
	}
	barrier := &migrationBarrierHandle{leaseID: leaseID, done: make(chan struct{})}
	task := &migrationControlTask{
		kind:       kind,
		leaseID:    leaseID,
		fenceSeq:   fenceSeq,
		barrier:    barrier,
		panicReply: panicReply,
		sendReply: func(reply *tunnelv1.AgentMessage) {
			a.sendMigrationMsg(sessionCtx, reply)
		},
		run: func() (*tunnelv1.AgentMessage, error) {
			if kind == migrationTaskNonCritical {
				if err := sessionCtx.Err(); err != nil {
					return nil, err
				}
				return fn(sessionCtx)
			}
			return fn(context.WithoutCancel(sessionCtx))
		},
	}
	a.wgMu.Lock()
	if kind == migrationTaskNonCritical && sessionCtx.Err() != nil {
		a.wgMu.Unlock()
		barrier.err = context.Canceled
		close(barrier.done)
		return true
	}
	a.mu.Lock()
	perInstLimit := a.migrationPerInstanceQueueLimit()
	globalLimit := a.migrationGlobalQueueLimit()
	if kind != migrationTaskNonCritical {
		perInstLimit *= 2
		globalLimit *= 2
	}
	if a.migQueues == nil {
		a.migQueues = map[string]*migrationInstanceQueue{}
	}
	q := a.migQueues[instanceID]
	qLen := 0
	if q != nil {
		qLen = len(q.tasks)
	}
	if qLen >= perInstLimit || a.migQueuedTotal >= globalLimit {
		if kind == migrationTaskLeaseRevoke {
			a.recordPendingRevokeLocked(instanceID, leaseID, fenceSeq)
		}
		a.mu.Unlock()
		a.wgMu.Unlock()
		barrier.err = errors.New("node migration control queue saturated")
		close(barrier.done)
		return false
	}
	if q == nil {
		q = &migrationInstanceQueue{}
		a.migQueues[instanceID] = q
	}
	q.tasks = append(q.tasks, task)
	q.tail = barrier
	if kind != migrationTaskNonCritical {
		q.leaseSyncs = append(q.leaseSyncs, barrier)
	}
	a.migQueuedTotal++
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
	return true
}

func (a *Agent) finishMigrationTaskLocked(instanceID string, task *migrationControlTask, taskErr error) {
	if task != nil && task.kind == migrationTaskLeaseRevoke && taskErr != nil && !errors.Is(taskErr, migrationlease.ErrStaleFence) {
		a.recordPendingRevokeLocked(instanceID, task.leaseID, task.fenceSeq)
	}
	cur := a.migQueues[instanceID]
	if cur == nil {
		return
	}
	if task != nil && task.kind != migrationTaskNonCritical && len(cur.leaseSyncs) > 0 {
		for i, b := range cur.leaseSyncs {
			if b == task.barrier {
				cur.leaseSyncs = append(cur.leaseSyncs[:i], cur.leaseSyncs[i+1:]...)
				break
			}
		}
	}
	if len(cur.tasks) > 0 {
		a.migReady = append(a.migReady, instanceID)
	} else {
		delete(a.migQueues, instanceID)
	}
}

func (a *Agent) runMigrationControlWorker() {
	exitedCleanly := false
	var (
		hasPrev        bool
		prevInstanceID string
		prevTask       *migrationControlTask
		prevErr        error
	)
	defer func() {
		if !exitedCleanly {
			a.mu.Lock()
			if hasPrev {
				a.finishMigrationTaskLocked(prevInstanceID, prevTask, prevErr)
			}
			a.migWorkers--
			a.mu.Unlock()
		}
		a.wg.Done()
	}()
	for {
		a.mu.Lock()
		if hasPrev {
			a.finishMigrationTaskLocked(prevInstanceID, prevTask, prevErr)
			hasPrev = false
			prevInstanceID = ""
			prevTask = nil
			prevErr = nil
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
		a.migQueuedTotal--
		hasPrev = true
		prevInstanceID = instanceID
		prevTask = task
		prevErr = errMigrationTaskPanicked
		a.mu.Unlock()

		var (
			runErr   = errMigrationTaskPanicked
			replyMsg *tunnelv1.AgentMessage
			panicked bool
		)
		func() {
			defer func() {
				if r := recover(); r != nil {
					panicked = true
					runErr = errMigrationTaskPanicked
					if a.logger != nil {
						a.logger.ErrorContext(context.Background(), "migration control task panicked",
							"instance_id", instanceID,
							"lease_id", task.leaseID,
							"fence_seq", task.fenceSeq,
							"panic_type", fmt.Sprintf("%T", r))
					}
					if task.kind == migrationTaskLeaseRevoke {
						a.recordPendingRevoke(instanceID, task.leaseID, task.fenceSeq)
					}
				}
				task.barrier.err = runErr
				close(task.barrier.done)
			}()
			replyMsg, runErr = task.run()
		}()
		prevErr = runErr
		if panicked {
			replyMsg = task.panicReply
		}
		if replyMsg != nil && task.sendReply != nil {
			task.sendReply(replyMsg)
		}
	}
}

func (a *Agent) HandleControl(sessionCtx context.Context, msg *tunnelv1.ControlMessage) {
	var (
		opID, instanceID, kind, expectedRunOpID string
		fenceSeq                                uint64
		requireDurableStopAck                   bool
		stopGrace                               time.Duration
		ensuredContainerID                      string
		storageAbsentVerified                   bool
		dataProtection                          bool
		dataGeneration                          int32
		dataOwnerOpID                           string
		dataVerified                            bool
		allowCreateData                         bool
		migID                                   string
		migRole                                 tunnelv1.MigrationLeaseRole
		migFenceSeq                             uint64
		run                                     func(ctx context.Context) error
	)
	switch m := msg.GetPayload().(type) {
	case *tunnelv1.ControlMessage_Ensure:
		kind = "ensure"
		e := m.Ensure
		if e == nil || e.GetInstanceId() == "" {
			return
		}
		opID, instanceID, fenceSeq = e.GetOperationId(), e.GetInstanceId(), e.GetFenceSeq()
		migID, migRole, migFenceSeq = e.GetMigrationId(), e.GetMigrationLeaseRole(), e.GetMigrationFenceSeq()
		dataProtection = e.AllowCreateData != nil
		dataGeneration, dataOwnerOpID = e.GetDataGeneration(), e.GetDataOwnerOpId()
		spec := docker.Spec{
			InstanceID: instanceID, TenantID: e.GetTenantId(), Image: e.GetImage(),
			CPUMillis: e.GetLimits().GetCpuMillis(), MemoryBytes: e.GetLimits().GetMemoryBytes(),
			SandboxRuntime: e.GetSandboxRuntime(), Env: e.GetEnv(), RegistryToken: e.GetRegistryAuth().GetToken(),
			InPlaceIdentityRepair: e.GetInPlaceIdentityRepair(),
		}
		packages := e.GetAgentPackages()
		packageWait := PrepareOptions{Wait: e.GetAgentPackageWait(), WaitSeconds: e.GetAgentPackageWaitSeconds()}
		spec.AgentPackagesStrict = e.GetAgentPackageStrictImage()
		run = func(ctx context.Context) error {
			if !spec.InPlaceIdentityRepair && a.packages != nil && len(packages) > 0 {
				spec.AgentPackages = a.packages.Prepare(ctx, packages, packageWait)
			}
			if dataProtection {
				p, ok := a.prov.(dataProtectionEnsurer)
				if !ok {
					return provider.ErrDataProtectionUnsupported
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				cid, verified, err := p.EnsureWithDataProtection(ctx, spec, dataGeneration, dataOwnerOpID, allowCreateData)
				if err != nil {
					return err
				}
				if !verified {
					return fmt.Errorf("%w: provider did not verify generation %d owned by %s", provider.ErrDataAuthorization, dataGeneration, dataOwnerOpID)
				}
				dataVerified = true
				ensuredContainerID = cid
				return nil
			}
			if ep, ok := a.prov.(ensureWithIDProvider); ok {
				cid, err := ep.EnsureWithID(ctx, spec)
				if err != nil {
					return err
				}
				ensuredContainerID = cid
				return nil
			}
			return a.prov.Ensure(ctx, spec)
		}
	case *tunnelv1.ControlMessage_Stop:
		kind = "stop"
		opID, instanceID, expectedRunOpID = m.Stop.GetOperationId(), m.Stop.GetInstanceId(), m.Stop.GetExpectedRunOpId()
		requireDurableStopAck = m.Stop.GetRequireDurableStopAck()
		fenceSeq = m.Stop.GetFenceSeq()
		migID, migRole, migFenceSeq = m.Stop.GetMigrationId(), m.Stop.GetMigrationLeaseRole(), m.Stop.GetMigrationFenceSeq()
		stopGrace = time.Duration(m.Stop.GetGraceSeconds()) * time.Second
		run = func(ctx context.Context) error { return a.prov.Stop(ctx, instanceID, stopGrace) }
	case *tunnelv1.ControlMessage_Delete:
		kind = "delete"
		opID, instanceID, fenceSeq = m.Delete.GetOperationId(), m.Delete.GetInstanceId(), m.Delete.GetFenceSeq()
		migID, migRole, migFenceSeq = m.Delete.GetMigrationId(), m.Delete.GetMigrationLeaseRole(), m.Delete.GetMigrationFenceSeq()
		delReq := m.Delete
		keep := delReq.GetKeepVolume()
		var prevMig migrationOpBarrier
		if delReq.GetMigrationLeaseId() != "" || migID != "" {
			prevMig = a.migrationBarrier(instanceID)
		}
		run = func(ctx context.Context) error {
			if delReq.GetMigrationLeaseId() != "" || migID != "" {
				if reason := a.pendingRevokeBlockReason(instanceID, delReq.GetMigrationLeaseId(), delReq.GetMigrationFenceSeq()); reason != "" {
					return &migrationlease.AuthError{Code: "MIGRATION_LEASE_SYNC_FAILED", Msg: reason}
				}
				if prevMig.tailDone != nil {
					select {
					case <-prevMig.tailDone:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				for _, b := range prevMig.leaseSyncs {
					select {
					case <-b.done:
					case <-ctx.Done():
						return ctx.Err()
					}
					if b.err != nil && !errors.Is(b.err, migrationlease.ErrStaleFence) &&
						(b.leaseID == "" || b.leaseID == delReq.GetMigrationLeaseId()) {
						return &migrationlease.AuthError{Code: "MIGRATION_LEASE_SYNC_FAILED", Msg: fmt.Sprintf("preceding migration lease sync failed: %v", b.err)}
					}
				}
				leases := a.ensureMigrationLeases()
				unlockMigOp := leases.LockInstanceOp(instanceID)
				defer unlockMigOp()
				if err := ctx.Err(); err != nil {
					return err
				}
				if reason := a.pendingRevokeBlockReason(instanceID, delReq.GetMigrationLeaseId(), delReq.GetMigrationFenceSeq()); reason != "" {
					return &migrationlease.AuthError{Code: "MIGRATION_LEASE_SYNC_FAILED", Msg: reason}
				}
				if code, aerr := leases.AuthorizeDelete(delReq); aerr != nil {
					return &migrationlease.AuthError{Code: code, Msg: aerr.Error()}
				}
			}
			if err := a.prov.Delete(ctx, instanceID, keep); err != nil {
				return err
			}
			if !keep {
				if v, ok := a.prov.(storageAbsenceVerifier); ok {
					absent, verr := v.VerifyStorageAbsent(ctx, instanceID)
					if verr != nil {
						return fmt.Errorf("verify storage absent for %s: %w", instanceID, verr)
					}
					if !absent {
						return fmt.Errorf("storage for %s still exists after deletion", instanceID)
					}
					storageAbsentVerified = true
				}
			}
			return nil
		}
	case *tunnelv1.ControlMessage_RunImageBuild:
		a.startBuild(sessionCtx, m.RunImageBuild)
		return
	case *tunnelv1.ControlMessage_CancelImageBuild:
		a.cancelBuild(m.CancelImageBuild.GetBuildId(), m.CancelImageBuild.GetReason())
		return
	case *tunnelv1.ControlMessage_EgressPolicy:
		ctx, cancel := context.WithTimeout(context.WithoutCancel(sessionCtx), time.Minute)
		defer cancel()
		a.applyEgress(ctx, m.EgressPolicy)
		return
	case *tunnelv1.ControlMessage_NodeSettings:
		a.applyNodeSettings(m.NodeSettings)
		return
	case *tunnelv1.ControlMessage_SyncMigrationLease:
		if m.SyncMigrationLease == nil {
			return
		}
		req := m.SyncMigrationLease
		if req.GetInstanceId() == "" || req.GetMigrationLeaseId() == "" || req.GetMigrationFenceSeq() == 0 {
			a.dispatchMigrationReject(sessionCtx, &tunnelv1.AgentMessage{
				Payload: &tunnelv1.AgentMessage_SyncMigrationLeaseResult{
					SyncMigrationLeaseResult: &tunnelv1.SyncMigrationLeaseResult{
						RequestId: req.GetRequestId(),
						Ok:        false,
						ErrorCode: "MIGRATION_LEASE_SYNC_FAILED",
						Message:   "instance_id, migration_lease_id, and positive migration_fence_seq are required",
					},
				},
			})
			return
		}
		taskKind := migrationTaskLeaseSync
		if req.GetRevoke() {
			taskKind = migrationTaskLeaseRevoke
		}
		panicSyncReply := &tunnelv1.AgentMessage{
			Payload: &tunnelv1.AgentMessage_SyncMigrationLeaseResult{
				SyncMigrationLeaseResult: &tunnelv1.SyncMigrationLeaseResult{
					RequestId: req.GetRequestId(),
					Ok:        false,
					ErrorCode: "MIGRATION_LEASE_SYNC_FAILED",
					Message:   errMigrationTaskPanicked.Error(),
				},
			},
		}
		if !a.enqueueMigrationControl(sessionCtx, req.GetInstanceId(), req.GetMigrationLeaseId(), req.GetMigrationFenceSeq(), taskKind, func(syncCtx context.Context) (*tunnelv1.AgentMessage, error) {
			return a.handleSyncMigrationLease(syncCtx, req)
		}, panicSyncReply) {
			a.dispatchMigrationReject(sessionCtx, &tunnelv1.AgentMessage{
				Payload: &tunnelv1.AgentMessage_SyncMigrationLeaseResult{
					SyncMigrationLeaseResult: &tunnelv1.SyncMigrationLeaseResult{
						RequestId: req.GetRequestId(),
						Ok:        false,
						ErrorCode: "MIGRATION_LEASE_SYNC_FAILED",
						Message:   "node migration control queue saturated",
					},
				},
			})
		}
		return
	case *tunnelv1.ControlMessage_ProbeInstanceStorageSeal:
		if m.ProbeInstanceStorageSeal == nil {
			return
		}
		req := m.ProbeInstanceStorageSeal
		if strings.TrimSpace(req.GetInstanceId()) == "" {
			a.dispatchMigrationReject(sessionCtx, &tunnelv1.AgentMessage{
				Payload: &tunnelv1.AgentMessage_ProbeInstanceStorageSealResult{
					ProbeInstanceStorageSealResult: &tunnelv1.ProbeInstanceStorageSealResponse{
						RequestId: req.GetRequestId(),
						Ok:        false,
						ErrorCode: "PROBE_FAILED: instance_id is required",
					},
				},
			})
			return
		}
		panicProbeReply := &tunnelv1.AgentMessage{
			Payload: &tunnelv1.AgentMessage_ProbeInstanceStorageSealResult{
				ProbeInstanceStorageSealResult: &tunnelv1.ProbeInstanceStorageSealResponse{
					RequestId: req.GetRequestId(),
					Ok:        false,
					ErrorCode: "PROBE_FAILED: " + errMigrationTaskPanicked.Error(),
				},
			},
		}
		if !a.enqueueMigrationControl(sessionCtx, req.GetInstanceId(), "", 0, migrationTaskNonCritical, func(ctx context.Context) (*tunnelv1.AgentMessage, error) {
			return a.handleProbeInstanceStorageSeal(ctx, req), nil
		}, panicProbeReply) {
			a.dispatchMigrationReject(sessionCtx, &tunnelv1.AgentMessage{
				Payload: &tunnelv1.AgentMessage_ProbeInstanceStorageSealResult{
					ProbeInstanceStorageSealResult: &tunnelv1.ProbeInstanceStorageSealResponse{
						RequestId: req.GetRequestId(),
						Ok:        false,
						ErrorCode: "PROBE_FAILED: node migration control queue saturated",
					},
				},
			})
		}
		return
	case *tunnelv1.ControlMessage_VerifySourceVolumeSeal:
		if m.VerifySourceVolumeSeal == nil {
			return
		}
		req := m.VerifySourceVolumeSeal
		if req.GetInstanceId() == "" {
			a.dispatchMigrationReject(sessionCtx, &tunnelv1.AgentMessage{
				Payload: &tunnelv1.AgentMessage_Result{
					Result: &tunnelv1.OperationResult{
						OperationId:        req.GetOperationId(),
						MigrationId:        req.GetMigrationId(),
						MigrationLeaseRole: req.GetMigrationLeaseRole(),
						MigrationFenceSeq:  req.GetMigrationFenceSeq(),
						Ok:                 false,
						ErrorCode:          "INVALID_MIGRATION_LEASE_FENCE",
						Message:            "instance_id, migration_id, migration_lease_id, and positive migration_fence_seq are required",
					},
				},
			})
			return
		}
		panicSealReply := &tunnelv1.AgentMessage{
			Payload: &tunnelv1.AgentMessage_Result{
				Result: &tunnelv1.OperationResult{
					OperationId:        req.GetOperationId(),
					MigrationId:        req.GetMigrationId(),
					MigrationLeaseRole: req.GetMigrationLeaseRole(),
					MigrationFenceSeq:  req.GetMigrationFenceSeq(),
					Ok:                 false,
					ErrorCode:          "SOURCE_SEAL_ERROR",
					Message:            errMigrationTaskPanicked.Error(),
				},
			},
		}
		if !a.enqueueMigrationControl(sessionCtx, req.GetInstanceId(), req.GetMigrationLeaseId(), req.GetMigrationFenceSeq(), migrationTaskNonCritical, func(ctx context.Context) (*tunnelv1.AgentMessage, error) {
			return a.handleVerifySourceVolumeSeal(ctx, req), nil
		}, panicSealReply) {
			a.dispatchMigrationReject(sessionCtx, &tunnelv1.AgentMessage{
				Payload: &tunnelv1.AgentMessage_Result{
					Result: &tunnelv1.OperationResult{
						OperationId:        req.GetOperationId(),
						MigrationId:        req.GetMigrationId(),
						MigrationLeaseRole: req.GetMigrationLeaseRole(),
						MigrationFenceSeq:  req.GetMigrationFenceSeq(),
						Ok:                 false,
						ErrorCode:          "MIGRATION_CONTROL_BUSY",
						Message:            "node migration control queue saturated",
					},
				},
			})
		}
		return
	default:
		a.logger.Warn("ignoring unknown control message", "type", typeName(msg))
		return
	}
	a.wgMu.Lock()
	a.wg.Add(1)
	a.wgMu.Unlock()
	go func() {
		defer a.wg.Done()
		unlock := a.lockInstance(instanceID)
		defer unlock()
		parent := context.WithoutCancel(sessionCtx)
		if dataProtection {
			parent = sessionCtx
		}
		ctx, cancel := context.WithTimeout(parent, operationTimeout)
		defer cancel()
		if dataProtection {
			if ctx.Err() != nil {
				return
			}
			if !a.supportsDataProtection() ||
				(msg.GetEnsure().GetInPlaceIdentityRepair() && !a.supportsIdentityRepair()) {
				a.reportOperation(ctx, instanceID, attachMigrationMeta(&tunnelv1.OperationResult{
					OperationId: opID, ErrorCode: provider.CodeDataProtectionUnsupported,
					Message: "upgrade the node and configure persistent operation state before protected startup",
				}, migID, migRole, migFenceSeq))
				return
			}
		}
		if kind == "ensure" && a.ops != nil && opID != "" {
			if stale, reason := a.ops.checkEnsure(instanceID, opID, fenceSeq); stale {
				a.logger.Warn("rejecting stale ensure operation on node", "operation_id", opID, "instance_id", instanceID, "reason", reason)
				a.reportOperation(ctx, instanceID, attachMigrationMeta(&tunnelv1.OperationResult{
					OperationId: opID, Ok: false, ErrorCode: "ATTEMPT_SUPERSEDED", Message: reason,
				}, migID, migRole, migFenceSeq))
				return
			}
		}
		if kind == "delete" && a.ops != nil && opID != "" {
			if stale, reason := a.ops.checkDelete(instanceID, opID, fenceSeq); stale {
				a.logger.Warn("rejecting stale delete operation on node", "operation_id", opID, "instance_id", instanceID, "reason", reason)
				a.reportOperation(ctx, instanceID, attachMigrationMeta(&tunnelv1.OperationResult{
					OperationId: opID, Ok: false, ErrorCode: "ATTEMPT_SUPERSEDED", Message: reason,
				}, migID, migRole, migFenceSeq))
				return
			}
		}
		migMeta := migrationResultMeta{id: migID, role: migRole, fenceSeq: migFenceSeq}
		var verifiedContainerID string
		if kind == "stop" && a.ops != nil && opID != "" {
			if prev := a.ops.completedStop(instanceID, opID); prev != nil {
				a.logger.Info("skipping duplicate stop operation on node", "operation_id", opID, "instance_id", instanceID)
				a.reportOperation(ctx, instanceID, attachMigrationMeta(prev, migID, migRole, migFenceSeq))
				return
			}
			if requireDurableStopAck && a.ops.isCorrupted() {
				a.logger.Error("refusing protected stop while node WAL is corrupted", "operation_id", opID, "instance_id", instanceID)
				a.reportOperation(ctx, instanceID, attachMigrationMeta(&tunnelv1.OperationResult{
					OperationId: opID, Ok: false, ErrorCode: "STATE_PERSIST_ERROR",
					Message: "node op state is corrupted; refusing protected stop",
				}, migID, migRole, migFenceSeq))
				return
			}
			if stale, reason := a.ops.checkStopTombstone(instanceID, opID, fenceSeq); stale {
				a.logger.Warn("rejecting stale stop against deleted tombstone on node", "operation_id", opID, "instance_id", instanceID, "reason", reason)
				a.reportOperation(ctx, instanceID, attachMigrationMeta(&tunnelv1.OperationResult{
					OperationId: opID, Ok: false, ErrorCode: provider.CodeStaleStop, Message: reason,
				}, migID, migRole, migFenceSeq))
				return
			}
			if requireDurableStopAck && expectedRunOpID == "" {
				a.logger.Warn("rejecting protected stop without expected_run_op_id on node", "operation_id", opID, "instance_id", instanceID)
				a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStopNotDispatched, "protected stop requires expected_run_op_id", true, migMeta)
				return
			}
			if prevOpID, prevToken, doneSame := a.ops.alreadyCompletedSameStop(instanceID, opID, expectedRunOpID, fenceSeq); doneSame {
				chkCtx, chkCancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
				st, serr := a.prov.Status(chkCtx, instanceID)
				chkCancel()
				if serr != nil {
					a.logger.Warn("failed to verify already-stopped container on retried stop; returning retryable error",
						"operation_id", opID, "prior_attempt_id", prevOpID, "instance_id", instanceID, "error", serr)
					a.reportOperation(ctx, instanceID, attachMigrationMeta(&tunnelv1.OperationResult{
						OperationId: opID, Ok: false, ErrorCode: errorCode(serr),
						Message: fmt.Sprintf("verify already-stopped instance %s: %v", instanceID, serr),
					}, migID, migRole, migFenceSeq))
					return
				}
				if st.State == docker.StateMissing || (isConfirmedStoppedStatus(st.State, st.Detail) && (prevToken == "" || st.RuntimeToken == prevToken)) {
					a.logger.Info("confirming retried stop operation already completed by earlier attempt",
						"operation_id", opID, "prior_attempt_id", prevOpID, "instance_id", instanceID)
					res := attachMigrationMeta(&tunnelv1.OperationResult{OperationId: opID, Ok: true}, migID, migRole, migFenceSeq)
					if perr := a.ops.recordCompletedSameStop(instanceID, opID, fenceSeq, res); perr != nil && requireDurableStopAck {
						res = attachMigrationMeta(&tunnelv1.OperationResult{
							OperationId: opID, Ok: false, ErrorCode: "STATE_PERSIST_ERROR",
							Message: fmt.Sprintf("failed to persist idempotent stop confirmation (%s): %v", opID, perr),
						}, migID, migRole, migFenceSeq)
					}
					a.reportOperation(ctx, instanceID, res)
					return
				}
				if prevToken == "" || st.RuntimeToken == "" || st.RuntimeToken == prevToken {
					a.logger.Warn("already-stopped container is not in confirmed stopped state on retried stop; returning retryable error",
						"operation_id", opID, "prior_attempt_id", prevOpID, "instance_id", instanceID, "state", st.State, "detail", st.Detail)
					a.reportOperation(ctx, instanceID, attachMigrationMeta(&tunnelv1.OperationResult{
						OperationId: opID, Ok: false, ErrorCode: "PROVIDER_ERROR",
						Message: fmt.Sprintf("instance %s is not in confirmed stopped state (%s: %s)", instanceID, st.State, st.Detail),
					}, migID, migRole, migFenceSeq))
					return
				}
				a.logger.Warn("rejecting retried stop: previously stopped container was replaced",
					"operation_id", opID, "prior_attempt_id", prevOpID, "instance_id", instanceID,
					"stopped_token", prevToken, "live_token", st.RuntimeToken)
				a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStaleStop,
					fmt.Sprintf("container %s stopped by %s was replaced by %s", prevToken, prevOpID, st.RuntimeToken),
					requireDurableStopAck, migMeta)
				return
			}
			var (
				preflightDone     bool
				preflightHasToken bool
			)
			if prev, stale, runMismatchOnly, reason := a.ops.checkStop(instanceID, opID, expectedRunOpID, fenceSeq); prev != nil {
				a.logger.Info("skipping duplicate stop operation on node", "operation_id", opID, "instance_id", instanceID)
				a.reportOperation(ctx, instanceID, attachMigrationMeta(prev, migID, migRole, migFenceSeq))
				return
			} else if stale {
				reconciled := false
				replacedByToken := false
				if runMismatchOnly {
					if a.ops.hasRuntimeToken(instanceID) {
						tokCtx, tokCancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
						st, serr := a.prov.Status(tokCtx, instanceID)
						tokCancel()
						if serr == nil && st.RuntimeToken != "" {
							preflightDone = true
							preflightHasToken = true
							if a.ops.reconcileRuntimeToken(instanceID, st.RuntimeToken) {
								replacedByToken = true
								reconciled = true
							}
						}
					}
					if !reconciled && !requireDurableStopAck && a.ops.isStrictlyNewerFence(instanceID, fenceSeq) {
						reconciled = true
					}
				}
				if reconciled {
					if replacedByToken && a.rejectDuplicateOrStaleStop(ctx, instanceID, opID, expectedRunOpID, fenceSeq, requireDurableStopAck, "rejecting stale stop operation after container replacement", migMeta) {
						return
					}
				} else {
					a.rejectStaleStop(ctx, instanceID, opID, fenceSeq, requireDurableStopAck, "rejecting stale stop operation on node", reason, migMeta)
					return
				}
			}
			_, supportsContainerStop := a.prov.(containerStopper)
			if !preflightDone && ((expectedRunOpID != "" && requireDurableStopAck) || a.ops.hasRuntimeToken(instanceID)) {
				tokCtx, tokCancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
				st, serr := a.prov.Status(tokCtx, instanceID)
				tokCancel()
				if serr != nil {
					if requireDurableStopAck {
						a.logger.Warn("pre-stop container status inspect failed for protected stop; failing closed without stopping",
							"operation_id", opID, "instance_id", instanceID, "error", serr)
						a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStopNotDispatched,
							fmt.Sprintf("inspect container identity before protected stop: %v", serr), true, migMeta)
						return
					}
				} else if st.RuntimeToken != "" {
					preflightHasToken = true
					if a.ops.hasRuntimeToken(instanceID) {
						if a.ops.reconcileRuntimeToken(instanceID, st.RuntimeToken) &&
							a.rejectDuplicateOrStaleStop(ctx, instanceID, opID, expectedRunOpID, fenceSeq, requireDurableStopAck, "rejecting stale stop operation after container replacement", migMeta) {
							return
						}
					} else if requireDurableStopAck {
						a.logger.Warn("protected stop cannot verify container identity: WAL has no recorded container ID for current ensure",
							"operation_id", opID, "instance_id", instanceID, "expected_run_op_id", expectedRunOpID)
						a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStopNotDispatched,
							"container identity for current ensure is not recorded in node WAL", true, migMeta)
						return
					}
				} else if requireDurableStopAck && st.State != docker.StateMissing && (a.ops.hasRuntimeToken(instanceID) || supportsContainerStop) {
					a.logger.Warn("pre-stop container identity token unavailable for protected stop; failing closed without stopping",
						"operation_id", opID, "instance_id", instanceID)
					a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStopNotDispatched,
						"container identity token unavailable before protected stop", true, migMeta)
					return
				}
			}
			verifiedContainerID = a.ops.runtimeTokenFor(instanceID, expectedRunOpID)
			if cs, ok := a.prov.(containerStopper); ok {
				if verifiedContainerID != "" {
					cid := verifiedContainerID
					run = func(ctx context.Context) error { return cs.StopContainer(ctx, instanceID, cid, stopGrace) }
				} else if requireDurableStopAck {
					a.logger.Warn("protected stop has no verified container ID binding for expected run at dispatch; failing closed without name-based stop",
						"operation_id", opID, "instance_id", instanceID, "expected_run_op_id", expectedRunOpID)
					a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStopNotDispatched,
						"protected stop requires verified container ID binding for expected_run_op_id", true, migMeta)
					return
				}
			} else if requireDurableStopAck && preflightHasToken && verifiedContainerID == "" {
				a.logger.Warn("protected stop has no verified runtime token binding for expected run at dispatch; failing closed without stopping",
					"operation_id", opID, "instance_id", instanceID, "expected_run_op_id", expectedRunOpID)
				a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStopNotDispatched,
					"protected stop requires verified runtime token binding for expected_run_op_id", true, migMeta)
				return
			}
		}
		if msg.GetEnsure() != nil && a.ensureGate != nil {
			if err := a.ensureGate.Check(ctx); err != nil {
				res := attachMigrationMeta(&tunnelv1.OperationResult{OperationId: opID, Ok: false, ErrorCode: errorCode(err), Message: err.Error()}, migID, migRole, migFenceSeq)
				if a.ops != nil && a.ops.unusedDataGrant(msg.GetEnsure()) {
					res.DataGeneration, res.DataOwnerOpId = dataGeneration, dataOwnerOpID
				}
				a.logger.Warn("instance operation blocked by ensure gate", "operation_id", opID, "instance_id", instanceID, "error", err)
				if a.ops != nil {
					_ = a.ops.record(instanceID, kind, opID, fenceSeq, res)
				}
				a.reportOperation(ctx, instanceID, res)
				return
			}
		}
		if a.ops != nil {
			berr := a.ops.beginWithMeta(instanceID, kind, opID, expectedRunOpID, fenceSeq, verifiedContainerID,
				kind == "stop" && opID != "", msg.GetEnsure(), &allowCreateData, migMeta)
			if errors.Is(berr, provider.ErrDataAuthorization) {
				a.reportOperation(ctx, instanceID, attachMigrationMeta(&tunnelv1.OperationResult{
					OperationId: opID, ErrorCode: provider.CodeDataAuthorization, Message: berr.Error(),
				}, migID, migRole, migFenceSeq))
				return
			}
			if berr != nil {
				a.logger.Error("persist node op state before execution failed; refusing to mutate instance",
					"operation_id", opID, "instance_id", instanceID, "kind", kind, "error", berr)
				if kind == "stop" && !errors.Is(berr, errUncertainPersist) {
					a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStopNotDispatched, berr.Error(), requireDurableStopAck, migMeta)
					return
				}
				a.reportOperation(ctx, instanceID, &tunnelv1.OperationResult{
					OperationId: opID, Ok: false, ErrorCode: "STATE_PERSIST_ERROR", Message: berr.Error(),
					MigrationId: migID, MigrationLeaseRole: migRole, MigrationFenceSeq: migFenceSeq,
				})
				return
			}
			if kind == "stop" && opID != "" {
				defer a.ops.clearInFlightStop(instanceID, opID)
			}
		}
		err := run(ctx)
		if err != nil && kind == "stop" && !errors.Is(err, provider.ErrStaleStop) && !errors.Is(err, provider.ErrStopNotDispatched) {
			checkCtx, checkCancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
			st, serr := a.prov.Status(checkCtx, instanceID)
			checkCancel()
			if serr == nil && (st.State == docker.StateMissing ||
				(isConfirmedStoppedStatus(st.State, st.Detail) &&
					(verifiedContainerID == "" || st.RuntimeToken == verifiedContainerID))) {
				a.logger.Warn("stop returned error but container is confirmed stopped; reconciling result to ok",
					"operation_id", opID, "instance_id", instanceID, "error", err, "state", st.State, "detail", st.Detail)
				err = nil
			}
		}
		var runtimeToken string
		if err == nil && msg.GetEnsure() != nil {
			a.applyEgress(ctx, nil)
			if a.ops != nil && opID != "" {
				if ensuredContainerID != "" {
					runtimeToken = ensuredContainerID
				} else {
					tokCtx, tokCancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
					if st, serr := a.prov.Status(tokCtx, instanceID); serr == nil && st.RuntimeToken != "" {
						runtimeToken = st.RuntimeToken
					}
					tokCancel()
				}
			}
		}
		if err != nil && msg.GetEnsure() != nil && a.ops != nil && opID != "" {
			checkCtx, checkCancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
			if st, serr := a.prov.Status(checkCtx, instanceID); serr == nil &&
				(st.State == docker.StateMissing || isConfirmedStoppedStatus(st.State, st.Detail)) {
				a.ops.clearFailedEnsureRun(instanceID, opID)
			}
			checkCancel()
		}
		res := &tunnelv1.OperationResult{
			OperationId:           opID,
			Ok:                    err == nil,
			StorageAbsentVerified: err == nil && storageAbsentVerified,
			MigrationId:           migID,
			MigrationLeaseRole:    migRole,
			MigrationFenceSeq:     migFenceSeq,
		}
		if err == nil && dataVerified {
			res.DataGeneration, res.DataOwnerOpId, res.DataVerified = dataGeneration, dataOwnerOpID, true
		}
		if err != nil {
			res.ErrorCode, res.Message = errorCode(err), err.Error()
			a.logger.Warn("instance operation failed", "operation_id", opID, "instance_id", instanceID, "error", err)
		}
		if a.ops != nil {
			if perr := a.ops.recordWithToken(instanceID, kind, opID, fenceSeq, res, runtimeToken); perr != nil {
				a.logger.Error("persist node op state after operation failed",
					"operation_id", opID, "instance_id", instanceID, "kind", kind, "error", perr)
				if res.GetOk() {
					res.Ok = false
					res.StorageAbsentVerified = false
					res.DataGeneration, res.DataOwnerOpId, res.DataVerified = 0, "", false
					res.ErrorCode = "STATE_PERSIST_ERROR"
					res.Message = fmt.Sprintf("failed to persist %s result (%s): %v", kind, opID, perr)
				} else if kind == "stop" && isDefinitiveStopRejection(res.GetErrorCode()) {
					origCode := res.GetErrorCode()
					res.ErrorCode = "STATE_PERSIST_ERROR"
					res.Message = fmt.Sprintf("failed to persist stop rejection (%s): %v", origCode, perr)
				}
			}
		}
		a.reportOperation(ctx, instanceID, res)
	}()
}

type migrationResultMeta struct {
	id       string
	role     tunnelv1.MigrationLeaseRole
	fenceSeq uint64
}

func (a *Agent) rejectDuplicateOrStaleStop(ctx context.Context, instanceID, opID, expectedRunOpID string, fenceSeq uint64, requireDurableStopAck bool, staleMsg string, meta migrationResultMeta) bool {
	prev, stale, _, reason := a.ops.checkStop(instanceID, opID, expectedRunOpID, fenceSeq)
	if prev != nil {
		a.logger.Info("skipping duplicate stop operation on node", "operation_id", opID, "instance_id", instanceID)
		a.reportOperation(ctx, instanceID, attachMigrationMeta(prev, meta.id, meta.role, meta.fenceSeq))
		return true
	}
	if stale {
		a.rejectStaleStop(ctx, instanceID, opID, fenceSeq, requireDurableStopAck, staleMsg, reason, meta)
		return true
	}
	return false
}

func (a *Agent) rejectStaleStop(ctx context.Context, instanceID, opID string, fenceSeq uint64, requireDurableStopAck bool, msg, reason string, meta migrationResultMeta) {
	a.logger.Warn(msg, "operation_id", opID, "instance_id", instanceID, "reason", reason)
	a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStaleStop, reason, requireDurableStopAck, meta)
}

func (a *Agent) reportPreDispatchStopRejection(ctx context.Context, instanceID, opID string, fenceSeq uint64, code, msg string, requireDurableCache bool, meta migrationResultMeta) {
	res := attachMigrationMeta(&tunnelv1.OperationResult{OperationId: opID, Ok: false, ErrorCode: code, Message: msg}, meta.id, meta.role, meta.fenceSeq)
	if a.ops != nil {
		if perr := a.ops.recordPreDispatchStopRejection(instanceID, opID, fenceSeq, res); perr != nil {
			a.logger.Warn("persist pre-dispatch stop rejection failed",
				"operation_id", opID, "instance_id", instanceID, "code", code, "error", perr)
			if requireDurableCache {
				res.ErrorCode = "STATE_PERSIST_ERROR"
				res.Message = fmt.Sprintf("failed to persist stop rejection (%s): %v", code, perr)
			}
		}
	}
	a.reportOperation(ctx, instanceID, res)
}

const statusTimeout = 10 * time.Second

func (a *Agent) reportOperation(ctx context.Context, instanceID string, res *tunnelv1.OperationResult) {
	a.reconcileMu.RLock()
	defer a.reconcileMu.RUnlock()
	origMigID, origMigRole, origMigFence := res.GetMigrationId(), res.GetMigrationLeaseRole(), res.GetMigrationFenceSeq()
	baseCtx := context.WithoutCancel(ctx)
	statusCtx, cancel := context.WithTimeout(baseCtx, statusTimeout)
	st, stErr := a.prov.Status(statusCtx, instanceID)
	cancel()
	if stErr == nil && a.ops != nil {
		tagOpID, promoted := a.ops.reconcileStopped(instanceID, st.State, st.Detail, st.RuntimeToken)
		st.Detail = annotateStoppedDetail(st.State, st.Detail, tagOpID)
		if promoted != nil && promoted.GetOperationId() == res.GetOperationId() {
			res = attachMigrationMeta(promoted, origMigID, origMigRole, origMigFence)
		}
	}
	if a.ops != nil && !res.GetOk() && res.GetOperationId() != "" {
		if done := a.ops.completedStop(instanceID, res.GetOperationId()); done != nil && done.GetOk() {
			res = attachMigrationMeta(done, origMigID, origMigRole, origMigFence)
		}
	}
	if a.ops != nil && (stErr != nil || (st.State == docker.StateStopped && !isConfirmedStoppedStatus(st.State, st.Detail))) &&
		a.ops.isUnconfirmedPendingStopError(instanceID, res) {
		if stErr == nil {
			_ = a.sendWithErr(baseCtx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: statusMsg(st)}})
		}
		return
	}
	if err := a.sendWithErr(baseCtx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Result{Result: res}}); err == nil && a.ops != nil {
		a.ops.markDelivered(instanceID, res)
	}
	if stErr == nil {
		_ = a.sendWithErr(baseCtx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: statusMsg(st)}})
	}
}

func (a *Agent) sendWithErr(parent context.Context, msg *tunnelv1.AgentMessage) error {
	a.mu.Lock()
	s := a.sender
	a.mu.Unlock()
	if s == nil {
		return errors.New("node sender is not connected")
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	if err := s.Send(ctx, msg); err != nil {
		a.logger.Debug("message not delivered; reconcile/replay will catch up", "error", err)
		return err
	}
	return nil
}

func (a *Agent) Reconcile(ctx context.Context) *tunnelv1.ReconcileReport {
	var preListReplay []replayItem
	if a.ops != nil {
		preListReplay = a.ops.snapshotReplay(false)
	}
	budget := a.reconcileBudget
	if budget <= 0 {
		budget = reconcileTimeout
	}
	recCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	list, err := a.prov.List(recCtx)
	if err != nil {
		a.logger.WarnContext(ctx, "reconcile", "error", err)
		replayCtx, replayCancel := context.WithTimeout(ctx, statusTimeout)
		a.replayItems(replayCtx, preListReplay)
		replayCancel()
		return nil
	}
	replayByInst := make(map[string]*tunnelv1.OperationResult, len(preListReplay))
	for _, it := range preListReplay {
		replayByInst[it.instanceID] = it.res
	}
	r := &tunnelv1.ReconcileReport{Instances: make([]*tunnelv1.InstanceStatus, 0, len(list))}
	seen := make(map[string]struct{}, len(list))
	var tags []string
	if a.ops != nil && len(list) > 0 {
		var promoted map[string]*tunnelv1.OperationResult
		tags, promoted = a.ops.reconcileStoppedBatch(list)
		for id, res := range promoted {
			replayByInst[id] = res
		}
	}
	for i, s := range list {
		seen[s.InstanceID] = struct{}{}
		if i < len(tags) {
			s.Detail = annotateStoppedDetail(s.State, s.Detail, tags[i])
		}
		r.Instances = append(r.Instances, statusMsg(s))
	}
	if a.ops != nil {
		a.probeMissingStops(recCtx, seen, a.ops.pendingStopInstanceIDs(), &a.pendingStopCursor, r, replayByInst)
		a.probeMissingStops(recCtx, seen, a.ops.confirmedStoppedInstanceIDs(), &a.confirmedStopCursor, r, replayByInst)
	}
	if len(replayByInst) > 0 {
		ids := make([]string, 0, len(replayByInst))
		for id := range replayByInst {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		items := make([]replayItem, 0, len(ids))
		for _, id := range ids {
			items = append(items, replayItem{instanceID: id, res: replayByInst[id]})
		}
		replayCtx, replayCancel := context.WithTimeout(ctx, statusTimeout)
		a.replayItems(replayCtx, items)
		replayCancel()
	}
	return r
}

func (a *Agent) probeMissingStops(recCtx context.Context, seen map[string]struct{}, ids []string, cursorField *string, r *tunnelv1.ReconcileReport, replayByInst map[string]*tunnelv1.OperationResult) {
	if len(ids) == 0 || recCtx.Err() != nil {
		return
	}
	a.mu.Lock()
	cursor := *cursorField
	a.mu.Unlock()
	startIdx := 0
	if cursor != "" {
		for i, id := range ids {
			if id > cursor {
				startIdx = i
				break
			}
		}
	}
	lastCursor := cursor
	var probed []guardedStopObservation
	for i := 0; i < len(ids); i++ {
		instID := ids[(startIdx+i)%len(ids)]
		if _, ok := seen[instID]; ok {
			continue
		}
		if recCtx.Err() != nil {
			break
		}
		lastCursor = instID
		seen[instID] = struct{}{}
		guard, ok := a.ops.stopProbeGuard(instID)
		if !ok {
			continue
		}
		stCtx, stCancel := context.WithTimeout(recCtx, statusTimeout)
		st, serr := a.prov.Status(stCtx, instID)
		stCancel()
		if serr != nil {
			continue
		}
		if st.State == docker.StateMissing || isConfirmedStoppedStatus(st.State, st.Detail) {
			probed = append(probed, guardedStopObservation{
				status:   st,
				hasGuard: true,
				guard:    guard,
			})
		}
	}
	if len(probed) > 0 {
		tags, promoted, stale := a.ops.reconcileStoppedBatchGuarded(probed)
		for id, res := range promoted {
			replayByInst[id] = res
		}
		for i, ob := range probed {
			if stale[i] {
				continue
			}
			st := ob.status
			st.Detail = annotateStoppedDetail(st.State, st.Detail, tags[i])
			r.Instances = append(r.Instances, statusMsg(st))
		}
	}
	a.mu.Lock()
	*cursorField = lastCursor
	a.mu.Unlock()
}

func (a *Agent) Heartbeat() *tunnelv1.Heartbeat {
	hb := &tunnelv1.Heartbeat{ActiveBuilds: a.activeBuilds()}
	if a.firewallHealth != nil {
		health := a.firewallHealth()
		hb.HostFirewall = &tunnelv1.HostFirewallStatus{
			Healthy: health.Healthy, IncidentId: health.IncidentID, TransitionSequence: health.TransitionSequence,
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cpu, mem, running, err := a.prov.RunningUsage(ctx)
	if err != nil {
		a.logger.Warn("collect usage", "error", err)
		return hb
	}
	hb.Used = &tunnelv1.Resources{CpuMillis: cpu, MemoryBytes: mem}
	hb.RunningInstances = int32(min(running, 1<<30)) //nolint:gosec // 已限制范围
	return hb
}

func (a *Agent) ReportFirewallHealth(ctx context.Context, health FirewallHealth) error {
	hb := a.Heartbeat()
	hb.HostFirewall = &tunnelv1.HostFirewallStatus{
		Healthy: health.Healthy, IncidentId: health.IncidentID, TransitionSequence: health.TransitionSequence,
	}
	a.mu.Lock()
	s := a.sender
	a.mu.Unlock()
	if s == nil {
		return errors.New("node sender is not configured")
	}
	sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return s.Send(sendCtx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: hb}})
}

func (a *Agent) supportsDataProtection() bool {
	if _, ok := a.prov.(dataProtectionEnsurer); !ok || a.ops == nil {
		return false
	}
	a.ops.mu.Lock()
	defer a.ops.mu.Unlock()
	return a.ops.statePath != "" && !a.ops.corrupted
}

func (a *Agent) supportsIdentityRepair() bool {
	p, ok := a.prov.(interface{ SupportsInPlaceIdentityRepair() bool })
	return ok && p.SupportsInPlaceIdentityRepair()
}

const (
	formFactorBareMetal    = "bare-metal"
	formFactorContainerVPS = "container-vps"
	formFactorKVMVM        = "kvm-vm"
	formFactorUnknown      = "unknown"
)

func isCacheableFormFactor(ff string) bool {
	return ff != "" && !strings.EqualFold(ff, formFactorUnknown)
}

func (a *Agent) formFactor() string {
	if cached := a.cachedFormFactor.Load(); cached != nil {
		return *cached
	}
	a.formFactorMu.Lock()
	defer a.formFactorMu.Unlock()
	if cached := a.cachedFormFactor.Load(); cached != nil {
		return *cached
	}
	detect := a.detectFormFactor
	if detect == nil {
		detect = DetectFormFactor
	}
	ff := strings.TrimSpace(detect())
	if isCacheableFormFactor(ff) {
		v := ff
		a.cachedFormFactor.Store(&v)
	}
	return ff
}

func (a *Agent) kvmAvailable() bool {
	if a.kvmDevicePath != "" {
		_, err := os.Stat(a.kvmDevicePath)
		return err == nil
	}
	return kvmAvailable()
}

func (a *Agent) NodeInfo() *tunnelv1.NodeInfo {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	host, _ := os.Hostname()
	n := &tunnelv1.NodeInfo{
		Hostname: host, AgentVersion: a.version, Os: runtime.GOOS, Arch: runtime.GOARCH,
		FormFactor: a.formFactor(), Kvm: a.kvmAvailable(), DurableStopAck: true,
		MigrationProtocolVersion: 1, LinuxMachineId: ReadLocalLinuxMachineID(),
	}
	n.DataProtection = a.supportsDataProtection()
	n.InPlaceIdentityRepair = n.DataProtection && a.supportsIdentityRepair()
	if c, err := a.prov.Info(ctx); err == nil {
		n.Kernel, n.SandboxRuntimes, n.CgroupVersion = c.Kernel, c.SandboxRuntimes, c.CgroupVersion
		n.Capacity = &tunnelv1.Resources{CpuMillis: c.CPUMillis, MemoryBytes: c.MemoryBytes, DiskBytes: diskBytes(c.DockerRootDir)}
	} else {
		a.logger.Warn("docker info", "error", err)
	}
	if cpu, mem, err := a.prov.ExternalUsage(ctx); err == nil {
		n.External = &tunnelv1.Resources{CpuMillis: cpu, MemoryBytes: mem}
	} else {
		a.logger.Warn("collect external usage", "error", err)
	}
	return n
}

func (a *Agent) Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
	return a.prov.Dial(ctx, instanceID, port)
}

func DetectFormFactor() string {
	out, err := exec.Command("systemd-detect-virt").Output() //nolint:gosec // 固定命令
	v := strings.TrimSpace(string(out))
	switch {
	case v == "none":
		return formFactorBareMetal
	case v == "openvz" || v == "lxc" || v == "lxc-libvirt" || v == "systemd-nspawn" || v == "docker" || v == "podman":
		return formFactorContainerVPS
	case v != "":
		return formFactorKVMVM
	case err != nil:
		return formFactorUnknown
	}
	return formFactorUnknown
}

func kvmAvailable() bool {
	_, err := os.Stat("/dev/kvm")
	return err == nil
}

func statusMsg(s docker.Status) *tunnelv1.InstanceStatus {
	return &tunnelv1.InstanceStatus{InstanceId: s.InstanceID, State: s.State, Detail: s.Detail}
}

func errorCode(err error) string {
	var authErr *migrationlease.AuthError
	if errors.As(err, &authErr) && authErr.Code != "" {
		return authErr.Code
	}
	switch {
	case errors.Is(err, provider.ErrDataProtectionUnsupported):
		return provider.CodeDataProtectionUnsupported
	case errors.Is(err, provider.ErrDataAuthorization):
		return provider.CodeDataAuthorization
	case errors.Is(err, provider.ErrStaleStop):
		return provider.CodeStaleStop
	case errors.Is(err, provider.ErrStopNotDispatched):
		return provider.CodeStopNotDispatched
	case errors.Is(err, ErrHostFirewallUnhealthy):
		return "HOST_FIREWALL_UNHEALTHY"
	case errors.Is(err, docker.ErrNotFound):
		return "INSTANCE_NOT_FOUND"
	case errors.Is(err, context.DeadlineExceeded):
		return "TIMEOUT"
	}
	return "PROVIDER_ERROR"
}

func typeName(msg *tunnelv1.ControlMessage) string { return fmt.Sprintf("%T", msg.GetPayload()) }

func attachMigrationMeta(res *tunnelv1.OperationResult, migID string, migRole tunnelv1.MigrationLeaseRole, migFenceSeq uint64) *tunnelv1.OperationResult {
	if res == nil {
		return nil
	}
	if res.GetMigrationId() == "" {
		res.MigrationId = migID
	}
	if res.GetMigrationLeaseRole() == tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_UNSPECIFIED {
		res.MigrationLeaseRole = migRole
	}
	if res.GetMigrationFenceSeq() == 0 {
		res.MigrationFenceSeq = migFenceSeq
	}
	return res
}

func diskBytes(path string) int64 {
	if path == "" {
		return 0
	}
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0
	}
	return int64(min(uint64(st.Blocks)*uint64(st.Bsize), 1<<62)) //nolint:gosec // 已限制范围
}
