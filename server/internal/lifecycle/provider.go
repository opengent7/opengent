package lifecycle

import (
	"context"
	"net"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/node"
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

var _ Provider = (*node.Provider)(nil)

// providerFor 返回实例所在目标的 Provider。未配置 Options.ProviderFor 时，所有实例使用 Options.Nodes 包装的节点型实现。
func (c *Controller) providerFor(inst sqlc.AgentInstance) Provider {
	if c.o.ProviderFor != nil {
		return c.o.ProviderFor(inst)
	}
	return c.nodeProvider
}

// instanceRef 是实例在 Provider 中的标识。
func instanceRef(inst sqlc.AgentInstance) provider.Instance {
	return provider.Instance{ID: inst.ID, TenantID: inst.TenantID, ProjectID: inst.ProjectID, NodeID: inst.NodeID.String}
}
