package oginit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCopyProcessOutputDrainsOversizedLine(t *testing.T) {
	input := strings.NewReader("ready\n" + strings.Repeat("x", 2<<20) + "\nsecret suffix\n")
	var out bytes.Buffer
	err := copyProcessOutput(input, &out, nil)
	require.ErrorIs(t, err, bufio.ErrTooLong)
	require.Zero(t, input.Len(), "the child pipe must be drained before waiting for exit")
	require.Equal(t, "ready\n", out.String())
}

type failingProcessOutput struct{ err error }

func (w failingProcessOutput) Write([]byte) (int, error) { return 0, w.err }

func TestCopyProcessOutputDrainsAfterWriteFailure(t *testing.T) {
	writeErr := errors.New("output unavailable")
	input := strings.NewReader("ready\n" + strings.Repeat("more output\n", 1<<16))
	err := copyProcessOutput(input, failingProcessOutput{err: writeErr}, nil)
	require.ErrorIs(t, err, writeErr)
	require.Zero(t, input.Len())
}

func TestCopyProcessOutputFiltersCredentials(t *testing.T) {
	var out bytes.Buffer
	err := copyProcessOutput(strings.NewReader("ready\ntoken=secret\ndone\n"), &out, dropSecretLine)
	require.NoError(t, err)
	require.Equal(t, "ready\ndone\n", out.String())
	require.NoError(t, copyProcessOutput(strings.NewReader(""), io.Discard, nil))
}

// 每次启动尝试前都执行 BeforeStart（监管循环的自动重启同样经过 runOnce）；失败时不启动进程。
func TestRunOnceCallsBeforeStartEveryAttempt(t *testing.T) {
	p := NewProc("t3", io.Discard, quiet)
	calls := 0
	spec := ProcSpec{Path: "/nonexistent/og-test-binary", BeforeStart: func(context.Context) error { calls++; return nil }}
	require.Error(t, p.runOnce(0, spec))
	require.Error(t, p.runOnce(0, spec))
	require.Equal(t, 2, calls)

	prepErr := errors.New("write failed")
	spec.BeforeStart = func(context.Context) error { return prepErr }
	require.ErrorIs(t, p.runOnce(0, spec), prepErr)
}

// Stop 取消并等待进行中的启动准备：返回后准备不再产生副作用，也不会启动进程。
func TestStopCancelsPendingLaunchPreparation(t *testing.T) {
	p := NewProc("t3", io.Discard, quiet)
	entered, release := make(chan struct{}), make(chan struct{})
	var wrote, started bool
	spec := ProcSpec{Path: "/bin/sh", Args: []string{"-c", "exit 0"}, BeforeStart: func(ctx context.Context) error {
		close(entered)
		<-release
		if ctx.Err() != nil {
			return ctx.Err()
		}
		wrote = true
		return nil
	}}
	done := make(chan error, 1)
	go func() { done <- p.runOnce(0, spec) }()
	<-entered
	stopped := make(chan struct{})
	go func() { p.Stop(time.Second); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("Stop returned while launch preparation was still running")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	<-stopped
	err := <-done
	p.mu.Lock()
	started = p.cmd != nil
	p.mu.Unlock()
	require.False(t, wrote, "preparation must not write after Stop")
	require.False(t, started, "no process may start after Stop")
	require.ErrorIs(t, err, context.Canceled)
}
