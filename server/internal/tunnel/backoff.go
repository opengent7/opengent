package tunnel

import (
	"math/rand/v2"
	"time"
)

// Backoff 是带抖动的指数退避。默认 1 秒起、每次翻倍、上限 30 秒：平台恢复后节点最迟约 30 秒重连，
// 满足"断线后 2 分钟内恢复"（M1a 任务 B1）；抖动避免大量节点在平台重启后同时重连。
type Backoff struct {
	Initial time.Duration
	Max     time.Duration
	attempt int
}

// DefaultBackoff 返回默认退避参数。
func DefaultBackoff() Backoff { return Backoff{Initial: time.Second, Max: 30 * time.Second} }

// Next 返回下一次重试前的等待时间，取值在 [d/2, d]，d = min(Max, Initial·2^attempt)。
func (b *Backoff) Next() time.Duration {
	d := b.Initial << min(b.attempt, 30)
	if d <= 0 || d > b.Max {
		d = b.Max
	}
	b.attempt++
	half := d / 2
	return half + rand.N(half+1) //nolint:gosec // 抖动不需要密码学随机数
}

// Reset 在连接成功后重置退避。
func (b *Backoff) Reset() { b.attempt = 0 }
