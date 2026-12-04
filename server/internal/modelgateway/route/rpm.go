// 来源：yetone/magpie internal/gateway/rpm.go（rpms / reserve / giveBack / wait / free / errRPM）@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见
// ../LICENSE.magpie）。
// OpenGent 改动：rpms 从 Server 字段移到租户 State；time.Now 改为注入的时钟（等待本身仍用计时器）；上限来自 Host 注入的
// Limits；去掉 rpmTicket / rpmTransport（上游给同一次尝试的每个附带请求计数，这里每次尝试只发一个上游请求，在尝试前计数）
// 与包级 rpmWindow / rpmLongest 变量；RPMError 的文案不带账户。

package route

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

// An account's MaxRPM is how many requests it sends the vendor in any 60 seconds. Every try counts. One more
// waits until the oldest of the minute is a minute old, in the order they came, and never longer than the
// state's RPMWait; one that would wait longer is turned away at once (RPMError, with when it could go), and
// the next candidate is tried. One whose client goes away while it waits gives its place back.
//
// The count is kept as each request's time to go, past and to come: room is there when fewer than the limit
// fall in the last minute, and else the next goes a minute after the limit-th from the end.

const (
	rpmWindow = time.Minute
	// rpmSlack is added to the window: a request is counted when it starts to go, but the vendor counts it
	// when it arrives, a dial and TLS handshake later.
	rpmSlack = time.Second
	rpmSpan  = rpmWindow + rpmSlack
)

// RPMError 表示账户的每分钟请求数已满，等待空位超过上限；After 是还要多久才有空位。
type RPMError struct {
	After time.Duration
}

// Error 描述等待时长，不包含账户标识或凭据。
func (e *RPMError) Error() string {
	return fmt.Sprintf("model gateway: account requests per minute exhausted, next in %.0fs", math.Ceil(e.After.Seconds()))
}

type rpms struct {
	mu sync.Mutex
	m  map[string][]time.Time
}

// prune drops who's times a minute (and rpmSlack) old or older, at now.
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

// reserve takes who's next time to go, at most longest from now (0: no bound).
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
	l.m[who] = append(ts, at)
	return at, nil
}

// giveBack takes back a time to go that wasn't used, its client gone.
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

// wait waits for room in who's minute and counts the request in it: an *RPMError, with nothing counted, when
// the wait would be longer than longest, or ctx's error when ctx ended first, its time given back. A limit of
// 0 counts nothing.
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

// free says whether a request for who would go at once: no limit, or room in its minute.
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
