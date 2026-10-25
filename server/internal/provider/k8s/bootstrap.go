package k8s

import (
	"context"
	"fmt"
	"net"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/provider"
)

// 实例的启动引导变量（平台 CA、实例 ID、实例证书的一次性引导令牌等）只写进引导 Secret，不写进 AgentInstance（待确认第
// 199 项）：能读取 agentinstances、不能读取 Secret 的集群用户不能在 Pod 启动前抢先兑换令牌。写入方在写入 AgentInstance
// 之前写入 Secret——模式 A 是 Operator（Cluster.Ensure），模式 B 是控制面（APIBootstrap，隧道组件没有写入任意 Secret 的
// 权限，令牌也不经过它）；调和器只按名字引用 Secret 并补上属主引用。

// WriteBootstrapSecret 确保命名空间存在并写入实例的引导 Secret（模式 B 的控制面使用；模式 A 由 Cluster.Ensure 写入）。
func WriteBootstrapSecret(ctx context.Context, c client.Client, tenantID, projectID, instanceID string, env map[string]string) error {
	ns, err := RenderNamespace(tenantID, projectID, NamespaceQuota{})
	if err != nil {
		return err
	}
	if err := Apply(ctx, c, ns.Namespace); err != nil {
		return fmt.Errorf("apply namespace %s: %w", ns.Namespace.Name, err)
	}
	return applyBootstrapSecret(ctx, c, tenantID, projectID, instanceID, env)
}

func applyBootstrapSecret(ctx context.Context, c client.Client, tenantID, projectID, instanceID string, env map[string]string) error {
	sec, err := RenderBootstrapSecret(tenantID, projectID, instanceID, env)
	if err != nil {
		return err
	}
	if err := ApplyAs(ctx, c, sec, BootstrapFieldOwner); err != nil {
		return fmt.Errorf("apply bootstrap secret %s/%s: %w", sec.Namespace, sec.Name, err)
	}
	return nil
}

// bootstrapWriteTimeout 限制控制面写入引导 Secret（命名空间 + Secret 两次 apply）的时间。
const bootstrapWriteTimeout = 30 * time.Second

// NodeProvider 是 APIBootstrap 包装的节点型 Provider（与 lifecycle.Provider 的方法相同）。
type NodeProvider interface {
	Ensure(ctx context.Context, r provider.EnsureRequest) error
	Stop(ctx context.Context, r provider.StopRequest) error
	Delete(ctx context.Context, r provider.DeleteRequest) error
	Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error)
	Capabilities() provider.Capabilities
}

// APIBootstrap 包装节点型 Provider：实例在模式 B（API 直连）的集群上时，控制面先以平台凭据写入引导 Secret，再经隧道下发
// 不带引导变量的 Ensure；其他目标原样转发。
type APIBootstrap struct {
	NodeProvider
	// Client 返回实例所在目标的 API 客户端；目标不是模式 B 的 K8s 目标时返回 nil。
	Client func(ctx context.Context, tenantID, targetID string) (client.Client, error)
}

// Ensure 实现 lifecycle.Provider。
func (p *APIBootstrap) Ensure(ctx context.Context, r provider.EnsureRequest) error {
	if p.Client != nil && r.Instance.TargetID != "" {
		c, err := p.Client(ctx, r.Instance.TenantID, r.Instance.TargetID)
		if err != nil {
			return fmt.Errorf("kubernetes api client for target %s: %w", r.Instance.TargetID, err)
		}
		if c != nil {
			wctx, cancel := context.WithTimeout(ctx, bootstrapWriteTimeout)
			err := WriteBootstrapSecret(wctx, c, r.Instance.TenantID, r.Instance.ProjectID, r.Instance.ID, r.Env)
			cancel()
			if err != nil {
				return err
			}
			r.Env = nil
		}
	}
	return p.NodeProvider.Ensure(ctx, r)
}
