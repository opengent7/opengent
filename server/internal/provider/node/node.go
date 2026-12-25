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

type Provider struct {
	nodes tunnel.NodeControl
}

func New(nodes tunnel.NodeControl) *Provider { return &Provider{nodes: nodes} }

func (p *Provider) Ensure(ctx context.Context, r provider.EnsureRequest) error {
	allowCreateData, dataGeneration, dataOwnerOpID := dataProtectionFields(r)
	return p.send(ctx, r.Instance, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: r.AttemptID, InstanceId: r.Instance.ID, TenantId: r.Instance.TenantID, ProjectId: r.Instance.ProjectID, Image: r.Image,
		Limits:                  &tunnelv1.Resources{CpuMillis: r.Resources.CPUMillis, MemoryBytes: r.Resources.MemoryBytes, DiskBytes: r.Resources.DiskBytes},
		SandboxRuntime:          r.SandboxRuntime,
		Env:                     r.Env,
		RegistryAuth:            registryAuthProto(r.RegistryAuth),
		Arch:                    r.Arch,
		AgentPackages:           agentPackagesProto(r.AgentPackages),
		AgentPackageWait:        r.AgentPackageOptions.Wait,
		AgentPackageWaitSeconds: r.AgentPackageOptions.WaitSeconds,
		AgentPackageStrictImage: r.AgentPackageOptions.StrictImage,
		FenceSeq:                r.FenceSeq,
		Ephemeral:               r.Instance.IsEphemeral(),
		InPlaceIdentityRepair:   r.InPlaceIdentityRepair,
		AllowCreateData:         allowCreateData,
		DataGeneration:          dataGeneration,
		DataOwnerOpId:           dataOwnerOpID,
	}}})
}

func dataProtectionFields(r provider.EnsureRequest) (*bool, int32, string) {
	if !r.DataProtection {
		return nil, 0, ""
	}
	allow := r.AllowCreateData
	return &allow, r.DataGeneration, r.DataOwnerOpID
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

func (p *Provider) Delete(ctx context.Context, r provider.DeleteRequest) error {
	if r.KeepData {
		return provider.ErrDataNotProtected
	}
	return p.send(ctx, r.Instance, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Delete{Delete: &tunnelv1.DeleteInstance{
		OperationId: r.AttemptID,
		InstanceId:  r.Instance.ID,
		FenceSeq:    r.FenceSeq,
		TenantId:    r.Instance.TenantID,
		ProjectId:   r.Instance.ProjectID,
	}}})
}

func (p *Provider) Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error) {
	return p.nodes.OpenStream(ctx, inst.NodeID, inst.ID, port)
}

func (p *Provider) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence:    provider.PersistenceDisk,
		Hibernate:      provider.HibernateStop,
		Access:         provider.AccessNodeTunnel,
		Egress:         provider.EgressProxy,
		Isolation:      provider.IsolationL1,
		Hosting:        provider.HostingSelfHosted,
		UserIsolation:  true,
		Nodes:          true,
		Exec:           true,
		CustomImage:    true,
		Ephemeral:      true,
		Fork:           true,
		EgressProfiles: []string{"default", "hermetic"},
	}
}

func (p *Provider) send(ctx context.Context, inst provider.Instance, msg *tunnelv1.ControlMessage) error {
	if err := p.nodes.Send(ctx, inst.NodeID, msg); err != nil {
		return fmt.Errorf("send to node %s: %w", inst.NodeID, err)
	}
	return nil
}
