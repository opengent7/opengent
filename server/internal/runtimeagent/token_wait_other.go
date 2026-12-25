//go:build !linux

package runtimeagent

import (
	"context"
	"time"
)

type tokenDirWatcher struct{}

func newTokenDirWatcher(string) *tokenDirWatcher { return nil }

func (*tokenDirWatcher) Drain() {}

func (*tokenDirWatcher) Wait(ctx context.Context, pollInterval time.Duration) error {
	return waitTokenPoll(ctx, pollInterval)
}

func (*tokenDirWatcher) Close() {}
