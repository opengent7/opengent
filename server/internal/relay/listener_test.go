package relay

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel/stream"
	relayv1 "github.com/opengent7/opengent/server/proto/gen/relay/v1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestReadDeadlineStaleTimerAndConcurrentRace(t *testing.T) {
	t.Run("stale callback cannot close channel after clear or extend", func(t *testing.T) {
		d := newReadDeadline()
		defer d.stop()

		for i := range 200 {
			d.set(time.Now().Add(time.Duration(10+i%50) * time.Microsecond))
			if i%3 == 0 {
				time.Sleep(time.Duration(i%40) * time.Microsecond)
			}
			if i%2 == 0 {
				d.set(time.Time{})
			} else {
				d.set(time.Now().Add(time.Hour))
			}
			ch := d.wait()
			time.Sleep(500 * time.Microsecond)
			if isClosedChan(ch) {
				t.Fatalf("iter %d: stale deadline callback closed active cancel channel", i)
			}
		}
	})

	t.Run("stale callback cannot close channel after stop", func(t *testing.T) {
		for i := range 100 {
			d := newReadDeadline()
			d.set(time.Now().Add(20 * time.Microsecond))
			if i%2 == 0 {
				time.Sleep(15 * time.Microsecond)
			}
			d.stop()
			ch := d.wait()
			if isClosedChan(ch) {
				continue
			}
			time.Sleep(500 * time.Microsecond)
			if isClosedChan(ch) {
				t.Fatalf("iter %d: stale callback closed cancel channel after stop()", i)
			}
		}
		d := newReadDeadline()
		d.set(time.Now().Add(5 * time.Millisecond))
		d.mu.Lock()
		ch := d.cancel
		time.Sleep(25 * time.Millisecond)
		d.gen++
		d.timer = nil
		d.mu.Unlock()

		time.Sleep(20 * time.Millisecond)
		if isClosedChan(ch) {
			t.Fatal("stale callback closed reused cancel channel after generation increment")
		}
	})

	t.Run("concurrent set clear and expiration stress", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &fakeFrameStream{ctx: ctx, recv: make(chan *tunnelv1.DataFrame, 16)}
		base := stream.NewConn("rd-stress", fs, cancel, nil)
		rc := newReadDeadlineStreamConn(ctx, base, fs)
		defer func() { _ = rc.Close() }()

		var (
			writersWG sync.WaitGroup
			readersWG sync.WaitGroup
		)
		stop := make(chan struct{})
		for w := range 4 {
			writersWG.Add(1)
			go func(id int) {
				defer writersWG.Done()
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					default:
					}
					switch (i + id) % 4 {
					case 0:
						_ = rc.SetReadDeadline(time.Now().Add(50 * time.Microsecond))
					case 1:
						_ = rc.SetReadDeadline(time.Time{})
					case 2:
						_ = rc.SetReadDeadline(time.Now().Add(time.Hour))
					case 3:
						_ = rc.SetReadDeadline(time.Unix(1, 0))
					}
				}
			}(w)
		}
		for range 4 {
			readersWG.Add(1)
			go func() {
				defer readersWG.Done()
				var b [8]byte
				for {
					select {
					case <-stop:
						return
					default:
					}
					_, err := rc.Read(b[:])
					if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) && !errors.Is(err, net.ErrClosed) {
						t.Errorf("unexpected read error: %v", err)
						return
					}
				}
			}()
		}

		time.Sleep(150 * time.Millisecond)
		close(stop)
		writersWG.Wait()
		_ = rc.SetReadDeadline(time.Unix(1, 0))
		readersWG.Wait()

		_ = rc.SetReadDeadline(time.Time{})
		time.Sleep(10 * time.Millisecond)
		fs.recv <- &tunnelv1.DataFrame{StreamId: "rd-stress", Data: []byte("ok"), Fin: true}
		got, err := io.ReadAll(rc)
		if err != nil || string(got) != "ok" {
			t.Fatalf("post-stress read: got=%q err=%v", got, err)
		}
	})
}

