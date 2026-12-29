package route

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

type linearStickEntry struct {
	st  stick
	seq uint64
}

type linearStickModel struct {
	m      map[string]linearStickEntry
	seq    uint64
	maxCap int
	ttl    time.Duration
}

func newLinearStickModel(maxCap int, ttl time.Duration) *linearStickModel {
	return &linearStickModel{
		m:      map[string]linearStickEntry{},
		maxCap: maxCap,
		ttl:    ttl,
	}
}

func (l *linearStickModel) stickWithUsage(now time.Time, key string, c Candidate, cacheTokens int64) {
	if key == "" {
		return
	}
	if _, ok := l.m[key]; !ok && len(l.m) >= l.maxCap {
		var oldestKey string
		var oldest linearStickEntry
		hasOldest := false
		for k, e := range l.m {
			if !now.Before(e.st.until) {
				delete(l.m, k)
				continue
			}
			if !hasOldest || e.st.until.Before(oldest.st.until) || (e.st.until.Equal(oldest.st.until) && e.seq < oldest.seq) {
				oldestKey, oldest, hasOldest = k, e, true
			}
		}
		if len(l.m) >= l.maxCap && hasOldest {
			delete(l.m, oldestKey)
		}
	}
	st := stick{
		who:    c.Who(),
		model:  c.BackendModel,
		effort: c.ReasoningEffort,
		until:  now.Add(l.ttl),
	}
	if cacheTokens >= autoCacheMinTokens {
		st.cachedAt = now
		st.cachedTokens = cacheTokens
	}
	l.seq++
	l.m[key] = linearStickEntry{st: st, seq: l.seq}
}

func (l *linearStickModel) stuckEntry(now time.Time, key string) (stick, bool) {
	e, ok := l.m[key]
	if !ok {
		return stick{}, false
	}
	if !now.Before(e.st.until) {
		delete(l.m, key)
		return stick{}, false
	}
	return e.st, true
}

func assertStickyInvariants(t *testing.T, s *State) {
	t.Helper()
	s.sticky.mu.Lock()
	defer s.sticky.mu.Unlock()
	if len(s.sticky.heap) != len(s.sticky.m) {
		t.Fatalf("sticky heap len=%d != map len=%d", len(s.sticky.heap), len(s.sticky.m))
	}
	for i, e := range s.sticky.heap {
		if e == nil {
			t.Fatalf("sticky heap[%d] is nil", i)
		}
		if e.heapIdx != i {
			t.Fatalf("sticky heap[%d].heapIdx=%d, want %d", i, e.heapIdx, i)
		}
		if got := s.sticky.m[e.key]; got != e {
			t.Fatalf("sticky map[%q] != heap[%d]", e.key, i)
		}
		if i > 0 {
			parent := (i - 1) / 2
			if stickEntryLess(e, s.sticky.heap[parent]) {
				t.Fatalf("sticky min-heap violated: child[%d]=(%v,%d) < parent[%d]=(%v,%d)",
					i, e.stick.until, e.seq, parent, s.sticky.heap[parent].stick.until, s.sticky.heap[parent].seq)
			}
		}
	}
	for k, e := range s.sticky.m {
		if e.key != k {
			t.Fatalf("sticky map key %q != entry.key %q", k, e.key)
		}
		if e.heapIdx < 0 || e.heapIdx >= len(s.sticky.heap) || s.sticky.heap[e.heapIdx] != e {
			t.Fatalf("sticky map entry %q has invalid heapIdx %d", k, e.heapIdx)
		}
	}
}

