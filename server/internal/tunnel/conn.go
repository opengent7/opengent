package tunnel

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// maxChunk 是单个数据帧的最大负载，远小于 gRPC 默认 4 MiB 的消息上限。
const maxChunk = 32 * 1024

// frameStream 是 OpenData 流两端共有的能力（gRPC 生成的客户端流与服务端流都满足）。
type frameStream interface {
	Send(*tunnelv1.DataFrame) error
	Recv() (*tunnelv1.DataFrame, error)
	Context() context.Context
}

// streamConn 把一条 OpenData 流适配为 net.Conn。Read 只能由一个 goroutine 调用（与 net.Conn 的常见用法一致）。
// 不支持读写超时：Set*Deadline 为空操作，超时由上层通过 context 或连接关闭控制。
type streamConn struct {
	id     string
	stream frameStream
	// onClose 在 Close 时调用：客户端流执行 CloseSend，服务端流通知处理函数返回。
	onClose func()

	sendMu sync.Mutex
	closed bool
	buf    []byte
	rerr   error
	once   sync.Once
}

func newStreamConn(id string, s frameStream, onClose func()) *streamConn {
	return &streamConn{id: id, stream: s, onClose: onClose}
}

func (c *streamConn) Read(p []byte) (int, error) {
	for len(c.buf) == 0 {
		if c.rerr != nil {
			return 0, c.rerr
		}
		f, err := c.stream.Recv()
		switch {
		case errors.Is(err, io.EOF):
			c.rerr = io.EOF
		case err != nil:
			c.rerr = err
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
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if c.closed {
		return 0, net.ErrClosed
	}
	written := 0
	for len(p) > 0 {
		n := min(len(p), maxChunk)
		if err := c.stream.Send(&tunnelv1.DataFrame{StreamId: c.id, Data: p[:n]}); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

// Close 发送 fin 并释放流。重复调用是安全的。
func (c *streamConn) Close() error {
	var err error
	c.once.Do(func() {
		c.sendMu.Lock()
		c.closed = true
		err = c.stream.Send(&tunnelv1.DataFrame{StreamId: c.id, Fin: true})
		c.sendMu.Unlock()
		if c.onClose != nil {
			c.onClose()
		}
	})
	if errors.Is(err, io.EOF) {
		err = nil // 对端已关闭
	}
	return err
}

func (c *streamConn) LocalAddr() net.Addr              { return tunnelAddr(c.id) }
func (c *streamConn) RemoteAddr() net.Addr             { return tunnelAddr(c.id) }
func (c *streamConn) SetDeadline(time.Time) error      { return nil }
func (c *streamConn) SetReadDeadline(time.Time) error  { return nil }
func (c *streamConn) SetWriteDeadline(time.Time) error { return nil }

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
