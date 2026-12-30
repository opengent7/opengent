package stream

import (
	"context"
	"errors"
	"io"
	"net"
	"runtime"
	"sync"
	"testing"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type benchAborter interface {
	Abort() error
}

func benchForceClose(c *Conn) error {
	if a, ok := any(c).(benchAborter); ok {
		return a.Abort()
	}
	return c.Close()
}

func BenchmarkStreamConnForceClose(b *testing.B) {
	b.Run("normal_unblocked", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			b.StopTimer()
			s := newStuck()
			s.sends = make(chan *tunnelv1.DataFrame, 4)
			s.recv <- &tunnelv1.DataFrame{Fin: true}
			aborted := make(chan struct{})
			c := NewConn("fast", s, func() { close(aborted); s.cancel() }, nil)
			_, _ = c.Read(make([]byte, 1))
			b.StartTimer()

			_ = benchForceClose(c)
			<-aborted

			b.StopTimer()
			s.cancel()
		}
	})

	b.Run("bad_stalled_sendSem", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			b.StopTimer()
			s := newStuck()
			aborted := make(chan struct{})
			c := NewConn("stalled-sem", s, func() { close(aborted); s.cancel() }, nil)
			writeDone := make(chan struct{})
			started := make(chan struct{})
			go func() {
				defer close(writeDone)
				close(started)
				_, _ = c.Write([]byte("blocked"))
			}()
			<-started
			for len(c.sendSem) == 0 {
				runtime.Gosched()
			}
			b.StartTimer()

			_ = benchForceClose(c)
			<-aborted

			b.StopTimer()
			<-writeDone
		}
	})

	b.Run("bad_stalled_fin", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			b.StopTimer()
			s := newStuck()
			aborted := make(chan struct{})
			c := NewConn("stalled-fin", s, func() { close(aborted); s.cancel() }, nil)
			b.StartTimer()

			_ = benchForceClose(c)
			<-aborted

			b.StopTimer()
			c.sendSem <- struct{}{}
			<-c.sendSem
		}
	})
}

type frameSlot struct {
	buf    *[MaxChunk]byte
	data   []byte
	fin    bool
	errStr string
}

type chanFrameStream struct {
	ctx      context.Context
	send     chan frameSlot
	recv     chan frameSlot
	sendFree chan *[MaxChunk]byte
	recvFree chan *[MaxChunk]byte
	lastBuf  *[MaxChunk]byte
}

func newChanFrameStreamPairWithBuffers(ctxA, ctxB context.Context, bufsA, bufsB []*[MaxChunk]byte) (*chanFrameStream, *chanFrameStream) {
	slots := len(bufsA)
	a2b := make(chan frameSlot, slots)
	b2a := make(chan frameSlot, slots)
	freeA := make(chan *[MaxChunk]byte, slots)
	freeB := make(chan *[MaxChunk]byte, slots)
	for i := range slots {
		freeA <- bufsA[i]
		freeB <- bufsB[i]
	}
	sA := &chanFrameStream{ctx: ctxA, send: a2b, recv: b2a, sendFree: freeA, recvFree: freeB}
	sB := &chanFrameStream{ctx: ctxB, send: b2a, recv: a2b, sendFree: freeB, recvFree: freeA}
	return sA, sB
}

func newChanFrameStreamPair(ctxA, ctxB context.Context) (*chanFrameStream, *chanFrameStream) {
	const slots = 16
	bufsA := make([]*[MaxChunk]byte, slots)
	bufsB := make([]*[MaxChunk]byte, slots)
	for i := range slots {
		bufsA[i] = new([MaxChunk]byte)
		bufsB[i] = new([MaxChunk]byte)
	}
	return newChanFrameStreamPairWithBuffers(ctxA, ctxB, bufsA, bufsB)
}

