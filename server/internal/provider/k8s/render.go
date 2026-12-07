// Package k8s 把 OpenGent 实例映射为 Kubernetes 资源（需求文档 §8.3.2；plan-execution-runtime.md 第 3 节）。渲染是纯函数：
// Operator（模式 A）与控制面（模式 B）用同一份结果调和集群，调和代码只负责把它应用到集群并回报状态。
package k8s

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

// 标签与常量。
const (
	// LabelManagedBy 标识资源的管理者，用于缓存筛选和资源归属检查。
	LabelManagedBy = "app.kubernetes.io/managed-by"
	// ManagedBy 是 OpenGent 管理资源使用的标签值。
	ManagedBy = "opengent"
	// LabelInstance 把实例资源关联到平台实例 ID。
	LabelInstance = "opengent.io/instance-id"
	// LabelTenant 标识资源所属的租户。
	LabelTenant = "opengent.io/tenant-id"
	// LabelProject 标识资源所属的项目。
	LabelProject = "opengent.io/project-id"
	// LabelComponent 区分实例、镜像构建与集群组件。
	LabelComponent = "app.kubernetes.io/component"
	// AnnotationBootstrapAttempt 记录最近一次写入引导 Secret 的命令序号（<操作 ID>.<发送次数>），防止迟到的旧尝试覆盖新令牌。
	AnnotationBootstrapAttempt = "opengent.io/attempt-id"
	// AnnotationFenceSeq 记录最近一次写入 AgentInstance / 引导 Secret 的 PostgreSQL 事务单调围栏序号，
	// 供 K8s Operator 在多副本时钟偏差下按因果顺序判定 Ensure / Stop / Delete 先后，无需修改 CRD Schema（D-126）。
	AnnotationFenceSeq = "opengent.io/fence-seq"

	// SystemNamespace 是集群级组件（Operator、隧道、出站代理）所在的命名空间。
	SystemNamespace = "opengent-system"
	// EgressProxyApp 是出站代理 DaemonSet 的 Pod 标签值（app.kubernetes.io/name）。
	EgressProxyApp = "opengent-egress"

	// 出站代理 Pod 实际监听的端口（M2 N1）。实例经 Service opengent-egress 的 53 / 80 / 443 / 3128 访问，Service 映射到
	// 这些非特权端口；NetworkPolicy 按目标 Pod 的端口匹配，因此放行的是这些端口。
	// EgressDNSPort 是出站代理 Pod 的 DNS 监听端口。
	EgressDNSPort = 5353
	// EgressHTTPPort 是出站代理 Pod 的 HTTP 透明入口端口。
	EgressHTTPPort = 8080
	// EgressHTTPSPort 是出站代理 Pod 的 HTTPS 透明入口端口。
	EgressHTTPSPort = 8443
	// EgressConnectPort 是出站代理 Pod 的显式 CONNECT 端口。
	EgressConnectPort = 3128
	// EgressService 是出站代理的 Service（位于 SystemNamespace），实例 Pod 的 DNS 指向它的 ClusterIP。
	EgressService = "opengent-egress"
	// EgressPolicyConfigMap 保存代理读取的策略文件（键 policy.json），由 Operator 写入。
	EgressPolicyConfigMap = "opengent-egress-policy"

	// ForwardPort 是 Runtime Agent 的 mTLS 转发端口。
	ForwardPort = 7443
	// ControlPort 是 Runtime Agent 的 mTLS 控制端口。
	ControlPort = 7444

	agentUID = 10001
)

// NamespaceName 返回租户 + 项目的命名空间名 og-<租户 ULID>-<项目 ULID>（D-047）：去掉类型前缀后共 56 个字符，
// 低于 K8s 名称上限 63；ULID 为小写，符合 DNS-1123。
func NamespaceName(tenantID, projectID string) (string, error) {
	t, err := ulidOf(tenantID, "tnt_")
	if err != nil {
		return "", err
	}
	p, err := ulidOf(projectID, "prj_")
	if err != nil {
		return "", err
	}
	return "og-" + t + "-" + p, nil
}

