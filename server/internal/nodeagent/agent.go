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

// 可选实现：Ensure 内直接返回不可变容器 ID，避免额外 Inspect 竞态。
type ensureWithIDProvider interface {
	EnsureWithID(ctx context.Context, spec docker.Spec) (string, error)
}

type containerStopper interface {
	StopContainer(ctx context.Context, instanceID, expectedContainerID string, grace time.Duration) error
}

type Sender interface {
	Send(ctx context.Context, msg *tunnelv1.AgentMessage) error
}

const operationTimeout = 15 * time.Minute

const reconcileTimeout = 30 * time.Second

// 控制面收到此错误须保持可重试，不得将实例永久标记为失败。
var ErrHostFirewallUnhealthy = errors.New("host firewall is unhealthy")

type instanceLock struct {
	mu   sync.Mutex
	refs int
}

type Agent struct {
	prov    Provider
	version string
	logger  *slog.Logger

	mu     sync.Mutex
	sender Sender
	locks  map[string]*instanceLock
	wgMu   sync.Mutex
	wg     sync.WaitGroup
	// 保证旧快照不晚于更新的操作结果送达：快照持写锁，回报持读锁。
	// Provider 调用绝不持读锁，避免慢操作在写者等待时阻塞对账及其他实例。
	reconcileMu sync.RWMutex

	egress         *EgressWriter
	egressMu       sync.Mutex
	egressPolicy   *tunnelv1.EgressPolicy
	ensureGate     *EnsureGate
	firewallHealth func() FirewallHealth

	builds      *buildRunner
	buildEgress map[string]buildEgressEntry

	imageGC func(ImageGCPolicy)

	packages *PackageCache

	reconcileBudget time.Duration

	ops *opTracker
	// 跨轮 Reconcile 补查游标，防止前方超时实例饿死后续实例。
	pendingStopCursor   string
	confirmedStopCursor string
}

func (a *Agent) SetStateDir(dir string) {
	if a.ops == nil {
		a.ops = newOpTracker()
	}
	if err := a.ops.loadFromDir(dir); err != nil {
		a.logger.Warn("load node op state", "dir", dir, "error", err)
	}
}

// 持 reconcileMu.RLock 异步重放结果，避免抢在并发 sendReconcile 前送达引发假漂移重启。
func (a *Agent) OnConnected() {
	a.wgMu.Lock()
	a.wg.Add(1)
	a.wgMu.Unlock()
	go func() {
		defer a.wg.Done()
		// 先获取 RLock 再启动 15s 重放超时，避免并发慢 Reconcile 耗尽预算导致丢弃 LastResult 重放。
		a.reconcileMu.RLock()
		defer a.reconcileMu.RUnlock()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		a.ReplayResults(ctx, true)
	}()
}

// includeLast=true 时同时幂等重放各实例最近结果，防半开连接丢包。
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

func (a *Agent) SetPackageCache(c *PackageCache) { a.packages = c }

// 仅串行化防火墙检查、ContainerStart 与故障隔离；拉镜像与建容器不持门，防阻塞隔离。
type EnsureGate struct {
	mu    sync.Mutex
	check func(context.Context) error
}

func NewEnsureGate(check func(context.Context) error) *EnsureGate { return &EnsureGate{check: check} }

func (a *Agent) SetEgress(w *EgressWriter) { a.egress = w }

func (a *Agent) SetEnsureGuard(guard func(context.Context) error) {
	a.ensureGate = NewEnsureGate(guard)
}

func (a *Agent) SetEnsureGate(gate *EnsureGate) { a.ensureGate = gate }

func (g *EnsureGate) Exclusive(run func() error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return run()
}

// 耗时调和前快速拒绝不健康防火墙；实际启动前仍须在 Run 回调内二次检查。
func (g *EnsureGate) Check(ctx context.Context) error {
	if g.check == nil {
		return nil
	}
	if err := g.check(ctx); err != nil {
		return fmt.Errorf("%w: verify before starting instance: %v", ErrHostFirewallUnhealthy, err)
	}
	return nil
}

func (g *EnsureGate) Run(ctx context.Context, run func() error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.Check(ctx); err != nil {
		return err
	}
	return run()
}

func (a *Agent) SetFirewallHealth(snapshot func() FirewallHealth) { a.firewallHealth = snapshot }

func (a *Agent) applyEgress(ctx context.Context, p *tunnelv1.EgressPolicy) {
	if a.egress == nil {
		return
	}
	if err := a.renderEgress(ctx, p, false); err != nil {
		a.logger.Warn("write egress policy", "error", err)
	}
}

// force=true 时即使无客户端也写出，用于清空最后一个构建规则。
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

func New(prov Provider, version string, logger *slog.Logger) *Agent {
	return &Agent{prov: prov, version: version, logger: logger, locks: map[string]*instanceLock{}, ops: newOpTracker()}
}

func (a *Agent) SetSender(s Sender) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sender = s
}

func (a *Agent) Wait() {
	a.wgMu.Lock()
	defer a.wgMu.Unlock()
	a.wg.Wait()
}

func (a *Agent) ReconcileGuard() sync.Locker { return &a.reconcileMu }

