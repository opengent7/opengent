package e2b

import (
	"context"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
)

var (
	_ sandbox.TunnelEgressReapplier      = (*Driver)(nil)
	_ sandbox.TargetEgressReapplyChecker = (*Driver)(nil)
)

func (d *Driver) SupportsTunnelEgressReapply(t sandbox.Target) bool {
	return t.Hosting == provider.HostingSaaS
}

// 须先经 envd 固定 /etc/hosts 再按 IP 替换规则（防断连且不列域名触发 8.8.8.8）；仅支持 E2B SaaS。
func (d *Driver) ReapplyTunnelEgress(ctx context.Context, t sandbox.Target, inst provider.Instance, platform []string) error {
	if t.Hosting != provider.HostingSaaS {
		return sandbox.ErrEgressReapplyUnsupported
	}
	w := d.wire()
	s, err := w.Find(ctx, t, inst.ID)
	if err != nil {
		return err
	}
	if s == nil || s.State != "running" {
		return sandbox.ErrNoRunningSandbox
	}
	if len(platform) == 0 {
		platform = d.Allow
	}
	eg, err := w.PlatformEgress(ctx, platform)
	if err != nil {
		return err
	}
	// connect 对运行中的沙箱只延长剩余时长，返回 envd 令牌。
	sess, err := w.Connect(ctx, t, s.SandboxID)
	if err != nil {
		return err
	}
	if len(eg.Pins) > 0 {
		if err := w.RunScript(ctx, t, sess, e2bwire.PinScript, map[string]string{}, eg.Pins, e2bwire.RouteHeader); err != nil {
			return err
		}
	}
	return d.updateNetwork(ctx, t, sess.SandboxID, eg.Allow, nil)
}
