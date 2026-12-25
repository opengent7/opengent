package e2b

import (
	"context"
	"errors"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
)

var (
	_ sandbox.CheckedTunnelEgressReapplier = (*Driver)(nil)
	_ sandbox.PlatformPinRefresher         = (*Driver)(nil)
	_ sandbox.TargetEgressReapplyChecker   = (*Driver)(nil)
)

func (d *Driver) SupportsTunnelEgressReapply(t sandbox.Target) bool {
	return t.Hosting == provider.HostingSaaS
}

func (d *Driver) ReapplyTunnelEgress(ctx context.Context, t sandbox.Target, inst provider.Instance, platform []string) error {
	return d.ReapplyTunnelEgressChecked(ctx, t, inst, platform, context.Context.Err)
}

// external: E2B can reuse a sandbox ID with a different startedAt after resume.
func (d *Driver) ReapplyTunnelEgressChecked(ctx context.Context, t sandbox.Target, inst provider.Instance, platform []string, check func(context.Context) error) error {
	if t.EgressMode != "" && t.EgressMode != provider.EgressTunnel {
		return sandbox.ErrEgressReapplyUnsupported
	}
	return d.reapplyChecked(ctx, t, inst, platform, check)
}

func (d *Driver) RefreshPlatformPins(ctx context.Context, t sandbox.Target, inst provider.Instance, platform []string, check func(context.Context) error) error {
	if t.EgressMode != provider.EgressPlatform {
		return sandbox.ErrEgressReapplyUnsupported
	}
	return d.reapplyChecked(ctx, t, inst, platform, check)
}

func (d *Driver) reapplyChecked(ctx context.Context, t sandbox.Target, inst provider.Instance, platform []string, check func(context.Context) error) error {
	if t.Hosting != provider.HostingSaaS {
		return sandbox.ErrEgressReapplyUnsupported
	}
	w := d.wire()
	s, err := w.FindInstance(ctx, t, inst)
	if err != nil {
		return err
	}
	if s == nil || s.State != "running" {
		return sandbox.ErrNoRunningSandbox
	}
	if s.StartedAt.IsZero() {
		return errors.New("sandbox run cannot be verified during egress reapply")
	}
	if len(platform) == 0 {
		platform = d.Allow
	}
	eg, err := w.PlatformEgress(ctx, platform)
	if err != nil {
		return err
	}
	verifyRun := func() error {
		if err := check(ctx); err != nil {
			return err
		}
		current, err := w.FindInstance(ctx, t, inst)
		if err != nil {
			return err
		}
		if current == nil || current.State != "running" {
			return sandbox.ErrNoRunningSandbox
		}
		if current.SandboxID != s.SandboxID || !current.StartedAt.Equal(s.StartedAt) {
			return errors.New("sandbox run changed during egress reapply")
		}
		return check(ctx)
	}
	if err := verifyRun(); err != nil {
		return err
	}
	sess, err := w.Connect(ctx, t, s.SandboxID)
	if err != nil {
		return err
	}
	if err := verifyRun(); err != nil {
		return err
	}
	if err := w.RunScript(ctx, t, sess, e2bwire.PinScript, map[string]string{}, eg.Pins); err != nil {
		return err
	}
	if err := verifyRun(); err != nil {
		return err
	}
	if t.EgressMode == provider.EgressPlatform {
		return nil
	}
	if err := d.updateNetwork(ctx, t, sess.SandboxID, eg.Allow, nil); err != nil {
		return err
	}
	return verifyRun()
}
