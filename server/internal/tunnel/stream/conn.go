package stream

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	MaxChunk = 32 * 1024
	// Close 等待发送锁的上限，超时直接中止流防流控死锁。
	finTimeout = time.Second
)

// 发送 fin 后留给对端读完余量数据的宽限时间（默认 2s，测试可通过 SetDrainGraceForTest 缩短）。
var drainGraceNanos atomic.Int64

func init() {
	drainGraceNanos.Store(int64(2 * time.Second))
}

func currentDrainGrace() time.Duration {
	return time.Duration(drainGraceNanos.Load())
}

// SetDrainGraceForTest overrides the FIN drain grace duration in a race-free way and returns a restore function.
func SetDrainGraceForTest(d time.Duration) func() {
	prev := drainGraceNanos.Swap(int64(d))
	return func() { drainGraceNanos.Store(prev) }
}

type FrameStream interface {
	// 须串行调用，以取消底层流解除阻塞。
	Send(*tunnelv1.DataFrame) error
	Recv() (*tunnelv1.DataFrame, error)
	// 底层 RPC 生命周期，非单次读写超时。
	Context() context.Context
}

// 将 OpenData 流适配为 net.Conn：Read 仅单协程调用，Write 可并发串行发送；Close 有界返回。
// 读写超时是终结性的，触发即中止底层流，后续读写返回 os.ErrDeadlineExceeded。
type Conn struct {
	id     string
	stream FrameStream
	// 中止底层流（客户端 cancel ctx / 服务端退出 handler），须幂等。
	abort     func()
	halfClose func()

	sendSem  chan struct{} // 一格信号量串行化 Send（gRPC 流禁止并发 Send）
	closed   chan struct{}
	once     sync.Once
	deadline atomic.Bool

	timerMu    sync.Mutex
	readTimer  *time.Timer
	writeTimer *time.Timer
	graceTimer *time.Timer
	stopGrace  func() bool
	buf        []byte
	rerr       error
}

func NewConn(id string, s FrameStream, abort, halfClose func()) *Conn {
	var once sync.Once
	c := &Conn{
		id: id, stream: s, halfClose: halfClose,
		sendSem: make(chan struct{}, 1), closed: make(chan struct{}),
	}
	c.abort = func() {
		c.stopGraceTimer()
		once.Do(abort)
	}
	return c
}

func (c *Conn) stopGraceTimer() {
	c.timerMu.Lock()
	tm, stop := c.graceTimer, c.stopGrace
	c.graceTimer, c.stopGrace = nil, nil
	c.timerMu.Unlock()
	if tm != nil {
		tm.Stop()
	}
	if stop != nil {
		stop()
	}
}

func (c *Conn) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

func (c *Conn) ioErr(err error) error {
	switch {
	case c.deadline.Load():
		return os.ErrDeadlineExceeded
	case c.isClosed():
		return net.ErrClosed
	}
	return err
}

