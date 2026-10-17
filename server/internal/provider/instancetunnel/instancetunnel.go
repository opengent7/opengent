// Package instancetunnel 是经实例主动隧道到达实例端口的公共实现（需求文档 §8.8.3；M2 U3）：沙箱平台等 API 型 Provider
// 没有节点，实例内的 Runtime Agent 以"单实例虚拟节点"连入 Tunnel Hub，会话键就是实例 ID。
package instancetunnel

import (
	"context"
	"net"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// Dialer 经实例主动隧道打开到实例端口的连接（Provider.Dial 的实现）。
type Dialer struct {
	Nodes tunnel.NodeControl
}

// Dial 打开到实例端口的数据流；实例的隧道未连接时返回 tunnel.ErrNodeOffline。
func (d Dialer) Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error) {
	return d.Nodes.OpenStream(ctx, inst.ID, inst.ID, port)
}
