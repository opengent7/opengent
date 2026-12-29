package gateway

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

const streamMonitorMaxWorkers = 16

type streamRevokedError struct {
	err error
}

func (e *streamRevokedError) Error() string {
	if e == nil || e.err == nil {
		return "stream authorization revoked"
	}
	return e.err.Error()
}

func (e *streamRevokedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

type routeKeyData struct {
	instanceID       string
	tenantID         string
	nodeID           string
	userID           string
	sessionID        string
	grant            bool
	grantID          string
	sessionLabel     string
	allowedScopes    string
	accessKind       string
	version          domain.ClientVersionEvidence
	requestVersion   domain.ClientVersionEvidence
	apiTokenID       string
	apiTokenScopes   string
	tokenExpires     int64
	run              RunGeneration
	tunnelGeneration string
	refreshCookie    bool
	mcpPolicyChecked bool
	hasTunnelGen     bool
}

type streamGroupKey struct {
	route       routeKeyData
	version     domain.ClientVersionEvidence
	ambiguous   bool
	previewPort int
	mcp         bool
	hasBinding  bool
	binding     routeKeyData
}

func encodeStringSlice(items []string) string {
	if items == nil {
		return "N"
	}
	if len(items) == 0 {
		return "0"
	}
	var numBuf [20]byte
	total := len(strconv.AppendInt(numBuf[:0], int64(len(items)), 10))
	for _, s := range items {
		total += 2 + len(strconv.AppendInt(numBuf[:0], int64(len(s)), 10)) + len(s)
	}
	var b strings.Builder
	b.Grow(total)
	b.Write(strconv.AppendInt(numBuf[:0], int64(len(items)), 10))
	for _, s := range items {
		b.WriteByte(':')
		b.Write(strconv.AppendInt(numBuf[:0], int64(len(s)), 10))
		b.WriteByte(':')
		b.WriteString(s)
	}
	return b.String()
}

func makeRouteKeyData(r Route) routeKeyData {
	return routeKeyData{
		instanceID:       r.InstanceID,
		tenantID:         r.TenantID,
		nodeID:           r.NodeID,
		userID:           r.UserID,
		sessionID:        r.SessionID,
		grant:            r.Grant,
		grantID:          r.GrantID,
		sessionLabel:     r.SessionLabel,
		allowedScopes:    encodeStringSlice(r.AllowedScopes),
		accessKind:       r.AccessKind,
		version:          r.Version,
		requestVersion:   r.RequestVersion,
		apiTokenID:       r.APITokenID,
		apiTokenScopes:   encodeStringSlice(r.APITokenScopes),
		tokenExpires:     r.TokenExpires,
		run:              r.Run,
		tunnelGeneration: r.TunnelGeneration,
		refreshCookie:    r.RefreshCookie,
		mcpPolicyChecked: r.MCPPolicyChecked,
		hasTunnelGen:     r.hasTunnelGen,
	}
}

func makeStreamGroupKey(r Route, req AccessRequest) streamGroupKey {
	key := streamGroupKey{
		route:       makeRouteKeyData(r),
		version:     req.Version,
		ambiguous:   req.Ambiguous,
		previewPort: req.PreviewPort,
		mcp:         req.MCP,
	}
	if req.Binding != nil {
		key.hasBinding = true
		key.binding = makeRouteKeyData(*req.Binding)
	}
	return key
}

func cloneRoute(r Route) Route {
	r.AllowedScopes = slices.Clone(r.AllowedScopes)
	r.APITokenScopes = slices.Clone(r.APITokenScopes)
	return r
}

func cloneAccessRequest(req AccessRequest) AccessRequest {
	if req.Binding != nil {
		bound := cloneRoute(*req.Binding)
		req.Binding = &bound
	}
	return req
}

type monitoredStream struct {
	ctx     func() context.Context
	cancel  context.CancelCauseFunc
	group   *streamGroup
	removed bool
}

type streamGroup struct {
	key             streamGroupKey
	route           Route
	lifetimeCtx     func() context.Context
	lifetimeDone    <-chan struct{}
	lifetimeCancel  context.CancelFunc
	members         map[*monitoredStream]struct{}
	nextCheck       time.Time
	deadline        time.Time
	inFlight        bool
	inFlightStarted time.Time
	dead            bool
	heapIdx         int
}

func (g *streamGroup) wakeAt() time.Time {
	if g.inFlight {
		return g.deadline
	}
	return g.nextCheck
}

type streamGroupHeap []*streamGroup

func (h *streamGroupHeap) push(g *streamGroup) {
	if g.heapIdx >= 0 {
		h.fix(g.heapIdx)
		return
	}
	g.heapIdx = len(*h)
	*h = append(*h, g)
	h.siftUp(g.heapIdx)
}

func (h *streamGroupHeap) remove(g *streamGroup) {
	i := g.heapIdx
	if i < 0 {
		return
	}
	old := *h
	n := len(old) - 1
	last := old[n]
	old[n] = nil
	*h = old[:n]
	g.heapIdx = -1
	if i < n {
		(*h)[i] = last
		last.heapIdx = i
		if !h.siftDown(i) {
			h.siftUp(i)
		}
	}
}

func (h *streamGroupHeap) fix(i int) {
	if i < 0 || i >= len(*h) {
		return
	}
	if !h.siftDown(i) {
		h.siftUp(i)
	}
}

func (h streamGroupHeap) less(i, j int) bool {
	return h[i].wakeAt().Before(h[j].wakeAt())
}

func (h streamGroupHeap) swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].heapIdx = i
	h[j].heapIdx = j
}

