package egress

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/tunnel/stream"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type benchFrameSlot struct {
	buf    *[stream.MaxChunk]byte
	data   []byte
	fin    bool
	errStr string
}

type benchStream struct {
	ctx      context.Context
	stall    bool
	send     chan benchFrameSlot
	recv     chan benchFrameSlot
	sendFree chan *[stream.MaxChunk]byte
	recvFree chan *[stream.MaxChunk]byte
	lastBuf  *[stream.MaxChunk]byte
	recvDF   chan *tunnelv1.DataFrame
}

func newBenchStreamPairWithBuffers(ctxA, ctxB context.Context, bufsA, bufsB []*[stream.MaxChunk]byte) (*benchStream, *benchStream) {
	slots := len(bufsA)
	a2b := make(chan benchFrameSlot, slots)
	b2a := make(chan benchFrameSlot, slots)
	freeA := make(chan *[stream.MaxChunk]byte, slots)
	freeB := make(chan *[stream.MaxChunk]byte, slots)
	for i := range slots {
		freeA <- bufsA[i]
		freeB <- bufsB[i]
	}
	sA := &benchStream{ctx: ctxA, send: a2b, recv: b2a, sendFree: freeA, recvFree: freeB}
	sB := &benchStream{ctx: ctxB, send: b2a, recv: a2b, sendFree: freeB, recvFree: freeA}
	return sA, sB
}

func newBenchStreamPair(ctxA, ctxB context.Context) (*benchStream, *benchStream) {
	const slots = 16
	bufsA := make([]*[stream.MaxChunk]byte, slots)
	bufsB := make([]*[stream.MaxChunk]byte, slots)
	for i := range slots {
		bufsA[i] = new([stream.MaxChunk]byte)
		bufsB[i] = new([stream.MaxChunk]byte)
	}
	return newBenchStreamPairWithBuffers(ctxA, ctxB, bufsA, bufsB)
}

func (s *benchStream) Send(f *tunnelv1.DataFrame) error {
	if s.stall {
		<-s.ctx.Done()
		return s.ctx.Err()
	}
	if s.send != nil {
		var slot benchFrameSlot
		slot.fin = f.GetFin()
		slot.errStr = f.GetError()
		if data := f.GetData(); len(data) > 0 {
			select {
			case b := <-s.sendFree:
				n := copy(b[:], data)
				slot.buf = b
				slot.data = b[:n]
			case <-s.ctx.Done():
				return s.ctx.Err()
			}
		}
		select {
		case s.send <- slot:
			return nil
		case <-s.ctx.Done():
			if slot.buf != nil {
				s.sendFree <- slot.buf
			}
			return s.ctx.Err()
		}
	}
	return nil
}

