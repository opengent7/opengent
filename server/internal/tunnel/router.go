package tunnel

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"sync"

	"google.golang.org/grpc/metadata"

	"github.com/opengent7/opengent/server/internal/pki"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// 跨副本转发标记：收到后仅在本地 Hub 处理，防止归属过期/不一致时循环转发。
const forwardedKey = "x-opengent-forwarded"

type forwardedCtxKey struct{}

func localOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, forwardedCtxKey{}, true)
}

func isLocalOnly(ctx context.Context) bool { v, _ := ctx.Value(forwardedCtxKey{}).(bool); return v }

func markForwarded(ctx context.Context) context.Context {
	if md, ok := metadata.FromIncomingContext(ctx); ok && len(md.Get(forwardedKey)) > 0 {
		return localOnly(ctx)
	}
	return ctx
}

type Router struct {
	Hub    *Hub
	Peers  func(addr string) (NodeControl, error)
	Self   string
	Logger *slog.Logger
}

var _ NodeControl = (*Router)(nil)

func (r *Router) Send(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	if r.Hub.Connected(nodeID) || isLocalOnly(ctx) {
		return r.Hub.Send(ctx, nodeID, msg)
	}
	peer, err := r.peer(ctx, nodeID)
	if err != nil {
		return err
	}
	return peer.Send(metadata.AppendToOutgoingContext(ctx, forwardedKey, "1"), nodeID, msg)
}

func (r *Router) OpenStream(ctx context.Context, nodeID, instanceID string, port uint32) (net.Conn, error) {
	if r.Hub.Connected(nodeID) || isLocalOnly(ctx) {
		return r.Hub.OpenStream(ctx, nodeID, instanceID, port)
	}
	peer, err := r.peer(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	return peer.OpenStream(metadata.AppendToOutgoingContext(ctx, forwardedKey, "1"), nodeID, instanceID, port)
}

// 无记录、指向自身或归属表不可用均返回 ErrNodeOffline 供调用方重试。
func (r *Router) peer(ctx context.Context, nodeID string) (NodeControl, error) {
	if r.Peers == nil {
		return nil, fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
	}
	owner, ok, err := r.Hub.Owner(ctx, nodeID)
	if err != nil {
		r.Logger.WarnContext(ctx, "look up tunnel owner", "node_id", nodeID, "error", err)
		return nil, fmt.Errorf("%w: %w: %w", ErrExplicitRejection, ErrNodeOffline, err)
	}
	if !ok || owner == r.Self {
		return nil, fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
	}
	p, err := r.Peers(owner)
	if err != nil {
		return nil, fmt.Errorf("%w: %w: peer %s: %w", ErrExplicitRejection, ErrNodeOffline, owner, err)
	}
	return p, nil
}

type PeerClients struct {
	ServerName string
	Cert       tls.Certificate
	CA         *pki.CA

	mu      sync.Mutex
	clients map[string]*ControlClient
}

func (p *PeerClients) Get(addr string) (NodeControl, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.clients[addr]; ok {
		return c, nil
	}
	c, err := NewControlClient(addr, p.ServerName, p.Cert, p.CA)
	if err != nil {
		return nil, err
	}
	if p.clients == nil {
		p.clients = map[string]*ControlClient{}
	}
	p.clients[addr] = c
	return c, nil
}

func (p *PeerClients) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for addr, c := range p.clients {
		_ = c.Close()
		delete(p.clients, addr)
	}
}
