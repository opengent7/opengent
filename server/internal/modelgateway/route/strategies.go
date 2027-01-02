// 来源：yetone/magpie internal/routes/{strategies,fastest,round}.go 与 internal/gateway/routing.go
// （MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）。

package route

import (
	"cmp"
	"math"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
)

const (
	usageHalfLife   = time.Hour
	speedHalfLife   = time.Hour
	speedRefTokens  = 200.0
	speedProbeEvery = 5
	speedAlikeBand  = 1.1
)

type turnCursors struct {
	mu sync.Mutex
	m  map[string]int
}

func evictOne[K comparable, V any](m map[K]V) {
	for k := range m {
		delete(m, k)
		return
	}
}

func (tc *turnCursors) next(group string) int {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if tc.m == nil {
		tc.m = map[string]int{}
	}
	if _, ok := tc.m[group]; !ok && len(tc.m) >= maxPoolEntries {
		evictOne(tc.m)
	}
	n := tc.m[group]
	tc.m[group] = n + 1
	return n
}

type tokenUse struct {
	n  float64
	at time.Time
}

func (u tokenUse) decayed(now time.Time) float64 {
	if u.n <= 0 || u.at.IsZero() {
		return 0
	}
	age := now.Sub(u.at).Seconds()
	if age <= 0 {
		return u.n
	}
	return u.n * math.Exp2(-age/usageHalfLife.Seconds())
}

type usageEntry struct {
	key  string
	use  tokenUse
	prev *usageEntry
	next *usageEntry
}

type usageTrack struct {
	mu   sync.RWMutex
	m    map[string]*usageEntry
	head *usageEntry
	tail *usageEntry
}

func (u *usageTrack) linkTailLocked(e *usageEntry) {
	e.prev = u.tail
	e.next = nil
	if u.tail != nil {
		u.tail.next = e
	} else {
		u.head = e
	}
	u.tail = e
}

func (u *usageTrack) unlinkLocked(e *usageEntry) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		u.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		u.tail = e.prev
	}
	e.prev = nil
	e.next = nil
}

func (u *usageTrack) moveToTailLocked(e *usageEntry) {
	if e == u.tail {
		return
	}
	u.unlinkLocked(e)
	u.linkTailLocked(e)
}

func (s *State) RecordUsage(c Candidate, tokens int64) {
	if tokens <= 0 {
		tokens = 1
	}
	var keyBuf [128]byte
	whoBytes := appendWho(keyBuf[:0], c)
	s.usage.mu.Lock()
	defer s.usage.mu.Unlock()
	now := s.now()
	if s.usage.m == nil {
		s.usage.m = map[string]*usageEntry{}
	}
	if e, ok := s.usage.m[string(whoBytes)]; ok {
		cur := e.use.decayed(now)
		e.use = tokenUse{n: cur + float64(tokens), at: now}
		s.usage.moveToTailLocked(e)
		return
	}
	var reused *usageEntry
	if len(s.usage.m) >= maxStatEntries {
		for s.usage.head != nil && now.Sub(s.usage.head.use.at) > 4*usageHalfLife {
			oldest := s.usage.head
			s.usage.unlinkLocked(oldest)
			delete(s.usage.m, oldest.key)
			reused = oldest
		}
		for len(s.usage.m) >= maxStatEntries && s.usage.head != nil {
			oldest := s.usage.head
			s.usage.unlinkLocked(oldest)
			delete(s.usage.m, oldest.key)
			reused = oldest
		}
	}
	e := reused
	if e == nil {
		e = &usageEntry{}
	}
	e.key = string(whoBytes)
	e.use = tokenUse{n: float64(tokens), at: now}
	s.usage.m[e.key] = e
	s.usage.linkTailLocked(e)
}

type speedSample struct {
	ttftMS float64
	tps    float64
	at     time.Time
}

type speedEntry struct {
	key    string
	sample speedSample
	prev   *speedEntry
	next   *speedEntry
}

type speedProbe struct {
	n     int
	turns int
}

