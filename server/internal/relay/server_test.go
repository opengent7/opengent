package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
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
			srv.forwardWithBuf(ctx, "hub", "127.0.0.1:1234", c, openResult{conn: d, release: func() {}}, []byte{0x16}, nil)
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

type retainingFrameStream struct {
	ctx        context.Context
	mu         sync.Mutex
	sent       [][]byte
	failOnCall int
	calls      int
}

func (s *retainingFrameStream) Send(f *tunnelv1.DataFrame) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.failOnCall > 0 && s.calls == s.failOnCall {
		return errors.New("injected chunk send error")
	}
	if len(f.GetData()) > 0 {
		s.sent = append(s.sent, f.GetData())
	}
	return nil
}

func (s *retainingFrameStream) Recv() (*tunnelv1.DataFrame, error) {
	return nil, io.EOF
}

func (s *retainingFrameStream) Context() context.Context { return s.ctx }

func TestForwardWithBufRetainedFrameNotMutatedByPoolReuse(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("Pool Safety CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	certs := initBenchCertStore(t, ca, "hk-1")
	srv := NewServer(Config{
		ServerName: testServerName,
		Certs:      certs,
		Limits:     defaultLimits(),
		Logger:     slog.New(slog.DiscardHandler),
		Version:    "test",
	})

	helloA := captureClientHelloBytes(t, clientConfig(testServerName, "h2"))
	helloB := captureClientHelloBytes(t, clientConfig("other-host.example.com", "http/1.1"))
	wantA := bytes.Clone(helloA)

	var scA sliceConn
	scA.reset(helloA, 0)
	_, rawBufA, err := readClientHelloPooled(&scA, 16*1024)
	if err != nil {
		t.Fatal(err)
	}

	sctx, scancel := context.WithCancel(context.Background())
	defer scancel()
	fs := &retainingFrameStream{ctx: sctx}
	data := stream.NewConn("s1-test", fs, scancel, nil)

	client, server := net.Pipe()
	_ = client.Close()
	origBacking := rawBufA.raw
	srv.forwardWithBuf(context.Background(), "hub", "127.0.0.1:1234", server, openResult{conn: data, release: func() {}}, rawBufA.bytes(), rawBufA)

	for i := range origBacking {
		origBacking[i] = 0xa5
	}
	for range 32 {
		var scB sliceConn
		scB.reset(helloB, 0)
		_, rawBufB, err := readClientHelloPooled(&scB, 16*1024)
		if err != nil {
			t.Fatal(err)
		}
		for i := range rawBufB.raw {
			rawBufB.raw[i] = 0x5a
		}
		rawBufB.release()
	}

	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.sent) == 0 {
		t.Fatal("expected retained DataFrame payload")
	}
	var got []byte
	for _, chunk := range fs.sent {
		for i := range origBacking {
			if &chunk[0] == &origBacking[i] {
				t.Fatal("retained DataFrame.Data aliases pooled helloBuf backing array")
			}
		}
		got = append(got, chunk...)
	}
	if !bytes.Equal(got, wantA) {
		t.Fatalf("retained DataFrame bytes were mutated by pool reuse")
	}
}

