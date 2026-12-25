package stream

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type stuckStream struct {
	ctx    context.Context
	cancel context.CancelFunc
	recv   chan *tunnelv1.DataFrame
	sends  chan *tunnelv1.DataFrame
}

func newStuck() *stuckStream {
	ctx, cancel := context.WithCancel(context.Background())
	return &stuckStream{ctx: ctx, cancel: cancel, recv: make(chan *tunnelv1.DataFrame, 4)}
}

func (s *stuckStream) Send(f *tunnelv1.DataFrame) error {
	if s.sends != nil {
		select {
		case s.sends <- f:
			return nil
		case <-s.ctx.Done():
			return s.ctx.Err()
		}
	}
	<-s.ctx.Done()
	return s.ctx.Err()
}

func (s *stuckStream) Recv() (*tunnelv1.DataFrame, error) {
	select {
	case f := <-s.recv:
		return f, nil
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

func (s *stuckStream) Context() context.Context { return s.ctx }

func within(t *testing.T, d time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { fn(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not return within %v", what, d)
	}
}

func TestCloseIsBoundedWhileWriteIsBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newStuck()
		aborted := make(chan struct{})
		c := NewConn("s1", s, func() { close(aborted); s.cancel() }, nil)

		writeErr := make(chan error, 1)
		go func() {
			_, err := c.Write([]byte("blocked by flow control"))
			writeErr <- err
		}()
		synctest.Wait()

		within(t, finTimeout+time.Second, "Close", func() { _ = c.Close() })
		select {
		case <-aborted:
		case <-time.After(time.Second):
			t.Fatal("Close must abort the stream when fin cannot be sent")
		}
		select {
		case err := <-writeErr:
			if !errors.Is(err, net.ErrClosed) {
				t.Fatalf("blocked Write must fail with net.ErrClosed, got %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("blocked Write was not released")
		}
		if _, err := c.Write([]byte("x")); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Write after Close: %v", err)
		}
		_ = c.Close()
	})
}

func TestCloseIsBoundedWhileFinIsBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		grace := currentDrainGrace()
		s := newStuck()
		defer s.cancel()
		aborted := make(chan struct{})
		c := NewConn("blocked-fin", s, func() { close(aborted) }, nil)
		start := time.Now()
		within(t, grace+time.Second, "Close with a blocked fin", func() { _ = c.Close() })
		if elapsed := time.Since(start); elapsed != grace {
			t.Fatalf("blocked fin budget: got %v, want %v", elapsed, grace)
		}
		select {
		case <-aborted:
		default:
			t.Fatal("Close must abort the stream when fin itself cannot be sent")
		}
		s.cancel()
		within(t, time.Second, "fin sender exit", func() {
			c.sendSem <- struct{}{}
			<-c.sendSem
		})
	})
}

func TestCloseWaitsForSlowFinAfterWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		grace := currentDrainGrace()
		s := newStuck()
		defer s.cancel()
		s.sends = make(chan *tunnelv1.DataFrame, 1)
		c := NewConn("slow-fin", s, s.cancel, nil)
		if _, err := c.Write([]byte("first")); err != nil {
			t.Fatal(err)
		}
		writeDone := make(chan error, 1)
		go func() {
			_, err := c.Write([]byte("last"))
			writeDone <- err
		}()
		synctest.Wait()
		closeDone := make(chan struct{})
		go func() { _ = c.Close(); close(closeDone) }()
		synctest.Wait()
		time.Sleep(finTimeout / 2)
		if f := <-s.sends; string(f.GetData()) != "first" {
			t.Fatalf("first frame: %v", f)
		}
		if err := <-writeDone; err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(grace - finTimeout/4)
		synctest.Wait()
		select {
		case <-closeDone:
			t.Fatal("Close aborted a healthy stream before the slow receiver drained its data")
		default:
		}
		if f := <-s.sends; string(f.GetData()) != "last" {
			t.Fatalf("last frame: %v", f)
		}
		within(t, time.Second, "Close after receiver resumes", func() { <-closeDone })
		if f := <-s.sends; !f.GetFin() {
			t.Fatalf("Close must send fin after all data, got %v", f)
		}
		if err := s.ctx.Err(); err != nil {
			t.Fatalf("stream aborted before drain grace: %v", err)
		}
	})
}

func TestStreamCancellationUnblocksClose(t *testing.T) {
	for _, name := range []string{"blocked write", "blocked fin"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newStuck()
				defer s.cancel()
				c := NewConn("cancel-close", s, s.cancel, nil)
				if name == "blocked write" {
					go func() { _, _ = c.Write([]byte("blocked")) }()
					synctest.Wait()
				}
				done := make(chan struct{})
				go func() { _ = c.Close(); close(done) }()
				synctest.Wait()
				s.cancel()
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("stream cancellation must unblock Close without waiting for its timer")
				}
			})
		})
	}
}

