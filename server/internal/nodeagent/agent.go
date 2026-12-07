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
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/opengent7/opengent/server/internal/provider"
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
	ExternalUsage(ctx context.Context) (cpuMillis, memoryBytes int64, err error)
}

// ensureWithIDProvider 可选由 *docker.Provider 实现，在 Ensure 内直接返回不可变 Container.ID 避免额外 Inspect 竞态（D-126）。
type ensureWithIDProvider interface {
	EnsureWithID(ctx context.Context, spec docker.Spec) (string, error)
}

// containerStopper 可选由 *docker.Provider 实现，支持按已核验的不可变 Container.ID 执行 ContainerStop（D-126）。
type containerStopper interface {
	StopContainer(ctx context.Context, instanceID, expectedContainerID string, grace time.Duration) error
}

// Sender 经隧道发送消息（*tunnel.Agent 满足该接口）。
type Sender interface {
	Send(ctx context.Context, msg *tunnelv1.AgentMessage) error
}

// operationTimeout 是单个实例操作的上限（含拉取镜像）。
const operationTimeout = 15 * time.Minute

// reconcileTimeout 防止 Docker 枚举挂起时长期阻塞实例控制操作。
const reconcileTimeout = 30 * time.Second

// ErrHostFirewallUnhealthy 表示路由实例启动前无法验证或恢复宿主机防火墙。
// 控制面收到对应错误码时保持操作可重试，不能把实例永久标记为失败。
var ErrHostFirewallUnhealthy = errors.New("host firewall is unhealthy")

// Agent 处理控制消息。同一实例的操作串行执行，不同实例并行。
type Agent struct {
	prov    Provider
	version string
	logger  *slog.Logger

	mu     sync.Mutex
	sender Sender
	locks  map[string]*sync.Mutex
	wgMu   sync.Mutex
	wg     sync.WaitGroup
	// reconcileMu 保证旧快照不会排在更新的操作结果/状态之后：tunnel 在持写锁时取得并发送快照，
	// 操作只在读取并发送结果/状态时持读锁。Provider 调用本身不持锁——RWMutex 在写者等待时
	// 会阻塞新的读者，若操作全程持读锁，一个耗时的镜像拉取会让对账和节点上所有其他实例操作一起排队。
	// 操作进行中取得的快照总是先于该操作的结果送达，而控制面在操作结束前不会据快照恢复实例。
	reconcileMu sync.RWMutex

	// egress 为空时不写出站策略（开放模式）。egressPolicy 是最近收到的策略，实例创建后据此重新生成文件。
	egress         *EgressWriter
	egressMu       sync.Mutex
	egressPolicy   *tunnelv1.EgressPolicy
	ensureGate     *EnsureGate
	firewallHealth func() FirewallHealth

	// 自定义镜像构建（CI3）：builder 为空表示本节点不执行构建。buildEgress 是进行中构建的出站规则与固定地址，
	// 与实例策略合并后写入代理的策略文件（受 egressMu 保护）。
	builds      *buildRunner
	buildEgress map[string]buildEgressEntry

	// imageGC 应用控制面下发的节点镜像回收阈值（第 78 项）；为空时忽略。
	imageGC func(ImageGCPolicy)

	// packages 是 Agent 制品的节点缓存（PRD §9.7）；为空时忽略 Ensure 中的制品，实例使用镜像中的 CLI。
	packages *PackageCache

	// reconcileBudget 仅测试可覆盖；默认使用 reconcileTimeout。
	reconcileBudget time.Duration

	// ops 维护实例级操作围栏、停止确认标签与断线重连待重放结果（D-126）。
	ops *opTracker
	// pendingStopCursor / confirmedStopCursor 记录上次 Reconcile 补查缺失容器停下的实例 ID，下一轮从其后轮转继续，防止前方超时实例永久饿死后续实例（D-126）。
	pendingStopCursor   string
	confirmedStopCursor string
}

// SetStateDir 启用节点操作围栏与待重放结果的本地持久化（跨 Node Agent 重启保留，D-126）。
func (a *Agent) SetStateDir(dir string) {
	if a.ops == nil {
		a.ops = newOpTracker()
	}
	if err := a.ops.loadFromDir(dir); err != nil {
		a.logger.Warn("load node op state", "dir", dir, "error", err)
	}
}

// OnConnected 在隧道重连成功后异步重放未送达与最近完成的操作结果；
// 持 reconcileMu.RLock 并纳入 wg 跟踪，避免重连重放越过并发 sendReconcile 抢先送达新结果引发假漂移重启（D-126）。
func (a *Agent) OnConnected() {
	a.wgMu.Lock()
	a.wg.Add(1)
	a.wgMu.Unlock()
	go func() {
		defer a.wg.Done()
		// 先获取 reconcileMu.RLock 再启动 15s 重放超时，避免并发慢速 Reconcile 耗尽超时导致 OnConnected 静默丢弃 LastResult 重放（D-126）。
		a.reconcileMu.RLock()
		defer a.reconcileMu.RUnlock()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		a.ReplayResults(ctx, true)
	}()
}

// ReplayResults 经当前隧道重放待确认的操作结果；includeLast 为真时同时幂等重放各实例最近一次完成结果（防止半开连接丢包，D-126）。
func (a *Agent) ReplayResults(ctx context.Context, includeLast bool) {
	if a.ops == nil {
		return
	}
	a.replayItems(ctx, a.ops.snapshotReplay(includeLast))
}

func (a *Agent) replayItems(ctx context.Context, items []replayItem) {
	if a.ops == nil {
		return
	}
	for _, item := range items {
		if ctx.Err() != nil {
			return
		}
		if err := a.sendWithErr(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Result{Result: item.res}}); err == nil {
			a.ops.markDelivered(item.instanceID, item.res)
		}
	}
}

