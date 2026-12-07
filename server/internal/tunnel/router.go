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

// forwardedKey 是副本之间转发请求时附带的 gRPC 元数据：收到它的副本只在本地 Hub 上处理，避免归属记录过期或
// 不一致时在副本之间循环转发。
const forwardedKey = "x-opengent-forwarded"

type forwardedCtxKey struct{}

// localOnly 标记请求只能由本地 Hub 处理（ControlServer 在收到其他副本转发的请求时设置）。
func localOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, forwardedCtxKey{}, true)
}

func isLocalOnly(ctx context.Context) bool { v, _ := ctx.Value(forwardedCtxKey{}).(bool); return v }

// markForwarded 根据收到的元数据设置 localOnly。
func markForwarded(ctx context.Context) context.Context {
	if md, ok := metadata.FromIncomingContext(ctx); ok && len(md.Get(forwardedKey)) > 0 {
		return localOnly(ctx)
	}
	return ctx
}

// Router 让 Gateway 的任一副本都能到达任意节点（需求文档 §7.5；M2 H2）：节点连在本副本时直接经 Hub，否则按隧道归属表
// 把请求转发到持有该节点隧道的副本的 NodeControlService。单副本（没有归属表）时等同于 Hub。
type Router struct {
	Hub *Hub
	// Peers 返回到另一个副本 NodeControlService 的客户端（通常是 PeerClients.Get）。
	Peers  func(addr string) (NodeControl, error)
	Self   string
	Logger *slog.Logger
}

var _ NodeControl = (*Router)(nil)

// Send 实现 NodeControl。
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

// OpenStream 实现 NodeControl。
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

// peer 返回持有节点隧道的其他副本；没有记录、记录指向本副本（会话刚结束）或归属表不可用时返回 ErrNodeOffline，
// 调用方按节点离线处理并重试。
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

// PeerClients 缓存到其他副本的 NodeControlService 客户端（以平台组件证书做 mTLS，服务端证书按 serverName 校验）。
type PeerClients struct {
	ServerName string
	Cert       tls.Certificate
	CA         *pki.CA

	mu      sync.Mutex
	clients map[string]*ControlClient
}

// Get 返回到 addr 的客户端（连接按需建立并复用）。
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

// Close 关闭全部客户端。
func (p *PeerClients) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for addr, c := range p.clients {
		_ = c.Close()
		delete(p.clients, addr)
	}
}
