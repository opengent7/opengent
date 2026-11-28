// Package operator 是 K8s / K3s Operator（模式 A，需求文档 §8.3；M2 K2）的隧道侧逻辑：以整个集群为一个节点接入 Tunnel
// Hub，复用 Node Agent 的控制消息（Ensure / Stop / Delete / 对账 / 心跳），把指令写成 AgentInstance 的期望状态，由
// provider/k8s 的 Reconciler 调和为集群资源，再按尝试编号回报结果。
package operator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// Instances 是 Operator 需要的实例操作（*k8s.Cluster 满足该接口）。
type Instances interface {
	Ensure(ctx context.Context, s k8s.EnsureSpec) (*v1alpha1.AgentInstance, error)
	Stop(ctx context.Context, instanceID, attemptID string, grace time.Duration) (*v1alpha1.AgentInstance, error)
	Delete(ctx context.Context, instanceID string) error
	WaitResult(ctx context.Context, instanceID, attemptID string, progress func(*v1alpha1.AgentInstance)) (k8s.Result, error)
	WaitGone(ctx context.Context, instanceID string) error
	Find(ctx context.Context, instanceID string) (*v1alpha1.AgentInstance, error)
	List(ctx context.Context) ([]v1alpha1.AgentInstance, error)
	Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error)
}

// Sender 经隧道发送消息（*tunnel.Agent 满足该接口）。
type Sender interface {
	Send(ctx context.Context, msg *tunnelv1.AgentMessage) error
}

// 实例在隧道协议中的状态（与 Node Agent 一致）。
const (
	// StateRunning 表示实例已达到运行期望状态。
	StateRunning = "running"
	// StateStopped 表示实例未处于运行状态。
	StateStopped = "stopped"
	// StateMissing 表示集群中已找不到实例资源。
	StateMissing = "missing"
)

// operationTimeout 是单个实例操作的上限（含拉取镜像），与 Node Agent 一致。
const operationTimeout = 15 * time.Minute

// Agent 处理控制消息。同一实例的操作串行执行，不同实例并行。
type Agent struct {
	inst   Instances
	info   func(ctx context.Context) *tunnelv1.NodeInfo
	logger *slog.Logger

	mu     sync.Mutex
	sender Sender
	locks  map[string]*sync.Mutex
	// ensuring 是各实例进行中的启动的取消函数：停止或删除同一实例时先结束它的等待（例如 Pod 正在等待调度时取消启动，D-115），
	// 而不是排在它后面等到超时。
	ensuring map[string]*context.CancelFunc
	wg       sync.WaitGroup
	// reconcileMu 与 Node Agent 相同：保证全量对账快照不会排在更新的操作结果之后（见 nodeagent.Agent）。
	reconcileMu sync.RWMutex

	// egressPolicy 接收控制面下发的出站策略，egressProxy 返回实例 DNS 指向的出站代理地址（M2 N1）；为空时不启用出站。
	egressPolicy func(*tunnelv1.EgressPolicy)
	egressProxy  func(context.Context) string

	// builds 执行自定义镜像构建（CI7a，见 build.go）；为空时集群不是构建机。
	builds *buildRunner
	// buildRetryDelay 是构建消息重发的间隔（测试缩短），默认 3 秒。
	buildRetryDelay time.Duration
}

// SetEgress 启用出站代理：策略交给 setPolicy（写入代理读取的 ConfigMap），新实例的 DNS 指向 proxy 返回的地址。
func (a *Agent) SetEgress(setPolicy func(*tunnelv1.EgressPolicy), proxy func(context.Context) string) {
	a.egressPolicy, a.egressProxy = setPolicy, proxy
}

// New 创建 Agent。info 返回 Hello 中上报的集群信息。
func New(inst Instances, info func(ctx context.Context) *tunnelv1.NodeInfo, logger *slog.Logger) *Agent {
	return &Agent{inst: inst, info: info, logger: logger, locks: map[string]*sync.Mutex{}, ensuring: map[string]*context.CancelFunc{}}
}

