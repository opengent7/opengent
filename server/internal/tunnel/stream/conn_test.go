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

// stuckStream 模拟流控阻塞：Send 一直阻塞，Recv 在没有数据时阻塞，直到流被中止（context 取消）。
type stuckStream struct {
	ctx    context.Context
	cancel context.CancelFunc
	recv   chan *tunnelv1.DataFrame
	sends  chan *tunnelv1.DataFrame // 非 nil 时 Send 写入这里而不是阻塞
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
	s := newStuck()
	aborted := make(chan struct{})
	c := NewConn("s1", s, func() { close(aborted); s.cancel() }, nil)

	writeErr := make(chan error, 1)
	go func() {
		_, err := c.Write([]byte("blocked by flow control"))
		writeErr <- err
	}()
	time.Sleep(50 * time.Millisecond) // 让 Write 先阻塞在 Send 上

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
	_ = c.Close() // 重复关闭是安全的
}

func TestCloseIsBoundedWhileFinIsBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newStuck()
		defer s.cancel()
		aborted := make(chan struct{})
		// 服务端的 abort 只通知 RPC 处理函数退出；Close 返回后，gRPC 才取消流。
		c := NewConn("blocked-fin", s, func() { close(aborted) }, nil)
		start := time.Now()
		within(t, drainGrace+time.Second, "Close with a blocked fin", func() { _ = c.Close() })
		if elapsed := time.Since(start); elapsed != drainGrace {
			t.Fatalf("blocked fin budget: got %v, want %v", elapsed, drainGrace)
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
		// 先等待持锁的 Write；它完成后，FIN 应获得独立的发送预算。
		time.Sleep(finTimeout / 2)
		if f := <-s.sends; string(f.GetData()) != "first" {
			t.Fatalf("first frame: %v", f)
		}
		if err := <-writeDone; err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(drainGrace - finTimeout/4)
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
	case <-time.After(drainGrace / 2):
	}
	select {
	case <-aborted:
	case <-time.After(drainGrace * 2):
		t.Fatal("stream must be released after the drain grace")
	}
}

func TestReadDeadline(t *testing.T) {
	s := newStuck()
	c := NewConn("s3", s, s.cancel, nil)
	_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	var err error
	within(t, time.Second, "Read with a deadline", func() { _, err = c.Read(make([]byte, 8)) })
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

func TestWriteDeadline(t *testing.T) {
	s := newStuck()
	c := NewConn("s4", s, s.cancel, nil)
	_ = c.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	var err error
	within(t, time.Second, "Write with a deadline", func() { _, err = c.Write([]byte("x")) })
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

func TestDeadlineCanBeCleared(t *testing.T) {
	s := newStuck()
	c := NewConn("s5", s, s.cancel, nil)
	_ = c.SetDeadline(time.Now().Add(100 * time.Millisecond))
	_ = c.SetDeadline(time.Time{})
	time.Sleep(200 * time.Millisecond)
	s.recv <- &tunnelv1.DataFrame{Data: []byte("ok"), Fin: true}
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ok" {
		t.Fatalf("cleared deadline must not fire: %q %v", buf, err)
	}
}

func TestStreamCancellationUnblocksRead(t *testing.T) {
	s := newStuck()
	c := NewConn("s6", s, s.cancel, nil)
	go func() { time.Sleep(50 * time.Millisecond); s.cancel() }()
	var err error
	within(t, time.Second, "Read after cancellation", func() { _, err = c.Read(make([]byte, 8)) })
	if err == nil {
		t.Fatal("Read must fail once the stream is cancelled")
	}
}
