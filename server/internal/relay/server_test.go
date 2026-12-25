package relay

import (
	"context"
	"log/slog"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel/stream"
)

func TestMeteredConnBatchingExactAccountingUnderConcurrency(t *testing.T) {
	up := prometheus.NewCounter(prometheus.CounterOpts{Name: "test_up"})
	down := prometheus.NewCounter(prometheus.CounterOpts{Name: "test_down"})
	var coarseNow atomic.Int64
	coarseNow.Store(time.Now().UnixNano())

	m := &meteredConn{
		Conn:      noopBenchConn{},
		up:        up,
		down:      down,
		coarseNow: &coarseNow,
	}

	const (
		iters    = 1200
		readLen  = 3000
		writeLen = 2500
	)
	stopFlush := make(chan struct{})
	var flushWg sync.WaitGroup
	flushWg.Add(1)
	go func() {
		defer flushWg.Done()
		for {
			select {
			case <-stopFlush:
				return
			default:
				m.flush()
				runtime.Gosched()
			}
		}
	}()

	var ioWg sync.WaitGroup
	ioWg.Add(2)
	go func() {
		defer ioWg.Done()
		buf := make([]byte, readLen)
		for range iters {
			if _, err := m.Read(buf); err != nil {
				t.Errorf("Read: %v", err)
				return
			}
		}
	}()
	go func() {
		defer ioWg.Done()
		buf := make([]byte, writeLen)
		for range iters {
			if _, err := m.Write(buf); err != nil {
				t.Errorf("Write: %v", err)
				return
			}
		}
	}()
	ioWg.Wait()
	close(stopFlush)
	flushWg.Wait()
	m.flush()

	wantUp := int64(iters * readLen)
	wantDown := int64(iters * writeLen)
	if got := m.totalUp(); got != wantUp {
		t.Fatalf("totalUp = %d, want %d", got, wantUp)
	}
	if got := m.totalDown(); got != wantDown {
		t.Fatalf("totalDown = %d, want %d", got, wantDown)
	}
	if got := testutil.ToFloat64(up); got != float64(wantUp) {
		t.Fatalf("prometheus up = %v, want %d", got, wantUp)
	}
	if got := testutil.ToFloat64(down); got != float64(wantDown) {
		t.Fatalf("prometheus down = %v, want %d", got, wantDown)
	}
}

func TestMeteredConnTouchFallsBackWithoutCoarseClock(t *testing.T) {
	m := &meteredConn{Conn: noopBenchConn{}}
	before := time.Now().UnixNano()
	if _, err := m.Read(make([]byte, 16)); err != nil {
		t.Fatal(err)
	}
	after := time.Now().UnixNano()
	got := m.last.Load()
	if got < before || got > after {
		t.Fatalf("fallback last = %d, want in [%d, %d]", got, before, after)
	}
}

func TestRelayCoarseIdleSweeperClosesSubSecondAndDoesNotPrematurelyCloseActive(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("Idle Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	certs := initBenchCertStore(t, ca, "hk-1")
	limits := defaultLimits()
	limits.IdleTimeout = 160 * time.Millisecond
	srv := NewServer(Config{
		ServerName: testServerName,
		Certs:      certs,
		Limits:     limits,
		Logger:     slog.New(slog.DiscardHandler),
		Version:    "test",
	})

	activeClosed := make(chan struct{})
	activeConn := &meteredConn{Conn: noopBenchConn{}, coarseNow: &srv.coarseNow}
	activeConn.last.Store(time.Now().UnixNano())
	activeEntry := srv.registerConn(activeConn, limits.IdleTimeout, func() { close(activeClosed) })
	defer srv.unregisterConn(activeEntry)

	idleClosed := make(chan struct{})
	idleConn := &meteredConn{Conn: noopBenchConn{}, coarseNow: &srv.coarseNow}
	idleConn.last.Store(time.Now().UnixNano())
	idleEntry := srv.registerConn(idleConn, limits.IdleTimeout, func() { close(idleClosed) })
	defer srv.unregisterConn(idleEntry)

	stopKeepAlive := make(chan struct{})
	var keepWg sync.WaitGroup
	keepWg.Add(1)
	go func() {
		defer keepWg.Done()
		tk := time.NewTicker(40 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stopKeepAlive:
				return
			case <-tk.C:
				activeConn.touch()
			}
		}
	}()

	select {
	case <-idleClosed:
	case <-time.After(time.Second):
		t.Fatal("idle connection was not closed by coarse sweeper")
	}

	select {
	case <-activeClosed:
		t.Fatal("active connection was prematurely closed by coarse sweeper")
	default:
	}

	close(stopKeepAlive)
	keepWg.Wait()
	srv.unregisterConn(activeEntry)
	srv.unregisterConn(idleEntry)

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		srv.idleMu.Lock()
		running := srv.sweeperRun
		srv.idleMu.Unlock()
		if !running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("coarse sweeper did not stop after all connections unregistered")
}

func TestRelay500IdleConnsAvoidPerConnWatchIdleGoroutines(t *testing.T) {
	const numConns = 500
	ca, _, _, err := pki.GenerateCA("Goroutine Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	certs := initBenchCertStore(t, ca, "hk-1")
	limits := defaultLimits()
	limits.IdleTimeout = 30 * time.Second
	srv := NewServer(Config{
		ServerName: testServerName,
		Certs:      certs,
		Limits:     limits,
		Logger:     slog.New(slog.DiscardHandler),
		Version:    "test",
	})

	runtime.GC()
	time.Sleep(20 * time.Millisecond)
	base := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	peers := make([]net.Conn, 0, numConns)
	for range numConns {
		client, server := net.Pipe()
		peers = append(peers, client)
		sctx, scancel := context.WithCancel(ctx)
		data := stream.NewConn("idle", &idleBenchFrameStream{ctx: sctx}, scancel, nil)
		wg.Add(1)
		go func(c net.Conn, d *stream.Conn) {
			defer wg.Done()
			srv.forward(ctx, "hub", "127.0.0.1:1234", c, openResult{conn: d, release: func() {}}, []byte{0x16})
		}(server, data)
	}
	time.Sleep(50 * time.Millisecond)
	delta := runtime.NumGoroutine() - base

	cancel()
	for _, c := range peers {
		_ = c.Close()
	}
	wg.Wait()

	if delta > numConns*3+64 {
		t.Fatalf("500 idle relayed conns spawned %d goroutines, expected <= %d (zero per-conn watchIdle)", delta, numConns*3+64)
	}
}
