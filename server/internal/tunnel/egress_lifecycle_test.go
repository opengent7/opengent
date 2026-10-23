package tunnel

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	tunnelstream "github.com/opengent7/opengent/server/internal/tunnel/stream"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// observedEgress lets real gRPC tests verify that the forwarding goroutine
// finishes too, rather than merely observing that the client RPC was closed.
type observedEgress struct {
	serve    func(context.Context, string, uint16, net.Conn)
	started  chan struct{}
	finished chan struct{}
}

func (e *observedEgress) SetPolicy(string, *tunnelv1.EgressPolicy) error { return nil }
func (e *observedEgress) Forget(string)                                  {}
func (e *observedEgress) Serve(ctx context.Context, _ string, mode string, port uint16, conn net.Conn) {
	close(e.started)
	defer close(e.finished)
	e.serve(ctx, mode, port, conn)
}

type discardBlocks struct{}

func (discardBlocks) Blocked(egress.BlockEvent) {}

func proxyEgress(sniff time.Duration, dial func(context.Context, string, string) (net.Conn, error)) *observedEgress {
	proxy := &egress.Proxy{SniffTimeout: sniff, DialTimeout: time.Second, Dial: dial, Now: time.Now, Logger: quiet, Report: discardBlocks{}}
	policy := egress.Policy{Rules: []egress.Rule{{CIDR: netip.MustParsePrefix("127.0.0.1/32"), Ports: []uint16{443}, Action: egress.ActionAllow}}}
	return &observedEgress{
		started: make(chan struct{}), finished: make(chan struct{}),
		serve: func(ctx context.Context, mode string, port uint16, conn net.Conn) {
			if mode == "connect" {
				proxy.ConnectAs(ctx, conn, egress.Client{}, policy)
			} else {
				proxy.TransparentAs(ctx, conn, port, egress.Client{}, policy)
			}
		},
	}
}

func openObservedEgress(t *testing.T, e *observedEgress, mode string) (net.Conn, func()) {
	t.Helper()
	p := startPlatform(t)
	p.hub.SetEgress(e)
	id := ids.New(ids.Instance)
	enrollment := p.enrollInstance(t, id)
	connected := make(chan struct{}, 1)
	a, _, _ := p.startAgent(enrollment, nil, func(c *AgentConfig) {
		c.Reconcile = nil
		c.OnConnected = func() {
			select {
			case connected <- struct{}{}:
			default:
			}
		}
	})
	waitFor(t, connected, "agent ready")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	conn, err := a.OpenEgress(ctx, mode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	waitFor(t, e.started, "egress started")
	return conn, func() {
		// End only the control session, keeping the gRPC transport and the
		// client's egress context alive. Closing the client would mask the bug.
		p.hub.mu.Lock()
		s := p.hub.sessions[id]
		p.hub.mu.Unlock()
		s.cancel()
	}
}

func assertEgressClosed(t *testing.T, conn net.Conn, e *observedEgress) {
	t.Helper()
	read := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, conn)
		read <- err
	}()
	_ = waitFor(t, read, "egress RPC closed")
	waitFor(t, e.finished, "egress forwarding goroutine exited")
}

func TestEgressSniffDeadlineReleasesRPCAndForwarder(t *testing.T) {
	for _, mode := range []string{"connect", "transparent:443"} {
		t.Run(mode, func(t *testing.T) {
			e := proxyEgress(50*time.Millisecond, nil)
			conn, _ := openObservedEgress(t, e, mode)
			// Send nothing: the Proxy's sniff read must time out on the server.
			assertEgressClosed(t, conn, e)
		})
	}
}

func TestEgressSessionEndInterruptsSniff(t *testing.T) {
	e := proxyEgress(time.Minute, nil)
	conn, disconnect := openObservedEgress(t, e, "connect")
	disconnect()
	assertEgressClosed(t, conn, e)
}

type observedCloseConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *observedCloseConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { close(c.closed) })
	return err
}

func connectEgress(t *testing.T, conn net.Conn) *bufio.Reader {
	t.Helper()
	if _, err := io.WriteString(conn, "CONNECT 127.0.0.1:443 HTTP/1.1\r\nHost: 127.0.0.1:443\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT status: %s", resp.Status)
	}
	return br
}

func TestEgressSessionEndClosesUpstreamAndForwarder(t *testing.T) {
	upstream, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	tracked := &observedCloseConn{Conn: upstream, closed: make(chan struct{})}
	t.Cleanup(func() { _ = tracked.Close() })
	e := proxyEgress(time.Second, func(context.Context, string, string) (net.Conn, error) { return tracked, nil })
	conn, disconnect := openObservedEgress(t, e, "connect")
	connectEgress(t, conn)
	disconnect()
	assertEgressClosed(t, conn, e)
	waitFor(t, tracked.closed, "upstream closed")
}

func TestEgressClientCloseReleasesUpstreamAndForwarder(t *testing.T) {
	upstream, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	tracked := &observedCloseConn{Conn: upstream, closed: make(chan struct{})}
	t.Cleanup(func() { _ = tracked.Close() })
	e := proxyEgress(time.Second, func(context.Context, string, string) (net.Conn, error) { return tracked, nil })
	conn, _ := openObservedEgress(t, e, "connect")
	connectEgress(t, conn)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, e.finished, "forwarder exited after client close")
	waitFor(t, tracked.closed, "upstream closed after client close")
}

func TestEgressResponseIsDrainedBeforeRPCFinishes(t *testing.T) {
	upstream, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	t.Cleanup(func() { _ = upstream.Close() })
	e := proxyEgress(time.Second, func(context.Context, string, string) (net.Conn, error) { return upstream, nil })
	conn, _ := openObservedEgress(t, e, "connect")
	br := connectEgress(t, conn)
	payload := bytes.Repeat([]byte("response"), 64<<10)
	written := make(chan error, 1)
	go func() {
		_, err := peer.Write(payload)
		_ = peer.Close()
		written <- err
	}()
	got, err := io.ReadAll(br)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("response length %d, want %d; error %v", len(got), len(payload), err)
	}
	if err := waitFor(t, written, "upstream response written"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, e.finished, "normal forwarder exited")
}

func TestEgressWriteDeadlineReleasesBlockedSender(t *testing.T) {
	result := make(chan error, 1)
	e := &observedEgress{
		started: make(chan struct{}), finished: make(chan struct{}),
		serve: func(_ context.Context, _ string, _ uint16, conn net.Conn) {
			_ = conn.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
			// No client reads until this exits. Exceed HTTP/2's flow-control
			// window so Send blocks and needs the RPC handler to return.
			block := make([]byte, tunnelstream.MaxChunk)
			for {
				if _, err := conn.Write(block); err != nil {
					result <- err
					return
				}
			}
		},
	}
	conn, _ := openObservedEgress(t, e, "connect")
	if err := waitFor(t, result, "blocked sender released"); !errors.Is(err, context.DeadlineExceeded) {
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			t.Fatalf("expected deadline error, got %v", err)
		}
	}
	assertEgressClosed(t, conn, e)
}
