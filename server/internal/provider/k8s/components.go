package k8s

import (
	"context"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// 模式 B（K8s API 直连，需求文档 §8.3.1；M2 B2）中由平台经 API 部署的集群内组件：隧道组件（Operator 以隧道模式运行，
// 主动连接平台、回报结果、连到实例 Pod、维护出站策略）与出站代理（DaemonSet + Service，与 Operator Chart 的 egress.yaml
// 一致）。组件的 ServiceAccount 与权限随 RBAC 清单由管理员执行（平台不能创建 RBAC）。
const (
	// TunnelDeployment 是模式 B 集群中隧道 Deployment 的名称。
	TunnelDeployment = "opengent-tunnel"
	// TunnelIdentity 是隧道组件保存注册身份的 Secret 名称。
	TunnelIdentity = "opengent-tunnel-identity"
	// TunnelRegistration 是隧道组件读取一次性注册令牌的 Secret 名称。
	TunnelRegistration  = "opengent-tunnel-registration"
	tunnelTokenMountDir = "/etc/opengent-operator/registration" //nolint:gosec // 挂载路径，不是凭据
)

// ComponentSpec 是集群内组件的参数。
type ComponentSpec struct {
	// OperatorImage / EgressImage 是与平台同版本的镜像（组件随平台升级）。
	OperatorImage string
	EgressImage   string
	// 隧道组件注册与连接平台的地址（与模式 A 的安装命令相同）。
	EnrollAddr    string
	HubAddr       string
	ServerName    string
	CAFingerprint string
	ClusterName   string
	// ScheduleTimeout 不为 0 时传给隧道组件以对齐实例操作上限。
	ScheduleTimeout time.Duration
	// RegistrationToken 不为空时写入注册 Secret（隧道组件尚未注册时），IssuedAt 记在 Secret 的注解中。
	RegistrationToken string
	IssuedAt          time.Time
}

// annotationIssuedAt 记录注册令牌的签发时间（Secret 被 apply 更新时创建时间不变，不能用它判断令牌是否过期）。
const annotationIssuedAt = "opengent.io/issued-at"

func componentLabels(name string) map[string]string {
	return map[string]string{"app.kubernetes.io/name": name, LabelManagedBy: ManagedBy}
}

// RenderComponents 渲染集群内组件（server-side apply 的完整期望状态）。
func RenderComponents(s ComponentSpec) []client.Object {
	f, t := false, true
	uid := int64(65532)
	podSecurity := &corev1.PodSecurityContext{
		RunAsNonRoot: &t, RunAsUser: &uid, RunAsGroup: &uid,
		SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
	containerSecurity := &corev1.SecurityContext{
		AllowPrivilegeEscalation: &f, ReadOnlyRootFilesystem: &t,
		Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: SystemNamespace, Labels: componentLabels(name)}
	}
	env := func(name, value string) corev1.EnvVar { return corev1.EnvVar{Name: name, Value: value} }
	replicas := int32(2)
	tunnelLabels := map[string]string{"app.kubernetes.io/name": TunnelDeployment}
	tunnelEnv := []corev1.EnvVar{
		{Name: "OPENGENT_OPERATOR_NAMESPACE", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"}}},
		env("OPENGENT_OPERATOR_TUNNEL_ONLY", "1"),
		env("OPENGENT_OPERATOR_IDENTITY_SECRET", TunnelIdentity),
		env("OPENGENT_OPERATOR_CLUSTER_NAME", s.ClusterName),
		env("OPENGENT_OPERATOR_ENROLL", s.EnrollAddr),
		env("OPENGENT_OPERATOR_HUB", s.HubAddr),
		env("OPENGENT_OPERATOR_SERVER_NAME", s.ServerName),
		env("OPENGENT_OPERATOR_CA_FINGERPRINT", s.CAFingerprint),
		env("OPENGENT_OPERATOR_TOKEN_FILE", tunnelTokenMountDir+"/token"),
		env("OPENGENT_OPERATOR_LEADER_ELECTION", "1"),
		// 构建 Pod 的受信步骤使用同一镜像（自定义镜像 CI7a）。
		env("OPENGENT_OPERATOR_IMAGE", s.OperatorImage),
	}
	if s.ScheduleTimeout > 0 {
		tunnelEnv = append(tunnelEnv, env("OPENGENT_OPERATOR_SCHEDULE_TIMEOUT", s.ScheduleTimeout.String()))
	}
	tunnel := &appsv1.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: meta(TunnelDeployment),
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: tunnelLabels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: tunnelLabels},
				Spec: corev1.PodSpec{
					ServiceAccountName: TunnelServiceAccount,
					SecurityContext:    podSecurity,
					Containers: []corev1.Container{{
						Name: "tunnel", Image: s.OperatorImage, Args: []string{"run"},
						Env:   tunnelEnv,
						Ports: []corev1.ContainerPort{{Name: "health", ContainerPort: 8081}},
						LivenessProbe: &corev1.Probe{
							ProbeHandler:        corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromString("health")}},
							InitialDelaySeconds: 10,
						},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m"), corev1.ResourceMemory: resource.MustParse("64Mi")},
							Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("256Mi")},
						},
						SecurityContext: containerSecurity,
						VolumeMounts:    []corev1.VolumeMount{{Name: "registration", MountPath: tunnelTokenMountDir, ReadOnly: true}},
					}},
					// 注册后不再需要令牌；Secret 不存在时卷为空。
					Volumes: []corev1.Volume{{Name: "registration", VolumeSource: corev1.VolumeSource{
						Secret: &corev1.SecretVolumeSource{SecretName: TunnelRegistration, Optional: &t},
					}}},
				},
			},
		},
	}
	egressLabels := map[string]string{"app.kubernetes.io/name": EgressProxyApp}
	port := func(name string, p, target int32, proto corev1.Protocol) corev1.ServicePort {
		return corev1.ServicePort{Name: name, Port: p, TargetPort: intstr.FromInt32(target), Protocol: proto}
	}
	local := corev1.ServiceInternalTrafficPolicyLocal
	egressSvc := &corev1.Service{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: meta(EgressService),
		Spec: corev1.ServiceSpec{
			Selector: egressLabels, InternalTrafficPolicy: &local,
			Ports: []corev1.ServicePort{
				port("dns-udp", 53, EgressDNSPort, corev1.ProtocolUDP), port("dns-tcp", 53, EgressDNSPort, corev1.ProtocolTCP),
				port("http", 80, EgressHTTPPort, corev1.ProtocolTCP), port("https", 443, EgressHTTPSPort, corev1.ProtocolTCP),
				port("connect", 3128, EgressConnectPort, corev1.ProtocolTCP),
			},
		},
	}
	cport := func(name string, p int32, proto corev1.Protocol) corev1.ContainerPort {
		return corev1.ContainerPort{Name: name, ContainerPort: p, Protocol: proto}
	}
	egress := &appsv1.DaemonSet{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "DaemonSet"},
		ObjectMeta: meta(EgressProxyApp),
		Spec: appsv1.DaemonSetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: egressLabels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: egressLabels},
				Spec: corev1.PodSpec{
					ServiceAccountName: EgressServiceAccount,
					SecurityContext:    podSecurity,
					Containers: []corev1.Container{{
						Name: "egress", Image: s.EgressImage,
						// 不带文件能力的副本：容器 drop ALL 且禁止提权，监听非特权端口。
						Command: []string{"/usr/local/bin/opengent-egress-unprivileged"},
						Args: []string{
							"run", "--proxy-ip=service:" + SystemNamespace + "/" + EgressService,
							"--policy-configmap=" + SystemNamespace + "/" + EgressPolicyConfigMap,
							fmt.Sprintf("--ports=80=%d,443=%d", EgressHTTPPort, EgressHTTPSPort),
							fmt.Sprintf("--dns-port=%d", EgressDNSPort), fmt.Sprintf("--connect-port=%d", EgressConnectPort),
						},
						Ports: []corev1.ContainerPort{
							cport("dns-udp", EgressDNSPort, corev1.ProtocolUDP), cport("dns-tcp", EgressDNSPort, corev1.ProtocolTCP),
							cport("http", EgressHTTPPort, corev1.ProtocolTCP), cport("https", EgressHTTPSPort, corev1.ProtocolTCP),
							cport("connect", EgressConnectPort, corev1.ProtocolTCP),
						},
						// 探测 DNS 的 TCP 端口：连接后不发送查询，不会被记录为拦截。
						ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromString("dns-tcp")}}, PeriodSeconds: 10},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("20m"), corev1.ResourceMemory: resource.MustParse("32Mi")},
							Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("256Mi")},
						},
						SecurityContext: containerSecurity,
					}},
				},
			},
		},
	}
	objs := []client.Object{egressSvc, egress, tunnel}
	if s.RegistrationToken != "" {
		secMeta := meta(TunnelRegistration)
		secMeta.Annotations = map[string]string{annotationIssuedAt: s.IssuedAt.UTC().Format(time.RFC3339)}
		objs = append([]client.Object{&corev1.Secret{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: secMeta,
			Type:       corev1.SecretTypeOpaque,
			StringData: map[string]string{"token": s.RegistrationToken},
		}}, objs...)
	}
	return objs
}