func TestStickyHeapDifferentialParity(t *testing.T) {
	for _, capSize := range []int{1, 4, 16} {
		t.Run(fmt.Sprintf("cap_%d", capSize), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(uint64(capSize)*97+1, 42)) //nolint:gosec // deterministic PRNG for differential parity test
			base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
			ttl := 30 * time.Second
			clk := &fakeClock{now: base}
			st := newState(Options{Clock: clk, StickyTTL: ttl, MaxSticky: capSize}.withDefaults())
			ref := newLinearStickModel(capSize, ttl)

			keySpace := capSize*3 + 2
			keys := make([]string, keySpace)
			for i := range keys {
				keys[i] = fmt.Sprintf("sess_%d", i)
			}
			cands := []Candidate{
				{Member: 0, ProviderID: "p1", AccountID: "a1", BackendModel: "m1", ReasoningEffort: "low"},
				{Member: 1, ProviderID: "p1", AccountID: "a2", BackendModel: "m1", ReasoningEffort: "high"},
				{Member: 2, ProviderID: "p2", AccountID: "a3", BackendModel: "m2", ReasoningEffort: ""},
			}
			cacheChoices := []int64{0, 512, 1024, 4096}
			deltas := []time.Duration{
				0,
				0,
				500 * time.Millisecond,
				2 * time.Second,
				10 * time.Second,
				31 * time.Second,
				-1 * time.Second,
			}

			const ops = 2000
			for step := range ops {
				switch rng.IntN(10) {
				case 0, 1, 2, 3, 4:
					k := keys[rng.IntN(len(keys))]
					if rng.IntN(25) == 0 {
						k = ""
					}
					c := cands[rng.IntN(len(cands))]
					tok := cacheChoices[rng.IntN(len(cacheChoices))]
					now := clk.Now()
					st.StickWithUsage(k, c, tok)
					ref.stickWithUsage(now, k, c, tok)
				case 5, 6, 7:
					k := keys[rng.IntN(len(keys))]
					now := clk.Now()
					gotSt, gotOK := st.stuckEntry(k)
					wantSt, wantOK := ref.stuckEntry(now, k)
					if gotOK != wantOK || gotSt != wantSt {
						t.Fatalf("step %d stuckEntry(%q): got=(%+v,%v) want=(%+v,%v)", step, k, gotSt, gotOK, wantSt, wantOK)
					}
				case 8:
					k := keys[rng.IntN(len(keys))]
					mode := []string{AffinitySession, AffinityTurn, AffinityAuto, AffinityStrict, AffinityOff}[rng.IntN(5)]
					policy := Policy{AffinityMode: mode, IsNewUserTurn: rng.IntN(2) == 0}
					at, _, ok := st.resolveSticky(k, cands, policy)
					if mode != AffinityOff {
						refSt, refOK := ref.stuckEntry(clk.Now(), k)
						wantOK := refOK
						if wantOK {
							switch mode {
							case AffinityTurn:
								if policy.IsNewUserTurn {
									wantOK = false
								}
							case AffinityAuto:
								if policy.IsNewUserTurn && (refSt.cachedTokens < autoCacheMinTokens || refSt.cachedAt.IsZero() || clk.Now().Sub(refSt.cachedAt) >= autoCacheFreshWindow) {
									wantOK = false
								}
							}
						}
						wantAt := -1
						if wantOK {
							wantAt = matchStuckCandidate(cands, refSt, mode == AffinityStrict)
							wantOK = wantAt >= 0
						}
						if ok != wantOK || at != wantAt {
							t.Fatalf("step %d resolveSticky(%q, %s): got=(%d,%v) want=(%d,%v)", step, k, mode, at, ok, wantAt, wantOK)
						}
					}
				case 9:
					clk.advance(deltas[rng.IntN(len(deltas))])
				}

				assertStickyInvariants(t, st)
				st.sticky.mu.RLock()
				if len(st.sticky.m) != len(ref.m) {
					st.sticky.mu.RUnlock()
					t.Fatalf("step %d sticky map len=%d want %d", step, len(st.sticky.m), len(ref.m))
				}
				for k, want := range ref.m {
					got, ok := st.sticky.m[k]
					if !ok || got.stick != want.st {
						st.sticky.mu.RUnlock()
						t.Fatalf("step %d sticky mismatch for %q: got=(%v,%+v) want=%+v", step, k, ok, got, want.st)
					}
				}
				st.sticky.mu.RUnlock()
			}
		})
	}
}

func TestStickyHeapFullCapAndConcurrency(t *testing.T) {
	base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	clk := &fakeClock{now: base}
	st := newState(Options{Clock: clk, StickyTTL: time.Hour, MaxSticky: 10000}.withDefaults())
	c := Candidate{ProviderID: "p1", AccountID: "a1", BackendModel: "m1"}
	for i := range 10500 {
		clk.now = base.Add(time.Duration(i) * time.Millisecond)
		st.StickWithUsage(fmt.Sprintf("k_%05d", i), c, 2048)
	}
	assertStickyInvariants(t, st)
	if _, ok := st.stuck("k_00000"); ok {
		t.Fatal("expected oldest sticky key k_00000 to be evicted")
	}
	if _, ok := st.stuck("k_00499"); ok {
		t.Fatal("expected k_00499 to be evicted")
	}
	if _, ok := st.stuck("k_00500"); !ok {
		t.Fatal("expected k_00500 to be retained")
	}
	if _, ok := st.stuck("k_10499"); !ok {
		t.Fatal("expected newest k_10499 to be retained")
	}

	rClk := &fakeClock{now: base}
	rSt := newState(Options{Clock: rClk, StickyTTL: 50 * time.Millisecond, MaxSticky: 8}.withDefaults())
	cs := []Candidate{
		{Member: 0, ProviderID: "p1", AccountID: "a1", BackendModel: "m1"},
		{Member: 1, ProviderID: "p2", AccountID: "a2", BackendModel: "m1"},
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 500 {
				k := fmt.Sprintf("sess_%d", (id*13+i)%20)
				switch i % 5 {
				case 0, 1:
					rSt.StickWithUsage(k, cs[i%len(cs)], int64((i%3)*1024))
				case 2:
					_, _ = rSt.stuckEntry(k)
				case 3:
					_ = rSt.OrderWithPolicy("g1", cs, k, Policy{Strategy: StrategyOrder, AffinityMode: AffinityAuto, IsNewUserTurn: i%2 == 0})
				case 4:
					rClk.advance(10 * time.Millisecond)
				}
			}
		}(g)
	}
	wg.Wait()
	assertStickyInvariants(t, rSt)
}

type linearRestEntry struct {
	rest Rest
	seq  uint64
}

type linearRestModel struct {
	m        map[string]linearRestEntry
	failures map[string]int
	seq      uint64
	maxRests int
}

