package cache

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

const redisBatchChunkSize = 256

type Redis struct {
	cli *redis.Client
}

var (
	compareAndExpire = redis.NewScript(`if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("PEXPIRE", KEYS[1], ARGV[2]) else return 0 end`)
	compareAndDelete = redis.NewScript(`if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) else return 0 end`)
)

func NewRedis(url string) (*Redis, error) {
	if url == "" {
		return nil, errors.New("cache: redis url is required")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		return nil, errors.New("cache: invalid redis url")
	}
	// external: go-redis/v9 defaults ContextTimeoutEnabled to false and falls back to its multi-second ReadTimeout/WriteTimeout even when ctx has a shorter deadline.
	opts.ContextTimeoutEnabled = true
	return &Redis{cli: redis.NewClient(opts)}, nil
}

func (r *Redis) Get(ctx context.Context, key string) (string, bool, error) {
	v, err := r.cli.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("cache get: %w", err)
	}
	return v, true, nil
}

func (r *Redis) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	if ttl <= 0 {
		return ErrInvalidTTL
	}
	if err := r.cli.Set(ctx, key, value, ttl).Err(); err != nil {
		return fmt.Errorf("cache set: %w", err)
	}
	return nil
}

func (r *Redis) CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		return false, ErrInvalidTTL
	}
	// external: Redis minimum expiration precision is 1ms; sub-millisecond positive TTLs would truncate to 0 and delete keys.
	n, err := compareAndExpire.Run(ctx, r.cli, []string{key}, value, max(ttl.Milliseconds(), 1)).Int()
	if err != nil {
		return false, fmt.Errorf("cache compare-and-expire: %w", err)
	}
	return n == 1, nil
}

func isNoScriptError(err error) bool {
	return errors.Is(err, redis.ErrNoScript) || redis.HasErrorPrefix(err, "NOSCRIPT")
}

func (r *Redis) CompareAndExpireBatch(ctx context.Context, keys []string, value string, ttl time.Duration) ([]bool, error) {
	if ttl <= 0 {
		return nil, ErrInvalidTTL
	}
	if len(keys) == 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("cache compare-and-expire batch: %w", err)
	}
	// external: Redis minimum expiration precision is 1ms; sub-millisecond positive TTLs would truncate to 0 and delete keys.
	ttlMs := max(ttl.Milliseconds(), 1)
	out := make([]bool, len(keys))
	for start := 0; start < len(keys); start += redisBatchChunkSize {
		end := min(start+redisBatchChunkSize, len(keys))
		if err := r.compareAndExpireChunk(ctx, keys[start:end], value, ttlMs, out[start:end]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (r *Redis) compareAndExpireChunk(ctx context.Context, keys []string, value string, ttlMs int64, dst []bool) error {
	for attempt := range 2 {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("cache compare-and-expire batch: %w", err)
		}
		cmds := make([]*redis.Cmd, len(keys))
		_, pipeErr := r.cli.Pipelined(ctx, func(pipe redis.Pipeliner) error {
			for i, key := range keys {
				cmds[i] = compareAndExpire.Run(ctx, pipe, []string{key}, value, ttlMs)
			}
			return nil
		})
		noScript := false
		var firstErr error
		if pipeErr != nil {
			if isNoScriptError(pipeErr) {
				noScript = true
			} else {
				firstErr = pipeErr
			}
		}
		for i, cmd := range cmds {
			n, err := cmd.Int()
			if err != nil {
				if isNoScriptError(err) {
					noScript = true
					continue
				}
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			dst[i] = n == 1
		}
		if firstErr != nil {
			return fmt.Errorf("cache compare-and-expire batch: %w", firstErr)
		}
		if !noScript {
			return nil
		}
		if attempt == 1 {
			return fmt.Errorf("cache compare-and-expire batch: %w", cmp.Or[error](pipeErr, redis.ErrNoScript))
		}
		// external: go-redis Script.Run does not retry NOSCRIPT inside a pipeline, so load the script once and replay the chunk.
		if err := compareAndExpire.Load(ctx, r.cli).Err(); err != nil {
			return fmt.Errorf("cache compare-and-expire batch load script: %w", err)
		}
	}
	return nil
}

func (r *Redis) CompareAndDelete(ctx context.Context, key, value string) (bool, error) {
	n, err := compareAndDelete.Run(ctx, r.cli, []string{key}, value).Int()
	if err != nil {
		return false, fmt.Errorf("cache compare-and-delete: %w", err)
	}
	return n == 1, nil
}

func (r *Redis) Close() error { return r.cli.Close() }
