// 来源：yetone/magpie internal/gateway/concurrency.go（lanes / take / free / laneMate / grant / drop）与
// internal/provider/concurrency.go（MaxLimit 等上限）@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package route

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

const (
	MaxLimit    = 1000
	MaxRPMLimit = 10000
)

var (
	ErrQueueFull = errors.New("model gateway: account queue full")
	ErrQueueWait = errors.New("model gateway: account queue wait exceeded")
)

type lanes struct {
	mu  sync.Mutex
	m   map[string]*lane
	gen atomic.Uint64
}

type lane struct {
	limit int
	busy  int
	queue []chan struct{}
}

func (l *lanes) take(ctx context.Context, who string, limit, queue int, wait time.Duration) (release func(), err error) {
	rel, _, _, err := l.takeWithDelta(ctx, who, limit, queue, wait)
	return rel, err
}

func (l *lanes) takeWithDelta(ctx context.Context, who string, limit, queue int, wait time.Duration) (release func(), tookImmediate bool, selfDelta uint64, err error) {
	if err := ctx.Err(); err != nil {
		return nil, false, 0, err
	}
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]*lane{}
	}
	ln := l.m[who]
	if limit <= 0 {
		if ln == nil {
			ln = &lane{}
			l.m[who] = ln
		}
		ln.limit = 0
		l.grantLocked(ln)
		ln.busy++
		l.gen.Add(1)
		l.mu.Unlock()
		return l.releaser(who, ln), true, 1, nil
	}
	if ln == nil {
		ln = &lane{}
		l.m[who] = ln
	}
	ln.limit = limit
	l.grantLocked(ln)
	if ln.busy < limit && len(ln.queue) == 0 {
		ln.busy++
		l.gen.Add(1)
		l.mu.Unlock()
		return l.releaser(who, ln), true, 1, nil
	}
	if queue > 0 && len(ln.queue) >= queue {
		l.mu.Unlock()
		return nil, false, 0, ErrQueueFull
	}
	ch := make(chan struct{})
	ln.queue = append(ln.queue, ch)
	l.gen.Add(1)
	l.mu.Unlock()
	var timeout <-chan time.Time
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		timeout = t.C
	}
	select {
	case <-ch:
		rel := l.releaser(who, ln)
		if err := ctx.Err(); err != nil {
			rel()
			return nil, false, 0, err
		}
		return rel, false, 0, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-timeout:
		err = ErrQueueWait
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, c := range ln.queue {
		if c == ch {
			ln.queue = append(ln.queue[:i], ln.queue[i+1:]...)
			l.gen.Add(1)
			l.drop(who, ln)
			return nil, false, 2, err
		}
	}
	ln.busy--
	l.gen.Add(1)
	l.grantLocked(ln)
	l.drop(who, ln)
	return nil, false, 0, err
}

func (l *lanes) free(who string, limit int) bool {
	if limit <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	ln := l.m[who]
	return ln == nil || ln.busy < limit && len(ln.queue) == 0
}

func (l *lanes) freeCandidate(c Candidate) bool {
	limit := c.Limits.MaxConcurrency
	if limit <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.m) == 0 {
		return true
	}
	var keyBuf [128]byte
	ln := l.m[string(appendWho(keyBuf[:0], c))]
	return ln == nil || (ln.busy < limit && len(ln.queue) == 0)
}

func (l *lanes) markBusy(cs []Candidate, start int, state []uint8) uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	gen := l.gen.Load()
	if len(l.m) == 0 {
		return gen
	}
	var keyBuf [128]byte
	for i := start; i < len(cs); i++ {
		limit := cs[i].Limits.MaxConcurrency
		if limit <= 0 {
			continue
		}
		if ln := l.m[string(appendWho(keyBuf[:0], cs[i]))]; ln != nil && (ln.busy >= limit || len(ln.queue) != 0) {
			state[i] &^= candReady
		}
	}
	return gen
}

func (l *lanes) busy(who string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ln := l.m[who]; ln != nil {
		return ln.busy
	}
	return 0
}

func (l *lanes) releaser(who string, ln *lane) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			ln.busy--
			l.gen.Add(1)
			l.grantLocked(ln)
			l.drop(who, ln)
			l.mu.Unlock()
		})
	}
}

func (l *lanes) grantLocked(ln *lane) {
	for len(ln.queue) > 0 && (ln.limit <= 0 || ln.busy < ln.limit) {
		ln.busy++
		l.gen.Add(1)
		close(ln.queue[0])
		ln.queue = ln.queue[1:]
	}
}

func (l *lanes) drop(who string, ln *lane) {
	if ln.busy <= 0 && len(ln.queue) == 0 && l.m[who] == ln {
		delete(l.m, who)
	}
}

func (s *State) ready(c Candidate) bool {
	return s.lanes.free(c.Who(), c.Limits.MaxConcurrency) && s.rpms.free(c.Who(), c.Limits.MaxRPM, s.now())
}

