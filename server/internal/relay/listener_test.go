package relay

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/tunnel/stream"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestReadDeadlineStaleTimerAndConcurrentRace(t *testing.T) {
	t.Run("stale callback cannot close channel after clear or extend", func(t *testing.T) {
		d := newReadDeadline()
		defer d.stop()

		for i := range 200 {
			// Arm a very short deadline so the AfterFunc callback frequently fires
			// while racing with the subsequent clear/extend under d.mu.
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
			// Wait past the old short deadline; any stale callback must be ignored.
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
				// Timer already completed before stop(); nothing left to guard.
				continue
			}
			time.Sleep(500 * time.Microsecond)
			if isClosedChan(ch) {
				t.Fatalf("iter %d: stale callback closed cancel channel after stop()", i)
			}
		}
		// Deterministic check: hold d.mu while timer fires, then increment generation like set/stop.
		d := newReadDeadline()
		d.set(time.Now().Add(5 * time.Millisecond))
		d.mu.Lock()
		ch := d.cancel
		// Sleep while holding d.mu so the timer callback starts and blocks on d.mu.
		time.Sleep(25 * time.Millisecond)
		d.gen++
		d.timer = nil
		d.mu.Unlock()

		// Let the blocked stale callback acquire d.mu and return.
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

		// After clearing deadline, stream must remain usable and not spuriously time out.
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

		// Split across uneven frame boundaries (not multiples of 4) so readers cross frames.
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

		// Clear deadline, block readers again, and verify Close unblocks all of them promptly.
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
