package tunnel

import (
	"context"
	"fmt"
	"hash/crc32"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/peer"
)

const (
	instanceWatchBatchChunkSize        = 256
	instanceWatchDBConcurrency         = 8
	instanceWatchOwnerBatchConcurrency = 8
	instanceWatchOwnerConcurrency      = 32
	instanceWatchCheckTimeout          = 2 * time.Second
	sessionCheckFlightShards           = 16
)

type InstanceTunnelCheck struct {
	ID           string
	Serial       string
	BindingClaim string
}

type InstanceSessionValidator interface {
	ValidateInstanceTunnel(ctx context.Context, id, serial string) error
	ClaimInstanceTunnel(ctx context.Context, id, serial string, publish func() error) error
}

type InstanceBindingSessionValidator interface {
	ValidateInstanceTunnelWithBinding(ctx context.Context, id, serial, bindingClaim string) error
	ClaimInstanceTunnelWithBinding(ctx context.Context, id, serial, bindingClaim string, publish func() error) error
}

type BatchInstanceSessionValidator interface {
	ValidateInstanceTunnels(ctx context.Context, checks []InstanceTunnelCheck) (map[InstanceTunnelCheck]bool, error)
}

type InstanceReadyHandler interface {
	InstanceReady(ctx context.Context, instanceID string)
}

type watchedInstanceSession struct {
	session            *session
	ownerKey           string
	ctxDone            <-chan struct{}
	active             bool
	inFlight           int
	drained            chan struct{}
	ownerCancel        context.CancelFunc
	failed             atomic.Bool
	ownerCheckInFlight atomic.Bool
}

func (e *watchedInstanceSession) canceled() bool {
	select {
	case <-e.ctxDone:
		return true
	default:
		return false
	}
}

type watcherMutex struct {
	mu    sync.Mutex
	locks uint64
}

func (m *watcherMutex) Lock() {
	m.mu.Lock()
	m.locks++
}

func (m *watcherMutex) Unlock() {
	m.mu.Unlock()
}

func (m *watcherMutex) lockCount() uint64 {
	m.mu.Lock()
	n := m.locks
	m.mu.Unlock()
	return n
}

type instanceWatcher struct {
	mu          watcherMutex
	watched     map[*session]*watchedInstanceSession
	stopCancel  context.CancelFunc
	watcherDone chan struct{}

	checkShards [sessionCheckFlightShards]sessionCheckShard
}

type sessionCheckKey struct {
	sess        *session
	serial      string
	certBinding string
}

type sessionCheckFlight struct {
	done       chan struct{}
	waiters    int
	cancelCtx  context.CancelFunc
	err        error
	cancelOnce sync.Once
}

type sessionCheckSlot struct {
	active  *sessionCheckFlight
	pending *sessionCheckFlight
}

type sessionCheckShard struct {
	mu    sync.Mutex
	slots map[sessionCheckKey]*sessionCheckSlot
}

var errInstanceSessionStale = fmt.Errorf("%w: %w: instance session is no longer current", ErrExplicitRejection, ErrNodeOffline)

func (s *session) matchesPeer(ctx context.Context, serial string, instance bool) bool {
	p, ok := peer.FromContext(ctx)
	return s.instance == instance && s.certSerial == serial && (!instance || (ok && s.transport == p))
}

func (h *Hub) instanceLock(id string) *sync.Mutex {
	return &h.instanceLocks[crc32.ChecksumIEEE([]byte(id))%uint32(len(h.instanceLocks))]
}

func (h *Hub) tracksOwners() bool {
	return h.cfg.Owners != nil && h.cfg.Self != ""
}