func TestRelayBlockedIdleCloseDoesNotStallClockOrOtherExpirations(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("Async Close CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	certs := initBenchCertStore(t, ca, "hk-1")
	limits := defaultLimits()
	limits.IdleTimeout = 120 * time.Millisecond
	srv := NewServer(Config{
		ServerName: testServerName,
		Certs:      certs,
		Limits:     limits,
		Logger:     slog.New(slog.DiscardHandler),
		Version:    "test",
	})

	blockedStarted := make(chan struct{})
	releaseBlocked := make(chan struct{})
	defer close(releaseBlocked)

	blockedConn := &meteredConn{Conn: noopBenchConn{}, coarseNow: &srv.coarseNow}
	blockedConn.last.Store(time.Now().UnixNano())
	blockedEntry := srv.registerConn(blockedConn, limits.IdleTimeout, func() {
		close(blockedStarted)
		<-releaseBlocked
	})
	defer srv.unregisterConn(blockedEntry)

	activeClosed := make(chan struct{})
	activeConn := &meteredConn{Conn: noopBenchConn{}, coarseNow: &srv.coarseNow}
	activeConn.last.Store(time.Now().UnixNano())
	activeEntry := srv.registerConn(activeConn, limits.IdleTimeout, func() {
		close(activeClosed)
	})
	defer srv.unregisterConn(activeEntry)

	stopKeepAlive := make(chan struct{})
	var keepWg sync.WaitGroup
	keepWg.Add(1)
	go func() {
		defer keepWg.Done()
		tk := time.NewTicker(25 * time.Millisecond)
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
	defer func() {
		close(stopKeepAlive)
		keepWg.Wait()
	}()

	select {
	case <-blockedStarted:
	case <-time.After(time.Second):
		t.Fatal("first idle callback never fired")
	}

	secondClosed := make(chan struct{})
	secondConn := &meteredConn{Conn: noopBenchConn{}, coarseNow: &srv.coarseNow}
	secondConn.last.Store(time.Now().UnixNano())
	secondEntry := srv.registerConn(secondConn, limits.IdleTimeout, func() {
		close(secondClosed)
	})
	defer srv.unregisterConn(secondEntry)

	select {
	case <-secondClosed:
	case <-time.After(time.Second):
		t.Fatal("second idle connection stalled behind blocked close callback")
	}

	select {
	case <-activeClosed:
		t.Fatal("active connection was prematurely closed while another close callback was blocked")
	default:
	}
}

func TestForwardAccountsPartialBytesOnMultiChunkClientHelloWriteError(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("Partial Write CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	certs := initBenchCertStore(t, ca, "hk-1")
	srv := NewServer(Config{
		ServerName: testServerName,
		Certs:      certs,
		Limits:     defaultLimits(),
		Logger:     slog.New(slog.DiscardHandler),
		Version:    "test",
	})

	largeRaw := bytes.Repeat([]byte{0x42}, stream.MaxChunk+8192)
	sctx, scancel := context.WithCancel(context.Background())
	defer scancel()
	fs := &retainingFrameStream{ctx: sctx, failOnCall: 2}
	data := stream.NewConn("s4-partial", fs, scancel, nil)

	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	srv.forwardWithBuf(context.Background(), "hub", "127.0.0.1:1234", server, openResult{conn: data, release: func() {}}, largeRaw, nil)

	got := testutil.ToFloat64(srv.metrics.bytes.WithLabelValues("hub", "upstream"))
	if got != float64(stream.MaxChunk) {
		t.Fatalf("upstream metric after 2nd-chunk failure = %v, want %d", got, stream.MaxChunk)
	}
}

func TestRelayIdleSweepStalledStreamsDoNotStarveHealthyStream(t *testing.T) {
	const stalledCount = 128

	ca, _, _, err := pki.GenerateCA("Idle HOL Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	certs := initBenchCertStore(t, ca, "hk-1")
	limits := defaultLimits()
	limits.IdleTimeout = 10 * time.Second
	srv := NewServer(Config{
		ServerName: testServerName,
		Certs:      certs,
		Limits:     limits,
		Logger:     slog.New(slog.DiscardHandler),
		Version:    "test",
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var fwdWg sync.WaitGroup
	peers := make([]net.Conn, 0, stalledCount+1)
	abortedA := make([]chan struct{}, stalledCount)
	for i := range stalledCount {
		cPeer, cSrv := net.Pipe()
		peers = append(peers, cPeer)
		sctx, scancel := context.WithCancel(ctx)
		ab := make(chan struct{})
		abortedA[i] = ab
		data := stream.NewConn(fmt.Sprintf("stalled-%d", i), &stallAfterHelloStream{ctx: sctx, stall: true}, func() {
			close(ab)
			scancel()
		}, nil)
		fwdWg.Add(1)
		go func(c net.Conn, d *stream.Conn) {
			defer fwdWg.Done()
			srv.forwardWithBuf(ctx, "hub", "127.0.0.1:1234", c, openResult{conn: d, release: func() {}}, []byte{0x16}, nil)
		}(cSrv, data)
	}

	bPeer, bSrv := net.Pipe()
	peers = append(peers, bPeer)
	bCtx, bCancel := context.WithCancel(ctx)
	abortedB := make(chan struct{})
	dataB := stream.NewConn("healthy-b", &stallAfterHelloStream{ctx: bCtx, stall: false, peerCh: make(chan *tunnelv1.DataFrame, 1)}, func() {
		close(abortedB)
		bCancel()
	}, nil)
	fwdWg.Add(1)
	go func() {
		defer fwdWg.Done()
		srv.forwardWithBuf(ctx, "hub", "127.0.0.1:1234", bSrv, openResult{conn: dataB, release: func() {}}, []byte{0x16}, nil)
	}()

	waitFor(t, func() bool {
		srv.idleMu.Lock()
		n := len(srv.idleConns)
		srv.idleMu.Unlock()
		return n == stalledCount+1
	})

	baseNow := time.Now().UnixNano()
	t1 := baseNow + int64(20*time.Second)
	t2 := t1 + int64(20*time.Second)
	srv.idleMu.Lock()
	for e := range srv.idleConns {
		if e.conn.Conn == bSrv {
			e.conn.last.Store(t1)
		} else {
			e.conn.last.Store(baseNow)
		}
	}
	srv.idleMu.Unlock()

	start := time.Now()
	srv.sweepOnce(t1, coarseClockDefaultTick)
	srv.sweepOnce(t2, coarseClockDefaultTick)

	select {
	case <-abortedB:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("healthy stream idle close starved behind 128 stalled streams")
	}
	for i, ab := range abortedA {
		select {
		case <-ab:
		case <-time.After(300 * time.Millisecond):
			t.Fatalf("stalled stream %d did not abort promptly", i)
		}
	}
	if elapsed := time.Since(start); elapsed >= 300*time.Millisecond {
		t.Fatalf("128 stalled + 1 healthy idle sweep took %v, expected <300ms", elapsed)
	}

	waitRelayCloseWorkersIdle(srv)
	for _, c := range peers {
		_ = c.Close()
	}
	fwdWg.Wait()
}