type speedTrack struct {
	mu     sync.RWMutex
	m      map[string]*speedEntry
	head   *speedEntry
	tail   *speedEntry
	probes map[string]speedProbe
}

func (st *speedTrack) linkTailLocked(e *speedEntry) {
	e.prev = st.tail
	e.next = nil
	if st.tail != nil {
		st.tail.next = e
	} else {
		st.head = e
	}
	st.tail = e
}

func (st *speedTrack) unlinkLocked(e *speedEntry) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		st.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		st.tail = e.prev
	}
	e.prev = nil
	e.next = nil
}

func (st *speedTrack) moveToTailLocked(e *speedEntry) {
	if e == st.tail {
		return
	}
	st.unlinkLocked(e)
	st.linkTailLocked(e)
}

func appendCandidateModelKey(dst []byte, c Candidate) []byte {
	dst = append(dst, c.ProviderID...)
	dst = append(dst, '/')
	dst = append(dst, c.AccountID...)
	dst = append(dst, '\x00', 'm', '\x00')
	return append(dst, c.BackendModel...)
}

func (s *State) RecordSpeed(c Candidate, ttft time.Duration, outputTokens int64, streamDur time.Duration) {
	if ttft <= 0 {
		return
	}
	ttftMS := float64(ttft.Milliseconds())
	if ttftMS < 1 {
		ttftMS = 1
	}
	var tps float64
	if outputTokens > 0 && streamDur > 0 {
		if secs := streamDur.Seconds(); secs > 0.05 {
			tps = float64(outputTokens) / secs
		}
	}
	var keyBuf [192]byte
	mkBytes := appendCandidateModelKey(keyBuf[:0], c)
	s.speeds.mu.Lock()
	defer s.speeds.mu.Unlock()
	now := s.now()
	if s.speeds.m == nil {
		s.speeds.m = map[string]*speedEntry{}
	}
	if e, ok := s.speeds.m[string(mkBytes)]; ok {
		prev := e.sample
		if now.Sub(prev.at) > 2*speedHalfLife {
			e.sample = speedSample{ttftMS: ttftMS, tps: tps, at: now}
		} else {
			const alpha = 0.4
			nextTTFT := alpha*ttftMS + (1-alpha)*prev.ttftMS
			nextTPS := prev.tps
			if tps > 0 {
				if nextTPS <= 0 {
					nextTPS = tps
				} else {
					nextTPS = alpha*tps + (1-alpha)*nextTPS
				}
			}
			e.sample = speedSample{ttftMS: nextTTFT, tps: nextTPS, at: now}
		}
		s.speeds.moveToTailLocked(e)
		return
	}
	var reused *speedEntry
	if len(s.speeds.m) >= maxStatEntries {
		for s.speeds.head != nil && now.Sub(s.speeds.head.sample.at) > 2*speedHalfLife {
			oldest := s.speeds.head
			s.speeds.unlinkLocked(oldest)
			delete(s.speeds.m, oldest.key)
			reused = oldest
		}
		for len(s.speeds.m) >= maxStatEntries && s.speeds.head != nil {
			oldest := s.speeds.head
			s.speeds.unlinkLocked(oldest)
			delete(s.speeds.m, oldest.key)
			reused = oldest
		}
	}
	e := reused
	if e == nil {
		e = &speedEntry{}
	}
	e.key = string(mkBytes)
	e.sample = speedSample{ttftMS: ttftMS, tps: tps, at: now}
	s.speeds.m[e.key] = e
	s.speeds.linkTailLocked(e)
}

type drainCursors struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *State) MarkQuotaExhausted(group string, c Candidate, ordered []Candidate) {
	if group == "" || len(ordered) < 2 {
		return
	}
	curKey := c.key()
	nextKey := ""
	for i, cand := range ordered {
		if cand.key() == curKey {
			nextKey = ordered[(i+1)%len(ordered)].key()
			break
		}
	}
	if nextKey == "" {
		return
	}
	s.drains.mu.Lock()
	defer s.drains.mu.Unlock()
	if s.drains.m == nil {
		s.drains.m = map[string]string{}
	}
	if _, ok := s.drains.m[group]; !ok && len(s.drains.m) >= maxPoolEntries {
		evictOne(s.drains.m)
	}
	s.drains.m[group] = nextKey
}

