package service

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 本文件是机器（执行目标）返回给 HTTP 层的视图（AGENTS.md §3.2：handler 不依赖 store 的行类型）。时间为 UTC；可空的值以空字符串
// 或 nil 表示没有。视图不含凭据：沙箱 API Key、K8s 凭据与 SSH 凭据都只留在 store 行中，只给出 API 已返回的末 4 位。

// TargetView 是目标、可见范围、节点与汇总状态。
type TargetView struct {
	ID              string
	Name            string
	Type            string
	AccessMode      string
	Visibility      string
	MinSandboxLevel string
	Labels          map[string]string
	Role            string
	BuildEnabled    bool
	CreatedAt       time.Time
	ProjectIDs      []string
	Nodes           []NodeInfo
	Status          string
	// Sandbox 是沙箱平台目标的配置摘要（其他类型为 nil）。
	Sandbox *SandboxTargetView
	// Pool 表示平台资源池的机器（M6 R）。
	Pool bool

	// row 是原始行，供 service 内部继续使用（租户、配置等），不暴露给 handler。
	row sqlc.ExecutionTarget
}

func newTargetView(t sqlc.ExecutionTarget) (*TargetView, error) {
	labels := map[string]string{}
	if err := json.Unmarshal(t.Labels, &labels); err != nil {
		return nil, fmt.Errorf("decode labels of %s: %w", t.ID, err)
	}
	return &TargetView{
		ID: t.ID, Name: t.Name, Type: t.Type, AccessMode: t.AccessMode, Visibility: t.Visibility,
		MinSandboxLevel: t.MinSandboxLevel, Labels: labels, Role: t.Role, BuildEnabled: t.BuildEnabled,
		CreatedAt: t.CreatedAt.Time.UTC(), ProjectIDs: []string{}, row: t,
	}, nil
}

// NodeInfo 是节点及其按心跳计算的状态。Capacity、Used、External 与 Cluster 是节点上报的 JSON（字段与 openapi.yaml 的
// NodeResources / ClusterInfo 一致；Docker 节点的 Cluster 为 {}）。
type NodeInfo struct {
	ID               string
	Hostname         string
	Status           string
	AgentVersion     string
	OS               string
	Arch             string
	Kernel           string
	FormFactor       string
	KVM              bool
	SandboxRuntimes  []string
	CgroupVersion    string
	Capacity         json.RawMessage
	Used             json.RawMessage
	External         json.RawMessage
	Cluster          json.RawMessage
	RunningInstances int32
	Cordoned         bool
	Draining         bool
	FirewallHealthy  bool
	FirewallStatus   string
	LastHeartbeatAt  *time.Time
	CreatedAt        time.Time
}

func newNodeInfo(n sqlc.TargetNode, status string) NodeInfo {
	return NodeInfo{
		ID: n.ID, Hostname: n.Hostname, Status: status, AgentVersion: n.AgentVersion, OS: n.Os, Arch: n.Arch,
		Kernel: n.Kernel, FormFactor: n.FormFactor, KVM: n.Kvm, SandboxRuntimes: n.SandboxRuntimes,
		CgroupVersion: n.CgroupVersion, Capacity: n.Capacity, Used: n.Used, External: n.External, Cluster: n.Cluster,
		RunningInstances: n.RunningInstances, Cordoned: n.Cordoned, Draining: n.Draining,
		FirewallHealthy: n.FirewallHealthy, FirewallStatus: n.FirewallStatus,
		LastHeartbeatAt: utcTimePtr(n.LastHeartbeatAt), CreatedAt: n.CreatedAt.Time.UTC(),
	}
}

// SandboxTemplateView 是沙箱目标上的一个模板构建记录。
type SandboxTemplateView struct {
	Name      string
	Image     string
	CPUCount  int32
	MemoryMB  int32
	Status    string
	Error     string
	UpdatedAt time.Time
}

func newSandboxTemplateViews(rows []sqlc.SandboxTemplate) []SandboxTemplateView {
	out := make([]SandboxTemplateView, 0, len(rows))
	for _, r := range rows {
		out = append(out, SandboxTemplateView{
			Name: r.Name, Image: r.Image, CPUCount: r.CpuCount, MemoryMB: r.MemoryMb, Status: r.Status, Error: r.Error,
			UpdatedAt: r.UpdatedAt.Time.UTC(),
		})
	}
	return out
}

// SSHInstallView 是经 SSH 代为安装 Node Agent 的记录（不含凭据）。
type SSHInstallView struct {
	ID                 string
	TargetID           string
	Host               string
	Port               int32
	Username           string
	AuthMethod         string
	Status             string
	HostKeyFingerprint string
	KeepCredential     bool
	Error              string
	Output             string
	CreatedAt          time.Time
	FinishedAt         *time.Time
}

func newSSHInstallView(r sqlc.TargetSshInstall) SSHInstallView {
	return SSHInstallView{
		ID: r.ID, TargetID: r.TargetID, Host: r.Host, Port: r.Port, Username: r.Username, AuthMethod: r.AuthMethod,
		Status: r.Status, HostKeyFingerprint: r.HostKeyFingerprint, KeepCredential: r.KeepCredential, Error: r.Error,
		Output: r.Output, CreatedAt: r.CreatedAt.Time.UTC(), FinishedAt: utcTimePtr(r.FinishedAt),
	}
}
