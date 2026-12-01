package oginit

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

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
	spec := ProcSpec{Path: "/nonexistent/og-test-binary", BeforeStart: func() error { calls++; return nil }}
	require.Error(t, p.runOnce(0, spec))
	require.Error(t, p.runOnce(0, spec))
	require.Equal(t, 2, calls)

	prepErr := errors.New("write failed")
	spec.BeforeStart = func() error { return prepErr }
	require.ErrorIs(t, p.runOnce(0, spec), prepErr)
}