func (s *State) readyCandidate(c Candidate, now time.Time) bool {
	if c.Limits.MaxConcurrency > 0 && !s.lanes.freeCandidate(c) {
		return false
	}
	if c.Limits.MaxRPM > 0 && !s.rpms.freeCandidate(c, now) {
		return false
	}
	return true
}

func fitsCandidate(c Candidate, reqTokens int64) bool {
	return reqTokens <= 0 || c.ContextTokens <= 0 || c.ContextTokens >= reqTokens
}

const (
	candReady      uint8 = 1 << 0
	candRPMExpired uint8 = 1 << 1
)

type passReadiness struct {
	state             []uint8
	stackBuf          [64]uint8
	valid             bool
	hasLimits         bool
	limitsChecked     bool
	hasConcLimit      bool
	hasRPMLimit       bool
	lanesGen          uint64
	rpmsGen           uint64
	snapNow           time.Time
	earliestRPMExpiry time.Time
	expiredCount      int
	nextReadyFit      int
	nextReadyAny      int
	hasNoMateFit      bool
	noMateFitCand     Candidate
	hasNoMateAny      bool
	noMateAnyCand     Candidate
}

func (p *passReadiness) invalidate() {
	p.valid = false
}

func (p *passReadiness) absorbSelfLanesDelta(s *State, delta uint64) {
	if p.valid && delta > 0 && s.lanes.gen.Load() == p.lanesGen+delta {
		p.lanesGen += delta
	}
}

func (p *passReadiness) isValid(s *State, now time.Time) bool {
	if !p.valid {
		return false
	}
	if p.hasConcLimit && s.lanes.gen.Load() != p.lanesGen {
		p.valid = false
		return false
	}
	if p.hasRPMLimit {
		if s.rpms.gen.Load() != p.rpmsGen {
			p.valid = false
			return false
		}
		if now.Before(p.snapNow) || (!p.earliestRPMExpiry.IsZero() && !now.Before(p.earliestRPMExpiry)) {
			p.valid = false
			return false
		}
	}
	return true
}

func (p *passReadiness) snapshot(s *State, cands []Candidate, start int, now time.Time) bool {
	if len(p.state) < len(cands) {
		if len(cands) <= len(p.stackBuf) {
			p.state = p.stackBuf[:len(cands)]
		} else {
			p.state = make([]uint8, len(cands))
		}
	}
	anyConc, anyRPM := false, false
	for k := start; k < len(cands); k++ {
		p.state[k] = candReady
		if cands[k].Limits.MaxConcurrency > 0 {
			anyConc = true
		}
		if cands[k].Limits.MaxRPM > 0 {
			anyRPM = true
		}
	}
	if anyConc {
		p.lanesGen = s.lanes.markBusy(cands, start, p.state)
	} else {
		p.lanesGen = s.lanes.gen.Load()
	}
	if s.onAfterLaneSnapshot != nil {
		s.onAfterLaneSnapshot()
	}
	if anyRPM {
		p.rpmsGen, p.earliestRPMExpiry, p.expiredCount = s.rpms.markBusy(cands, start, p.state, now)
	} else {
		p.rpmsGen = s.rpms.gen.Load()
		p.earliestRPMExpiry = time.Time{}
		p.expiredCount = 0
	}
	p.hasConcLimit = anyConc
	p.hasRPMLimit = anyRPM
	p.snapNow = now
	p.nextReadyFit = start + 1
	p.nextReadyAny = start + 1
	p.hasNoMateFit = false
	p.hasNoMateAny = false
	p.valid = true
	if anyConc && s.lanes.gen.Load() != p.lanesGen {
		p.valid = false
		return false
	}
	if anyRPM {
		checkNow := s.now()
		if s.rpms.gen.Load() != p.rpmsGen || checkNow.Before(p.snapNow) || (!p.earliestRPMExpiry.IsZero() && !checkNow.Before(p.earliestRPMExpiry)) {
			p.valid = false
			return false
		}
	}
	return true
}

func (p *passReadiness) pruneVisitedExpired(s *State, cands []Candidate, i, stop int) {
	if p.expiredCount <= 0 {
		return
	}
	hasTarget := p.state[i]&candRPMExpired != 0
	if !hasTarget {
		for k := i + 1; k <= stop; k++ {
			if p.state[k]&candRPMExpired != 0 && !sameWho(cands[k], cands[i]) {
				hasTarget = true
				break
			}
		}
	}
	if !hasTarget {
		return
	}
	cleared, pruned := s.rpms.pruneVisitedExpired(cands, i, stop, p.state, p.snapNow)
	p.expiredCount -= cleared
	if pruned && p.valid && s.rpms.gen.Load() == p.rpmsGen+1 {
		p.rpmsGen++
	}
}

func (s *State) laneMateDirect(cs []Candidate, i int, reqTokens int64) int {
	if s.ready(cs[i]) {
		return -1
	}
	curFits := fitsCandidate(cs[i], reqTokens)
	for j := i + 1; j < len(cs); j++ {
		if !sameWho(cs[j], cs[i]) && s.ready(cs[j]) {
			if curFits && !fitsCandidate(cs[j], reqTokens) {
				continue
			}
			return j
		}
	}
	return -1
}