func (s *State) drainKey(group string) string {
	s.drains.mu.Lock()
	defer s.drains.mu.Unlock()
	if s.drains.m == nil {
		return ""
	}
	return s.drains.m[group]
}

type slowRunTrack struct {
	mu sync.Mutex
	m  map[string]int
}

func (s *State) recordSlowStart(c Candidate) {
	key := modelKey(c.Who(), c.BackendModel)
	s.rests.mu.Lock()
	defer s.rests.mu.Unlock()
	s.slowRuns.mu.Lock()
	if s.slowRuns.m == nil {
		s.slowRuns.m = map[string]int{}
	}
	if _, ok := s.slowRuns.m[key]; !ok && len(s.slowRuns.m) >= maxStatEntries {
		evictOne(s.slowRuns.m)
	}
	s.slowRuns.m[key]++
	n := s.slowRuns.m[key]
	if n >= 2 {
		delete(s.slowRuns.m, key)
	}
	s.slowRuns.mu.Unlock()
	if n >= 2 {
		if s.onSlowStartPromote != nil {
			s.onSlowStartPromote()
		}
		s.failedWithScopeLocked(c, modelgateway.ErrorUpstreamUnreachable, 0, 0, true)
	}
}

func (s *State) clearSlowStart(c Candidate) {
	s.slowRuns.mu.Lock()
	defer s.slowRuns.mu.Unlock()
	if s.slowRuns.m != nil {
		delete(s.slowRuns.m, modelKey(c.Who(), c.BackendModel))
	}
}

func (s *State) OrderWithPolicy(group string, cs []Candidate, sticky string, policy Policy) []Candidate {
	if len(cs) == 0 {
		return nil
	}
	strategy := policy.Strategy
	if strategy == "" {
		strategy = StrategyOrder
	}
	out := slices.Clone(cs)
	if !slices.IsSortedFunc(out, compareCandidateBaseOrder) {
		slices.SortStableFunc(out, compareCandidateBaseOrder)
	}

	var tooSmall []Candidate
	if policy.RequestTokens > 0 {
		out, tooSmall = RoomySplit(out, policy.RequestTokens)
	}

	var fastestProbed bool
	switch strategy {
	case StrategySmart:
		out = smartOrder(out)
	case StrategyWeighted:
		out = s.weightedFirst(group, out)
	case StrategyRotate:
		out = s.rotateOrder(group, out, sticky, policy)
	case StrategyLeastUsed:
		out = s.leastUsedOrder(out)
	case StrategyPace:
		out = paceOrder(out, s.now())
	case StrategyPaceDrain:
		out = s.paceDrainOrder(group, out, s.now())
	case StrategyFastest:
		out, fastestProbed = s.fastestOrder(group, out, sticky, policy)
	case StrategyCheapest:
		out = cheapestOrder(out)
	case StrategyFreeFirst:
		out = freeFirstOrder(out, false)
	case StrategyFreeExpiring:
		out = freeExpiringOrder(out, s.now())
	case StrategyFreeCheapest:
		out = freeFirstOrder(out, true)
	case StrategySmallContextFirst:
		out = smallContextOrder(out, policy.RequestTokens)
	case StrategyDrain:
		out = s.drainOrder(group, out)
	case StrategyOrder, StrategyManual:
	}

	out = FilterStandIns(out)

	if policy.SinkMode != SinkKeep && strategy != StrategyWeighted && strategy != StrategyRotate && strategy != StrategyManual {
		out = s.sinkLastInPlace(out)
	}
	out = spentLast(out)
	out = s.restLast(out)
	strictPinned := false
	if sticky != "" {
		prevFirst := ""
		if fastestProbed && len(out) > 0 {
			prevFirst = out[0].key()
		}
		out, strictPinned = s.affineWithPolicy(strategy, group, sticky, out, policy)
		if fastestProbed && len(out) > 0 && out[0].key() != prevFirst {
			s.rollbackFastestProbe(group)
		}
	}
	if len(tooSmall) > 0 && !strictPinned {
		out = append(out, tooSmall...)
	}
	return out
}

