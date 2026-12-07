package relay

import (
	"context"
	"net"
	"sync"
)

type Listener struct {
	name   string
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func NewListener(name string) *Listener {
	return &Listener{name: name, conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *Listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *Listener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *Listener) Addr() net.Addr { return relayAddr("relay/" + l.name) }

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

type relayAddr string

func (a relayAddr) Network() string { return "opengent-relay" }

func (a relayAddr) String() string { return string(a) }

// RemoteAddr 含中继声明的沙箱地址，不可信、仅用于日志。
type relayedConn struct {
	net.Conn
	remote net.Addr
}

func (c *relayedConn) RemoteAddr() net.Addr { return c.remote }
