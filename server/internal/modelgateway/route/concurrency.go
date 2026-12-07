// 来源：yetone/magpie internal/gateway/concurrency.go（lanes / take / free / laneMate / grant / drop）与
// internal/provider/concurrency.go（MaxLimit 等上限）@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。
// OpenGent 改动：lanes 从 Server 字段移到租户 State；上限来自 Host 注入的 Limits（上游读 providers.json 的
// MaxConcurrency / AccountConcurrency / QueueLimit / QueueWait）；去掉本机 /concurrency 管理接口与按插件读取的上限；
// 被拒绝的错误不带账户名称与数量（不进入写给客户端的文案）。

package route

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	// MaxLimit 是每个账户同时请求数上限的最大取值。
	MaxLimit = 1000
	// MaxRPMLimit 是每个账户每分钟请求数上限的最大取值。
	MaxRPMLimit = 10000
)

// An account's MaxConcurrency is how many requests may be out at the vendor at once on it. One more waits in
// its queue, in the order it came, and is sent when one out is done: its reply read to the end, or the client
// gone. A request whose client goes away while it waits leaves the queue and is never sent. Waiting is not
// failing: the account it waits for doesn't rest. A full queue, or a wait as long as it may, turns the request
// away from that account (ErrQueueFull / ErrQueueWait): the next candidate is tried, and the account rests
// nobody.

var (
	// ErrQueueFull 表示账户的同时请求数与排队人数均已达到上限。
	ErrQueueFull = errors.New("model gateway: account queue full")
	// ErrQueueWait 表示等待账户并发空位已达到排队时限。
	ErrQueueWait = errors.New("model gateway: account queue wait exceeded")
)

type lanes struct {
	mu sync.Mutex
	m  map[string]*lane
}

// lane is one account's: how many are out, and who waits, first first.
type lane struct {
	limit int
	busy  int
	queue []chan struct{}
}

// take waits for one of who's limit slots, in turn, with at most queue waiting (0: no bound) for at most wait
// (0: as long as it takes). It answers the release, to call once the request is done with the vendor;
// ErrQueueFull, ErrQueueWait, or ctx's error when it ended first, with no slot taken. A limit of 0 never waits
// or rejects, while still tracking active inflight requests (cleaned up on release via drop) so health views
// report live concurrency accurately (D-125).
func (l *lanes) take(ctx context.Context, who string, limit, queue int, wait time.Duration) (release func(), err error) {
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
		// the limit was lifted: whoever waits goes now
		ln.limit = 0
		ln.grant()
		ln.busy++
		l.mu.Unlock()
		return l.releaser(who, ln), nil
	}
	if ln == nil {
		ln = &lane{}
		l.m[who] = ln
	}
	ln.limit = limit
	ln.grant() // a limit raised lets more of those waiting go
	if ln.busy < limit && len(ln.queue) == 0 {
		ln.busy++
		l.mu.Unlock()
		return l.releaser(who, ln), nil
	}
	if queue > 0 && len(ln.queue) >= queue {
		l.mu.Unlock()
		return nil, ErrQueueFull
	}
	ch := make(chan struct{})
	ln.queue = append(ln.queue, ch)
	l.mu.Unlock()
	var timeout <-chan time.Time
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		timeout = t.C
	}
	select {
	case <-ch:
		return l.releaser(who, ln), nil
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
			l.drop(who, ln)
			return nil, err
		}
	}
	// granted as it gave up: the slot is given on to the next
	ln.busy--
	ln.grant()
	l.drop(who, ln)
	return nil, err
}

// free says whether a request for who would be sent at once: no limit, or a slot free and nobody waiting.
func (l *lanes) free(who string, limit int) bool {
	if limit <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	ln := l.m[who]
	return ln == nil || ln.busy < limit && len(ln.queue) == 0
}

// busy is how many of who's requests are out now.
func (l *lanes) busy(who string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ln := l.m[who]; ln != nil {
		return ln.busy
	}
	return 0
}

// releaser gives the slot back, once however often it is called.
func (l *lanes) releaser(who string, ln *lane) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			ln.busy--
			ln.grant()
			l.drop(who, ln)
			l.mu.Unlock()
		})
	}
}

// grant lets those first in the queue go while there is room.
func (ln *lane) grant() {
	for len(ln.queue) > 0 && (ln.limit <= 0 || ln.busy < ln.limit) {
		ln.busy++
		close(ln.queue[0])
		ln.queue = ln.queue[1:]
	}
}

// drop forgets a lane nobody holds or waits on.
func (l *lanes) drop(who string, ln *lane) {
	if ln.busy <= 0 && len(ln.queue) == 0 && l.m[who] == ln {
		delete(l.m, who)
	}
}

// ready is whether c's request would go at once: a slot free in its lane, and room in its minute.
func (s *State) ready(c Candidate) bool {
	return s.lanes.free(c.Who(), c.Limits.MaxConcurrency) && s.rpms.free(c.Who(), c.Limits.MaxRPM, s.now())
}

// laneMate is where, after i, the first candidate is whose request would go at once, when cs[i]'s account is
// full or has sent its MaxRPM in the last minute; -1 when it isn't, gave way once already, or none would.
// A full one gives way first: the group spreads its requests over members with room before any waits.
// When cs[i] fits reqTokens, laneMate never promotes a known-too-small candidate (ContextTokens < reqTokens) ahead of it.
func (s *State) laneMate(cs []Candidate, i int, gave map[string]bool, reqTokens int64) int {
	who := cs[i].Who()
	if gave[who] || s.ready(cs[i]) {
		return -1
	}
	curFits := reqTokens <= 0 || cs[i].ContextTokens <= 0 || cs[i].ContextTokens >= reqTokens
	for j := i + 1; j < len(cs); j++ {
		if cs[j].Who() != who && s.ready(cs[j]) {
			if curFits && cs[j].ContextTokens > 0 && cs[j].ContextTokens < reqTokens {
				continue
			}
			return j
		}
	}
	return -1
}

// acquire takes a slot of c's account and its place in the minute, waiting as Options allow. The release
// gives the slot back (the minute's place is spent once the request goes).
func (s *State) acquire(ctx context.Context, c Candidate) (func(), error) {
	release, err := s.lanes.take(ctx, c.Who(), min(c.Limits.MaxConcurrency, MaxLimit), s.opt.QueueLimit, s.opt.QueueWait)
	if err != nil {
		return nil, err
	}
	if err := s.rpms.wait(ctx, c.Who(), min(c.Limits.MaxRPM, MaxRPMLimit), s.opt.RPMWait, s.opt.Clock); err != nil {
		release()
		return nil, err
	}
	return release, nil
}
