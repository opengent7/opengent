// Package nodeagent 是 Node Agent（Docker 模式）的节点侧逻辑（需求文档 §8.4、§8.7；M1a 任务 B3）：
// 把隧道下发的控制消息映射为 Provider 操作并回报结果，连上隧道后上报全量对账，按心跳上报用量与运行实例数。
package nodeagent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// Provider 是 Node Agent 需要的实例操作（*docker.Provider 满足该接口）。
type Provider interface {
	Ensure(ctx context.Context, spec docker.Spec) error
	Stop(ctx context.Context, instanceID string, grace time.Duration) error
	Delete(ctx context.Context, instanceID string, keepVolume bool) error
	Status(ctx context.Context, instanceID string) (docker.Status, error)
	List(ctx context.Context) ([]docker.Status, error)
	Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error)
	Info(ctx context.Context) (docker.Capacity, error)
	RunningUsage(ctx context.Context) (cpuMillis, memoryBytes int64, running int, err error)
}

// Sender 经隧道发送消息（*tunnel.Agent 满足该接口）。
type Sender interface {
	Send(ctx context.Context, msg *tunnelv1.AgentMessage) error
}

// operationTimeout 是单个实例操作的上限（含拉取镜像）。
const operationTimeout = 15 * time.Minute

// Agent 处理控制消息。同一实例的操作串行执行，不同实例并行。
type Agent struct {
	prov    Provider
	version string
	logger  *slog.Logger

	mu     sync.Mutex
	sender Sender
	locks  map[string]*sync.Mutex
	wg     sync.WaitGroup

	// egress 为空时不写出站策略（开放模式）。egressPolicy 是最近收到的策略，实例创建后据此重新生成文件。
	egress       *EgressWriter
	egressMu     sync.Mutex
	egressPolicy *tunnelv1.EgressPolicy
}

// SetEgress 启用出站策略文件的写入（出站代理模式）。
func (a *Agent) SetEgress(w *EgressWriter) { a.egress = w }

// applyEgress 用最近收到的出站策略重新生成策略文件。
func (a *Agent) applyEgress(ctx context.Context, p *tunnelv1.EgressPolicy) {
	if a.egress == nil {
		return
	}
	a.egressMu.Lock()
	defer a.egressMu.Unlock()
	if p != nil {
		a.egressPolicy = p
	}
	if a.egressPolicy == nil {
		return
	}
	n, err := a.egress.Render(ctx, a.egressPolicy)
	if err != nil {
		a.logger.Warn("write egress policy", "version", a.egressPolicy.GetVersion(), "error", err)
		return
	}
	a.logger.Debug("egress policy written", "version", a.egressPolicy.GetVersion(), "instances", n)
}

// New 创建 Agent。
func New(prov Provider, version string, logger *slog.Logger) *Agent {
	return &Agent{prov: prov, version: version, logger: logger, locks: map[string]*sync.Mutex{}}
}

// SetSender 设置回报结果用的发送方（隧道 Agent 创建后注入）。
func (a *Agent) SetSender(s Sender) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sender = s
}

// Wait 等待进行中的操作结束（退出前调用）。
func (a *Agent) Wait() { a.wg.Wait() }

func (a *Agent) lock(instanceID string) *sync.Mutex {
	a.mu.Lock()
	defer a.mu.Unlock()
	l, ok := a.locks[instanceID]
	if !ok {
		l = &sync.Mutex{}
		a.locks[instanceID] = l
	}
	return l
}

// HandleControl 实现 tunnel.ControlHandler：操作异步执行，完成后回报结果与实例状态。
// 操作脱离隧道会话的取消信号（context.WithoutCancel）：连接中断不应打断正在进行的创建或删除，
// 结果在重连后的对账中体现。
func (a *Agent) HandleControl(sessionCtx context.Context, msg *tunnelv1.ControlMessage) {
	var (
		opID, instanceID string
		run              func(ctx context.Context) error
	)
	switch m := msg.GetPayload().(type) {
	case *tunnelv1.ControlMessage_Ensure:
		e := m.Ensure
		opID, instanceID = e.GetOperationId(), e.GetInstanceId()
		spec := docker.Spec{
			InstanceID: instanceID, TenantID: e.GetTenantId(), Image: e.GetImage(),
			CPUMillis: e.GetLimits().GetCpuMillis(), MemoryBytes: e.GetLimits().GetMemoryBytes(),
			SandboxRuntime: e.GetSandboxRuntime(), Env: e.GetEnv(),
		}
		run = func(ctx context.Context) error { return a.prov.Ensure(ctx, spec) }
	case *tunnelv1.ControlMessage_Stop:
		opID, instanceID = m.Stop.GetOperationId(), m.Stop.GetInstanceId()
		grace := time.Duration(m.Stop.GetGraceSeconds()) * time.Second
		run = func(ctx context.Context) error { return a.prov.Stop(ctx, instanceID, grace) }
	case *tunnelv1.ControlMessage_Delete:
		opID, instanceID = m.Delete.GetOperationId(), m.Delete.GetInstanceId()
		keep := m.Delete.GetKeepVolume()
		run = func(ctx context.Context) error { return a.prov.Delete(ctx, instanceID, keep) }
	case *tunnelv1.ControlMessage_EgressPolicy:
		ctx, cancel := context.WithTimeout(context.WithoutCancel(sessionCtx), time.Minute)
		defer cancel()
		a.applyEgress(ctx, m.EgressPolicy)
		return
	default:
		a.logger.Warn("ignoring unknown control message", "type", typeName(msg))
		return
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		l := a.lock(instanceID)
		l.Lock()
		defer l.Unlock()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(sessionCtx), operationTimeout)
		defer cancel()
		err := run(ctx)
		if err == nil && msg.GetEnsure() != nil {
			a.applyEgress(ctx, nil) // 容器有了地址，补写它的出站规则
		}
		res := &tunnelv1.OperationResult{OperationId: opID, Ok: err == nil}
		if err != nil {
			res.ErrorCode, res.Message = errorCode(err), err.Error()
			a.logger.Warn("instance operation failed", "operation_id", opID, "instance_id", instanceID, "error", err)
		}
		a.send(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Result{Result: res}})
		if st, err := a.prov.Status(ctx, instanceID); err == nil {
			a.send(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: statusMsg(st)}})
		}
	}()
}

