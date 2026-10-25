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
