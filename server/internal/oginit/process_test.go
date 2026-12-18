package oginit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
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

func TestStopDoesNotWaitForLaunchPreparation(t *testing.T) {
	p := NewProc("t3", io.Discard, quiet)
	entered, release := make(chan struct{}), make(chan struct{})
	spec := ProcSpec{Path: "/bin/sh", Args: []string{"-c", "sleep 30"}, BeforeStart: func(context.Context) error {
		close(entered)
		<-release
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

func TestStopDoesNotKillNextGeneration(t *testing.T) {
	uid, gid := uint32(os.Getuid()), uint32(os.Getgid()) //nolint:gosec // 测试进程的 uid / gid
	probe := exec.Command("/bin/sh", "-c", "exit 0")
	probe.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}}}
	if err := probe.Run(); err != nil {
		t.Skipf("cannot start a process with explicit credentials here: %v", err)
	}
	p := NewProc("t3", io.Discard, quiet)
	current := func() *exec.Cmd {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.cmd
	}
	waitRegistered := func(prev *exec.Cmd) *exec.Cmd {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if cmd := current(); cmd != nil && cmd != prev {
				return cmd
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("process was not registered")
		return nil
	}
	sleeper := ProcSpec{Path: "/bin/sh", Args: []string{"-c", "exec sleep 30"}, UID: uid, GID: gid}
	p.Run(sleeper, time.Second)
	first := waitRegistered(nil)

	var next *exec.Cmd
	p.mu.Lock()
	p.stopHook = func() {
		p.Run(sleeper, time.Second)
		next = waitRegistered(first)
	}
	p.mu.Unlock()
	p.Stop(time.Second)

	require.NotNil(t, next)
	require.Same(t, next, current(), "the next generation must stay registered")
	require.NoError(t, syscall.Kill(next.Process.Pid, 0), "the next generation must still be running")
	p.Stop(time.Second)
}

func TestRunOnceReturnsPromptlyWhenDescendantHoldsStdout(t *testing.T) {
	var out bytes.Buffer
	p := NewProc("t3", &out, quiet)
	p.skipCredentials = true
	p.outputDrainGrace = 80 * time.Millisecond

	started := time.Now()
	err := p.runOnce(0, ProcSpec{
		Path: "/bin/sh",
		Args: []string{"-c", "echo ready; (sleep 3) & exit 0"},
	})
	elapsed := time.Since(started)
	require.NoError(t, err)
	require.Less(t, elapsed, time.Second, "runOnce must not block on descendant holding stdout open")
	require.Equal(t, "ready\n", out.String())
	running, _ := p.State()
	require.False(t, running)
}

func TestRunOnceAndStopCleanUpLingeringProcessGroupDescendants(t *testing.T) {
	t.Run("runOnce kills lingering background descendant before returning", func(t *testing.T) {
		pidFile := t.TempDir() + "/bg.pid"
		p := NewProc("t3", io.Discard, quiet)
		p.skipCredentials = true
		p.outputDrainGrace = 50 * time.Millisecond
		p.groupCleanupGrace = 50 * time.Millisecond

		err := p.runOnce(0, ProcSpec{
			Path: "/bin/sh",
			Args: []string{"-c", "sleep 30 >/dev/null 2>&1 & echo $! > " + pidFile + "; exit 0"},
		})
		require.NoError(t, err)

		rawPID, err := os.ReadFile(pidFile)
		require.NoError(t, err)
		var bgPID int
		_, err = fmtSscanf(strings.TrimSpace(string(rawPID)), &bgPID)
		require.NoError(t, err)
		require.Greater(t, bgPID, 1)
		require.ErrorIs(t, syscall.Kill(bgPID, 0), syscall.ESRCH, "lingering descendant must be terminated before runOnce finishes")

		p.Stop(100 * time.Millisecond)
		require.ErrorIs(t, syscall.Kill(bgPID, 0), syscall.ESRCH)
	})

	t.Run("Stop terminates SIGTERM-ignoring descendant after direct child exits", func(t *testing.T) {
		pidFile := t.TempDir() + "/ stubborn.pid"
		pidFile = strings.ReplaceAll(pidFile, " ", "")
		p := NewProc("t3", io.Discard, quiet)
		p.skipCredentials = true
		p.outputDrainGrace = 50 * time.Millisecond
		p.groupCleanupGrace = 60 * time.Millisecond

		p.Run(ProcSpec{
			Path: "/bin/sh",
			Args: []string{"-c", "(trap '' TERM; exec sleep 30) >/dev/null 2>&1 & echo $! > " + pidFile + "; exec sleep 30"},
		}, 60*time.Millisecond)

		var bgPID int
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if raw, err := os.ReadFile(pidFile); err == nil && strings.TrimSpace(string(raw)) != "" {
				if _, err := fmtSscanf(strings.TrimSpace(string(raw)), &bgPID); err == nil && bgPID > 1 {
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		require.Greater(t, bgPID, 1, "background descendant PID file must be written")

		p.Stop(60 * time.Millisecond)
		require.ErrorIs(t, syscall.Kill(bgPID, 0), syscall.ESRCH, "SIGTERM-ignoring descendant must be killed before Stop returns")
	})

	t.Run("blocked log writer does not stall descendant cleanup or runOnce return", func(t *testing.T) {
		pidFile := t.TempDir() + "/blocked_out.pid"
		unblockOut := make(chan struct{})
		defer close(unblockOut)

		p := NewProc("t3", blockingOutputWriter{release: unblockOut}, quiet)
		p.skipCredentials = true
		p.outputDrainGrace = 30 * time.Millisecond
		p.groupCleanupGrace = 30 * time.Millisecond

		started := time.Now()
		done := make(chan error, 1)
		go func() {
			done <- p.runOnce(0, ProcSpec{
				Path: "/bin/sh",
				Args: []string{"-c", "echo line-that-blocks-writer; sleep 30 >/dev/null 2>&1 & echo $! > " + pidFile + "; exit 0"},
			})
		}()

		select {
		case err := <-done:
			require.Error(t, err)
		case <-time.After(300 * time.Millisecond):
			t.Fatal("runOnce blocked on hung output writer and failed to clean up process group within bound")
		}
		require.Less(t, time.Since(started), 300*time.Millisecond)

		rawPID, err := os.ReadFile(pidFile)
		require.NoError(t, err)
		var bgPID int
		_, err = fmtSscanf(strings.TrimSpace(string(rawPID)), &bgPID)
		require.NoError(t, err)
		require.Greater(t, bgPID, 1)
		require.ErrorIs(t, syscall.Kill(bgPID, 0), syscall.ESRCH, "background descendant must be dead even while out.Write is blocked")
	})

	t.Run("production shared Tee logger and output writer blocked from start does not stall /usr/bin/true", func(t *testing.T) {
		unblockOut := make(chan struct{})
		defer close(unblockOut)

		sharedOut := Tee(blockingOutputWriter{release: unblockOut}, NewLogRing(64, 4096))
		sharedLogger := slog.New(slog.NewJSONHandler(sharedOut, nil))
		p := NewProc("t3", sharedOut, sharedLogger)
		p.skipCredentials = true
		p.outputDrainGrace = 30 * time.Millisecond
		p.groupCleanupGrace = 30 * time.Millisecond

		done := make(chan error, 1)
		go func() {
			done <- p.runOnce(0, ProcSpec{Path: "/usr/bin/true"})
		}()

		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(250 * time.Millisecond):
			t.Fatal("runOnce stalled on synchronous logger write to blocked shared writer")
		}
	})

	t.Run("asyncLog captures retry_in backoff by value without race across backoff doubling", func(t *testing.T) {
		h := &delayedRetryInHandler{delay: 35 * time.Millisecond}
		p := NewProc("t3", io.Discard, slog.New(h))
		p.skipCredentials = true
		p.initialBackoff = 20 * time.Millisecond
		p.outputDrainGrace = 20 * time.Millisecond
		p.groupCleanupGrace = 20 * time.Millisecond

		p.Run(ProcSpec{Path: "/usr/bin/false"}, 50*time.Millisecond)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if len(h.snapshot()) >= 2 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		p.Stop(50 * time.Millisecond)

		got := h.snapshot()
		require.GreaterOrEqual(t, len(got), 2, "expected at least two restart log entries")
		require.Equal(t, 20*time.Millisecond, got[0], "first restart log must record initial backoff, not mutated next backoff")
		require.Equal(t, 40*time.Millisecond, got[1], "second restart log must record doubled backoff")
	})

	t.Run("repeated restarts against blocked writer cap blocked writer goroutines to 1 and preserve credential filtering", func(t *testing.T) {
		unblockOut := make(chan struct{})
		cw := &countingBlockingWriter{release: unblockOut}
		p := NewProc("t3", cw, quiet)
		p.skipCredentials = true
		p.outputDrainGrace = 15 * time.Millisecond
		p.groupCleanupGrace = 15 * time.Millisecond

		beforeGoroutines := runtime.NumGoroutine()
		for i := range 8 {
			err := p.runOnce(0, ProcSpec{
				Path:     "/bin/sh",
				Args:     []string{"-c", "echo token=secret; echo visible-line"},
				DropLine: dropSecretLine,
			})
			require.ErrorIs(t, err, errDrainProcessOutputTimedOut, "iteration %d", i)
		}
		p.Stop(30 * time.Millisecond)

		require.Equal(t, int32(1), cw.inFlight.Load(), "at most 1 writer goroutine may remain blocked on out.Write across 8 restarts")
		require.LessOrEqual(t, runtime.NumGoroutine()-beforeGoroutines, 2, "goroutines must not accumulate per restart")

		close(unblockOut)
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) && cw.inFlight.Load() > 0 {
			time.Sleep(5 * time.Millisecond)
		}
		require.Zero(t, cw.inFlight.Load())
		require.NotContains(t, cw.writtenString(), "token=secret")
		require.Equal(t, "visible-line\n", cw.writtenString())
	})
}

func TestProcRunStateRecordsExitCodeImmediatelyAndResetsOnRun(t *testing.T) {
	p := NewProc("t3", io.Discard, quiet)
	p.skipCredentials = true
	// Long backoff proves RunRestarts and LastExitCode are visible BEFORE backoff finishes.
	p.initialBackoff = 5 * time.Second
	p.outputDrainGrace = 20 * time.Millisecond
	p.groupCleanupGrace = 20 * time.Millisecond

	p.Run(ProcSpec{Path: "/bin/sh", Args: []string{"-c", "exit 76"}}, 50*time.Millisecond)
	deadline := time.Now().Add(2 * time.Second)
	var running bool
	var restarts, runRestarts int
	var lastExitCode *int
	for time.Now().Before(deadline) {
		running, restarts, runRestarts, lastExitCode = p.RunState()
		if runRestarts >= 1 && lastExitCode != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	require.False(t, running)
	require.Equal(t, 0, restarts, "cumulative restarts only increments after backoff completes")
	require.Equal(t, 1, runRestarts, "runRestarts must increment immediately on exit before backoff")
	require.NotNil(t, lastExitCode)
	require.Equal(t, 76, *lastExitCode)

	// Mutating returned pointer must not affect internal Proc state.
	*lastExitCode = 999
	_, _, _, checkCode := p.RunState()
	require.NotNil(t, checkCode)
	require.Equal(t, 76, *checkCode)

	// Crash-loop with short backoff increments both runRestarts and cumulative restarts.
	p.initialBackoff = 15 * time.Millisecond
	p.Run(ProcSpec{Path: "/bin/sh", Args: []string{"-c", "exit 0"}}, 50*time.Millisecond)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, restarts, runRestarts, lastExitCode = p.RunState()
		if restarts >= 2 && runRestarts >= 2 && lastExitCode != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	require.GreaterOrEqual(t, restarts, 2)
	require.GreaterOrEqual(t, runRestarts, 2)
	require.NotNil(t, lastExitCode)
	require.Equal(t, 0, *lastExitCode)

	// Next Proc.Run resets runRestarts=0 and lastExitCode=nil while keeping cumulative restarts.
	prevRestarts := restarts
	p.Run(ProcSpec{Path: "/bin/sh", Args: []string{"-c", "exec sleep 30"}}, 50*time.Millisecond)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		running, restarts, runRestarts, lastExitCode = p.RunState()
		if running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	require.True(t, running)
	require.GreaterOrEqual(t, restarts, prevRestarts, "cumulative restarts must remain monotonic across Run")
	require.Equal(t, 0, runRestarts, "Proc.Run must reset runRestarts")
	require.Nil(t, lastExitCode, "Proc.Run must reset lastExitCode")

	// Clean Stop must not record a crash exit or increment runRestarts.
	p.Stop(100 * time.Millisecond)
	running, _, runRestarts, lastExitCode = p.RunState()
	require.False(t, running)
	require.Equal(t, 0, runRestarts)
	require.Nil(t, lastExitCode)
}

func TestT3RuntimeStartEnforcesBeforeStartAndReportsExitStatus(t *testing.T) {
	binDir := t.TempDir()
	sleepScript := binDir + "/t3-sleep"
	require.NoError(t, os.WriteFile(sleepScript, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700)) //nolint:gosec // test executable
	exit76Script := binDir + "/t3-exit76"
	require.NoError(t, os.WriteFile(exit76Script, []byte("#!/bin/sh\nexit 76\n"), 0o700)) //nolint:gosec // test executable

	p := NewProc("t3", io.Discard, quiet)
	p.skipCredentials = true
	p.initialBackoff = 5 * time.Second
	p.outputDrainGrace = 20 * time.Millisecond
	p.groupCleanupGrace = 20 * time.Millisecond
	t.Cleanup(func() { p.Stop(100 * time.Millisecond) })

	// 1. D-118: T3Runtime.Start must ALWAYS enforce BeforeStart (re-writing environment-id) even on cold start.
	rt := &T3Runtime{
		Proc:  p,
		Agent: &AgentExec{Home: t.TempDir(), T3Home: t.TempDir(), T3Bin: sleepScript, Self: "/nonexistent/og-init-self"},
		Grace: 50 * time.Millisecond,
	}
	prelaunch := []File{{Path: EnvironmentIDFilePath, Content: "env-1\n", Mode: 0o600}}
	require.NoError(t, rt.Start(nil, prelaunch))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if rt.Status().RunRestarts >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	st := rt.Status()
	require.False(t, st.RuntimeRunning, "cold start must enforce BeforeStart before launching T3 (D-118)")
	require.GreaterOrEqual(t, st.RunRestarts, 1)
	require.Nil(t, st.LastExitCode, "BeforeStart failure must not fabricate a child exit code")

	// 2. Fatal exit code propagates through T3Runtime.Status().
	p.Stop(50 * time.Millisecond)
	rt.Agent.T3Bin = exit76Script
	require.NoError(t, rt.Start(nil, nil))
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st = rt.Status()
		if st.RunRestarts >= 1 && st.LastExitCode != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	require.False(t, st.RuntimeRunning)
	require.Equal(t, 1, st.RunRestarts)
	require.NotNil(t, st.LastExitCode)
	require.Equal(t, 76, *st.LastExitCode)
}

type delayedRetryInHandler struct {
	delay   time.Duration
	mu      sync.Mutex
	retries []time.Duration
}

func (h *delayedRetryInHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *delayedRetryInHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "process exited, restarting" {
		time.Sleep(h.delay)
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "retry_in" {
				h.mu.Lock()
				h.retries = append(h.retries, a.Value.Resolve().Duration())
				h.mu.Unlock()
			}
			return true
		})
	}
	return nil
}