func compareCandidateBaseOrder(a, b Candidate) int {
	return cmp.Or(cmp.Compare(a.Priority, b.Priority), cmp.Compare(a.Member, b.Member), cmp.Compare(a.Rank, b.Rank))
}

func FilterStandIns(cs []Candidate) []Candidate {
	if len(cs) < 2 || cs[0].NoStandIn {
		return cs
	}
	hasStandIn := false
	for i := range cs {
		if cs[i].NoStandIn {
			hasStandIn = true
			break
		}
	}
	if !hasStandIn {
		return cs
	}
	out := make([]Candidate, 0, len(cs))
	for i := range cs {
		if !cs[i].NoStandIn {
			out = append(out, cs[i])
		}
	}
	return out
}

const nearLimitShare = 95.0

func isQuotaExhausted(c Candidate) bool {
	return c.Quota.Known && c.Quota.UsedPercent >= 100
}

func isQuotaSpentHard(c Candidate) bool {
	return isQuotaExhausted(c) && !c.Quota.HasCredits
}

func spentLast(cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	spentCount := 0
	for i := range cs {
		if isQuotaSpentHard(cs[i]) {
			spentCount++
		}
	}
	if spentCount == 0 || spentCount == len(cs) {
		return cs
	}
	out := make([]Candidate, 0, len(cs))
	for i := range cs {
		if !isQuotaSpentHard(cs[i]) {
			out = append(out, cs[i])
		}
	}
	for i := range cs {
		if isQuotaSpentHard(cs[i]) {
			out = append(out, cs[i])
		}
	}
	return out
}

func isNearLimit(c Candidate) bool {
	return c.Quota.Known && c.Quota.UsedPercent >= nearLimitShare
}

func spentRank(c Candidate) int {
	if !isQuotaExhausted(c) {
		return 0
	}
	if c.Quota.HasCredits {
		return 1
	}
	return 2
}

func sortSpent(spent []Candidate) {
	sort.SliceStable(spent, func(i, j int) bool {
		ri, rj := spentRank(spent[i]), spentRank(spent[j])
		if ri != rj {
			return ri < rj
		}
		return spent[i].Quota.UsedPercent < spent[j].Quota.UsedPercent
	})
}

func smartOrder(cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	var leads, healthy, tight, spent []Candidate
	for _, c := range cs {
		switch {
		case isNearLimit(c):
			spent = append(spent, c)
		case c.UseFirst:
			leads = append(leads, c)
		case c.Quota.Known && c.Quota.UsedPercent >= 80:
			tight = append(tight, c)
		default:
			healthy = append(healthy, c)
		}
	}
	sort.SliceStable(tight, func(i, j int) bool {
		return tight[i].Quota.UsedPercent < tight[j].Quota.UsedPercent
	})
	sortSpent(spent)
	out := make([]Candidate, 0, len(cs))
	out = append(out, leads...)
	out = append(out, healthy...)
	out = append(out, tight...)
	return append(out, spent...)
}

func paceScore(c Candidate, now time.Time) (float64, bool) {
	if !c.Quota.Known || isQuotaExhausted(c) || c.Quota.ResetsAt.IsZero() || !c.Quota.ResetsAt.After(now) {
		return 0, false
	}
	hours := c.Quota.ResetsAt.Sub(now).Hours()
	if hours < 0.25 {
		hours = 0.25
	}
	return (100.0 - c.Quota.UsedPercent) / hours, true
}

