package egress

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/tunnel/stream"
)

func TestCloseRevokedFlowsStalledStreamsDoNotStarveTenantB(t *testing.T) {
	const tenantAFlows = 128
	p := &Proxy{}

	revokedA := make([]revokedFlow, tenantAFlows)
	abortedA := make([]chan struct{}, tenantAFlows)
	var writeWg sync.WaitGroup
	for i := range tenantAFlows {
		ctx, cancel := context.WithCancel(context.Background())
		ab := make(chan struct{})
		abortedA[i] = ab
		sc := stream.NewConn("a", &benchStream{ctx: ctx, stall: true}, func() {
			close(ab)
			cancel()
		}, nil)
		if i%2 == 0 {
			writeWg.Add(1)
			go func(c *stream.Conn) {
				defer writeWg.Done()
				_, _ = c.Write([]byte("hold-sendSem"))
			}(sc)
		}
		revokedA[i] = revokedFlow{proxy: p, client: sc}
	}
	time.Sleep(15 * time.Millisecond)

	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	abortedB := make(chan struct{})
	scB := stream.NewConn("b", &benchStream{ctx: ctxB, stall: false}, func() {
		close(abortedB)
		cancelB()
	}, nil)

	start := time.Now()
	closeRevokedFlows(revokedA)
	closeRevokedFlows([]revokedFlow{{proxy: p, client: scB}})

	select {
	case <-abortedB:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("Tenant B revoked flow starved behind 128 stalled Tenant A flows")
	}
	for i, ab := range abortedA {
		select {
		case <-ab:
		case <-time.After(300 * time.Millisecond):
			t.Fatalf("Tenant A stalled flow %d did not abort immediately", i)
		}
	}
	if elapsed := time.Since(start); elapsed >= 300*time.Millisecond {
		t.Fatalf("revoking 128 stalled + Tenant B took %v, expected <300ms", elapsed)
	}
	writeWg.Wait()
	waitCloserIdle(&p.sweeper.clientCloser)
}

type copySpyHalfCloseConn struct {
	net.Conn
	readFromCalls   atomic.Int32
	writeToCalls    atomic.Int32
	closeWriteCalls atomic.Int32
}

func (c *copySpyHalfCloseConn) ReadFrom(r io.Reader) (int64, error) {
	c.readFromCalls.Add(1)
	return io.Copy(onlyWriter{c.Conn}, r)
}

func (c *copySpyHalfCloseConn) WriteTo(w io.Writer) (int64, error) {
	c.writeToCalls.Add(1)
	return io.Copy(w, onlyReader{c.Conn})
}

func (c *copySpyHalfCloseConn) CloseWrite() error {
	c.closeWriteCalls.Add(1)
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}

