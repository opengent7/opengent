// Package clocktest 提供测试用的可控时钟。
package clocktest

import (
	"sync"
	"time"
)

// Fake 是可手动推进的时钟，并发安全。
type Fake struct {
	mu  sync.Mutex
	now time.Time
}

// New 返回停在 t 的时钟。
func New(t time.Time) *Fake { return &Fake{now: t.UTC()} }

// Now 返回当前设定的时间。
func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// Advance 把时钟向前推进 d。
func (f *Fake) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}