func TestReadDeadlineStreamConnConcurrentReadsAndControl(t *testing.T) {
	t.Run("concurrent short and cross-frame reads lose or duplicate zero bytes", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &fakeFrameStream{ctx: ctx, recv: make(chan *tunnelv1.DataFrame, 64)}
		base := stream.NewConn("rd-conc", fs, cancel, nil)
		rc := newReadDeadlineStreamConn(ctx, base, fs)
		defer func() { _ = rc.Close() }()

		const totalTokens = 1024
		raw := make([]byte, totalTokens*4)
		for i := range totalTokens {
			binary.BigEndian.PutUint32(raw[i*4:(i+1)*4], uint32(i))
		}

		go func() {
			chunkSizes := []int{7, 13, 29, 64, 5, 19, 127, 3}
			offset := 0
			for idx := 0; offset < len(raw); idx++ {
				sz := chunkSizes[idx%len(chunkSizes)]
				end := min(offset+sz, len(raw))
				fs.recv <- &tunnelv1.DataFrame{
					StreamId: "rd-conc",
					Data:     raw[offset:end],
					Fin:      end == len(raw),
				}
				offset = end
			}
		}()

		const readers = 8
		var (
			mu       sync.Mutex
			totalLen int
			byteFreq [256]int
			wg       sync.WaitGroup
		)
		bufSizes := []int{1, 2, 3, 4, 5, 7, 11, 17}
		for r := range readers {
			wg.Add(1)
			go func(sz int) {
				defer wg.Done()
				buf := make([]byte, sz)
				var localFreq [256]int
				localLen := 0
				for {
					n, err := rc.Read(buf)
					for i := range n {
						localFreq[buf[i]]++
					}
					localLen += n
					if errors.Is(err, io.EOF) {
						break
					}
					if err != nil {
						t.Errorf("concurrent read error: %v", err)
						return
					}
				}
				mu.Lock()
				totalLen += localLen
				for i := range 256 {
					byteFreq[i] += localFreq[i]
				}
				mu.Unlock()
			}(bufSizes[r%len(bufSizes)])
		}
		wg.Wait()

		if totalLen != len(raw) {
			t.Fatalf("total bytes read = %d, want %d", totalLen, len(raw))
		}
		var wantFreq [256]int
		for _, b := range raw {
			wantFreq[b]++
		}
		if byteFreq != wantFreq {
			t.Fatal("byte frequency mismatch across concurrent readers (data corruption/duplication)")
		}
	})

	t.Run("SetReadDeadline and Close unblock concurrent blocked reads promptly", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &fakeFrameStream{ctx: ctx, recv: make(chan *tunnelv1.DataFrame, 4)}
		base := stream.NewConn("rd-unblock", fs, cancel, nil)
		rc := newReadDeadlineStreamConn(ctx, base, fs)

		const readers = 4
		errCh := make(chan error, readers)
		for range readers {
			go func() {
				var b [16]byte
				_, err := rc.Read(b[:])
				errCh <- err
			}()
		}

		time.Sleep(20 * time.Millisecond)
		if err := rc.SetReadDeadline(time.Unix(1, 0)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		for range readers {
			select {
			case err := <-errCh:
				if !errors.Is(err, os.ErrDeadlineExceeded) {
					t.Fatalf("expected os.ErrDeadlineExceeded, got %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("SetReadDeadline did not unblock concurrent Read callers")
			}
		}

		if err := rc.SetReadDeadline(time.Time{}); err != nil {
			t.Fatalf("clear SetReadDeadline: %v", err)
		}
		for range readers {
			go func() {
				var b [16]byte
				_, err := rc.Read(b[:])
				errCh <- err
			}()
		}

		time.Sleep(20 * time.Millisecond)
		closeDone := make(chan error, 1)
		go func() { closeDone <- rc.Close() }()
		select {
		case err := <-closeDone:
			if err != nil {
				t.Fatalf("Close: %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("Close blocked on readMu held by Read")
		}
		for range readers {
			select {
			case err := <-errCh:
				if !errors.Is(err, net.ErrClosed) {
					t.Fatalf("expected net.ErrClosed after Close, got %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("Close did not unblock concurrent Read callers")
			}
		}
	})
}

type credTrailerFrameStream struct {
	ctx             context.Context
	recv            chan *tunnelv1.DataFrame
	errCh           chan error
	inFlightRecv    atomic.Int32
	concurrentRecvs atomic.Int32
	recvCount       atomic.Int32
	trailerDrained  atomic.Int32
	stallSend       bool
	sendEntered     chan struct{}
	sendEnteredOnce sync.Once
	recvEntered     chan struct{}
	recvEnteredOnce sync.Once
	closeSendOnce   sync.Once
	onCloseSendEOF  bool
	onCloseSendCh   chan struct{}
}

func (s *credTrailerFrameStream) Send(*tunnelv1.DataFrame) error {
	if s.stallSend {
		if s.sendEntered != nil {
			s.sendEnteredOnce.Do(func() { close(s.sendEntered) })
		}
		<-s.ctx.Done()
		return s.ctx.Err()
	}
	return nil
}

func (s *credTrailerFrameStream) CloseSend() {
	s.closeSendOnce.Do(func() {
		if s.onCloseSendCh != nil {
			close(s.onCloseSendCh)
		}
		if s.onCloseSendEOF {
			select {
			case s.errCh <- io.EOF:
			default:
			}
		}
	})
}

func (s *credTrailerFrameStream) Recv() (*tunnelv1.DataFrame, error) {
	if s.inFlightRecv.Add(1) > 1 {
		s.concurrentRecvs.Add(1)
	}
	defer s.inFlightRecv.Add(-1)

	select {
	case f := <-s.recv:
		s.recvCount.Add(1)
		return f, nil
	default:
	}
	if s.recvEntered != nil {
		s.recvEnteredOnce.Do(func() { close(s.recvEntered) })
	}
	select {
	case f := <-s.recv:
		s.recvCount.Add(1)
		return f, nil
	case err := <-s.errCh:
		s.recvCount.Add(1)
		if errors.Is(err, io.EOF) {
			s.trailerDrained.Add(1)
		}
		return nil, err
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

func (s *credTrailerFrameStream) Context() context.Context { return s.ctx }

func TestReadDeadlineStreamConnMarkPeerEOFFastClose(t *testing.T) {
	t.Run("peer_fin_then_local_close_no_truncation_and_fast_trailer_drain", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &credTrailerFrameStream{
			ctx:            ctx,
			recv:           make(chan *tunnelv1.DataFrame, 8),
			errCh:          make(chan error, 1),
			onCloseSendEOF: true,
		}
		aborted := make(chan struct{})
		base := stream.NewConn("cred-normal", fs, func() {
			close(aborted)
			cancel()
		}, fs.CloseSend)
		rc := newReadDeadlineStreamConn(ctx, base, fs)

		fs.recv <- &tunnelv1.DataFrame{StreamId: "cred-normal", Data: []byte("part1-")}
		fs.recv <- &tunnelv1.DataFrame{StreamId: "cred-normal", Data: []byte("part2-final"), Fin: true}

		var out bytes.Buffer
		var small [3]byte
		for {
			n, err := rc.Read(small[:])
			out.Write(small[:n])
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
		}
		if got := out.String(); got != "part1-part2-final" {
			t.Fatalf("got %q, want %q", got, "part1-part2-final")
		}

		start := time.Now()
		if err := rc.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		select {
		case <-aborted:
		case <-time.After(300 * time.Millisecond):
			t.Fatal("SERVICE_CREDENTIAL stream waited for 2s drainGrace instead of mutual-EOF fast close")
		}
		if elapsed := time.Since(start); elapsed >= 300*time.Millisecond {
			t.Fatalf("fast close took %v, expected <300ms", elapsed)
		}
		if got := fs.concurrentRecvs.Load(); got != 0 {
			t.Fatalf("detected %d concurrent ds.Recv() calls (gRPC forbids concurrent Recv)", got)
		}
	})

	t.Run("local_close_first_then_in_flight_frames_and_fin_fast_close", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		closeSendSeen := make(chan struct{})
		fs := &credTrailerFrameStream{
			ctx:           ctx,
			recv:          make(chan *tunnelv1.DataFrame, 8),
			errCh:         make(chan error, 1),
			onCloseSendCh: closeSendSeen,
		}
		aborted := make(chan struct{})
		base := stream.NewConn("cred-local-first", fs, func() {
			close(aborted)
			cancel()
		}, fs.CloseSend)
		rc := newReadDeadlineStreamConn(ctx, base, fs)

		if err := rc.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		<-closeSendSeen

		fs.recv <- &tunnelv1.DataFrame{StreamId: "cred-local-first", Data: []byte("close-notify")}
		fs.recv <- &tunnelv1.DataFrame{StreamId: "cred-local-first", Fin: true}
		fs.errCh <- io.EOF

		select {
		case <-aborted:
		case <-time.After(300 * time.Millisecond):
			t.Fatal("local-close-first stream did not fast-close once peer Fin + io.EOF arrived")
		}
		if got := fs.concurrentRecvs.Load(); got != 0 {
			t.Fatalf("detected %d concurrent ds.Recv() calls", got)
		}
	})

	t.Run("peer_dropped_before_fin_fast_close", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &credTrailerFrameStream{
			ctx:   ctx,
			recv:  make(chan *tunnelv1.DataFrame, 4),
			errCh: make(chan error, 1),
		}
		aborted := make(chan struct{})
		base := stream.NewConn("cred-drop", fs, func() {
			close(aborted)
			cancel()
		}, fs.CloseSend)
		rc := newReadDeadlineStreamConn(ctx, base, fs)

		fs.errCh <- errors.New("peer reset")
		if _, err := rc.Read(make([]byte, 8)); err == nil {
			t.Fatal("expected read error on dropped peer")
		}
		if err := rc.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		select {
		case <-aborted:
		case <-time.After(300 * time.Millisecond):
			t.Fatal("dropped peer stream waited for 2s drainGrace instead of immediate abort")
		}
		if got := fs.concurrentRecvs.Load(); got != 0 {
			t.Fatalf("detected %d concurrent ds.Recv() calls", got)
		}
	})

	t.Run("peer_error_frame_fast_close", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &credTrailerFrameStream{
			ctx:            ctx,
			recv:           make(chan *tunnelv1.DataFrame, 4),
			errCh:          make(chan error, 1),
			onCloseSendEOF: true,
		}
		aborted := make(chan struct{})
		base := stream.NewConn("cred-err-frame", fs, func() {
			close(aborted)
			cancel()
		}, fs.CloseSend)
		rc := newReadDeadlineStreamConn(ctx, base, fs)

		fs.recv <- &tunnelv1.DataFrame{StreamId: "cred-err-frame", Error: "upstream refused"}
		if _, err := rc.Read(make([]byte, 8)); err == nil {
			t.Fatal("expected stream error from error frame")
		}
		if err := rc.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		select {
		case <-aborted:
		case <-time.After(300 * time.Millisecond):
			t.Fatal("error-frame stream waited for 2s drainGrace instead of fast close")
		}
		if got := fs.concurrentRecvs.Load(); got != 0 {
			t.Fatalf("detected %d concurrent ds.Recv() calls", got)
		}
	})

	t.Run("abort_on_read_deadline_conn_unblocks_stalled_send_and_read", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &credTrailerFrameStream{
			ctx:         ctx,
			recv:        make(chan *tunnelv1.DataFrame, 4),
			errCh:       make(chan error, 1),
			stallSend:   true,
			sendEntered: make(chan struct{}),
			recvEntered: make(chan struct{}),
		}
		aborted := make(chan struct{})
		base := stream.NewConn("cred-abort", fs, func() {
			close(aborted)
			cancel()
		}, fs.CloseSend)
		rc := newReadDeadlineStreamConn(ctx, base, fs)

		_ = rc.SetReadDeadline(time.Now().Add(time.Hour))
		writeErr := make(chan error, 1)
		go func() {
			_, err := rc.Write([]byte("blocked-send"))
			writeErr <- err
		}()
		readErr := make(chan error, 1)
		go func() {
			_, err := rc.Read(make([]byte, 8))
			readErr <- err
		}()

		select {
		case <-fs.sendEntered:
		case <-time.After(time.Second):
			t.Fatal("Write did not enter blocked Send")
		}
		select {
		case <-fs.recvEntered:
		case <-time.After(time.Second):
			t.Fatal("pump did not enter blocked Recv")
		}
		waitFor(t, func() bool {
			if rc.readMu.TryLock() {
				rc.readMu.Unlock()
				return false
			}
			return true
		})

		start := time.Now()
		if err := rc.Abort(); err != nil {
			t.Fatalf("Abort: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
			t.Fatalf("rc.Abort() blocked for %v on stalled Send", elapsed)
		}
		select {
		case <-aborted:
		default:
			t.Fatal("rc.Abort() did not invoke underlying abort callback")
		}
		select {
		case err := <-writeErr:
			if !errors.Is(err, net.ErrClosed) {
				t.Fatalf("Write after rc.Abort() = %v, want net.ErrClosed", err)
			}
		case <-time.After(time.Second):
			t.Fatal("rc.Abort() did not unblock stalled Write")
		}
		select {
		case err := <-readErr:
			if !errors.Is(err, net.ErrClosed) {
				t.Fatalf("Read after rc.Abort() = %v, want net.ErrClosed", err)
			}
		case <-time.After(time.Second):
			t.Fatal("rc.Abort() did not unblock Read")
		}
		rc.dl.mu.Lock()
		timerNil := rc.dl.timer == nil
		dlClosed := rc.dl.closed
		rc.dl.mu.Unlock()
		if !timerNil || !dlClosed {
			t.Fatalf("readDeadline after Abort: timerNil=%v closed=%v, want true/true", timerNil, dlClosed)
		}
	})
}

func TestReadDeadlineStreamConnAbortDiscardsBufferedBytes(t *testing.T) {
	t.Run("partial_read_then_abort", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &credTrailerFrameStream{
			ctx:   ctx,
			recv:  make(chan *tunnelv1.DataFrame, 4),
			errCh: make(chan error, 1),
		}
		base := stream.NewConn("cred-buf-abort", fs, cancel, fs.CloseSend)
		rc := newReadDeadlineStreamConn(ctx, base, fs)

		fs.recv <- &tunnelv1.DataFrame{StreamId: "cred-buf-abort", Data: []byte("abcdef")}
		var p [2]byte
		if n, err := rc.Read(p[:]); err != nil || string(p[:n]) != "ab" {
			t.Fatalf("initial partial Read = %q, %v; want ab", p[:n], err)
		}
		if err := rc.Abort(); err != nil {
			t.Fatalf("Abort: %v", err)
		}
		if n, err := rc.Read(p[:]); n != 0 || !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Read after Abort with residual buffer = (%d, %v), want (0, net.ErrClosed)", n, err)
		}
	})

	t.Run("partial_read_with_pending_fin_then_abort", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &credTrailerFrameStream{
			ctx:   ctx,
			recv:  make(chan *tunnelv1.DataFrame, 4),
			errCh: make(chan error, 1),
		}
		base := stream.NewConn("cred-fin-abort", fs, cancel, fs.CloseSend)
		rc := newReadDeadlineStreamConn(ctx, base, fs)

		fs.recv <- &tunnelv1.DataFrame{StreamId: "cred-fin-abort", Data: []byte("abcdef"), Fin: true}
		var p [2]byte
		if n, err := rc.Read(p[:]); err != nil || string(p[:n]) != "ab" {
			t.Fatalf("initial partial Read = %q, %v; want ab", p[:n], err)
		}
		if err := rc.Abort(); err != nil {
			t.Fatalf("Abort: %v", err)
		}
		if n, err := rc.Read(p[:]); n != 0 || !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Read after Abort with pending FIN = (%d, %v), want (0, net.ErrClosed)", n, err)
		}
	})

	t.Run("close_then_abort_discards_residual_buf", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &credTrailerFrameStream{
			ctx:            ctx,
			recv:           make(chan *tunnelv1.DataFrame, 4),
			errCh:          make(chan error, 1),
			onCloseSendEOF: true,
		}
		base := stream.NewConn("cred-close-abort", fs, cancel, fs.CloseSend)
		rc := newReadDeadlineStreamConn(ctx, base, fs)

		fs.recv <- &tunnelv1.DataFrame{StreamId: "cred-close-abort", Data: []byte("abcdef")}
		var p [2]byte
		if n, err := rc.Read(p[:]); err != nil || string(p[:n]) != "ab" {
			t.Fatalf("initial partial Read = %q, %v; want ab", p[:n], err)
		}
		if err := rc.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if err := rc.Abort(); err != nil {
			t.Fatalf("Abort: %v", err)
		}
		if n, err := rc.Read(p[:]); n != 0 || !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Read after Close+Abort = (%d, %v), want (0, net.ErrClosed)", n, err)
		}
	})

	t.Run("graceful_close_preserves_residual_buf_read_before_err_closed", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &credTrailerFrameStream{
			ctx:            ctx,
			recv:           make(chan *tunnelv1.DataFrame, 4),
			errCh:          make(chan error, 1),
			onCloseSendEOF: true,
		}
		base := stream.NewConn("cred-graceful-buf", fs, cancel, fs.CloseSend)
		rc := newReadDeadlineStreamConn(ctx, base, fs)

		fs.recv <- &tunnelv1.DataFrame{StreamId: "cred-graceful-buf", Data: []byte("abcdef")}
		var p [2]byte
		if n, err := rc.Read(p[:]); err != nil || string(p[:n]) != "ab" {
			t.Fatalf("initial Read = %q, %v; want ab", p[:n], err)
		}
		if err := rc.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		rest := make([]byte, 4)
		if n, err := rc.Read(rest); err != nil || string(rest[:n]) != "cdef" {
			t.Fatalf("residual Read after graceful Close = %q, %v; want cdef", rest[:n], err)
		}
		if _, err := rc.Read(p[:]); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Read after draining residual buffer on Close = %v, want net.ErrClosed", err)
		}
	})
}