func (s *chanFrameStream) Send(f *tunnelv1.DataFrame) error {
	var slot frameSlot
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

func (s *chanFrameStream) Recv() (*tunnelv1.DataFrame, error) {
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

func (s *chanFrameStream) Context() context.Context { return s.ctx }

func newTCPPair(tb testing.TB, ln net.Listener) (*net.TCPConn, *net.TCPConn) {
	tb.Helper()
	type acceptRes struct {
		c   net.Conn
		err error
	}
	ch := make(chan acceptRes, 1)
	go func() {
		c, err := ln.Accept()
		ch <- acceptRes{c: c, err: err}
	}()
	c1, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		tb.Fatalf("dial loopback tcp: %v", err)
	}
	res := <-ch
	if res.err != nil {
		_ = c1.Close()
		tb.Fatalf("accept loopback tcp: %v", res.err)
	}
	return c1.(*net.TCPConn), res.c.(*net.TCPConn)
}

func BenchmarkStreamPipeTCPConn(b *testing.B) {
	for _, tc := range []struct {
		name      string
		size      int
		streamSrc bool
	}{
		{"tcp_to_stream_1KiB", 1 << 10, false},
		{"tcp_to_stream_1MiB", 1 << 20, false},
		{"stream_to_tcp_1KiB", 1 << 10, true},
		{"stream_to_tcp_1MiB", 1 << 20, true},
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
			bufsA := make([]*[MaxChunk]byte, slots)
			bufsB := make([]*[MaxChunk]byte, slots)
			for i := range slots {
				bufsA[i] = new([MaxChunk]byte)
				bufsB[i] = new([MaxChunk]byte)
			}
			tcpDrain := make([]byte, MaxChunk)
			streamDrain := make([]byte, MaxChunk)
			b.SetBytes(int64(tc.size))
			b.ReportAllocs()
			b.ResetTimer()

			for range b.N {
				b.StopTimer()
				tcpPeer, tcpPipe := newTCPPair(b, ln)
				pipeCtx, pipeCancel := context.WithCancel(context.Background())
				peerCtx, peerCancel := context.WithCancel(context.Background())
				sPipe, sPeer := newChanFrameStreamPairWithBuffers(pipeCtx, peerCtx, bufsA, bufsB)
				pipeStreamConn := NewConn("pipe", sPipe, pipeCancel, nil)
				peerStreamConn := NewConn("peer", sPeer, peerCancel, nil)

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
					Pipe(pipeStreamConn, tcpPipe)
				}()
				if tc.streamSrc {
					go func() {
						defer wg.Done()
						written, writeErr = peerStreamConn.Write(payload)
						_ = peerStreamConn.Close()
						for {
							if _, rerr := peerStreamConn.Read(streamDrain); rerr != nil {
								peerDrainErr = rerr
								break
							}
						}
					}()
					go func() {
						defer wg.Done()
						for {
							n, rerr := tcpPeer.Read(tcpDrain)
							received += int64(n)
							if rerr != nil {
								readErr = rerr
								break
							}
						}
						_ = tcpPeer.Close()
					}()
				} else {
					go func() {
						defer wg.Done()
						written, writeErr = tcpPeer.Write(payload)
						_ = tcpPeer.CloseWrite()
						for {
							if _, rerr := tcpPeer.Read(tcpDrain); rerr != nil {
								peerDrainErr = rerr
								break
							}
						}
						_ = tcpPeer.Close()
					}()
					go func() {
						defer wg.Done()
						for {
							n, rerr := peerStreamConn.Read(streamDrain)
							received += int64(n)
							if rerr != nil {
								readErr = rerr
								break
							}
						}
						_ = peerStreamConn.Close()
					}()
				}
				wg.Wait()

				b.StopTimer()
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
		drainA := make([]byte, MaxChunk)
		drainB := make([]byte, MaxChunk)
		b.SetBytes(size)
		b.ReportAllocs()
		b.ResetTimer()

		for range b.N {
			b.StopTimer()
			peerA, pipeA := newTCPPair(b, ln)
			peerB, pipeB := newTCPPair(b, ln)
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
				Pipe(pipeA, pipeB)
			}()
			go func() {
				defer wg.Done()
				written, writeErr = peerA.Write(payload)
				_ = peerA.CloseWrite()
				for {
					if _, rerr := peerA.Read(drainA); rerr != nil {
						peerDrainErr = rerr
						break
					}
				}
				_ = peerA.Close()
			}()
			go func() {
				defer wg.Done()
				for {
					n, rerr := peerB.Read(drainB)
					received += int64(n)
					if rerr != nil {
						readErr = rerr
						break
					}
				}
				_ = peerB.Close()
			}()
			wg.Wait()

			b.StopTimer()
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