func (p *passReadiness) laneMate(s *State, cands []Candidate, i int, gave map[string]bool, reqTokens int64) int {
	if i >= len(cands)-1 {
		return -1
	}
	if len(gave) > 0 {
		var keyBuf [128]byte
		if gave[string(appendWho(keyBuf[:0], cands[i]))] {
			return -1
		}
	}
	if !p.limitsChecked {
		p.limitsChecked = true
		for k := i; k < len(cands); k++ {
			if cands[k].Limits.MaxConcurrency > 0 || cands[k].Limits.MaxRPM > 0 {
				p.hasLimits = true
				break
			}
		}
	}
	if !p.hasLimits {
		return -1
	}

	var now time.Time
	needSnap := !p.valid
	if !needSnap {
		if p.hasRPMLimit {
			now = s.now()
		}
		needSnap = !p.isValid(s, now)
	}
	if needSnap {
		snapped := false
		for range 2 {
			if cands[i].Limits.MaxConcurrency <= 0 && cands[i].Limits.MaxRPM <= 0 {
				return -1
			}
			if now.IsZero() && cands[i].Limits.MaxRPM > 0 {
				now = s.now()
			}
			if s.readyCandidate(cands[i], now) {
				return -1
			}
			if now.IsZero() {
				now = s.now()
			}
			if p.snapshot(s, cands, i, now) {
				snapped = true
				break
			}
			now = time.Time{}
		}
		if !snapped {
			return s.laneMateDirect(cands, i, reqTokens)
		}
	}
	if p.state[i]&candReady != 0 {
		p.pruneVisitedExpired(s, cands, i, i)
		return -1
	}

	if fitsCandidate(cands[i], reqTokens) {
		if p.hasNoMateFit && sameWho(cands[i], p.noMateFitCand) {
			p.pruneVisitedExpired(s, cands, i, i)
			return -1
		}
		if p.nextReadyFit <= i {
			p.nextReadyFit = i + 1
		}
		for p.nextReadyFit < len(cands) && (p.state[p.nextReadyFit]&candReady == 0 || !fitsCandidate(cands[p.nextReadyFit], reqTokens)) {
			p.nextReadyFit++
		}
		for j := p.nextReadyFit; j < len(cands); j++ {
			if p.state[j]&candReady != 0 && fitsCandidate(cands[j], reqTokens) && !sameWho(cands[j], cands[i]) {
				p.pruneVisitedExpired(s, cands, i, j)
				return j
			}
		}
		p.pruneVisitedExpired(s, cands, i, len(cands)-1)
		p.hasNoMateFit = true
		p.noMateFitCand = cands[i]
		return -1
	}

	if p.hasNoMateAny && sameWho(cands[i], p.noMateAnyCand) {
		p.pruneVisitedExpired(s, cands, i, i)
		return -1
	}
	if p.nextReadyAny <= i {
		p.nextReadyAny = i + 1
	}
	for p.nextReadyAny < len(cands) && p.state[p.nextReadyAny]&candReady == 0 {
		p.nextReadyAny++
	}
	for j := p.nextReadyAny; j < len(cands); j++ {
		if p.state[j]&candReady != 0 && !sameWho(cands[j], cands[i]) {
			p.pruneVisitedExpired(s, cands, i, j)
			return j
		}
	}
	p.pruneVisitedExpired(s, cands, i, len(cands)-1)
	p.hasNoMateAny = true
	p.noMateAnyCand = cands[i]
	return -1
}

func (p *passReadiness) onPromote(i, j int) {
	if !p.valid {
		return
	}
	mateState := p.state[j]
	copy(p.state[i+1:j+1], p.state[i:j])
	p.state[i] = mateState
	if p.nextReadyFit > i && p.nextReadyFit <= j {
		p.nextReadyFit++
	}
	if p.nextReadyAny > i && p.nextReadyAny <= j {
		p.nextReadyAny++
	}
}

func (s *State) acquire(ctx context.Context, c Candidate) (func(), error) {
	rel, _, err := s.acquireWithDelta(ctx, c)
	return rel, err
}

func (s *State) acquireWithDelta(ctx context.Context, c Candidate) (func(), uint64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	who := c.Who()
	release, tookImmediate, laneDelta, err := s.lanes.takeWithDelta(ctx, who, min(c.Limits.MaxConcurrency, MaxLimit), s.opt.QueueLimit, s.opt.QueueWait)
	if err != nil {
		return nil, laneDelta, err
	}
	if err := s.rpms.wait(ctx, who, min(c.Limits.MaxRPM, MaxRPMLimit), s.opt.RPMWait, s.opt.Clock); err != nil {
		release()
		if tookImmediate {
			return nil, 2, err
		}
		return nil, 0, err
	}
	if c.Limits.MaxRPM <= 0 {
		if err := ctx.Err(); err != nil {
			release()
			return nil, 0, err
		}
	}
	return release, 0, nil
}
