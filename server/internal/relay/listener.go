package relay

import (
	"context"
	"net"
	"sync"
)

// Listener 是进程内的 net.Listener：连接器把经中继进来的连接交给它，Gateway 现有的 TLS 服务（Tunnel Hub 的 gRPC 服务器、
// 凭据代换端点的 http.Server）在它上面照常 Accept 并终止 TLS，不需要回环端口（D-080）。
type Listener struct {
	name   string
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

// NewListener 创建进程内 listener；name 只用于 Addr（日志）。
func NewListener(name string) *Listener {
	return &Listener{name: name, conns: make(chan net.Conn), closed: make(chan struct{})}
}

// Accept 等待下一条经中继进来的连接；Close 之后返回 net.ErrClosed。
func (l *Listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

// Close 关闭 listener（服务停止时由 gRPC / http 服务器调用），可重复调用。
func (l *Listener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

// Addr 返回以服务名表示的地址。
func (l *Listener) Addr() net.Addr { return relayAddr("relay/" + l.name) }

// deliver 把连接交给正在 Accept 的服务；listener 已关闭或 ctx 结束时返回错误，连接由调用方关闭。
func (l *Listener) deliver(ctx context.Context, c net.Conn) error {
	select {
	case l.conns <- c:
		return nil
	case <-l.closed:
		return net.ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// relayAddr 是经中继进来的连接的地址。
type relayAddr string

// Network 区分进程内中继连接与实际 TCP 连接。
func (a relayAddr) Network() string { return "opengent-relay" }

// String 返回用于定位服务或中继连接的逻辑地址。
func (a relayAddr) String() string { return string(a) }

// relayedConn 是交给 Gateway 服务的一端：RemoteAddr 带上中继名称与中继声明的沙箱地址（不可信，只用于日志）。
type relayedConn struct {
	net.Conn
	remote net.Addr
}

// RemoteAddr 保留中继声明的来源地址；该地址不可用于鉴权。
func (c *relayedConn) RemoteAddr() net.Addr { return c.remote }