func (h *Hub) activateInstance(ctx context.Context, s *session) error {
	guard := h.instanceLock(s.nodeID)
	guard.Lock()
	defer guard.Unlock()
	ctx, cancel := context.WithTimeout(ctx, ownerOpTimeout)
	defer cancel()
	publish := func() error {
		if !h.tracksOwners() {
			return nil
		}
		return h.cfg.Owners.Set(ctx, ownerKey(s.nodeID), h.cfg.Self, h.cfg.OwnerTTL)
	}
	if validator, ok := h.cfg.Instances.(InstanceBindingSessionValidator); ok {
		if err := validator.ClaimInstanceTunnelWithBinding(ctx, s.nodeID, s.certSerial, s.certBinding, publish); err != nil {
			return err
		}
	} else if validator, ok := h.cfg.Instances.(InstanceSessionValidator); ok {
		if err := validator.ClaimInstanceTunnel(ctx, s.nodeID, s.certSerial, publish); err != nil {
			return err
		}
	} else if err := publish(); err != nil {
		return err
	}
	h.install(s)
	return nil
}

func (h *Hub) releaseInstance(ctx context.Context, id string) {
	guard := h.instanceLock(id)
	guard.Lock()
	defer guard.Unlock()
	if h.Connected(id) {
		return
	}
	if h.cfg.Egress != nil {
		h.cfg.Egress.Forget(id)
	}
	if h.tracksOwners() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ownerOpTimeout)
		defer cancel()
		if _, err := h.cfg.Owners.CompareAndDelete(ctx, ownerKey(id), h.cfg.Self); err != nil {
			h.cfg.Logger.WarnContext(ctx, "release instance tunnel owner failed", "instance_id", id)
		}
	}
}

func (h *Hub) hasInstanceSessionCheckers() bool {
	if h.tracksOwners() {
		return true
	}
	if _, ok := h.cfg.Instances.(InstanceBindingSessionValidator); ok {
		return true
	}
	_, ok := h.cfg.Instances.(InstanceSessionValidator)
	return ok
}

func (h *Hub) runInstanceSessionCheck(ctx context.Context, s *session, serial string, keepAlive bool) error {
	var err error
	if validator, ok := h.cfg.Instances.(InstanceBindingSessionValidator); ok {
		err = validator.ValidateInstanceTunnelWithBinding(ctx, s.nodeID, serial, s.certBinding)
	} else if validator, ok := h.cfg.Instances.(InstanceSessionValidator); ok {
		err = validator.ValidateInstanceTunnel(ctx, s.nodeID, serial)
	}
	if err == nil {
		err = h.checkInstanceOwner(ctx, s, keepAlive)
	}
	return err
}

func (h *Hub) sessionCheckShardFor(nodeID string) *sessionCheckShard {
	return &h.watcher.checkShards[crc32.ChecksumIEEE([]byte(nodeID))&(sessionCheckFlightShards-1)]
}

func (h *Hub) pendingSessionCheckWaiters(s *session, serial string) int {
	shard := h.sessionCheckShardFor(s.nodeID)
	key := sessionCheckKey{sess: s, serial: serial, certBinding: s.certBinding}
	shard.mu.Lock()
	defer shard.mu.Unlock()
	if slot := shard.slots[key]; slot != nil && slot.pending != nil {
		return slot.pending.waiters
	}
	return 0
}

func (h *Hub) leaveSessionCheckFlight(shard *sessionCheckShard, slot *sessionCheckSlot, f *sessionCheckFlight) {
	shard.mu.Lock()
	if f.waiters > 0 {
		f.waiters--
	}
	var cancelToCall context.CancelFunc
	if f.waiters == 0 {
		if slot.pending == f {
			slot.pending = nil
		} else if slot.active == f && f.cancelCtx != nil {
			cancelToCall = f.cancelCtx
		}
	}
	shard.mu.Unlock()
	if cancelToCall != nil {
		cancelToCall()
	}
}

