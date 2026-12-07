package oginit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

type signalEvent struct {
	pgid int
	sig  syscall.Signal
}

type procPropMachine struct {
	t           *testing.T
	proc        *Proc
	wantRunning bool
	currentPID  int
	seenPIDs    []int
	seenSet     map[int]struct{}

	sigMu     sync.Mutex
	sigEvents []signalEvent
}

func newProcPropMachine(t *testing.T) *procPropMachine {
	p := NewProc("prop-t3", io.Discard, quiet)
	p.skipCredentials = true
	p.outputDrainGrace = 25 * time.Millisecond
	p.groupCleanupGrace = 25 * time.Millisecond
	p.initialBackoff = 15 * time.Millisecond

	m := &procPropMachine{
		t:       t,
		proc:    p,
		seenSet: map[int]struct{}{},
	}
	p.Signal = func(pgid int, sig syscall.Signal, uid, gid uint32) error {
		m.sigMu.Lock()
		m.sigEvents = append(m.sigEvents, signalEvent{pgid: pgid, sig: sig})
		m.sigMu.Unlock()
		return DirectSignal(pgid, sig, uid, gid)
	}
	t.Cleanup(func() {
		p.Stop(150 * time.Millisecond)
	})
	return m
}

func (m *procPropMachine) sleeperSpec(beforeStart func(context.Context) error) ProcSpec {
	return ProcSpec{
		Path:        "/bin/sh",
		Args:        []string{"-c", "exec sleep 30"},
		BeforeStart: beforeStart,
	}
}

func (m *procPropMachine) currentProcPID() (int, bool) {
	m.proc.mu.Lock()
	defer m.proc.mu.Unlock()
	return m.proc.pgid, m.proc.running
}

func (m *procPropMachine) trackPID(pid int) {
	if pid <= 0 {
		return
	}
	if _, ok := m.seenSet[pid]; !ok {
		m.seenSet[pid] = struct{}{}
		m.seenPIDs = append(m.seenPIDs, pid)
	}
}

func (m *procPropMachine) waitForPID(t *testing.T, prevPID int) int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		pid, running := m.currentProcPID()
		if running && pid > 0 && pid != prevPID {
			m.trackPID(pid)
			return pid
		}
		time.Sleep(5 * time.Millisecond)
	}
	pid, running := m.currentProcPID()
	t.Fatalf("timed out waiting for child process (prevPID=%d curPID=%d running=%v)", prevPID, pid, running)
	return 0
}

