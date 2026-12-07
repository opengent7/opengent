package sandbox

import (
	"context"
	"errors"

	"github.com/opengent7/opengent/server/internal/provider"
)

// 原地重下发 tunnel 仅 IP 规则以修复旧沙箱（不受 egress=platform 开关限制）。
type TunnelEgressReapplier interface {
	ReapplyTunnelEgress(ctx context.Context, t Target, inst provider.Instance, platform []string) error
}

var ErrEgressReapplyUnsupported = errors.New("the sandbox platform cannot update the egress rules of an existing sandbox; rebuild the instance")
