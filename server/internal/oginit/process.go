package oginit

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/oklog/ulid/v2"
)

type ProcSpec struct {
	Path         string
	Args         []string
	Env          []string
	UID          uint32
	GID          uint32
	Dir          string
	DropLine     func(line string) bool
	BeforeStart  func(ctx context.Context) (stdin []byte, err error)
	AfterAttempt func()
}

type Signaler func(pgid int, sig syscall.Signal, uid, gid uint32) error

func DirectSignal(pgid int, sig syscall.Signal, _, _ uint32) error { return syscall.Kill(-pgid, sig) }

const SignalExitNoProcess = 3

func SignalAs(self string) Signaler {
	return func(pgid int, sig syscall.Signal, uid, gid uint32) error {
		cmd := exec.Command(self, "signal", strconv.Itoa(pgid), strconv.Itoa(int(sig))) //nolint:gosec // 固定命令
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}}}
		if err := cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitCode() == SignalExitNoProcess {
				return syscall.ESRCH
			}
			return err
		}
		return nil
	}
}

const DefaultColdStartReservationTimeout = 6 * time.Minute

var errColdStartReservationActive = errors.New("cold-start reservation is active")

type coldStartReservation struct {
	id        string
	expired   bool
	inFlight  int
	canceled  chan struct{}
	cancelFn  func()
	idleTimer *time.Timer
}

var (
	reservationULIDMu      sync.Mutex
	reservationULIDEntropy = ulid.Monotonic(rand.Reader, 0)
)

func newPrefixedULID(prefix string) string {
	reservationULIDMu.Lock()
	id := ulid.MustNew(ulid.Timestamp(time.Now()), reservationULIDEntropy)
	reservationULIDMu.Unlock()
	return prefix + "_" + strings.ToLower(id.String())
}

type Proc struct {
	name   string
	out    io.Writer
	logger *slog.Logger
	Signal Signaler

	cancelLaunch      context.CancelFunc
	launchDone        chan struct{}
	stopHook          func()
	outputDrainGrace  time.Duration
	groupCleanupGrace time.Duration
	initialBackoff    time.Duration
	skipCredentials   bool

	mu                sync.Mutex
	gen               int
	stopCh            chan struct{}
	loopDone          chan struct{}
	activeLoops       int
	loopActive        bool
	unreservedWriters int
	res               *coldStartReservation
	currentBootID     int64
	cmd               *exec.Cmd
	pgid              int
	spec              ProcSpec
	running           bool
	restarts          int
	runRestarts       int
	lastExitCode      *int
	exited            chan struct{}

	outMu   sync.Mutex
	outBusy chan struct{}

	logMu      sync.Mutex
	logQueue   []func()
	logRunning bool
}

func NewProc(name string, out io.Writer, logger *slog.Logger) *Proc {
	return &Proc{name: name, out: out, logger: logger}
}

func (p *Proc) Run(spec ProcSpec, grace time.Duration) {
	p.Stop(grace)
	p.mu.Lock()
	p.gen++
	gen := p.gen
	stopCh := make(chan struct{})
	loopDone := make(chan struct{})
	p.stopCh = stopCh
	p.loopDone = loopDone
	p.activeLoops++
	p.loopActive = true
	p.runRestarts = 0
	p.lastExitCode = nil
	p.mu.Unlock()
	go p.loop(gen, stopCh, loopDone, spec)
}