// SetSender 设置回报结果用的发送方。
func (a *Agent) SetSender(s Sender) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sender = s
}

// Wait 等待进行中的操作结束。
func (a *Agent) Wait() { a.wg.Wait() }

// ReconcileGuard 返回全量对账发送与实例操作共用的顺序锁。
func (a *Agent) ReconcileGuard() sync.Locker { return &a.reconcileMu }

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

// HandleControl 实现 tunnel.ControlHandler：操作异步执行，完成后回报结果与实例状态。操作脱离隧道会话的取消信号，
// 连接中断不打断进行中的操作；期望状态写在 AgentInstance 中，重复下发同一尝试只会得到同一组资源。
func (a *Agent) HandleControl(sessionCtx context.Context, msg *tunnelv1.ControlMessage) {
	var (
		opID, instanceID string
		run              func(ctx context.Context) error
		ensure, preempt  bool
	)
	switch m := msg.GetPayload().(type) {
	case *tunnelv1.ControlMessage_Ensure:
		e := m.Ensure
		opID, instanceID = e.GetOperationId(), e.GetInstanceId()
		spec := k8s.EnsureSpec{
			AttemptID: opID, InstanceID: instanceID, TenantID: e.GetTenantId(), ProjectID: e.GetProjectId(), Image: e.GetImage(),
			Resources: v1alpha1.InstanceResources{
				CPUMillis: e.GetLimits().GetCpuMillis(), MemoryBytes: e.GetLimits().GetMemoryBytes(), DiskBytes: e.GetLimits().GetDiskBytes(),
			},
			SandboxRuntime: e.GetSandboxRuntime(), Env: e.GetEnv(), Arch: e.GetArch(),
		}
		if ra := e.GetRegistryAuth(); ra.GetUsername() != "" {
			spec.Registry = &k8s.RegistryCredential{Server: ra.GetServer(), Username: ra.GetUsername(), Password: ra.GetPassword()}
		}
		ensure = true
		run = func(ctx context.Context) error {
			if a.egressProxy != nil {
				spec.EgressProxy = a.egressProxy(ctx)
			}
			if _, err := a.inst.Ensure(ctx, spec); err != nil {
				return err
			}
			return a.waitStarted(ctx, instanceID, opID)
		}
	case *tunnelv1.ControlMessage_Stop:
		opID, instanceID = m.Stop.GetOperationId(), m.Stop.GetInstanceId()
		grace := time.Duration(m.Stop.GetGraceSeconds()) * time.Second
		preempt = true
		run = func(ctx context.Context) error {
			if _, err := a.inst.Stop(ctx, instanceID, opID, grace); err != nil {
				if errors.Is(err, k8s.ErrNotFound) {
					return nil // 实例不存在视为已停止（与 Docker 目标一致）
				}
				return err
			}
			return a.wait(ctx, instanceID, opID, nil)
		}
	case *tunnelv1.ControlMessage_Delete:
		opID, instanceID = m.Delete.GetOperationId(), m.Delete.GetInstanceId()
		preempt = true
		run = func(ctx context.Context) error {
			if err := a.inst.Delete(ctx, instanceID); err != nil {
				return err
			}
			return a.inst.WaitGone(ctx, instanceID)
		}
	case *tunnelv1.ControlMessage_RunImageBuild:
		a.startBuild(sessionCtx, m.RunImageBuild)
		return
	case *tunnelv1.ControlMessage_CancelImageBuild:
		a.cancelBuild(m.CancelImageBuild.GetBuildId(), m.CancelImageBuild.GetReason())
		return
	case *tunnelv1.ControlMessage_NodeSettings:
		// 节点设置（镜像回收阈值）只用于 Docker / SSH 节点：K8s 节点的镜像由 kubelet 回收。
		a.logger.Debug("node settings ignored on kubernetes", "version", m.NodeSettings.GetVersion())
		return
	case *tunnelv1.ControlMessage_EgressPolicy:
		if a.egressPolicy == nil {
			a.logger.Debug("egress policy ignored: the egress proxy is not enabled", "version", m.EgressPolicy.GetVersion())
			return
		}
		a.egressPolicy(m.EgressPolicy)
		return
	default:
		a.logger.Warn("ignoring unknown control message", "type", fmt.Sprintf("%T", msg.GetPayload()))
		return
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		if preempt {
			a.cancelEnsure(instanceID)
		}
		l := a.lock(instanceID)
		l.Lock()
		defer l.Unlock()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(sessionCtx), operationTimeout)
		defer cancel()
		if ensure {
			defer a.trackEnsure(instanceID, &cancel)()
		}
		err := run(ctx)
		res := &tunnelv1.OperationResult{OperationId: opID, Ok: err == nil}
		if err != nil {
			res.ErrorCode, res.Message = errorCode(err), err.Error()
			a.logger.Warn("instance operation failed", "operation_id", opID, "instance_id", instanceID, "error", err)
		}
		a.reportOperation(ctx, instanceID, res)
	}()
}

