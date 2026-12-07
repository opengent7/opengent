package instancetunnel

import (
	"context"
	"net"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

type Dialer struct {
	Nodes tunnel.NodeControl
}

func (d Dialer) Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error) {
	return d.Nodes.OpenStream(ctx, inst.ID, inst.ID, port)
}
