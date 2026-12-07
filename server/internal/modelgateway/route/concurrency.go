// 来源：yetone/magpie internal/gateway/concurrency.go（lanes / take / free / laneMate / grant / drop）与
// internal/provider/concurrency.go（MaxLimit 等上限）@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package route

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	MaxLimit    = 1000
	MaxRPMLimit = 10000
)

// 队满或等待超时不触发账户冷却，仅切换下一候选。

var (
	ErrQueueFull = errors.New("model gateway: account queue full")
	ErrQueueWait = errors.New("model gateway: account queue wait exceeded")
)

type lanes struct {
	mu sync.Mutex
	m  map[string]*lane
}

type lane struct {
	limit int
	busy  int
	queue []chan struct{}
}

// limit==0 不阻塞但仍计入在途并发（释放时由 drop 清理），保证健康视图准确。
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
	ln.grant()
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

func (l *lanes) free(who string, limit int) bool {
	if limit <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	ln := l.m[who]
	return ln == nil || ln.busy < limit && len(ln.queue) == 0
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
			ln.grant()
			l.drop(who, ln)
			l.mu.Unlock()
		})
	}
}

func (ln *lane) grant() {
	for len(ln.queue) > 0 && (ln.limit <= 0 || ln.busy < ln.limit) {
		ln.busy++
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

// cs[i] 满载/达 RPM 时找后方首个立即可用候选让位（每账户仅让一次）；cs[i] 放得下请求时绝不提拔已知过小窗口候选。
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