// trackEnsure 登记实例进行中的启动，返回的函数注销它。
func (a *Agent) trackEnsure(instanceID string, cancel *context.CancelFunc) func() {
	a.mu.Lock()
	a.ensuring[instanceID] = cancel
	a.mu.Unlock()
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.ensuring[instanceID] == cancel {
			delete(a.ensuring, instanceID)
		}
	}
}

// cancelEnsure 结束实例进行中的启动。被结束的启动以失败回报，控制面已在等待更新的尝试，不会采用这个结果。
func (a *Agent) cancelEnsure(instanceID string) {
	a.mu.Lock()
	cancel := a.ensuring[instanceID]
	a.mu.Unlock()
	if cancel != nil {
		(*cancel)()
	}
}

// errFailed 包装 AgentInstance 回报的失败阶段。
var errFailed = errors.New("instance failed")

// errUnschedulable 表示实例 Pod 在等待时间内没有被调度。
var errUnschedulable = errors.New("instance pod was not scheduled in time")

func (a *Agent) wait(ctx context.Context, instanceID, attemptID string, progress func(*v1alpha1.AgentInstance)) error {
	r, err := a.inst.WaitResult(ctx, instanceID, attemptID, progress)
	if err != nil {
		return err
	}
	if r.Unschedulable() {
		return fmt.Errorf("%w: %s", errUnschedulable, r.Message)
	}
	if !r.OK() {
		return fmt.Errorf("%w: %s", errFailed, r.Message)
	}
	return nil
}

// waitStarted 等待启动结果。Pod 开始等待调度时立即回报一次实例状态，控制面据此显示正在等待集群容量，而不必等下一次对账。
// 等待超时后撤回这次启动（StatefulSet 缩到 0，卷保留）：控制面以容量不足结束操作，之后集群有了容量也不会自行启动一个
// 没有操作跟踪的实例。
func (a *Agent) waitStarted(ctx context.Context, instanceID, attemptID string) error {
	reported := ""
	err := a.wait(ctx, instanceID, attemptID, func(ai *v1alpha1.AgentInstance) {
		if !strings.HasPrefix(ai.Status.Message, k8s.MessageWaitingForScheduling) || ai.Status.Message == reported {
			return
		}
		reported = ai.Status.Message
		a.send(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: statusOf(ai)}})
	})
	if !errors.Is(err, errUnschedulable) {
		return err
	}
	if _, stopErr := a.inst.Stop(ctx, instanceID, attemptID+withdrawSuffix, 0); stopErr != nil {
		return errors.Join(err, fmt.Errorf("withdraw the unscheduled pod: %w", stopErr))
	}
	return err
}

// withdrawSuffix 区分撤回启动的尝试编号与控制面下发的尝试编号。
const withdrawSuffix = "-withdraw"

// statusTimeout 限制操作结束后读取实例状态的时间。
const statusTimeout = 10 * time.Second

