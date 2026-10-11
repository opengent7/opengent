package tunnel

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
	// maxChunk 是单个数据帧的最大负载，远小于 gRPC 默认 4 MiB 的消息上限。
	maxChunk = 32 * 1024
	// finTimeout 是 Close 等待发送 fin 的上限：有写入阻塞在流控上时不再等待，直接中止数据流。
	finTimeout = time.Second
	// drainGrace 是发送 fin 之后、中止数据流之前留给对端读完剩余数据的时间。
	drainGrace = 2 * time.Second
)

// frameStream 是 OpenData 流两端共有的能力（gRPC 生成的客户端流与服务端流都满足）。
type frameStream interface {
	Send(*tunnelv1.DataFrame) error
	Recv() (*tunnelv1.DataFrame, error)
	Context() context.Context
}

// streamConn 把一条 OpenData 流适配为 net.Conn。
//
//   - Read 只能由一个 goroutine 调用；Write 可并发调用（串行发送）。
//   - Close 有界返回：先在 finTimeout 内尝试发送 fin，然后中止底层数据流，使阻塞在流控上的 Write 立即出错。
//   - 读写超时到达时中止数据流（超时对该连接是终结性的），之后的读写返回 os.ErrDeadlineExceeded。
type streamConn struct {
	id     string
	stream frameStream
	// abort 中止底层数据流（客户端流取消 context；服务端流让处理函数返回），可重复调用。
	abort func()
	// halfClose 在发送 fin 后调用（客户端流 CloseSend），可为 nil。
	halfClose func()

	sendSem  chan struct{} // 一格信号量，保证同一时刻只有一个 Send（gRPC 流不支持并发 Send）
	closed   chan struct{}
	once     sync.Once
	deadline atomic.Bool

	timerMu    sync.Mutex
	readTimer  *time.Timer
	writeTimer *time.Timer

	buf  []byte
	rerr error
}

func newStreamConn(id string, s frameStream, abort, halfClose func()) *streamConn {
	var once sync.Once
	return &streamConn{
		id: id, stream: s, halfClose: halfClose,
		abort:   func() { once.Do(abort) },
		sendSem: make(chan struct{}, 1), closed: make(chan struct{}),
	}
}

func (c *streamConn) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

// ioErr 把底层流的错误换成调用方能判断的错误：超时、已关闭或原始错误。
func (c *streamConn) ioErr(err error) error {
	switch {
	case c.deadline.Load():
		return os.ErrDeadlineExceeded
	case c.isClosed():
		return net.ErrClosed
	}
	return err
}

func (c *streamConn) Read(p []byte) (int, error) {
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

func (c *streamConn) Write(p []byte) (int, error) {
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
		n := min(len(p), maxChunk)
		if err := c.stream.Send(&tunnelv1.DataFrame{StreamId: c.id, Data: p[:n]}); err != nil {
			return written, c.ioErr(err)
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

// Close 关闭连接，保证有界返回。重复调用是安全的。
func (c *streamConn) Close() error {
	c.once.Do(func() {
		close(c.closed)
		c.stopTimers()
		finSent := false
		select {
		case c.sendSem <- struct{}{}:
			finSent = c.stream.Send(&tunnelv1.DataFrame{StreamId: c.id, Fin: true}) == nil
			<-c.sendSem
		case <-time.After(finTimeout):
			// 有写入阻塞在流控上：不再等待，直接中止数据流解除阻塞。
		}
		if finSent {
			if c.halfClose != nil {
				c.halfClose()
			}
			// 留出时间让对端读完已发送的数据，之后释放底层流。
			time.AfterFunc(drainGrace, c.abort)
			return
		}
		c.abort()
	})
	return nil
}

func (c *streamConn) SetDeadline(t time.Time) error {
	if err := c.SetReadDeadline(t); err != nil {
		return err
	}
	return c.SetWriteDeadline(t)
}

func (c *streamConn) SetReadDeadline(t time.Time) error {
	c.timerMu.Lock()
	defer c.timerMu.Unlock()
	c.readTimer = c.reset(c.readTimer, t)
	return nil
}

func (c *streamConn) SetWriteDeadline(t time.Time) error {
	c.timerMu.Lock()
	defer c.timerMu.Unlock()
	c.writeTimer = c.reset(c.writeTimer, t)
	return nil
}

// reset 替换超时计时器；零值表示不设超时，已过去的时间立即触发。
func (c *streamConn) reset(old *time.Timer, t time.Time) *time.Timer {
	if old != nil {
		old.Stop()
	}
	if t.IsZero() {
		return nil
	}
	return time.AfterFunc(time.Until(t), c.expire)
}

func (c *streamConn) expire() {
	c.deadline.Store(true)
	c.abort()
}

func (c *streamConn) stopTimers() {
	c.timerMu.Lock()
	defer c.timerMu.Unlock()
	for _, tm := range []*time.Timer{c.readTimer, c.writeTimer} {
		if tm != nil {
			tm.Stop()
		}
	}
}

func (c *streamConn) LocalAddr() net.Addr  { return tunnelAddr(c.id) }
func (c *streamConn) RemoteAddr() net.Addr { return tunnelAddr(c.id) }

type tunnelAddr string

func (a tunnelAddr) Network() string { return "opengent-tunnel" }
func (a tunnelAddr) String() string  { return string(a) }

// pipe 在两个连接之间双向复制，任一方向结束后关闭两端。
func pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	_ = a.Close()
	_ = b.Close()
	<-done
}
