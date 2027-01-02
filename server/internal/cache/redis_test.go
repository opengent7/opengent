package cache

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestNewRedisDoesNotExposeCredentials(t *testing.T) {
	const password = "private-redis-password"
	for _, rawURL := range []string{
		"redis://user:" + password + "@localhost:invalid/0",
		"redis://user:" + password + "@localhost/%zz",
		"redis://user:" + password + "@localhost/0?read_timeout=" + password,
	} {
		client, err := NewRedis(rawURL)
		if client != nil {
			_ = client.Close()
		}
		if err == nil {
			t.Fatal("invalid redis url accepted")
		}
		if strings.Contains(err.Error(), password) {
			t.Fatal("redis configuration error contains credentials")
		}
	}
}

type captureExpiryHook struct {
	t   *testing.T
	ttl int64
}

func (h captureExpiryHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h captureExpiryHook) ProcessHook(_ redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		args := cmd.Args()
		if cmd.Name() != "evalsha" || len(args) != 6 || args[5] != h.ttl {
			h.t.Errorf("expiry command = %v, want ttl %d ms", args, h.ttl)
		}
		result, ok := cmd.(*redis.Cmd)
		if !ok {
			h.t.Fatalf("expiry command has type %T", cmd)
		}
		result.SetVal(int64(1))
		return nil
	}
}

func (h captureExpiryHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func TestRedisCompareAndExpireKeepsPositiveTTL(t *testing.T) {
	for _, tc := range []struct {
		ttl  time.Duration
		want int64
	}{
		{ttl: time.Nanosecond, want: 1},
		{ttl: time.Millisecond - time.Nanosecond, want: 1},
		{ttl: time.Millisecond, want: 1},
		{ttl: 1500 * time.Microsecond, want: 1},
		{ttl: time.Second, want: 1000},
	} {
		t.Run(tc.ttl.String(), func(t *testing.T) {
			cli := redis.NewClient(&redis.Options{
				Dialer: func(context.Context, string, string) (net.Conn, error) {
					t.Fatal("command capture must not connect to redis")
					return nil, nil
				},
			})
			t.Cleanup(func() { _ = cli.Close() })
			cli.AddHook(captureExpiryHook{t: t, ttl: tc.want})
			r := &Redis{cli: cli}
			ok, err := r.CompareAndExpire(t.Context(), "lease", "owner", tc.ttl)
			if err != nil || !ok {
				t.Fatalf("renew lease: ok=%v err=%v", ok, err)
			}
		})
	}
}

func TestNewRedisEnablesContextTimeoutAndBoundsTCPBlackhole(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	done := make(chan struct{})
	defer func() {
		close(done)
		_ = ln.Close()
	}()
	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				<-done
			}(conn)
		}
	}()

	r, err := NewRedis("redis://" + ln.Addr().String() + "/0")
	if err != nil {
		t.Fatalf("NewRedis: %v", err)
	}
	defer func() { _ = r.Close() }()

	if !r.cli.Options().ContextTimeoutEnabled {
		t.Fatal("NewRedis must enable go-redis ContextTimeoutEnabled so ctx deadlines bound socket I/O")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err = r.WindowAllow(ctx, "og:rl:blackhole", 5, time.Minute, 1)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected blackhole WindowAllow to fail with timeout")
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("WindowAllow ignored ctx deadline on TCP blackhole: took %v", elapsed)
	}
}

type fakeRedisEntry struct {
	value     string
	expiresAt time.Time
}

type fakeCompareAndExpireHook struct {
	t             *testing.T
	mu            sync.Mutex
	now           time.Time
	entries       map[string]fakeRedisEntry
	scriptLoaded  bool
	noScriptKeys  map[string]bool
	evalErr       error
	forcePipeErr  error
	failKey       map[string]error
	pipelineCalls int
	pipelineSizes []int
	singleCalls   int
	evalShaCalls  int
	evalCalls     int
	seenTTLs      []int64
}

func newFakeCompareAndExpireRedis(t *testing.T, hook *fakeCompareAndExpireHook) *Redis {
	t.Helper()
	cli := redis.NewClient(&redis.Options{
		Dialer: func(context.Context, string, string) (net.Conn, error) {
			t.Fatal("fakeCompareAndExpireHook must not dial TCP")
			return nil, nil
		},
	})
	t.Cleanup(func() { _ = cli.Close() })
	cli.AddHook(hook)
	return &Redis{cli: cli}
}

