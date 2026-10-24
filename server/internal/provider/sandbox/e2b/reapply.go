package e2b

import (
	"cmp"
	"context"
	"net/http"
	"net/url"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

// pinScript 把平台主机名的固定解析（位置参数，"IP 主机名"）追加到沙箱的 /etc/hosts：只在还没有带标记的行时追加。
const pinScript = `if [ "$#" -gt 0 ] && ! grep -q ' # opengent-platform$' /etc/hosts 2>/dev/null; then
  for l in "$@"; do printf '%s # opengent-platform\n' "$l"; done >>/etc/hosts || exit 1
fi`

var _ sandbox.TunnelEgressReapplier = (*Driver)(nil)

// ReapplyTunnelEgress 实现 sandbox.TunnelEgressReapplier（确认事项 106）：把运行中沙箱的出站规则整体替换为 tunnel 方式的
// 当前规则——默认拒绝，只按 IP 放行平台地址，不列任何域名（M7-1 修复后的规则；列出域名时 E2B 放开 8.8.8.8）。修复前创建的
// 沙箱靠公共 DNS 解析平台主机名，所以先经 envd 把平台主机名固定到 /etc/hosts（与创建时相同，已有时不改），再
// PUT /sandboxes/{id}/network；固定失败时不改规则（否则实例重连时解析不了平台地址）。
// 只用于 E2B 云（hosting=saas）：E2B Embed、CubeSandbox 是否实现该接口未核实，返回 sandbox.ErrEgressReapplyUnsupported
// （需要重建）。沙箱已暂停或不存在时返回 sandbox.ErrNoRunningSandbox。
func (d *Driver) ReapplyTunnelEgress(ctx context.Context, t sandbox.Target, inst provider.Instance, platform []string) error {
	if t.Hosting != provider.HostingSaaS {
		return sandbox.ErrEgressReapplyUnsupported
	}
	s, err := d.find(ctx, t, inst.ID)
	if err != nil {
		return err
	}
	if s == nil || s.State != "running" {
		return sandbox.ErrNoRunningSandbox
	}
	if len(platform) == 0 {
		platform = d.Allow
	}
	eg, err := d.platformEgress(ctx, platform)
	if err != nil {
		return err
	}
	// connect 对运行中的沙箱只延长剩余时长，返回 envd 令牌。
	var sess session
	if err := d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.SandboxID)+"/connect", map[string]any{"timeout": d.ttlSeconds()}, &sess); err != nil {
		return err
	}
	sess.SandboxID = cmp.Or(sess.SandboxID, s.SandboxID)
	if len(eg.pins) > 0 {
		if err := d.runScript(ctx, t, sess, pinScript, map[string]string{}, eg.pins); err != nil {
			return err
		}
	}
	return d.updateNetwork(ctx, t, sess.SandboxID, eg.allow, nil)
}