// DeployComponents 以 server-side apply 部署（或升级）集群内组件。
func DeployComponents(ctx context.Context, c client.Client, s ComponentSpec) error {
	for _, o := range RenderComponents(s) {
		if err := Apply(ctx, c, o); err != nil {
			return fmt.Errorf("apply %T %s: %w", o, o.GetName(), err)
		}
	}
	return nil
}

// TunnelRegistered 报告隧道组件是否已注册（身份 Secret 存在）；未注册时平台为它签发注册令牌。
func TunnelRegistered(ctx context.Context, c client.Client) (bool, error) {
	sec := &corev1.Secret{}
	err := c.Get(ctx, client.ObjectKey{Namespace: SystemNamespace, Name: TunnelIdentity}, sec)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// RegistrationIssuedAt 返回注册令牌的签发时间；旧 Secret 没有有效注解时回退到创建时间，不存在时 pending 为 false。
func RegistrationIssuedAt(ctx context.Context, c client.Client) (since time.Time, pending bool, err error) {
	sec := &corev1.Secret{}
	err = c.Get(ctx, client.ObjectKey{Namespace: SystemNamespace, Name: TunnelRegistration}, sec)
	if apierrors.IsNotFound(err) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	at, perr := time.Parse(time.RFC3339, sec.Annotations[annotationIssuedAt])
	if perr != nil {
		return sec.CreationTimestamp.Time, true, nil
	}
	return at, true, nil
}