func (h streamGroupHeap) siftUp(i int) {
	for i > 0 {
		parent := (i - 1) / 2
		if !h.less(i, parent) {
			break
		}
		h.swap(i, parent)
		i = parent
	}
}

func (h streamGroupHeap) siftDown(i int) bool {
	start := i
	n := len(h)
	for {
		left := 2*i + 1
		if left >= n {
			break
		}
		smallest := left
		if right := left + 1; right < n && h.less(right, left) {
			smallest = right
		}
		if !h.less(smallest, i) {
			break
		}
		h.swap(i, smallest)
		i = smallest
	}
	return i > start
}

type streamMonitor struct {
	interval   time.Duration
	authorizer Authorizer
	streams    StreamOpener
	logger     *slog.Logger
	logMsg     string
	onSuccess  func(Route)

	mu        sync.Mutex
	groups    map[streamGroupKey]*streamGroup
	heap      streamGroupHeap
	sem       chan struct{}
	scheduled bool
	fireAt    time.Time
	timer     *time.Timer
	timerGen  uint64
}

func (m *streamMonitor) minStep() time.Duration {
	step := min(m.interval/4, 250*time.Millisecond)
	if step < time.Millisecond {
		step = min(m.interval, time.Millisecond)
	}
	if step <= 0 {
		return time.Millisecond
	}
	return step
}

func (m *streamMonitor) register(ctx context.Context, cancel context.CancelCauseFunc, route Route) func() {
	if m == nil || m.authorizer == nil || m.interval <= 0 || ctx == nil || ctx.Err() != nil {
		return func() {}
	}
	rawAccessReq := RequestAccess(ctx)
	key := makeStreamGroupKey(route, rawAccessReq)
	now := time.Now()
	entry := &monitoredStream{
		ctx:    func() context.Context { return ctx },
		cancel: cancel,
	}

	var staleCancel context.CancelFunc
	m.mu.Lock()
	if m.groups == nil {
		m.groups = make(map[streamGroupKey]*streamGroup)
	}
	g := m.groups[key]
	if g != nil {
		if hasLive, cancelGroup := m.hasLiveMemberLocked(g); !hasLive {
			staleCancel = cancelGroup
			g = nil
		}
	}
	if g == nil {
		clonedRoute := cloneRoute(route)
		accessReq := cloneAccessRequest(rawAccessReq)
		baseCtx := context.WithValue(context.Background(), accessRequestKey{}, accessReq)
		lifetimeCtx, lifetimeCancel := context.WithCancel(baseCtx) //nolint:gosec // canceled when last group member leaves, group expires/fails, or Stop() runs
		g = &streamGroup{
			key:            key,
			route:          clonedRoute,
			lifetimeCtx:    func() context.Context { return lifetimeCtx },
			lifetimeDone:   lifetimeCtx.Done(),
			lifetimeCancel: lifetimeCancel,
			members:        make(map[*monitoredStream]struct{}, 1),
			nextCheck:      now.Add(m.interval),
			heapIdx:        -1,
		}
		m.groups[key] = g
		m.heap.push(g)
		m.ensureScheduledLocked(now, m.heap[0].wakeAt())
	} else {
		m.ensureScheduledLocked(now, m.heap[0].wakeAt())
	}
	entry.group = g
	g.members[entry] = struct{}{}
	m.mu.Unlock()

	if staleCancel != nil {
		staleCancel()
	}

	return func() {
		var cancelGroup context.CancelFunc
		m.mu.Lock()
		if !entry.removed {
			entry.removed = true
			if grp := entry.group; grp != nil && !grp.dead {
				delete(grp.members, entry)
				if len(grp.members) == 0 {
					_, cancelGroup = m.killGroupLocked(grp)
				}
			}
		}
		m.mu.Unlock()
		if cancelGroup != nil {
			cancelGroup()
		}
	}
}

