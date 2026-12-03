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

// ProcSpec 描述一个受监管的子进程。
type ProcSpec struct {
	Path string
	Args []string
	Env  []string
	UID  uint32
	GID  uint32
	Dir  string
	// DropLine 返回 true 的输出行不转发到容器日志（例如 T3 启动时打印的配对凭据）。
	DropLine func(line string) bool
	// BeforeStart 在每次启动子进程前执行（含退出后的自动重启）；失败时本次不启动，按退避重试。Stop 会取消 ctx 但不等待它
	// 返回，因此 Stop 之后仍可能完成一次写入：实现必须幂等（环境 ID 文件每次内容相同，迟到的写入对快照无害）。
	BeforeStart func(ctx context.Context) error
}

// Signaler 向以 uid/gid 运行的进程组发送信号。og-init 没有 CAP_KILL，不能直接向其他用户的进程发信号，
// 生产中由 SignalAs 以目标用户身份执行 `og-init signal` 完成；测试中可直接用 syscall.Kill。
type Signaler func(pgid int, sig syscall.Signal, uid, gid uint32) error

// DirectSignal 直接调用 kill(2)（适用于有权限的场景与测试）。
func DirectSignal(pgid int, sig syscall.Signal, _, _ uint32) error { return syscall.Kill(-pgid, sig) }

// SignalExitNoProcess 是 `og-init signal` 发现目标进程组已不存在（ESRCH）时的专用退出码。
const SignalExitNoProcess = 3

// SignalAs 返回一个 Signaler：以目标用户身份执行 `self signal <pgid> <sig>`（同一 uid 之间发信号无需额外能力）。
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

// Proc 以指定身份运行子进程，退出后按退避重启，直到被停止或被新规格替换。
type Proc struct {
	name   string
	out    io.Writer
	logger *slog.Logger
	// Signal 用于停止子进程；默认 DirectSignal。
	Signal Signaler

	// cancelLaunch 取消进行中的 BeforeStart，由 mu 保护。
	cancelLaunch context.CancelFunc
	// stopHook 只供测试：Stop 释放 mu 之后、终止取走的进程之前调用一次，由 mu 保护。
	stopHook func()
	// outputDrainGrace 是直接子进程退出后等待剩余管道输出排空的上限（<=0 默认 200ms）。
	outputDrainGrace time.Duration
	// groupCleanupGrace 是直接子进程退出后清理同进程组残留后代的优雅等待上限（<=0 默认 200ms）。
	groupCleanupGrace time.Duration
	// initialBackoff 是监管循环重启的初始退避（<=0 默认 1s；测试可设短周期）。
	initialBackoff time.Duration
	// skipCredentials 只供非特权环境下的单测跳过 Credential 设置；生产中始终为 false。
	skipCredentials bool

	mu       sync.Mutex
	gen      int
	cmd      *exec.Cmd
	pgid     int
	spec     ProcSpec
	running  bool
	restarts int
	exited   chan struct{}

	outMu   sync.Mutex
	outBusy chan struct{}

	logMu      sync.Mutex
	logQueue   []func()
	logRunning bool
}

// NewProc 创建 Proc；子进程输出转发到 out。
func NewProc(name string, out io.Writer, logger *slog.Logger) *Proc {
	return &Proc{name: name, out: out, logger: logger}
}

// Run 以新规格（重新）启动子进程：先停止当前进程，再启动新的监管循环。
func (p *Proc) Run(spec ProcSpec, grace time.Duration) {
	p.Stop(grace)
	p.mu.Lock()
	p.gen++
	gen := p.gen
	p.mu.Unlock()
	go p.loop(gen, spec)
}

