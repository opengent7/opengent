package operator

import (
	"context"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/fields"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	defaultStorageClassAnnotation = "storageclass.kubernetes.io/is-default-class"
	defaultPodListPageSize        = 500
)

var activePodsFieldSelector = fields.AndSelectors(
	fields.OneTermNotEqualSelector("status.phase", string(corev1.PodSucceeded)),
	fields.OneTermNotEqualSelector("status.phase", string(corev1.PodFailed)),
)

type ClusterInfo struct {
	Reader          client.Reader
	ServerVersion   func() (string, error)
	ClusterName     string
	AgentVersion    string
	PodListPageSize int64
	Logger          *slog.Logger

	mu               sync.Mutex
	hasPodSnapshot   bool
	lastPodRequested map[string]*tunnelv1.Resources
	lastPodExternal  map[string]*tunnelv1.Resources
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
	requested, external, podOK := c.podRequests(ctx)
	n.External = &tunnelv1.Resources{}
	var readyArches, allArches []string
	var fallbackKernel string
	for i := range nodes.Items {
		cn := clusterNode(&nodes.Items[i])
		if podOK {
			cn.Requested = requested[cn.GetName()]
		} else if alloc := cn.GetAllocatable(); alloc != nil {
			// 首次分页采集失败且无可用快照时按保守容量上报（满额已占），防调度器高估可用资源。
			cn.Requested = &tunnelv1.Resources{CpuMillis: alloc.GetCpuMillis(), MemoryBytes: alloc.GetMemoryBytes()}
		}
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
			if podOK {
				n.External.CpuMillis += external[cn.GetName()].GetCpuMillis()
				n.External.MemoryBytes += external[cn.GetName()].GetMemoryBytes()
			} else {
				n.External.CpuMillis += cn.GetAllocatable().GetCpuMillis()
				n.External.MemoryBytes += cn.GetAllocatable().GetMemoryBytes()
			}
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

func (c *ClusterInfo) podListPageSize() int64 {
	if c.PodListPageSize > 0 {
		return c.PodListPageSize
	}
	return defaultPodListPageSize
}

func (c *ClusterInfo) podRequests(ctx context.Context) (requested, external map[string]*tunnelv1.Resources, ok bool) {
	// 优先按 status.phase 过滤终态 Pod 并分页拉取，削减大集群 kube-apiserver 单次全量 LIST 内存峰值。
	// 任一页失败绝不返回半截累加值，改用最后一次完整快照或由调用方保守降级。
	useFieldSelector := true
	retriedExpired := false
	pageSize := c.podListPageSize()
	for {
		requested, external = map[string]*tunnelv1.Resources{}, map[string]*tunnelv1.Resources{}
		cont := ""
		retry := false
		for {
			opts := []client.ListOption{client.Limit(pageSize)}
			if cont != "" {
				opts = append(opts, client.Continue(cont))
			}
			if useFieldSelector {
				opts = append(opts, client.MatchingFieldsSelector{Selector: activePodsFieldSelector})
			}
			pods := &corev1.PodList{}
			if err := c.Reader.List(ctx, pods, opts...); err != nil {
				if useFieldSelector && cont == "" && isUnsupportedFieldSelectorError(err) {
					// 兼容不支持 != 字段选择器的替身客户端或代理，降级为无过滤分页 LIST。
					useFieldSelector = false
					retry = true
					break
				}
				if cont != "" && (apierrors.IsResourceExpired(err) || apierrors.IsGone(err)) && !retriedExpired {
					retriedExpired = true
					retry = true
					break
				}
				c.Logger.WarnContext(ctx, "list pods", "error", err)
				return c.lastPodRequestsSnapshot()
			}
			accumulatePodRequests(pods.Items, requested, external)
			if pods.Continue == "" {
				c.savePodRequestsSnapshot(requested, external)
				return requested, external, true
			}
			cont = pods.Continue
		}
		if !retry {
			return c.lastPodRequestsSnapshot()
		}
	}
}

func (c *ClusterInfo) savePodRequestsSnapshot(requested, external map[string]*tunnelv1.Resources) {
	c.mu.Lock()
	c.lastPodRequested = cloneResourcesMap(requested)
	c.lastPodExternal = cloneResourcesMap(external)
	c.hasPodSnapshot = true
	c.mu.Unlock()
}

func (c *ClusterInfo) lastPodRequestsSnapshot() (requested, external map[string]*tunnelv1.Resources, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasPodSnapshot {
		return nil, nil, false
	}
	return cloneResourcesMap(c.lastPodRequested), cloneResourcesMap(c.lastPodExternal), true
}

func cloneResourcesMap(src map[string]*tunnelv1.Resources) map[string]*tunnelv1.Resources {
	dst := make(map[string]*tunnelv1.Resources, len(src))
	for k, v := range src {
		if v == nil {
			continue
		}
		dst[k] = &tunnelv1.Resources{
			CpuMillis:   v.GetCpuMillis(),
			MemoryBytes: v.GetMemoryBytes(),
		}
	}
	return dst
}

func isUnsupportedFieldSelectorError(err error) bool {
	if err == nil {
		return false
	}
	if apierrors.IsBadRequest(err) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "field selector") || strings.Contains(msg, "no index with name")
}

func accumulatePodRequests(items []corev1.Pod, requested, external map[string]*tunnelv1.Resources) {
	add := func(m map[string]*tunnelv1.Resources, node string, cpu, mem int64) {
		if m[node] == nil {
			m[node] = &tunnelv1.Resources{}
		}
		m[node].CpuMillis += cpu
		m[node].MemoryBytes += mem
	}
	for i := range items {
		p := &items[i]
		if p.Spec.NodeName == "" || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		cpu, mem := podRequest(p)
		add(requested, p.Spec.NodeName, cpu, mem)
		if p.Labels[k8s.LabelManagedBy] != k8s.ManagedBy || p.Labels[k8s.LabelInstance] == "" {
			add(external, p.Spec.NodeName, cpu, mem)
		}
	}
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
