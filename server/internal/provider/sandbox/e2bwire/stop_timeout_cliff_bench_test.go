package e2bwire_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire/e2bwiretest"
)

const stopDispatchTimeoutBudget = 50 * time.Second

func wrapLatencyHandler(next http.Handler, rtt time.Duration, listCalls *atomic.Int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v2/sandboxes" {
			listCalls.Add(1)
		}
		if rtt > 0 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(rtt):
			}
		}
		next.ServeHTTP(w, r)
	})
}

func seedRunningSandbox(f *e2bwiretest.Server, inst provider.Instance, sandboxID string) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.HiddenLists = 0
	f.Sandboxes[sandboxID] = &e2bwiretest.Sandbox{
		ID:       sandboxID,
		Instance: inst.ID,
		State:    "running",
		Template: "tpl_bench",
		Started:  time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC),
		Metadata: map[string]any{
			e2bwire.MetaInstance: inst.ID,
			e2bwire.MetaTenant:   inst.TenantID,
			e2bwire.MetaTemplate: "tpl_bench",
		},
		Files: map[string]string{},
	}
}

func BenchmarkStopTimeoutCliff(b *testing.B) {
	cases := []struct {
		name         string
		dialect      string
		tolerate503  bool
		vanishOn503  bool
		allowAbsent  bool
		pollInterval time.Duration
		rtt          time.Duration
		timeout      time.Duration
	}{
		{
			name:         "absent_stop_allow_absent_default_poll_0msRTT",
			dialect:      e2bwiretest.DialectE2B,
			allowAbsent:  true,
			pollInterval: 0,
			rtt:          0,
			timeout:      stopDispatchTimeoutBudget,
		},
		{
			name:         "absent_stop_strict_default_poll_25msRTT",
			dialect:      e2bwiretest.DialectE2B,
			allowAbsent:  false,
			pollInterval: 0,
			rtt:          25 * time.Millisecond,
			timeout:      stopDispatchTimeoutBudget,
		},
		{
			name:         "space_pause503_vanished_default_poll_0msRTT",
			dialect:      e2bwiretest.DialectSpace,
			tolerate503:  true,
			vanishOn503:  true,
			pollInterval: 0,
			rtt:          0,
			timeout:      stopDispatchTimeoutBudget,
		},
		{
			name:         "space_pause503_vanished_default_poll_25msRTT",
			dialect:      e2bwiretest.DialectSpace,
			tolerate503:  true,
			vanishOn503:  true,
			pollInterval: 0,
			rtt:          25 * time.Millisecond,
			timeout:      stopDispatchTimeoutBudget,
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			f := e2bwiretest.New(tc.dialect)
			if tc.vanishOn503 {
				f.PauseBusy = true
				f.OnStop = func(sb *e2bwiretest.Sandbox) {
					delete(f.Sandboxes, sb.ID)
				}
			}
			var listCalls atomic.Int64
			srv := httptest.NewServer(wrapLatencyHandler(f, tc.rtt, &listCalls))
			b.Cleanup(srv.Close)

			tr := http.DefaultTransport.(*http.Transport).Clone()
			tr.MaxIdleConnsPerHost = 16
			b.Cleanup(tr.CloseIdleConnections)

			client := &e2bwire.Client{
				Prefix:       tc.dialect,
				HTTP:         &http.Client{Transport: tr},
				PollInterval: tc.pollInterval,
			}
			inst := provider.Instance{ID: "ins_bench", TenantID: "tnt_bench", TargetID: "tgt_bench"}
			target := sandbox.Target{
				ID:       "tgt_bench",
				TenantID: "tnt_bench",
				Driver:   tc.dialect,
				Endpoint: srv.URL,
				APIKey:   f.APIKey,
			}
			gate := &sandbox.AttemptGate{}

			var (
				totalListCalls   int64
				deadlineExceeded int64
				totalElapsed     time.Duration
			)

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				b.StopTimer()
				listCalls.Store(0)
				if tc.vanishOn503 {
					seedRunningSandbox(f, inst, "sb_bench")
				}
				ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
				b.StartTimer()

				start := time.Now()
				err := client.Stop(ctx, target, provider.StopRequest{
					Instance:    inst,
					AllowAbsent: tc.allowAbsent,
				}, gate, tc.tolerate503)
				elapsed := time.Since(start)

				b.StopTimer()
				cancel()
				totalElapsed += elapsed
				totalListCalls += listCalls.Load()

				switch {
				case errors.Is(err, context.DeadlineExceeded):
					deadlineExceeded++
				case tc.vanishOn503:
					if err == nil || !strings.Contains(err.Error(), "disappeared") {
						b.Fatalf("unexpected error for vanished pause 503: %v", err)
					}
				case tc.allowAbsent:
					if err != nil {
						b.Fatalf("unexpected error for allowAbsent stop: %v", err)
					}
				default:
					if !errors.Is(err, e2bwire.ErrSandboxMissing) || !errors.Is(err, provider.ErrStopNotDispatched) {
						b.Fatalf("unexpected error for strict absent stop: %v", err)
					}
				}
				b.StartTimer()
			}
			b.StopTimer()
			b.ReportMetric(float64(totalElapsed.Milliseconds())/float64(b.N), "elapsed-ms/op")
			b.ReportMetric(float64(deadlineExceeded)/float64(b.N), "deadline-exceeded/op")
			b.ReportMetric(float64(totalListCalls)/float64(b.N), "list-polls/op")
		})
	}
}

