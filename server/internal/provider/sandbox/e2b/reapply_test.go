package e2b

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

// TestReapplyTunnelEgress 覆盖确认事项 106：E2B 云上运行中的沙箱先把平台主机名固定到 /etc/hosts，再整体替换为只按 IP 放行平台
// 地址的规则（不列域名）；暂停或不存在时 ErrNoRunningSandbox；自托管（E2B Embed、CubeSandbox）不支持，需要重建；主机名解析
// 不出 IPv4 时不改规则。
func TestReapplyTunnelEgress(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	inst := provider.Instance{ID: "ins_old"}
	platform := []string{"relay.example.com:8443", "198.51.100.4:8446"}

	tgt.Hosting = provider.HostingSelfHosted
	require.ErrorIs(t, d.ReapplyTunnelEgress(ctx, tgt, inst, platform), sandbox.ErrEgressReapplyUnsupported)
	tgt.Hosting = provider.HostingSaaS
	require.ErrorIs(t, d.ReapplyTunnelEgress(ctx, tgt, inst, platform), sandbox.ErrNoRunningSandbox)

	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_old")))
	f.events = nil
	require.NoError(t, d.ReapplyTunnelEgress(ctx, tgt, inst, platform))
	require.Len(t, f.networks, 1)
	sid := f.networks[0].sandbox
	assert.Equal(t, []string{"start:" + sid, "network:" + sid}, f.events, "pin the platform host names before closing DNS")
	last := f.starts[len(f.starts)-1]
	assert.Equal(t, []string{"-c", pinScript, "og-start", "203.0.113.7 relay.example.com"}, last.args)
	assert.Equal(t, map[string]any{"denyOut": []any{"0.0.0.0/0"}, "allowOut": []any{"203.0.113.7", "203.0.113.8", "198.51.100.4"}}, f.networks[0].body)

	starts := len(f.starts)
	require.ErrorContains(t, d.ReapplyTunnelEgress(ctx, tgt, inst, []string{"missing.example.com:8443"}), "has no IPv4 address")
	assert.Len(t, f.networks, 1)
	assert.Len(t, f.starts, starts)

	f.networkFails = true
	require.ErrorContains(t, d.ReapplyTunnelEgress(ctx, tgt, inst, platform), "update the network")

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	require.ErrorIs(t, d.ReapplyTunnelEgress(ctx, tgt, inst, platform), sandbox.ErrNoRunningSandbox)
}
