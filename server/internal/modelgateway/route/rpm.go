// 来源：yetone/magpie internal/gateway/rpm.go（rpms / reserve / giveBack / wait / free / errRPM）@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见
// ../LICENSE.magpie）。

package route

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

const (
	rpmWindow = time.Minute
	rpmSlack  = time.Second
	rpmSpan   = rpmWindow + rpmSlack
)

type RPMError struct {
	After time.Duration
}

func (e *RPMError) Error() string {
	return fmt.Sprintf("model gateway: account requests per minute exhausted, next in %.0fs", math.Ceil(e.After.Seconds()))
}

type rpms struct {
	mu                     sync.Mutex
	m                      map[string][]time.Time
	gen                    atomic.Uint64
	onBeforeRPMTimerAccept func()
}

func firstAfter(ts []time.Time, target time.Time) int {
	idx, _ := slices.BinarySearchFunc(ts, target, func(at, t time.Time) int {
		if at.After(t) {
			return 1
		}
		return -1
	})
	return idx
}

func countRPMWindow(ts []time.Time, cutoff, now time.Time) int {
	n := len(ts)
	if n == 0 || !now.After(cutoff) {
		return 0
	}
	if !ts[n-1].After(cutoff) || ts[0].After(now) {
		return 0
	}
	lo := 0
	if !ts[0].After(cutoff) {
		lo = firstAfter(ts, cutoff)
		if lo >= n {
			return 0
		}
	}
	if !ts[n-1].After(now) {
		return n - lo
	}
	return firstAfter(ts[lo:], now)
}

func (l *rpms) prune(who string, now time.Time) []time.Time {
	ts := l.m[who]
	if len(ts) == 0 {
		if ts != nil {
			delete(l.m, who)
			l.gen.Add(1)
		}
		return nil
	}
	cutoff := now.Add(-rpmSpan)
	if ts[0].After(cutoff) {
		return ts
	}
	if !ts[len(ts)-1].After(cutoff) {
		delete(l.m, who)
		l.gen.Add(1)
		return nil
	}
	i := firstAfter(ts, cutoff)
	ts = ts[i:]
	if len(ts) == 0 {
		delete(l.m, who)
		l.gen.Add(1)
		return nil
	}
	l.m[who] = ts
	l.gen.Add(1)
	return ts
}

func (l *rpms) reserve(who string, limit int, longest time.Duration, now time.Time) (time.Time, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = map[string][]time.Time{}
	}
	ts := l.prune(who, now)
	at := now
	if len(ts) >= limit {
		at = ts[len(ts)-limit].Add(rpmSpan)
	}
	if d := at.Sub(now); longest > 0 && d > longest {
		return time.Time{}, &RPMError{After: d}
	}
	if len(ts) == 0 || !at.Before(ts[len(ts)-1]) {
		ts = append(ts, at)
	} else {
		idx, _ := slices.BinarySearchFunc(ts, at, time.Time.Compare)
		ts = slices.Insert(ts, idx, at)
	}
	l.m[who] = ts
	l.gen.Add(1)
	return at, nil
}

func (l *rpms) giveBack(who string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ts := l.m[who]
	n := len(ts)
	if n == 0 {
		delete(l.m, who)
		return
	}
	idx := -1
	if ts[n-1].Equal(at) {
		idx = n - 1
	} else if i := firstAfter(ts, at) - 1; i >= 0 && ts[i].Equal(at) {
		idx = i
	}
	if idx >= 0 {
		copy(ts[idx:], ts[idx+1:])
		ts[n-1] = time.Time{}
		ts = ts[:n-1]
		if len(ts) == 0 {
			delete(l.m, who)
		} else {
			l.m[who] = ts
		}
		l.gen.Add(1)
	}
}

func (l *rpms) wait(ctx context.Context, who string, limit int, longest time.Duration, clk clock.Clock) error {
	if limit <= 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	at, err := l.reserve(who, limit, longest, clk.Now())
	if err != nil {
		return err
	}
	d := at.Sub(clk.Now())
	if d <= 0 {
		if err := ctx.Err(); err != nil {
			l.giveBack(who, at)
			return err
		}
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		if l.onBeforeRPMTimerAccept != nil {
			l.onBeforeRPMTimerAccept()
		}
		if err := ctx.Err(); err != nil {
			l.giveBack(who, at)
			return err
		}
		return nil
	case <-ctx.Done():
		l.giveBack(who, at)
		return ctx.Err()
	}
}