func (h *fakeCompareAndExpireHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *fakeCompareAndExpireHook) ProcessHook(_ redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.singleCalls++
		err := fmt.Errorf("unexpected single command %v (SCRIPT LOAD must not be used)", cmd.Args())
		h.t.Error(err)
		cmd.SetErr(err)
		return err
	}
}

func (h *fakeCompareAndExpireHook) ProcessPipelineHook(_ redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(_ context.Context, cmds []redis.Cmder) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.pipelineCalls++
		h.pipelineSizes = append(h.pipelineSizes, len(cmds))
		if h.forcePipeErr != nil {
			for _, cmd := range cmds {
				cmd.SetErr(h.forcePipeErr)
			}
			return h.forcePipeErr
		}
		var firstErr error
		wantHash := compareAndExpire.Hash()
		for _, cmder := range cmds {
			args := cmder.Args()
			isEvalSha := cmder.Name() == "evalsha" && len(args) == 6 && args[1] == wantHash && args[2] == 1
			isEval := cmder.Name() == "eval" && len(args) == 6 && args[2] == 1
			if !isEvalSha && !isEval {
				h.t.Errorf("unexpected pipeline command: %v", args)
				err := errors.New("unexpected pipeline command")
				cmder.SetErr(err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if isEvalSha {
				h.evalShaCalls++
			} else {
				h.evalCalls++
			}
			key, _ := args[3].(string)
			val, _ := args[4].(string)
			ttlMs, ok := args[5].(int64)
			if !ok {
				h.t.Errorf("ttl arg has type %T, want int64", args[5])
			}
			h.seenTTLs = append(h.seenTTLs, ttlMs)
			if err, fail := h.failKey[key]; fail {
				cmder.SetErr(err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if isEvalSha && (!h.scriptLoaded || h.noScriptKeys[key]) {
				cmder.SetErr(redis.ErrNoScript)
				if firstErr == nil {
					firstErr = redis.ErrNoScript
				}
				continue
			}
			if isEval {
				if h.evalErr != nil {
					cmder.SetErr(h.evalErr)
					if firstErr == nil {
						firstErr = h.evalErr
					}
					continue
				}
				h.scriptLoaded = true
				delete(h.noScriptKeys, key)
			}
			cmd, ok := cmder.(*redis.Cmd)
			if !ok {
				h.t.Fatalf("pipeline command has type %T", cmder)
			}
			entry, exists := h.entries[key]
			if !exists || !h.now.Before(entry.expiresAt) {
				delete(h.entries, key)
				cmd.SetVal(int64(0))
				continue
			}
			if entry.value != val {
				cmd.SetVal(int64(0))
				continue
			}
			entry.expiresAt = h.now.Add(time.Duration(ttlMs) * time.Millisecond)
			h.entries[key] = entry
			cmd.SetVal(int64(1))
		}
		return firstErr
	}
}

func TestRedisCompareAndExpireBatch(t *testing.T) {
	baseNow := time.Unix(1_700_000_000, 0)

	t.Run("empty_keys_returns_nil_without_rpc", func(t *testing.T) {
		hook := &fakeCompareAndExpireHook{t: t, now: baseNow, scriptLoaded: true}
		r := newFakeCompareAndExpireRedis(t, hook)
		got, err := r.CompareAndExpireBatch(t.Context(), nil, "hub-1", time.Second)
		if err != nil || got != nil {
			t.Fatalf("nil keys: got=%v err=%v", got, err)
		}
		got, err = r.CompareAndExpireBatch(t.Context(), []string{}, "hub-1", time.Second)
		if err != nil || got != nil {
			t.Fatalf("empty keys: got=%v err=%v", got, err)
		}
		if hook.pipelineCalls != 0 {
			t.Fatalf("pipelineCalls = %d, want 0", hook.pipelineCalls)
		}
	})

	t.Run("invalid_ttl_returns_ErrInvalidTTL", func(t *testing.T) {
		hook := &fakeCompareAndExpireHook{t: t, now: baseNow, scriptLoaded: true}
		r := newFakeCompareAndExpireRedis(t, hook)
		for _, ttl := range []time.Duration{0, -time.Millisecond} {
			if _, err := r.CompareAndExpireBatch(t.Context(), []string{"k1"}, "hub-1", ttl); !errors.Is(err, ErrInvalidTTL) {
				t.Fatalf("ttl=%v: err=%v, want ErrInvalidTTL", ttl, err)
			}
			if _, err := r.CompareAndExpireBatch(t.Context(), nil, "hub-1", ttl); !errors.Is(err, ErrInvalidTTL) {
				t.Fatalf("nil keys ttl=%v: err=%v, want ErrInvalidTTL", ttl, err)
			}
		}
		if hook.pipelineCalls != 0 {
			t.Fatalf("pipelineCalls = %d, want 0", hook.pipelineCalls)
		}
	})

	t.Run("mixed_batch_semantics_and_ttl_extension", func(t *testing.T) {
		initialExp := baseNow.Add(10 * time.Second)
		hook := &fakeCompareAndExpireHook{
			t:            t,
			now:          baseNow,
			scriptLoaded: true,
			entries: map[string]fakeRedisEntry{
				"k_match_1":  {value: "hub-1", expiresAt: initialExp},
				"k_mismatch": {value: "hub-2", expiresAt: initialExp},
				"k_expired":  {value: "hub-1", expiresAt: baseNow.Add(-time.Second)},
				"k_match_2":  {value: "hub-1", expiresAt: baseNow.Add(5 * time.Second)},
			},
		}
		r := newFakeCompareAndExpireRedis(t, hook)
		keys := []string{"k_match_1", "k_mismatch", "k_missing", "k_expired", "k_match_2"}
		got, err := r.CompareAndExpireBatch(t.Context(), keys, "hub-1", 45*time.Second)
		if err != nil {
			t.Fatalf("CompareAndExpireBatch: %v", err)
		}
		want := []bool{true, false, false, false, true}
		if !slices.Equal(got, want) {
			t.Fatalf("results = %v, want %v", got, want)
		}
		if hook.pipelineCalls != 1 || !slices.Equal(hook.pipelineSizes, []int{5}) {
			t.Fatalf("pipelines = %d sizes=%v, want 1 [5]", hook.pipelineCalls, hook.pipelineSizes)
		}
		wantExtended := baseNow.Add(45 * time.Second)
		if !hook.entries["k_match_1"].expiresAt.Equal(wantExtended) {
			t.Fatalf("k_match_1 expiry = %v, want %v", hook.entries["k_match_1"].expiresAt, wantExtended)
		}
		if !hook.entries["k_match_2"].expiresAt.Equal(wantExtended) {
			t.Fatalf("k_match_2 expiry = %v, want %v", hook.entries["k_match_2"].expiresAt, wantExtended)
		}
		if !hook.entries["k_mismatch"].expiresAt.Equal(initialExp) {
			t.Fatalf("k_mismatch expiry was modified: got %v, want %v", hook.entries["k_mismatch"].expiresAt, initialExp)
		}
	})

	t.Run("sub_millisecond_positive_ttl_clamps_to_1ms", func(t *testing.T) {
		for _, tc := range []struct {
			ttl  time.Duration
			want int64
		}{
			{ttl: time.Nanosecond, want: 1},
			{ttl: time.Millisecond - time.Nanosecond, want: 1},
			{ttl: time.Millisecond, want: 1},
			{ttl: 1500 * time.Microsecond, want: 1},
			{ttl: time.Second, want: 1000},
		} {
			hook := &fakeCompareAndExpireHook{
				t:            t,
				now:          baseNow,
				scriptLoaded: true,
				entries: map[string]fakeRedisEntry{
					"k1": {value: "hub-1", expiresAt: baseNow.Add(time.Minute)},
				},
			}
			r := newFakeCompareAndExpireRedis(t, hook)
			got, err := r.CompareAndExpireBatch(t.Context(), []string{"k1"}, "hub-1", tc.ttl)
			if err != nil || !slices.Equal(got, []bool{true}) {
				t.Fatalf("ttl=%v: got=%v err=%v", tc.ttl, got, err)
			}
			if !slices.Equal(hook.seenTTLs, []int64{tc.want}) {
				t.Fatalf("ttl=%v: seenTTLs=%v, want [%d]", tc.ttl, hook.seenTTLs, tc.want)
			}
		}
	})

	t.Run("multi_chunk_600_keys_chunks_at_256_and_preserves_order", func(t *testing.T) {
		const n = 600
		entries := make(map[string]fakeRedisEntry, n)
		keys := make([]string, n)
		want := make([]bool, n)
		for i := range n {
			k := fmt.Sprintf("k_%04d", i)
			keys[i] = k
			switch i % 3 {
			case 0:
				entries[k] = fakeRedisEntry{value: "hub-1", expiresAt: baseNow.Add(time.Minute)}
				want[i] = true
			case 1:
				entries[k] = fakeRedisEntry{value: "hub-other", expiresAt: baseNow.Add(time.Minute)}
				want[i] = false
			}
		}
		hook := &fakeCompareAndExpireHook{
			t:            t,
			now:          baseNow,
			scriptLoaded: true,
			entries:      entries,
		}
		r := newFakeCompareAndExpireRedis(t, hook)
		got, err := r.CompareAndExpireBatch(t.Context(), keys, "hub-1", 30*time.Second)
		if err != nil {
			t.Fatalf("CompareAndExpireBatch: %v", err)
		}
		if !slices.Equal(got, want) {
			t.Fatal("multi-chunk results mismatch")
		}
		if hook.pipelineCalls != 3 || !slices.Equal(hook.pipelineSizes, []int{256, 256, 88}) {
			t.Fatalf("pipelines=%d sizes=%v, want 3 [256 256 88]", hook.pipelineCalls, hook.pipelineSizes)
		}
	})

	t.Run("noscript_falls_back_to_pipelined_eval_without_script_load", func(t *testing.T) {
		hook := &fakeCompareAndExpireHook{
			t:            t,
			now:          baseNow,
			scriptLoaded: false,
			entries: map[string]fakeRedisEntry{
				"k1": {value: "hub-1", expiresAt: baseNow.Add(time.Minute)},
				"k2": {value: "hub-2", expiresAt: baseNow.Add(time.Minute)},
			},
		}
		r := newFakeCompareAndExpireRedis(t, hook)
		got, err := r.CompareAndExpireBatch(t.Context(), []string{"k1", "k2", "k3"}, "hub-1", 30*time.Second)
		if err != nil {
			t.Fatalf("CompareAndExpireBatch after NOSCRIPT: %v", err)
		}
		if !slices.Equal(got, []bool{true, false, false}) {
			t.Fatalf("results = %v, want [true false false]", got)
		}
		if hook.singleCalls != 0 {
			t.Fatalf("singleCalls = %d, want 0 (must not issue SCRIPT LOAD)", hook.singleCalls)
		}
		if hook.pipelineCalls != 2 || hook.evalShaCalls != 3 || hook.evalCalls != 3 {
			t.Fatalf("pipelines=%d evalSha=%d eval=%d, want 2, 3, 3",
				hook.pipelineCalls, hook.evalShaCalls, hook.evalCalls)
		}

		got, err = r.CompareAndExpireBatch(t.Context(), []string{"k1", "k2", "k3"}, "hub-1", 30*time.Second)
		if err != nil || !slices.Equal(got, []bool{true, false, false}) {
			t.Fatalf("warm call after EVAL fallback: got=%v err=%v", got, err)
		}
		if hook.pipelineCalls != 3 || hook.evalCalls != 3 {
			t.Fatalf("warm call should stay on EVALSHA: pipelines=%d eval=%d, want 3, 3",
				hook.pipelineCalls, hook.evalCalls)
		}
	})

	t.Run("partial_noscript_retries_only_affected_keys_and_preserves_order", func(t *testing.T) {
		hook := &fakeCompareAndExpireHook{
			t:            t,
			now:          baseNow,
			scriptLoaded: true,
			noScriptKeys: map[string]bool{"k2": true, "k4": true},
			entries: map[string]fakeRedisEntry{
				"k1": {value: "hub-1", expiresAt: baseNow.Add(time.Minute)},
				"k2": {value: "hub-1", expiresAt: baseNow.Add(time.Minute)},
				"k3": {value: "hub-2", expiresAt: baseNow.Add(time.Minute)},
				"k4": {value: "hub-2", expiresAt: baseNow.Add(time.Minute)},
			},
		}
		r := newFakeCompareAndExpireRedis(t, hook)
		got, err := r.CompareAndExpireBatch(t.Context(), []string{"k1", "k2", "k3", "k4", "k5"}, "hub-1", 30*time.Second)
		if err != nil {
			t.Fatalf("CompareAndExpireBatch partial NOSCRIPT: %v", err)
		}
		if !slices.Equal(got, []bool{true, true, false, false, false}) {
			t.Fatalf("results = %v, want [true true false false false]", got)
		}
		if hook.singleCalls != 0 {
			t.Fatalf("singleCalls = %d, want 0", hook.singleCalls)
		}
		if hook.pipelineCalls != 2 || !slices.Equal(hook.pipelineSizes, []int{5, 2}) || hook.evalCalls != 2 {
			t.Fatalf("pipelines=%d sizes=%v eval=%d, want 2 [5 2] 2",
				hook.pipelineCalls, hook.pipelineSizes, hook.evalCalls)
		}
	})

	t.Run("eval_fallback_error_fails_closed_after_single_retry", func(t *testing.T) {
		evalFailure := errors.New("NOPERM eval blocked")
		hook := &fakeCompareAndExpireHook{
			t:            t,
			now:          baseNow,
			scriptLoaded: false,
			evalErr:      evalFailure,
			entries: map[string]fakeRedisEntry{
				"k1": {value: "hub-1", expiresAt: baseNow.Add(time.Minute)},
			},
		}
		r := newFakeCompareAndExpireRedis(t, hook)
		got, err := r.CompareAndExpireBatch(t.Context(), []string{"k1"}, "hub-1", 30*time.Second)
		if !errors.Is(err, evalFailure) || got != nil {
			t.Fatalf("EVAL retry failure: got=%v err=%v, want %v", got, err, evalFailure)
		}
		if hook.singleCalls != 0 || hook.pipelineCalls != 2 || hook.evalCalls != 1 {
			t.Fatalf("singleCalls=%d pipelineCalls=%d evalCalls=%d, want 0, 2, 1",
				hook.singleCalls, hook.pipelineCalls, hook.evalCalls)
		}
	})

	t.Run("partial_non_noscript_error_fails_closed_without_retry", func(t *testing.T) {
		wrongType := errors.New("WRONGTYPE Operation against a key holding the wrong kind of value")
		hook := &fakeCompareAndExpireHook{
			t:            t,
			now:          baseNow,
			scriptLoaded: false,
			failKey:      map[string]error{"k2": wrongType},
			entries: map[string]fakeRedisEntry{
				"k1": {value: "hub-1", expiresAt: baseNow.Add(time.Minute)},
			},
		}
		r := newFakeCompareAndExpireRedis(t, hook)
		if _, err := r.CompareAndExpireBatch(t.Context(), []string{"k1", "k2"}, "hub-1", 30*time.Second); !errors.Is(err, wrongType) {
			t.Fatalf("partial non-NOSCRIPT error: err=%v, want %v", err, wrongType)
		}
		if hook.singleCalls != 0 || hook.pipelineCalls != 1 || hook.evalCalls != 0 {
			t.Fatalf("singleCalls=%d pipelineCalls=%d evalCalls=%d, want 0, 1, 0",
				hook.singleCalls, hook.pipelineCalls, hook.evalCalls)
		}
	})

	t.Run("cancelled_ctx_fails_closed_without_pipeline", func(t *testing.T) {
		hook := &fakeCompareAndExpireHook{t: t, now: baseNow, scriptLoaded: true}
		r := newFakeCompareAndExpireRedis(t, hook)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := r.CompareAndExpireBatch(ctx, []string{"k1"}, "hub-1", time.Second); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled ctx: err=%v, want context.Canceled", err)
		}
		if hook.pipelineCalls != 0 {
			t.Fatalf("pipelineCalls = %d, want 0", hook.pipelineCalls)
		}
	})

	t.Run("dropped_tcp_connection_and_blackhole_fail_closed", func(t *testing.T) {
		dropLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen drop: %v", err)
		}
		defer func() { _ = dropLn.Close() }()
		go func() {
			for {
				conn, aerr := dropLn.Accept()
				if aerr != nil {
					return
				}
				go func(c net.Conn) {
					buf := make([]byte, 256)
					_, _ = c.Read(buf)
					_ = c.Close()
				}(conn)
			}
		}()

		dropRedis, err := NewRedis("redis://" + dropLn.Addr().String() + "/0")
		if err != nil {
			t.Fatalf("NewRedis drop: %v", err)
		}
		defer func() { _ = dropRedis.Close() }()

		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		if _, err := dropRedis.CompareAndExpireBatch(ctx, []string{"k1", "k2"}, "hub-1", time.Minute); err == nil {
			t.Fatal("expected dropped TCP connection to fail closed")
		}

		blackholeLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen blackhole: %v", err)
		}
		bhDone := make(chan struct{})
		defer func() {
			close(bhDone)
			_ = blackholeLn.Close()
		}()
		go func() {
			for {
				conn, aerr := blackholeLn.Accept()
				if aerr != nil {
					return
				}
				go func(c net.Conn) {
					defer func() { _ = c.Close() }()
					<-bhDone
				}(conn)
			}
		}()

		bhRedis, err := NewRedis("redis://" + blackholeLn.Addr().String() + "/0")
		if err != nil {
			t.Fatalf("NewRedis blackhole: %v", err)
		}
		defer func() { _ = bhRedis.Close() }()

		bhCtx, bhCancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer bhCancel()
		start := time.Now()
		if _, err := bhRedis.CompareAndExpireBatch(bhCtx, []string{"k1", "k2"}, "hub-1", time.Minute); err == nil {
			t.Fatal("expected blackhole CompareAndExpireBatch to fail with timeout")
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("CompareAndExpireBatch ignored ctx deadline on TCP blackhole: took %v", elapsed)
		}
	})
}