func (h *Hub) runSessionCheckLoop(shard *sessionCheckShard, key sessionCheckKey, slot *sessionCheckSlot, f *sessionCheckFlight) {
	for {
		flightCtx, flightCancel := context.WithTimeout(context.Background(), instanceWatchCheckTimeout)
		shard.mu.Lock()
		aborted := f.waiters == 0
		if !aborted {
			f.cancelCtx = flightCancel
		}
		shard.mu.Unlock()

		if aborted {
			flightCancel()
			f.err = context.Canceled
			close(f.done)
		} else {
			select {
			case <-key.sess.done:
				flightCancel()
				f.err = errInstanceSessionStale
			default:
				stopWatch := make(chan struct{})
				watchDone := make(chan struct{})
				go func() {
					defer close(watchDone)
					select {
					case <-key.sess.done:
						flightCancel()
					case <-stopWatch:
					}
				}()
				f.err = h.runInstanceSessionCheck(flightCtx, key.sess, key.serial, false)
				close(stopWatch)
				<-watchDone
				flightCancel()
			}
			close(f.done)
		}

		shard.mu.Lock()
		f.cancelCtx = nil
		next := slot.pending
		if next == nil || next.waiters == 0 {
			slot.pending = nil
			slot.active = nil
			delete(shard.slots, key)
			shard.mu.Unlock()
			return
		}
		slot.active = next
		slot.pending = nil
		shard.mu.Unlock()
		f = next
	}
}

func (h *Hub) coalescedSessionCheck(ctx context.Context, s *session, serial string) (error, *sync.Once, error) {
	shard := h.sessionCheckShardFor(s.nodeID)
	key := sessionCheckKey{sess: s, serial: serial, certBinding: s.certBinding}

	shard.mu.Lock()
	if shard.slots == nil {
		shard.slots = make(map[sessionCheckKey]*sessionCheckSlot)
	}
	slot := shard.slots[key]
	var (
		f           *sessionCheckFlight
		startFlight *sessionCheckFlight
	)
	if slot == nil {
		f = &sessionCheckFlight{done: make(chan struct{}), waiters: 1}
		slot = &sessionCheckSlot{active: f}
		shard.slots[key] = slot
		startFlight = f
	} else {
		if slot.pending == nil {
			slot.pending = &sessionCheckFlight{done: make(chan struct{})}
		}
		slot.pending.waiters++
		f = slot.pending
	}
	shard.mu.Unlock()

	if startFlight != nil {
		//nolint:gosec // G118: shared check loop outlives individual callers and bounds each flight by instanceWatchCheckTimeout and s.done.
		go h.runSessionCheckLoop(shard, key, slot, startFlight)
	}

	select {
	case <-f.done:
		return f.err, &f.cancelOnce, nil
	case <-s.done:
		h.leaveSessionCheckFlight(shard, slot, f)
		return nil, nil, errInstanceSessionStale
	case <-ctx.Done():
		h.leaveSessionCheckFlight(shard, slot, f)
		return nil, nil, ctx.Err()
	}
}