func (p *Proc) loop(gen int, stopCh <-chan struct{}, loopDone chan struct{}, spec ProcSpec) {
	defer func() {
		p.mu.Lock()
		p.activeLoops--
		p.loopActive = p.activeLoops > 0
		if p.loopDone == loopDone {
			p.loopDone = nil
		}
		p.mu.Unlock()
		close(loopDone)
	}()
	baseBackoff := p.initialBackoff
	if baseBackoff <= 0 {
		baseBackoff = time.Second
	}
	backoff := baseBackoff
	for {
		started := time.Now()
		exitCode, err := p.runOnceExit(gen, spec)
		p.mu.Lock()
		current := p.gen == gen
		if current {
			p.running = false
			p.lastExitCode = exitCode
			p.runRestarts++
		}
		p.mu.Unlock()
		if !current {
			return
		}
		if time.Since(started) > time.Minute {
			backoff = baseBackoff
		}
		retryIn := backoff
		p.asyncLog(func() {
			p.logger.Warn("process exited, restarting", "process", p.name, "error", err, "retry_in", retryIn)
		})
		timer := time.NewTimer(retryIn)
		select {
		case <-stopCh:
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(retryIn*2, 30*time.Second)
		p.mu.Lock()
		if p.gen != gen {
			p.mu.Unlock()
			return
		}
		p.restarts++
		p.mu.Unlock()
	}
}

func (p *Proc) cleanupAttemptIfCurrent(gen int, spec ProcSpec) {
	if spec.AfterAttempt == nil {
		return
	}
	p.mu.Lock()
	current := p.gen == gen
	p.mu.Unlock()
	if current {
		spec.AfterAttempt()
	}
}

func (p *Proc) runOnceExit(gen int, spec ProcSpec) (*int, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var input []byte
	for {
		p.mu.Lock()
		if p.gen != gen {
			p.mu.Unlock()
			return nil, nil
		}
		p.cancelLaunch = cancel
		if waitPrev := p.launchDone; waitPrev != nil {
			p.mu.Unlock()
			select {
			case <-waitPrev:
				continue
			case <-ctx.Done():
				return nil, nil
			}
		}
		if spec.BeforeStart == nil {
			p.cancelLaunch = nil
			p.mu.Unlock()
			break
		}
		done := make(chan struct{})
		p.launchDone = done
		p.mu.Unlock()

		var err error
		input, err = spec.BeforeStart(ctx)
		defer clear(input)
		p.mu.Lock()
		if p.gen == gen {
			p.cancelLaunch = nil
		}
		if p.launchDone == done {
			p.launchDone = nil
		}
		p.mu.Unlock()
		close(done)
		if err != nil {
			p.cleanupAttemptIfCurrent(gen, spec)
			return nil, fmt.Errorf("prepare %s: %w", p.name, err)
		}
		break
	}
	p.mu.Lock()
	stale := p.gen != gen
	p.mu.Unlock()
	if stale {
		return nil, nil
	}
	cmd := exec.Command(spec.Path, spec.Args...) //nolint:gosec // 规格来自 og-init 内部，不来自外部输入
	cmd.Env = spec.Env
	cmd.Dir = spec.Dir
	if len(input) > 0 {
		cmd.Stdin = bytes.NewReader(input)
	}
	sysAttr := &syscall.SysProcAttr{
		Setpgid: true,
	}
	if !p.skipCredentials {
		sysAttr.Credential = &syscall.Credential{Uid: spec.UID, Gid: spec.GID, Groups: []uint32{}}
	}
	cmd.SysProcAttr = sysAttr
	exited := make(chan struct{})
	p.mu.Lock()
	if p.gen != gen {
		p.mu.Unlock()
		return nil, nil
	}
	stdout, stdoutW, err := os.Pipe()
	if err != nil {
		p.mu.Unlock()
		p.cleanupAttemptIfCurrent(gen, spec)
		return nil, err
	}
	cmd.Stdout = stdoutW
	cmd.Stderr = stdoutW
	if err := cmd.Start(); err != nil {
		p.mu.Unlock()
		_ = stdoutW.Close()
		_ = stdout.Close()
		p.cleanupAttemptIfCurrent(gen, spec)
		return nil, err
	}
	_ = stdoutW.Close()
	pgid := cmd.Process.Pid
	p.currentBootID++
	p.cmd, p.pgid, p.spec, p.running, p.exited = cmd, pgid, spec, true, exited
	p.mu.Unlock()
	uid := spec.UID
	p.asyncLog(func() {
		p.logger.Info("process started", "process", p.name, "pid", pgid, "uid", uid)
	})

	abortOutput := make(chan struct{})
	outputDone := make(chan error, 1)
	go func() {
		pw := &procAbortWriter{proc: p, abort: abortOutput}
		defer func() { _ = pw.Close() }()
		outputDone <- copyProcessOutput(stdout, pw, spec.DropLine)
	}()

	waitErr := cmd.Wait()
	var exitCode *int
	if waitErr == nil {
		code := 0
		exitCode = &code
	} else {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			code := exitErr.ExitCode()
			exitCode = &code
		}
	}
	p.mu.Lock()
	if p.gen == gen && p.cmd == cmd {
		p.cmd, p.running = nil, false
	}
	p.mu.Unlock()
	p.cleanupAttemptIfCurrent(gen, spec)

	drainGrace := p.outputDrainGrace
	if drainGrace <= 0 {
		drainGrace = 200 * time.Millisecond
	}
	var outputErr error
	select {
	case outputErr = <-outputDone:
		close(abortOutput)
		_ = stdout.Close()
	case <-time.After(drainGrace):
		close(abortOutput)
		_ = stdout.Close()
		outputErr = <-outputDone
	}

	cleanupGrace := p.groupCleanupGrace
	if cleanupGrace <= 0 {
		cleanupGrace = 200 * time.Millisecond
	}
	p.cleanupProcessGroup(pgid, spec, cleanupGrace)
	p.mu.Lock()
	if p.gen == gen && p.pgid == pgid {
		p.pgid = 0
	}
	p.mu.Unlock()
	close(exited)
	return exitCode, errors.Join(outputErr, waitErr)
}

