package stream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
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

func TestAbortStateMatrixAndConcurrency(t *testing.T) {
	t.Run("abort_while_write_blocked_on_sendSem_is_immediate", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newStuck()
			var abortCalls atomic.Int32
			aborted := make(chan struct{})
			c := NewConn("abort-write", s, func() {
				abortCalls.Add(1)
				close(aborted)
				s.cancel()
			}, nil)

			writeErr := make(chan error, 1)
			go func() {
				_, err := c.Write([]byte("blocked"))
				writeErr <- err
			}()
			synctest.Wait()

			start := time.Now()
			if err := c.Abort(); err != nil {
				t.Fatalf("Abort: %v", err)
			}
			if elapsed := time.Since(start); elapsed != 0 {
				t.Fatalf("Abort blocked for %v while Write held sendSem, want 0", elapsed)
			}
			select {
			case <-aborted:
			default:
				t.Fatal("Abort must invoke abort callback immediately")
			}
			if err := <-writeErr; !errors.Is(err, net.ErrClosed) {
				t.Fatalf("blocked Write error = %v, want net.ErrClosed", err)
			}
			if _, err := c.Write([]byte("after")); !errors.Is(err, net.ErrClosed) {
				t.Fatalf("Write after Abort = %v, want net.ErrClosed", err)
			}
			if _, err := c.Read(make([]byte, 4)); !errors.Is(err, net.ErrClosed) {
				t.Fatalf("Read after Abort = %v, want net.ErrClosed", err)
			}
			closeStart := time.Now()
			if err := c.Close(); err != nil {
				t.Fatalf("Close after Abort: %v", err)
			}
			if elapsed := time.Since(closeStart); elapsed != 0 {
				t.Fatalf("Close after Abort blocked for %v, want 0", elapsed)
			}
			if got := abortCalls.Load(); got != 1 {
				t.Fatalf("abort callback calls = %d, want 1", got)
			}
		})
	})

	t.Run("abort_while_read_blocked_and_with_buffered_data", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newStuck()
			c := NewConn("abort-read", s, s.cancel, nil)
			readErr := make(chan error, 1)
			go func() {
				_, err := c.Read(make([]byte, 16))
				readErr <- err
			}()
			synctest.Wait()

			if err := c.Abort(); err != nil {
				t.Fatalf("Abort: %v", err)
			}
			if err := <-readErr; !errors.Is(err, net.ErrClosed) {
				t.Fatalf("blocked Read error = %v, want net.ErrClosed", err)
			}

			s2 := newStuck()
			s2.recv <- &tunnelv1.DataFrame{Data: []byte("abcdef")}
			c2 := NewConn("abort-buffered", s2, s2.cancel, nil)
			var p [2]byte
			if n, err := c2.Read(p[:]); err != nil || n != 2 {
				t.Fatalf("initial Read = %d, %v", n, err)
			}
			_ = c2.Abort()
			if _, err := c2.Read(p[:]); !errors.Is(err, net.ErrClosed) {
				t.Fatalf("Read with residual buffer after Abort = %v, want net.ErrClosed", err)
			}
		})
	})

	t.Run("abort_unblocks_concurrent_close", func(t *testing.T) {
		for _, mode := range []string{"close_waiting_sendSem", "close_waiting_fin"} {
			t.Run(mode, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s := newStuck()
					aborted := make(chan struct{})
					c := NewConn("abort-close-"+mode, s, func() { close(aborted) }, nil)
					defer s.cancel()

					var writeDone chan struct{}
					if mode == "close_waiting_sendSem" {
						writeDone = make(chan struct{})
						go func() {
							defer close(writeDone)
							_, _ = c.Write([]byte("hold-sem"))
						}()
						synctest.Wait()
					}

					closeDone := make(chan struct{})
					go func() {
						defer close(closeDone)
						_ = c.Close()
					}()
					synctest.Wait()

					start := time.Now()
					_ = c.Abort()
					synctest.Wait()
					select {
					case <-closeDone:
					default:
						t.Fatal("Abort did not immediately unblock concurrent Close")
					}
					if elapsed := time.Since(start); elapsed != 0 {
						t.Fatalf("unblocking Close took %v, want 0", elapsed)
					}
					select {
					case <-aborted:
					default:
						t.Fatal("abort callback did not run")
					}

					s.cancel()
					if writeDone != nil {
						<-writeDone
					}
					c.sendSem <- struct{}{}
					<-c.sendSem
				})
			})
		}
	})

	t.Run("abort_cancels_armed_grace_timer_after_close", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newStuck()
			s.sends = make(chan *tunnelv1.DataFrame, 4)
			aborted := make(chan struct{})
			c := NewConn("abort-grace", s, func() { close(aborted); s.cancel() }, func() {})

			within(t, time.Second, "Close", func() { _ = c.Close() })
			synctest.Wait()
			select {
			case <-aborted:
				t.Fatal("Close should still be in drainGrace before Abort")
			default:
			}

			_ = c.Abort()
			select {
			case <-aborted:
			default:
				t.Fatal("Abort must immediately fire abort callback and cancel graceTimer")
			}
			c.timerMu.Lock()
			hasTimers := c.readTimer != nil || c.writeTimer != nil || c.graceTimer != nil || c.stopGrace != nil
			c.timerMu.Unlock()
			if hasTimers {
				t.Fatal("Abort left active timers behind")
			}
		})
	})

	t.Run("concurrent_abort_close_write_deadline_race_free_and_nil_abort_safe", func(t *testing.T) {
		s := newStuck()
		var abortCalls atomic.Int32
		c := NewConn("race-abort", s, func() {
			abortCalls.Add(1)
			s.cancel()
		}, func() {})

		var wg sync.WaitGroup
		for range 8 {
			wg.Add(4)
			go func() {
				defer wg.Done()
				_ = c.Abort()
			}()
			go func() {
				defer wg.Done()
				_ = c.Close()
			}()
			go func() {
				defer wg.Done()
				_, _ = c.Write([]byte("concurrent-write"))
			}()
			go func() {
				defer wg.Done()
				_ = c.SetDeadline(time.Now().Add(time.Hour))
			}()
		}
		wg.Wait()

		if got := abortCalls.Load(); got != 1 {
			t.Fatalf("abort callback calls = %d, want 1", got)
		}
		c.timerMu.Lock()
		hasTimers := c.readTimer != nil || c.writeTimer != nil || c.graceTimer != nil || c.stopGrace != nil
		c.timerMu.Unlock()
		if hasTimers {
			t.Fatal("timers leaked after concurrent Abort + SetDeadline")
		}

		sNil := newStuck()
		defer sNil.cancel()
		cNil := NewConn("nil-abort", sNil, nil, nil)
		if err := cNil.Abort(); err != nil {
			t.Fatalf("Abort with nil callback: %v", err)
		}
		if err := cNil.Close(); err != nil {
			t.Fatalf("Close with nil callback: %v", err)
		}

		sClosed := newStuck()
		sClosed.sends = make(chan *tunnelv1.DataFrame, 4)
		defer sClosed.cancel()
		cClosed := NewConn("closed-write-deadline", sClosed, sClosed.cancel, func() {})
		if err := cClosed.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if err := cClosed.SetWriteDeadline(time.Now().Add(time.Hour)); err != nil {
			t.Fatalf("SetWriteDeadline after Close: %v", err)
		}
		cClosed.timerMu.Lock()
		wt := cClosed.writeTimer
		cClosed.timerMu.Unlock()
		if wt != nil {
			t.Fatal("SetWriteDeadline after Close must not arm writeTimer")
		}
		_ = cClosed.Abort()
	})

	t.Run("mark_peer_eof_fast_close_matrix", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			withHalfClose bool
			streamEOF     bool
			markFirst     bool
		}{
			{"server_fin_mark_first", false, false, true},
			{"server_fin_close_first", false, false, false},
			{"client_stream_eof_mark_first", true, true, true},
			{"client_stream_eof_close_first", true, true, false},
			{"client_fin_mark_first_drains_trailer", true, false, true},
			{"client_fin_close_first_drains_trailer", true, false, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s := &eofRecvStream{stuckStream: newStuck(), eofCh: make(chan error, 1)}
					s.sends = make(chan *tunnelv1.DataFrame, 4)
					aborted := make(chan struct{})
					var hc func()
					if tc.withHalfClose {
						hc = func() { s.eofCh <- io.EOF }
					}
					c := NewConn("mpe-"+tc.name, s, func() { close(aborted); s.cancel() }, hc)

					if tc.markFirst {
						c.MarkPeerEOF(tc.streamEOF)
						_ = c.Close()
					} else {
						_ = c.Close()
						synctest.Wait()
						c.MarkPeerEOF(tc.streamEOF)
					}
					synctest.Wait()
					select {
					case <-aborted:
					default:
						t.Fatal("MarkPeerEOF + Close did not trigger mutual-EOF fast close")
					}
				})
			})
		}
	})
}

