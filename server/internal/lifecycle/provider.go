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

// Ensure/Stop/Delete 须按 AttemptID 幂等，异步回报写回 operations.node_result。
type Provider interface {
	Ensure(ctx context.Context, r provider.EnsureRequest) error
	Stop(ctx context.Context, r provider.StopRequest) error
	Delete(ctx context.Context, r provider.DeleteRequest) error
	// ctx 仅约束建连过程，不绑定已建立连接的生命周期。
	Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error)
	Capabilities() provider.Capabilities
}

type TargetCapabilities interface {
	CapabilitiesFor(ctx context.Context, inst provider.Instance) (provider.Capabilities, error)
}

// 只读确认外部实例已停；未知或失败绝不下发 Stop 也不误写 running。
type StopStateInspector interface {
	IsStopped(ctx context.Context, inst provider.Instance) (stopped, known bool, err error)
}

// supported 为真但读取失败时拒绝派发无围栏重启 Stop。
type RunInspector interface {
	CurrentRunID(ctx context.Context, inst provider.Instance) (runID string, supported, ok bool, err error)
}

// false 时首笔 Stop 未决前绝不叠加第二笔 Stop/Ensure。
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
		// 存量实例缺少 last_ensure_op_id，无法确认容器代次，拒绝无围栏自动 Stop。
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

// 读目标失败时 fail-closed 将 UserIsolation 置 false（仅允许凭据代换）。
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

func (c *Controller) providerFor(ctx context.Context, inst sqlc.AgentInstance) Provider {
	if c.o.ProviderFor != nil {
		return c.o.ProviderFor(ctx, inst)
	}
	return c.nodeProvider
}

func (c *Controller) placed(ctx context.Context, inst sqlc.AgentInstance) bool {
	if inst.NodeID.Valid {
		return true
	}
	return inst.TargetID.Valid && !c.providerFor(ctx, inst).Capabilities().Nodes
}

func instanceRef(inst sqlc.AgentInstance) provider.Instance {
	return provider.Instance{
		ID:        inst.ID,
		TenantID:  inst.TenantID,
		ProjectID: inst.ProjectID,
		NodeID:    inst.NodeID.String,
		TargetID:  inst.TargetID.String,
		DataClass: inst.DataClass,
	}
}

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
	if err := c.o.Store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		_, err := q.RecordOperationProviderResult(ctx, sqlc.RecordOperationProviderResultParams{
			ID: opID, Attempts: int32(attempt), NodeResult: result, NodeError: detail, //nolint:gosec // ParseInt 限定 32 位
		})
		return err
	}); err != nil {
		return err
	}
	if c.queue != nil {
		go c.queue.WakeOperation(context.WithoutCancel(ctx), opID)
	}
	return nil
}

// 跨副本 Stop 围栏：核对 attemptID 仍为当前 await_stop，防迟到副本停掉已恢复沙箱。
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