func TestEgressPipeTCPConnPooledBuffersHalfCloseAndZeroCopyPath(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	t.Run("tcp_to_stream_half_close_and_integrity", func(t *testing.T) {
		upPeer, upPipe := newBenchTCPPair(t, ln)
		pipeCtx, pipeCancel := context.WithCancel(context.Background())
		defer pipeCancel()
		peerCtx, peerCancel := context.WithCancel(context.Background())
		defer peerCancel()
		sPipe, sPeer := newBenchStreamPair(pipeCtx, peerCtx)
		clientPipe := stream.NewConn("eg-hc-pipe", sPipe, pipeCancel, nil)
		clientPeer := stream.NewConn("eg-hc-peer", sPeer, peerCancel, nil)

		if supportsZeroCopyPair(clientPipe, upPipe) {
			t.Fatal("supportsZeroCopyPair(*stream.Conn, *net.TCPConn) must be false so pooled buffers are used")
		}

		req := bytes.Repeat([]byte("request-data-"), 4096)
		resp := bytes.Repeat([]byte("response-body-"), 4096)
		wantReq := sha256.Sum256(req)
		wantResp := sha256.Sum256(resp)

		pipeDone := make(chan struct{})
		go func() {
			defer close(pipeDone)
			pipe(clientPipe, upPipe)
		}()

		upErr := make(chan error, 1)
		var gotReq []byte
		go func() {
			var rerr error
			gotReq, rerr = io.ReadAll(upPeer)
			if rerr != nil {
				upErr <- rerr
				return
			}
			if _, werr := upPeer.Write(resp); werr != nil {
				upErr <- werr
				return
			}
			upErr <- upPeer.Close()
		}()

		if _, err := clientPeer.Write(req); err != nil {
			t.Fatalf("clientPeer.Write: %v", err)
		}
		if err := clientPeer.Close(); err != nil {
			t.Fatalf("clientPeer.Close: %v", err)
		}

		gotResp, err := io.ReadAll(clientPeer)
		if err != nil {
			t.Fatalf("clientPeer ReadAll after half-close: %v", err)
		}
		if err := <-upErr; err != nil {
			t.Fatalf("upstream: %v", err)
		}
		<-pipeDone

		if sum := sha256.Sum256(gotReq); !bytes.Equal(sum[:], wantReq[:]) {
			t.Fatal("request payload mismatch")
		}
		if sum := sha256.Sum256(gotResp); !bytes.Equal(sum[:], wantResp[:]) {
			t.Fatal("response payload mismatch (CloseWrite half-close broken)")
		}
	})

	t.Run("non_tcp_pair_bypasses_readFrom_writeTo_and_preserves_CloseWrite", func(t *testing.T) {
		upPeer, upTCP := newBenchTCPPair(t, ln)
		spy := &copySpyHalfCloseConn{Conn: upTCP}

		pipeCtx, pipeCancel := context.WithCancel(context.Background())
		defer pipeCancel()
		peerCtx, peerCancel := context.WithCancel(context.Background())
		defer peerCancel()
		sPipe, sPeer := newBenchStreamPair(pipeCtx, peerCtx)
		clientPipe := stream.NewConn("spy-pipe", sPipe, pipeCancel, nil)
		clientPeer := stream.NewConn("spy-peer", sPeer, peerCancel, nil)

		pipeDone := make(chan struct{})
		go func() {
			defer close(pipeDone)
			pipe(clientPipe, spy)
		}()

		go func() {
			_, _ = io.ReadAll(upPeer)
			_, _ = upPeer.Write([]byte("pong"))
			_ = upPeer.Close()
		}()

		_, _ = clientPeer.Write([]byte("ping"))
		_ = clientPeer.Close()
		got, err := io.ReadAll(clientPeer)
		if err != nil || string(got) != "pong" {
			t.Fatalf("got %q, %v; want pong", got, err)
		}
		<-pipeDone

		if got := spy.readFromCalls.Load(); got != 0 {
			t.Fatalf("ReadFrom was called %d times (bypassed egressPipeBufPool)", got)
		}
		if got := spy.writeToCalls.Load(); got != 0 {
			t.Fatalf("WriteTo was called %d times (bypassed egressPipeBufPool)", got)
		}
		if got := spy.closeWriteCalls.Load(); got != 1 {
			t.Fatalf("CloseWrite calls = %d, want 1", got)
		}
	})

	t.Run("tcp_to_tcp_uses_zero_copy_path_and_preserves_half_close", func(t *testing.T) {
		clientPeer, clientPipe := newBenchTCPPair(t, ln)
		upPeer, upPipe := newBenchTCPPair(t, ln)

		if !supportsZeroCopyPair(clientPipe, upPipe) {
			t.Fatal("supportsZeroCopyPair(*net.TCPConn, *net.TCPConn) must be true to preserve Linux splice(2)")
		}

		req := bytes.Repeat([]byte("tcp-req-"), 4096)
		resp := bytes.Repeat([]byte("tcp-resp-"), 4096)

		pipeDone := make(chan struct{})
		go func() {
			defer close(pipeDone)
			pipe(clientPipe, upPipe)
		}()

		upErr := make(chan error, 1)
		var gotReq []byte
		go func() {
			var rerr error
			gotReq, rerr = io.ReadAll(upPeer)
			if rerr != nil {
				upErr <- rerr
				return
			}
			if _, werr := upPeer.Write(resp); werr != nil {
				upErr <- werr
				return
			}
			upErr <- upPeer.Close()
		}()

		if _, err := clientPeer.Write(req); err != nil {
			t.Fatalf("clientPeer.Write: %v", err)
		}
		if err := clientPeer.CloseWrite(); err != nil {
			t.Fatalf("clientPeer.CloseWrite: %v", err)
		}
		gotResp, err := io.ReadAll(clientPeer)
		_ = clientPeer.Close()
		if err != nil {
			t.Fatalf("clientPeer.ReadAll: %v", err)
		}
		if err := <-upErr; err != nil {
			t.Fatalf("upstream: %v", err)
		}
		<-pipeDone

		if !bytes.Equal(gotReq, req) {
			t.Fatal("TCP<->TCP request mismatch")
		}
		if !bytes.Equal(gotResp, resp) {
			t.Fatal("TCP<->TCP response mismatch")
		}
	})
}