func (p *Proc) cleanupProcessGroup(pgid int, spec ProcSpec, grace time.Duration) {
	if pgid <= 0 {
		return
	}
	sig := p.signaler()
	if errors.Is(sig(pgid, 0, spec.UID, spec.GID), syscall.ESRCH) {
		return
	}
	_ = sig(pgid, syscall.SIGTERM, spec.UID, spec.GID)
	pollUntilDead := func(budget time.Duration) bool {
		deadline := time.Now().Add(budget)
		wait := 10 * time.Millisecond
		for {
			if errors.Is(sig(pgid, 0, spec.UID, spec.GID), syscall.ESRCH) {
				return true
			}
			rem := time.Until(deadline)
			if rem <= 0 {
				return false
			}
			time.Sleep(min(wait, rem))
			wait = min(wait*2, 100*time.Millisecond)
		}
	}
	if pollUntilDead(grace) {
		return
	}
	_ = sig(pgid, syscall.SIGKILL, spec.UID, spec.GID)
	killWait := min(max(grace, 50*time.Millisecond), 500*time.Millisecond)
	_ = pollUntilDead(killWait)
}

const (
	processOutputReadBufSize  = 64 * 1024
	processOutputMaxLineBytes = 1024 * 1024
	processOutputBatchBytes   = 32 * 1024
)

var dropSecretLineFuncPtr = reflect.ValueOf(dropSecretLine).Pointer()

