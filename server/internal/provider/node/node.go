// Package node 是节点型 Provider（需求文档 §8.1；plan-execution-runtime.md 第 1 节）：经隧道向 Node Agent 下发期望状态，
// Node Agent 在节点上执行（Docker 目标由 provider/docker 完成）并通过 NodeService 回报结果。SSH（M4）与 K8s 模式 A 的
// Operator 复用同一套控制消息。
package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// Provider 把实例操作转为发给节点的控制消息。Ensure / Stop / Delete 在消息交给 Gateway 的 NodeControlService 后返回；
// 节点按 AttemptID 回报执行结果。
type Provider struct {
	nodes tunnel.NodeControl
}

// New 创建节点型 Provider。
func New(nodes tunnel.NodeControl) *Provider { return &Provider{nodes: nodes} }

// Ensure 下发 EnsureInstance。
func (p *Provider) Ensure(ctx context.Context, r provider.EnsureRequest) error {
	return p.send(ctx, r.Instance, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: r.AttemptID, InstanceId: r.Instance.ID, TenantId: r.Instance.TenantID, ProjectId: r.Instance.ProjectID, Image: r.Image,
		Limits:         &tunnelv1.Resources{CpuMillis: r.Resources.CPUMillis, MemoryBytes: r.Resources.MemoryBytes, DiskBytes: r.Resources.DiskBytes},
		SandboxRuntime: r.SandboxRuntime,
		Env:            r.Env,
		RegistryAuth:   registryAuthProto(r.RegistryAuth),
		Arch:           r.Arch,
		AgentPackages:  agentPackagesProto(r.AgentPackages),
		// 制品的等待方式与镜像结构检查（第 248、262 项）。
		AgentPackageWait:        r.AgentPackageOptions.Wait,
		AgentPackageWaitSeconds: r.AgentPackageOptions.WaitSeconds,
		AgentPackageStrictImage: r.AgentPackageOptions.StrictImage,
		FenceSeq:                r.FenceSeq,
	}}})
}

func agentPackagesProto(in []provider.AgentPackage) []*tunnelv1.AgentPackage {
	if len(in) == 0 {
		return nil
	}
	out := make([]*tunnelv1.AgentPackage, 0, len(in))
	for _, p := range in {
		m := &tunnelv1.AgentPackage{Agent: p.Agent, Version: p.Version}
		for _, f := range p.Files {
			m.Files = append(m.Files, &tunnelv1.AgentPackageFile{Platform: f.Platform, Sha256: f.SHA256, SizeBytes: f.Size, Url: f.URL})
		}
		out = append(out, m)
	}
	return out
}

func registryAuthProto(a *provider.RegistryAuth) *tunnelv1.RegistryAuth {
	if a == nil {
		return nil
	}
	return &tunnelv1.RegistryAuth{Server: a.Server, Token: a.Token, Username: a.Username, Password: a.Password}
}

// Stop 下发 StopInstance；宽限时间按整秒下发。仅当 Gateway / Hub 通过 ErrExplicitRejection 明确确认未向节点投递时
// 才标记 ErrStopNotDispatched；gRPC 连接在投递后断开产生的普通 Unavailable 或超时保持不确定语义，防止控制器提前重开门闸（D-126）。
func (p *Provider) Stop(ctx context.Context, r provider.StopRequest) error {
	err := p.send(ctx, r.Instance, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId:           r.AttemptID,
		InstanceId:            r.Instance.ID,
		GraceSeconds:          int32(r.Grace / time.Second), //nolint:gosec // 宽限时间由配置与策略限定上限
		ExpectedRunOpId:       r.ExpectedRunID,
		RequireDurableStopAck: r.RequireDurableStopAck,
		FenceSeq:              r.FenceSeq,
	}}})
	if errors.Is(err, tunnel.ErrExplicitRejection) {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
	}
	return err
}

// Delete 下发 DeleteInstance。
func (p *Provider) Delete(ctx context.Context, r provider.DeleteRequest) error {
	if r.KeepData {
		// 节点协议的删除总是连同卷一起删除。
		return provider.ErrDataNotProtected
	}
	return p.send(ctx, r.Instance, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Delete{Delete: &tunnelv1.DeleteInstance{
		OperationId: r.AttemptID, InstanceId: r.Instance.ID, FenceSeq: r.FenceSeq,
	}}})
}

// Dial 经节点隧道打开到实例端口的数据流。
func (p *Provider) Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error) {
	return p.nodes.OpenStream(ctx, inst.NodeID, inst.ID, port)
}

// Capabilities 返回节点型目标（当前为 Docker）的能力：持久卷、停止后冷启动、节点隧道、节点出站代理、L1 加固。
func (p *Provider) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence:   provider.PersistenceDisk,
		Hibernate:     provider.HibernateStop,
		Access:        provider.AccessNodeTunnel,
		Egress:        provider.EgressProxy,
		Isolation:     provider.IsolationL1,
		Hosting:       provider.HostingSelfHosted,
		UserIsolation: true,
		Nodes:         true,
		Exec:          true,
		CustomImage:   true,
	}
}

func (p *Provider) send(ctx context.Context, inst provider.Instance, msg *tunnelv1.ControlMessage) error {
	if err := p.nodes.Send(ctx, inst.NodeID, msg); err != nil {
		return fmt.Errorf("send to node %s: %w", inst.NodeID, err)
	}
	return nil
}