func (m *streamMonitor) Stop() {
	if m == nil {
		return
	}
	var cancels []context.CancelFunc
	m.mu.Lock()
	for _, g := range m.groups {
		_, cancelGroup := m.killGroupLocked(g)
		if cancelGroup != nil {
			cancels = append(cancels, cancelGroup)
		}
	}
	m.stopTimerIfEmptyLocked()
	m.mu.Unlock()
	for _, cancelGroup := range cancels {
		cancelGroup()
	}
}

func (m *streamMonitor) hasLiveMemberLocked(g *streamGroup) (bool, context.CancelFunc) {
	if g.dead {
		return false, nil
	}
	for member := range g.members {
		if member.ctx().Err() == nil {
			return true, nil
		}
		member.removed = true
		delete(g.members, member)
	}
	_, cancelGroup := m.killGroupLocked(g)
	return false, cancelGroup
}

func (m *streamMonitor) pruneCanceledMembersLocked(g *streamGroup) (bool, context.CancelFunc) {
	if g.dead {
		return true, nil
	}
	for member := range g.members {
		if member.ctx().Err() != nil {
			member.removed = true
			delete(g.members, member)
		}
	}
	if len(g.members) == 0 {
		_, cancelGroup := m.killGroupLocked(g)
		return true, cancelGroup
	}
	return false, nil
}

func (m *streamMonitor) killGroupLocked(g *streamGroup) ([]*monitoredStream, context.CancelFunc) {
	if g.dead {
		return nil, nil
	}
	g.dead = true
	if m.groups[g.key] == g {
		delete(m.groups, g.key)
	}
	m.heap.remove(g)
	var members []*monitoredStream
	if len(g.members) > 0 {
		members = make([]*monitoredStream, 0, len(g.members))
		for member := range g.members {
			member.removed = true
			members = append(members, member)
		}
		clear(g.members)
	}
	m.stopTimerIfEmptyLocked()
	return members, g.lifetimeCancel
}

func (m *streamMonitor) stopTimerIfEmptyLocked() {
	if len(m.groups) != 0 {
		return
	}
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	m.scheduled = false
	m.fireAt = time.Time{}
	m.timerGen++
	if cap(m.heap) > 1024 {
		m.heap = nil
	} else {
		clear(m.heap)
		m.heap = m.heap[:0]
	}
}

type dueGroup struct {
	group    *streamGroup
	deadline time.Time
}

func (m *streamMonitor) ensureScheduledLocked(now, target time.Time) {
	delay := target.Sub(now)
	if delay <= 0 {
		delay = m.minStep()
	}
	fireAt := now.Add(delay)
	if !m.scheduled {
		m.scheduled = true
		m.fireAt = fireAt
		if m.timer != nil {
			m.timer.Reset(delay)
			return
		}
		m.timerGen++
		gen := m.timerGen
		m.timer = time.AfterFunc(delay, func() { m.onTickInternal(gen, true) })
		return
	}
	if fireAt.Before(m.fireAt) {
		m.fireAt = fireAt
		if m.timer != nil && m.timer.Stop() {
			m.timer.Reset(delay)
			return
		}
		m.timerGen++
		gen := m.timerGen
		m.timer = time.AfterFunc(delay, func() { m.onTickInternal(gen, true) })
	}
}

func (m *streamMonitor) onTick(gen uint64) {
	m.onTickInternal(gen, false)
}