// SetPackageCache 启用 Agent 制品的节点缓存。
func (a *Agent) SetPackageCache(c *PackageCache) { a.packages = c }

// EnsureGate 把防火墙检查、容器启动与故障隔离串行化。镜像拉取和容器创建不持有安全门，
// 防止故障隔离被慢操作阻塞；Provider 必须只在 Run 回调内调用 ContainerStart。
type EnsureGate struct {
	mu    sync.Mutex
	check func(context.Context) error
}

// NewEnsureGate 创建实例启动安全门。
func NewEnsureGate(check func(context.Context) error) *EnsureGate { return &EnsureGate{check: check} }

// SetEgress 启用出站策略文件的写入（出站代理模式）。
func (a *Agent) SetEgress(w *EgressWriter) { a.egress = w }

// SetEnsureGuard 设置实例创建或启动前的安全检查。路由网络模式用它验证并恢复宿主机防火墙；
// 检查失败时不会调用 Provider.Ensure。
func (a *Agent) SetEnsureGuard(guard func(context.Context) error) {
	a.ensureGate = NewEnsureGate(guard)
}

// SetEnsureGate 设置可与故障隔离共享的实例启动安全门。
func (a *Agent) SetEnsureGate(gate *EnsureGate) { a.ensureGate = gate }

// Exclusive 与实例启动互斥地执行故障隔离操作。
func (g *EnsureGate) Exclusive(run func() error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return run()
}

// Check 在耗时调和开始前快速拒绝已知不健康的防火墙；Provider 在实际启动前仍须调用 Run 二次检查。
func (g *EnsureGate) Check(ctx context.Context) error {
	if g.check == nil {
		return nil
	}
	if err := g.check(ctx); err != nil {
		return fmt.Errorf("%w: verify before starting instance: %v", ErrHostFirewallUnhealthy, err)
	}
	return nil
}

// Run 在与故障隔离互斥的区间内重新检查防火墙并启动容器。
func (g *EnsureGate) Run(ctx context.Context, run func() error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.Check(ctx); err != nil {
		return err
	}
	return run()
}

// SetFirewallHealth 把运行时防火墙健康状态加入心跳。未启用宿主防火墙时不设置。
func (a *Agent) SetFirewallHealth(snapshot func() FirewallHealth) { a.firewallHealth = snapshot }

// applyEgress 用最近收到的出站策略重新生成策略文件。
func (a *Agent) applyEgress(ctx context.Context, p *tunnelv1.EgressPolicy) {
	if a.egress == nil {
		return
	}
	if err := a.renderEgress(ctx, p, false); err != nil {
		a.logger.Warn("write egress policy", "error", err)
	}
}

// renderEgress 合并实例策略（p 非空时替换保存的策略）与进行中构建的规则，写入策略文件。force 为真时即使没有任何
// 客户端也写出（移除最后一个构建的规则）。
func (a *Agent) renderEgress(ctx context.Context, p *tunnelv1.EgressPolicy, force bool) error {
	a.egressMu.Lock()
	defer a.egressMu.Unlock()
	if p != nil {
		a.egressPolicy = p
	}
	if a.egressPolicy == nil && len(a.buildEgress) == 0 && !force {
		return nil
	}
	merged, static := mergeBuildEgress(a.egressPolicy, a.buildEgress)
	n, err := a.egress.RenderWith(ctx, merged, static)
	if err != nil {
		return fmt.Errorf("version %s: %w", merged.GetVersion(), err)
	}
	a.logger.Debug("egress policy written", "version", merged.GetVersion(), "clients", n)
	return nil
}

// New 创建 Agent。
func New(prov Provider, version string, logger *slog.Logger) *Agent {
	return &Agent{prov: prov, version: version, logger: logger, locks: map[string]*sync.Mutex{}, ops: newOpTracker()}
}

// SetSender 设置回报结果用的发送方（隧道 Agent 创建后注入）。
func (a *Agent) SetSender(s Sender) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sender = s
}

// Wait 等待进行中的操作结束（退出前调用）。
func (a *Agent) Wait() {
	a.wgMu.Lock()
	defer a.wgMu.Unlock()
	a.wg.Wait()
}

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

