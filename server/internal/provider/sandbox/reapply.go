package sandbox

import (
	"context"
	"errors"

	"github.com/opengent7/opengent/server/internal/provider"
)

type TunnelEgressReapplier interface {
	ReapplyTunnelEgress(ctx context.Context, t Target, inst provider.Instance, platform []string) error
}

type TargetEgressReapplyChecker interface {
	SupportsTunnelEgressReapply(t Target) bool
}

var ErrEgressReapplyUnsupported = errors.New("the sandbox platform cannot update the egress rules of an existing sandbox; rebuild the instance")
