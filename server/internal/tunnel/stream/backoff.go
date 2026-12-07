package stream

import (
	"math/rand/v2"
	"time"
)

type Backoff struct {
	Initial time.Duration
	Max     time.Duration
	attempt int
}

func DefaultBackoff() Backoff { return Backoff{Initial: time.Second, Max: 30 * time.Second} }

func (b *Backoff) Next() time.Duration {
	d := b.Initial << min(b.attempt, 30)
	if d <= 0 || d > b.Max {
		d = b.Max
	}
	b.attempt++
	half := d / 2
	return half + rand.N(half+1) //nolint:gosec // 抖动不需要密码学随机数
}

func (b *Backoff) Reset() { b.attempt = 0 }