func (h *Hub) checkInstanceSession(ctx context.Context, s *session, keepAlive bool) error {
	if !s.instance {
		return nil
	}
	select {
	case <-s.done:
		return errInstanceSessionStale
	default:
	}
	replacement := s.replacement.Load()
	if replacement != nil && !keepAlive {
		return errInstanceSessionStale
	}
	if isCertExpired(s, time.Now()) {
		if ctx.Err() == nil {
			s.cancel()
		}
		return errInstanceSessionStale
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	serial := s.certSerial
	if replacement != nil {
		serial = *replacement
	}

	var (
		err        error
		cancelOnce *sync.Once
	)
	if h.hasInstanceSessionCheckers() {
		if keepAlive {
			checkCtx, cancel := context.WithTimeout(ctx, instanceWatchCheckTimeout)
			err = h.runInstanceSessionCheck(checkCtx, s, serial, true)
			cancel()
		} else {
			var waitErr error
			err, cancelOnce, waitErr = h.coalescedSessionCheck(ctx, s, serial)
			if waitErr != nil {
				return waitErr
			}
		}
	}

	if isCertExpired(s, time.Now()) {
		if ctx.Err() == nil {
			s.cancel()
		}
		return errInstanceSessionStale
	}
	if err != nil {
		if ctx.Err() == nil {
			if cancelOnce != nil {
				cancelOnce.Do(func() { s.cancelIfSerial(serial, nil) })
			} else {
				s.cancelIfSerial(serial, nil)
			}
		} else {
			return ctx.Err()
		}
		return errInstanceSessionStale
	}
	h.mu.RLock()
	current := h.sessions[s.nodeID] == s
	h.mu.RUnlock()
	if !current || (s.replacement.Load() != nil && !keepAlive) {
		return errInstanceSessionStale
	}
	select {
	case <-s.done:
		return errInstanceSessionStale
	default:
		return ctx.Err()
	}
}

func (h *Hub) checkInstanceOwner(ctx context.Context, s *session, keepAlive bool) error {
	if !h.tracksOwners() {
		return nil
	}
	var ok bool
	var err error
	if keepAlive {
		ok, err = h.cfg.Owners.CompareAndExpire(ctx, ownerKey(s.nodeID), h.cfg.Self, h.cfg.OwnerTTL)
	} else {
		var owner string
		owner, ok, err = h.Owner(ctx, s.nodeID)
		ok = ok && owner == h.cfg.Self
	}
	if err != nil || !ok {
		return errInstanceSessionStale
	}
	return nil
}

func (h *Hub) instanceWatchInterval() time.Duration {
	return max(time.Millisecond, min(2*time.Second, h.cfg.OwnerTTL/3))
}

func isCertExpired(s *session, now time.Time) bool {
	return !s.certExpiresAt.IsZero() && !now.Before(s.certExpiresAt)
}

func effectiveSessionSerial(s *session) string {
	if rep := s.replacement.Load(); rep != nil {
		return *rep
	}
	return s.certSerial
}

func (s *session) setReplacement(newSerial string) bool {
	s.serialMu.Lock()
	defer s.serialMu.Unlock()
	if s.canceledBySerial || s.replacement.Load() != nil {
		return false
	}
	s.replacement.Store(&newSerial)
	return true
}

func (s *session) cancelIfSerial(wantSerial string, onCancel func()) bool {
	s.serialMu.Lock()
	defer s.serialMu.Unlock()
	if effectiveSessionSerial(s) != wantSerial {
		return false
	}
	s.canceledBySerial = true
	if onCancel != nil {
		onCancel()
	}
	s.cancel()
	return true
}

func (h *Hub) watchInstance(ctx context.Context, s *session) <-chan struct{} {
	if validator, ok := h.cfg.Instances.(BatchInstanceSessionValidator); ok {
		return h.watchInstanceBatch(ctx, s, validator)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(h.instanceWatchInterval())
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				serialBefore := effectiveSessionSerial(s)
				if err := h.checkInstanceSession(ctx, s, true); err != nil {
					if isCertExpired(s, time.Now()) {
						s.cancel()
						return
					}
					if effectiveSessionSerial(s) != serialBefore {
						continue
					}
					s.cancelIfSerial(serialBefore, nil)
					return
				}
			}
		}
	}()
	return done
}

func (h *Hub) watchInstanceBatch(ctx context.Context, s *session, validator BatchInstanceSessionValidator) <-chan struct{} {
	done := make(chan struct{})
	if ctx.Err() != nil {
		close(done)
		return done
	}
	entry := h.registerWatchedInstance(ctx, s, validator)
	context.AfterFunc(ctx, func() {
		defer close(done)
		h.unregisterWatchedInstance(entry)
	})
	return done
}

func (h *Hub) registerWatchedInstance(ctx context.Context, s *session, validator BatchInstanceSessionValidator) *watchedInstanceSession {
	entry := &watchedInstanceSession{
		session:  s,
		ownerKey: ownerKey(s.nodeID),
		ctxDone:  ctx.Done(),
		active:   true,
	}
	h.watcher.mu.Lock()
	if h.watcher.watched == nil {
		h.watcher.watched = make(map[*session]*watchedInstanceSession)
	}
	h.watcher.watched[s] = entry
	if h.watcher.stopCancel == nil {
		wCtx, wCancel := context.WithCancel(context.Background())
		watcherDone := make(chan struct{})
		h.watcher.stopCancel = wCancel
		h.watcher.watcherDone = watcherDone
		go h.runInstanceWatcher(wCtx, validator, watcherDone)
	}
	h.watcher.mu.Unlock()
	return entry
}