func newLinearRestModel(maxRests int) *linearRestModel {
	return &linearRestModel{
		m:        map[string]linearRestEntry{},
		failures: map[string]int{},
		maxRests: maxRests,
	}
}

func (l *linearRestModel) store(now time.Time, key string, r Rest) Rest {
	prev, exists := l.m[key]
	if exists && prev.rest.Until.After(r.Until) {
		r.Until = prev.rest.Until
		r.By = prev.rest.By
		r.Failures = max(r.Failures, prev.rest.Failures)
	}
	if !exists && l.maxRests > 0 && len(l.m) >= l.maxRests {
		for k, e := range l.m {
			if !now.Before(e.rest.Until) {
				delete(l.m, k)
				delete(l.failures, k)
			}
		}
		for len(l.m) >= l.maxRests {
			var oldestKey string
			var oldest linearRestEntry
			first := true
			for k, e := range l.m {
				if first || e.rest.Until.Before(oldest.rest.Until) || (e.rest.Until.Equal(oldest.rest.Until) && e.seq < oldest.seq) {
					oldestKey, oldest, first = k, e, false
				}
			}
			if first {
				break
			}
			delete(l.m, oldestKey)
			delete(l.failures, oldestKey)
		}
	}
	seq := prev.seq
	if !exists || !prev.rest.Until.Equal(r.Until) {
		l.seq++
		seq = l.seq
	}
	l.m[key] = linearRestEntry{rest: r, seq: seq}
	return r
}

func (l *linearRestModel) restUntil(now time.Time, c Candidate, why modelgateway.ErrorClass, until time.Time, by string) Rest {
	if !until.After(now) {
		return Rest{}
	}
	if maxUntil := now.Add(longestQuotaCap); until.After(maxUntil) {
		until = maxUntil
	}
	if by == "" {
		by = "quota_window"
	}
	return l.store(now, c.Who(), Rest{Why: why, Until: until, By: by, Failures: 1})
}

func (l *linearRestModel) failedWithScope(now time.Time, c Candidate, class modelgateway.ErrorClass, status int, retryAfter time.Duration, modelScoped bool) Rest {
	if !class.Retryable() {
		return Rest{}
	}
	who := c.Who()
	key := who
	r := Rest{Why: class, By: "cooldown"}
	if modelScoped && class != modelgateway.ErrorAuth && c.BackendModel != "" {
		key, r.Model = modelKey(who, c.BackendModel), c.BackendModel
	}
	var d time.Duration
	switch class {
	case modelgateway.ErrorAuth:
		d, r.By = authRest, "auth"
		if status == http.StatusForbidden && c.ProtocolScope != "" {
			key, r.Protocol = scopedKey(who, c.ProtocolScope), c.ProtocolScope
		}
	case modelgateway.ErrorRateLimited:
		n := 1
		if prev, ok := l.m[key]; ok && prev.rest.Why == modelgateway.ErrorRateLimited {
			switch {
			case now.Before(prev.rest.Until):
				n = max(prev.rest.Failures, 1)
			case now.Sub(prev.rest.Until) < rateForget:
				n = max(prev.rest.Failures, 1) + 1
			}
		}
		d, r.Failures = min(cooldown<<min(n-1, 10), longestRateRest), n
		if n > 1 {
			r.By = "backoff"
		}
		if ra := min(retryAfter, longestWait); ra > 0 && ra >= d {
			d, r.By = ra, "retry-after"
		}
	default:
		l.failures[key]++
		n := l.failures[key]
		d, r.By, r.Failures = min(cooldown<<min(n-1, 10), longestRetry), "backoff", n
		if ra := min(retryAfter, longestWait); ra > d {
			d, r.By = ra, "retry-after"
		}
	}
	r.Until = now.Add(d)
	return l.store(now, key, r)
}

func (l *linearRestModel) served(c Candidate) {
	who := c.Who()
	delete(l.m, who)
	delete(l.failures, who)
	if c.ProtocolScope != "" {
		pk := scopedKey(who, c.ProtocolScope)
		delete(l.m, pk)
		delete(l.failures, pk)
	}
	if c.BackendModel != "" {
		mk := modelKey(who, c.BackendModel)
		delete(l.m, mk)
		delete(l.failures, mk)
	}
}

func (l *linearRestModel) resetTargets(targets []ResetTarget) {
	deleteKey := func(k string) {
		delete(l.m, k)
		delete(l.failures, k)
	}
	for _, tgt := range targets {
		who := tgt.Who()
		if tgt.ExternalConnector && tgt.Conversion == "backend" && tgt.ProtocolExplicit {
			if tgt.Protocol != "" {
				deleteKey(scopedKey(who, tgt.Protocol))
			}
			continue
		}
		deleteKey(who)
		if tgt.BackendModel != "" {
			deleteKey(modelKey(who, tgt.BackendModel))
		}
		if tgt.ExternalConnector {
			protos := []wire.Protocol{tgt.Protocol}
			if tgt.Conversion == "backend" {
				protos = wire.Protocols()
			}
			for _, p := range protos {
				if p != "" {
					deleteKey(scopedKey(who, p))
				}
			}
		}
	}
}