func (m *streamMonitor) onTickInternal(gen uint64, fromTimer bool) {
	now := time.Now()
	m.mu.Lock()
	if !m.scheduled || m.timerGen != gen {
		m.mu.Unlock()
		return
	}
	m.scheduled = false
	m.fireAt = time.Time{}
	if !fromTimer && m.timer != nil {
		if !m.timer.Stop() {
			m.timer = nil
			m.timerGen++
		}
	}

	type expiredGroup struct {
		route   Route
		members []*monitoredStream
	}
	var (
		due     []dueGroup
		expired []expiredGroup
		cancels []context.CancelFunc
	)
	for len(m.heap) > 0 {
		g := m.heap[0]
		if now.Before(g.wakeAt()) {
			break
		}
		if becameEmpty, cancelGroup := m.pruneCanceledMembersLocked(g); becameEmpty {
			if cancelGroup != nil {
				cancels = append(cancels, cancelGroup)
			}
			continue
		}
		if g.inFlight {
			members, cancelGroup := m.killGroupLocked(g)
			if cancelGroup != nil {
				cancels = append(cancels, cancelGroup)
			}
			if len(members) > 0 {
				expired = append(expired, expiredGroup{route: g.route, members: members})
			}
			continue
		}
		deadline := g.nextCheck.Add(routeRecheckTimeout)
		if !now.Before(deadline) {
			members, cancelGroup := m.killGroupLocked(g)
			if cancelGroup != nil {
				cancels = append(cancels, cancelGroup)
			}
			if len(members) > 0 {
				expired = append(expired, expiredGroup{route: g.route, members: members})
			}
			continue
		}
		g.inFlight = true
		g.inFlightStarted = now
		g.deadline = deadline
		m.heap.fix(g.heapIdx)
		due = append(due, dueGroup{
			group:    g,
			deadline: deadline,
		})
	}
	if len(m.heap) > 0 {
		target := m.heap[0].wakeAt()
		if minStep := m.minStep(); target.Sub(now) < minStep {
			target = now.Add(minStep)
		}
		m.ensureScheduledLocked(now, target)
	} else {
		m.stopTimerIfEmptyLocked()
	}
	var sem chan struct{}
	if len(due) > 0 {
		if m.sem == nil {
			m.sem = make(chan struct{}, streamMonitorMaxWorkers)
		}
		sem = m.sem
	}
	m.mu.Unlock()

	for _, cancelGroup := range cancels {
		cancelGroup()
	}
	for _, exp := range expired {
		m.revokeMembers(exp.route, exp.members, context.DeadlineExceeded)
	}

	if len(due) == 0 {
		return
	}
	if len(due) == 1 {
		m.runDueGroup(sem, due[0])
		return
	}
	workers := min(len(due), streamMonitorMaxWorkers)
	var next atomic.Int64
	runWorker := func() {
		for {
			i := int(next.Add(1) - 1)
			if i >= len(due) {
				return
			}
			m.runDueGroup(sem, due[i])
		}
	}
	for range workers - 1 {
		go runWorker()
	}
	runWorker()
}

func (m *streamMonitor) isGroupDead(g *streamGroup) bool {
	m.mu.Lock()
	dead := g.dead
	m.mu.Unlock()
	return dead
}

func (m *streamMonitor) runDueGroup(sem chan struct{}, item dueGroup) {
	if m.isGroupDead(item.group) {
		return
	}
	select {
	case sem <- struct{}{}:
	case <-item.group.lifetimeDone:
		return
	}
	defer func() { <-sem }()
	m.recheckGroup(item.group, item.deadline)
}

func (m *streamMonitor) revokeMembers(route Route, members []*monitoredStream, err error) {
	var logged bool
	for _, member := range members {
		ctx := member.ctx()
		if ctx.Err() != nil {
			continue
		}
		if m.logger != nil && !logged {
			m.logger.WarnContext(ctx, m.logMsg, "instance_id", route.InstanceID, "user_id", route.UserID, "code", errs.From(err).Code)
			logged = true
		}
		member.cancel(&streamRevokedError{err: err})
	}
}

func (m *streamMonitor) recheckGroup(g *streamGroup, deadline time.Time) {
	m.mu.Lock()
	if g.dead {
		m.mu.Unlock()
		return
	}
	if becameEmpty, cancelGroup := m.pruneCanceledMembersLocked(g); becameEmpty {
		m.mu.Unlock()
		if cancelGroup != nil {
			cancelGroup()
		}
		return
	}
	lifetimeCtx := g.lifetimeCtx()
	route := g.route
	m.mu.Unlock()

	var err error
	if !time.Now().Before(deadline) {
		err = context.DeadlineExceeded
	} else {
		err = recheckRouteWithDeadline(lifetimeCtx, m.authorizer, m.streams, route, deadline)
	}
	if err != nil {
		m.mu.Lock()
		if g.dead {
			m.mu.Unlock()
			return
		}
		members, cancelGroup := m.killGroupLocked(g)
		m.mu.Unlock()
		if cancelGroup != nil {
			cancelGroup()
		}
		m.revokeMembers(route, members, err)
		return
	}
	now := time.Now()
	var cancelGroup context.CancelFunc
	m.mu.Lock()
	stillActive := !g.dead
	if stillActive {
		var becameEmpty bool
		becameEmpty, cancelGroup = m.pruneCanceledMembersLocked(g)
		if becameEmpty {
			stillActive = false
		}
	}
	if stillActive {
		g.inFlight = false
		g.deadline = time.Time{}
		nextCheck := g.inFlightStarted.Add(m.interval)
		if byNow := now.Add(m.interval); byNow.Before(nextCheck) {
			nextCheck = byNow
		}
		g.nextCheck = nextCheck
		g.inFlightStarted = time.Time{}
		m.heap.fix(g.heapIdx)
		m.ensureScheduledLocked(now, m.heap[0].wakeAt())
	}
	m.mu.Unlock()
	if cancelGroup != nil {
		cancelGroup()
	}
	if stillActive && m.onSuccess != nil {
		m.onSuccess(cloneRoute(route))
	}
}
