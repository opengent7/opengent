package e2bwire

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

type recordingRoundTripper struct {
	mu           sync.Mutex
	handler      http.Handler
	listTimes    []time.Time
	pauseCalls   int
	onListBefore func(n int)
}

func (rt *recordingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	if req.Method == http.MethodGet && req.URL.Path == "/v2/sandboxes" {
		rt.mu.Lock()
		rt.listTimes = append(rt.listTimes, time.Now())
		n := len(rt.listTimes)
		hook := rt.onListBefore
		rt.mu.Unlock()
		if hook != nil {
			hook(n)
		}
	}
	if req.Method == http.MethodPost && len(req.URL.Path) > len("/pause") && req.URL.Path[len(req.URL.Path)-len("/pause"):] == "/pause" {
		rt.mu.Lock()
		rt.pauseCalls++
		rt.mu.Unlock()
	}
	rec := httptest.NewRecorder()
	rt.handler.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

func (rt *recordingRoundTripper) gaps() []time.Duration {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if len(rt.listTimes) < 2 {
		return nil
	}
	out := make([]time.Duration, 0, len(rt.listTimes)-1)
	for i := 1; i < len(rt.listTimes); i++ {
		out = append(out, rt.listTimes[i].Sub(rt.listTimes[i-1]))
	}
	return out
}

func (rt *recordingRoundTripper) listCount() int {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return len(rt.listTimes)
}

func (rt *recordingRoundTripper) pauses() int {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.pauseCalls
}

func TestAbsencePollIntervalInvariant(t *testing.T) {
	t.Parallel()

	const defaultStopDispatchTimeout = 50 * time.Second

	cases := []struct {
		name        string
		poll        time.Duration
		wantBase    time.Duration
		wantAbsence time.Duration
	}{
		{name: "default_zero", poll: 0, wantBase: 2 * time.Second, wantAbsence: 500 * time.Millisecond},
		{name: "negative", poll: -time.Second, wantBase: 2 * time.Second, wantAbsence: 500 * time.Millisecond},
		{name: "fast_1ms", poll: time.Millisecond, wantBase: time.Millisecond, wantAbsence: time.Millisecond},
		{name: "fast_100ms", poll: 100 * time.Millisecond, wantBase: 100 * time.Millisecond, wantAbsence: 100 * time.Millisecond},
		{name: "below_cap_499ms", poll: 499 * time.Millisecond, wantBase: 499 * time.Millisecond, wantAbsence: 499 * time.Millisecond},
		{name: "exact_cap_500ms", poll: 500 * time.Millisecond, wantBase: 500 * time.Millisecond, wantAbsence: 500 * time.Millisecond},
		{name: "above_cap_501ms", poll: 501 * time.Millisecond, wantBase: 501 * time.Millisecond, wantAbsence: 500 * time.Millisecond},
		{name: "default_explicit_2s", poll: 2 * time.Second, wantBase: 2 * time.Second, wantAbsence: 500 * time.Millisecond},
		{name: "slow_5s", poll: 5 * time.Second, wantBase: 5 * time.Second, wantAbsence: 500 * time.Millisecond},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := &Client{PollInterval: tc.poll}
			assert.Equal(t, tc.wantBase, c.Interval())
			assert.Equal(t, tc.wantAbsence, c.absencePollInterval())
		})
	}

	defaultClient := &Client{}
	assert.Equal(t, 30, MissingPolls)
	assert.Equal(t, 500*time.Millisecond, maxAbsencePollInterval)
	assert.Equal(t, 60*time.Second, time.Duration(MissingPolls)*defaultClient.Interval())
	assert.Greater(t, time.Duration(MissingPolls)*defaultClient.Interval(), defaultStopDispatchTimeout)
	assert.Equal(t, 15*time.Second, time.Duration(MissingPolls)*defaultClient.absencePollInterval())
	assert.Less(t, time.Duration(MissingPolls)*defaultClient.absencePollInterval(), defaultStopDispatchTimeout)
}

