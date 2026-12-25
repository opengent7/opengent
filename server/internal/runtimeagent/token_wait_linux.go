//go:build linux

package runtimeagent

import (
	"context"
	"time"

	"golang.org/x/sys/unix"
)

type tokenDirWatcher struct {
	fd int
}

func newTokenDirWatcher(dir string) *tokenDirWatcher {
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		return nil
	}
	const mask = unix.IN_CREATE | unix.IN_MOVED_TO | unix.IN_CLOSE_WRITE
	if _, err := unix.InotifyAddWatch(fd, dir, mask); err != nil {
		_ = unix.Close(fd)
		return nil
	}
	return &tokenDirWatcher{fd: fd}
}

func (w *tokenDirWatcher) Drain() {
	if w == nil || w.fd < 0 {
		return
	}
	var buf [4096]byte
	for {
		n, err := unix.Read(w.fd, buf[:])
		if n <= 0 || err != nil {
			return
		}
	}
}

func (w *tokenDirWatcher) Wait(ctx context.Context, pollInterval time.Duration) error {
	if w == nil || w.fd < 0 {
		return waitTokenPoll(ctx, pollInterval)
	}
	waitMax := max(pollInterval, tokenWatchFallbackWait)
	deadline := time.Now().Add(waitMax)
	fds := []unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN}} //nolint:gosec // valid non-negative file descriptor
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil
		}
		slice := min(remaining, 25*time.Millisecond)
		ms := max(int(slice.Milliseconds()), 1)
		n, err := unix.Poll(fds, ms)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			return waitTokenPoll(ctx, pollInterval)
		}
		if n > 0 {
			w.Drain()
			return nil
		}
	}
}

func (w *tokenDirWatcher) Close() {
	if w == nil || w.fd < 0 {
		return
	}
	_ = unix.Close(w.fd)
	w.fd = -1
}