type fakeSetNXHook struct {
	mu      sync.Mutex
	entries map[string]string
	err     error
	cmds    [][]any
}

func (*fakeSetNXHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *fakeSetNXHook) ProcessHook(_ redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		args := slices.Clone(cmd.Args())
		h.cmds = append(h.cmds, args)
		if h.err != nil {
			cmd.SetErr(h.err)
			return h.err
		}
		if len(args) < 3 {
			return fmt.Errorf("unexpected setnx args: %v", args)
		}
		key, _ := args[1].(string)
		val, _ := args[2].(string)
		bc, ok := cmd.(*redis.BoolCmd)
		if !ok {
			return fmt.Errorf("unexpected cmd type %T", cmd)
		}
		if _, exists := h.entries[key]; exists {
			bc.SetVal(false)
			return nil
		}
		h.entries[key] = val
		bc.SetVal(true)
		return nil
	}
}

func (*fakeSetNXHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func TestRedisSetNX(t *testing.T) {
	hook := &fakeSetNXHook{entries: make(map[string]string)}
	cli := redis.NewClient(&redis.Options{
		Dialer: func(context.Context, string, string) (net.Conn, error) {
			t.Fatal("fakeSetNXHook must not dial redis")
			return nil, nil
		},
	})
	t.Cleanup(func() { _ = cli.Close() })
	cli.AddHook(hook)
	r := &Redis{cli: cli}

	for _, ttl := range []time.Duration{0, -time.Second} {
		if ok, err := r.SetNX(t.Context(), "k", "v", ttl); !errors.Is(err, ErrInvalidTTL) || ok {
			t.Fatalf("SetNX(ttl=%v) = (%v, %v), want (false, ErrInvalidTTL)", ttl, ok, err)
		}
	}

	ok, err := r.SetNX(t.Context(), "owner:1", "hub-a", time.Nanosecond)
	if err != nil || !ok {
		t.Fatalf("SetNX absent sub-ms = (%v, %v), want (true, nil)", ok, err)
	}
	hook.mu.Lock()
	if len(hook.cmds) != 1 || hook.cmds[0][0] != "set" {
		hook.mu.Unlock()
		t.Fatalf("unexpected setnx command: %v", hook.cmds)
	}
	gotArgs := slices.Clone(hook.cmds[0])
	hook.mu.Unlock()
	if !slices.Contains(gotArgs, any("nx")) || !slices.Contains(gotArgs, any("px")) || !slices.Contains(gotArgs, any(int64(1))) {
		t.Fatalf("sub-ms SetNX args = %v, want set with px 1 nx", gotArgs)
	}

	ok, err = r.SetNX(t.Context(), "owner:1", "hub-b", 30*time.Second)
	if err != nil || ok {
		t.Fatalf("SetNX existing = (%v, %v), want (false, nil)", ok, err)
	}
	hook.mu.Lock()
	if hook.entries["owner:1"] != "hub-a" {
		hook.mu.Unlock()
		t.Fatalf("existing entry overwritten: %q", hook.entries["owner:1"])
	}
	boom := errors.New("redis unavailable")
	hook.err = boom
	hook.mu.Unlock()

	if ok, err := r.SetNX(t.Context(), "owner:2", "hub-a", time.Second); !errors.Is(err, boom) || ok {
		t.Fatalf("SetNX error = (%v, %v), want (false, %v)", ok, err, boom)
	}
}
