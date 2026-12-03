package lifecycle

import (
	"encoding/json"
	"slices"

	"github.com/opengent7/opengent/server/internal/domain"
)

// nodeResources 是节点行中 capacity、external 等资源列的 JSON。
type nodeResources struct {
	CPUMillis   int64 `json:"cpu_millis"`
	MemoryBytes int64 `json:"memory_bytes"`
}

type clusterSnapshotJSON struct {
	NodesTruncated *bool     `json:"nodes_truncated"`
	NodeCount      *int      `json:"node_count"`
	ReadyArches    *[]string `json:"ready_arches"`
	Nodes          []struct {
		Ready       bool          `json:"ready"`
		Arch        string        `json:"arch"`
		Allocatable nodeResources `json:"allocatable"`
		Requested   nodeResources `json:"requested"`
	} `json:"nodes"`
}

func (c clusterSnapshotJSON) hasMemberSnapshot() bool {
	if len(c.Nodes) > 0 {
		return true
	}
	if c.NodeCount != nil && *c.NodeCount > 0 {
		return true
	}
	if c.ReadyArches != nil && len(*c.ReadyArches) > 0 {
		return true
	}
	return c.NodesTruncated != nil && *c.NodesTruncated
}

func (c clusterSnapshotJSON) isTruncated() bool {
	return (c.NodesTruncated != nil && *c.NodesTruncated) || (c.NodesTruncated == nil && len(c.Nodes) >= 500)
}

// NodeArchesKnown 返回节点（或 K8s / K3s 集群就绪成员节点）支持的架构集合，以及该集合是否完整可信。
// 当旧记录因超过 500 节点被截断且尚未带有截断前汇总的 ready_arches 时，complete 返回 false，避免滚动升级期间误排除第 501+ 个成员的架构。
func NodeArchesKnown(nodeArch string, cluster []byte) (arches []string, complete bool) {
	var info clusterSnapshotJSON
	if json.Unmarshal(cluster, &info) != nil || !info.hasMemberSnapshot() {
		return domain.SplitArches(nodeArch), true
	}
	if info.ReadyArches != nil {
		out := make([]string, 0, len(*info.ReadyArches))
		for _, a := range *info.ReadyArches {
			for _, part := range domain.SplitArches(a) {
				if !slices.Contains(out, part) {
					out = append(out, part)
				}
			}
		}
		return out, true
	}
	readyNodes := 0
	var ready []string
	for _, n := range info.Nodes {
		if !n.Ready {
			continue
		}
		readyNodes++
		for _, a := range domain.SplitArches(n.Arch) {
			if !slices.Contains(ready, a) {
				ready = append(ready, a)
			}
		}
	}
	if !info.isTruncated() {
		if readyNodes == 0 {
			return nil, true
		}
		if len(ready) == 0 {
			return domain.SplitArches(nodeArch), true
		}
		return ready, true
	}
	out := ready
	for _, a := range domain.SplitArches(nodeArch) {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out, false
}

// NodeArches 返回节点（或 K8s / K3s 集群各就绪成员节点）已知支持的架构集合。
func NodeArches(nodeArch string, cluster []byte) []string {
	arches, _ := NodeArchesKnown(nodeArch, cluster)
	return arches
}

// CandidateArches 返回镜像选择与构建派发可用的节点架构集合：快照完整时返回实际就绪架构；
// 旧版超过 500 节点的截断快照缺少 ready_arches 时，保留已确认架构并补齐平台支持的架构，避免漏掉第 501+ 个成员。
func CandidateArches(nodeArch string, cluster []byte) []string {
	arches, complete := NodeArchesKnown(nodeArch, cluster)
	if !complete {
		for _, a := range domain.AllInstanceArches() {
			if !slices.Contains(arches, a) {
				arches = append(arches, a)
			}
		}
	}
	return arches
}

// clusterScheduleFilter 返回节点候选的单成员剩余容量切片（Docker / SSH 或截断大集群为 nil）及节点是否支持运行 imageArch。
// 混合架构 K8s 集群按目标镜像架构筛选就绪成员节点，既不会因首个成员架构不同误拒整个集群，也不会拿异构成员的空闲容量充抵。
func clusterScheduleFilter(nodeArch string, cluster []byte, imageArch string) ([]domain.Resources, bool) {
	var info clusterSnapshotJSON
	if json.Unmarshal(cluster, &info) != nil || !info.hasMemberSnapshot() {
		return nil, domain.NodeSupportsArch(nodeArch, imageArch)
	}
	if info.isTruncated() {
		if imageArch == "" {
			return nil, true
		}
		arches, complete := NodeArchesKnown(nodeArch, cluster)
		if !complete {
			return nil, true
		}
		return nil, slices.Contains(arches, imageArch)
	}
	out := make([]domain.Resources, 0, len(info.Nodes))
	for _, n := range info.Nodes {
		if !n.Ready {
			continue
		}
		if imageArch != "" && n.Arch != "" && !domain.NodeSupportsArch(n.Arch, imageArch) {
			continue
		}
		out = append(out, domain.Resources{
			CPUMillis:   n.Allocatable.CPUMillis - n.Requested.CPUMillis,
			MemoryBytes: n.Allocatable.MemoryBytes - n.Requested.MemoryBytes,
		})
	}
	if len(out) == 0 {
		// 没有满足架构要求的就绪成员时单节点剩余容量为 0，由 Fits / Ready 拒绝；空切片会被当作"无成员"而跳过单节点检查。
		return []domain.Resources{{}}, imageArch == ""
	}
	return out, true
}

// ClusterBuilderMembers 返回非截断 K8s / K3s 集群快照中的就绪成员节点可分配容量与架构，供构建机单节点容量校验使用。
func ClusterBuilderMembers(cluster []byte) []domain.BuilderMember {
	var info clusterSnapshotJSON
	if json.Unmarshal(cluster, &info) != nil || len(info.Nodes) == 0 || info.isTruncated() {
		return nil
	}
	out := make([]domain.BuilderMember, 0, len(info.Nodes))
	for _, n := range info.Nodes {
		if !n.Ready {
			continue
		}
		out = append(out, domain.BuilderMember{
			Arch: n.Arch, CPUMillis: n.Allocatable.CPUMillis, MemoryBytes: n.Allocatable.MemoryBytes,
		})
	}
	return out
}

// clusterMembersFree 返回 K8s / K3s 集群节点行中各就绪成员节点的剩余资源（可分配减去已有 Pod 的请求）；Docker 节点
// 没有成员，返回 nil。
func clusterMembersFree(cluster []byte) []domain.Resources {
	members, _ := clusterScheduleFilter("", cluster, "")
	return members
}