func (h *Hub) unregisterWatchedInstance(entry *watchedInstanceSession) {
	var (
		drained     chan struct{}
		ownerCancel context.CancelFunc
		stopCancel  context.CancelFunc
		watcherDone chan struct{}
	)
	h.watcher.mu.Lock()
	if entry.active {
		entry.active = false
		delete(h.watcher.watched, entry.session)
	}
	ownerCancel = entry.ownerCancel
	if entry.inFlight > 0 {
		if entry.drained == nil {
			entry.drained = make(chan struct{})
		}
		drained = entry.drained
	}
	if len(h.watcher.watched) == 0 && h.watcher.stopCancel != nil {
		stopCancel = h.watcher.stopCancel
		watcherDone = h.watcher.watcherDone
		h.watcher.stopCancel = nil
		h.watcher.watcherDone = nil
	}
	h.watcher.mu.Unlock()

	if ownerCancel != nil {
		ownerCancel()
	}
	if stopCancel != nil {
		stopCancel()
	}
	if drained != nil {
		<-drained
	}
	if watcherDone != nil {
		<-watcherDone
	}
}

func (h *Hub) releaseWatchedEntry(entry *watchedInstanceSession) {
	h.watcher.mu.Lock()
	entry.inFlight--
	if entry.inFlight == 0 && entry.drained != nil {
		close(entry.drained)
		entry.drained = nil
	}
	h.watcher.mu.Unlock()
}

func (h *Hub) releaseWatchedEntriesBatch(entries []*watchedInstanceSession, clearOwnerInFlight bool) {
	if len(entries) == 0 {
		return
	}
	h.watcher.mu.Lock()
	for _, entry := range entries {
		if clearOwnerInFlight {
			entry.ownerCheckInFlight.Store(false)
		}
		entry.inFlight--
		if entry.inFlight == 0 && entry.drained != nil {
			close(entry.drained)
			entry.drained = nil
		}
	}
	h.watcher.mu.Unlock()
}

func (h *Hub) cancelWatchedSessionIfCurrent(entry *watchedInstanceSession, requireSerial string, checkSerial bool) {
	s := entry.session
	if entry.canceled() {
		return
	}
	h.mu.RLock()
	current := h.sessions[s.nodeID] == s
	h.mu.RUnlock()
	if !current {
		return
	}
	if checkSerial {
		s.cancelIfSerial(requireSerial, func() { entry.failed.Store(true) })
		return
	}
	entry.failed.Store(true)
	s.cancel()
}

func (h *Hub) runInstanceWatcher(wCtx context.Context, validator BatchInstanceSessionValidator, watcherDone chan struct{}) {
	ownerPool := newOwnerCheckPool(h)
	dbTrigger := make(chan struct{}, 1)
	var dbWG sync.WaitGroup
	dbWG.Go(func() {
		h.runInstanceDBValidator(wCtx, validator, dbTrigger)
	})
	defer func() {
		dbWG.Wait()
		ownerPool.drainAndWait()
		close(watcherDone)
	}()
	tick := time.NewTicker(h.instanceWatchInterval())
	defer tick.Stop()
	for {
		select {
		case <-wCtx.Done():
			return
		default:
		}
		select {
		case <-wCtx.Done():
			return
		case <-tick.C:
			if wCtx.Err() != nil {
				return
			}
			h.runInstanceFastTick(wCtx, ownerPool)
			select {
			case dbTrigger <- struct{}{}:
			default:
			}
		}
	}
}

type watchedDBSnapItem struct {
	entry *watchedInstanceSession
	check InstanceTunnelCheck
}

