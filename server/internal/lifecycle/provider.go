package lifecycle

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/node"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// Provider 驱动一个执行目标上的实例（需求文档 §8.1；plan-execution-runtime.md 第 1 节，D-046）。控制器只经它与
// Capabilities 操作目标，不判断目标类型。
//
// Ensure / Stop / Delete 只下发这一次尝试并在受理后返回；执行结果按 AttemptID 异步回报到操作记录（节点经 NodeService
// 写入 node_result），控制器在等待阶段读取，因此控制面重启后操作仍能继续。返回错误表示目标暂时不可达，控制器按重试
// 规则处理。实现必须幂等：同一个 AttemptID 可能被重复下发。API 型实现（K8s 模式 B、沙箱平台）调用平台接口后经同一
// 回报路径写入结果。
type Provider interface {
	Ensure(ctx context.Context, r provider.EnsureRequest) error
	Stop(ctx context.Context, r provider.StopRequest) error
	Delete(ctx context.Context, r provider.DeleteRequest) error
	// Dial 打开到实例端口的连接（节点隧道或实例主动隧道）；ctx 只约束建立过程。
	Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error)
	Capabilities() provider.Capabilities
}

// TargetCapabilities 由能力因目标而异的 Provider 实现（M7-1：sandbox.Router 按目标的驱动与配置回答）。Provider.Capabilities
// 只是目标家族的共同能力；需要按目标判断的地方（用户隔离、机器详情、单次运行上限）用 capabilitiesFor。
type TargetCapabilities interface {
	CapabilitiesFor(ctx context.Context, inst provider.Instance) (provider.Capabilities, error)
}

// StopStateInspector 可选由 Provider 实现，用于只读确认实例在外部平台当前是否已暂停/停止/不存在（D-126）：
// 当自动能力重启已下发过 Stop（op.Attempts > 0）但异步确认丢失且 Runtime 不可达时，
// 仅在 Provider 明确返回 stopped=true && known=true 才走丢失确认恢复路径重发幂等 Stop；
// 未实现、查询失败或状态未知时绝不下发 Stop，也不误写 running。
type StopStateInspector interface {
	IsStopped(ctx context.Context, inst provider.Instance) (stopped, known bool, err error)
}

// RunInspector 可选由 Provider 实现，用于只读读取实例当前运行轮次的平台原生标识（D-126）：
// supported 表示当前目标驱动是否支持运行轮次标识；支持时若查询失败或未读到标识，控制器拒绝派发无围栏的重启 Stop。
type RunInspector interface {
	CurrentRunID(ctx context.Context, inst provider.Instance) (runID string, supported, ok bool, err error)
}

// StopFenceCapability 可选由 Provider 实现，声明底层执行端是否在变更边界按不可变运行代次隔离 Stop（D-126）：
// 返回 false 的沙箱平台（E2B、Daytona、OpenSandbox）在首笔 Stop 未决时绝不叠加第二笔 Stop 与 Ensure。
type StopFenceCapability interface {
	StopGenerationFenced(ctx context.Context, inst provider.Instance) bool
}

var (
	_ Provider            = (*node.Provider)(nil)
	_ Provider            = (*sandbox.Router)(nil)
	_ TargetCapabilities  = (*sandbox.Router)(nil)
	_ StopStateInspector  = (*sandbox.Router)(nil)
	_ RunInspector        = (*sandbox.Router)(nil)
	_ StopFenceCapability = (*sandbox.Router)(nil)
)

const stopStateInspectTimeout = 10 * time.Second

func (c *Controller) providerConfirmStopped(ctx context.Context, inst sqlc.AgentInstance) (stopped, known bool, err error) {
	p := c.providerFor(ctx, inst)
	insp, ok := p.(StopStateInspector)
	if !ok {
		return false, false, nil
	}
	ictx, cancel := context.WithTimeout(ctx, stopStateInspectTimeout)
	defer cancel()
	return insp.IsStopped(ictx, instanceRef(inst))
}

func (c *Controller) providerCurrentRunID(ctx context.Context, inst sqlc.AgentInstance) (runID string, supported, ok bool, err error) {
	p := c.providerFor(ctx, inst)
	insp, has := p.(RunInspector)
	if !has {
		return "", false, false, nil
	}
	ictx, cancel := context.WithTimeout(ctx, stopStateInspectTimeout)
	defer cancel()
	return insp.CurrentRunID(ictx, instanceRef(inst))
}

func (c *Controller) providerStopGenerationFenced(ctx context.Context, inst sqlc.AgentInstance) bool {
	if inst.NodeID.Valid {
		// 升级前已在运行的存量实例缺少 last_ensure_op_id，无法确认容器代次：绝不派发无代次围栏的自动清理 Stop（D-126）。
		if !inst.LastEnsureOpID.Valid || inst.LastEnsureOpID.String == "" {
			return false
		}
		return c.nodeSupportsDurableStopAck(ctx, inst)
	}
	p := c.providerFor(ctx, inst)
	sf, ok := p.(StopFenceCapability)
	if !ok {
		return false
	}
	ictx, cancel := context.WithTimeout(ctx, stopStateInspectTimeout)
	defer cancel()
	return sf.StopGenerationFenced(ictx, instanceRef(inst))
}