func TestPipeTCPConnUsesPooledBuffersAndPreservesIntegrity(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	const size = 256 << 10
	up := make([]byte, size)
	down := make([]byte, size)
	for i := range size {
		up[i] = byte((i*17 + 5) & 0xff)
		down[i] = byte((i*31 + 9) & 0xff)
	}
	wantUp := sha256.Sum256(up)
	wantDown := sha256.Sum256(down)

	tcpPeer, tcpPipe := newTCPPair(t, ln)
	pipeCtx, pipeCancel := context.WithCancel(context.Background())
	defer pipeCancel()
	peerCtx, peerCancel := context.WithCancel(context.Background())
	defer peerCancel()
	sPipe, sPeer := newChanFrameStreamPair(pipeCtx, peerCtx)
	pipeStream := NewConn("pipe-int", sPipe, pipeCancel, nil)
	peerStream := NewConn("peer-int", sPeer, peerCancel, nil)

	pipeDone := make(chan struct{})
	go func() {
		defer close(pipeDone)
		Pipe(pipeStream, tcpPipe)
	}()

	gotUp := make([]byte, size)
	gotDown := make([]byte, size)
	errCh := make(chan error, 4)
	var ioWg sync.WaitGroup
	ioWg.Add(4)
	go func() {
		defer ioWg.Done()
		_, err := tcpPeer.Write(up)
		errCh <- err
	}()
	go func() {
		defer ioWg.Done()
		_, err := peerStream.Write(down)
		errCh <- err
	}()
	go func() {
		defer ioWg.Done()
		_, err := io.ReadFull(peerStream, gotUp)
		errCh <- err
	}()
	go func() {
		defer ioWg.Done()
		_, err := io.ReadFull(tcpPeer, gotDown)
		errCh <- err
	}()
	ioWg.Wait()
	_ = tcpPeer.Close()
	_ = peerStream.Close()
	<-pipeDone
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("Pipe transfer error: %v", err)
		}
	}
	if sum := sha256.Sum256(gotUp); !bytes.Equal(sum[:], wantUp[:]) {
		t.Fatal("TCP->stream payload mismatch")
	}
	if sum := sha256.Sum256(gotDown); !bytes.Equal(sum[:], wantDown[:]) {
		t.Fatal("stream->TCP payload mismatch")
	}

	t.Run("bypasses_readFrom_writeTo_on_peer_conn", func(t *testing.T) {
		pPeer, pTCP := newTCPPair(t, ln)
		spy := &pipeCopySpyConn{Conn: pTCP}
		ctxA, cancelA := context.WithCancel(context.Background())
		defer cancelA()
		ctxB, cancelB := context.WithCancel(context.Background())
		defer cancelB()
		fsA, fsB := newChanFrameStreamPair(ctxA, ctxB)
		sA := NewConn("spy-a", fsA, cancelA, nil)
		sB := NewConn("spy-b", fsB, cancelB, nil)

		done := make(chan struct{})
		go func() {
			defer close(done)
			Pipe(sA, spy)
		}()
		go func() {
			_, _ = pPeer.Write([]byte("hello"))
			_ = pPeer.CloseWrite()
			_, _ = io.Copy(io.Discard, pPeer)
			_ = pPeer.Close()
		}()
		got, err := io.ReadAll(sB)
		if err != nil || string(got) != "hello" {
			t.Fatalf("got %q, %v; want hello", got, err)
		}
		_ = sB.Close()
		<-done

		if spy.readFromCalls.Load() != 0 {
			t.Fatalf("ReadFrom called %d times (bypassed pipeBufPool)", spy.readFromCalls.Load())
		}
		if spy.writeToCalls.Load() != 0 {
			t.Fatalf("WriteTo called %d times (bypassed pipeBufPool)", spy.writeToCalls.Load())
		}
	})
}