// lockInstance 按实例串行化操作并在无人持有时释放锁表项，避免已删实例长期泄漏内存。
func (a *Agent) lockInstance(instanceID string) func() {
	a.mu.Lock()
	if a.locks == nil {
		a.locks = map[string]*instanceLock{}
	}
	l, ok := a.locks[instanceID]
	if !ok {
		l = &instanceLock{}
		a.locks[instanceID] = l
	}
	l.refs++
	a.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		a.mu.Lock()
		l.refs--
		if l.refs == 0 && a.locks[instanceID] == l {
			delete(a.locks, instanceID)
		}
		a.mu.Unlock()
	}
}

// 脱离会话取消异步执行：隧道中断不打断在途操作，结果留待重连对账。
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
		packageWait := PrepareOptions{Wait: e.GetAgentPackageWait(), WaitSeconds: e.GetAgentPackageWaitSeconds()}
		spec.AgentPackagesStrict = e.GetAgentPackageStrictImage()
		run = func(ctx context.Context) error {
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
		unlock := a.lockInstance(instanceID)
		defer unlock()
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
				// 同操作已停机重试：已停/缺失幂等回 Ok，瞬态失败回报可重试，仅容器 ID 已替换才报 STALE_STOP。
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
				a.logger.Warn("rejecting retried stop: previously stopped container was replaced",
					"operation_id", opID, "prior_attempt_id", prevOpID, "instance_id", instanceID,
					"stopped_token", prevToken, "live_token", st.RuntimeToken)
				a.reportPreDispatchStopRejection(ctx, instanceID, opID, fenceSeq, provider.CodeStaleStop,
					fmt.Sprintf("container %s stopped by %s was replaced by %s", prevToken, prevOpID, st.RuntimeToken),
					requireDurableStopAck)
				return
			}
			// 先校验 WAL 围栏防淘汰代次误报 STOP_NOT_DISPATCHED；仅运行代次失配且有令牌时核对实机是否被 N-1 替换。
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
					// 非受保护 Stop 在 fence_seq 严格更高时放行（兼容 N-1 复用容器 ID 与跨副本时钟偏差）。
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
			// 在 beginForExecution 落盘前先过宿主防火墙门禁，防止被拦截的 Ensure 污染 WAL 运行代次。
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
			// 含糊错误按实机对账：仅确认停机终态（绑定 ID 须一致）或已缺失才升级 Ok。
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
			// Ensure 失败且容器未运行时清空本次未生效的 LastEnsureOpBase，防止后续回滚重启被误拒（保留 MaxFenceSeq 与 MaxAttemptByOp）。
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
				if res.GetOk() {
					// 落盘失败且内存已回滚：严禁在 RAM/磁盘未同步时回报 Ok:true。
					res.Ok = false
					res.ErrorCode = "STATE_PERSIST_ERROR"
					res.Message = fmt.Sprintf("failed to persist %s result (%s): %v", kind, opID, perr)
				} else if kind == "stop" && isDefinitiveStopRejection(res.GetErrorCode()) {
					// 无法持久撤回磁盘上 PendingStopOpID 时，改报 STATE_PERSIST_ERROR 而非谎报 STALE_STOP/STOP_NOT_DISPATCHED。
					origCode := res.GetErrorCode()
					res.ErrorCode = "STATE_PERSIST_ERROR"
					res.Message = fmt.Sprintf("failed to persist stop rejection (%s): %v", origCode, perr)
				}
			}
		}
		a.reportOperation(ctx, instanceID, res)
	}()
}

// requireDurableCache=true 且落盘失败时降级 STATE_PERSIST_ERROR，防控制面误清 unacked_stop_attempt。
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

// 限制操作收尾读状态耗时，避免持 reconcileMu 读锁拖住对账。
const statusTimeout = 10 * time.Second

// 持 reconcileMu 读锁并用 WithoutCancel 发送 Result+Status，防操作超时丢弃回报。
// 发送前先复核实机状态与 completedStop，防过期 TIMEOUT 写死 PG node_result。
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
	// 待确认 PendingStopOpID 遇 Status 失败或停机过渡态时暂不发错误，留待 Reconcile 升级。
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

func (a *Agent) Reconcile(ctx context.Context) *tunnelv1.ReconcileReport {
	// 在 prov.List 前捕获待重放项：严禁重放 List 期间并发完成的新结果，防止抢在 ReconcileReport 前送达触发假漂移重启。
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
		// 在共享预算内按轮转游标补查未列出的实例：先升级 PendingStopOpID，再对缺失已停实例补发 [stopped_attempt]。
		a.probeMissingStops(recCtx, seen, a.ops.pendingStopInstanceIDs(), &a.pendingStopCursor, r, replayByInst)
		a.probeMissingStops(recCtx, seen, a.ops.confirmedStoppedInstanceIDs(), &a.confirmedStopCursor, r, replayByInst)
	}
	// 重放待送达结果使用父会话 ctx 派生的独立预算，避免前方挂起的状态检查耗尽 recCtx 饿死结果重放。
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

// 失败时由调用方保留状态并重试。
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
	if cpu, mem, err := a.prov.ExternalUsage(ctx); err == nil {
		n.External = &tunnelv1.Resources{CpuMillis: cpu, MemoryBytes: mem}
	} else {
		a.logger.Warn("collect external usage", "error", err)
	}
	return n
}

func (a *Agent) Dial(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
	return a.prov.Dial(ctx, instanceID, port)
}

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
