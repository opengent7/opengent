package operator

import (
	"context"
	"log/slog"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	storagev1 "k8s.io/api/storage/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const defaultStorageClassAnnotation = "storageclass.kubernetes.io/is-default-class"

type ClusterInfo struct {
	Reader        client.Reader
	ServerVersion func() (string, error)
	ClusterName   string
	AgentVersion  string
	Logger        *slog.Logger
}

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
	requested, external := c.podRequests(ctx)
	n.External = &tunnelv1.Resources{}
	var readyArches, allArches []string
	var fallbackKernel string
	for i := range nodes.Items {
		cn := clusterNode(&nodes.Items[i])
		cn.Requested = requested[cn.GetName()]
		n.Cluster.Nodes = append(n.Cluster.Nodes, cn)
		if arch := cn.GetArch(); arch != "" && !slices.Contains(allArches, arch) {
			allArches = append(allArches, arch)
		}
		if fallbackKernel == "" && cn.GetKernel() != "" {
			fallbackKernel = cn.GetKernel()
		}
		if cn.GetReady() {
			n.Capacity.CpuMillis += cn.GetAllocatable().GetCpuMillis()
			n.Capacity.MemoryBytes += cn.GetAllocatable().GetMemoryBytes()
			n.External.CpuMillis += external[cn.GetName()].GetCpuMillis()
			n.External.MemoryBytes += external[cn.GetName()].GetMemoryBytes()
			if arch := cn.GetArch(); arch != "" && !slices.Contains(readyArches, arch) {
				readyArches = append(readyArches, arch)
			}
			if n.Kernel == "" && cn.GetKernel() != "" {
				n.Kernel = cn.GetKernel()
			}
		}
	}
	arches := readyArches
	if len(arches) == 0 {
		arches = allArches
	}
	slices.Sort(arches)
	n.Arch = strings.Join(arches, ",")
	if n.Kernel == "" {
		n.Kernel = fallbackKernel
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
	// 调度统一识别 kata-runtime，集群仅有 kata-qemu 等 handler 时补报并在建实例时映射。
	if !seen["kata-runtime"] && domain.PreferredKataHandler(n.SandboxRuntimes) != "" {
		n.SandboxRuntimes = append(n.SandboxRuntimes, "kata-runtime")
	}
	sort.Strings(n.SandboxRuntimes[1:])
	return n
}

func (c *ClusterInfo) podRequests(ctx context.Context) (requested, external map[string]*tunnelv1.Resources) {
	requested, external = map[string]*tunnelv1.Resources{}, map[string]*tunnelv1.Resources{}
	pods := &corev1.PodList{}
	if err := c.Reader.List(ctx, pods); err != nil {
		c.Logger.WarnContext(ctx, "list pods", "error", err)
		return requested, external
	}
	add := func(m map[string]*tunnelv1.Resources, node string, cpu, mem int64) {
		if m[node] == nil {
			m[node] = &tunnelv1.Resources{}
		}
		m[node].CpuMillis += cpu
		m[node].MemoryBytes += mem
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.Spec.NodeName == "" || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		cpu, mem := podRequest(p)
		add(requested, p.Spec.NodeName, cpu, mem)
		if p.Labels[k8s.LabelManagedBy] != k8s.ManagedBy || p.Labels[k8s.LabelInstance] == "" {
			add(external, p.Spec.NodeName, cpu, mem)
		}
	}
	return requested, external
}

// 按 K8s 调度口径：max(容器+边车 init 之和, 普通 init 峰值, Pod 级请求) + RuntimeClass overhead。
func podRequest(p *corev1.Pod) (cpuMillis, memoryBytes int64) {
	var initCPU, initMem int64
	for _, c := range p.Spec.InitContainers {
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			cpuMillis += c.Resources.Requests.Cpu().MilliValue()
			memoryBytes += c.Resources.Requests.Memory().Value()
			continue
		}
		initCPU = max(initCPU, cpuMillis+c.Resources.Requests.Cpu().MilliValue())
		initMem = max(initMem, memoryBytes+c.Resources.Requests.Memory().Value())
	}
	for _, c := range p.Spec.Containers {
		cpuMillis += c.Resources.Requests.Cpu().MilliValue()
		memoryBytes += c.Resources.Requests.Memory().Value()
	}
	cpuMillis, memoryBytes = max(cpuMillis, initCPU), max(memoryBytes, initMem)
	if p.Spec.Resources != nil {
		cpuMillis = max(cpuMillis, p.Spec.Resources.Requests.Cpu().MilliValue())
		memoryBytes = max(memoryBytes, p.Spec.Resources.Requests.Memory().Value())
	}
	cpuMillis += p.Spec.Overhead.Cpu().MilliValue()
	memoryBytes += p.Spec.Overhead.Memory().Value()
	return cpuMillis, memoryBytes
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
