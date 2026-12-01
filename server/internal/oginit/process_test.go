package oginit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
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

// Stop 不等待进行中的启动准备（它可能以 og-init 无权终止的身份运行）；准备随后返回时看到代数已过期，不启动进程。
func TestStopDoesNotWaitForLaunchPreparation(t *testing.T) {
	p := NewProc("t3", io.Discard, quiet)
	entered, release := make(chan struct{}), make(chan struct{})
	spec := ProcSpec{Path: "/bin/sh", Args: []string{"-c", "sleep 30"}, BeforeStart: func(context.Context) error {
		close(entered)
		<-release // 模拟不响应取消的写入
		return nil
	}}
	done := make(chan error, 1)
	go func() { done <- p.runOnce(0, spec) }()
	<-entered
	stopped := make(chan struct{})
	go func() { p.Stop(time.Second); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("Stop waited for launch preparation")
	}
	close(release)
	require.NoError(t, <-done)
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Nil(t, p.cmd, "no process may start after Stop")
}

// 旧的 Stop 只终止它取走的进程：与之并发的 Run 登记的新一代进程不受影响。
func TestStopDoesNotKillNextGeneration(t *testing.T) {
	uid, gid := uint32(os.Getuid()), uint32(os.Getgid()) //nolint:gosec // 测试进程的 uid / gid
	probe := exec.Command("/bin/sh", "-c", "exit 0")
	probe.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}}}
	if err := probe.Run(); err != nil {
		t.Skipf("cannot start a process with explicit credentials here: %v", err)
	}
	p := NewProc("t3", io.Discard, quiet)
	// 第一代忽略 SIGTERM，使旧的 Stop 停在宽限期内。
	old := ProcSpec{Path: "/bin/sh", Args: []string{"-c", "trap '' TERM; sleep 30"}, UID: uid, GID: gid}
	p.Run(old, time.Second)
	waitRunning := func(prev *exec.Cmd) *exec.Cmd {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			p.mu.Lock()
			cmd := p.cmd
			p.mu.Unlock()
			if cmd != nil && cmd != prev {
				return cmd
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("process did not start")
		return nil
	}
	first := waitRunning(nil)
	stopped := make(chan struct{})
	go func() { p.Stop(500 * time.Millisecond); close(stopped) }()
	time.Sleep(50 * time.Millisecond)
	p.Run(ProcSpec{Path: "/bin/sh", Args: []string{"-c", "sleep 30"}, UID: uid, GID: gid}, 0)
	next := waitRunning(first)
	<-stopped
	time.Sleep(100 * time.Millisecond)
	p.mu.Lock()
	cur := p.cmd
	p.mu.Unlock()
	require.Same(t, next, cur)
	require.NoError(t, syscall.Kill(next.Process.Pid, 0), "the next generation must still be running")
	p.Stop(time.Second)
}