func paceOrder(cs []Candidate, now time.Time) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	var paced, unknown, spent []Candidate
	for _, c := range cs {
		switch {
		case isNearLimit(c):
			spent = append(spent, c)
		default:
			if _, ok := paceScore(c, now); ok {
				paced = append(paced, c)
			} else {
				unknown = append(unknown, c)
			}
		}
	}
	sort.SliceStable(paced, func(i, j int) bool {
		pi, _ := paceScore(paced[i], now)
		pj, _ := paceScore(paced[j], now)
		return pi > pj
	})
	sortSpent(spent)
	out := make([]Candidate, 0, len(cs))
	out = append(out, paced...)
	out = append(out, unknown...)
	return append(out, spent...)
}

func (s *State) paceDrainOrder(group string, cs []Candidate, now time.Time) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	base := paceOrder(cs, now)
	return s.drainOrder(group, base)
}

func freeExpiringOrder(cs []Candidate, now time.Time) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	var free, plans, paid []Candidate
	for _, c := range cs {
		switch {
		case (c.HasPrice && c.PricePerMillion <= 0) || c.Quota.FreeQuota:
			free = append(free, c)
		case c.Quota.IsSubscription || c.Quota.Known:
			plans = append(plans, c)
		default:
			paid = append(paid, c)
		}
	}
	plans = paceOrder(plans, now)
	out := make([]Candidate, 0, len(cs))
	out = append(out, free...)
	out = append(out, plans...)
	return append(out, paid...)
}

func permuteCandidatesInPlace(cs []Candidate, perm []int) {
	for i := range perm {
		if perm[i] < 0 || perm[i] == i {
			continue
		}
		tmp := cs[i]
		cur := i
		for {
			next := perm[cur]
			perm[cur] = -1
			if next == i {
				cs[cur] = tmp
				break
			}
			cs[cur] = cs[next]
			cur = next
		}
	}
}

func (s *State) rotateOrder(group string, cs []Candidate, sticky string, policy Policy) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	if s.willKeepSticky(sticky, policy, cs) {
		return cs
	}
	var restBuf [64]bool
	isRest, restCount, firstRest := s.restingMask(cs, s.now(), restBuf[:])
	awakeCount := len(cs) - restCount
	if awakeCount < 2 {
		return cs
	}
	start := s.turns.next(group) % awakeCount
	if restCount == 0 {
		if start > 0 {
			slices.Reverse(cs[:start])
			slices.Reverse(cs[start:])
			slices.Reverse(cs)
		}
		return cs
	}
	if firstRest < awakeCount {
		restTmp := make([]Candidate, 0, restCount)
		w := firstRest
		for i := firstRest; i < len(cs); i++ {
			if isRest[i] {
				restTmp = append(restTmp, cs[i])
			} else {
				cs[w] = cs[i]
				w++
			}
		}
		copy(cs[w:], restTmp)
	}
	if start > 0 {
		awake := cs[:awakeCount]
		slices.Reverse(awake[:start])
		slices.Reverse(awake[start:])
		slices.Reverse(awake)
	}
	return cs
}

func (s *State) leastUsedOrder(cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	now := s.now()
	s.usage.mu.RLock()
	if len(s.usage.m) == 0 {
		s.usage.mu.RUnlock()
		return cs
	}
	var useBuf [64]float64
	var uses []float64
	if len(cs) <= len(useBuf) {
		uses = useBuf[:len(cs)]
	} else {
		uses = make([]float64, len(cs))
	}
	var keyBuf [128]byte
	anyNonZero := false
	for i := range cs {
		if e, ok := s.usage.m[string(appendWho(keyBuf[:0], cs[i]))]; ok {
			if d := e.use.decayed(now); d > 0 {
				uses[i] = d
				anyNonZero = true
			}
		}
	}
	s.usage.mu.RUnlock()
	if !anyNonZero {
		return cs
	}
	var idxBuf [64]int
	var idx []int
	if len(cs) <= len(idxBuf) {
		idx = idxBuf[:len(cs)]
	} else {
		idx = make([]int, len(cs))
	}
	for i := range idx {
		idx[i] = i
	}
	slices.SortStableFunc(idx, func(a, b int) int {
		return cmp.Compare(uses[a], uses[b])
	})
	permuteCandidatesInPlace(cs, idx)
	return cs
}

