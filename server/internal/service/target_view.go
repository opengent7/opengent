package service

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 严禁包含沙箱/K8s/SSH 凭据（仅末 4 位）。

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
	Sandbox         *SandboxTargetView
	Pool            bool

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