func TestCloseSendsFinAndDrainsGracefully(t *testing.T) {
	t.Cleanup(SetDrainGraceForTest(50 * time.Millisecond))
	grace := currentDrainGrace()
	s := newStuck()
	s.sends = make(chan *tunnelv1.DataFrame, 4)
	aborted := make(chan struct{})
	halfClosed := false
	c := NewConn("s2", s, func() { close(aborted) }, func() { halfClosed = true })
	within(t, time.Second, "Close", func() { _ = c.Close() })
	if f := <-s.sends; !f.GetFin() {
		t.Fatalf("Close must send fin, got %v", f)
	}
	if !halfClosed {
		t.Fatal("half-close callback must run after fin")
	}
	select {
	case <-aborted:
		t.Fatal("after a successful fin the stream is aborted only after the drain grace")
	case <-time.After(grace / 2):
	}
	select {
	case <-aborted:
	case <-time.After(grace * 4):
		t.Fatal("stream must be released after the drain grace")
	}
}

func TestReadDeadline(t *testing.T) {
	s := newStuck()
	c := NewConn("s3", s, s.cancel, nil)
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	var err error
	within(t, time.Second, "Read with a deadline", func() { _, err = c.Read(make([]byte, 8)) })
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

func TestWriteDeadline(t *testing.T) {
	s := newStuck()
	c := NewConn("s4", s, s.cancel, nil)
	_ = c.SetWriteDeadline(time.Now().Add(20 * time.Millisecond))
	var err error
	within(t, time.Second, "Write with a deadline", func() { _, err = c.Write([]byte("x")) })
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

func TestDeadlineCanBeCleared(t *testing.T) {
	s := newStuck()
	c := NewConn("s5", s, s.cancel, nil)
	_ = c.SetDeadline(time.Now().Add(20 * time.Millisecond))
	_ = c.SetDeadline(time.Time{})
	time.Sleep(40 * time.Millisecond)
	s.recv <- &tunnelv1.DataFrame{Data: []byte("ok"), Fin: true}
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ok" {
		t.Fatalf("cleared deadline must not fire: %q %v", buf, err)
	}
}

func TestStreamCancellationUnblocksRead(t *testing.T) {
	s := newStuck()
	c := NewConn("s6", s, s.cancel, nil)
	go func() { time.Sleep(15 * time.Millisecond); s.cancel() }()
	var err error
	within(t, time.Second, "Read after cancellation", func() { _, err = c.Read(make([]byte, 8)) })
	if err == nil {
		t.Fatal("Read must fail once the stream is cancelled")
	}
}

func TestServerMutualFinFastCloseBothOrders(t *testing.T) {
	t.Run("peer_fin_then_local_close", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newStuck()
			s.sends = make(chan *tunnelv1.DataFrame, 4)
			aborted := make(chan struct{})
			c := NewConn("mf1", s, func() { close(aborted) }, nil)

			s.recv <- &tunnelv1.DataFrame{Data: []byte("final-payload"), Fin: true}
			buf := make([]byte, 32)
			n, err := c.Read(buf)
			if err != nil || string(buf[:n]) != "final-payload" {
				t.Fatalf("Read = %q %v", buf[:n], err)
			}
			if _, err := c.Read(buf); !errors.Is(err, io.EOF) {
				t.Fatalf("second Read = %v, want io.EOF", err)
			}

			start := time.Now()
			within(t, time.Second, "Close", func() { _ = c.Close() })
			select {
			case <-aborted:
			default:
				t.Fatal("server Conn must abort immediately on mutual FIN without waiting for drain grace")
			}
			if elapsed := time.Since(start); elapsed >= currentDrainGrace() {
				t.Fatalf("fast close took %v, expected < %v", elapsed, currentDrainGrace())
			}
			if f := <-s.sends; !f.GetFin() {
				t.Fatalf("expected Fin frame, got %v", f)
			}
		})
	})

	t.Run("local_close_then_peer_writes_500ms_then_fin", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newStuck()
			s.sends = make(chan *tunnelv1.DataFrame, 4)
			aborted := make(chan struct{})
			c := NewConn("mf2", s, func() { close(aborted) }, nil)

			within(t, time.Second, "Close", func() { _ = c.Close() })
			if f := <-s.sends; !f.GetFin() {
				t.Fatalf("expected Fin frame, got %v", f)
			}

			var got []byte
			readDone := make(chan error, 1)
			go func() {
				b, err := io.ReadAll(c)
				got = b
				readDone <- err
			}()

			for range 5 {
				time.Sleep(100 * time.Millisecond)
				synctest.Wait()
				select {
				case <-aborted:
					t.Fatal("half-closed stream aborted early while peer was still writing")
				default:
				}
				s.recv <- &tunnelv1.DataFrame{Data: []byte("chunk")}
			}
			s.recv <- &tunnelv1.DataFrame{Data: []byte("-end"), Fin: true}
			synctest.Wait()

			if err := <-readDone; err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if string(got) != "chunkchunkchunkchunkchunk-end" {
				t.Fatalf("got %q, want all half-closed payload bytes", got)
			}
			select {
			case <-aborted:
			default:
				t.Fatal("server Conn must abort immediately once peer FIN arrives after local Close")
			}
		})
	})

	t.Run("payload_with_fin_not_truncated_when_small_buffer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newStuck()
			s.sends = make(chan *tunnelv1.DataFrame, 4)
			aborted := make(chan struct{})
			c := NewConn("mf3", s, func() { close(aborted) }, nil)

			within(t, time.Second, "Close", func() { _ = c.Close() })
			s.recv <- &tunnelv1.DataFrame{Data: []byte("abcdef"), Fin: true}

			p1 := make([]byte, 2)
			n, err := c.Read(p1)
			if err != nil || string(p1[:n]) != "ab" {
				t.Fatalf("first small Read = %q %v", p1[:n], err)
			}
			select {
			case <-aborted:
			default:
				t.Fatal("expected immediate abort after peer Fin frame buffered")
			}
			rest, err := io.ReadAll(c)
			if err != nil || string(rest) != "cdef" {
				t.Fatalf("remaining ReadAll = %q %v", rest, err)
			}
		})
	})
}