func (s *State) rollbackFastestProbe(group string) {
	s.speeds.mu.Lock()
	defer s.speeds.mu.Unlock()
	p, ok := s.speeds.probes[group]
	if !ok {
		return
	}
	if p.turns > 0 {
		p.turns--
	}
	p.n = max(p.n, speedProbeEvery-1)
	s.speeds.probes[group] = p
}

func fastestProbeTurns(measured, unmeasured []int) []int {
	if len(measured) > 0 {
		return unmeasured
	}
	if len(unmeasured) > 1 {
		return unmeasured[1:]
	}
	return nil
}

func (s *State) fastestOrder(group string, cs []Candidate, sticky string, policy Policy) ([]Candidate, bool) {
	if len(cs) < 2 {
		return cs, false
	}
	now := s.now()
	var restBuf [64]bool
	isRest, restCount, _ := s.restingMask(cs, now, restBuf[:])

	var measured, unmeasured, resting []int
	if restCount > 0 {
		resting = make([]int, 0, restCount)
	}
	ttfts := make([]float64, len(cs))
	tpss := make([]float64, len(cs))
	var paces []float64

	s.speeds.mu.RLock()
	hasSpeeds := len(s.speeds.m) > 0
	if hasSpeeds {
		measured = make([]int, 0, len(cs)-restCount)
		paces = make([]float64, 0, len(cs)-restCount)
		var keyBuf [192]byte
		for i := range cs {
			if restCount > 0 && isRest[i] {
				resting = append(resting, i)
				continue
			}
			mk := appendCandidateModelKey(keyBuf[:0], cs[i])
			if e, exists := s.speeds.m[string(mk)]; exists && now.Sub(e.sample.at) <= speedHalfLife && e.sample.ttftMS > 0 {
				ttfts[i], tpss[i] = e.sample.ttftMS, e.sample.tps
				measured = append(measured, i)
				if e.sample.tps > 0 {
					paces = append(paces, e.sample.tps)
				}
			} else {
				unmeasured = append(unmeasured, i)
			}
		}
	}
	s.speeds.mu.RUnlock()

	if !hasSpeeds {
		unmeasured = make([]int, 0, len(cs)-restCount)
		for i := range cs {
			if restCount > 0 && isRest[i] {
				resting = append(resting, i)
			} else {
				unmeasured = append(unmeasured, i)
			}
		}
	}

	var awake []int
	if len(measured) > 0 {
		midTPS := 0.0
		if len(paces) > 0 {
			slices.Sort(paces)
			midTPS = paces[len(paces)/2]
		}
		est := make([]float64, len(cs))
		for _, i := range measured {
			tps := tpss[i]
			if tps <= 0 {
				tps = midTPS
			}
			if tps > 0 {
				est[i] = ttfts[i] + speedRefTokens*1000.0/tps
			} else {
				est[i] = ttfts[i]
			}
		}
		slices.SortStableFunc(measured, func(a, b int) int {
			return cmp.Compare(est[a], est[b])
		})
		band := make([]int, len(cs))
		top := 0.0
		for k, i := range measured {
			if k == 0 {
				top = est[i]
			} else if band[i] = band[measured[k-1]]; est[i] > speedAlikeBand*top {
				band[i]++
				top = est[i]
			}
		}
		slices.SortStableFunc(measured, func(a, b int) int {
			return cmp.Or(cmp.Compare(band[a], band[b]), cmp.Compare(a, b))
		})
		awake = append(measured, unmeasured...)
	} else {
		awake = unmeasured
	}
	probed := false
	if turns := fastestProbeTurns(measured, unmeasured); len(turns) > 0 && !s.willKeepSticky(sticky, policy, cs) {
		s.speeds.mu.Lock()
		if s.speeds.probes == nil {
			s.speeds.probes = map[string]speedProbe{}
		}
		if _, ok := s.speeds.probes[group]; !ok && len(s.speeds.probes) >= maxPoolEntries {
			evictOne(s.speeds.probes)
		}
		p := s.speeds.probes[group]
		p.n++
		if p.n >= speedProbeEvery {
			pick := turns[p.turns%len(turns)]
			p.n, p.turns = 0, p.turns+1
			probed = true
			next := make([]int, 0, len(awake))
			next = append(next, pick)
			for _, x := range awake {
				if x != pick {
					next = append(next, x)
				}
			}
			awake = next
		}
		s.speeds.probes[group] = p
		s.speeds.mu.Unlock()
	}
	order := append(awake, resting...)
	permuteCandidatesInPlace(cs, order)
	return cs, probed
}