func copyProcessOutput(stdout io.Reader, out io.Writer, dropLine func(string) bool) error {
	useSecretBytes := dropLine != nil && reflect.ValueOf(dropLine).Pointer() == dropSecretLineFuncPtr
	br := bufio.NewReaderSize(stdout, processOutputReadBufSize)
	batch := make([]byte, 0, processOutputBatchBytes)
	var longLine []byte

	flushBatch := func() error {
		if len(batch) == 0 {
			return nil
		}
		_, err := out.Write(batch)
		batch = batch[:0]
		if err != nil {
			return fmt.Errorf("write process output: %w", err)
		}
		return nil
	}

	var outputErr error
	for {
		frag, err := br.ReadSlice('\n')
		var line []byte
		if errors.Is(err, bufio.ErrBufferFull) {
			longLine = append(longLine[:0], frag...)
			for errors.Is(err, bufio.ErrBufferFull) {
				if len(longLine) > processOutputMaxLineBytes {
					break
				}
				frag, err = br.ReadSlice('\n')
				longLine = append(longLine, frag...)
			}
			line = longLine
		} else {
			line = frag
		}

		hasNewline := len(line) > 0 && line[len(line)-1] == '\n'
		if hasNewline {
			line = line[:len(line)-1]
		}
		if len(line) > processOutputMaxLineBytes || (errors.Is(err, bufio.ErrBufferFull) && len(line) >= processOutputMaxLineBytes) {
			if ferr := flushBatch(); ferr != nil {
				outputErr = ferr
			} else {
				outputErr = fmt.Errorf("read process output: %w", bufio.ErrTooLong)
			}
			break
		}
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}

		if len(line) > 0 || hasNewline {
			dropped := false
			if useSecretBytes {
				dropped = dropSecretLineBytes(line)
			} else if dropLine != nil {
				dropped = dropLine(string(line))
			}
			if !dropped {
				batch = append(batch, line...)
				batch = append(batch, '\n')
			}
		}

		shouldFlush := len(batch) >= processOutputBatchBytes || err != nil
		if !shouldFlush && len(batch) > 0 {
			buffered := br.Buffered()
			if buffered == 0 {
				shouldFlush = true
			} else if peek, perr := br.Peek(buffered); perr != nil || bytes.IndexByte(peek, '\n') < 0 {
				shouldFlush = true
			}
		}
		if shouldFlush {
			if ferr := flushBatch(); ferr != nil {
				outputErr = ferr
				break
			}
		}

		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrClosed) {
				outputErr = fmt.Errorf("read process output: %w", err)
			}
			break
		}
	}

	if outputErr == nil {
		if ferr := flushBatch(); ferr != nil {
			outputErr = ferr
		}
	}
	if outputErr != nil {
		_, drainErr := io.Copy(io.Discard, br)
		if errors.Is(drainErr, os.ErrClosed) {
			drainErr = nil
		}
		return errors.Join(outputErr, drainErr)
	}
	return nil
}

func (p *Proc) signaler() Signaler {
	if p.Signal != nil {
		return p.Signal
	}
	return DirectSignal
}