// HandleControl 实现 tunnel.ControlHandler：操作异步执行，完成后回报结果与实例状态。
// 操作脱离隧道会话的取消信号（context.WithoutCancel）：连接中断不应打断正在进行的创建或删除，
// 结果在重连后的对账中体现。
func (a *Agent) HandleControl(sessionCtx context.Context, msg *tunnelv1.ControlMessage) {
	var (
		opID, instanceID, kind, expectedRunOpID string
		fenceSeq                                uint64
		requireDurableStopAck                   bool
		stopGrace                               time.Duration
		ensuredContainerID                      string
		run                                     func(ctx context.Context) error
	)
	switch m := msg.GetPayload().(type) {
	case *tunnelv1.ControlMessage_Ensure:
		kind = "ensure"
		e := m.Ensure
		opID, instanceID, fenceSeq = e.GetOperationId(), e.GetInstanceId(), e.GetFenceSeq()
		spec := docker.Spec{
			InstanceID: instanceID, TenantID: e.GetTenantId(), Image: e.GetImage(),
			CPUMillis: e.GetLimits().GetCpuMillis(), MemoryBytes: e.GetLimits().GetMemoryBytes(),
			SandboxRuntime: e.GetSandboxRuntime(), Env: e.GetEnv(), RegistryToken: e.GetRegistryAuth().GetToken(),
		}
		packages := e.GetAgentPackages()
		// 等待方式与镜像结构检查（平台设置，待确认第 248、262 项）。
		packageWait := PrepareOptions{Wait: e.GetAgentPackageWait(), WaitSeconds: e.GetAgentPackageWaitSeconds()}
		spec.AgentPackagesStrict = e.GetAgentPackageStrictImage()
		run = func(ctx context.Context) error {
			// Agent 制品：限时内在节点缓存中准备好的才挂载，其余本次使用镜像中的 CLI（不让启动失败）。
			if a.packages != nil && len(packages) > 0 {
				spec.AgentPackages = a.packages.Prepare(ctx, packages, packageWait)
			}
			if ep, ok := a.prov.(ensureWithIDProvider); ok {
				cid, err := ep.EnsureWithID(ctx, spec)
				if err != nil {
					return err
				}
				ensuredContainerID = cid
				return nil
			}
			return a.prov.Ensure(ctx, spec)
		}
	case *tunnelv1.ControlMessage_Stop:
		kind = "stop"
		opID, instanceID, expectedRunOpID = m.Stop.GetOperationId(), m.Stop.GetInstanceId(), m.Stop.GetExpectedRunOpId()
		requireDurableStopAck = m.Stop.GetRequireDurableStopAck()
		fenceSeq = m.Stop.GetFenceSeq()
		stopGrace = time.Duration(m.Stop.GetGraceSeconds()) * time.Second
		run = func(ctx context.Context) error { return a.prov.Stop(ctx, instanceID, stopGrace) }
	case *tunnelv1.ControlMessage_Delete:
		kind = "delete"
		opID, instanceID, fenceSeq = m.Delete.GetOperationId(), m.Delete.GetInstanceId(), m.Delete.GetFenceSeq()
		keep := m.Delete.GetKeepVolume()
		run = func(ctx context.Context) error { return a.prov.Delete(ctx, instanceID, keep) }
	case *tunnelv1.ControlMessage_RunImageBuild:
		a.startBuild(sessionCtx, m.RunImageBuild)
		return
	case *tunnelv1.ControlMessage_CancelImageBuild:
		a.cancelBuild(m.CancelImageBuild.GetBuildId(), m.CancelImageBuild.GetReason())
		return
	case *tunnelv1.ControlMessage_EgressPolicy:
		ctx, cancel := context.WithTimeout(context.WithoutCancel(sessionCtx), time.Minute)
		defer cancel()
		a.applyEgress(ctx, m.EgressPolicy)
		return
	case *tunnelv1.ControlMessage_NodeSettings:
		a.applyNodeSettings(m.NodeSettings)
		return
	default:
		a.logger.Warn("ignoring unknown control message", "type", typeName(msg))
		return
	}
	a.wgMu.Lock()
	a.wg.Add(1)
	a.wgMu.Unlock()
	go func() {
		defer a.wg.Done()
		l := a.lock(instanceID)
		l.Lock()
		defer l.Unlock()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(sessionCtx), operationTimeout)
		defer cancel()
		if kind == "ensure" && a.ops != nil && opID != "" {
			if stale, reason := a.ops.checkEnsure(instanceID, opID, fenceSeq); stale {
				a.logger.Warn("rejecting stale ensure operation on node", "operation_id", opID, "instance_id", instanceID, "reason", reason)
				a.reportOperation(ctx, instanceID, &tunnelv1.OperationResult{
					OperationId: opID, Ok: false, ErrorCode: "ATTEMPT_SUPERSEDED", Message: reason,
				})
				return
			}
		}
		if kind == "delete" && a.ops != nil && opID != "" {
			if stale, reason := a.ops.checkDelete(instanceID, opID, fenceSeq); stale {
				a.logger.Warn("rejecting stale delete operation on node", "operation_id", opID, "instance_id", instanceID, "reason", reason)
				a.reportOperation(ctx, instanceID, &tunnelv1.OperationResult{
					OperationId: opID, Ok: false, ErrorCode: "ATTEMPT_SUPERSEDED", Message: reason,
				})
				return
			}
		}
		var verifiedContainerID string
		if kind == "stop" && a.ops != nil && opID != "" {
			if prev := a.ops.completedStop(instanceID, opID); prev != nil {
				a.logger.Info("skipping duplicate stop operation on node", "operation_id", opID, "instance_id", instanceID)
				a.reportOperation(ctx, instanceID, prev)
				return
			}
			if requireDurableStopAck && a.ops.isCorrupted() {
				a.logger.Error("refusing protected stop while node WAL is corrupted", "operation_id", opID, "instance_id", instanceID)
				a.reportOperation(ctx, instanceID, &tunnelv1.OperationResult{
					OperationId: opID, Ok: false, ErrorCode: "STATE_PERSIST_ERROR",
					Message: "node op state is corrupted; refusing protected stop",
				})
				return
			}
			if stale, reason := a.ops.checkStopTombstone(instanceID, opID, fenceSeq); stale {
				a.logger.Warn("rejecting stale stop against deleted tombstone on node", "operation_id", opID, "instance_id", instanceID, "reason", reason)
				a.reportOperation(ctx, instanceID, &tunnelv1.OperationResult{
					OperationId: opID, Ok: false, ErrorCode: provider.CodeStaleStop, Message: reason,
				})
				return
			}
			if requireDurableStopAck && expectedRunOpID == "" {
				a.logger.Warn("rejecting protected stop without expected_run_op_id on node", "operation_id", opID, "instance_id", instanceID)
				a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStopNotDispatched, "protected stop requires expected_run_op_id", true)
				return
			}
			if prevOpID, prevToken, doneSame := a.ops.alreadyCompletedSameStop(instanceID, opID, expectedRunOpID, fenceSeq); doneSame {
				// 同一 Stop 操作的更早尝试（如 op.1）已成功停机且其间未经任何更新操作或 Ensure/Delete：
				//   - 实机确认已消失或原容器已停机：经两阶段事务 WAL 幂等持久化并回报 Ok=true；
				//   - 瞬态 Status 失败或原容器尚未处于停机终态：回报可重试错误而非落入已淘汰代次的 STALE_STOP/STOP_NOT_DISPATCHED；
				//   - 仅当明确检测到已被不同容器 ID 替换时，才落入后续 STALE_STOP 拒收（D-126）。
				chkCtx, chkCancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
				st, serr := a.prov.Status(chkCtx, instanceID)
				chkCancel()
				if serr != nil {
					a.logger.Warn("failed to verify already-stopped container on retried stop; returning retryable error",
						"operation_id", opID, "prior_attempt_id", prevOpID, "instance_id", instanceID, "error", serr)
					a.reportOperation(ctx, instanceID, &tunnelv1.OperationResult{
						OperationId: opID, Ok: false, ErrorCode: errorCode(serr),
						Message: fmt.Sprintf("verify already-stopped instance %s: %v", instanceID, serr),
					})
					return
				}
				if st.State == docker.StateMissing || (isConfirmedStoppedStatus(st.State, st.Detail) && (prevToken == "" || st.RuntimeToken == prevToken)) {
					a.logger.Info("confirming retried stop operation already completed by earlier attempt",
						"operation_id", opID, "prior_attempt_id", prevOpID, "instance_id", instanceID)
					res := &tunnelv1.OperationResult{OperationId: opID, Ok: true}
					if perr := a.ops.recordCompletedSameStop(instanceID, opID, fenceSeq, res); perr != nil && requireDurableStopAck {
						res = &tunnelv1.OperationResult{
							OperationId: opID, Ok: false, ErrorCode: "STATE_PERSIST_ERROR",
							Message: fmt.Sprintf("failed to persist idempotent stop confirmation (%s): %v", opID, perr),
						}
					}
					a.reportOperation(ctx, instanceID, res)
					return
				}
				if prevToken == "" || st.RuntimeToken == "" || st.RuntimeToken == prevToken {
					a.logger.Warn("already-stopped container is not in confirmed stopped state on retried stop; returning retryable error",
						"operation_id", opID, "prior_attempt_id", prevOpID, "instance_id", instanceID, "state", st.State, "detail", st.Detail)
					a.reportOperation(ctx, instanceID, &tunnelv1.OperationResult{
						OperationId: opID, Ok: false, ErrorCode: "PROVIDER_ERROR",
						Message: fmt.Sprintf("instance %s is not in confirmed stopped state (%s: %s)", instanceID, st.State, st.Detail),
					})
					return
				}
				// 实机容器实体 ID 已更换（prevToken != st.RuntimeToken）：绝不落入后续按名停机或误报 STOP_NOT_DISPATCHED，直接回报 STALE_STOP（D-126）。
				a.logger.Warn("rejecting retried stop: previously stopped container was replaced",
					"operation_id", opID, "prior_attempt_id", prevOpID, "instance_id", instanceID,
					"stopped_token", prevToken, "live_token", st.RuntimeToken)
				a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStaleStop,
					fmt.Sprintf("container %s stopped by %s was replaced by %s", prevToken, prevOpID, st.RuntimeToken),
					requireDurableStopAck)
				return
			}
			// 先按 WAL 单调围栏校验过期 Stop，避免已淘汰运行代次或低围栏 Stop 在预检 Status 失败/无令牌时误报 STOP_NOT_DISPATCHED 并覆写未送达 PendingResult；
			// 若单调围栏通过且仅因 LastEnsureOpBase != expectedRunOpID 不匹配，在持有容器实体令牌时先做一次 Status + reconcileRuntimeToken 以兼容 N-1 替换容器与时钟偏差（D-126）。
			var (
				preflightDone     bool
				preflightHasToken bool
			)
			if prev, stale, runMismatchOnly, reason := a.ops.checkStop(instanceID, opID, expectedRunOpID, fenceSeq); prev != nil {
				a.logger.Info("skipping duplicate stop operation on node", "operation_id", opID, "instance_id", instanceID)
				a.reportOperation(ctx, instanceID, prev)
				return
			} else if stale {
				reconciled := false
				replacedByToken := false
				if runMismatchOnly {
					if a.ops.hasRuntimeToken(instanceID) {
						tokCtx, tokCancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
						st, serr := a.prov.Status(tokCtx, instanceID)
						tokCancel()
						if serr == nil && st.RuntimeToken != "" {
							preflightDone = true
							preflightHasToken = true
							if a.ops.reconcileRuntimeToken(instanceID, st.RuntimeToken) {
								replacedByToken = true
								reconciled = true
							}
						}
					}
					// 仅对非受保护的用户 Stop：若 PG 单调 fence_seq 严格高于节点已知 MaxFenceSeq（且 expectedRunOpID 未被淘汰），
					// 说明节点回滚 N-1 期间发生了容器 ID 复用或 systemd 重建且伴随跨副本时钟偏差，放行用户 Stop 并由 beginInternal 推进运行代次（D-126）。
					if !reconciled && !requireDurableStopAck && a.ops.isStrictlyNewerFence(instanceID, fenceSeq) {
						reconciled = true
					}
				}
				if reconciled {
					if replacedByToken {
						if prev2, stale2, _, reason2 := a.ops.checkStop(instanceID, opID, expectedRunOpID, fenceSeq); prev2 != nil {
							a.logger.Info("skipping duplicate stop operation on node", "operation_id", opID, "instance_id", instanceID)
							a.reportOperation(ctx, instanceID, prev2)
							return
						} else if stale2 {
							a.logger.Warn("rejecting stale stop operation after container replacement", "operation_id", opID, "instance_id", instanceID, "reason", reason2)
							a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStaleStop, reason2, requireDurableStopAck)
							return
						}
					}
				} else {
					a.logger.Warn("rejecting stale stop operation on node", "operation_id", opID, "instance_id", instanceID, "reason", reason)
					a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStaleStop, reason, requireDurableStopAck)
					return
				}
			}
			_, supportsContainerStop := a.prov.(containerStopper)
			if !preflightDone && ((expectedRunOpID != "" && requireDurableStopAck) || a.ops.hasRuntimeToken(instanceID)) {
				tokCtx, tokCancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
				st, serr := a.prov.Status(tokCtx, instanceID)
				tokCancel()
				if serr != nil {
					if requireDurableStopAck {
						a.logger.Warn("pre-stop container status inspect failed for protected stop; failing closed without stopping",
							"operation_id", opID, "instance_id", instanceID, "error", serr)
						a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStopNotDispatched,
							fmt.Sprintf("inspect container identity before protected stop: %v", serr), true)
						return
					}
				} else if st.RuntimeToken != "" {
					preflightHasToken = true
					if a.ops.hasRuntimeToken(instanceID) {
						if a.ops.reconcileRuntimeToken(instanceID, st.RuntimeToken) {
							if prev, stale, _, reason := a.ops.checkStop(instanceID, opID, expectedRunOpID, fenceSeq); prev != nil {
								a.logger.Info("skipping duplicate stop operation on node", "operation_id", opID, "instance_id", instanceID)
								a.reportOperation(ctx, instanceID, prev)
								return
							} else if stale {
								a.logger.Warn("rejecting stale stop operation after container replacement", "operation_id", opID, "instance_id", instanceID, "reason", reason)
								a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStaleStop, reason, requireDurableStopAck)
								return
							}
						}
					} else if requireDurableStopAck {
						// Provider 上报了具体容器 ID，但 WAL 中缺失对应当前 Ensure 的已记录容器 ID：
						// 无法区分实机容器是原代次还是同名替换容器，受保护 Stop 必须 fail-closed 拒收（D-126）。
						a.logger.Warn("protected stop cannot verify container identity: WAL has no recorded container ID for current ensure",
							"operation_id", opID, "instance_id", instanceID, "expected_run_op_id", expectedRunOpID)
						a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStopNotDispatched,
							"container identity for current ensure is not recorded in node WAL", true)
						return
					}
				} else if requireDurableStopAck && st.State != docker.StateMissing && (a.ops.hasRuntimeToken(instanceID) || supportsContainerStop) {
					a.logger.Warn("pre-stop container identity token unavailable for protected stop; failing closed without stopping",
						"operation_id", opID, "instance_id", instanceID)
					a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStopNotDispatched,
						"container identity token unavailable before protected stop", true)
					return
				}
			}
			verifiedContainerID = a.ops.runtimeTokenFor(instanceID, expectedRunOpID)
			if cs, ok := a.prov.(containerStopper); ok {
				if verifiedContainerID != "" {
					cid := verifiedContainerID
					run = func(ctx context.Context) error { return cs.StopContainer(ctx, instanceID, cid, stopGrace) }
				} else if requireDurableStopAck {
					// 最终派发点强制要求 expected_run_op_id 与不可变容器 ID 的精确绑定；缺失时绝不回退按容器名停机（D-126）。
					a.logger.Warn("protected stop has no verified container ID binding for expected run at dispatch; failing closed without name-based stop",
						"operation_id", opID, "instance_id", instanceID, "expected_run_op_id", expectedRunOpID)
					a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStopNotDispatched,
						"protected stop requires verified container ID binding for expected_run_op_id", true)
					return
				}
			} else if requireDurableStopAck && preflightHasToken && verifiedContainerID == "" {
				a.logger.Warn("protected stop has no verified runtime token binding for expected run at dispatch; failing closed without stopping",
					"operation_id", opID, "instance_id", instanceID, "expected_run_op_id", expectedRunOpID)
				a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStopNotDispatched,
					"protected stop requires verified runtime token binding for expected_run_op_id", true)
				return
			}
		}
		if msg.GetEnsure() != nil && a.ensureGate != nil {
			// 在 beginForExecution 落盘 LastEnsureOpBase 之前先过宿主防火墙门禁，防止被拦截的 Ensure 污染 WAL 运行代次（D-126）。
			if err := a.ensureGate.Check(ctx); err != nil {
				res := &tunnelv1.OperationResult{OperationId: opID, Ok: false, ErrorCode: errorCode(err), Message: err.Error()}
				a.logger.Warn("instance operation blocked by ensure gate", "operation_id", opID, "instance_id", instanceID, "error", err)
				if a.ops != nil {
					_ = a.ops.record(instanceID, kind, opID, fenceSeq, res)
				}
				a.reportOperation(ctx, instanceID, res)
				return
			}
		}
		if a.ops != nil {
			if berr := a.ops.beginForExecution(instanceID, kind, opID, expectedRunOpID, fenceSeq, verifiedContainerID); berr != nil {
				a.logger.Error("persist node op state before execution failed; refusing to mutate instance",
					"operation_id", opID, "instance_id", instanceID, "kind", kind, "error", berr)
				if kind == "stop" && !errors.Is(berr, errUncertainPersist) {
					a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStopNotDispatched, berr.Error(), requireDurableStopAck)
					return
				}
				a.reportOperation(ctx, instanceID, &tunnelv1.OperationResult{
					OperationId: opID, Ok: false, ErrorCode: "STATE_PERSIST_ERROR", Message: berr.Error(),
				})
				return
			}
			if kind == "stop" && opID != "" {
				defer a.ops.clearInFlightStop(instanceID, opID)
			}
		}
		err := run(ctx)
		if err != nil && kind == "stop" && !errors.Is(err, provider.ErrStaleStop) && !errors.Is(err, provider.ErrStopNotDispatched) {
			// Provider 返回含糊错误（如 TIMEOUT）时立即以真实容器状态对账：仅当容器已确认进入停机终态（且当 Stop 绑定了容器 ID 时实体 ID 精确一致）或已不存在才升级为成功（D-126）。
			checkCtx, checkCancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
			st, serr := a.prov.Status(checkCtx, instanceID)
			checkCancel()
			if serr == nil && (st.State == docker.StateMissing ||
				(isConfirmedStoppedStatus(st.State, st.Detail) &&
					(verifiedContainerID == "" || st.RuntimeToken == verifiedContainerID))) {
				a.logger.Warn("stop returned error but container is confirmed stopped; reconciling result to ok",
					"operation_id", opID, "instance_id", instanceID, "error", err, "state", st.State, "detail", st.Detail)
				err = nil
			}
		}
		if err == nil && msg.GetEnsure() != nil {
			a.applyEgress(ctx, nil) // 容器有了地址，补写它的出站规则
			if a.ops != nil && opID != "" {
				if ensuredContainerID != "" {
					a.ops.recordRuntimeToken(instanceID, opID, ensuredContainerID)
				} else {
					tokCtx, tokCancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
					if st, serr := a.prov.Status(tokCtx, instanceID); serr == nil && st.RuntimeToken != "" {
						a.ops.recordRuntimeToken(instanceID, opID, st.RuntimeToken)
					}
					tokCancel()
				}
			}
		}
		if err != nil && msg.GetEnsure() != nil && a.ops != nil && opID != "" {
			// Ensure 失败且实机确认容器并未处于运行态（missing / confirmed stopped）时清空本次未生效的 LastEnsureOpBase，
			// 避免后续回滚 N-1 经时钟偏差重启后被已失败的 Ensure 永久误拒为 STALE_STOP（保留 MaxFenceSeq 与 MaxAttemptByOp，D-126）。
			checkCtx, checkCancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
			if st, serr := a.prov.Status(checkCtx, instanceID); serr == nil &&
				(st.State == docker.StateMissing || isConfirmedStoppedStatus(st.State, st.Detail)) {
				a.ops.clearFailedEnsureRun(instanceID, opID)
			}
			checkCancel()
		}
		res := &tunnelv1.OperationResult{OperationId: opID, Ok: err == nil}
		if err != nil {
			res.ErrorCode, res.Message = errorCode(err), err.Error()
			a.logger.Warn("instance operation failed", "operation_id", opID, "instance_id", instanceID, "error", err)
		}
		if a.ops != nil {
			if perr := a.ops.record(instanceID, kind, opID, fenceSeq, res); perr != nil {
				a.logger.Error("persist node op state after operation failed",
					"operation_id", opID, "instance_id", instanceID, "kind", kind, "error", perr)
				if kind == "stop" && !res.GetOk() && isDefinitiveStopRejection(res.GetErrorCode()) {
					// 无法持久撤回磁盘上原有的 PendingStopOpID：绝不对外谎报已落盘的 STALE_STOP/STOP_NOT_DISPATCHED，
					// 改报 STATE_PERSIST_ERROR 避免控制面清除未决标记后与重启恢复产生矛盾（D-126）。
					origCode := res.GetErrorCode()
					res.ErrorCode = "STATE_PERSIST_ERROR"
					res.Message = fmt.Sprintf("failed to persist stop rejection (%s): %v", origCode, perr)
				}
			}
		}
		a.reportOperation(ctx, instanceID, res)
	}()
}

