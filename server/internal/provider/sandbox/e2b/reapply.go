package e2b

import (
	"cmp"
	"context"
	"net/http"
	"net/url"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const pinScript = `if [ "$#" -gt 0 ] && ! grep -q ' # opengent-platform$' /etc/hosts 2>/dev/null; then
  for l in "$@"; do printf '%s # opengent-platform\n' "$l"; done >>/etc/hosts || exit 1
fi`

var _ sandbox.TunnelEgressReapplier = (*Driver)(nil)

// 须先经 envd 固定 /etc/hosts 再按 IP 替换规则（防断连且不列域名触发 8.8.8.8）；仅支持 E2B SaaS。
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