func (h *Hub) runInstanceFastTick(wCtx context.Context, ownerPool *ownerCheckPool) {
	now := time.Now()
	tracksOwners := h.tracksOwners()

	var (
		expired []*watchedInstanceSession
		toRedis []*watchedInstanceSession
	)

	h.watcher.mu.Lock()
	if tracksOwners && len(h.watcher.watched) > 0 {
		toRedis = make([]*watchedInstanceSession, 0, len(h.watcher.watched))
	}
	for s, entry := range h.watcher.watched {
		if !entry.active || entry.failed.Load() || entry.canceled() {
			continue
		}
		select {
		case <-s.done:
			continue
		default:
		}
		if isCertExpired(s, now) {
			entry.inFlight++
			expired = append(expired, entry)
			continue
		}
		if tracksOwners && entry.ownerCheckInFlight.CompareAndSwap(false, true) {
			entry.inFlight++
			toRedis = append(toRedis, entry)
		}
	}
	h.watcher.mu.Unlock()

	for _, entry := range expired {
		h.cancelWatchedSessionIfCurrent(entry, "", false)
	}
	h.releaseWatchedEntriesBatch(expired, false)

	if len(toRedis) > 0 {
		ownerPool.enqueue(wCtx, toRedis)
	}
}

func (h *Hub) runInstanceDBValidator(wCtx context.Context, validator BatchInstanceSessionValidator, trigger <-chan struct{}) {
	for {
		select {
		case <-wCtx.Done():
			return
		default:
		}
		select {
		case <-wCtx.Done():
			return
		case <-trigger:
			if wCtx.Err() != nil {
				return
			}
			h.runInstanceDBSweep(wCtx, validator)
		}
	}
}

func (h *Hub) runInstanceDBSweep(wCtx context.Context, validator BatchInstanceSessionValidator) {
	now := time.Now()

	var (
		expired []*watchedInstanceSession
		items   []watchedDBSnapItem
	)

	h.watcher.mu.Lock()
	for s, entry := range h.watcher.watched {
		if !entry.active || entry.failed.Load() || entry.canceled() {
			continue
		}
		select {
		case <-s.done:
			continue
		default:
		}
		if isCertExpired(s, now) {
			entry.inFlight++
			expired = append(expired, entry)
			continue
		}
		entry.inFlight++
		items = append(items, watchedDBSnapItem{
			entry: entry,
			check: InstanceTunnelCheck{
				ID:           s.nodeID,
				Serial:       effectiveSessionSerial(s),
				BindingClaim: s.certBinding,
			},
		})
	}
	h.watcher.mu.Unlock()

	for _, entry := range expired {
		h.cancelWatchedSessionIfCurrent(entry, "", false)
		h.releaseWatchedEntry(entry)
	}

	if len(items) == 0 {
		return
	}

	chunkCount := (len(items) + instanceWatchBatchChunkSize - 1) / instanceWatchBatchChunkSize
	if chunkCount == 1 {
		h.validateInstanceChunk(wCtx, validator, items)
		return
	}

	workers := min(chunkCount, instanceWatchDBConcurrency)
	var nextChunk atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for {
				idx := int(nextChunk.Add(1) - 1)
				if idx >= chunkCount {
					return
				}
				start := idx * instanceWatchBatchChunkSize
				end := min(start+instanceWatchBatchChunkSize, len(items))
				h.validateInstanceChunk(wCtx, validator, items[start:end])
			}
		})
	}
	wg.Wait()
}

func (h *Hub) validateInstanceChunk(wCtx context.Context, validator BatchInstanceSessionValidator, chunk []watchedDBSnapItem) {
	if wCtx.Err() != nil {
		for _, item := range chunk {
			h.releaseWatchedEntry(item.entry)
		}
		return
	}

	checks := make([]InstanceTunnelCheck, 0, len(chunk))
	seen := make(map[InstanceTunnelCheck]struct{}, len(chunk))
	for _, item := range chunk {
		if _, ok := seen[item.check]; !ok {
			seen[item.check] = struct{}{}
			checks = append(checks, item.check)
		}
	}

	chunkCtx, cancel := context.WithTimeout(wCtx, instanceWatchCheckTimeout)
	results, err := validator.ValidateInstanceTunnels(chunkCtx, checks)
	cancel()

	if wCtx.Err() != nil {
		for _, item := range chunk {
			h.releaseWatchedEntry(item.entry)
		}
		return
	}

	postNow := time.Now()
	for _, item := range chunk {
		if !item.entry.canceled() && !item.entry.failed.Load() {
			switch {
			case err != nil:
				h.cancelWatchedSessionIfCurrent(item.entry, "", false)
			case isCertExpired(item.entry.session, postNow):
				h.cancelWatchedSessionIfCurrent(item.entry, "", false)
			case !results[item.check]:
				h.cancelWatchedSessionIfCurrent(item.entry, item.check.Serial, true)
			}
		}
		h.releaseWatchedEntry(item.entry)
	}
}