// reportPreDispatchStopRejection 持久化并回报派发前明确拒收的 Stop（D-126）：
// 当 requireDurableCache 为真（受保护 Stop 的预检或 begin 拒收）且本次落盘失败（含 WAL 损坏或临时写盘失败）时，
// 一律降级回报 STATE_PERSIST_ERROR 而非 STOP_NOT_DISPATCHED，防止控制面在无持久去重记录时误清 unacked_stop_attempt。
func (a *Agent) reportPreDispatchStopRejection(ctx context.Context, instanceID, opID string, fenceSeq uint64, code, msg string, requireDurableCache bool) {
	res := &tunnelv1.OperationResult{OperationId: opID, Ok: false, ErrorCode: code, Message: msg}
	if a.ops != nil {
		if perr := a.ops.recordPreDispatchStopRejection(instanceID, opID, fenceSeq, res); perr != nil {
			a.logger.Warn("persist pre-dispatch stop rejection failed",
				"operation_id", opID, "instance_id", instanceID, "code", code, "error", perr)
			if requireDurableCache {
				res.ErrorCode = "STATE_PERSIST_ERROR"
				res.Message = fmt.Sprintf("failed to persist stop rejection (%s): %v", code, perr)
			}
		}
	}
	a.reportOperation(ctx, instanceID, res)
}