func newScriptedSandboxHandler(
	mu *sync.Mutex,
	sb **Listed,
	hiddenLists *int,
	pauseStatus int,
	pauseEffect func(),
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v2/sandboxes":
			if *hiddenLists > 0 {
				*hiddenLists--
				_, _ = w.Write([]byte("[]"))
				return
			}
			if *sb == nil {
				_, _ = w.Write([]byte("[]"))
				return
			}
			_ = json.NewEncoder(w).Encode([]Listed{**sb})
		case r.Method == http.MethodPost && len(r.URL.Path) > len("/pause") && r.URL.Path[len(r.URL.Path)-len("/pause"):] == "/pause":
			if pauseEffect != nil {
				pauseEffect()
			}
			if pauseStatus == http.StatusNoContent {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.WriteHeader(pauseStatus)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": pauseStatus, "message": "pause status"})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":404,"message":"not found"}`))
		}
	})
}

func TestStopOnceAbsencePollBudgetSynctest(t *testing.T) {
	t.Parallel()

	const stopDispatchTimeout = 50 * time.Second
	inst := provider.Instance{ID: "ins_stop_cliff", TenantID: "tnt_1", TargetID: "tgt_1"}
	target := sandbox.Target{ID: "tgt_1", TenantID: "tnt_1", Endpoint: "https://e2b.test", APIKey: "key"}
	startedAt := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	t.Run("allow_absent_true_default_poll_completes_under_50s", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			var sb *Listed
			hidden := 0
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusNoContent, nil),
			}
			c := &Client{Prefix: "e2b", HTTP: &http.Client{Transport: rt}}
			ctx, cancel := context.WithTimeout(t.Context(), stopDispatchTimeout)
			defer cancel()

			start := time.Now()
			err := c.Stop(ctx, target, provider.StopRequest{Instance: inst, AllowAbsent: true}, &sandbox.AttemptGate{}, false)
			elapsed := time.Since(start)

			require.NoError(t, err)
			assert.Equal(t, MissingPolls+1, rt.listCount())
			assert.Zero(t, rt.pauses())
			assert.Equal(t, time.Duration(MissingPolls)*maxAbsencePollInterval, elapsed)
			gaps := rt.gaps()
			require.Len(t, gaps, MissingPolls)
			for i, g := range gaps {
				assert.Equal(t, maxAbsencePollInterval, g, "gap %d", i)
			}
		})
	})

	t.Run("allow_absent_false_default_poll_returns_missing_under_50s", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			var sb *Listed
			hidden := 0
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusNoContent, nil),
			}
			c := &Client{Prefix: "e2b", HTTP: &http.Client{Transport: rt}}
			ctx, cancel := context.WithTimeout(t.Context(), stopDispatchTimeout)
			defer cancel()

			start := time.Now()
			err := c.Stop(ctx, target, provider.StopRequest{Instance: inst, AllowAbsent: false}, &sandbox.AttemptGate{}, false)
			elapsed := time.Since(start)

			require.ErrorIs(t, err, provider.ErrStopNotDispatched)
			require.ErrorIs(t, err, ErrSandboxMissing)
			require.NotErrorIs(t, err, context.DeadlineExceeded)
			assert.Equal(t, MissingPolls+1, rt.listCount())
			assert.Equal(t, 15*time.Second, elapsed)
		})
	})

	t.Run("transient_hidden_lists_recover_on_30th_retry", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			sb := &Listed{
				SandboxID: "sb_recover", State: "running", StartedAt: startedAt, TemplateID: "tpl_1",
				Metadata: map[string]string{MetaInstance: inst.ID, MetaTenant: inst.TenantID},
			}
			hidden := MissingPolls
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusNoContent, func() {
					sb.State = "paused"
				}),
			}
			c := &Client{Prefix: "e2b", HTTP: &http.Client{Transport: rt}}
			ctx, cancel := context.WithTimeout(t.Context(), stopDispatchTimeout)
			defer cancel()

			start := time.Now()
			err := c.Stop(ctx, target, provider.StopRequest{Instance: inst}, &sandbox.AttemptGate{}, false)
			elapsed := time.Since(start)

			require.NoError(t, err)
			assert.Equal(t, 1, rt.pauses())
			assert.Equal(t, "paused", sb.State)
			assert.Equal(t, MissingPolls+2, rt.listCount())
			assert.Equal(t, 15*time.Second, elapsed)
		})
	})

	t.Run("small_poll_interval_not_inflated", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			var sb *Listed
			hidden := 0
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusNoContent, nil),
			}
			c := &Client{Prefix: "e2b", HTTP: &http.Client{Transport: rt}, PollInterval: 10 * time.Millisecond}

			start := time.Now()
			err := c.Stop(t.Context(), target, provider.StopRequest{Instance: inst, AllowAbsent: true}, &sandbox.AttemptGate{}, false)
			elapsed := time.Since(start)

			require.NoError(t, err)
			assert.Equal(t, MissingPolls+1, rt.listCount())
			assert.Equal(t, time.Duration(MissingPolls)*10*time.Millisecond, elapsed)
			for i, g := range rt.gaps() {
				assert.Equal(t, 10*time.Millisecond, g, "gap %d", i)
			}
		})
	})

	t.Run("large_custom_poll_interval_capped_for_absence", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			var sb *Listed
			hidden := 0
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusNoContent, nil),
			}
			c := &Client{Prefix: "e2b", HTTP: &http.Client{Transport: rt}, PollInterval: 4 * time.Second}
			ctx, cancel := context.WithTimeout(t.Context(), stopDispatchTimeout)
			defer cancel()

			start := time.Now()
			err := c.Stop(ctx, target, provider.StopRequest{Instance: inst, AllowAbsent: true}, &sandbox.AttemptGate{}, false)
			elapsed := time.Since(start)

			require.NoError(t, err)
			assert.Equal(t, 15*time.Second, elapsed)
		})
	})

	t.Run("fences_preserved_after_transient_hidden_lists", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			sb := &Listed{
				SandboxID: "sb_fence", State: "running", StartedAt: startedAt, TemplateID: "tpl_1",
				Metadata: map[string]string{MetaInstance: inst.ID, MetaTenant: inst.TenantID},
			}
			hidden := 3
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusNoContent, func() {
					sb.State = "paused"
				}),
			}
			c := &Client{Prefix: "e2b", HTTP: &http.Client{Transport: rt}}

			err := c.Stop(t.Context(), target, provider.StopRequest{
				Instance:      inst,
				ExpectedRunID: "sb_fence@2026-01-01T00:00:00Z",
			}, &sandbox.AttemptGate{}, false)
			require.ErrorIs(t, err, provider.ErrStaleStop)
			assert.Zero(t, rt.pauses())
			assert.Equal(t, "running", sb.State)

			hidden = 2
			err = c.Stop(t.Context(), target, provider.StopRequest{
				Instance:  inst,
				AllowStop: func(context.Context) (bool, error) { return false, nil },
			}, &sandbox.AttemptGate{}, false)
			require.ErrorIs(t, err, provider.ErrStaleStop)
			assert.Zero(t, rt.pauses())
			assert.Equal(t, "running", sb.State)
		})
	})

	t.Run("short_context_cancels_cleanly_at_500ms_cadence", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			var sb *Listed
			hidden := 0
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusNoContent, nil),
			}
			c := &Client{Prefix: "e2b", HTTP: &http.Client{Transport: rt}}
			ctx, cancel := context.WithTimeout(t.Context(), 1200*time.Millisecond)
			defer cancel()

			err := c.Stop(ctx, target, provider.StopRequest{Instance: inst, AllowAbsent: true}, &sandbox.AttemptGate{}, false)
			require.ErrorIs(t, err, provider.ErrStopNotDispatched)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			assert.Equal(t, 3, rt.listCount())
			assert.Equal(t, []time.Duration{500 * time.Millisecond, 500 * time.Millisecond}, rt.gaps())
		})
	})
}

func TestWaitStateIntervalPolicySynctest(t *testing.T) {
	t.Parallel()

	const stopDispatchTimeout = 50 * time.Second
	inst := provider.Instance{ID: "ins_wait_cliff", TenantID: "tnt_1", TargetID: "tgt_1"}
	target := sandbox.Target{ID: "tgt_1", TenantID: "tnt_1", Endpoint: "https://space.test", APIKey: "key"}
	startedAt := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	t.Run("space_pause_503_vanished_completes_all_30_absence_polls_in_15s", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			sb := &Listed{
				SandboxID: "sb_space", State: "running", StartedAt: startedAt, TemplateID: "tpl_1",
				Metadata: map[string]string{MetaInstance: inst.ID, MetaTenant: inst.TenantID},
			}
			hidden := 0
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusServiceUnavailable, func() {
					sb = nil
				}),
			}
			c := &Client{Prefix: "space", AbsencePolls: MissingPolls, HTTP: &http.Client{Transport: rt}}
			ctx, cancel := context.WithTimeout(t.Context(), stopDispatchTimeout)
			defer cancel()

			start := time.Now()
			err := c.Stop(ctx, target, provider.StopRequest{Instance: inst}, &sandbox.AttemptGate{}, true)
			elapsed := time.Since(start)

			require.ErrorContains(t, err, "disappeared")
			require.NotErrorIs(t, err, context.DeadlineExceeded)
			assert.Equal(t, 1, rt.pauses())
			assert.Equal(t, MissingPolls+2, rt.listCount())
			assert.Equal(t, 15*time.Second, elapsed)
			gaps := rt.gaps()
			require.Len(t, gaps, MissingPolls+1)
			assert.Zero(t, gaps[0])
			for i := 1; i < len(gaps); i++ {
				assert.Equal(t, maxAbsencePollInterval, gaps[i], "waitState gap %d", i)
			}
		})
	})

	t.Run("space_pause_503_hidden_then_running_then_paused_uses_each_interval", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			sb := &Listed{
				SandboxID: "sb_space_mix", State: "running", StartedAt: startedAt, TemplateID: "tpl_1",
				Metadata: map[string]string{MetaInstance: inst.ID, MetaTenant: inst.TenantID},
			}
			hidden := 0
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusServiceUnavailable, func() {
					hidden = 2
				}),
				onListBefore: func(n int) {
					if n == 6 {
						mu.Lock()
						sb.State = "paused"
						mu.Unlock()
					}
				},
			}
			c := &Client{Prefix: "space", AbsencePolls: MissingPolls, HTTP: &http.Client{Transport: rt}}
			ctx, cancel := context.WithTimeout(t.Context(), stopDispatchTimeout)
			defer cancel()

			start := time.Now()
			err := c.Stop(ctx, target, provider.StopRequest{Instance: inst}, &sandbox.AttemptGate{}, true)
			elapsed := time.Since(start)

			require.NoError(t, err)
			assert.Equal(t, 6, rt.listCount())
			assert.Equal(t, []time.Duration{
				0,
				500 * time.Millisecond,
				500 * time.Millisecond,
				2 * time.Second,
				2 * time.Second,
			}, rt.gaps())
			assert.Equal(t, 5*time.Second, elapsed)
		})
	})

	t.Run("space_pause_503_reappears_paused_on_31st_poll", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			sb := &Listed{
				SandboxID: "sb_space_edge", State: "running", StartedAt: startedAt, TemplateID: "tpl_1",
				Metadata: map[string]string{MetaInstance: inst.ID, MetaTenant: inst.TenantID},
			}
			hidden := 0
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusServiceUnavailable, func() {
					sb.State = "paused"
					hidden = MissingPolls
				}),
			}
			c := &Client{Prefix: "space", AbsencePolls: MissingPolls, HTTP: &http.Client{Transport: rt}}
			ctx, cancel := context.WithTimeout(t.Context(), stopDispatchTimeout)
			defer cancel()

			start := time.Now()
			err := c.Stop(ctx, target, provider.StopRequest{Instance: inst}, &sandbox.AttemptGate{}, true)
			elapsed := time.Since(start)

			require.NoError(t, err)
			assert.Equal(t, MissingPolls+2, rt.listCount())
			assert.Equal(t, 15*time.Second, elapsed)
		})
	})

	t.Run("non_absent_wait_state_keeps_full_interval", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			sb := &Listed{
				SandboxID: "sb_running", State: "running", StartedAt: startedAt, TemplateID: "tpl_1",
				Metadata: map[string]string{MetaInstance: inst.ID, MetaTenant: inst.TenantID},
			}
			hidden := 0
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusNoContent, nil),
				onListBefore: func(n int) {
					if n == 4 {
						mu.Lock()
						sb.State = "paused"
						mu.Unlock()
					}
				},
			}
			c := &Client{Prefix: "e2b", HTTP: &http.Client{Transport: rt}}

			start := time.Now()
			err := c.WaitStateSince(t.Context(), target, inst.ID, "paused", 0, startedAt)
			elapsed := time.Since(start)

			require.NoError(t, err)
			assert.Equal(t, []time.Duration{2 * time.Second, 2 * time.Second, 2 * time.Second}, rt.gaps())
			assert.Equal(t, 6*time.Second, elapsed)
		})
	})

	t.Run("missing_1_last_sleep_uses_absence_interval", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			var sb *Listed
			hidden := 0
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusNoContent, nil),
			}
			c := &Client{Prefix: "space", HTTP: &http.Client{Transport: rt}}

			start := time.Now()
			err := c.WaitState(t.Context(), target, inst.ID, "paused", 1)
			elapsed := time.Since(start)

			require.ErrorContains(t, err, "disappeared")
			assert.Equal(t, 2, rt.listCount())
			assert.Equal(t, []time.Duration{500 * time.Millisecond}, rt.gaps())
			assert.Equal(t, 500*time.Millisecond, elapsed)
		})
	})

	t.Run("missing_0_disappears_immediately", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			var sb *Listed
			hidden := 0
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusNoContent, nil),
			}
			c := &Client{Prefix: "space", HTTP: &http.Client{Transport: rt}}

			start := time.Now()
			err := c.WaitState(t.Context(), target, inst.ID, "paused", 0)
			elapsed := time.Since(start)

			require.ErrorContains(t, err, "disappeared")
			assert.Equal(t, 1, rt.listCount())
			assert.Zero(t, elapsed)
		})
	})

	t.Run("custom_slow_and_fast_poll_intervals_in_wait_state", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			sb := &Listed{
				SandboxID: "sb_slow", State: "running", StartedAt: startedAt, TemplateID: "tpl_1",
				Metadata: map[string]string{MetaInstance: inst.ID, MetaTenant: inst.TenantID},
			}
			hidden := 1
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusNoContent, nil),
				onListBefore: func(n int) {
					if n == 3 {
						mu.Lock()
						sb.State = "paused"
						mu.Unlock()
					}
				},
			}
			c := &Client{Prefix: "space", HTTP: &http.Client{Transport: rt}, PollInterval: 3 * time.Second}

			err := c.WaitStateSince(t.Context(), target, inst.ID, "paused", 2, startedAt)
			require.NoError(t, err)
			assert.Equal(t, []time.Duration{500 * time.Millisecond, 3 * time.Second}, rt.gaps())
		})

		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			sb := &Listed{
				SandboxID: "sb_fast", State: "running", StartedAt: startedAt, TemplateID: "tpl_1",
				Metadata: map[string]string{MetaInstance: inst.ID, MetaTenant: inst.TenantID},
			}
			hidden := 2
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusNoContent, nil),
				onListBefore: func(n int) {
					if n == 4 {
						mu.Lock()
						sb.State = "paused"
						mu.Unlock()
					}
				},
			}
			c := &Client{Prefix: "space", HTTP: &http.Client{Transport: rt}, PollInterval: 15 * time.Millisecond}

			err := c.WaitStateSince(t.Context(), target, inst.ID, "paused", 5, startedAt)
			require.NoError(t, err)
			assert.Equal(t, []time.Duration{15 * time.Millisecond, 15 * time.Millisecond, 15 * time.Millisecond}, rt.gaps())
		})
	})

	t.Run("find_for_deletion_reuses_capped_absence_interval", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			var sb *Listed
			hidden := 0
			rt := &recordingRoundTripper{
				handler: newScriptedSandboxHandler(&mu, &sb, &hidden, http.StatusNoContent, nil),
			}
			c := &Client{Prefix: "space", AbsencePolls: MissingPolls, HTTP: &http.Client{Transport: rt}}

			start := time.Now()
			found, err := c.findForDeletion(t.Context(), target, inst)
			elapsed := time.Since(start)

			require.NoError(t, err)
			assert.Nil(t, found)
			assert.Equal(t, MissingPolls+1, rt.listCount())
			assert.Equal(t, 15*time.Second, elapsed)
			for i, g := range rt.gaps() {
				assert.Equal(t, maxAbsencePollInterval, g, "gap %d", i)
			}
		})
	})
}

func TestStopOnceDefaultPollRealHTTPObserves500msCadence(t *testing.T) {
	t.Parallel()

	var listCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v2/sandboxes" {
			listCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := &Client{Prefix: "e2b", HTTP: srv.Client()}
	inst := provider.Instance{ID: "ins_real_http", TenantID: "tnt_1", TargetID: "tgt_1"}
	target := sandbox.Target{ID: "tgt_1", TenantID: "tnt_1", Endpoint: srv.URL, APIKey: "key"}

	ctx, cancel := context.WithTimeout(t.Context(), 1300*time.Millisecond)
	defer cancel()
	err := c.Stop(ctx, target, provider.StopRequest{Instance: inst, AllowAbsent: true}, &sandbox.AttemptGate{}, false)
	require.ErrorIs(t, err, provider.ErrStopNotDispatched)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.GreaterOrEqual(t, listCalls.Load(), int32(3))
}

func TestWaitStateNonAbsentRealHTTPKeepsFullInterval(t *testing.T) {
	t.Parallel()

	startedAt := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v2/sandboxes" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		state := "running"
		if polls.Add(1) >= 2 {
			state = "paused"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]Listed{{
			SandboxID:  "sb_real_wait",
			State:      state,
			StartedAt:  startedAt,
			TemplateID: "tpl_1",
			Metadata:   map[string]string{MetaInstance: "ins_real_wait", MetaTenant: "tnt_1"},
		}})
	}))
	defer srv.Close()

	c := &Client{Prefix: "e2b", HTTP: srv.Client(), PollInterval: 700 * time.Millisecond}
	target := sandbox.Target{ID: "tgt_1", TenantID: "tnt_1", Endpoint: srv.URL, APIKey: "key"}

	start := time.Now()
	err := c.WaitStateSince(t.Context(), target, "ins_real_wait", "paused", 0, startedAt)
	elapsed := time.Since(start)

	require.NoError(t, err)
	assert.Equal(t, int32(2), polls.Load())
	assert.GreaterOrEqual(t, elapsed, 650*time.Millisecond)
}