type pipeCopySpyConn struct {
	net.Conn
	readFromCalls atomic.Int32
	writeToCalls  atomic.Int32
}

func (c *pipeCopySpyConn) ReadFrom(r io.Reader) (int64, error) {
	c.readFromCalls.Add(1)
	return io.Copy(onlyWriter{c.Conn}, r)
}

func (c *pipeCopySpyConn) WriteTo(w io.Writer) (int64, error) {
	c.writeToCalls.Add(1)
	return io.Copy(w, onlyReader{c.Conn})
}

func newUnixPair(tb testing.TB) (*net.UnixConn, *net.UnixConn) {
	tb.Helper()
	dir, err := os.MkdirTemp("/tmp", "og-u-*")
	if err != nil {
		tb.Fatalf("mkdirtemp: %v", err)
	}
	tb.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		tb.Fatalf("listen unix: %v", err)
	}
	tb.Cleanup(func() { _ = ln.Close() })
	type acceptRes struct {
		c   net.Conn
		err error
	}
	ch := make(chan acceptRes, 1)
	go func() {
		c, err := ln.Accept()
		ch <- acceptRes{c: c, err: err}
	}()
	c1, err := net.Dial("unix", sockPath)
	if err != nil {
		tb.Fatalf("dial unix: %v", err)
	}
	res := <-ch
	if res.err != nil {
		_ = c1.Close()
		tb.Fatalf("accept unix: %v", res.err)
	}
	return c1.(*net.UnixConn), res.c.(*net.UnixConn)
}

