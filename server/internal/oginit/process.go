package oginit

import (
	"bufio"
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
}

// Signaler 向以 uid/gid 运行的进程组发送信号。og-init 没有 CAP_KILL，不能直接向其他用户的进程发信号，
// 生产中由 SignalAs 以目标用户身份执行 `og-init signal` 完成；测试中可直接用 syscall.Kill。
type Signaler func(pgid int, sig syscall.Signal, uid, gid uint32) error

// DirectSignal 直接调用 kill(2)（适用于有权限的场景与测试）。
func DirectSignal(pgid int, sig syscall.Signal, _, _ uint32) error { return syscall.Kill(-pgid, sig) }

// SignalAs 返回一个 Signaler：以目标用户身份执行 `self signal <pgid> <sig>`（同一 uid 之间发信号无需额外能力）。
func SignalAs(self string) Signaler {
	return func(pgid int, sig syscall.Signal, uid, gid uint32) error {
		cmd := exec.Command(self, "signal", strconv.Itoa(pgid), strconv.Itoa(int(sig))) //nolint:gosec // 固定命令
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}}}
		return cmd.Run()
	}
}

// Proc 以指定身份运行子进程，退出后按退避重启，直到被停止或被新规格替换。
type Proc struct {
	name   string
	out    io.Writer
	logger *slog.Logger
	// Signal 用于停止子进程；默认 DirectSignal。
	Signal Signaler

	mu       sync.Mutex
	gen      int
	cmd      *exec.Cmd
	spec     ProcSpec
	running  bool
	restarts int
	exited   chan struct{}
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
	backoff := time.Second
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
			backoff = time.Second
		}
		p.logger.Warn("process exited, restarting", "process", p.name, "error", err, "retry_in", backoff)
		time.Sleep(backoff)
		backoff = min(backoff*2, 30*time.Second)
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
	cmd := exec.Command(spec.Path, spec.Args...) //nolint:gosec // 规格来自 og-init 内部，不来自外部输入
	cmd.Env = spec.Env
	cmd.Dir = spec.Dir
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:    true, // 独立进程组，停止时向整个组发信号
		Credential: &syscall.Credential{Uid: spec.UID, Gid: spec.GID, Groups: []uint32{}},
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	p.mu.Lock()
	if p.gen != gen {
		p.mu.Unlock()
		_ = p.signaler()(cmd.Process.Pid, syscall.SIGKILL, spec.UID, spec.GID)
		_ = cmd.Wait()
		return nil
	}
	p.cmd, p.spec, p.running, p.exited = cmd, spec, true, exited
	p.mu.Unlock()
	p.logger.Info("process started", "process", p.name, "pid", cmd.Process.Pid, "uid", spec.UID)

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if spec.DropLine != nil && spec.DropLine(line) {
			continue
		}
		_, _ = io.WriteString(p.out, line+"\n")
	}
	err = cmd.Wait()
	close(exited)
	return err
}

func (p *Proc) signaler() Signaler {
	if p.Signal != nil {
		return p.Signal
	}
	return DirectSignal
}

// Stop 停止子进程：先发 SIGTERM，grace 后仍未退出则 SIGKILL。停止后不再重启。
func (p *Proc) Stop(grace time.Duration) {
	p.mu.Lock()
	p.gen++
	cmd, exited, spec := p.cmd, p.exited, p.spec
	p.cmd, p.running = nil, false
	p.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	pgid := cmd.Process.Pid
	if err := p.signaler()(pgid, syscall.SIGTERM, spec.UID, spec.GID); err != nil {
		p.logger.Warn("send SIGTERM", "process", p.name, "error", err)
	}
	select {
	case <-exited:
	case <-time.After(grace):
		if err := p.signaler()(pgid, syscall.SIGKILL, spec.UID, spec.GID); err != nil {
			p.logger.Warn("send SIGKILL", "process", p.name, "error", err)
		}
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			p.logger.Error("process did not exit after SIGKILL", "process", p.name)
		}
	}
}

// State 返回是否在运行与重启次数。
func (p *Proc) State() (bool, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.running, p.restarts
}

// Stdout 是转发子进程输出的默认目标。
var Stdout io.Writer = os.Stdout