func countActiveRPM(ts []time.Time, cutoff time.Time) int {
	n := len(ts)
	if n == 0 || !ts[n-1].After(cutoff) {
		return 0
	}
	if ts[0].After(cutoff) {
		return n
	}
	return n - firstAfter(ts, cutoff)
}

func (l *rpms) pruneByKeyLocked(key []byte, cutoff time.Time) ([]time.Time, bool) {
	ts, ok := l.m[string(key)]
	if !ok {
		return nil, false
	}
	if len(ts) == 0 {
		delete(l.m, string(key))
		return nil, true
	}
	if ts[0].After(cutoff) {
		return ts, false
	}
	if !ts[len(ts)-1].After(cutoff) {
		delete(l.m, string(key))
		return nil, true
	}
	i := firstAfter(ts, cutoff)
	ts = ts[i:]
	if len(ts) == 0 {
		delete(l.m, string(key))
		return nil, true
	}
	l.m[string(key)] = ts
	return ts, true
}

func (l *rpms) free(who string, limit int, now time.Time) bool {
	if limit <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		return true
	}
	return len(l.prune(who, now)) < limit
}

func (l *rpms) freeCandidate(c Candidate, now time.Time) bool {
	limit := c.Limits.MaxRPM
	if limit <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.m) == 0 {
		return true
	}
	var keyBuf [128]byte
	ts, pruned := l.pruneByKeyLocked(appendWho(keyBuf[:0], c), now.Add(-rpmSpan))
	if pruned {
		l.gen.Add(1)
	}
	return len(ts) < limit
}

func (l *rpms) markBusy(cs []Candidate, start int, state []uint8, now time.Time) (uint64, time.Time, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	gen := l.gen.Load()
	if len(l.m) == 0 {
		return gen, time.Time{}, 0
	}
	cutoff := now.Add(-rpmSpan)
	var keyBuf [128]byte
	var earliestExpiry time.Time
	expiredCount := 0
	for i := start; i < len(cs); i++ {
		if state[i]&candReady == 0 {
			continue
		}
		limit := cs[i].Limits.MaxRPM
		if limit <= 0 {
			continue
		}
		ts := l.m[string(appendWho(keyBuf[:0], cs[i]))]
		active := countActiveRPM(ts, cutoff)
		if len(ts) > active {
			state[i] |= candRPMExpired
			expiredCount++
		}
		if active > 0 {
			expAt := ts[len(ts)-active].Add(rpmSpan)
			if earliestExpiry.IsZero() || expAt.Before(earliestExpiry) {
				earliestExpiry = expAt
			}
		}
		if active >= limit {
			state[i] &^= candReady
		}
	}
	return gen, earliestExpiry, expiredCount
}

func (l *rpms) pruneVisitedExpired(cs []Candidate, i, stop int, state []uint8, snapNow time.Time) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.m) == 0 {
		cleared := 0
		if state[i]&candRPMExpired != 0 {
			state[i] &^= candRPMExpired
			cleared++
		}
		for k := i + 1; k <= stop; k++ {
			if state[k]&candRPMExpired != 0 && !sameWho(cs[k], cs[i]) {
				state[k] &^= candRPMExpired
				cleared++
			}
		}
		return cleared, false
	}
	cutoff := snapNow.Add(-rpmSpan)
	var keyBuf [128]byte
	cleared := 0
	anyPruned := false
	if state[i]&candRPMExpired != 0 {
		if _, pruned := l.pruneByKeyLocked(appendWho(keyBuf[:0], cs[i]), cutoff); pruned {
			anyPruned = true
		}
		state[i] &^= candRPMExpired
		cleared++
	}
	for k := i + 1; k <= stop; k++ {
		if state[k]&candRPMExpired != 0 && !sameWho(cs[k], cs[i]) {
			if _, pruned := l.pruneByKeyLocked(appendWho(keyBuf[:0], cs[k]), cutoff); pruned {
				anyPruned = true
			}
			state[k] &^= candRPMExpired
			cleared++
		}
	}
	if anyPruned {
		l.gen.Add(1)
	}
	return cleared, anyPruned
}
