package e2b

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
)

func TestReapplyTunnelEgress(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	inst := provider.Instance{ID: "ins_old", TenantID: "tnt_1"}
	platform := []string{"relay.example.com:8443", "198.51.100.4:8446"}

	tgt.Hosting = provider.HostingSelfHosted
	assert.False(t, d.SupportsTunnelEgressReapply(tgt))
	require.ErrorIs(t, d.ReapplyTunnelEgress(ctx, tgt, inst, platform), sandbox.ErrEgressReapplyUnsupported)
	tgt.Hosting = provider.HostingSaaS
	assert.True(t, d.SupportsTunnelEgressReapply(tgt))
	require.ErrorIs(t, d.ReapplyTunnelEgress(ctx, tgt, inst, platform), sandbox.ErrNoRunningSandbox)

	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_old")))
	f.events = nil
	require.NoError(t, d.ReapplyTunnelEgress(ctx, tgt, inst, platform))
	require.Len(t, f.networks, 1)
	sid := f.networks[0].sandbox
	assert.Equal(t, []string{"start:" + sid, "network:" + sid}, f.events, "pin the platform host names before closing DNS")
	last := f.starts[len(f.starts)-1]
	assert.Equal(t, []string{"-c", e2bwire.PinScript, "og-start", "203.0.113.7 relay.example.com"}, last.args)
	assert.Equal(t, map[string]any{"denyOut": []any{"0.0.0.0/0"}, "allowOut": []any{"203.0.113.7", "203.0.113.8", "198.51.100.4"}}, f.networks[0].body)

	f.events = nil
	require.NoError(t, d.ReapplyTunnelEgress(ctx, tgt, inst, []string{"198.51.100.4:8446"}))
	assert.Equal(t, []string{"start:" + sid, "network:" + sid}, f.events)
	last = f.starts[len(f.starts)-1]
	assert.Equal(t, []string{"-c", e2bwire.PinScript, "og-start"}, last.args)

	starts := len(f.starts)
	require.ErrorContains(t, d.ReapplyTunnelEgress(ctx, tgt, inst, []string{"missing.example.com:8443"}), "has no IPv4 address")
	assert.Len(t, f.networks, 2)
	assert.Len(t, f.starts, starts)

	f.networkFails = true
	require.ErrorContains(t, d.ReapplyTunnelEgress(ctx, tgt, inst, platform), "update the network")

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	require.ErrorIs(t, d.ReapplyTunnelEgress(ctx, tgt, inst, platform), sandbox.ErrNoRunningSandbox)
}

func TestReapplyTunnelEgressRejectsReplacedRun(t *testing.T) {
	f, d, tgt, _ := setup(t)
	tgt.Hosting = provider.HostingSaaS
	inst := provider.Instance{ID: "ins_old", TenantID: "tnt_1"}
	require.NoError(t, d.Ensure(t.Context(), tgt, ensureReq(inst.ID)))
	f.events = nil
	d.Resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
		f.mu.Lock()
		for _, sb := range f.sandboxes {
			sb.started = sb.started.Add(time.Hour)
		}
		f.mu.Unlock()
		return fakeResolve(ctx, host)
	}
	err := d.ReapplyTunnelEgress(t.Context(), tgt, inst, []string{"relay.example.com:8443"})
	require.Error(t, err)
	require.Empty(t, f.events)
}

func TestReapplyTunnelEgressFencesPinAndNetwork(t *testing.T) {
	for _, tc := range []struct {
		name     string
		afterPin bool
	}{{"before-pin", false}, {"before-network", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f, d, target, _ := setup(t)
			target.Hosting = provider.HostingSaaS
			inst := provider.Instance{ID: "ins_old", TenantID: "tnt_1"}
			require.NoError(t, d.Ensure(t.Context(), target, ensureReq(inst.ID)))
			f.events = nil
			guard := func(_ context.Context) error {
				f.mu.Lock()
				defer f.mu.Unlock()
				if !tc.afterPin || len(f.events) > 0 {
					return context.Canceled
				}
				return nil
			}
			err := d.ReapplyTunnelEgressChecked(t.Context(), target, inst, []string{"relay.example.com:8443"}, guard)
			require.ErrorIs(t, err, context.Canceled)
			require.Empty(t, f.networks)
			if tc.afterPin {
				require.Len(t, f.events, 1)
			} else {
				require.Empty(t, f.events)
			}
		})
	}
}

func TestReapplyPlatformPinsPreservesNativeNetwork(t *testing.T) {
	f, d, target, _ := setup(t)
	target.Hosting = provider.HostingSaaS
	inst := provider.Instance{ID: "ins_old", TenantID: "tnt_1"}
	require.NoError(t, d.Ensure(t.Context(), target, ensureReq(inst.ID)))
	target.EgressMode = provider.EgressPlatform
	f.events = nil
	addrs := []string{"relay.example.com:8443"}
	require.ErrorIs(t, d.ReapplyTunnelEgress(t.Context(), target, inst, addrs), sandbox.ErrEgressReapplyUnsupported)
	require.NoError(t, d.RefreshPlatformPins(t.Context(), target, inst, addrs, context.Context.Err))
	require.Len(t, f.events, 1)
	require.Empty(t, f.networks)
	require.Contains(t, f.starts[len(f.starts)-1].args, "203.0.113.7 relay.example.com")
}