// InstanceName 返回实例资源的名称 ins-<ULID>（K8s 名称不允许下划线）。
func InstanceName(instanceID string) (string, error) {
	u, err := ulidOf(instanceID, "ins_")
	if err != nil {
		return "", err
	}
	return "ins-" + u, nil
}

func ulidOf(id, prefix string) (string, error) {
	u, ok := strings.CutPrefix(id, prefix)
	if !ok || len(u) != 26 || strings.Trim(u, "0123456789abcdefghijklmnopqrstuvwxyz") != "" {
		return "", fmt.Errorf("invalid id %q: want %s followed by a lowercase ULID", id, prefix)
	}
	return u, nil
}

// BootstrapSecretName 返回实例引导 Secret 的名称 ins-<ULID>-bootstrap。
func BootstrapSecretName(instanceID string) (string, error) {
	name, err := InstanceName(instanceID)
	if err != nil {
		return "", err
	}
	return name + "-bootstrap", nil
}

// Instance 是调和器为一个实例渲染的 K8s 资源（命名空间级资源见 RenderNamespace）。引导 Secret 不在其中：它由写入期望状态的
// 一方在写入 AgentInstance 之前写入（RenderBootstrapSecret），调和器只引用它。
type Instance struct {
	// BootstrapSecret 是 Pod 以 envFrom 引用的引导 Secret 的名称。
	BootstrapSecret string
	PVC             *corev1.PersistentVolumeClaim
	Service         *corev1.Service
	NetworkPolicy   *networkingv1.NetworkPolicy
	StatefulSet     *appsv1.StatefulSet
}

// RenderInstance 把 AgentInstance 渲染为实例资源。资源位于 AgentInstance 的命名空间，名称与它相同。
func RenderInstance(ai *v1alpha1.AgentInstance) (*Instance, error) {
	secretName, err := bootstrapSecretRef(ai.Spec)
	if err != nil {
		return nil, err
	}
	name, err := InstanceName(ai.Spec.InstanceID)
	if err != nil {
		return nil, err
	}
	ns, err := NamespaceName(ai.Spec.TenantID, ai.Spec.ProjectID)
	if err != nil {
		return nil, err
	}
	if ai.Namespace != "" && ai.Namespace != ns {
		return nil, fmt.Errorf("agent instance %s is in namespace %s, want %s", ai.Spec.InstanceID, ai.Namespace, ns)
	}
	s := ai.Spec
	labels := instanceLabels(s)
	selector := map[string]string{LabelInstance: s.InstanceID}
	meta := func(suffix string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name + suffix, Namespace: ns, Labels: maps.Clone(labels)}
	}
	replicas := int32(0)
	if s.Running {
		replicas = 1
	}

	pvc := &corev1.PersistentVolumeClaim{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "PersistentVolumeClaim"},
		ObjectMeta: meta("-home"),
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: *resource.NewQuantity(s.Resources.DiskBytes, resource.BinarySI)},
			},
		},
	}
	if s.StorageClassName != "" {
		pvc.Spec.StorageClassName = &s.StorageClassName
	}

	ports := []corev1.ServicePort{
		{Name: "forward", Port: ForwardPort, TargetPort: intstr.FromInt32(ForwardPort), Protocol: corev1.ProtocolTCP},
		{Name: "control", Port: ControlPort, TargetPort: intstr.FromInt32(ControlPort), Protocol: corev1.ProtocolTCP},
	}
	svc := &corev1.Service{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: meta(""),
		Spec: corev1.ServiceSpec{
			// Headless：Operator / 隧道组件按 Pod 地址访问 Runtime Agent，不暴露 T3 端口。
			ClusterIP: corev1.ClusterIPNone,
			Selector:  selector,
			Ports:     ports,
		},
	}

	np := renderNetworkPolicy(meta(""), selector)
	sts := renderStatefulSet(meta(""), selector, s, replicas, secretName, pvc.Name)
	return &Instance{BootstrapSecret: secretName, PVC: pvc, Service: svc, NetworkPolicy: np, StatefulSet: sts}, nil
}