func (s *benchStream) Recv() (*tunnelv1.DataFrame, error) {
	if s.recv != nil {
		if s.lastBuf != nil {
			s.recvFree <- s.lastBuf
			s.lastBuf = nil
		}
		select {
		case slot, ok := <-s.recv:
			if !ok {
				return nil, io.EOF
			}
			s.lastBuf = slot.buf
			return &tunnelv1.DataFrame{Data: slot.data, Fin: slot.fin, Error: slot.errStr}, nil
		case <-s.ctx.Done():
			return nil, s.ctx.Err()
		}
	}
	if s.recvDF != nil {
		select {
		case f, ok := <-s.recvDF:
			if !ok {
				return nil, io.EOF
			}
			return f, nil
		case <-s.ctx.Done():
			return nil, s.ctx.Err()
		}
	}
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

func (s *benchStream) Context() context.Context { return s.ctx }

func waitCloserIdle(q *connCloseQueue) {
	for {
		q.mu.Lock()
		w := q.workers
		pending := len(q.queue) - q.head
		q.mu.Unlock()
		if w == 0 && pending == 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func BenchmarkEgressRevokeHOL(b *testing.B) {
	const tenantAFlows = 128

	for _, tc := range []struct {
		name  string
		stall bool
	}{
		{"normal_128_healthy_then_tenantB", false},
		{"bad_128_stalled_tenantA_blocks_tenantB", true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var totalTenantBNs int64
			var totalEndToEndNs int64
			for range b.N {
				b.StopTimer()
				p := &Proxy{}
				revokedA := make([]revokedFlow, tenantAFlows)
				abortedA := make([]chan struct{}, tenantAFlows)
				cancelsA := make([]context.CancelFunc, tenantAFlows)
				for i := range tenantAFlows {
					ctx, cancel := context.WithCancel(context.Background())
					ab := make(chan struct{})
					abortedA[i] = ab
					cancelsA[i] = cancel
					bs := &benchStream{ctx: ctx, stall: tc.stall}
					if !tc.stall {
						bs.recvDF = make(chan *tunnelv1.DataFrame, 1)
						bs.recvDF <- &tunnelv1.DataFrame{Fin: true}
					}
					sc := stream.NewConn("a", bs, func() {
						close(ab)
						cancel()
					}, nil)
					if !tc.stall {
						_, _ = sc.Read(make([]byte, 1))
					}
					revokedA[i] = revokedFlow{proxy: p, client: sc}
				}

				ctxB, cancelB := context.WithCancel(context.Background())
				abortedB := make(chan struct{})
				bsB := &benchStream{ctx: ctxB, stall: false, recvDF: make(chan *tunnelv1.DataFrame, 1)}
				bsB.recvDF <- &tunnelv1.DataFrame{Fin: true}
				scB := stream.NewConn("b", bsB, func() {
					close(abortedB)
					cancelB()
				}, nil)
				_, _ = scB.Read(make([]byte, 1))
				revokedB := []revokedFlow{{proxy: p, client: scB}}
				b.StartTimer()

				startAll := time.Now()
				closeRevokedFlows(revokedA)
				startB := time.Now()
				closeRevokedFlows(revokedB)
				<-abortedB
				doneAt := time.Now()
				totalTenantBNs += doneAt.Sub(startB).Nanoseconds()
				totalEndToEndNs += doneAt.Sub(startAll).Nanoseconds()

				b.StopTimer()
				waitCloserIdle(&p.sweeper.clientCloser)
				for i := range tenantAFlows {
					cancelsA[i]()
					<-abortedA[i]
				}
				cancelB()
			}
			b.ReportMetric(float64(totalTenantBNs)/float64(b.N), "tenantB_close_ns/op")
			b.ReportMetric(float64(totalEndToEndNs)/float64(b.N), "e2e_A_to_B_ns/op")
		})
	}
}

func newBenchTCPPair(tb testing.TB, ln net.Listener) (*net.TCPConn, *net.TCPConn) {
	tb.Helper()
	type res struct {
		c   net.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := ln.Accept()
		ch <- res{c: c, err: err}
	}()
	c1, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		tb.Fatalf("dial tcp: %v", err)
	}
	r := <-ch
	if r.err != nil {
		_ = c1.Close()
		tb.Fatalf("accept tcp: %v", r.err)
	}
	return c1.(*net.TCPConn), r.c.(*net.TCPConn)
}

func BenchmarkEgressPipeTCPConn(b *testing.B) {
	for _, tc := range []struct {
		name      string
		size      int
		streamSrc bool
	}{
		{"stream_to_tcp_1KiB", 1 << 10, true},
		{"stream_to_tcp_1MiB", 1 << 20, true},
		{"tcp_to_stream_1KiB", 1 << 10, false},
		{"tcp_to_stream_1MiB", 1 << 20, false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = ln.Close() }()

			payload := make([]byte, tc.size)
			for i := range payload {
				payload[i] = byte(i)
			}
			const slots = 16
			bufsA := make([]*[stream.MaxChunk]byte, slots)
			bufsB := make([]*[stream.MaxChunk]byte, slots)
			for i := range slots {
				bufsA[i] = new([stream.MaxChunk]byte)
				bufsB[i] = new([stream.MaxChunk]byte)
			}
			upDrain := make([]byte, stream.MaxChunk)
			peerDrain := make([]byte, stream.MaxChunk)
			b.SetBytes(int64(tc.size))
			b.ReportAllocs()
			b.ResetTimer()

			for range b.N {
				b.StopTimer()
				upPeer, upPipe := newBenchTCPPair(b, ln)
				pipeCtx, pipeCancel := context.WithCancel(context.Background())
				peerCtx, peerCancel := context.WithCancel(context.Background())
				sPipe, sPeer := newBenchStreamPairWithBuffers(pipeCtx, peerCtx, bufsA, bufsB)
				clientPipe := stream.NewConn("eg-pipe", sPipe, pipeCancel, nil)
				clientPeer := stream.NewConn("eg-peer", sPeer, peerCancel, nil)
				var (
					written      int
					writeErr     error
					received     int64
					readErr      error
					peerDrainErr error
				)
				b.StartTimer()

				var wg sync.WaitGroup
				wg.Add(3)
				go func() {
					defer wg.Done()
					pipe(clientPipe, upPipe)
				}()
				if tc.streamSrc {
					go func() {
						defer wg.Done()
						written, writeErr = clientPeer.Write(payload)
						_ = clientPeer.Close()
						for {
							if _, rerr := clientPeer.Read(peerDrain); rerr != nil {
								peerDrainErr = rerr
								break
							}
						}
					}()
					go func() {
						defer wg.Done()
						for {
							n, rerr := upPeer.Read(upDrain)
							received += int64(n)
							if rerr != nil {
								readErr = rerr
								break
							}
						}
						_ = upPeer.Close()
					}()
				} else {
					go func() {
						defer wg.Done()
						written, writeErr = upPeer.Write(payload)
						_ = upPeer.CloseWrite()
						for {
							if _, rerr := upPeer.Read(upDrain); rerr != nil {
								peerDrainErr = rerr
								break
							}
						}
						_ = upPeer.Close()
					}()
					go func() {
						defer wg.Done()
						for {
							n, rerr := clientPeer.Read(peerDrain)
							received += int64(n)
							if rerr != nil {
								readErr = rerr
								break
							}
						}
						_ = clientPeer.Close()
					}()
				}
				wg.Wait()

				b.StopTimer()
				_ = upPipe.Close()
				_ = upPeer.Close()
				_ = clientPipe.Close()
				_ = clientPeer.Close()
				pipeCancel()
				peerCancel()
				if writeErr != nil || written != tc.size {
					b.Fatalf("write: n=%d want=%d err=%v", written, tc.size, writeErr)
				}
				if (readErr != nil && !errors.Is(readErr, io.EOF)) || received != int64(tc.size) {
					b.Fatalf("read: n=%d want=%d err=%v", received, tc.size, readErr)
				}
				if peerDrainErr != nil && !errors.Is(peerDrainErr, io.EOF) {
					b.Fatalf("peer drain err=%v", peerDrainErr)
				}
			}
		})
	}

	b.Run("tcp_to_tcp_1MiB", func(b *testing.B) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			b.Fatal(err)
		}
		defer func() { _ = ln.Close() }()

		const size = 1 << 20
		payload := make([]byte, size)
		for i := range payload {
			payload[i] = byte(i)
		}
		clientDrain := make([]byte, stream.MaxChunk)
		upDrain := make([]byte, stream.MaxChunk)
		b.SetBytes(size)
		b.ReportAllocs()
		b.ResetTimer()

		for range b.N {
			b.StopTimer()
			clientPeer, clientPipe := newBenchTCPPair(b, ln)
			upPeer, upPipe := newBenchTCPPair(b, ln)
			var (
				written      int
				writeErr     error
				received     int64
				readErr      error
				peerDrainErr error
			)
			b.StartTimer()

			var wg sync.WaitGroup
			wg.Add(3)
			go func() {
				defer wg.Done()
				pipe(clientPipe, upPipe)
			}()
			go func() {
				defer wg.Done()
				written, writeErr = clientPeer.Write(payload)
				_ = clientPeer.CloseWrite()
				for {
					if _, rerr := clientPeer.Read(clientDrain); rerr != nil {
						peerDrainErr = rerr
						break
					}
				}
				_ = clientPeer.Close()
			}()
			go func() {
				defer wg.Done()
				for {
					n, rerr := upPeer.Read(upDrain)
					received += int64(n)
					if rerr != nil {
						readErr = rerr
						break
					}
				}
				_ = upPeer.Close()
			}()
			wg.Wait()

			b.StopTimer()
			_ = clientPipe.Close()
			_ = upPipe.Close()
			_ = clientPeer.Close()
			_ = upPeer.Close()
			if writeErr != nil || written != size {
				b.Fatalf("write: n=%d want=%d err=%v", written, size, writeErr)
			}
			if (readErr != nil && !errors.Is(readErr, io.EOF)) || received != int64(size) {
				b.Fatalf("read: n=%d want=%d err=%v", received, size, readErr)
			}
			if peerDrainErr != nil && !errors.Is(peerDrainErr, io.EOF) {
				b.Fatalf("peer drain err=%v", peerDrainErr)
			}
		}
	})
}