// send 尽力发送；未连接时丢弃，重连后的全量对账会补齐实例状态。
func (a *Agent) send(msg *tunnelv1.AgentMessage) {
	a.mu.Lock()
	s := a.sender
	a.mu.Unlock()
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.Send(ctx, msg); err != nil {
		a.logger.Debug("message not delivered; reconcile will catch up", "error", err)
	}
}

// Reconcile 返回本节点全部实例的实际状态（以容器标签为准，需求文档 §8.4.3）。
func (a *Agent) Reconcile(ctx context.Context) *tunnelv1.ReconcileReport {
	list, err := a.prov.List(ctx)
	if err != nil {
		a.logger.WarnContext(ctx, "reconcile", "error", err)
		return nil
	}
	r := &tunnelv1.ReconcileReport{Instances: make([]*tunnelv1.InstanceStatus, 0, len(list))}
	for _, s := range list {
		r.Instances = append(r.Instances, statusMsg(s))
	}
	return r
}

// Heartbeat 返回心跳内容：运行中实例的已分配资源与数量。
func (a *Agent) Heartbeat() *tunnelv1.Heartbeat {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cpu, mem, running, err := a.prov.RunningUsage(ctx)
	if err != nil {
		a.logger.Warn("collect usage", "error", err)
		return &tunnelv1.Heartbeat{}
	}
	return &tunnelv1.Heartbeat{
		Used: &tunnelv1.Resources{CpuMillis: cpu, MemoryBytes: mem}, RunningInstances: int32(min(running, 1<<30)), //nolint:gosec // 已限制范围
	}
}

// NodeInfo 返回 Hello 中上报的节点信息与能力（需求文档 §8.7）。
func (a *Agent) NodeInfo() *tunnelv1.NodeInfo {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	host, _ := os.Hostname()
	n := &tunnelv1.NodeInfo{
		Hostname: host, AgentVersion: a.version, Os: runtime.GOOS, Arch: runtime.GOARCH,
		FormFactor: DetectFormFactor(), Kvm: kvmAvailable(),
	}
	if c, err := a.prov.Info(ctx); err == nil {
		n.Kernel, n.SandboxRuntimes, n.CgroupVersion = c.Kernel, c.SandboxRuntimes, c.CgroupVersion
		n.Capacity = &tunnelv1.Resources{CpuMillis: c.CPUMillis, MemoryBytes: c.MemoryBytes, DiskBytes: diskBytes(c.DockerRootDir)}
	} else {
		a.logger.Warn("docker info", "error", err)
	}
	return n
}

// Dial 连到实例端口（供隧道 OpenStream 使用）。
func (a *Agent) Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
	return a.prov.Dial(ctx, instanceID, port)
}

// DetectFormFactor 用 systemd-detect-virt 判断部署形态：bare-metal / kvm-vm / container-vps（需求文档 §8.4.1）。
func DetectFormFactor() string {
	out, err := exec.Command("systemd-detect-virt").Output() //nolint:gosec // 固定命令
	v := strings.TrimSpace(string(out))
	switch {
	case v == "none":
		return "bare-metal"
	case v == "openvz" || v == "lxc" || v == "lxc-libvirt" || v == "systemd-nspawn" || v == "docker" || v == "podman":
		return "container-vps"
	case v != "":
		return "kvm-vm"
	case err != nil:
		return "unknown"
	}
	return "unknown"
}

func kvmAvailable() bool {
	_, err := os.Stat("/dev/kvm")
	return err == nil
}

func statusMsg(s docker.Status) *tunnelv1.InstanceStatus {
	return &tunnelv1.InstanceStatus{InstanceId: s.InstanceID, State: s.State, Detail: s.Detail}
}

func errorCode(err error) string {
	switch {
	case errors.Is(err, docker.ErrNotFound):
		return "INSTANCE_NOT_FOUND"
	case errors.Is(err, context.DeadlineExceeded):
		return "TIMEOUT"
	}
	return "PROVIDER_ERROR"
}

func typeName(msg *tunnelv1.ControlMessage) string { return fmt.Sprintf("%T", msg.GetPayload()) }

// diskBytes 返回 path 所在文件系统的总容量（Node Agent 与 Docker 在同一主机上，实例卷位于 Docker 数据目录）。
// 读取失败时返回 0（容量未知），不影响节点接入。
func diskBytes(path string) int64 {
	if path == "" {
		return 0
	}
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0
	}
	return int64(min(uint64(st.Blocks)*uint64(st.Bsize), 1<<62)) //nolint:gosec // 已限制范围
}