type ownerCheckPool struct {
	hub         *Hub
	batchOwners BatchOwnerStore
	maxWorkers  int
	mu          sync.Mutex
	queue       []*watchedInstanceSession
	batchQueue  [][]*watchedInstanceSession
	workers     int
	busy        int
	wake        chan struct{}
	wg          sync.WaitGroup
	pending     sync.WaitGroup
}

func newOwnerCheckPool(hub *Hub) *ownerCheckPool {
	batchOwners, _ := hub.cfg.Owners.(BatchOwnerStore)
	maxWorkers := instanceWatchOwnerConcurrency
	if batchOwners != nil {
		maxWorkers = instanceWatchOwnerBatchConcurrency
	}
	return &ownerCheckPool{
		hub:         hub,
		batchOwners: batchOwners,
		maxWorkers:  maxWorkers,
		wake:        make(chan struct{}, maxWorkers),
	}
}

func (p *ownerCheckPool) signal(n int) {
	for range min(n, p.maxWorkers) {
		select {
		case p.wake <- struct{}{}:
		default:
			return
		}
	}
}

func (p *ownerCheckPool) enqueue(ctx context.Context, entries []*watchedInstanceSession) {
	if len(entries) == 0 {
		return
	}
	if ctx.Err() != nil {
		p.hub.releaseWatchedEntriesBatch(entries, true)
		return
	}
	if p.batchOwners != nil {
		chunkCount := (len(entries) + instanceWatchBatchChunkSize - 1) / instanceWatchBatchChunkSize
		p.mu.Lock()
		for start := 0; start < len(entries); start += instanceWatchBatchChunkSize {
			end := min(start+instanceWatchBatchChunkSize, len(entries))
			p.batchQueue = append(p.batchQueue, entries[start:end])
		}
		p.pending.Add(chunkCount)
		queued := len(p.batchQueue)
		want := min(p.maxWorkers, p.busy+queued)
		for p.workers < want {
			p.workers++
			p.wg.Add(1)
			go p.worker(ctx)
		}
		wakeCount := min(queued, p.workers)
		p.mu.Unlock()
		p.signal(wakeCount)
		return
	}
	p.mu.Lock()
	p.queue = append(p.queue, entries...)
	p.pending.Add(len(entries))
	queued := len(p.queue)
	want := min(p.maxWorkers, p.busy+queued)
	for p.workers < want {
		p.workers++
		p.wg.Add(1)
		go p.worker(ctx)
	}
	wakeCount := min(queued, p.workers)
	p.mu.Unlock()
	p.signal(wakeCount)
}

func (p *ownerCheckPool) pop() *watchedInstanceSession {
	p.mu.Lock()
	if len(p.queue) == 0 {
		p.mu.Unlock()
		return nil
	}
	entry := p.queue[0]
	p.queue[0] = nil
	p.queue = p.queue[1:]
	if len(p.queue) == 0 {
		p.queue = p.queue[:0]
	}
	p.busy++
	more := len(p.queue)
	p.mu.Unlock()
	if more > 0 {
		p.signal(1)
	}
	return entry
}

func (p *ownerCheckPool) popBatch() []*watchedInstanceSession {
	p.mu.Lock()
	if len(p.batchQueue) == 0 {
		p.mu.Unlock()
		return nil
	}
	chunk := p.batchQueue[0]
	p.batchQueue[0] = nil
	p.batchQueue = p.batchQueue[1:]
	if len(p.batchQueue) == 0 {
		p.batchQueue = p.batchQueue[:0]
	}
	p.busy++
	more := len(p.batchQueue)
	p.mu.Unlock()
	if more > 0 {
		p.signal(1)
	}
	return chunk
}

