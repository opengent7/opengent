// 来源：yetone/magpie internal/gateway/rpm.go（rpms / reserve / giveBack / wait / free / errRPM）@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见
// ../LICENSE.magpie）。

package route

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

// MaxRPM tracks request send times in a 60s sliding window; canceled waiters return their reserved slot.

const (
	rpmWindow = time.Minute
	// Covers dial/TLS delay between local count and upstream arrival.
	rpmSlack = time.Second
	rpmSpan  = rpmWindow + rpmSlack
)

type RPMError struct {
	After time.Duration
}

func (e *RPMError) Error() string {
	return fmt.Sprintf("model gateway: account requests per minute exhausted, next in %.0fs", math.Ceil(e.After.Seconds()))
}

type rpms struct {
	mu sync.Mutex
	m  map[string][]time.Time
}

func (l *rpms) prune(who string, now time.Time) []time.Time {
	ts := l.m[who]
	i := 0
	for i < len(ts) && !ts[i].After(now.Add(-rpmSpan)) {
		i++
	}
	ts = ts[i:]
	if len(ts) == 0 {
		delete(l.m, who)
		return nil
	}
	l.m[who] = ts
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
		idx, _ := slices.BinarySearchFunc(ts, at, func(a, b time.Time) int {
			return a.Compare(b)
		})
		ts = slices.Insert(ts, idx, at)
	}
	l.m[who] = ts
	return at, nil
}

func (l *rpms) giveBack(who string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ts := l.m[who]
	for i := len(ts) - 1; i >= 0; i-- {
		if ts[i].Equal(at) {
			l.m[who] = append(ts[:i:i], ts[i+1:]...)
			break
		}
	}
	if len(l.m[who]) == 0 {
		delete(l.m, who)
	}
}

func (l *rpms) wait(ctx context.Context, who string, limit int, longest time.Duration, clk clock.Clock) error {
	if limit <= 0 {
		return nil
	}
	at, err := l.reserve(who, limit, longest, clk.Now())
	if err != nil {
		return err
	}
	d := at.Sub(clk.Now())
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		l.giveBack(who, at)
		return ctx.Err()
	}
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
