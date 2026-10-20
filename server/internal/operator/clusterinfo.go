package operator

import (
	"context"
	"log/slog"
	"sort"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	storagev1 "k8s.io/api/storage/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/domain"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// defaultStorageClassAnnotation 标记集群默认的 StorageClass。
const defaultStorageClassAnnotation = "storageclass.kubernetes.io/is-default-class"

// ClusterInfo 汇总 Hello 中上报的集群信息（需求文档 §8.7"能力上报"）：集群作为一个节点，容量为各就绪节点可分配
// 资源之和（磁盘由 StorageClass 提供，不计入）；可用的沙箱运行时为 runc 加上各 RuntimeClass 的 handler。
type ClusterInfo struct {
	Reader        client.Reader
	ServerVersion func() (string, error)
	ClusterName   string
	AgentVersion  string
	Logger        *slog.Logger
}

// NodeInfo 读取集群信息；单项读取失败时记录日志并留空，不影响接入。
func (c *ClusterInfo) NodeInfo(ctx context.Context) *tunnelv1.NodeInfo {
	n := &tunnelv1.NodeInfo{
		Hostname: c.ClusterName, AgentVersion: c.AgentVersion, Os: "linux", FormFactor: "kubernetes",
		SandboxRuntimes: []string{"runc"}, Capacity: &tunnelv1.Resources{}, Cluster: &tunnelv1.ClusterInfo{},
	}
	if c.ServerVersion != nil {
		if v, err := c.ServerVersion(); err == nil {
			n.Cluster.Version = v
		} else {
			c.Logger.WarnContext(ctx, "read server version", "error", err)
		}
	}
	nodes := &corev1.NodeList{}
	if err := c.Reader.List(ctx, nodes); err != nil {
		c.Logger.WarnContext(ctx, "list nodes", "error", err)
	}
	for i := range nodes.Items {
		cn := clusterNode(&nodes.Items[i])
		n.Cluster.Nodes = append(n.Cluster.Nodes, cn)
		if cn.GetReady() {
			n.Capacity.CpuMillis += cn.GetAllocatable().GetCpuMillis()
			n.Capacity.MemoryBytes += cn.GetAllocatable().GetMemoryBytes()
		}
		if n.Arch == "" {
			n.Arch, n.Kernel = cn.GetArch(), cn.GetKernel()
		}
	}
	scs := &storagev1.StorageClassList{}
	if err := c.Reader.List(ctx, scs); err != nil {
		c.Logger.WarnContext(ctx, "list storage classes", "error", err)
	}
	for _, sc := range scs.Items {
		n.Cluster.StorageClasses = append(n.Cluster.StorageClasses, &tunnelv1.StorageClass{
			Name: sc.Name, Provisioner: sc.Provisioner, IsDefault: sc.Annotations[defaultStorageClassAnnotation] == "true",
			AllowExpansion: sc.AllowVolumeExpansion != nil && *sc.AllowVolumeExpansion,
		})
	}
	rcs := &nodev1.RuntimeClassList{}
	if err := c.Reader.List(ctx, rcs); err != nil {
		c.Logger.WarnContext(ctx, "list runtime classes", "error", err)
	}
	seen := map[string]bool{"runc": true}
	for _, rc := range rcs.Items {
		n.Cluster.RuntimeClasses = append(n.Cluster.RuntimeClasses, &tunnelv1.RuntimeClass{Name: rc.Name, Handler: rc.Handler})
		if !seen[rc.Handler] {
			seen[rc.Handler] = true
			n.SandboxRuntimes = append(n.SandboxRuntimes, rc.Handler)
		}
	}
	// kata 沙箱等级统一以 kata-runtime 调度（domain.SandboxRuntimeFor）；集群只有 kata-deploy 的 kata-qemu 等 handler
	// 时补上这个名字，创建实例时再映射到实际的 RuntimeClass（k8s.Cluster.runtimeClassFor）。
	if !seen["kata-runtime"] && domain.PreferredKataHandler(n.SandboxRuntimes) != "" {
		n.SandboxRuntimes = append(n.SandboxRuntimes, "kata-runtime")
	}
	sort.Strings(n.SandboxRuntimes[1:])
	return n
}

func clusterNode(node *corev1.Node) *tunnelv1.ClusterNode {
	cn := &tunnelv1.ClusterNode{
		Name: node.Name, Arch: node.Status.NodeInfo.Architecture, OsImage: node.Status.NodeInfo.OSImage,
		Kernel: node.Status.NodeInfo.KernelVersion, ContainerRuntime: node.Status.NodeInfo.ContainerRuntimeVersion,
		Labels: node.Labels,
		Allocatable: &tunnelv1.Resources{
			CpuMillis:   node.Status.Allocatable.Cpu().MilliValue(),
			MemoryBytes: node.Status.Allocatable.Memory().Value(),
			DiskBytes:   node.Status.Allocatable.StorageEphemeral().Value(),
		},
	}
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			cn.Ready = c.Status == corev1.ConditionTrue && !node.Spec.Unschedulable
		}
	}
	return cn
}
