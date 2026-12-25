package tunnel

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"google.golang.org/grpc/metadata"

	"github.com/opengent7/opengent/server/internal/pki"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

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
	var localErr error
	if r.Hub.Connected(nodeID) || isLocalOnly(ctx) {
		localErr = r.Hub.Send(ctx, nodeID, msg)
		if (!errors.Is(localErr, errInstanceSessionStale) && !IsOfflineBeforeSend(localErr)) || isLocalOnly(ctx) {
			return localErr
		}
	}
	peer, err := r.peer(ctx, nodeID)
	if err != nil {
		if localErr != nil && IsOfflineBeforeSend(err) {
			return localErr
		}
		return err
	}
	return peer.Send(metadata.AppendToOutgoingContext(ctx, forwardedKey, "1"), nodeID, msg)
}

func (r *Router) StreamGeneration(nodeID string) string {
	if r.Hub == nil {
		return ""
	}
	if gen := r.Hub.StreamGeneration(nodeID); gen != "" {
		return "local:" + gen
	}
	return ""
}

func (r *Router) OpenStream(ctx context.Context, nodeID, instanceID string, port uint32) (net.Conn, error) {
	var localErr error
	if r.Hub.Connected(nodeID) || isLocalOnly(ctx) {
		conn, err := r.Hub.OpenStream(ctx, nodeID, instanceID, port)
		if (!errors.Is(err, errInstanceSessionStale) && !IsOfflineBeforeSend(err)) || isLocalOnly(ctx) {
			return conn, err
		}
		localErr = err
	}
	peer, err := r.peer(ctx, nodeID)
	if err != nil {
		if localErr != nil && IsOfflineBeforeSend(err) {
			return nil, localErr
		}
		return nil, err
	}
	return peer.OpenStream(metadata.AppendToOutgoingContext(ctx, forwardedKey, "1"), nodeID, instanceID, port)
}

func (r *Router) peer(ctx context.Context, nodeID string) (NodeControl, error) {
	owner, ok, err := r.Hub.Owner(ctx, nodeID)
	if err != nil {
		if r.Logger != nil {
			r.Logger.WarnContext(ctx, "look up tunnel owner failed", "node_id", nodeID)
		}
		return nil, routeUnavailable(err)
	}
	if !ok || owner == r.Self {
		return nil, fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
	}
	if r.Peers == nil {
		return nil, routeUnavailable(errors.New("tunnel peer lookup is not configured"))
	}
	p, err := r.Peers(owner)
	if err != nil {
		return nil, routeUnavailable(err)
	}
	return p, nil
}

const defaultPeerClientIdleTTL = 10 * time.Minute

var errPeerClientsClosed = errors.New("peer clients closed")

type peerClientEntry struct {
	addr     string
	client   *ControlClient
	lastUsed time.Time
	refs     int
	evicted  bool
	closed   bool
}

type PeerClients struct {
	ServerName  string
	Cert        tls.Certificate
	DynamicCert *pki.DynamicCertificate
	CA          *pki.CA
	IdleTTL     time.Duration

	mu      sync.Mutex
	closed  bool
	clients map[string]*peerClientEntry
}

func closeEntryLocked(e *peerClientEntry) *ControlClient {
	if e.closed {
		return nil
	}
	e.closed = true
	return e.client
}

func (p *PeerClients) idleTTL() time.Duration {
	if p.IdleTTL > 0 {
		return p.IdleTTL
	}
	return defaultPeerClientIdleTTL
}

func (p *PeerClients) evictStaleLocked(now time.Time, keepAddr string) []*ControlClient {
	ttl := p.idleTTL()
	var stale []*ControlClient
	for addr, e := range p.clients {
		if addr == keepAddr || e.refs > 0 {
			continue
		}
		if now.Sub(e.lastUsed) >= ttl {
			e.evicted = true
			if c := closeEntryLocked(e); c != nil {
				stale = append(stale, c)
			}
			delete(p.clients, addr)
		}
	}
	return stale
}

