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
	MaxChunk   = 32 * 1024
	finTimeout = time.Second
)

var drainGraceNanos atomic.Int64

func init() {
	drainGraceNanos.Store(int64(2 * time.Second))
}

func currentDrainGrace() time.Duration {
	return time.Duration(drainGraceNanos.Load())
}

func SetDrainGraceForTest(d time.Duration) func() {
	prev := drainGraceNanos.Swap(int64(d))
	return func() { drainGraceNanos.Store(prev) }
}

type FrameStream interface {
	Send(*tunnelv1.DataFrame) error
	Recv() (*tunnelv1.DataFrame, error)
	Context() context.Context
}

type Conn struct {
	id        string
	stream    FrameStream
	abort     func()
	halfClose func()

	// external: gRPC streams forbid concurrent Send calls.
	sendSem       chan struct{}
	closed        chan struct{}
	closeChanOnce sync.Once
	abortedCh     chan struct{}
	abortOnce     sync.Once
	once          sync.Once
	deadline      atomic.Bool
	peerEOF       atomic.Bool
	streamEOF     atomic.Bool
	localFinSent  atomic.Bool
	drainOnce     sync.Once

	timerMu    sync.Mutex
	aborted    bool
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
		sendSem: make(chan struct{}, 1), closed: make(chan struct{}), abortedCh: make(chan struct{}),
	}
	c.abort = func() {
		c.timerMu.Lock()
		c.aborted = true
		timers := [3]*time.Timer{c.readTimer, c.writeTimer, c.graceTimer}
		stop := c.stopGrace
		c.readTimer, c.writeTimer, c.graceTimer, c.stopGrace = nil, nil, nil, nil
		c.timerMu.Unlock()
		for _, tm := range timers {
			if tm != nil {
				tm.Stop()
			}
		}
		if stop != nil {
			stop()
		}
		if abort != nil {
			once.Do(abort)
		}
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

func (c *Conn) markClosed() {
	c.closeChanOnce.Do(func() { close(c.closed) })
}

func (c *Conn) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

func (c *Conn) isAborted() bool {
	select {
	case <-c.abortedCh:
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
	if c.isAborted() {
		if c.deadline.Load() {
			return 0, os.ErrDeadlineExceeded
		}
		return 0, net.ErrClosed
	}
	for len(c.buf) == 0 {
		if c.rerr != nil {
			return 0, c.rerr
		}
		if c.deadline.Load() {
			return 0, os.ErrDeadlineExceeded
		}
		if c.isAborted() {
			return 0, net.ErrClosed
		}
		f, err := c.stream.Recv()
		switch {
		case errors.Is(err, io.EOF):
			c.rerr = io.EOF
			c.markPeerEOF(true)
		case err != nil:
			c.markPeerEOF(true)
			return 0, c.ioErr(err)
		case f.GetError() != "":
			c.rerr = errors.New("tunnel stream: " + f.GetError())
			c.markPeerEOF(false)
		default:
			c.buf = f.GetData()
			if f.GetFin() {
				c.rerr = io.EOF
				c.markPeerEOF(false)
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
		if c.isAborted() {
			return written, net.ErrClosed
		}
		n := min(len(p), MaxChunk)
		if err := c.stream.Send(&tunnelv1.DataFrame{StreamId: c.id, Data: p[:n]}); err != nil {
			return written, c.ioErr(err)
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

func (c *Conn) Abort() error {
	c.abortOnce.Do(func() {
		c.markClosed()
		close(c.abortedCh)
		c.abort()
	})
	return nil
}

func (c *Conn) Close() error {
	c.once.Do(func() {
		c.markClosed()
		c.StopTimers()
		if c.isAborted() {
			c.abort()
			return
		}
		timer := time.NewTimer(finTimeout)
		defer timer.Stop()
		finSent := false
		grace := currentDrainGrace()
		select {
		case c.sendSem <- struct{}{}:
			if c.isAborted() {
				<-c.sendSem
			} else {
				timer.Reset(grace)
				// external: gRPC stream Send can block on flow control until the server handler returns from Close.
				sent := make(chan bool, 1)
				go func() {
					defer func() { <-c.sendSem }()
					sent <- c.stream.Send(&tunnelv1.DataFrame{StreamId: c.id, Fin: true}) == nil
				}()
				select {
				case finSent = <-sent:
				case <-timer.C:
				case <-c.abortedCh:
				case <-c.stream.Context().Done():
				}
			}
		case <-timer.C:
		case <-c.abortedCh:
		case <-c.stream.Context().Done():
		}
		if finSent && !c.isAborted() {
			if c.halfClose != nil {
				c.halfClose()
			}
			c.localFinSent.Store(true)
			if c.isAborted() || (c.peerEOF.Load() && (c.halfClose == nil || c.streamEOF.Load())) {
				c.abort()
				return
			}
			c.armGraceTimer(grace)
			if c.peerEOF.Load() {
				c.onMutualEOF()
			}
			return
		}
		c.abort()
	})
	return nil
}

// external: gRPC streams forbid concurrent Recv calls, so callers invoking MarkPeerEOF must stop calling Recv first.
func (c *Conn) MarkPeerEOF(streamEOF bool) {
	c.markPeerEOF(streamEOF)
}

func (c *Conn) markPeerEOF(streamEOF bool) {
	if streamEOF {
		c.streamEOF.Store(true)
	}
	c.peerEOF.Store(true)
	if c.localFinSent.Load() {
		c.onMutualEOF()
	}
}

func (c *Conn) armGraceTimer(grace time.Duration) {
	c.timerMu.Lock()
	ctxDone := c.stream.Context().Err() != nil
	if !c.aborted && !ctxDone {
		c.graceTimer = time.AfterFunc(grace, c.abort)
		c.stopGrace = context.AfterFunc(c.stream.Context(), c.stopGraceTimer)
	}
	c.timerMu.Unlock()
	if ctxDone {
		c.abort()
	}
}

func (c *Conn) onMutualEOF() {
	if c.isAborted() || c.halfClose == nil || c.streamEOF.Load() {
		c.abort()
		return
	}
	c.drainOnce.Do(func() {
		go c.drainTrailer()
	})
}

func (c *Conn) drainTrailer() {
	for !c.isAborted() {
		if _, err := c.stream.Recv(); err != nil {
			break
		}
	}
	c.abort()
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
	if c.aborted {
		if c.readTimer != nil {
			c.readTimer.Stop()
			c.readTimer = nil
		}
		return nil
	}
	c.readTimer = c.reset(c.readTimer, t)
	return nil
}

func (c *Conn) SetWriteDeadline(t time.Time) error {
	c.timerMu.Lock()
	defer c.timerMu.Unlock()
	if c.aborted || c.isClosed() {
		if c.writeTimer != nil {
			c.writeTimer.Stop()
			c.writeTimer = nil
		}
		return nil
	}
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

type (
	onlyReader struct{ io.Reader }
	onlyWriter struct{ io.Writer }
)

func supportsZeroCopyPair(a, b net.Conn) bool {
	return isSpliceableConn(a) && isSpliceableConn(b)
}

func isSpliceableConn(c net.Conn) bool {
	switch c.(type) {
	case *net.TCPConn, *net.UnixConn:
		return true
	default:
		return false
	}
}

func Pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	zeroCopy := supportsZeroCopyPair(a, b)
	cp := func(dst, src net.Conn) {
		if zeroCopy {
			_, _ = io.Copy(dst, src)
		} else {
			bufp := pipeBufPool.Get().(*[]byte)
			defer pipeBufPool.Put(bufp)
			_, _ = io.CopyBuffer(onlyWriter{dst}, onlyReader{src}, *bufp)
		}
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	_ = a.Close()
	_ = b.Close()
	<-done
}