func sameCost(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= 1e-6 || d <= 1e-6*max(a, b)
}

func cheapestOrder(cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	out := slices.Clone(cs)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.HasPrice != b.HasPrice {
			return a.HasPrice
		}
		if !a.HasPrice {
			return false
		}
		if !sameCost(a.PricePerMillion, b.PricePerMillion) {
			return a.PricePerMillion < b.PricePerMillion
		}
		if !sameCost(a.CacheReadPricePerMillion, b.CacheReadPricePerMillion) {
			return a.CacheReadPricePerMillion < b.CacheReadPricePerMillion
		}
		return false
	})
	return out
}

func freeFirstOrder(cs []Candidate, thenCheapest bool) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	var free, paid []Candidate
	for _, c := range cs {
		if c.HasPrice && c.PricePerMillion <= 0 {
			free = append(free, c)
		} else {
			paid = append(paid, c)
		}
	}
	if thenCheapest {
		paid = cheapestOrder(paid)
	}
	return append(free, paid...)
}

func smallContextOrder(cs []Candidate, reqTokens int64) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	if reqTokens <= 0 {
		out := slices.Clone(cs)
		sort.SliceStable(out, func(i, j int) bool {
			a, b := out[i].ContextTokens, out[j].ContextTokens
			if (a > 0) != (b > 0) {
				return a > 0
			}
			if a <= 0 {
				return false
			}
			return a < b
		})
		return out
	}
	var fits, unknown, tooSmall []Candidate
	for _, c := range cs {
		switch {
		case c.ContextTokens <= 0:
			unknown = append(unknown, c)
		case c.ContextTokens >= reqTokens:
			fits = append(fits, c)
		default:
			tooSmall = append(tooSmall, c)
		}
	}
	sort.SliceStable(fits, func(i, j int) bool { return fits[i].ContextTokens < fits[j].ContextTokens })
	sort.SliceStable(tooSmall, func(i, j int) bool { return tooSmall[i].ContextTokens > tooSmall[j].ContextTokens })
	out := make([]Candidate, 0, len(cs))
	out = append(out, fits...)
	out = append(out, unknown...)
	return append(out, tooSmall...)
}

func RoomySplit(cs []Candidate, reqTokens int64) ([]Candidate, []Candidate) {
	if len(cs) < 2 || reqTokens <= 0 {
		return cs, nil
	}
	smallCount := 0
	for i := range cs {
		if cs[i].ContextTokens > 0 && cs[i].ContextTokens < reqTokens {
			smallCount++
		}
	}
	if smallCount == 0 || smallCount == len(cs) {
		return cs, nil
	}
	fits := make([]Candidate, 0, len(cs)-smallCount)
	tooSmall := make([]Candidate, 0, smallCount)
	for i := range cs {
		if cs[i].ContextTokens > 0 && cs[i].ContextTokens < reqTokens {
			tooSmall = append(tooSmall, cs[i])
		} else {
			fits = append(fits, cs[i])
		}
	}
	return fits, tooSmall
}

func (s *State) drainOrder(group string, cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	key := s.drainKey(group)
	if key == "" {
		return cs
	}
	at := -1
	for i, c := range cs {
		if c.key() == key {
			at = i
			break
		}
	}
	if at <= 0 {
		return cs
	}
	out := make([]Candidate, 0, len(cs))
	out = append(out, cs[at:]...)
	return append(out, cs[:at]...)
}