func assertRestHeapInvariants(t *testing.T, s *State) {
	t.Helper()
	s.rests.mu.Lock()
	defer s.rests.mu.Unlock()
	if len(s.rests.heap) != len(s.rests.idx) {
		t.Fatalf("rest heap len=%d != idx len=%d", len(s.rests.heap), len(s.rests.idx))
	}
	maxAllowed := max(2*s.opt.MaxRests+64, 128)
	if len(s.rests.heap) > maxAllowed {
		t.Fatalf("rest heap len=%d exceeded zombie bound %d (live=%d)", len(s.rests.heap), maxAllowed, len(s.rests.m))
	}
	for i, e := range s.rests.heap {
		pos, ok := s.rests.idx[e.key]
		if !ok || pos != i {
			t.Fatalf("rest heap[%d] key %q idx=%d ok=%v", i, e.key, pos, ok)
		}
		if i > 0 {
			parent := (i - 1) / 2
			if restHeapLess(e, s.rests.heap[parent]) {
				t.Fatalf("rest min-heap violated: child[%d]=(%v,%d) < parent[%d]=(%v,%d)",
					i, e.until, e.seq, parent, s.rests.heap[parent].until, s.rests.heap[parent].seq)
			}
		}
		if cur, live := s.rests.m[e.key]; live && !cur.Until.Equal(e.until) {
			t.Fatalf("rest heap[%d] key %q until=%v != map until=%v", i, e.key, e.until, cur.Until)
		}
	}
	for k, r := range s.rests.m {
		pos, ok := s.rests.idx[k]
		if !ok || pos < 0 || pos >= len(s.rests.heap) || s.rests.heap[pos].key != k {
			t.Fatalf("live rest key %q missing from heap/idx (pos=%d ok=%v)", k, pos, ok)
		}
		if !s.rests.heap[pos].until.Equal(r.Until) {
			t.Fatalf("live rest key %q heap until=%v != map until=%v", k, s.rests.heap[pos].until, r.Until)
		}
	}
}

func TestRestHeapDifferentialParity(t *testing.T) {
	protocols := wire.Protocols()
	for _, capSize := range []int{1, 4, 16} {
		t.Run(fmt.Sprintf("cap_%d", capSize), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(uint64(capSize)*131+7, 99)) //nolint:gosec // deterministic PRNG for differential parity test
			base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
			clk := &fakeClock{now: base}
			st := newState(Options{Clock: clk, MaxRests: capSize}.withDefaults())
			ref := newLinearRestModel(capSize)

			candCount := capSize*3 + 3
			cands := make([]Candidate, candCount)
			for i := range candCount {
				isExt := i%3 == 0
				if isExt {
					cands[i] = Candidate{
						Member:        i,
						ProviderID:    fmt.Sprintf("ext_%d", i),
						AccountID:     "",
						BackendModel:  fmt.Sprintf("m_%d", i%3),
						Protocol:      wire.Chat,
						ProtocolScope: protocols[i%len(protocols)],
						Conversion:    "backend",
					}
				} else {
					cands[i] = Candidate{
						Member:       i,
						ProviderID:   fmt.Sprintf("nat_%d", i/2),
						AccountID:    fmt.Sprintf("acc_%d", i),
						BackendModel: fmt.Sprintf("m_%d", i%3),
						Protocol:     wire.Anthropic,
					}
				}
			}

			classes := []modelgateway.ErrorClass{
				modelgateway.ErrorAuth,
				modelgateway.ErrorRateLimited,
				modelgateway.ErrorUpstreamHTTP,
				modelgateway.ErrorUpstreamUnreachable,
				modelgateway.ErrorBadRequest,
			}
			statuses := []int{0, http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusBadGateway}
			retryAfters := []time.Duration{0, 15 * time.Second, 2 * time.Minute, 10 * time.Minute}
			deltas := []time.Duration{0, 0, time.Second, 30 * time.Second, 65 * time.Second, 15 * time.Minute, 35 * time.Minute}

			const ops = 2000
			for step := range ops {
				c := cands[rng.IntN(len(cands))]
				if c.Conversion == "backend" {
					c.ProtocolScope = protocols[rng.IntN(len(protocols))]
				}
				switch rng.IntN(12) {
				case 0, 1, 2, 3, 4:
					class := classes[rng.IntN(len(classes))]
					status := statuses[rng.IntN(len(statuses))]
					ra := retryAfters[rng.IntN(len(retryAfters))]
					modelScoped := rng.IntN(2) == 0
					now := clk.Now()
					got := st.failedWithScope(c, class, status, ra, modelScoped)
					want := ref.failedWithScope(now, c, class, status, ra, modelScoped)
					if got != want {
						t.Fatalf("step %d failedWithScope(%s,%s): got=%+v want=%+v", step, c.Who(), class, got, want)
					}
				case 5, 6:
					now := clk.Now()
					dur := []time.Duration{-time.Second, 0, 30 * time.Second, 3 * time.Minute, 2 * time.Hour, 10 * 24 * time.Hour}[rng.IntN(6)]
					got := st.RestUntil(c, modelgateway.ErrorRateLimited, now.Add(dur), "quota_window")
					want := ref.restUntil(now, c, modelgateway.ErrorRateLimited, now.Add(dur), "quota_window")
					if got != want {
						t.Fatalf("step %d RestUntil(%s,%v): got=%+v want=%+v", step, c.Who(), dur, got, want)
					}
				case 7, 8:
					st.Served(c)
					ref.served(c)
				case 9:
					tgt := ResetTarget{
						ProviderID:        c.ProviderID,
						AccountID:         c.AccountID,
						BackendModel:      c.BackendModel,
						Protocol:          c.ProtocolScope,
						ExternalConnector: c.Conversion == "backend",
						Conversion:        c.Conversion,
						ProtocolExplicit:  c.Conversion == "backend" && rng.IntN(2) == 0,
					}
					if tgt.Protocol == "" {
						tgt.Protocol = c.Protocol
					}
					st.ResetCooldowns("g1", []ResetTarget{tgt}, false)
					ref.resetTargets([]ResetTarget{tgt})
				case 10:
					gotR, gotOK := st.RestOf(c)
					now := clk.Now()
					var wantR Rest
					wantOK := false
					if e, ok := ref.m[c.Who()]; ok && now.Before(e.rest.Until) {
						wantR, wantOK = e.rest, true
					} else if c.ProtocolScope != "" {
						if e, ok := ref.m[scopedKey(c.Who(), c.ProtocolScope)]; ok && now.Before(e.rest.Until) {
							wantR, wantOK = e.rest, true
						}
					}
					if !wantOK && c.BackendModel != "" {
						if e, ok := ref.m[modelKey(c.Who(), c.BackendModel)]; ok && now.Before(e.rest.Until) {
							wantR, wantOK = e.rest, true
						}
					}
					if gotOK != wantOK || gotR != wantR {
						t.Fatalf("step %d RestOf(%s): got=(%+v,%v) want=(%+v,%v)", step, c.Who(), gotR, gotOK, wantR, wantOK)
					}
				case 11:
					clk.advance(deltas[rng.IntN(len(deltas))])
				}

				assertRestHeapInvariants(t, st)
				st.rests.mu.RLock()
				if len(st.rests.m) != len(ref.m) {
					st.rests.mu.RUnlock()
					t.Fatalf("step %d rests map len=%d want %d", step, len(st.rests.m), len(ref.m))
				}
				for k, want := range ref.m {
					got, ok := st.rests.m[k]
					if !ok || got != want.rest {
						st.rests.mu.RUnlock()
						t.Fatalf("step %d rests[%q] mismatch: got=(%+v,%v) want=%+v", step, k, got, ok, want.rest)
					}
				}
				if len(st.rests.failures) != len(ref.failures) {
					st.rests.mu.RUnlock()
					t.Fatalf("step %d failures map len=%d want %d", step, len(st.rests.failures), len(ref.failures))
				}
				for k, want := range ref.failures {
					if got := st.rests.failures[k]; got != want {
						st.rests.mu.RUnlock()
						t.Fatalf("step %d failures[%q]=%d want %d", step, k, got, want)
					}
				}
				st.rests.mu.RUnlock()
			}
		})
	}
}

