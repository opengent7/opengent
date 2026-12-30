package relay

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/tunnel/stream"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type Listener struct {
	name   string
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func NewListener(name string) *Listener {
	return &Listener{name: name, conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *Listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *Listener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *Listener) Addr() net.Addr { return relayAddr("relay/" + l.name) }

func (l *Listener) deliver(ctx context.Context, c net.Conn) error {
	select {
	case l.conns <- c:
		return nil
	case <-l.closed:
		return net.ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

type relayAddr string

func (a relayAddr) Network() string { return "opengent-relay" }

func (a relayAddr) String() string { return string(a) }

type relayedConn struct {
	net.Conn
	remote net.Addr

	closeMu   sync.Mutex
	closed    bool
	accounted bool
	stopWatch func() bool
	onClose   func()
}

func (c *relayedConn) RemoteAddr() net.Addr { return c.remote }

func (c *relayedConn) activate(ctx context.Context, onAccount, onClose func()) bool {
	c.closeMu.Lock()
	if c.closed {
		c.closeMu.Unlock()
		return false
	}
	c.accounted = true
	c.onClose = onClose
	if onAccount != nil {
		onAccount()
	}
	c.closeMu.Unlock()

	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	c.closeMu.Lock()
	if c.closed {
		c.closeMu.Unlock()
		stop()
		return true
	}
	c.stopWatch = stop
	c.closeMu.Unlock()
	return true
}

func (c *relayedConn) Close() error {
	err := c.Conn.Close()
	c.closeMu.Lock()
	if c.closed {
		c.closeMu.Unlock()
		return err
	}
	c.closed = true
	stop := c.stopWatch
	c.stopWatch = nil
	var fn func()
	if c.accounted {
		fn = c.onClose
		c.onClose = nil
	}
	c.closeMu.Unlock()
	if stop != nil {
		stop()
	}
	if fn != nil {
		fn()
	}
	return err
}

// external: net/http connReader.abortPendingRead calls SetReadDeadline(aLongTimeAgo) and reuses keep-alive conns.
type readDeadline struct {
	mu     sync.Mutex
	timer  *time.Timer
	cancel chan struct{}
	gen    uint64
	closed bool
}

func newReadDeadline() *readDeadline {
	return &readDeadline{cancel: make(chan struct{})}
}

func (d *readDeadline) set(t time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.gen++
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	closed := isClosedChan(d.cancel)
	if t.IsZero() {
		if closed {
			d.cancel = make(chan struct{})
		}
		return
	}
	dur := time.Until(t)
	if dur <= 0 {
		if !closed {
			close(d.cancel)
		}
		return
	}
	if closed {
		d.cancel = make(chan struct{})
	}
	ch := d.cancel
	gen := d.gen
	d.timer = time.AfterFunc(dur, func() {
		d.mu.Lock()
		if !d.closed && d.gen == gen && d.cancel == ch && !isClosedChan(ch) {
			close(ch)
			d.timer = nil
		}
		d.mu.Unlock()
	})
}

func (d *readDeadline) stop() {
	d.mu.Lock()
	d.gen++
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.mu.Unlock()
}

func (d *readDeadline) shutdown() {
	d.mu.Lock()
	d.closed = true
	d.gen++
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.mu.Unlock()
}

func (d *readDeadline) wait() <-chan struct{} {
	d.mu.Lock()
	ch := d.cancel
	d.mu.Unlock()
	return ch
}

func isClosedChan(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

type recvFrame struct {
	frame *tunnelv1.DataFrame
	err   error
}

type readDeadlineStreamConn struct {
	*stream.Conn
	dl        *readDeadline
	frames    chan recvFrame
	closed    chan struct{}
	closeOnce sync.Once
	aborted   atomic.Bool
	readMu    sync.Mutex
	buf       []byte
	rerr      error
}

func newReadDeadlineStreamConn(ctx context.Context, conn *stream.Conn, ds stream.FrameStream) *readDeadlineStreamConn {
	rc := &readDeadlineStreamConn{
		Conn:   conn,
		dl:     newReadDeadline(),
		frames: make(chan recvFrame, 16),
		closed: make(chan struct{}),
	}
	go func() {
		framesClosed := false
		closeFrames := func() {
			if !framesClosed {
				close(rc.frames)
				framesClosed = true
			}
		}
		defer closeFrames()
		for {
			f, err := ds.Recv()
			if !framesClosed && isClosedChan(rc.closed) {
				closeFrames()
			}
			if !framesClosed {
				select {
				case rc.frames <- recvFrame{frame: f, err: err}:
				case <-rc.closed:
					closeFrames()
				case <-ctx.Done():
					return
				}
			}
			switch {
			case err != nil:
				closeFrames()
				conn.MarkPeerEOF(true)
				return
			case f.GetError() != "" || f.GetFin():
				closeFrames()
				conn.MarkPeerEOF(false)
				return
			}
		}
	}()
	return rc
}

func (c *readDeadlineStreamConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()

	if c.aborted.Load() {
		return 0, net.ErrClosed
	}

	for len(c.buf) == 0 {
		if c.aborted.Load() {
			return 0, net.ErrClosed
		}
		if c.rerr != nil {
			return 0, c.rerr
		}
		dl := c.dl.wait()
		select {
		case <-dl:
			return 0, os.ErrDeadlineExceeded
		case <-c.closed:
			return 0, net.ErrClosed
		default:
		}
		select {
		case <-dl:
			return 0, os.ErrDeadlineExceeded
		case <-c.closed:
			return 0, net.ErrClosed
		case fr, ok := <-c.frames:
			if !ok {
				if isClosedChan(c.closed) {
					return 0, net.ErrClosed
				}
				c.rerr = io.EOF
				return 0, io.EOF
			}
			switch {
			case errors.Is(fr.err, io.EOF):
				c.rerr = io.EOF
			case fr.err != nil:
				if isClosedChan(c.closed) {
					return 0, net.ErrClosed
				}
				return 0, fr.err
			case fr.frame.GetError() != "":
				c.rerr = errors.New("tunnel stream: " + fr.frame.GetError())
			default:
				c.buf = fr.frame.GetData()
				if fr.frame.GetFin() {
					c.rerr = io.EOF
				}
			}
		}
	}
	if c.aborted.Load() {
		return 0, net.ErrClosed
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

func (c *readDeadlineStreamConn) SetReadDeadline(t time.Time) error {
	c.dl.set(t)
	return nil
}

func (c *readDeadlineStreamConn) SetDeadline(t time.Time) error {
	c.dl.set(t)
	return c.SetWriteDeadline(t)
}

func (c *readDeadlineStreamConn) Close() error {
	c.closeOnce.Do(func() {
		c.dl.shutdown()
		close(c.closed)
	})
	return c.Conn.Close()
}

func (c *readDeadlineStreamConn) Abort() error {
	c.aborted.Store(true)
	c.closeOnce.Do(func() {
		c.dl.shutdown()
		close(c.closed)
	})
	return c.Conn.Abort()
}