func TestPipeZeroCopyPairDetectionAndLifecycle(t *testing.T) {
	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tcpLn.Close() }()

	verifyNativePair := func(t *testing.T, peerA, pipeA, pipeB, peerB net.Conn, closeWriteA func() error) {
		t.Helper()
		if !supportsZeroCopyPair(pipeA, pipeB) {
			t.Fatalf("supportsZeroCopyPair(%T, %T) = false, want true", pipeA, pipeB)
		}
		payload := bytes.Repeat([]byte("zero-copy-payload-"), 2048)
		reply := bytes.Repeat([]byte("reverse-direction-"), 1024)
		wantFwd := sha256.Sum256(payload)
		wantRev := sha256.Sum256(reply)

		pipeDone := make(chan struct{})
		go func() {
			defer close(pipeDone)
			Pipe(pipeA, pipeB)
		}()

		gotFwd := make([]byte, len(payload))
		gotRev := make([]byte, len(reply))
		errCh := make(chan error, 4)
		var ioWg sync.WaitGroup
		ioWg.Add(4)
		go func() {
			defer ioWg.Done()
			_, err := peerA.Write(payload)
			errCh <- err
		}()
		go func() {
			defer ioWg.Done()
			_, err := peerB.Write(reply)
			errCh <- err
		}()
		go func() {
			defer ioWg.Done()
			_, err := io.ReadFull(peerB, gotFwd)
			errCh <- err
		}()
		go func() {
			defer ioWg.Done()
			_, err := io.ReadFull(peerA, gotRev)
			errCh <- err
		}()
		ioWg.Wait()
		close(errCh)
		for err := range errCh {
			if err != nil {
				t.Fatalf("bidirectional transfer error: %v", err)
			}
		}
		if sum := sha256.Sum256(gotFwd); !bytes.Equal(sum[:], wantFwd[:]) {
			t.Fatal("forward payload mismatch")
		}
		if sum := sha256.Sum256(gotRev); !bytes.Equal(sum[:], wantRev[:]) {
			t.Fatal("reverse payload mismatch")
		}

		if err := closeWriteA(); err != nil {
			t.Fatalf("closeWriteA: %v", err)
		}
		select {
		case <-pipeDone:
		case <-time.After(time.Second):
			t.Fatal("Pipe did not close both directions after first-direction EOF")
		}
		var b [1]byte
		if _, err := peerB.Read(b[:]); !errors.Is(err, io.EOF) {
			t.Fatalf("peerB.Read after first-direction EOF = %v, want io.EOF", err)
		}
		if _, err := peerA.Read(b[:]); !errors.Is(err, io.EOF) {
			t.Fatalf("peerA.Read after Pipe closed both ends = %v, want io.EOF", err)
		}
		_ = peerA.Close()
		_ = peerB.Close()
	}

	t.Run("tcp_to_tcp", func(t *testing.T) {
		peerA, pipeA := newTCPPair(t, tcpLn)
		peerB, pipeB := newTCPPair(t, tcpLn)
		verifyNativePair(t, peerA, pipeA, pipeB, peerB, peerA.CloseWrite)
	})

	t.Run("unix_to_unix", func(t *testing.T) {
		peerA, pipeA := newUnixPair(t)
		peerB, pipeB := newUnixPair(t)
		verifyNativePair(t, peerA, pipeA, pipeB, peerB, peerA.CloseWrite)
	})

	t.Run("tcp_to_unix", func(t *testing.T) {
		peerA, pipeA := newTCPPair(t, tcpLn)
		peerB, pipeB := newUnixPair(t)
		verifyNativePair(t, peerA, pipeA, pipeB, peerB, peerA.CloseWrite)
	})

	t.Run("wrapped_conn_with_tcp_uses_pooled_path", func(t *testing.T) {
		peerA, rawA := newTCPPair(t, tcpLn)
		peerB, pipeB := newTCPPair(t, tcpLn)
		spyA := &pipeCopySpyConn{Conn: rawA}
		if supportsZeroCopyPair(spyA, pipeB) {
			t.Fatal("supportsZeroCopyPair(wrapped, *net.TCPConn) must be false")
		}
		pipeDone := make(chan struct{})
		go func() {
			defer close(pipeDone)
			Pipe(spyA, pipeB)
		}()
		go func() {
			_, _ = peerA.Write([]byte("wrapped-ok"))
			_ = peerA.CloseWrite()
			_, _ = io.Copy(io.Discard, peerA)
			_ = peerA.Close()
		}()
		got, err := io.ReadAll(peerB)
		_ = peerB.Close()
		if err != nil || string(got) != "wrapped-ok" {
			t.Fatalf("got %q, %v; want wrapped-ok", got, err)
		}
		<-pipeDone
		if spyA.readFromCalls.Load() != 0 || spyA.writeToCalls.Load() != 0 {
			t.Fatalf("wrapped pair called ReadFrom=%d WriteTo=%d, want 0/0", spyA.readFromCalls.Load(), spyA.writeToCalls.Load())
		}
	})
}