// statusTimeout 限制操作结束后读取实例状态的时间；此时持有 reconcileMu 读锁，不能让它拖住对账。
const statusTimeout = 10 * time.Second

// reportOperation 在 reconcileMu 读锁内读取最新状态并按顺序发送结果与状态。
// 使用 context.WithoutCancel(ctx) 派生独立发送与状态读取预算，避免 run(ctx) 触发 operationTimeout 导致 ctx 已过期时
// 丢弃本次 OperationResult 与紧随的 InstanceStatus；
// 并先执行 Status + reconcileStopped 与 completedStop 复核再发送 OperationResult（保持 Result 先于 Status 的线序），
// 避免并发 Reconcile 或本轮 Status 已确认停机后仍把过期 TIMEOUT/PROVIDER_ERROR 写死 PG 一次性 node_result 槽位（D-126）。
func (a *Agent) reportOperation(ctx context.Context, instanceID string, res *tunnelv1.OperationResult) {
	a.reconcileMu.RLock()
	defer a.reconcileMu.RUnlock()
	baseCtx := context.WithoutCancel(ctx)
	statusCtx, cancel := context.WithTimeout(baseCtx, statusTimeout)
	st, stErr := a.prov.Status(statusCtx, instanceID)
	cancel()
	if stErr == nil && a.ops != nil {
		tagOpID, promoted := a.ops.reconcileStopped(instanceID, st.State, st.Detail, st.RuntimeToken)
		st.Detail = annotateStoppedDetail(st.State, st.Detail, tagOpID)
		if promoted != nil && promoted.GetOperationId() == res.GetOperationId() {
			res = promoted
		}
	}
	if a.ops != nil && !res.GetOk() && res.GetOperationId() != "" {
		if done := a.ops.completedStop(instanceID, res.GetOperationId()); done != nil && done.GetOk() {
			res = done
		}
	}
	// 当 Status 瞬态失败或容器仍处于非终态停机过渡（如 systemd deactivating）且该错误属于待确认 PendingStopOpID 时，
	// 绝不将未核实的 TIMEOUT/PROVIDER_ERROR 提前写死 PG 一次性 node_result 槽位，留待后续 Reconcile 观察实机状态升级为 Ok=true（D-126）。
	if a.ops != nil && (stErr != nil || (st.State == docker.StateStopped && !isConfirmedStoppedStatus(st.State, st.Detail))) &&
		a.ops.isUnconfirmedPendingStopError(instanceID, res) {
		if stErr == nil {
			_ = a.sendWithErr(baseCtx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: statusMsg(st)}})
		}
		return
	}
	if err := a.sendWithErr(baseCtx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Result{Result: res}}); err == nil && a.ops != nil {
		a.ops.markDelivered(instanceID, res)
	}
	if stErr == nil {
		_ = a.sendWithErr(baseCtx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: statusMsg(st)}})
	}
}