func (p *PeerClients) getEntry(addr string) (*peerClientEntry, error) {
	now := time.Now()
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errPeerClientsClosed
	}
	var stale []*ControlClient
	if e, ok := p.clients[addr]; ok {
		e.lastUsed = now
		stale = p.evictStaleLocked(now, addr)
		p.mu.Unlock()
		for _, sc := range stale {
			_ = sc.Close()
		}
		return e, nil
	}
	stale = p.evictStaleLocked(now, addr)
	p.mu.Unlock()
	for _, sc := range stale {
		_ = sc.Close()
	}

	var (
		c   *ControlClient
		err error
	)
	if p.DynamicCert != nil {
		c, err = NewDynamicControlClient(addr, p.ServerName, p.DynamicCert, p.CA)
	} else {
		c, err = NewControlClient(addr, p.ServerName, p.Cert, p.CA)
	}
	if err != nil {
		return nil, err
	}
	now = time.Now()
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = c.Close()
		return nil, errPeerClientsClosed
	}
	if existing, ok := p.clients[addr]; ok {
		existing.lastUsed = now
		p.mu.Unlock()
		_ = c.Close()
		return existing, nil
	}
	if p.clients == nil {
		p.clients = map[string]*peerClientEntry{}
	}
	e := &peerClientEntry{addr: addr, client: c, lastUsed: now}
	p.clients[addr] = e
	p.mu.Unlock()
	return e, nil
}

func (p *PeerClients) acquire(e *peerClientEntry) (*peerClientEntry, error) {
	now := time.Now()
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errPeerClientsClosed
	}
	if !e.evicted {
		e.refs++
		e.lastUsed = now
		p.mu.Unlock()
		return e, nil
	}
	p.mu.Unlock()
	for range 2 {
		fresh, err := p.getEntry(e.addr)
		if err != nil {
			return nil, err
		}
		now = time.Now()
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, errPeerClientsClosed
		}
		if !fresh.evicted {
			fresh.refs++
			fresh.lastUsed = now
			p.mu.Unlock()
			return fresh, nil
		}
		p.mu.Unlock()
	}
	return nil, fmt.Errorf("peer client %s evicted before use", e.addr)
}

func (p *PeerClients) release(e *peerClientEntry) {
	now := time.Now()
	p.mu.Lock()
	if e.refs > 0 {
		e.refs--
	}
	e.lastUsed = now
	var toClose *ControlClient
	if e.evicted && e.refs == 0 {
		toClose = closeEntryLocked(e)
	}
	p.mu.Unlock()
	if toClose != nil {
		_ = toClose.Close()
	}
}

func (p *PeerClients) Get(addr string) (NodeControl, error) {
	e, err := p.getEntry(addr)
	if err != nil {
		return nil, err
	}
	return &leasedPeerControl{peers: p, entry: e}, nil
}

type leasedPeerControl struct {
	peers *PeerClients
	entry *peerClientEntry
}

func (l *leasedPeerControl) Send(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	e, err := l.peers.acquire(l.entry)
	if err != nil {
		return routeUnavailable(err)
	}
	defer l.peers.release(e)
	return e.client.Send(ctx, nodeID, msg)
}

func (l *leasedPeerControl) OpenStream(ctx context.Context, nodeID, instanceID string, port uint32) (net.Conn, error) {
	e, err := l.peers.acquire(l.entry)
	if err != nil {
		return nil, err
	}
	conn, err := e.client.OpenStream(ctx, nodeID, instanceID, port)
	if err != nil {
		l.peers.release(e)
		return nil, err
	}
	return &refCountedPeerConn{
		Conn:    conn,
		onClose: func() { l.peers.release(e) },
	}, nil
}

type refCountedPeerConn struct {
	net.Conn
	once    sync.Once
	onClose func()
}

func (c *refCountedPeerConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.onClose)
	return err
}

func (p *PeerClients) Close() {
	p.mu.Lock()
	p.closed = true
	clients := make([]*ControlClient, 0, len(p.clients))
	for addr, e := range p.clients {
		e.evicted = true
		if c := closeEntryLocked(e); c != nil {
			clients = append(clients, c)
		}
		delete(p.clients, addr)
	}
	p.mu.Unlock()
	for _, c := range clients {
		_ = c.Close()
	}
}