// bootstrapSecretRef 返回 AgentInstance 引用的引导 Secret。只接受约定的名字：spec 由集群用户可写的自定义资源承载，不能借它
// 把同命名空间的其他 Secret（例如 og-registry）注入实例。CRD 早于 bootstrapSecretName 时该字段被裁剪，为空即约定的名字。
func bootstrapSecretRef(s v1alpha1.AgentInstanceSpec) (string, error) {
	want, err := BootstrapSecretName(s.InstanceID)
	if err != nil {
		return "", err
	}
	if s.BootstrapSecretName != "" && s.BootstrapSecretName != want {
		return "", fmt.Errorf("agent instance %s references bootstrap secret %q, want %q", s.InstanceID, s.BootstrapSecretName, want)
	}
	return want, nil
}

// RenderBootstrapSecret 渲染实例的引导 Secret：启动引导变量（平台 CA、实例 ID、实例证书的一次性引导令牌等），Pod 以
// envFrom 注入。它只出现在 Secret 中，不写进 AgentInstance（待确认第 199 项）。
func RenderBootstrapSecret(tenantID, projectID, instanceID string, env map[string]string) (*corev1.Secret, error) {
	return RenderBootstrapSecretForAttempt(tenantID, projectID, instanceID, "", env)
}

// RenderBootstrapSecretForAttempt 渲染带命令序号注解的实例引导 Secret（序号只写入 metadata.annotations，不写入 Data）。
func RenderBootstrapSecretForAttempt(tenantID, projectID, instanceID, attemptID string, env map[string]string) (*corev1.Secret, error) {
	name, err := BootstrapSecretName(instanceID)
	if err != nil {
		return nil, err
	}
	ns, err := NamespaceName(tenantID, projectID)
	if err != nil {
		return nil, err
	}
	data := make(map[string][]byte, len(env))
	for k, v := range env {
		data[k] = []byte(v)
	}
	var annotations map[string]string
	if attemptID != "" {
		annotations = map[string]string{AnnotationBootstrapAttempt: attemptID}
	}
	return &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: ns, Annotations: annotations,
			Labels: instanceLabels(v1alpha1.AgentInstanceSpec{
				InstanceID: instanceID, TenantID: tenantID, ProjectID: projectID,
			}),
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}, nil
}

func instanceLabels(s v1alpha1.AgentInstanceSpec) map[string]string {
	return map[string]string{
		LabelManagedBy: ManagedBy, LabelComponent: "instance",
		LabelInstance: s.InstanceID, LabelTenant: s.TenantID, LabelProject: s.ProjectID,
	}
}

// renderNetworkPolicy：入站只允许 opengent-system 中的组件访问 Runtime Agent 端口；出站只允许出站代理（DNS、CONNECT、
// HTTP / HTTPS 透明入口，按代理 Pod 实际监听的端口）。同命名空间的其他实例没有放行规则，因此实例之间不能互访（需求文档 §8.6.7）。
func renderNetworkPolicy(meta metav1.ObjectMeta, selector map[string]string) *networkingv1.NetworkPolicy {
	tcp, udp := corev1.ProtocolTCP, corev1.ProtocolUDP
	port := func(p int32, proto *corev1.Protocol) networkingv1.NetworkPolicyPort {
		v := intstr.FromInt32(p)
		return networkingv1.NetworkPolicyPort{Port: &v, Protocol: proto}
	}
	system := &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": SystemNamespace}}
	return &networkingv1.NetworkPolicy{
		TypeMeta:   metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy"},
		ObjectMeta: meta,
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: selector},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{{
				From:  []networkingv1.NetworkPolicyPeer{{NamespaceSelector: system}},
				Ports: []networkingv1.NetworkPolicyPort{port(ForwardPort, &tcp), port(ControlPort, &tcp)},
			}},
			Egress: []networkingv1.NetworkPolicyEgressRule{{
				To: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: system,
					PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": EgressProxyApp}},
				}},
				Ports: []networkingv1.NetworkPolicyPort{
					port(EgressDNSPort, &udp), port(EgressDNSPort, &tcp), port(EgressConnectPort, &tcp),
					port(EgressHTTPPort, &tcp), port(EgressHTTPSPort, &tcp),
				},
			}},
		},
	}
}