func (c *Controller) nodeSupportsDurableStopAck(ctx context.Context, inst sqlc.AgentInstance) bool {
	if !inst.NodeID.Valid || c.o.Store == nil {
		return false
	}
	var supported bool
	err := c.o.Store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		n, qerr := q.GetInstanceNode(ctx, sqlc.GetInstanceNodeParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if qerr != nil {
			return qerr
		}
		supported = n.DurableStopAck
		return nil
	})
	return err == nil && supported
}

// capabilitiesFor 返回实例所在目标的能力：Provider 能按目标回答时用目标的能力；读取目标失败时退回家族能力，并按最严处理
// 用户隔离（UserIsolation=false：不注入租户 / 项目级密钥，模型 Key 只能代换）。
func (c *Controller) capabilitiesFor(ctx context.Context, inst sqlc.AgentInstance) provider.Capabilities {
	p := c.providerFor(ctx, inst)
	tc, ok := p.(TargetCapabilities)
	if !ok || !inst.TargetID.Valid {
		return p.Capabilities()
	}
	caps, err := tc.CapabilitiesFor(ctx, instanceRef(inst))
	if err != nil {
		c.o.Logger.WarnContext(ctx, "load target capabilities; treating user isolation as unavailable", "instance_id", inst.ID,
			"target_id", inst.TargetID.String, "error", err)
		caps = p.Capabilities()
		caps.UserIsolation = false
	}
	return caps
}

// wakeKindFor 返回实例当次唤醒的耗时分组（domain.WakeKind）。按目标回答能力的 Provider 读取目标失败（例如驱动未注册）
// 时返回空串：不能确认唤醒方式的唤醒不作为样本，避免把默认能力误记为 warm。
func (c *Controller) wakeKindFor(ctx context.Context, inst sqlc.AgentInstance) string {
	p := c.providerFor(ctx, inst)
	tc, ok := p.(TargetCapabilities)
	if !ok {
		return domain.WakeKind(p.Capabilities())
	}
	caps, err := tc.CapabilitiesFor(ctx, instanceRef(inst))
	if err != nil {
		return ""
	}
	return domain.WakeKind(caps)
}

// providerFor 返回实例所在目标的 Provider。未配置 Options.ProviderFor 时，所有实例使用 Options.Nodes 包装的节点型实现。
func (c *Controller) providerFor(ctx context.Context, inst sqlc.AgentInstance) Provider {
	if c.o.ProviderFor != nil {
		return c.o.ProviderFor(ctx, inst)
	}
	return c.nodeProvider
}

// placed 报告实例已放置在目标上：有节点的目标看节点，没有节点的目标（沙箱平台）看目标。节点被移除的实例未放置。
func (c *Controller) placed(ctx context.Context, inst sqlc.AgentInstance) bool {
	if inst.NodeID.Valid {
		return true
	}
	return inst.TargetID.Valid && !c.providerFor(ctx, inst).Capabilities().Nodes
}

// instanceRef 是实例在 Provider 中的标识。
func instanceRef(inst sqlc.AgentInstance) provider.Instance {
	return provider.Instance{ID: inst.ID, TenantID: inst.TenantID, ProjectID: inst.ProjectID, NodeID: inst.NodeID.String, TargetID: inst.TargetID.String}
}

// RecordProviderResult 记录 API 型 Provider（沙箱平台，M2 U5）异步执行一次指令的结果：attemptID 是下发时的
// "<操作 ID>.<发送次数>"，只接受当前这一次发送的结果；err 为 nil 表示成功。控制器在等待阶段读取结果，与节点回报相同。
func (c *Controller) RecordProviderResult(ctx context.Context, attemptID string, err error) error {
	opID, attemptText, ok := strings.Cut(attemptID, ".")
	attempt, perr := strconv.ParseInt(attemptText, 10, 32)
	if !ok || perr != nil || !ids.Valid(ids.Operation, opID) {
		return fmt.Errorf("invalid attempt id %q", attemptID)
	}
	result, detail := "ok", ""
	if err != nil {
		result, detail = "error", err.Error()
		if r := []rune(detail); len(r) > 500 {
			detail = string(r[:500])
		}
	}
	return c.o.Store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		_, err := q.RecordOperationProviderResult(ctx, sqlc.RecordOperationProviderResultParams{
			ID: opID, Attempts: int32(attempt), NodeResult: result, NodeError: detail, //nolint:gosec // ParseInt 限定 32 位
		})
		return err
	})
}

// IsStopAttemptActive 查询持久化操作状态，确认 attemptID（"<op_id>.<attempt>"）是否仍是当前活跃的 await_stop 尝试（D-126）：
// 供 sandbox.Router 跨副本 Stop 围栏使用，若其他副本已完成 Stop 并推进至 phaseEnsure 或终态，返回 false 阻止迟到副本停掉已恢复沙箱。
func (c *Controller) IsStopAttemptActive(ctx context.Context, tenantID, attemptID string) (bool, error) {
	if c == nil || c.o.Store == nil || tenantID == "" || attemptID == "" {
		return true, nil
	}
	opID, attemptText, ok := strings.Cut(attemptID, ".")
	attempt, perr := strconv.ParseInt(attemptText, 10, 32)
	if !ok || perr != nil || !ids.Valid(ids.Operation, opID) {
		return false, nil
	}
	var active bool
	err := c.o.Store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var qerr error
		active, qerr = q.IsOperationAwaitStopActive(ctx, sqlc.IsOperationAwaitStopActiveParams{
			TenantID: tenantID,
			ID:       opID,
			Attempts: int32(attempt), //nolint:gosec // ParseInt 限定 32 位
		})
		return qerr
	})
	return active, err
}