func (h *delayedRetryInHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *delayedRetryInHandler) WithGroup(string) slog.Handler      { return h }

func (h *delayedRetryInHandler) snapshot() []time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]time.Duration(nil), h.retries...)
}

type countingBlockingWriter struct {
	release  <-chan struct{}
	inFlight atomic.Int32
	mu       sync.Mutex
	buf      bytes.Buffer
}

func (w *countingBlockingWriter) Write(b []byte) (int, error) {
	w.inFlight.Add(1)
	defer w.inFlight.Add(-1)
	<-w.release
	w.mu.Lock()
	_, _ = w.buf.Write(b)
	w.mu.Unlock()
	return len(b), nil
}

func (w *countingBlockingWriter) writtenString() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

type blockingOutputWriter struct{ release <-chan struct{} }

func (w blockingOutputWriter) Write(b []byte) (int, error) {
	<-w.release
	return len(b), nil
}

func fmtSscanf(s string, dst *int) (int, error) {
	v, err := strconvAtoi(s)
	if err != nil {
		return 0, err
	}
	*dst = v
	return 1, nil
}

func strconvAtoi(s string) (int, error) {
	var n int
	if s == "" {
		return 0, errors.New("empty pid")
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, errors.New("invalid pid")
		}
		n = n*10 + int(r-'0')
	}
	return n, nil
}