// renderStatefulSet 与 Docker 目标的加固一致（plan-execution-runtime 第 2 节）：只保留 og-init 切换用户所需的 SETUID /
// SETGID，禁止提权，只读根文件系统，可写目录为内存卷，持久数据在一个 PVC 中（home 与 workspace 两个子目录）。
func renderStatefulSet(meta metav1.ObjectMeta, selector map[string]string, s v1alpha1.AgentInstanceSpec, replicas int32,
	secretName, pvcName string,
) *appsv1.StatefulSet {
	f, t := false, true
	fsGroup := int64(agentUID)
	grace := int64(s.StopGraceSeconds)
	podLabels := maps.Clone(meta.Labels)
	memory := func(name, limit string) corev1.Volume {
		size := resource.MustParse(limit)
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			Medium: corev1.StorageMediumMemory, SizeLimit: &size,
		}}}
	}
	cpu := *resource.NewMilliQuantity(s.Resources.CPUMillis, resource.DecimalSI)
	mem := *resource.NewQuantity(s.Resources.MemoryBytes, resource.BinarySI)
	container := corev1.Container{
		Name:  "runtime",
		Image: s.Image,
		Ports: []corev1.ContainerPort{
			{Name: "forward", ContainerPort: ForwardPort, Protocol: corev1.ProtocolTCP},
			{Name: "control", ContainerPort: ControlPort, Protocol: corev1.ProtocolTCP},
		},
		EnvFrom: []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: secretName}}}},
		Resources: corev1.ResourceRequirements{
			Limits:   corev1.ResourceList{corev1.ResourceCPU: cpu, corev1.ResourceMemory: mem},
			Requests: corev1.ResourceList{corev1.ResourceCPU: cpu, corev1.ResourceMemory: mem},
		},
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: &f,
			ReadOnlyRootFilesystem:   &t,
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
				Add:  []corev1.Capability{"SETUID", "SETGID"},
			},
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "home", MountPath: "/home/agent", SubPath: "home"},
			{Name: "home", MountPath: "/workspace", SubPath: "workspace"},
			{Name: "tmp", MountPath: "/tmp"},
			{Name: "run", MountPath: "/run"},
			{Name: "runtime-state", MountPath: "/var/lib/opengent-runtime"},
			{Name: "secrets", MountPath: "/run/opengent/secrets"},
		},
	}
	pod := corev1.PodSpec{
		Containers:                    []corev1.Container{container},
		AutomountServiceAccountToken:  &f,
		EnableServiceLinks:            &f,
		TerminationGracePeriodSeconds: &grace,
		Hostname:                      meta.Name,
		SecurityContext: &corev1.PodSecurityContext{
			// 卷归 agent 组所有，og-init 以 agent / og-runtime 身份写入家目录与密钥目录。
			FSGroup:        &fsGroup,
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		Volumes: []corev1.Volume{
			{Name: "home", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName}}},
			memory("tmp", "1Gi"), memory("run", "64Mi"), memory("runtime-state", "16Mi"), memory("secrets", "4Mi"),
		},
		NodeSelector: maps.Clone(s.NodeSelector),
	}
	if s.RuntimeClassName != "" {
		pod.RuntimeClassName = &s.RuntimeClassName
	}
	if s.ImagePullSecret != "" {
		pod.ImagePullSecrets = []corev1.LocalObjectReference{{Name: s.ImagePullSecret}}
	}
	if s.EgressProxy != "" {
		// DNS 直接指向出站代理：只为允许的域名应答，应答地址是代理自身（需求文档 §8.6.7）。
		pod.DNSPolicy = corev1.DNSNone
		pod.DNSConfig = &corev1.PodDNSConfig{Nameservers: []string{s.EgressProxy}, Options: []corev1.PodDNSConfigOption{{Name: "ndots", Value: ptr("1")}}}
		// 显式代理地址供 Runtime Agent 上传 / 下载快照与 SSH 等使用（与 Docker 目标一致，D-027）。
		pod.Containers[0].Env = append(pod.Containers[0].Env, corev1.EnvVar{
			Name: "OPENGENT_EGRESS_PROXY", Value: "http://" + net.JoinHostPort(s.EgressProxy, strconv.Itoa(EgressConnectPort)),
		})
	}
	return &appsv1.StatefulSet{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "StatefulSet"},
		ObjectMeta: meta,
		Spec: appsv1.StatefulSetSpec{
			Replicas:            &replicas,
			ServiceName:         meta.Name,
			PodManagementPolicy: appsv1.ParallelPodManagement,
			Selector:            &metav1.LabelSelector{MatchLabels: selector},
			Template:            corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: podLabels}, Spec: pod},
		},
	}
}