func (p *Proc) Stop(grace time.Duration) {
	p.mu.Lock()
	p.gen++
	if p.stopCh != nil {
		close(p.stopCh)
		p.stopCh = nil
	}
	if p.cancelLaunch != nil {
		p.cancelLaunch()
		p.cancelLaunch = nil
	}
	pgid, exited, loopDone, launchDone, spec := p.pgid, p.exited, p.loopDone, p.launchDone, p.spec
	p.cmd, p.pgid, p.running, p.loopDone = nil, 0, false, nil
	hook := p.stopHook
	p.stopHook = nil
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	exitedCleanly := true
	if pgid > 0 {
		if err := p.signaler()(pgid, syscall.SIGTERM, spec.UID, spec.GID); err != nil && !errors.Is(err, syscall.ESRCH) {
			p.asyncLog(func() {
				p.logger.Warn("send SIGTERM", "process", p.name, "error", err)
			})
		}
		select {
		case <-exited:
		case <-time.After(grace):
			if err := p.signaler()(pgid, syscall.SIGKILL, spec.UID, spec.GID); err != nil && !errors.Is(err, syscall.ESRCH) {
				p.asyncLog(func() {
					p.logger.Warn("send SIGKILL", "process", p.name, "error", err)
				})
			}
			select {
			case <-exited:
			case <-time.After(5 * time.Second):
				exitedCleanly = false
				p.asyncLog(func() {
					p.logger.Error("process did not exit after SIGKILL", "process", p.name)
				})
			}
		}
	}
	if loopDone != nil && launchDone == nil {
		if exitedCleanly {
			<-loopDone
		} else {
			select {
			case <-loopDone:
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
}

var errDrainProcessOutputTimedOut = errors.New("drain process output timed out")

type procAbortWriter struct {
	proc   *Proc
	abort  <-chan struct{}
	reqCh  chan []byte
	errCh  chan error
	buf    []byte
	active bool
}

func (w *procAbortWriter) ensureWorker() error {
	if w.active {
		return nil
	}
	for {
		w.proc.outMu.Lock()
		busy := w.proc.outBusy
		if busy == nil {
			busy = make(chan struct{})
			w.proc.outBusy = busy
			w.proc.outMu.Unlock()

			reqCh := make(chan []byte)
			errCh := make(chan error, 1)
			w.reqCh = reqCh
			w.errCh = errCh
			w.active = true
			out := w.proc.out
			go func() {
				defer func() {
					w.proc.outMu.Lock()
					if w.proc.outBusy == busy {
						w.proc.outBusy = nil
					}
					close(busy)
					w.proc.outMu.Unlock()
				}()
				for data := range reqCh {
					_, err := out.Write(data)
					errCh <- err
					if err != nil {
						return
					}
				}
			}()
			return nil
		}
		w.proc.outMu.Unlock()

		select {
		case <-busy:
		case <-w.abort:
			return errDrainProcessOutputTimedOut
		}
	}
}

func (w *procAbortWriter) Write(b []byte) (int, error) {
	if w.proc.out == nil {
		return len(b), nil
	}
	select {
	case <-w.abort:
		return 0, errDrainProcessOutputTimedOut
	default:
	}
	if err := w.ensureWorker(); err != nil {
		return 0, err
	}
	w.buf = append(w.buf[:0], b...)
	select {
	case w.reqCh <- w.buf:
	case <-w.abort:
		return 0, errDrainProcessOutputTimedOut
	}
	select {
	case err := <-w.errCh:
		if err != nil {
			_ = w.Close()
			return 0, err
		}
		return len(b), nil
	case <-w.abort:
		w.buf = nil
		return 0, errDrainProcessOutputTimedOut
	}
}

func (w *procAbortWriter) Close() error {
	if w.active {
		w.active = false
		close(w.reqCh)
	}
	return nil
}

const maxBufferedProcLogs = 64

func (p *Proc) asyncLog(fn func()) {
	if p.logger == nil {
		return
	}
	p.logMu.Lock()
	if len(p.logQueue) >= maxBufferedProcLogs {
		p.logQueue = p.logQueue[1:]
	}
	p.logQueue = append(p.logQueue, fn)
	if p.logRunning {
		p.logMu.Unlock()
		return
	}
	p.logRunning = true
	p.logMu.Unlock()
	go func() {
		for {
			p.logMu.Lock()
			if len(p.logQueue) == 0 {
				p.logRunning = false
				p.logMu.Unlock()
				return
			}
			next := p.logQueue[0]
			p.logQueue = p.logQueue[1:]
			p.logMu.Unlock()
			next()
		}
	}()
}

func (p *Proc) State() (bool, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.running, p.restarts
}

func (p *Proc) RunState() (running bool, restarts int, runRestarts int, lastExitCode *int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var code *int
	if p.lastExitCode != nil {
		v := *p.lastExitCode
		code = &v
	}
	return p.running, p.restarts, p.runRestarts, code
}

func (p *Proc) CurrentBootID() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.currentBootID
}

func (p *Proc) QuiescentStoppedBootID() (int64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.running || p.loopActive || p.stopCh != nil || p.cmd != nil {
		return 0, false
	}
	return p.currentBootID, true
}

func (p *Proc) AcquireQuiescentColdStart(idleTimeout time.Duration) (string, bool) {
	if idleTimeout <= 0 {
		idleTimeout = DefaultColdStartReservationTimeout
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.running || p.loopActive || p.stopCh != nil || p.res != nil || p.unreservedWriters != 0 {
		return "", false
	}
	id := newPrefixedULID("csr")
	canceled := make(chan struct{})
	var cancelOnce sync.Once
	res := &coldStartReservation{
		id:       id,
		canceled: canceled,
		cancelFn: func() { cancelOnce.Do(func() { close(canceled) }) },
	}
	res.idleTimer = time.AfterFunc(idleTimeout, func() {
		p.ReleaseColdStart(id)
	})
	p.res = res
	return id, true
}

func (p *Proc) BeginUnreservedMutation() (func(), error) {
	p.mu.Lock()
	if p.res != nil {
		p.mu.Unlock()
		return nil, errColdStartReservationActive
	}
	p.unreservedWriters++
	p.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			if p.unreservedWriters > 0 {
				p.unreservedWriters--
			}
			p.mu.Unlock()
		})
	}, nil
}

