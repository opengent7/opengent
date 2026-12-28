package runtimeagent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func testEnrollmentFixture(t *testing.T, instanceID string) *tunnel.Enrollment {
	t.Helper()
	ca, _, _, err := pki.GenerateCA("Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	key, csr, err := pki.NewKeyAndCSR(instanceID)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.SignInstance(csr, instanceID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return &tunnel.Enrollment{
		NodeID: instanceID,
		CA:     ca.Certificate(),
		Cert:   tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf},
	}
}

func TestLoadOrEnrollIdentityFastBootstrapTokenPickup(t *testing.T) {
	delays := []time.Duration{
		50 * time.Millisecond,
		250 * time.Millisecond,
		1500 * time.Millisecond,
	}
	for _, injectDelay := range delays {
		t.Run(fmt.Sprintf("delay_%dms", injectDelay.Milliseconds()), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			instanceID := ids.New(ids.Instance)
			fixture := testEnrollmentFixture(t, instanceID)
			var (
				writtenAt  atomic.Int64
				enrolledAt atomic.Int64
				rpcCalls   atomic.Int32
			)

			go func() {
				time.Sleep(injectDelay)
				writtenAt.Store(time.Now().UnixNano())
				_ = writeFileAtomic(filepath.Join(dir, BootstrapTokenFile), []byte("tok-fast-pickup\n"), 0o600)
			}()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			id, err := LoadOrEnrollIdentity(ctx, IdentityConfig{
				InstanceID:       instanceID,
				EnrollAddr:       "127.0.0.1:1",
				Dir:              dir,
				WaitForTokenFile: true,
				enrollFn: func(_ context.Context, _, _, _, token string, _ *tunnelv1.NodeInfo, _ ...grpc.DialOption) (*tunnel.Enrollment, error) {
					rpcCalls.Add(1)
					enrolledAt.Store(time.Now().UnixNano())
					if token != "tok-fast-pickup" {
						return nil, status.Error(codes.PermissionDenied, "bad token")
					}
					return fixture, nil
				},
			})
			if err != nil {
				t.Fatalf("LoadOrEnrollIdentity failed: %v", err)
			}
			if id == nil {
				t.Fatal("expected non-nil identity")
			}
			if rpcCalls.Load() != 1 {
				t.Fatalf("expected exactly 1 enrollment RPC, got %d", rpcCalls.Load())
			}
			pickupLatency := time.Duration(enrolledAt.Load() - writtenAt.Load())
			if pickupLatency > 450*time.Millisecond {
				t.Fatalf("bootstrap-token pickup latency too slow: %v (want < 450ms; old exponential backoff slept up to 1500ms)", pickupLatency)
			}
			t.Logf("delay=%v pickup_latency=%v", injectDelay, pickupLatency)
		})
	}
}

