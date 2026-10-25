// Package stream 把隧道协议中的 OpenData 双向流（tunnel.v1.DataFrame）适配为 net.Conn，并提供双向复制与重连退避。
// 节点隧道（tunnel）与公网中继（relay）共用这些实现。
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
	// MaxChunk 是单个数据帧的最大负载，远小于 gRPC 默认 4 MiB 的消息上限。
	MaxChunk = 32 * 1024
	// finTimeout 是 Close 等待发送锁的上限：有写入阻塞在流控上时不再等待，直接中止数据流。
	finTimeout = time.Second
	// drainGrace 是发送 fin 之后、中止数据流之前留给对端读完剩余数据的时间。
	drainGrace = 2 * time.Second
)

// FrameStream 是 OpenData 流两端共有的能力（gRPC 生成的客户端流与服务端流都满足）。
type FrameStream interface {
	// Send 发送一帧；调用方须串行调用，并用底层流取消来解除阻塞。
	Send(*tunnelv1.DataFrame) error
	// Recv 等待下一帧，底层流结束时返回错误。
	Recv() (*tunnelv1.DataFrame, error)
	// Context 返回底层 RPC 的生命周期，而非单次读写的超时。
	Context() context.Context
}

// Conn 把一条 OpenData 流适配为 net.Conn。
//
//   - Read 只能由一个 goroutine 调用；Write 可并发调用（串行发送）。
//   - Close 有界返回：在 finTimeout 内获取发送锁，再给 fin 独立的 drainGrace 发送预算；超时则中止底层数据流。
//   - 读写超时到达时中止数据流（超时对该连接是终结性的），之后的读写返回 os.ErrDeadlineExceeded。
type Conn struct {
	id     string
	stream FrameStream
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

// NewConn 创建适配器：abort 中止底层数据流（可重复调用），halfClose 在发送 fin 后调用（可为 nil）。
func NewConn(id string, s FrameStream, abort, halfClose func()) *Conn {
	var once sync.Once
	return &Conn{
		id: id, stream: s, halfClose: halfClose,
		abort:   func() { once.Do(abort) },
		sendSem: make(chan struct{}, 1), closed: make(chan struct{}),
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

// ioErr 把底层流的错误换成调用方能判断的错误：超时、已关闭或原始错误。
func (c *Conn) ioErr(err error) error {
	switch {
	case c.deadline.Load():
		return os.ErrDeadlineExceeded
	case c.isClosed():
		return net.ErrClosed
	}
	return err
}

// Read 读取对端发来的数据；对端 fin 后返回 io.EOF。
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

// Write 按 MaxChunk 分帧发送。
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

// Close 关闭连接，保证有界返回。重复调用是安全的。
func (c *Conn) Close() error {
	c.once.Do(func() {
		close(c.closed)
		c.StopTimers()
		timer := time.NewTimer(finTimeout)
		defer timer.Stop()
		finSent := false
		select {
		case c.sendSem <- struct{}{}:
			// 已发送的数据可能耗尽写配额，给慢接收端独立的时间恢复 FIN 发送。
			timer.Reset(drainGrace)
			// FIN 本身也可能被流控阻塞。服务端 abort 只通知处理函数退出，
			// 必须先让 Close 返回，gRPC 才能结束流并解除 Send 的阻塞。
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
			// 有写入阻塞在流控上：不再等待，直接中止数据流解除阻塞。
		case <-c.stream.Context().Done():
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

// SetDeadline 同时设置读写超时（net.Conn）。
func (c *Conn) SetDeadline(t time.Time) error {
	if err := c.SetReadDeadline(t); err != nil {
		return err
	}
	return c.SetWriteDeadline(t)
}

// SetReadDeadline 设置读超时；到达时中止数据流（net.Conn）。
func (c *Conn) SetReadDeadline(t time.Time) error {
	c.timerMu.Lock()
	defer c.timerMu.Unlock()
	c.readTimer = c.reset(c.readTimer, t)
	return nil
}

// SetWriteDeadline 设置写超时；到达时中止数据流（net.Conn）。
func (c *Conn) SetWriteDeadline(t time.Time) error {
	c.timerMu.Lock()
	defer c.timerMu.Unlock()
	c.writeTimer = c.reset(c.writeTimer, t)
	return nil
}

// reset 替换超时计时器；零值表示不设超时，已过去的时间立即触发。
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

// StopTimers 停止读写超时计时器（连接不再使用、但底层流由调用方结束时调用）。
func (c *Conn) StopTimers() {
	c.timerMu.Lock()
	defer c.timerMu.Unlock()
	for _, tm := range []*time.Timer{c.readTimer, c.writeTimer} {
		if tm != nil {
			tm.Stop()
		}
	}
}

// LocalAddr 返回以流 ID 表示的地址。
func (c *Conn) LocalAddr() net.Addr { return addr(c.id) }

// RemoteAddr 返回以流 ID 表示的地址。
func (c *Conn) RemoteAddr() net.Addr { return addr(c.id) }

type addr string

// Network 区分逻辑隧道地址与实际 TCP 地址。
func (a addr) Network() string { return "opengent-tunnel" }

// String 使用流 ID 标识逻辑连接。
func (a addr) String() string { return string(a) }

// Pipe 在两个连接之间双向复制，任一方向结束后关闭两端。
func Pipe(a, b net.Conn) {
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