func TestRestHeapFullCapZombieCompactionAndConcurrency(t *testing.T) {
	base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)

	t.Run("full cap 4096 eviction", func(t *testing.T) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk, MaxRests: 4096}.withDefaults())
		for i := range 5000 {
			clk.now = base.Add(time.Duration(i) * time.Millisecond)
			c := Candidate{ProviderID: "p", AccountID: fmt.Sprintf("a_%05d", i), BackendModel: "m"}
			st.RestUntil(c, modelgateway.ErrorRateLimited, clk.now.Add(24*time.Hour), "quota_window")
		}
		assertRestHeapInvariants(t, st)
		st.rests.mu.RLock()
		gotLen := len(st.rests.m)
		st.rests.mu.RUnlock()
		if gotLen != 4096 {
			t.Fatalf("rests len=%d want 4096", gotLen)
		}
		if _, ok := st.RestOf(Candidate{ProviderID: "p", AccountID: "a_00000", BackendModel: "m"}); ok {
			t.Fatal("expected oldest rest a_00000 to be evicted")
		}
		if _, ok := st.RestOf(Candidate{ProviderID: "p", AccountID: "a_00903", BackendModel: "m"}); ok {
			t.Fatal("expected a_00903 to be evicted")
		}
		if _, ok := st.RestOf(Candidate{ProviderID: "p", AccountID: "a_00904", BackendModel: "m"}); !ok {
			t.Fatal("expected a_00904 to be retained")
		}
		if _, ok := st.RestOf(Candidate{ProviderID: "p", AccountID: "a_04999", BackendModel: "m"}); !ok {
			t.Fatal("expected newest a_04999 to be retained")
		}
	})

	t.Run("zombie compaction under repeated ResetCooldowns", func(t *testing.T) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk, MaxRests: 4096}.withDefaults())
		anchor := Candidate{ProviderID: "p", AccountID: "anchor", BackendModel: "m"}
		st.RestUntil(anchor, modelgateway.ErrorRateLimited, base.Add(24*time.Hour), "quota_window")
		for round := range 20 {
			targets := make([]ResetTarget, 0, 200)
			for i := range 200 {
				acc := fmt.Sprintf("z_%d_%d", round, i)
				c := Candidate{ProviderID: "p", AccountID: acc, BackendModel: "m"}
				st.RestUntil(c, modelgateway.ErrorRateLimited, base.Add(2*time.Hour), "quota_window")
				targets = append(targets, ResetTarget{ProviderID: "p", AccountID: acc, BackendModel: "m"})
			}
			st.ResetCooldowns("g1", targets, false)
		}
		st.RestUntil(Candidate{ProviderID: "p", AccountID: "final", BackendModel: "m"}, modelgateway.ErrorRateLimited, base.Add(time.Hour), "quota_window")
		assertRestHeapInvariants(t, st)
		st.rests.mu.RLock()
		heapLen, mapLen := len(st.rests.heap), len(st.rests.m)
		st.rests.mu.RUnlock()
		if mapLen != 2 || heapLen > 128 {
			t.Fatalf("zombie compaction failed: mapLen=%d heapLen=%d", mapLen, heapLen)
		}
	})

	t.Run("zombie re-fail preserves freshly incremented failure count during eviction", func(t *testing.T) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk, MaxRests: 2}.withDefaults())
		cZ := Candidate{ProviderID: "p", AccountID: "zombie", BackendModel: "m"}
		c1 := Candidate{ProviderID: "p", AccountID: "c1", BackendModel: "m"}
		c2 := Candidate{ProviderID: "p", AccountID: "c2", BackendModel: "m"}

		st.RestUntil(cZ, modelgateway.ErrorRateLimited, base.Add(10*time.Second), "quota_window")
		st.ResetCooldowns("g1", []ResetTarget{{ProviderID: "p", AccountID: "zombie", BackendModel: "m"}}, false)
		st.RestUntil(c1, modelgateway.ErrorRateLimited, base.Add(5*time.Minute), "quota_window")
		st.RestUntil(c2, modelgateway.ErrorRateLimited, base.Add(10*time.Minute), "quota_window")
		r := st.Failed(cZ, modelgateway.ErrorUpstreamHTTP, 0)
		if r.Failures != 1 {
			t.Fatalf("expected Failures=1, got %+v", r)
		}
		st.rests.mu.RLock()
		gotFail := st.rests.failures[cZ.Who()]
		st.rests.mu.RUnlock()
		if gotFail != 1 {
			t.Fatalf("zombie eviction wiped freshly incremented failures[cZ]: got %d, want 1", gotFail)
		}
		assertRestHeapInvariants(t, st)
	})

	t.Run("concurrent race safety at tight cap", func(t *testing.T) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk, MaxRests: 16}.withDefaults())
		cands := prefillCandidates("race", 40)
		specs := make([]CandidateHealthSpec, len(cands))
		for i, c := range cands {
			specs[i] = CandidateHealthSpec{SnapshotIndex: i, Usable: true, ProviderID: c.ProviderID, AccountID: c.AccountID, BackendModel: c.BackendModel, Protocol: wire.Chat}
		}
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 300 {
					c := cands[(id*7+i)%len(cands)]
					switch i % 6 {
					case 0:
						st.Failed(c, modelgateway.ErrorRateLimited, 0)
					case 1:
						st.Failed(c, modelgateway.ErrorUpstreamHTTP, 0)
					case 2:
						st.RestUntil(c, modelgateway.ErrorRateLimited, clk.Now().Add(time.Minute), "quota_window")
					case 3:
						st.Served(c)
					case 4:
						st.ResetCooldowns("g1", []ResetTarget{{ProviderID: c.ProviderID, AccountID: c.AccountID, BackendModel: c.BackendModel}}, false)
					case 5:
						_, _ = st.RestOf(c)
						_ = st.SnapshotCandidates("g1", StrategyOrder, specs[:8])
						clk.advance(5 * time.Second)
					}
				}
			}(g)
		}
		wg.Wait()
		assertRestHeapInvariants(t, st)
	})
}

