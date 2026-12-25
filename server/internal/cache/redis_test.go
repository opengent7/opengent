package cache

import (
	"context"
	"net"
	"strings"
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
