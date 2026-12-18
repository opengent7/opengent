package oginit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"
)

type ProcSpec struct {
	Path     string
	Args     []string
	Env      []string
	UID      uint32
	GID      uint32
	Dir      string
	DropLine func(line string) bool
	// Stop 取消 ctx 但不等待返回，回调可能滞后完成写入，实现必须幂等且对快照无害。
	BeforeStart func(ctx context.Context) error
}

// og-init 无 CAP_KILL 不能跨 uid 发信号，生产经 SignalAs 以目标用户执行 og-init signal。
type Signaler func(pgid int, sig syscall.Signal, uid, gid uint32) error

func DirectSignal(pgid int, sig syscall.Signal, _, _ uint32) error { return syscall.Kill(-pgid, sig) }

// og-init signal 遇到 ESRCH（进程组已退出）时的约定退出码。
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

type Proc struct {
	name   string
	out    io.Writer
	logger *slog.Logger
	Signal Signaler

	cancelLaunch      context.CancelFunc
	stopHook          func()
	outputDrainGrace  time.Duration
	groupCleanupGrace time.Duration
	initialBackoff    time.Duration
	skipCredentials   bool

	mu           sync.Mutex
	gen          int
	stopCh       chan struct{}
	cmd          *exec.Cmd
	pgid         int
	spec         ProcSpec
	running      bool
	restarts     int
	runRestarts  int
	lastExitCode *int
	exited       chan struct{}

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
	p.stopCh = stopCh
	p.runRestarts = 0
	p.lastExitCode = nil
	p.mu.Unlock()
	go p.loop(gen, stopCh, spec)
}

func (p *Proc) loop(gen int, stopCh <-chan struct{}, spec ProcSpec) {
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

func (p *Proc) runOnce(gen int, spec ProcSpec) error {
	_, err := p.runOnceExit(gen, spec)
	return err
}

func (p *Proc) runOnceExit(gen int, spec ProcSpec) (*int, error) {
	if spec.BeforeStart != nil {
		p.mu.Lock()
		if p.gen != gen {
			p.mu.Unlock()
			return nil, nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		p.cancelLaunch = cancel
		p.mu.Unlock()
		err := spec.BeforeStart(ctx)
		p.mu.Lock()
		if p.gen == gen {
			p.cancelLaunch = nil
		}
		p.mu.Unlock()
		cancel()
		if err != nil {
			return nil, fmt.Errorf("prepare %s: %w", p.name, err)
		}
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
	sysAttr := &syscall.SysProcAttr{
		Setpgid: true,
	}
	if !p.skipCredentials {
		sysAttr.Credential = &syscall.Credential{Uid: spec.UID, Gid: spec.GID, Groups: []uint32{}}
	}
	cmd.SysProcAttr = sysAttr
	exited := make(chan struct{})
	// 代检查、建管道与启动在 mu 内完成（防过期分配管道），启动后立即关闭父进程写端。
	p.mu.Lock()
	if p.gen != gen {
		p.mu.Unlock()
		return nil, nil
	}
	stdout, stdoutW, err := os.Pipe()
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}
	cmd.Stdout = stdoutW
	cmd.Stderr = stdoutW
	if err := cmd.Start(); err != nil {
		p.mu.Unlock()
		_ = stdoutW.Close()
		_ = stdout.Close()
		return nil, err
	}
	_ = stdoutW.Close()
	pgid := cmd.Process.Pid
	p.cmd, p.pgid, p.spec, p.running, p.exited = cmd, pgid, spec, true, exited
	p.mu.Unlock()
	uid := spec.UID
	p.asyncLog(func() {
		p.logger.Info("process started", "process", p.name, "pid", pgid, "uid", uid)
	})

	abortOutput := make(chan struct{})
	outputDone := make(chan error, 1)
	go func() {
		outputDone <- copyProcessOutput(stdout, procAbortWriter{proc: p, abort: abortOutput}, spec.DropLine)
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
		// 关闭 abortOutput 与管道读端解除当前代读协程阻塞；外部 out.Write 限最多 1 协程，重启不累积泄漏。
		close(abortOutput)
		_ = stdout.Close()
		outputErr = <-outputDone
	}

	// 清理同进程组残留后代，确保 Stop 返回或下一代启动前上一代已彻底终止。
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

// 转发失败后继续排空管道，防子进程写满缓冲区卡死无法退出。
func copyProcessOutput(stdout io.Reader, out io.Writer, dropLine func(string) bool) error {
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	var outputErr error
	for sc.Scan() {
		line := sc.Text()
		if dropLine != nil && dropLine(line) {
			continue
		}
		if _, err := io.WriteString(out, line+"\n"); err != nil {
			outputErr = fmt.Errorf("write process output: %w", err)
			break
		}
	}
	if err := sc.Err(); err != nil && !errors.Is(err, os.ErrClosed) {
		outputErr = fmt.Errorf("read process output: %w", err)
	}
	if outputErr != nil {
		_, drainErr := io.Copy(io.Discard, stdout)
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
	// 递增代数与取走句柄在同锁内完成，确保本次 Stop 不会误杀后续新一代进程。
	// BeforeStart 只取消不等待（无权强杀 agent 子进程），其返回后因代数过期不会启动。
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
	pgid, exited, spec := p.pgid, p.exited, p.spec
	p.cmd, p.pgid, p.running = nil, 0, false
	hook := p.stopHook
	p.stopHook = nil
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	if pgid <= 0 {
		return
	}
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
			p.asyncLog(func() {
				p.logger.Error("process did not exit after SIGKILL", "process", p.name)
			})
		}
	}
}

var errDrainProcessOutputTimedOut = errors.New("drain process output timed out")

type procAbortWriter struct {
	proc  *Proc
	abort <-chan struct{}
}

func (w procAbortWriter) Write(b []byte) (int, error) {
	return w.proc.writeOutput(w.abort, b)
}

// 外部输出写入限每 Proc 最多 1 协程；writer 卡死且 abort 关闭时当前代立即脱身，重启不再起第 2 个阻塞协程。
func (p *Proc) writeOutput(abort <-chan struct{}, b []byte) (int, error) {
	if p.out == nil {
		return len(b), nil
	}
	for {
		p.outMu.Lock()
		busy := p.outBusy
		if busy == nil {
			busy = make(chan struct{})
			p.outBusy = busy
			p.outMu.Unlock()

			data := bytes.Clone(b)
			done := make(chan error, 1)
			go func() {
				_, err := p.out.Write(data)
				p.outMu.Lock()
				p.outBusy = nil
				close(busy)
				p.outMu.Unlock()
				done <- err
			}()

			select {
			case err := <-done:
				if err != nil {
					return 0, err
				}
				return len(b), nil
			case <-abort:
				return 0, errDrainProcessOutputTimedOut
			}
		}
		p.outMu.Unlock()

		select {
		case <-busy:
		case <-abort:
			return 0, errDrainProcessOutputTimedOut
		}
	}
}

const maxBufferedProcLogs = 64

// 异步记监管日志，防共用容器日志端阻塞时卡死 Wait、进程组清理或 Stop。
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

var Stdout io.Writer = os.Stdout
