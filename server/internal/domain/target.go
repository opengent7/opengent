package domain

import (
	"errors"
	"time"
)

// NodeOfflineGrace 是节点断线后保持 Ready 的宽限期（需求文档 §7.5 node_offline_grace，默认 2 分钟）。
// 期间实例保持原状态，不触发重建。
const NodeOfflineGrace = 2 * time.Minute

// 节点与目标状态（按心跳计算，不存储）。
const (
	NodePending  = "pending"   // 已注册，尚未连上隧道
	NodeReady    = "ready"     // 宽限期内有心跳
	NodeNotReady = "not_ready" // 超过宽限期没有心跳
)

// 目标与节点规则错误。
var (
	ErrUnsupportedTargetType = errors.New("only docker and kubernetes targets are supported in this release")
	ErrInvalidSandboxLevel   = errors.New("sandbox level must be standard, gvisor or kata")
	ErrInvalidVisibility     = errors.New("visibility must be tenant or projects; projects requires at least one project")
	ErrTargetHasNodes        = errors.New("remove all nodes before deleting the target")
)

// ValidateTargetType 校验目标类型：Docker 与 K8s / K3s（M2 K2，模式 A 由 Operator 接入）；SSH 在 M4。
func ValidateTargetType(t string) error {
	switch t {
	case "docker", "kubernetes":
		return nil
	}
	return ErrUnsupportedTargetType
}

// ValidateSandboxLevel 校验沙箱等级（需求文档 §8.6.2）。
func ValidateSandboxLevel(l string) error {
	switch l {
	case "standard", "gvisor", "kata":
		return nil
	}
	return ErrInvalidSandboxLevel
}

// ValidateVisibility 校验可见范围：tenant 表示租户共享；projects 必须指定至少一个项目。
func ValidateVisibility(mode string, projectIDs []string) error {
	switch {
	case mode == "tenant":
		return nil
	case mode == "projects" && len(projectIDs) > 0 && len(projectIDs) <= 200:
		return nil
	}
	return ErrInvalidVisibility
}

// NodeStatus 按最后心跳时间计算节点状态。
func NodeStatus(lastHeartbeat *time.Time, now time.Time) string {
	switch {
	case lastHeartbeat == nil:
		return NodePending
	case now.Sub(*lastHeartbeat) <= NodeOfflineGrace:
		return NodeReady
	}
	return NodeNotReady
}

// 目标状态。
const (
	TargetPending  = "pending"   // 还没有节点注册
	TargetReady    = "ready"     // 至少一个 Ready 且未封锁的节点（可调度）
	TargetNotReady = "not_ready" // 有节点，但没有可调度的
)

// NodeView 是计算目标状态所需的节点信息。
type NodeView struct {
	Status   string
	Cordoned bool
}

// TargetStatus 由节点汇总目标状态。
func TargetStatus(nodes []NodeView) string {
	if len(nodes) == 0 {
		return TargetPending
	}
	for _, n := range nodes {
		if n.Status == NodeReady && !n.Cordoned {
			return TargetReady
		}
	}
	return TargetNotReady
}

// APITargetStatus 叠加模式 B 的凭据健康（需求文档 §8.3.1；M2 B3）：凭据失效时控制面无法调和，节点（隧道组件）仍在线也显示
// NotReady 且不调度；已运行的实例不受影响。
func APITargetStatus(nodesStatus string, credentialHealthy bool) string {
	if !credentialHealthy && nodesStatus == TargetReady {
		return TargetNotReady
	}
	return nodesStatus
}