func ptr[T any](v T) *T { return &v }

// NamespaceQuota 是项目配额映射到命名空间的集群侧兜底（控制面仍按租户、项目、成员三级校验）。零值表示不限制该项。
type NamespaceQuota struct {
	Instances   int64
	CPUMillis   int64
	MemoryBytes int64
	DiskBytes   int64
}

// Namespace 是租户 + 项目命名空间的资源。
type Namespace struct {
	Namespace     *corev1.Namespace
	ResourceQuota *corev1.ResourceQuota
}

// RenderNamespace 渲染租户 + 项目的命名空间与 ResourceQuota。Pod Security 标签要求 baseline（og-init 需要 SETUID /
// SETGID，不满足 restricted）。
func RenderNamespace(tenantID, projectID string, q NamespaceQuota) (*Namespace, error) {
	name, err := NamespaceName(tenantID, projectID)
	if err != nil {
		return nil, err
	}
	labels := map[string]string{
		LabelManagedBy: ManagedBy, LabelTenant: tenantID, LabelProject: projectID,
		"pod-security.kubernetes.io/enforce": "baseline",
	}
	ns := &corev1.Namespace{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
	}
	hard := corev1.ResourceList{}
	if q.Instances > 0 {
		hard["count/statefulsets.apps"] = *resource.NewQuantity(q.Instances, resource.DecimalSI)
	}
	if q.CPUMillis > 0 {
		hard[corev1.ResourceLimitsCPU] = *resource.NewMilliQuantity(q.CPUMillis, resource.DecimalSI)
	}
	if q.MemoryBytes > 0 {
		hard[corev1.ResourceLimitsMemory] = *resource.NewQuantity(q.MemoryBytes, resource.BinarySI)
	}
	if q.DiskBytes > 0 {
		hard[corev1.ResourceRequestsStorage] = *resource.NewQuantity(q.DiskBytes, resource.BinarySI)
	}
	out := &Namespace{Namespace: ns}
	if len(hard) > 0 {
		out.ResourceQuota = &corev1.ResourceQuota{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ResourceQuota"},
			ObjectMeta: metav1.ObjectMeta{Name: "opengent-project", Namespace: name, Labels: maps.Clone(labels)},
			Spec:       corev1.ResourceQuotaSpec{Hard: hard},
		}
	}
	return out, nil
}

// RegistrySecretName 是命名空间中平台仓库拉取凭据的 Secret（plan-custom-images 5.2）。命名空间按租户 + 项目划分，
// 凭据按"目标 × 租户"签发，因此同一命名空间的实例共用它。
const RegistrySecretName = "og-registry"

// RenderRegistrySecret 渲染平台仓库的 kubernetes.io/dockerconfigjson Secret（机器人凭据，kubelet 向仓库的 token 接口
// 换取拉取令牌）。
func RenderRegistrySecret(tenantID, projectID, server, username, password string) (*corev1.Secret, error) {
	ns, err := NamespaceName(tenantID, projectID)
	if err != nil {
		return nil, err
	}
	if server == "" || username == "" || password == "" {
		return nil, errors.New("registry server, username and password are required")
	}
	cfg := map[string]any{"auths": map[string]any{server: map[string]string{
		"username": username, "password": password,
		"auth": base64.StdEncoding.EncodeToString([]byte(username + ":" + password)),
	}}}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	return &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{Name: RegistrySecretName, Namespace: ns, Labels: map[string]string{
			LabelManagedBy: ManagedBy, LabelComponent: "registry", LabelTenant: tenantID, LabelProject: projectID,
		}},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: raw},
	}, nil
}