func TestReadDeadlineShutdownPreventsTimerRearm(t *testing.T) {
	for _, tc := range []struct {
		name     string
		useAbort bool
	}{
		{"close", false},
		{"abort", true},
	} {
		t.Run("sequential_"+tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fs := &credTrailerFrameStream{
				ctx:            ctx,
				recv:           make(chan *tunnelv1.DataFrame, 4),
				errCh:          make(chan error, 1),
				onCloseSendEOF: true,
			}
			base := stream.NewConn("dl-seq-"+tc.name, fs, cancel, fs.CloseSend)
			rc := newReadDeadlineStreamConn(ctx, base, fs)

			_ = rc.SetDeadline(time.Now().Add(time.Hour))
			if tc.useAbort {
				_ = rc.Abort()
			} else {
				_ = rc.Close()
			}

			for _, deadline := range []time.Time{
				time.Now().Add(time.Hour),
				time.Unix(1, 0),
				{},
				time.Now().Add(30 * time.Minute),
			} {
				_ = rc.SetReadDeadline(deadline)
				_ = rc.SetDeadline(deadline)
				rc.dl.mu.Lock()
				tm := rc.dl.timer
				closed := rc.dl.closed
				rc.dl.mu.Unlock()
				if tm != nil || !closed {
					t.Fatalf("deadline=%v after %s: timer=%v closed=%v, want nil/true", deadline, tc.name, tm, closed)
				}
			}
		})

		t.Run("concurrent_"+tc.name, func(t *testing.T) {
			for range 20 {
				ctx, cancel := context.WithCancel(context.Background())
				fs := &credTrailerFrameStream{
					ctx:            ctx,
					recv:           make(chan *tunnelv1.DataFrame, 4),
					errCh:          make(chan error, 1),
					onCloseSendEOF: true,
				}
				base := stream.NewConn("dl-conc-"+tc.name, fs, cancel, fs.CloseSend)
				rc := newReadDeadlineStreamConn(ctx, base, fs)

				var wg sync.WaitGroup
				start := make(chan struct{})
				for w := range 6 {
					wg.Add(1)
					go func(id int) {
						defer wg.Done()
						<-start
						for i := range 50 {
							switch (i + id) % 4 {
							case 0:
								_ = rc.SetReadDeadline(time.Now().Add(time.Hour))
							case 1:
								_ = rc.SetDeadline(time.Now().Add(time.Hour))
							case 2:
								_ = rc.SetReadDeadline(time.Unix(1, 0))
							case 3:
								_ = rc.SetDeadline(time.Time{})
							}
						}
					}(w)
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					if tc.useAbort {
						_ = rc.Abort()
					} else {
						_ = rc.Close()
					}
				}()
				close(start)
				wg.Wait()

				rc.dl.mu.Lock()
				tm := rc.dl.timer
				closed := rc.dl.closed
				rc.dl.mu.Unlock()
				if tm != nil || !closed {
					cancel()
					t.Fatalf("concurrent %s leaked readDeadline timer: timer=%v closed=%v", tc.name, tm, closed)
				}
				cancel()
			}
		})
	}
}