func (c *Conn) Read(p []byte) (int, error) {
	for len(c.buf) == 0 {
		if c.rerr != nil {
			return 0, c.rerr
		}
		if c.deadline.Load() {
			return 0, os.ErrDeadlineExceeded
		}
		f, err := c.stream.Recv()
		switch {
		case errors.Is(err, io.EOF):
			c.rerr = io.EOF
		case err != nil:
			return 0, c.ioErr(err)
		case f.GetError() != "":
			c.rerr = errors.New("tunnel stream: " + f.GetError())
		default:
			c.buf = f.GetData()
			if f.GetFin() {
				// 先交付本帧数据，下一次 Read 返回 EOF。
				c.rerr = io.EOF
			}
		}
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

func (c *Conn) Write(p []byte) (int, error) {
	if c.deadline.Load() {
		return 0, os.ErrDeadlineExceeded
	}
	select {
	case c.sendSem <- struct{}{}:
	case <-c.closed:
		return 0, net.ErrClosed
	}
	defer func() { <-c.sendSem }()
	if c.isClosed() {
		return 0, net.ErrClosed
	}
	written := 0
	for len(p) > 0 {
		n := min(len(p), MaxChunk)
		if err := c.stream.Send(&tunnelv1.DataFrame{StreamId: c.id, Data: p[:n]}); err != nil {
			return written, c.ioErr(err)
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

func (c *Conn) Close() error {
	c.once.Do(func() {
		close(c.closed)
		c.StopTimers()
		timer := time.NewTimer(finTimeout)
		defer timer.Stop()
		finSent := false
		grace := currentDrainGrace()
		select {
		case c.sendSem <- struct{}{}:
			// 给慢接收端独立预算恢复 FIN 发送（前序数据可能耗尽流控窗口）。
			timer.Reset(grace)
			// FIN 也可能被流控阻塞；须先让 Close 返回，gRPC 才会结束服务端流并解除 Send 阻塞。
			sent := make(chan bool, 1)
			go func() {
				defer func() { <-c.sendSem }()
				sent <- c.stream.Send(&tunnelv1.DataFrame{StreamId: c.id, Fin: true}) == nil
			}()
			select {
			case finSent = <-sent:
			case <-timer.C:
			case <-c.stream.Context().Done():
			}
		case <-timer.C:
		case <-c.stream.Context().Done():
		}
		if finSent {
			if c.halfClose != nil {
				c.halfClose()
			}
			c.timerMu.Lock()
			if c.stream.Context().Err() == nil {
				c.graceTimer = time.AfterFunc(grace, c.abort)
				c.stopGrace = context.AfterFunc(c.stream.Context(), c.stopGraceTimer)
			}
			c.timerMu.Unlock()
			if c.stream.Context().Err() != nil {
				c.abort()
			}
			return
		}
		c.abort()
	})
	return nil
}

func (c *Conn) SetDeadline(t time.Time) error {
	if err := c.SetReadDeadline(t); err != nil {
		return err
	}
	return c.SetWriteDeadline(t)
}

func (c *Conn) SetReadDeadline(t time.Time) error {
	c.timerMu.Lock()
	defer c.timerMu.Unlock()
	c.readTimer = c.reset(c.readTimer, t)
	return nil
}

func (c *Conn) SetWriteDeadline(t time.Time) error {
	c.timerMu.Lock()
	defer c.timerMu.Unlock()
	c.writeTimer = c.reset(c.writeTimer, t)
	return nil
}

func (c *Conn) reset(old *time.Timer, t time.Time) *time.Timer {
	if old != nil {
		old.Stop()
	}
	if t.IsZero() {
		return nil
	}
	return time.AfterFunc(time.Until(t), c.expire)
}

func (c *Conn) expire() {
	c.deadline.Store(true)
	c.abort()
}

func (c *Conn) StopTimers() {
	c.timerMu.Lock()
	timers := []*time.Timer{c.readTimer, c.writeTimer, c.graceTimer}
	stopGrace := c.stopGrace
	c.readTimer, c.writeTimer, c.graceTimer, c.stopGrace = nil, nil, nil, nil
	c.timerMu.Unlock()
	for _, tm := range timers {
		if tm != nil {
			tm.Stop()
		}
	}
	if stopGrace != nil {
		stopGrace()
	}
}

func (c *Conn) LocalAddr() net.Addr { return addr(c.id) }

func (c *Conn) RemoteAddr() net.Addr { return addr(c.id) }

type addr string

func (a addr) Network() string { return "opengent-tunnel" }

func (a addr) String() string { return string(a) }

var pipeBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, MaxChunk)
		return &b
	},
}

func Pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		bufp := pipeBufPool.Get().(*[]byte)
		defer pipeBufPool.Put(bufp)
		_, _ = io.CopyBuffer(dst, src, *bufp)
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	_ = a.Close()
	_ = b.Close()
	<-done
}