func (a *Agent) sendWithErr(parent context.Context, msg *tunnelv1.AgentMessage) error {
	a.mu.Lock()
	s := a.sender
	a.mu.Unlock()
	if s == nil {
		return errors.New("node sender is not connected")
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	if err := s.Send(ctx, msg); err != nil {
		a.logger.Debug("message not delivered; reconcile/replay will catch up", "error", err)
		return err
	}
	return nil
}

// Reconcile 返回本节点全部实例的实际状态（以容器标签为准，需求文档 §8.4.3），
// 先将真实停机状态与持久化的停止意图对账（必要时升级为成功回执），再重放未送达的 OperationResult 并在已停止实例说明中附带确认标签（D-126）。
func (a *Agent) Reconcile(ctx context.Context) *tunnelv1.ReconcileReport {
	// 在调用 prov.List 之前捕获已存在的待重放回执：
	// 严禁重放 List 期间并发完成的新 HandleControl 结果（它们须等待 reconcileMu.RLock 在 ReconcileReport 之后发送，防止旧快照触发假漂移重启，D-126）。
	var preListReplay []replayItem
	if a.ops != nil {
		preListReplay = a.ops.snapshotReplay(false)
	}
	budget := a.reconcileBudget
	if budget <= 0 {
		budget = reconcileTimeout
	}
	recCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	list, err := a.prov.List(recCtx)
	if err != nil {
		a.logger.WarnContext(ctx, "reconcile", "error", err)
		replayCtx, replayCancel := context.WithTimeout(ctx, statusTimeout)
		a.replayItems(replayCtx, preListReplay)
		replayCancel()
		return nil
	}
	replayByInst := make(map[string]*tunnelv1.OperationResult, len(preListReplay))
	for _, it := range preListReplay {
		replayByInst[it.instanceID] = it.res
	}
	r := &tunnelv1.ReconcileReport{Instances: make([]*tunnelv1.InstanceStatus, 0, len(list))}
	seen := make(map[string]struct{}, len(list))
	for _, s := range list {
		seen[s.InstanceID] = struct{}{}
		if a.ops != nil {
			tagOpID, promoted := a.ops.reconcileStopped(s.InstanceID, s.State, s.Detail, s.RuntimeToken)
			if promoted != nil {
				replayByInst[s.InstanceID] = promoted
			}
			s.Detail = annotateStoppedDetail(s.State, s.Detail, tagOpID)
		}
		r.Instances = append(r.Instances, statusMsg(s))
	}
	if a.ops != nil {
		// 对 WAL 中存在未决 Stop（PendingStopOpID）及已完成停机（LastStoppedOpID，非 Deleted）但未出现在 List 中的实例，
		// 按优先级在共享对账预算 recCtx 内按轮转游标逐一 Inspect：
		//  1. 优先扫描 PendingStopOpID，明确确认缺失或停机终态后升级为成功回执并附带 [stopped_attempt=...]；
		//  2. 再扫描已确认停机但容器已缺失（StateMissing）的非删除实例，持续补发 [stopped_attempt=<LastStoppedOpID>]，
		//     防止首次状态/对账包丢失且控制面 attempts 已推进后永久卡死受保护重启（D-126）。
		a.probeMissingStops(recCtx, seen, a.ops.pendingStopInstanceIDs(), &a.pendingStopCursor, r, replayByInst)
		a.probeMissingStops(recCtx, seen, a.ops.confirmedStoppedInstanceIDs(), &a.confirmedStopCursor, r, replayByInst)
	}
	// 重放待送达 OperationResult（仅限 List 前已存在的待重放项 + 本轮对账新升级项）使用由父会话 ctx 派生的独立有界预算，
	// 避免前方挂起的缺失实例 Status 耗尽 recCtx 时连带饿死本轮已确认或其他实例的结果重放（D-126）。
	if len(replayByInst) > 0 {
		ids := make([]string, 0, len(replayByInst))
		for id := range replayByInst {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		items := make([]replayItem, 0, len(ids))
		for _, id := range ids {
			items = append(items, replayItem{instanceID: id, res: replayByInst[id]})
		}
		replayCtx, replayCancel := context.WithTimeout(ctx, statusTimeout)
		a.replayItems(replayCtx, items)
		replayCancel()
	}
	return r
}

func (a *Agent) probeMissingStops(recCtx context.Context, seen map[string]struct{}, ids []string, cursorField *string, r *tunnelv1.ReconcileReport, replayByInst map[string]*tunnelv1.OperationResult) {
	if len(ids) == 0 || recCtx.Err() != nil {
		return
	}
	a.mu.Lock()
	cursor := *cursorField
	a.mu.Unlock()
	startIdx := 0
	if cursor != "" {
		for i, id := range ids {
			if id > cursor {
				startIdx = i
				break
			}
		}
	}
	lastCursor := cursor
	for i := 0; i < len(ids); i++ {
		instID := ids[(startIdx+i)%len(ids)]
		if _, ok := seen[instID]; ok {
			continue
		}
		if recCtx.Err() != nil {
			break
		}
		lastCursor = instID
		seen[instID] = struct{}{}
		stCtx, stCancel := context.WithTimeout(recCtx, statusTimeout)
		st, serr := a.prov.Status(stCtx, instID)
		stCancel()
		if serr != nil {
			continue
		}
		if st.State == docker.StateMissing || isConfirmedStoppedStatus(st.State, st.Detail) {
			tagOpID, promoted := a.ops.reconcileStopped(instID, st.State, st.Detail, st.RuntimeToken)
			if promoted != nil {
				replayByInst[instID] = promoted
			}
			st.Detail = annotateStoppedDetail(st.State, st.Detail, tagOpID)
			r.Instances = append(r.Instances, statusMsg(st))
		}
	}
	a.mu.Lock()
	*cursorField = lastCursor
	a.mu.Unlock()
}

// Heartbeat 返回心跳内容：运行中实例的已分配资源与数量。
func (a *Agent) Heartbeat() *tunnelv1.Heartbeat {
	hb := &tunnelv1.Heartbeat{ActiveBuilds: a.activeBuilds()}
	if a.firewallHealth != nil {
		health := a.firewallHealth()
		hb.HostFirewall = &tunnelv1.HostFirewallStatus{
			Healthy: health.Healthy, IncidentId: health.IncidentID, TransitionSequence: health.TransitionSequence,
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cpu, mem, running, err := a.prov.RunningUsage(ctx)
	if err != nil {
		a.logger.Warn("collect usage", "error", err)
		return hb
	}
	hb.Used = &tunnelv1.Resources{CpuMillis: cpu, MemoryBytes: mem}
	hb.RunningInstances = int32(min(running, 1<<30)) //nolint:gosec // 已限制范围
	return hb
}

// ReportFirewallHealth 立即发送指定的防火墙状态。调用方负责在失败时保留并重试该状态。
func (a *Agent) ReportFirewallHealth(ctx context.Context, health FirewallHealth) error {
	hb := a.Heartbeat()
	hb.HostFirewall = &tunnelv1.HostFirewallStatus{
		Healthy: health.Healthy, IncidentId: health.IncidentID, TransitionSequence: health.TransitionSequence,
	}
	a.mu.Lock()
	s := a.sender
	a.mu.Unlock()
	if s == nil {
		return errors.New("node sender is not configured")
	}
	sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return s.Send(sendCtx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: hb}})
}

// NodeInfo 返回 Hello 中上报的节点信息与能力（需求文档 §8.7）。
func (a *Agent) NodeInfo() *tunnelv1.NodeInfo {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	host, _ := os.Hostname()
	n := &tunnelv1.NodeInfo{
		Hostname: host, AgentVersion: a.version, Os: runtime.GOOS, Arch: runtime.GOARCH,
		FormFactor: DetectFormFactor(), Kvm: kvmAvailable(), DurableStopAck: true,
	}
	if c, err := a.prov.Info(ctx); err == nil {
		n.Kernel, n.SandboxRuntimes, n.CgroupVersion = c.Kernel, c.SandboxRuntimes, c.CgroupVersion
		n.Capacity = &tunnelv1.Resources{CpuMillis: c.CPUMillis, MemoryBytes: c.MemoryBytes, DiskBytes: diskBytes(c.DockerRootDir)}
	} else {
		a.logger.Warn("docker info", "error", err)
	}
	// 读取失败时不上报外部占用，调度退回只扣除 OpenGent 实例的估算。
	if cpu, mem, err := a.prov.ExternalUsage(ctx); err == nil {
		n.External = &tunnelv1.Resources{CpuMillis: cpu, MemoryBytes: mem}
	} else {
		a.logger.Warn("collect external usage", "error", err)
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
	case errors.Is(err, provider.ErrStaleStop):
		return provider.CodeStaleStop
	case errors.Is(err, provider.ErrStopNotDispatched):
		return provider.CodeStopNotDispatched
	case errors.Is(err, ErrHostFirewallUnhealthy):
		return "HOST_FIREWALL_UNHEALTHY"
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