func TestReadDeadlineStreamConnFullQueueMatrix(t *testing.T) {
	fillBlockedPump := func(t *testing.T, rc *readDeadlineStreamConn, fs *credTrailerFrameStream, frame17 *tunnelv1.DataFrame, err17 error) {
		t.Helper()
		for i := range 16 {
			fs.recv <- &tunnelv1.DataFrame{StreamId: "fq", Data: []byte{byte(i)}}
		}
		if err17 != nil {
			fs.errCh <- err17
		} else {
			fs.recv <- frame17
		}
		waitFor(t, func() bool {
			return fs.recvCount.Load() == 17 && len(rc.frames) == 16
		})
	}

	t.Run("close_with_frame17_data_then_frame18_fin", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &credTrailerFrameStream{
			ctx:            ctx,
			recv:           make(chan *tunnelv1.DataFrame, 32),
			errCh:          make(chan error, 1),
			onCloseSendEOF: true,
		}
		aborted := make(chan struct{})
		base := stream.NewConn("fq-close-fin18", fs, func() {
			close(aborted)
			cancel()
		}, fs.CloseSend)
		rc := newReadDeadlineStreamConn(ctx, base, fs)

		fillBlockedPump(t, rc, fs, &tunnelv1.DataFrame{StreamId: "fq", Data: []byte("f17")}, nil)
		fs.recv <- &tunnelv1.DataFrame{StreamId: "fq", Fin: true}

		if err := rc.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		select {
		case <-aborted:
		case <-time.After(300 * time.Millisecond):
			t.Fatal("full-queue Close did not drain trailing FIN and fast-close")
		}
		waitFor(t, func() bool { return fs.inFlightRecv.Load() == 0 })
		if got := fs.trailerDrained.Load(); got != 1 {
			t.Fatalf("trailerDrained = %d, want 1", got)
		}
		if got := fs.concurrentRecvs.Load(); got != 0 {
			t.Fatalf("concurrentRecvs = %d, want 0", got)
		}
	})

	t.Run("close_when_frame17_is_fin", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &credTrailerFrameStream{
			ctx:            ctx,
			recv:           make(chan *tunnelv1.DataFrame, 32),
			errCh:          make(chan error, 1),
			onCloseSendEOF: true,
		}
		aborted := make(chan struct{})
		base := stream.NewConn("fq-close-fin17", fs, func() {
			close(aborted)
			cancel()
		}, fs.CloseSend)
		rc := newReadDeadlineStreamConn(ctx, base, fs)

		fillBlockedPump(t, rc, fs, &tunnelv1.DataFrame{StreamId: "fq", Data: []byte("last"), Fin: true}, nil)

		if err := rc.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		select {
		case <-aborted:
		case <-time.After(300 * time.Millisecond):
			t.Fatal("full-queue Close with FIN on frame #17 did not fast-close")
		}
		waitFor(t, func() bool { return fs.inFlightRecv.Load() == 0 })
		if got := fs.trailerDrained.Load(); got != 1 {
			t.Fatalf("trailerDrained = %d, want 1", got)
		}
		if got := fs.concurrentRecvs.Load(); got != 0 {
			t.Fatalf("concurrentRecvs = %d, want 0", got)
		}
	})

	t.Run("close_when_frame17_is_transport_eof_or_error", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{"eof", io.EOF},
			{"transport_err", errors.New("stream broken")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				fs := &credTrailerFrameStream{
					ctx:   ctx,
					recv:  make(chan *tunnelv1.DataFrame, 32),
					errCh: make(chan error, 2),
				}
				aborted := make(chan struct{})
				base := stream.NewConn("fq-err-"+tc.name, fs, func() {
					close(aborted)
					cancel()
				}, fs.CloseSend)
				rc := newReadDeadlineStreamConn(ctx, base, fs)

				fillBlockedPump(t, rc, fs, nil, tc.err)

				if err := rc.Close(); err != nil {
					t.Fatalf("Close: %v", err)
				}
				select {
				case <-aborted:
				case <-time.After(300 * time.Millisecond):
					t.Fatalf("full-queue Close with %s on frame #17 did not immediately abort", tc.name)
				}
				waitFor(t, func() bool { return fs.inFlightRecv.Load() == 0 })
				if got := fs.concurrentRecvs.Load(); got != 0 {
					t.Fatalf("concurrentRecvs = %d, want 0", got)
				}
			})
		}
	})

	t.Run("abort_with_full_queue_and_concurrent_deadlines", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs := &credTrailerFrameStream{
			ctx:       ctx,
			recv:      make(chan *tunnelv1.DataFrame, 32),
			errCh:     make(chan error, 1),
			stallSend: true,
		}
		aborted := make(chan struct{})
		base := stream.NewConn("fq-abort", fs, func() {
			close(aborted)
			cancel()
		}, fs.CloseSend)
		rc := newReadDeadlineStreamConn(ctx, base, fs)

		fillBlockedPump(t, rc, fs, &tunnelv1.DataFrame{StreamId: "fq", Data: []byte("f17")}, nil)

		var wg sync.WaitGroup
		stopDL := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopDL:
					return
				default:
					_ = rc.SetDeadline(time.Now().Add(time.Hour))
					_ = rc.SetReadDeadline(time.Unix(1, 0))
				}
			}
		}()

		if err := rc.Abort(); err != nil {
			t.Fatalf("Abort: %v", err)
		}
		close(stopDL)
		wg.Wait()

		select {
		case <-aborted:
		default:
			t.Fatal("Abort did not immediately invoke abort callback")
		}
		waitFor(t, func() bool { return fs.inFlightRecv.Load() == 0 })
		rc.dl.mu.Lock()
		tm := rc.dl.timer
		dlClosed := rc.dl.closed
		rc.dl.mu.Unlock()
		if tm != nil || !dlClosed {
			t.Fatalf("readDeadline after full-queue Abort: timer=%v closed=%v, want nil/true", tm, dlClosed)
		}
		if got := fs.concurrentRecvs.Load(); got != 0 {
			t.Fatalf("concurrentRecvs = %d, want 0", got)
		}
	})

	t.Run("ctx_cancel_unblocks_full_queue_pump_and_closes_frames", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		fs := &credTrailerFrameStream{
			ctx:   ctx,
			recv:  make(chan *tunnelv1.DataFrame, 32),
			errCh: make(chan error, 1),
		}
		base := stream.NewConn("fq-cancel", fs, cancel, fs.CloseSend)
		rc := newReadDeadlineStreamConn(ctx, base, fs)

		fillBlockedPump(t, rc, fs, &tunnelv1.DataFrame{StreamId: "fq", Data: []byte("f17")}, nil)
		cancel()

		drained := 0
		deadline := time.After(300 * time.Millisecond)
		for {
			select {
			case _, ok := <-rc.frames:
				if !ok {
					if drained != 16 {
						t.Fatalf("drained %d frames before close, want 16", drained)
					}
					if got := fs.concurrentRecvs.Load(); got != 0 {
						t.Fatalf("concurrentRecvs = %d, want 0", got)
					}
					return
				}
				drained++
			case <-deadline:
				t.Fatalf("pump did not exit and close rc.frames after ctx cancel (drained=%d)", drained)
			}
		}
	})
}