func (p *ownerCheckPool) worker(ctx context.Context) {
	defer p.wg.Done()
	for {
		if ctx.Err() != nil {
			return
		}
		if p.batchOwners != nil {
			chunk := p.popBatch()
			if chunk == nil {
				select {
				case <-ctx.Done():
					return
				case <-p.wake:
					continue
				}
			}
			p.runBatchCheck(ctx, chunk)
			continue
		}
		entry := p.pop()
		if entry == nil {
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
				continue
			}
		}
		p.runCheck(ctx, entry)
	}
}

func (p *ownerCheckPool) runBatchCheck(ctx context.Context, chunk []*watchedInstanceSession) {
	defer func() {
		p.mu.Lock()
		p.busy--
		p.mu.Unlock()
		p.hub.releaseWatchedEntriesBatch(chunk, true)
		p.pending.Done()
	}()
	if ctx.Err() != nil {
		return
	}
	active := chunk
	keys := make([]string, 0, len(chunk))
	for i, entry := range chunk {
		if entry.canceled() || entry.failed.Load() {
			if len(keys) == i {
				active = make([]*watchedInstanceSession, i, len(chunk)-1)
				copy(active, chunk[:i])
			}
			continue
		}
		if len(keys) != i {
			active = append(active, entry)
		}
		keys = append(keys, entry.ownerKey)
	}
	if len(keys) == 0 {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, instanceWatchCheckTimeout)
	results, err := p.batchOwners.CompareAndExpireBatch(checkCtx, keys, p.hub.cfg.Self, p.hub.cfg.OwnerTTL)
	cancel()
	if ctx.Err() != nil {
		return
	}
	postNow := time.Now()
	batchFailed := err != nil || len(results) != len(active)
	for i, entry := range active {
		if entry.canceled() || entry.failed.Load() {
			continue
		}
		if batchFailed || !results[i] || isCertExpired(entry.session, postNow) {
			p.hub.cancelWatchedSessionIfCurrent(entry, "", false)
		}
	}
}

func (p *ownerCheckPool) runCheck(ctx context.Context, entry *watchedInstanceSession) {
	defer func() {
		p.mu.Lock()
		p.busy--
		p.mu.Unlock()
		entry.ownerCheckInFlight.Store(false)
		p.hub.releaseWatchedEntry(entry)
		p.pending.Done()
	}()
	if ctx.Err() != nil || entry.canceled() || entry.failed.Load() {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, instanceWatchCheckTimeout)
	p.hub.watcher.mu.Lock()
	if !entry.active {
		p.hub.watcher.mu.Unlock()
		cancel()
		return
	}
	entry.ownerCancel = cancel
	p.hub.watcher.mu.Unlock()
	defer func() {
		p.hub.watcher.mu.Lock()
		entry.ownerCancel = nil
		p.hub.watcher.mu.Unlock()
		cancel()
	}()
	s := entry.session
	ok, err := p.hub.cfg.Owners.CompareAndExpire(checkCtx, entry.ownerKey, p.hub.cfg.Self, p.hub.cfg.OwnerTTL)
	if ctx.Err() != nil || entry.canceled() {
		return
	}
	if err != nil || !ok || isCertExpired(s, time.Now()) {
		p.hub.cancelWatchedSessionIfCurrent(entry, "", false)
	}
}

func (p *ownerCheckPool) waitIdle() {
	p.pending.Wait()
}

func (p *ownerCheckPool) drainAndWait() {
	p.wg.Wait()
	p.mu.Lock()
	remaining := p.queue
	p.queue = nil
	remainingBatches := p.batchQueue
	p.batchQueue = nil
	p.mu.Unlock()
	if len(remaining) > 0 {
		p.hub.releaseWatchedEntriesBatch(remaining, true)
		p.pending.Add(-len(remaining))
	}
	for _, chunk := range remainingBatches {
		p.hub.releaseWatchedEntriesBatch(chunk, true)
		p.pending.Done()
	}
}
