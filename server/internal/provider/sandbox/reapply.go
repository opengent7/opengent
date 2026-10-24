package sandbox

import (
	"context"
	"errors"

	"github.com/opengent7/opengent/server/internal/provider"
)

// TunnelEgressReapplier 由能把 tunnel 方式的出站规则（只放行平台地址）重新下发到已有沙箱的驱动实现（D-084，确认事项 106）：
// tunnel 方式的规则在沙箱创建时确定、恢复时不重新下发，修复前创建的沙箱仍带旧规则（E2B 修复前按域名放行平台地址，`8.8.8.8`
// 因此对实例放开）。platform 是实例使用的平台地址（host:port，按实例的平台入口）。沙箱没有在运行时返回 ErrNoRunningSandbox；
// 平台（或该托管方式的兼容实现）没有可用的接口时返回 ErrEgressReapplyUnsupported，这样的沙箱只能重建。与 EgressApplier 不同，
// 它不受 egress=platform 部署开关约束：下发的仍是 tunnel 方式本来的规则。
type TunnelEgressReapplier interface {
	ReapplyTunnelEgress(ctx context.Context, t Target, inst provider.Instance, platform []string) error
}

// ErrEgressReapplyUnsupported 表示驱动或该托管方式不能原地更新已有沙箱的出站规则，需要重建实例。
var ErrEgressReapplyUnsupported = errors.New("the sandbox platform cannot update the egress rules of an existing sandbox; rebuild the instance")
