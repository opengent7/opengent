package lifecycle

import (
	"encoding/json"

	"github.com/opengent7/opengent/server/internal/domain"
)

// nodeResources 是节点行中 capacity、external 等资源列的 JSON。
type nodeResources struct {
	CPUMillis   int64 `json:"cpu_millis"`
	MemoryBytes int64 `json:"memory_bytes"`
}

// clusterMembersFree 返回 K8s / K3s 集群节点行中各就绪成员节点的剩余资源（可分配减去已有 Pod 的请求）；Docker 节点
// 没有成员，返回 nil。
func clusterMembersFree(cluster []byte) []domain.Resources {
	var info struct {
		Nodes []struct {
			Ready       bool          `json:"ready"`
			Allocatable nodeResources `json:"allocatable"`
			Requested   nodeResources `json:"requested"`
		} `json:"nodes"`
	}
	if json.Unmarshal(cluster, &info) != nil || len(info.Nodes) == 0 {
		return nil
	}
	out := make([]domain.Resources, 0, len(info.Nodes))
	for _, n := range info.Nodes {
		if n.Ready {
			out = append(out, domain.Resources{
				CPUMillis:   n.Allocatable.CPUMillis - n.Requested.CPUMillis,
				MemoryBytes: n.Allocatable.MemoryBytes - n.Requested.MemoryBytes,
			})
		}
	}
	if len(out) == 0 {
		// 没有就绪成员时集群容量为 0，由总量检查拒绝；空切片会被当作"无成员"而跳过单节点检查。
		return []domain.Resources{{}}
	}
	return out
}