type linearSinkModel struct {
	m      map[string]uint64
	at     map[string]time.Time
	n      uint64
	maxCap int
}

func newLinearSinkModel(maxCap int) *linearSinkModel {
	return &linearSinkModel{
		m:      map[string]uint64{},
		at:     map[string]time.Time{},
		maxCap: maxCap,
	}
}

func (l *linearSinkModel) sink(who string, now time.Time) {
	if _, exists := l.m[who]; !exists {
		for len(l.m) >= l.maxCap {
			var oldestKey string
			var oldestSeq uint64
			first := true
			for k, seq := range l.m {
				if first || seq < oldestSeq {
					oldestKey, oldestSeq, first = k, seq, false
				}
			}
			if first {
				break
			}
			delete(l.m, oldestKey)
			delete(l.at, oldestKey)
		}
	}
	l.n++
	l.m[who] = l.n
	l.at[who] = now
}

func (l *linearSinkModel) del(who string) {
	delete(l.m, who)
	delete(l.at, who)
}

func assertSinkListInvariants(t *testing.T, k *sinks) {
	t.Helper()
	k.mu.RLock()
	defer k.mu.RUnlock()

	limit := k.cap()
	maxAllowed := max(2*limit+64, 128)
	if k.listLen > maxAllowed {
		t.Fatalf("sink listLen=%d exceeded zombie bound %d (live=%d)", k.listLen, maxAllowed, len(k.m))
	}
	if k.listLen == 0 {
		if k.head != nil || k.tail != nil {
			t.Fatalf("empty sink list has non-nil head=%v tail=%v", k.head, k.tail)
		}
	} else {
		if k.head == nil || k.tail == nil {
			t.Fatalf("non-empty sink list (len=%d) has nil head=%v or tail=%v", k.listLen, k.head, k.tail)
		}
		if k.head.prev != nil || k.tail.next != nil {
			t.Fatalf("sink list boundary links corrupted: head.prev=%v tail.next=%v", k.head.prev, k.tail.next)
		}
	}

	seenNodes := make(map[*sinkNode]struct{}, k.listLen)
	count := 0
	var prev *sinkNode
	var lastLiveSeq uint64
	liveInList := 0
	for node := k.head; node != nil; node = node.next {
		if node.prev != prev {
			t.Fatalf("sink list prev pointer mismatch at step %d", count)
		}
		if _, dup := seenNodes[node]; dup {
			t.Fatalf("cycle detected in sink list at node %q", node.who)
		}
		seenNodes[node] = struct{}{}
		if cur, ok := k.m[node.who]; ok && cur.node == node {
			if cur.n <= lastLiveSeq {
				t.Fatalf("sink list out of ascending seq order: %q seq=%d <= prev=%d", node.who, cur.n, lastLiveSeq)
			}
			lastLiveSeq = cur.n
			liveInList++
		}
		prev = node
		count++
	}
	if prev != k.tail {
		t.Fatalf("sink list forward walk ended at %v, want tail %v", prev, k.tail)
	}
	if count != k.listLen {
		t.Fatalf("sink list walked %d nodes, listLen=%d", count, k.listLen)
	}
	if liveInList != len(k.m) {
		t.Fatalf("sink list contains %d live entries, map has %d", liveInList, len(k.m))
	}
	for who, entry := range k.m {
		if entry.node == nil {
			t.Fatalf("live sink entry %q has nil node", who)
		}
		if entry.node.who != who {
			t.Fatalf("live sink entry %q points to node with who=%q", who, entry.node.who)
		}
		if _, ok := seenNodes[entry.node]; !ok {
			t.Fatalf("live sink entry %q node is not linked in list", who)
		}
	}
}