func (a *Agent) reportOperation(ctx context.Context, instanceID string, res *tunnelv1.OperationResult) {
	a.reconcileMu.RLock()
	defer a.reconcileMu.RUnlock()
	a.send(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Result{Result: res}})
	statusCtx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	ai, err := a.inst.Find(statusCtx, instanceID)
	var st *tunnelv1.InstanceStatus
	switch {
	case errors.Is(err, k8s.ErrNotFound):
		st = &tunnelv1.InstanceStatus{InstanceId: instanceID, State: StateMissing}
	case err != nil:
		return
	default:
		st = statusOf(ai)
	}
	a.send(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: st}})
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

// reconcileTimeout 限制一次全量对账的读取时间。
const reconcileTimeout = 30 * time.Second

// Reconcile 返回集群中全部实例的实际状态（以 AgentInstance 为准）。
func (a *Agent) Reconcile(ctx context.Context) *tunnelv1.ReconcileReport {
	listCtx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()
	list, err := a.inst.List(listCtx)
	if err != nil {
		a.logger.WarnContext(ctx, "reconcile", "error", err)
		return nil
	}
	r := &tunnelv1.ReconcileReport{Instances: make([]*tunnelv1.InstanceStatus, 0, len(list))}
	for i := range list {
		if !list[i].DeletionTimestamp.IsZero() {
			continue
		}
		r.Instances = append(r.Instances, statusOf(&list[i]))
	}
	return r
}

// Heartbeat 返回运行中实例的已分配资源与数量。集群没有宿主防火墙，出站隔离由 NetworkPolicy 保证，因此防火墙状态
// 报告为不需要（与 Node Agent 的 internal 网络模式相同）。
func (a *Agent) Heartbeat() *tunnelv1.Heartbeat {
	hb := &tunnelv1.Heartbeat{HostFirewall: &tunnelv1.HostFirewallStatus{Healthy: true, TransitionSequence: 1}, ActiveBuilds: a.activeBuilds()}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	list, err := a.inst.List(ctx)
	if err != nil {
		a.logger.Warn("collect usage", "error", err)
		return hb
	}
	used := &tunnelv1.Resources{}
	var running int32
	for i := range list {
		if list[i].Status.Phase == v1alpha1.PhaseRunning && list[i].Spec.Running && list[i].DeletionTimestamp.IsZero() {
			used.CpuMillis += list[i].Spec.Resources.CPUMillis
			used.MemoryBytes += list[i].Spec.Resources.MemoryBytes
			running++
		}
	}
	hb.Used, hb.RunningInstances = used, running
	return hb
}

// NodeInfo 返回 Hello 中上报的集群信息。
func (a *Agent) NodeInfo() *tunnelv1.NodeInfo {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return a.info(ctx)
}

// Dial 连到实例 Pod 的端口（供隧道 OpenStream 使用）。
func (a *Agent) Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
	return a.inst.Dial(ctx, instanceID, port)
}

func statusOf(ai *v1alpha1.AgentInstance) *tunnelv1.InstanceStatus {
	st := &tunnelv1.InstanceStatus{InstanceId: ai.Spec.InstanceID, State: StateStopped, Detail: ai.Status.Phase}
	if ai.Status.Message != "" {
		st.Detail += ": " + ai.Status.Message
	}
	if ai.Spec.Running && ai.Status.Phase == v1alpha1.PhaseRunning {
		st.State = StateRunning
	}
	return st
}

func errorCode(err error) string {
	switch {
	case errors.Is(err, k8s.ErrNotFound):
		return "INSTANCE_NOT_FOUND"
	case errors.Is(err, k8s.ErrRegistrySecretForbidden):
		return provider.CodeRegistrySecretForbidden
	case errors.Is(err, errUnschedulable):
		return provider.CodeUnschedulable
	case errors.Is(err, context.DeadlineExceeded):
		return "TIMEOUT"
	}
	return "PROVIDER_ERROR"
}
