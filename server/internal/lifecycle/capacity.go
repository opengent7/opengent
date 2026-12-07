package lifecycle

import (
	"encoding/json"
	"slices"

	"github.com/opengent7/opengent/server/internal/domain"
)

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

// 旧快照超 500 节点截断且缺 ready_arches 时返回 complete=false，防滚动升级误排除第 501+ 成员架构。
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

func NodeArches(nodeArch string, cluster []byte) []string {
	arches, _ := NodeArchesKnown(nodeArch, cluster)
	return arches
}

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

// 混合架构 K8s 仅按目标镜像架构筛选就绪成员，不以异构成员空闲容量充抵。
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
		// 返回零容量单元素切片而非空切片，否则会被当作“无成员”跳过单节点容量检查。
		return []domain.Resources{{}}, imageArch == ""
	}
	return out, true
}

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

func clusterMembersFree(cluster []byte) []domain.Resources {
	members, _ := clusterScheduleFilter("", cluster, "")
	return members
}