func TestSinkListDifferentialParity(t *testing.T) {
	for _, capSize := range []int{1, 4, 16} {
		t.Run(fmt.Sprintf("cap_%d", capSize), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(uint64(capSize)*257+13, 77)) //nolint:gosec // deterministic PRNG for differential parity test
			base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
			clk := &fakeClock{now: base}
			st := newState(Options{Clock: clk}.withDefaults())
			st.sunk.maxEntries = capSize
			ref := newLinearSinkModel(capSize)

			keySpace := capSize*3 + 3
			cands := make([]Candidate, keySpace)
			for i := range keySpace {
				cands[i] = Candidate{Member: i, Rank: i, ProviderID: "prv", AccountID: fmt.Sprintf("acc_%02d", i)}
			}

			const ops = 2000
			for step := range ops {
				c := cands[rng.IntN(len(cands))]
				who := c.Who()
				switch rng.IntN(10) {
				case 0, 1, 2, 3, 4, 5:
					clk.advance(time.Millisecond)
					now := clk.Now()
					st.sunk.sink(who, now)
					ref.sink(who, now)
				case 6, 7:
					st.ResetCooldowns("g1", []ResetTarget{{ProviderID: c.ProviderID, AccountID: c.AccountID}}, false)
					ref.del(who)
				case 8:
					subset := slices.Clone(cands[:min(len(cands), 8)])
					got := st.sinkLast(subset)
					var wantUnsunk []Candidate
					type refSC struct {
						c   Candidate
						seq uint64
					}
					var wantSunk []refSC
					for _, sc := range subset {
						if seq := ref.m[sc.Who()]; seq == 0 {
							wantUnsunk = append(wantUnsunk, sc)
						} else {
							wantSunk = append(wantSunk, refSC{c: sc, seq: seq})
						}
					}
					slices.SortStableFunc(wantSunk, func(a, b refSC) int {
						if a.seq < b.seq {
							return -1
						}
						if a.seq > b.seq {
							return 1
						}
						return 0
					})
					want := make([]Candidate, 0, len(subset))
					want = append(want, wantUnsunk...)
					for _, sc := range wantSunk {
						want = append(want, sc.c)
					}
					if !slices.Equal(got, want) {
						t.Fatalf("step %d sinkLast mismatch:\ngot:  %v\nwant: %v", step, whos(got), whos(want))
					}
				case 9:
					specs := make([]CandidateHealthSpec, min(len(cands), 8))
					for i := range specs {
						specs[i] = CandidateHealthSpec{SnapshotIndex: i, Usable: true, ProviderID: cands[i].ProviderID, AccountID: cands[i].AccountID}
					}
					snaps := st.SnapshotCandidates("g1", StrategyOrder, specs)
					for i, sn := range snaps {
						wantSunk := ref.m[cands[i].Who()] > 0
						if sn.Sunk != wantSunk {
							t.Fatalf("step %d snapshot[%d].Sunk=%v want %v", step, i, sn.Sunk, wantSunk)
						}
					}
				}

				assertSinkListInvariants(t, &st.sunk)
				st.sunk.mu.RLock()
				if len(st.sunk.m) != len(ref.m) {
					st.sunk.mu.RUnlock()
					t.Fatalf("step %d sunk map len=%d want %d", step, len(st.sunk.m), len(ref.m))
				}
				for k, wantN := range ref.m {
					got, ok := st.sunk.m[k]
					if !ok || got.n != wantN || !got.at.Equal(ref.at[k]) {
						st.sunk.mu.RUnlock()
						t.Fatalf("step %d sunk[%q] mismatch: got=(%+v,%v) want=(n=%d,at=%v)", step, k, got, ok, wantN, ref.at[k])
					}
				}
				st.sunk.mu.RUnlock()
			}
		})
	}
}