func TestServiceCredentialRapidBurstZeroZombieGoroutines(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("Cred Burst CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	certs := initBenchCertStore(t, ca, "hk-1")

	srv := &benchRelayServer{
		opens:   make(chan *relayv1.RelayMessage, 256),
		payload: []byte("cred-ok"),
	}
	gs := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(ConnectorTLSConfig(certs, ca.Certificate()))),
		grpc.MaxConcurrentStreams(512),
		grpc.InitialWindowSize(1<<20),
		grpc.InitialConnWindowSize(16<<20),
	)
	relayv1.RegisterRelayServiceServer(gs, srv)
	ln := listen(t)
	go func() { _ = gs.Serve(ln) }()
	t.Cleanup(gs.Stop)

	credLn := NewListener("credential")
	t.Cleanup(func() { _ = credLn.Close() })

	peer := Peer{Name: "hk-1", Addr: ln.Addr().String(), SPKISHA256: pki.SPKIFingerprint(certs.Leaf())}
	c, err := NewConnector(ConnectorConfig{
		Peers:              []Peer{peer},
		ConnectionsPerPeer: 1,
		MaxStreams:         512,
		CA:                 ca,
		Credential:         credLn,
		DrainGrace:         100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	waitFor(t, func() bool { return c.Sessions() == 1 })

	srv.opens <- &relayv1.RelayMessage{
		Payload: &relayv1.RelayMessage_Open{
			Open: &relayv1.Open{StreamId: "warmup", Service: relayv1.Service_SERVICE_CREDENTIAL, ClientAddr: "198.51.100.1:1000"},
		},
	}
	warm, err := credLn.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(warm)
	_ = warm.Close()
	time.Sleep(50 * time.Millisecond)
	runtime.GC()
	baseG := runtime.NumGoroutine()

	const burst = 100
	var readBuf [64]byte
	for i := range burst {
		srv.opens <- &relayv1.RelayMessage{
			Payload: &relayv1.RelayMessage_Open{
				Open: &relayv1.Open{
					StreamId:   "burst-" + strconv.Itoa(i),
					Service:    relayv1.Service_SERVICE_CREDENTIAL,
					ClientAddr: "198.51.100.7:4242",
				},
			},
		}
		conn, err := credLn.Accept()
		if err != nil {
			t.Fatalf("accept %d: %v", i, err)
		}
		if i%2 == 0 {
			var got bytes.Buffer
			for {
				n, rerr := conn.Read(readBuf[:])
				got.Write(readBuf[:n])
				if errors.Is(rerr, io.EOF) {
					break
				}
				if rerr != nil {
					t.Fatalf("read %d: %v", i, rerr)
				}
			}
			if got.String() != "cred-ok" {
				t.Fatalf("stream %d payload = %q, want cred-ok", i, got.String())
			}
		}
		_ = conn.Close()
	}

	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		runtime.GC()
		if c.streams.Load() == 0 && runtime.NumGoroutine() <= baseG+8 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("zombie goroutine leak after %d closed SERVICE_CREDENTIAL streams: goroutines=%d base=%d active_streams=%d",
		burst, runtime.NumGoroutine(), baseG, c.streams.Load())
}
