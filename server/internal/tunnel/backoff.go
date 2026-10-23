package tunnel

import tunnelstream "github.com/opengent7/opengent/server/internal/tunnel/stream"

// Backoff 是带抖动的指数退避（实现见 tunnel/stream，节点隧道与公网中继共用）。
type Backoff = tunnelstream.Backoff

// DefaultBackoff 返回默认退避参数：1 秒起、每次翻倍、上限 30 秒。
func DefaultBackoff() Backoff { return tunnelstream.DefaultBackoff() }