func (m *procPropMachine) waitPIDDead(t *testing.T, pid int) {
	t.Helper()
	if pid <= 0 {
		return
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("process %d is still alive after expected exit", pid)
}

func (m *procPropMachine) Step(g *proptest.Gen) proptest.Action {
	choice := g.Int(0, 5)
	switch choice {
	case 0:
		// Run with immediate BeforeStart -> spawns a new live generation.
		return proptest.Action{
			Name: "RunReady",
			Run: func(t *testing.T) {
				oldPID := m.currentPID
				var prepCalls atomic.Int32
				m.proc.Run(m.sleeperSpec(func(context.Context) error {
					prepCalls.Add(1)
					return nil
				}), 100*time.Millisecond)
				newPID := m.waitForPID(t, oldPID)
				if prepCalls.Load() < 1 {
					t.Fatalf("BeforeStart was not called before spawn")
				}
				if oldPID > 0 {
					m.waitPIDDead(t, oldPID)
				}
				m.currentPID = newPID
				m.wantRunning = true
			},
		}

	case 1:
		// Run with controllable BeforeStart gate, Stop while blocked, then release late BeforeStart.
		// Late BeforeStart after Stop MUST NEVER spawn a child!
		return proptest.Action{
			Name: "RunGatedThenStop",
			Run: func(t *testing.T) {
				entered := make(chan struct{})
				release := make(chan struct{})
				finished := make(chan struct{})
				var enteredOnce, finishedOnce sync.Once
				var ctxCanceled atomic.Bool

				m.proc.Run(m.sleeperSpec(func(ctx context.Context) error {
					enteredOnce.Do(func() { close(entered) })
					<-release
					ctxCanceled.Store(ctx.Err() != nil)
					finishedOnce.Do(func() { close(finished) })
					return nil
				}), 100*time.Millisecond)

				select {
				case <-entered:
				case <-time.After(2 * time.Second):
					t.Fatal("timed out waiting for gated BeforeStart entry")
				}

				// Stop must return immediately without waiting for release.
				stopped := make(chan struct{})
				go func() {
					m.proc.Stop(100 * time.Millisecond)
					close(stopped)
				}()
				select {
				case <-stopped:
				case <-time.After(time.Second):
					close(release)
					t.Fatal("Stop blocked on gated BeforeStart")
				}

				// Release the late BeforeStart; stale gen check must prevent spawning.
				close(release)
				select {
				case <-finished:
				case <-time.After(2 * time.Second):
					t.Fatal("gated BeforeStart did not return after release")
				}
				// Brief yield so runOnce finishes stale-gen return cleanly.
				time.Sleep(15 * time.Millisecond)

				if !ctxCanceled.Load() {
					t.Fatal("Stop did not cancel BeforeStart context")
				}
				if pid, running := m.currentProcPID(); pid != 0 || running {
					t.Fatalf("late BeforeStart spawned child after Stop: pid=%d running=%v", pid, running)
				}
				if m.currentPID > 0 {
					m.waitPIDDead(t, m.currentPID)
				}
				m.currentPID = 0
				m.wantRunning = false
			},
		}

	case 2:
		// Stop: terminates any running generation and guarantees 0 active children.
		return proptest.Action{
			Name: "Stop",
			Run: func(t *testing.T) {
				oldPID := m.currentPID
				m.proc.Stop(100 * time.Millisecond)
				if oldPID > 0 {
					m.waitPIDDead(t, oldPID)
				}
				m.currentPID = 0
				m.wantRunning = false
			},
		}

	case 3:
		// Overlapping Stop + Run via stopHook: old Stop MUST ONLY kill old gen and
		// NEVER signal or unregister the newer generation PID!
		if !m.wantRunning || m.currentPID == 0 {
			return proptest.Action{
				Name: "RunAfterIdle",
				Run: func(t *testing.T) {
					m.proc.Run(m.sleeperSpec(nil), 100*time.Millisecond)
					m.currentPID = m.waitForPID(t, 0)
					m.wantRunning = true
				},
			}
		}
		return proptest.Action{
			Name: "StopOverlappingNextRun",
			Run: func(t *testing.T) {
				oldPID := m.currentPID
				var nextPID int
				m.sigMu.Lock()
				sigIdxBefore := len(m.sigEvents)
				m.sigMu.Unlock()

				m.proc.mu.Lock()
				m.proc.stopHook = func() {
					m.proc.Run(m.sleeperSpec(nil), 100*time.Millisecond)
					nextPID = m.waitForPID(t, oldPID)
				}
				m.proc.mu.Unlock()

				m.proc.Stop(100 * time.Millisecond)
				m.waitPIDDead(t, oldPID)

				if nextPID <= 0 || nextPID == oldPID {
					t.Fatalf("next generation failed to start: old=%d next=%d", oldPID, nextPID)
				}
				// Verify old Stop NEVER sent SIGTERM/SIGKILL to nextPID.
				m.sigMu.Lock()
				recent := append([]signalEvent(nil), m.sigEvents[sigIdxBefore:]...)
				m.sigMu.Unlock()
				for _, ev := range recent {
					if ev.pgid == nextPID && (ev.sig == syscall.SIGTERM || ev.sig == syscall.SIGKILL) {
						t.Fatalf("old Stop sent lethal signal %v to newer generation PID %d (old=%d)", ev.sig, nextPID, oldPID)
					}
				}
				if err := syscall.Kill(nextPID, 0); err != nil {
					t.Fatalf("newer generation PID %d died during old Stop: %v", nextPID, err)
				}
				m.currentPID = nextPID
				m.wantRunning = true
			},
		}

	case 4:
		// Simulate unexpected child crash -> supervisor restarts into a fresh PID.
		if !m.wantRunning || m.currentPID == 0 {
			return proptest.Action{
				Name: "StopIdempotent",
				Run: func(*testing.T) {
					m.proc.Stop(80 * time.Millisecond)
					m.currentPID = 0
					m.wantRunning = false
				},
			}
		}
		return proptest.Action{
			Name: "SimulateChildExit",
			Run: func(t *testing.T) {
				oldPID := m.currentPID
				_, restartsBefore := m.proc.State()
				if err := syscall.Kill(oldPID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
					t.Fatalf("kill child %d: %v", oldPID, err)
				}
				newPID := m.waitForPID(t, oldPID)
				m.waitPIDDead(t, oldPID)
				_, restartsAfter := m.proc.State()
				if restartsAfter <= restartsBefore {
					t.Fatalf("restarts did not increment after child exit: before=%d after=%d", restartsBefore, restartsAfter)
				}
				m.currentPID = newPID
				m.wantRunning = true
			},
		}

	default:
		// Failing BeforeStart on attempt 1, then succeeding on attempt 2 (tests backoff retry).
		return proptest.Action{
			Name: "RunWithTransientBeforeStartErr",
			Run: func(t *testing.T) {
				oldPID := m.currentPID
				var attempts atomic.Int32
				m.proc.Run(m.sleeperSpec(func(context.Context) error {
					if attempts.Add(1) == 1 {
						return errors.New("transient before-start error")
					}
					return nil
				}), 100*time.Millisecond)
				newPID := m.waitForPID(t, oldPID)
				if attempts.Load() < 2 {
					t.Fatalf("expected retry after transient BeforeStart error, got attempts=%d", attempts.Load())
				}
				if oldPID > 0 {
					m.waitPIDDead(t, oldPID)
				}
				m.currentPID = newPID
				m.wantRunning = true
			},
		}
	}
}

func (m *procPropMachine) Check(t *testing.T) {
	t.Helper()
	pid, running := m.currentProcPID()
	m.proc.mu.Lock()
	hasCmd := m.proc.cmd != nil
	m.proc.mu.Unlock()

	var alive []int
	for _, p := range m.seenPIDs {
		if err := syscall.Kill(p, 0); err == nil {
			alive = append(alive, p)
		}
	}

	if m.wantRunning {
		if !running || !hasCmd || pid <= 0 || pid != m.currentPID {
			t.Fatalf("want running PID %d, got running=%v hasCmd=%v pid=%d", m.currentPID, running, hasCmd, pid)
		}
		if len(alive) != 1 || alive[0] != m.currentPID {
			t.Fatalf("quiescent running state must have exactly 1 alive child [%d], got %v", m.currentPID, alive)
		}
	} else {
		if running || hasCmd || pid != 0 {
			t.Fatalf("want stopped, got running=%v hasCmd=%v pid=%d", running, hasCmd, pid)
		}
		if len(alive) != 0 {
			t.Fatalf("quiescent stopped state must have 0 alive children, got %v", alive)
		}
	}
}

func TestProcLifecycleStateMachineProp(t *testing.T) {
	t.Parallel()

	proptest.RunStateMachine(t, 10, 8, func(_ *proptest.Gen) proptest.Machine {
		return newProcPropMachine(t)
	})
}

var strictNpmCodePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,39}$`)

func TestACPInstallNpmErrorCodeNoCredentialLeakProp(t *testing.T) {
	t.Parallel()

	validCodes := []string{"E401", "E403", "E404", "EINTEGRITY", "ECONNRESET", "ETIMEDOUT", "ENOTFOUND", "EAI_AGAIN", "E407"}

	proptest.Check(t, 400, func(t *testing.T, g *proptest.Gen) {
		user := "u" + g.AlphaNum(3, 8)
		pass := "sec_" + g.AlphaNum(8, 16)
		token := "npm_" + g.AlphaNum(12, 24)
		credURL := fmt.Sprintf("https://%s:%s@registry.example.internal:8443/pkg?token=%s", user, pass, token)
		proxyURL := fmt.Sprintf("http://proxy_%s:%s@10.20.30.40:3128", user, pass)

		var lines []string
		// Mix noise, credentialed URLs, near-miss poisoned lines, and valid npm code lines.
		nLines := g.Int(1, 24)
		wantLastCode := ""
		for range nLines {
			switch g.Int(0, 6) {
			case 0:
				lines = append(lines, "npm error request to "+credURL+" failed, reason: connect ECONNREFUSED")
			case 1:
				lines = append(lines, "npm ERR! proxy "+proxyURL+" Authorization: Bearer "+token)
			case 2:
				// Near-miss lines that embed credentials after "code" MUST NOT match!
				lines = append(lines, "npm error code "+credURL)
				lines = append(lines, "npm ERR! code E401 "+pass)
				lines = append(lines, "npm error code lower_case_secret_"+pass)
			case 3:
				lines = append(lines, g.UTF8(0, 40)+" _authToken="+token)
			case 4:
				code := proptest.OneOf(g, validCodes...)
				prefix := proptest.OneOf(g, "npm error code ", "npm ERR! code ")
				lines = append(lines, prefix+code)
				wantLastCode = code
			default:
				lines = append(lines, "npm verbose "+g.AlphaNum(4, 30))
			}
		}

		stderr := []byte(strings.Join(lines, "\n") + "\n")
		tb := &tailBuffer{max: npmStderrTail}
		for _, chunk := range g.ChunkSplit(stderr, 1, 64) {
			if _, err := tb.Write(chunk); err != nil {
				t.Fatalf("tailBuffer.Write failed: %v", err)
			}
		}
		if len(tb.buf) > npmStderrTail {
			t.Fatalf("tailBuffer exceeded max %d: len=%d", npmStderrTail, len(tb.buf))
		}

		got := npmErrorCode(tb.buf)
		if got != "" && !strictNpmCodePattern.MatchString(got) {
			t.Fatalf("npmErrorCode returned non-structured value %q", got)
		}
		for _, forbidden := range []string{credURL, proxyURL, pass, token, "http://", "https://", "@", ":", "/", "Bearer"} {
			if strings.Contains(got, forbidden) {
				t.Fatalf("npmErrorCode leaked credential substring %q in %q", forbidden, got)
			}
		}
		if len(stderr) <= npmStderrTail && got != wantLastCode {
			t.Fatalf("npmErrorCode = %q, want %q (stderr=%q)", got, wantLastCode, string(stderr))
		}

		// Also verify artifactDownloadError never leaks credentialed URLs through Error() / shortError().
		uErr := &url.Error{Op: "Get", URL: credURL, Err: errors.New("connection reset")}
		wrapped := fmt.Errorf("download: %w", &artifactDownloadError{cause: uErr})
		msg := shortError(wrapped)
		for _, forbidden := range []string{credURL, user, pass, token, "registry.example.internal"} {
			if strings.Contains(msg, forbidden) {
				t.Fatalf("artifactDownloadError leaked %q in %q", forbidden, msg)
			}
		}
		if !errors.Is(wrapped, uErr) {
			t.Fatal("artifactDownloadError must preserve underlying error chain via Unwrap")
		}
	})
}