func BenchmarkStopAbsentFastPoll(b *testing.B) {
	cases := []struct {
		name        string
		dialect     string
		tolerate503 bool
		vanishOn503 bool
		allowAbsent bool
	}{
		{name: "absent_allow_absent_1ms", dialect: e2bwiretest.DialectE2B, allowAbsent: true},
		{name: "absent_strict_1ms", dialect: e2bwiretest.DialectE2B, allowAbsent: false},
		{name: "space_pause503_vanished_1ms", dialect: e2bwiretest.DialectSpace, tolerate503: true, vanishOn503: true},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			f := e2bwiretest.New(tc.dialect)
			if tc.vanishOn503 {
				f.PauseBusy = true
				f.OnStop = func(sb *e2bwiretest.Sandbox) {
					delete(f.Sandboxes, sb.ID)
				}
			}
			var listCalls atomic.Int64
			srv := httptest.NewServer(wrapLatencyHandler(f, 0, &listCalls))
			b.Cleanup(srv.Close)

			tr := http.DefaultTransport.(*http.Transport).Clone()
			tr.MaxIdleConnsPerHost = 16
			b.Cleanup(tr.CloseIdleConnections)

			client := &e2bwire.Client{
				Prefix:       tc.dialect,
				HTTP:         &http.Client{Transport: tr},
				PollInterval: time.Millisecond,
			}
			inst := provider.Instance{ID: "ins_fast", TenantID: "tnt_fast", TargetID: "tgt_fast"}
			target := sandbox.Target{
				ID:       "tgt_fast",
				TenantID: "tnt_fast",
				Driver:   tc.dialect,
				Endpoint: srv.URL,
				APIKey:   f.APIKey,
			}
			gate := &sandbox.AttemptGate{}

			var totalListCalls int64
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				b.StopTimer()
				listCalls.Store(0)
				if tc.vanishOn503 {
					seedRunningSandbox(f, inst, "sb_fast")
				}
				b.StartTimer()

				err := client.Stop(context.Background(), target, provider.StopRequest{
					Instance:    inst,
					AllowAbsent: tc.allowAbsent,
				}, gate, tc.tolerate503)

				b.StopTimer()
				totalListCalls += listCalls.Load()
				switch {
				case tc.vanishOn503:
					if err == nil || !strings.Contains(err.Error(), "disappeared") {
						b.Fatalf("unexpected error: %v", err)
					}
				case tc.allowAbsent:
					if err != nil {
						b.Fatalf("unexpected error: %v", err)
					}
				default:
					if !errors.Is(err, e2bwire.ErrSandboxMissing) {
						b.Fatalf("unexpected error: %v", err)
					}
				}
				b.StartTimer()
			}
			b.StopTimer()
			b.ReportMetric(float64(totalListCalls)/float64(b.N), "list-polls/op")
		})
	}
}