func TestLoadOrEnrollIdentityRPCFailureKeepsExponentialBackoff(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	instanceID := ids.New(ids.Instance)
	fixture := testEnrollmentFixture(t, instanceID)
	if err := os.WriteFile(filepath.Join(dir, BootstrapTokenFile), []byte("tok-rpc-retry\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var attemptTimes []time.Time
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id, err := LoadOrEnrollIdentity(ctx, IdentityConfig{
		InstanceID:       instanceID,
		EnrollAddr:       "127.0.0.1:1",
		Dir:              dir,
		WaitForTokenFile: true,
		enrollFn: func(_ context.Context, _, _, _, _ string, _ *tunnelv1.NodeInfo, _ ...grpc.DialOption) (*tunnel.Enrollment, error) {
			mu.Lock()
			attemptTimes = append(attemptTimes, time.Now())
			n := len(attemptTimes)
			mu.Unlock()
			if n < 4 {
				return nil, status.Error(codes.Unavailable, "control plane temporarily unreachable")
			}
			return fixture, nil
		},
	})
	if err != nil || id == nil {
		t.Fatalf("expected enrollment to succeed on 4th attempt: id=%v err=%v", id, err)
	}
	if len(attemptTimes) != 4 {
		t.Fatalf("expected 4 RPC attempts, got %d", len(attemptTimes))
	}
	gap1 := attemptTimes[1].Sub(attemptTimes[0])
	gap2 := attemptTimes[2].Sub(attemptTimes[1])
	gap3 := attemptTimes[3].Sub(attemptTimes[2])
	if gap1 < 150*time.Millisecond || gap2 < 320*time.Millisecond || gap3 < 650*time.Millisecond {
		t.Fatalf("expected exponential backoff on real RPC failures (200ms->400ms->800ms), got gaps: %v, %v, %v", gap1, gap2, gap3)
	}
}

func TestLoadOrEnrollIdentityCancelAndDroppedNetworkNoLeak(t *testing.T) {
	t.Run("cancel_while_waiting_for_token_file", func(t *testing.T) {
		dir := t.TempDir()
		beforeG := runtime.NumGoroutine()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		watcherClosed := make(chan struct{}, 1)
		go func() {
			_, err := LoadOrEnrollIdentity(ctx, IdentityConfig{
				InstanceID:       ids.New(ids.Instance),
				EnrollAddr:       "127.0.0.1:1",
				Dir:              dir,
				WaitForTokenFile: true,
				onWatcherClose: func() {
					select {
					case watcherClosed <- struct{}{}:
					default:
					}
				},
			})
			done <- err
		}()
		time.Sleep(60 * time.Millisecond)
		cancelAt := time.Now()
		cancel()
		select {
		case err := <-done:
			if err != context.Canceled {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
			if d := time.Since(cancelAt); d > 500*time.Millisecond {
				t.Fatalf("cancel took too long: %v", d)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("LoadOrEnrollIdentity did not exit on cancellation")
		}
		select {
		case <-watcherClosed:
		case <-time.After(time.Second):
			t.Fatal("token directory watcher was not closed on cancellation")
		}
		deadline := time.Now().Add(time.Second)
		for runtime.NumGoroutine() > beforeG+1 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if got := runtime.NumGoroutine(); got > beforeG+1 {
			t.Fatalf("goroutine leak: before=%d after=%d", beforeG, got)
		}
	})

	t.Run("dropped_tcp_connection_and_cancel", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		var accepted atomic.Int32
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				accepted.Add(1)
				if tc, ok := c.(*net.TCPConn); ok {
					_ = tc.SetLinger(0)
				}
				_ = c.Close()
			}
		}()

		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, BootstrapTokenFile), []byte("tok-drop\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		beforeG := runtime.NumGoroutine()
		watcherClosed := make(chan struct{}, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
		defer cancel()
		_, err = LoadOrEnrollIdentity(ctx, IdentityConfig{
			InstanceID:       ids.New(ids.Instance),
			EnrollAddr:       ln.Addr().String(),
			ServerName:       "hub.test",
			CAFingerprint:    "0000000000000000000000000000000000000000000000000000000000000000",
			Dir:              dir,
			WaitForTokenFile: true,
			onWatcherClose: func() {
				select {
				case watcherClosed <- struct{}{}:
				default:
				}
			},
		})
		if err == nil {
			t.Fatal("expected error against dropped connection")
		}
		if accepted.Load() == 0 {
			t.Fatal("expected at least one enrollment dial attempt against dropped listener")
		}
		select {
		case <-watcherClosed:
		case <-time.After(time.Second):
			t.Fatal("token directory watcher was not closed after dropped enroll connection")
		}
		deadline := time.Now().Add(time.Second)
		for runtime.NumGoroutine() > beforeG+2 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if got := runtime.NumGoroutine(); got > beforeG+2 {
			t.Fatalf("goroutine leak after dropped enroll connection: before=%d after=%d", beforeG, got)
		}
	})
}

func TestAgentStatusAvoidsDuplicateReadinessProbe(t *testing.T) {
	var probes atomic.Int32
	rtServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/t3/desktop-readiness" {
			probes.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer rtServer.Close()
	rtAddr := rtServer.Listener.Addr().String()

	trueVal, falseVal := true, false
	cases := []struct {
		name           string
		initReady      *bool
		currentBootID  int64
		observedBootID int64
		wantReady      bool
		wantHTTPProbes int32
	}{
		{name: "init_reports_ready_true", initReady: &trueVal, wantReady: true, wantHTTPProbes: 0},
		{name: "init_reports_ready_false", initReady: &falseVal, wantReady: false, wantHTTPProbes: 0},
		{name: "init_reports_ready_true_stale_boot", initReady: &trueVal, currentBootID: 2, observedBootID: 1, wantReady: false, wantHTTPProbes: 0},
		{name: "init_omits_ready_falls_back", initReady: nil, wantReady: true, wantHTTPProbes: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probes.Store(0)
			init := &recordingInit{
				status: oginit.Status{
					RuntimeRunning:        true,
					RuntimeReady:          tc.initReady,
					CurrentProcessBootID:  tc.currentBootID,
					ObservedProcessBootID: tc.observedBootID,
				},
			}
			a := &Agent{cfg: Config{
				Init:        init,
				RuntimeAddr: rtAddr,
				Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
			}}
			rec := httptest.NewRecorder()
			a.status(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status HTTP %d", rec.Code)
			}
			var st StatusResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
				t.Fatal(err)
			}
			if st.Ready != tc.wantReady {
				t.Fatalf("Ready = %v, want %v", st.Ready, tc.wantReady)
			}
			if got := probes.Load(); got != tc.wantHTTPProbes {
				t.Fatalf("readiness HTTP probes = %d, want %d", got, tc.wantHTTPProbes)
			}
		})
	}
}

func BenchmarkBootstrapTokenPickup(b *testing.B) {
	instanceID := ids.New(ids.Instance)
	ca, _, _, err := pki.GenerateCA("Bench CA", clock.Real{})
	if err != nil {
		b.Fatal(err)
	}
	key, csr, err := pki.NewKeyAndCSR(instanceID)
	if err != nil {
		b.Fatal(err)
	}
	leaf, err := ca.SignInstance(csr, instanceID, time.Hour)
	if err != nil {
		b.Fatal(err)
	}
	fixture := &tunnel.Enrollment{
		NodeID: instanceID,
		CA:     ca.Certificate(),
		Cert:   tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf},
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		dir := b.TempDir()
		go func() {
			time.Sleep(50 * time.Millisecond)
			_ = writeFileAtomic(filepath.Join(dir, BootstrapTokenFile), []byte("tok-bench\n"), 0o600)
		}()
		b.StartTimer()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := LoadOrEnrollIdentity(ctx, IdentityConfig{
			InstanceID:       instanceID,
			EnrollAddr:       "127.0.0.1:1",
			Dir:              dir,
			WaitForTokenFile: true,
			enrollFn: func(_ context.Context, _, _, _, _ string, _ *tunnelv1.NodeInfo, _ ...grpc.DialOption) (*tunnel.Enrollment, error) {
				return fixture, nil
			},
		})
		cancel()
		if err != nil {
			b.Fatal(err)
		}
	}
}