func (p *Proc) EnterColdStartReservation(parentCtx context.Context, id string, idleTimeout time.Duration) (context.Context, func(), error) {
	if id == "" {
		return nil, nil, errors.New("cold-start reservation id is required")
	}
	if idleTimeout <= 0 {
		idleTimeout = DefaultColdStartReservationTimeout
	}
	p.mu.Lock()
	if p.res == nil || p.res.id != id || p.res.expired {
		p.mu.Unlock()
		return nil, nil, errors.New("invalid or expired cold-start reservation")
	}
	p.res.inFlight++
	canceled := p.res.canceled
	p.mu.Unlock()

	opCtx, opCancel := context.WithCancel(parentCtx)
	done := make(chan struct{})
	go func() {
		select {
		case <-canceled:
			opCancel()
		case <-done:
		}
	}()

	var once sync.Once
	exit := func() {
		once.Do(func() {
			close(done)
			opCancel()
			p.mu.Lock()
			if p.res != nil && p.res.id == id {
				if p.res.inFlight > 0 {
					p.res.inFlight--
				}
				if p.res.expired && p.res.inFlight == 0 {
					if p.res.idleTimer != nil {
						p.res.idleTimer.Stop()
					}
					p.res = nil
				} else if !p.res.expired && p.res.inFlight == 0 && p.res.idleTimer != nil {
					p.res.idleTimer.Reset(idleTimeout)
				}
			}
			p.mu.Unlock()
		})
	}
	return opCtx, exit, nil
}

func (p *Proc) ReleaseColdStart(id string) bool {
	var cancelFn func()
	p.mu.Lock()
	if p.res == nil || (id != "" && p.res.id != id) {
		p.mu.Unlock()
		return false
	}
	if p.res.idleTimer != nil {
		p.res.idleTimer.Stop()
	}
	p.res.expired = true
	cancelFn = p.res.cancelFn
	if p.res.inFlight == 0 {
		p.res = nil
	}
	p.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
	return true
}

func (p *Proc) StartFromQuiescentReservation(id string, spec ProcSpec) error {
	if id == "" {
		return errors.New("cold-start reservation id is required")
	}
	p.mu.Lock()
	if p.res == nil || p.res.id != id || p.res.expired || p.res.inFlight != 1 ||
		p.running || p.loopActive || p.stopCh != nil || p.unreservedWriters != 0 {
		p.mu.Unlock()
		return errors.New("cold-start reservation is invalid or runtime is not quiescent")
	}
	if p.res.idleTimer != nil {
		p.res.idleTimer.Stop()
	}
	p.res.expired = true
	p.res = nil
	p.gen++
	gen := p.gen
	stopCh := make(chan struct{})
	loopDone := make(chan struct{})
	p.stopCh = stopCh
	p.loopDone = loopDone
	p.activeLoops++
	p.loopActive = true
	p.runRestarts = 0
	p.lastExitCode = nil
	p.mu.Unlock()
	go p.loop(gen, stopCh, loopDone, spec)
	return nil
}

var Stdout io.Writer = os.Stdout