type eofRecvStream struct {
	*stuckStream
	eofCh chan error
}

func (e *eofRecvStream) Recv() (*tunnelv1.DataFrame, error) {
	select {
	case f := <-e.recv:
		return f, nil
	default:
	}
	select {
	case f := <-e.recv:
		return f, nil
	case err := <-e.eofCh:
		return nil, err
	case <-e.ctx.Done():
		return nil, e.ctx.Err()
	}
}

func TestClientMutualFinWaitsForTrailerWithoutRSTAndBoundsStalledPeer(t *testing.T) {
	t.Run("clean_trailer_fast_close", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := &eofRecvStream{stuckStream: newStuck(), eofCh: make(chan error, 1)}
			s.sends = make(chan *tunnelv1.DataFrame, 4)
			aborted := make(chan struct{})
			halfClosed := false
			c := NewConn("cmf1", s, func() { close(aborted); s.cancel() }, func() { halfClosed = true })

			s.recv <- &tunnelv1.DataFrame{Data: []byte("ok"), Fin: true}
			buf := make([]byte, 8)
			if n, err := c.Read(buf); err != nil || string(buf[:n]) != "ok" {
				t.Fatalf("Read = %q %v", buf[:n], err)
			}

			within(t, time.Second, "Close", func() { _ = c.Close() })
			if !halfClosed {
				t.Fatal("halfClose must run")
			}
			synctest.Wait()
			select {
			case <-aborted:
				t.Fatal("client Conn must wait for clean server EOF trailer instead of racing RST_STREAM")
			default:
			}

			s.eofCh <- io.EOF
			synctest.Wait()
			select {
			case <-aborted:
			default:
				t.Fatal("client Conn must abort immediately once server EOF trailer arrives")
			}
		})
	})

	t.Run("stalled_server_trailer_bounded_by_drain_grace", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			grace := currentDrainGrace()
			s := &eofRecvStream{stuckStream: newStuck(), eofCh: make(chan error, 1)}
			s.sends = make(chan *tunnelv1.DataFrame, 4)
			aborted := make(chan struct{})
			c := NewConn("cmf2", s, func() { close(aborted); s.cancel() }, func() {})

			s.recv <- &tunnelv1.DataFrame{Fin: true}
			_, _ = c.Read(make([]byte, 8))

			start := time.Now()
			within(t, time.Second, "Close", func() { _ = c.Close() })
			time.Sleep(grace / 2)
			synctest.Wait()
			select {
			case <-aborted:
				t.Fatal("client Conn aborted before drain grace on stalled trailer")
			default:
			}
			time.Sleep(grace)
			synctest.Wait()
			select {
			case <-aborted:
			default:
				t.Fatal("client Conn must abort after drain grace if server trailer stalls")
			}
			if elapsed := time.Since(start); elapsed < grace {
				t.Fatalf("elapsed = %v, want >= %v", elapsed, grace)
			}
		})
	})
}