func (p *Proc) loop(gen int, spec ProcSpec) {
	baseBackoff := p.initialBackoff
	if baseBackoff <= 0 {
		baseBackoff = time.Second
	}
	backoff := baseBackoff
	for {
		started := time.Now()
		err := p.runOnce(gen, spec)
		p.mu.Lock()
		current := p.gen == gen
		if current {
			p.running = false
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
		time.Sleep(retryIn)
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
	if spec.BeforeStart != nil {
		p.mu.Lock()
		if p.gen != gen {
			p.mu.Unlock()
			return nil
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
			return fmt.Errorf("prepare %s: %w", p.name, err)
		}
	}
	p.mu.Lock()
	stale := p.gen != gen
	p.mu.Unlock()
	if stale {
		return nil
	}
	cmd := exec.Command(spec.Path, spec.Args...) //nolint:gosec // 规格来自 og-init 内部，不来自外部输入
	cmd.Env = spec.Env
	cmd.Dir = spec.Dir
	sysAttr := &syscall.SysProcAttr{
		Setpgid: true, // 独立进程组，停止时向整个组发信号
	}
	if !p.skipCredentials {
		sysAttr.Credential = &syscall.Credential{Uid: spec.UID, Gid: spec.GID, Groups: []uint32{}}
	}
	cmd.SysProcAttr = sysAttr
	exited := make(chan struct{})
	// 代检查、创建管道、启动与登记在 mu 内完成：代数已过期时完全不分配管道；启动后立即在父进程关闭管道写端。
	p.mu.Lock()
	if p.gen != gen {
		p.mu.Unlock()
		return nil
	}
	stdout, stdoutW, err := os.Pipe()
	if err != nil {
		p.mu.Unlock()
		return err
	}
	cmd.Stdout = stdoutW
	cmd.Stderr = stdoutW
	if err := cmd.Start(); err != nil {
		p.mu.Unlock()
		_ = stdoutW.Close()
		_ = stdout.Close()
		return err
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
		// 直接子进程已退出但管道读端或日志写入端仍阻塞：关闭 abortOutput 与管道读端，使当前代的管道读取协程立即排空并退出；
		// 可能阻塞的外部 out.Write 被限制为每个 Proc 最多 1 个协程，连续重启绝不累积阻塞协程。
		close(abortOutput)
		_ = stdout.Close()
		outputErr = <-outputDone
	}

	// 直接子进程退出后有界清理同一进程组中的残留后代，确保 Stop 返回前与下一代启动前上一代进程组已彻底终止。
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
	return errors.Join(outputErr, waitErr)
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
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if errors.Is(sig(pgid, 0, spec.UID, spec.GID), syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = sig(pgid, syscall.SIGKILL, spec.UID, spec.GID)
	killWait := min(max(grace, 50*time.Millisecond), 500*time.Millisecond)
	killDeadline := time.Now().Add(killWait)
	for time.Now().Before(killDeadline) {
		if errors.Is(sig(pgid, 0, spec.UID, spec.GID), syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// copyProcessOutput 在转发失败后继续排空管道，避免子进程因输出缓冲写满而无法退出。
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

// Stop 停止子进程：先发 SIGTERM，grace 后仍未退出则 SIGKILL。停止后不再重启。
func (p *Proc) Stop(grace time.Duration) {
	// 递增代数与取走当前进程句柄在同一次持锁内完成：之后登记的只能是新一代的进程，不会被这次 Stop 终止。
	// 进行中的 BeforeStart 只取消、不等待（它以 agent 身份运行，og-init 可能无权终止它）；它返回后看到代数已过期，不会启动进程。
	p.mu.Lock()
	p.gen++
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

// writeOutput 将每个 Proc 的外部输出写入串行限制在最多 1 个协程：
// 正常未阻塞时等待本次写入完成后同步返回；当外部 writer 卡死且当前代排空宽限到期（abort 关闭）时，
// 当前代管道读取协程立即解除等待并退出，后续重启不会再启动第 2 个阻塞写入协程。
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

// asyncLog 异步写入监管器自身的日志，防止与子进程输出共用的容器日志端（Tee writer）阻塞时卡住 cmd.Wait、进程组清理或 Stop。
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

// State 返回是否在运行与重启次数。
func (p *Proc) State() (bool, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.running, p.restarts
}

// Stdout 是转发子进程输出的默认目标。
var Stdout io.Writer = os.Stdout