func TestSinkListFullCapResetReinsertAndConcurrency(t *testing.T) {
	base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)

	t.Run("reset then re-sink same key does not get evicted by stale zombie node", func(t *testing.T) {
		st := newState(Options{Clock: fixedClock(base)}.withDefaults())
		st.sunk.maxEntries = 2
		st.sunk.sink("prv/a", base)
		st.ResetCooldowns("g1", []ResetTarget{{ProviderID: "prv", AccountID: "a"}}, false)
		st.sunk.sink("prv/a", base.Add(time.Second))
		st.sunk.sink("prv/b", base.Add(2*time.Second))
		st.sunk.sink("prv/a", base.Add(3*time.Second))
		st.sunk.sink("prv/c", base.Add(4*time.Second))

		assertSinkListInvariants(t, &st.sunk)
		st.sunk.mu.RLock()
		_, hasA := st.sunk.m["prv/a"]
		_, hasB := st.sunk.m["prv/b"]
		_, hasC := st.sunk.m["prv/c"]
		st.sunk.mu.RUnlock()
		if !hasA || hasB || !hasC {
			t.Fatalf("after zombie-evict: hasA=%v hasB=%v hasC=%v, want true/false/true", hasA, hasB, hasC)
		}
	})

	t.Run("full cap 4096 preserves move-to-tail refreshes", func(t *testing.T) {
		st := newState(Options{Clock: fixedClock(base)}.withDefaults())
		for i := range maxSunkEntries {
			st.sunk.sink(fmt.Sprintf("prv/acc_%05d", i), base.Add(time.Duration(i)*time.Millisecond))
		}
		st.sunk.sink("prv/acc_00000", base.Add(time.Hour))
		for i := range 500 {
			st.sunk.sink(fmt.Sprintf("prv/new_%05d", i), base.Add(time.Hour+time.Duration(i+1)*time.Millisecond))
		}
		assertSinkListInvariants(t, &st.sunk)
		st.sunk.mu.RLock()
		_, hasRefreshed := st.sunk.m["prv/acc_00000"]
		_, hasEvicted := st.sunk.m["prv/acc_00001"]
		_, hasKept := st.sunk.m["prv/acc_00501"]
		gotLen := len(st.sunk.m)
		st.sunk.mu.RUnlock()
		if gotLen != maxSunkEntries || !hasRefreshed || hasEvicted || !hasKept {
			t.Fatalf("full cap 4096 check failed: len=%d refreshed=%v evicted=%v kept=%v", gotLen, hasRefreshed, hasEvicted, hasKept)
		}
	})

	t.Run("zombie compaction under repeated ResetCooldowns", func(t *testing.T) {
		st := newState(Options{Clock: fixedClock(base)}.withDefaults())
		st.sunk.sink("prv/anchor", base)
		for round := range 20 {
			targets := make([]ResetTarget, 0, 200)
			for i := range 200 {
				acc := fmt.Sprintf("z_%d_%d", round, i)
				st.sunk.sink("prv/"+acc, base)
				targets = append(targets, ResetTarget{ProviderID: "prv", AccountID: acc})
			}
			st.ResetCooldowns("g1", targets, false)
		}
		st.sunk.sink("prv/final", base)
		assertSinkListInvariants(t, &st.sunk)
		st.sunk.mu.RLock()
		listLen, mapLen := st.sunk.listLen, len(st.sunk.m)
		st.sunk.mu.RUnlock()
		if mapLen != 2 || listLen > 128 {
			t.Fatalf("sink zombie compaction failed: mapLen=%d listLen=%d", mapLen, listLen)
		}
	})

	t.Run("concurrent race safety at tight cap", func(t *testing.T) {
		st := newState(Options{Clock: fixedClock(base)}.withDefaults())
		st.sunk.maxEntries = 16
		cands := prefillCandidates("srace", 40)
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 400 {
					c := cands[(id*11+i)%len(cands)]
					switch i % 4 {
					case 0, 1:
						st.sunk.sink(c.Who(), base.Add(time.Duration(i)*time.Millisecond))
					case 2:
						st.ResetCooldowns("g1", []ResetTarget{{ProviderID: c.ProviderID, AccountID: c.AccountID}}, false)
					case 3:
						_ = st.sinkLast(cands[:12])
					}
				}
			}(g)
		}
		wg.Wait()
		assertSinkListInvariants(t, &st.sunk)
	})
}
