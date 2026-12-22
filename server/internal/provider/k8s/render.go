package k8s

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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

const (
	LabelManagedBy              = "app.kubernetes.io/managed-by"
	ManagedBy                   = "opengent"
	LabelInstance               = "opengent.io/instance-id"
	LabelTenant                 = "opengent.io/tenant-id"
	LabelProject                = "opengent.io/project-id"
	LabelComponent              = "app.kubernetes.io/component"
	ComponentInstance           = "instance"
	ComponentEphemeralInstance  = "ephemeral-instance"
	EphemeralNetworkPolicyName  = "opengent-ephemeral"
	AnnotationBootstrapAttempt  = "opengent.io/attempt-id"
	AnnotationFenceSeq          = "opengent.io/fence-seq"
	AnnotationPodSpecHash       = "opengent.io/pod-spec-hash"
	AnnotationPodAttempt        = "opengent.io/pod-attempt-id"
	AnnotationEphemeralFallback = "opengent.io/ephemeral-fallback"
	AnnotationEphemeralDesired  = "opengent.io/ephemeral-desired"

	SystemNamespace = "opengent-system"
	EgressProxyApp  = "opengent-egress"

	// external: Kubernetes NetworkPolicy matches target Pod ports rather than Service ports.
	EgressDNSPort         = 5353
	EgressHTTPPort        = 8080
	EgressHTTPSPort       = 8443
	EgressConnectPort     = 3128
	EgressService         = "opengent-egress"
	EgressPolicyConfigMap = "opengent-egress-policy"

	ForwardPort = 7443
	ControlPort = 7444

	agentUID = 10001
)

// external: Kubernetes DNS-1123 label limit is 63 characters; stripping the prefix yields 56 characters.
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

func BootstrapSecretName(instanceID string) (string, error) {
	name, err := InstanceName(instanceID)
	if err != nil {
		return "", err
	}
	return name + "-bootstrap", nil
}

type Instance struct {
	BootstrapSecret string
	PVC             *corev1.PersistentVolumeClaim
	Service         *corev1.Service
	NetworkPolicy   *networkingv1.NetworkPolicy
	StatefulSet     *appsv1.StatefulSet
	Pod             *corev1.Pod
}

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
	if s.Ephemeral {
		np := renderEphemeralNetworkPolicy(ns)
		pod := renderEphemeralPod(meta("-0"), name, s, secretName)
		return &Instance{BootstrapSecret: secretName, NetworkPolicy: np, Pod: pod}, nil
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
			ClusterIP: corev1.ClusterIPNone,
			Selector:  selector,
			Ports:     ports,
		},
	}

	np := renderNetworkPolicy(meta(""), selector)
	sts := renderStatefulSet(meta(""), selector, s, replicas, secretName, pvc.Name)
	return &Instance{BootstrapSecret: secretName, PVC: pvc, Service: svc, NetworkPolicy: np, StatefulSet: sts}, nil
}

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

func RenderBootstrapSecret(tenantID, projectID, instanceID string, env map[string]string) (*corev1.Secret, error) {
	return RenderBootstrapSecretForAttempt(tenantID, projectID, instanceID, "", env)
}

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
	comp := ComponentInstance
	if s.Ephemeral {
		comp = ComponentEphemeralInstance
	}
	return map[string]string{
		LabelManagedBy: ManagedBy, LabelComponent: comp,
		LabelInstance: s.InstanceID, LabelTenant: s.TenantID, LabelProject: s.ProjectID,
	}
}

func renderEphemeralNetworkPolicy(namespace string) *networkingv1.NetworkPolicy {
	selector := map[string]string{LabelManagedBy: ManagedBy, LabelComponent: ComponentEphemeralInstance}
	meta := metav1.ObjectMeta{
		Name:      EphemeralNetworkPolicyName,
		Namespace: namespace,
		Labels:    maps.Clone(selector),
	}
	return renderNetworkPolicy(meta, selector)
}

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

func renderStatefulSet(meta metav1.ObjectMeta, selector map[string]string, s v1alpha1.AgentInstanceSpec, replicas int32,
	secretName, pvcName string,
) *appsv1.StatefulSet {
	podLabels := maps.Clone(meta.Labels)
	pod := renderPodSpec(meta.Name, s, secretName, pvcName)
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

func renderEphemeralPod(meta metav1.ObjectMeta, hostname string, s v1alpha1.AgentInstanceSpec, secretName string) *corev1.Pod {
	spec := renderPodSpec(hostname, s, secretName, "")
	spec.RestartPolicy = corev1.RestartPolicyAlways
	meta.Annotations = map[string]string{AnnotationPodSpecHash: podSpecHash(spec)}
	if s.AttemptID != "" {
		meta.Annotations[AnnotationPodAttempt] = s.AttemptID
	}
	return &corev1.Pod{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: meta,
		Spec:       spec,
	}
}

func podSpecHash(spec corev1.PodSpec) string {
	raw, _ := json.Marshal(spec)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

func renderPodSpec(hostname string, s v1alpha1.AgentInstanceSpec, secretName, pvcName string) corev1.PodSpec {
	f, t := false, true
	fsGroup := int64(agentUID)
	grace := int64(s.StopGraceSeconds)
	memory := func(name, limit string) corev1.Volume {
		size := resource.MustParse(limit)
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			Medium: corev1.StorageMediumMemory, SizeLimit: &size,
		}}}
	}
	cpu := *resource.NewMilliQuantity(s.Resources.CPUMillis, resource.DecimalSI)
	mem := *resource.NewQuantity(s.Resources.MemoryBytes, resource.BinarySI)
	limits := corev1.ResourceList{corev1.ResourceCPU: cpu, corev1.ResourceMemory: mem}
	requests := corev1.ResourceList{corev1.ResourceCPU: cpu, corev1.ResourceMemory: mem}
	var dataMounts []corev1.VolumeMount
	var dataVolumes []corev1.Volume
	if s.Ephemeral {
		// external: Ephemeral pods use two emptyDir volumes without subPath to stay compatible with Kata block-plain.
		// 同时在容器 ephemeral-storage 配额中约束总磁盘上限为 1× DiskBytes，便于调度器记账并防双卷叠加超额。
		disk := *resource.NewQuantity(s.Resources.DiskBytes, resource.BinarySI)
		limits[corev1.ResourceEphemeralStorage] = disk
		requests[corev1.ResourceEphemeralStorage] = disk
		dataMounts = []corev1.VolumeMount{
			{Name: "home", MountPath: "/home/agent"},
			{Name: "workspace", MountPath: "/workspace"},
		}
		dataVolumes = []corev1.Volume{
			{Name: "home", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &disk}}},
			{Name: "workspace", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &disk}}},
		}
	} else {
		dataMounts = []corev1.VolumeMount{
			{Name: "home", MountPath: "/home/agent", SubPath: "home"},
			{Name: "home", MountPath: "/workspace", SubPath: "workspace"},
		}
		dataVolumes = []corev1.Volume{
			{Name: "home", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName}}},
		}
	}
	mounts := append(dataMounts,
		corev1.VolumeMount{Name: "tmp", MountPath: "/tmp"},
		corev1.VolumeMount{Name: "run", MountPath: "/run"},
		corev1.VolumeMount{Name: "runtime-state", MountPath: "/var/lib/opengent-runtime"},
		corev1.VolumeMount{Name: "secrets", MountPath: "/run/opengent/secrets"},
		corev1.VolumeMount{Name: "t3-ephemeral", MountPath: "/run/opengent/t3-ephemeral"},
	)
	container := corev1.Container{
		Name:            "runtime",
		Image:           s.Image,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Ports: []corev1.ContainerPort{
			{Name: "forward", ContainerPort: ForwardPort, Protocol: corev1.ProtocolTCP},
			{Name: "control", ContainerPort: ControlPort, Protocol: corev1.ProtocolTCP},
		},
		Env:     []corev1.EnvVar{{Name: "OPENGENT_EPHEMERAL_TMPFS_MODE", Value: "k8s-emptydir"}},
		EnvFrom: []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: secretName}}}},
		Resources: corev1.ResourceRequirements{
			Limits:   limits,
			Requests: requests,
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
		VolumeMounts: mounts,
	}
	initCPU := resource.MustParse("100m")
	if cpu.Cmp(initCPU) < 0 {
		initCPU = cpu.DeepCopy()
	}
	initMem := resource.MustParse("64Mi")
	if mem.Cmp(initMem) < 0 {
		initMem = mem.DeepCopy()
	}
	prepInit := corev1.Container{
		Name:            "prepare-runtime-dirs",
		Image:           s.Image,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command: []string{
			"/bin/sh", "-c",
			// external: kubelet sets the setgid bit (02000) on emptyDir volumes when fsGroup is set, and GNU coreutils `chmod 0700` preserves setgid on directories (02700), so use symbolic `a-s` modes to guarantee exact 0700/0755.
			"chown 10002:10002 /var/lib/opengent-runtime && chmod a-s,u=rwx,go= /var/lib/opengent-runtime && " +
				"chown 0:0 /run && chmod a-s,u=rwx,go=rx /run && " +
				"chown 10001:10001 /run/opengent/secrets && chmod a-s,u=rwx,go= /run/opengent/secrets && " +
				"chown 10001:10001 /run/opengent/t3-ephemeral && chmod a-s,u=rwx,go= /run/opengent/t3-ephemeral",
		},
		Resources: corev1.ResourceRequirements{
			Limits:   corev1.ResourceList{corev1.ResourceCPU: initCPU, corev1.ResourceMemory: initMem},
			Requests: corev1.ResourceList{corev1.ResourceCPU: initCPU, corev1.ResourceMemory: initMem},
		},
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: &f,
			ReadOnlyRootFilesystem:   &t,
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
				Add:  []corev1.Capability{"CHOWN", "FOWNER"},
			},
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "run", MountPath: "/run"},
			{Name: "runtime-state", MountPath: "/var/lib/opengent-runtime"},
			{Name: "secrets", MountPath: "/run/opengent/secrets"},
			{Name: "t3-ephemeral", MountPath: "/run/opengent/t3-ephemeral"},
		},
	}
	onRootMismatch := corev1.FSGroupChangeOnRootMismatch
	volumes := append(dataVolumes,
		memory("tmp", "1Gi"), memory("run", "64Mi"), memory("runtime-state", "16Mi"), memory("secrets", "4Mi"), memory("t3-ephemeral", "16Mi"),
	)
	pod := corev1.PodSpec{
		InitContainers:                []corev1.Container{prepInit},
		Containers:                    []corev1.Container{container},
		AutomountServiceAccountToken:  &f,
		EnableServiceLinks:            &f,
		TerminationGracePeriodSeconds: &grace,
		Hostname:                      hostname,
		SecurityContext: &corev1.PodSecurityContext{
			FSGroup:             &fsGroup,
			FSGroupChangePolicy: &onRootMismatch,
			SeccompProfile:      &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		Volumes:      volumes,
		NodeSelector: maps.Clone(s.NodeSelector),
	}
	if s.RuntimeClassName != "" {
		pod.RuntimeClassName = &s.RuntimeClassName
	} else if s.HostUsers != nil && !*s.HostUsers {
		pod.HostUsers = &f
	}
	if s.ImagePullSecret != "" {
		pod.ImagePullSecrets = []corev1.LocalObjectReference{{Name: s.ImagePullSecret}}
	}
	if s.EgressProxy != "" {
		pod.DNSPolicy = corev1.DNSNone
		pod.DNSConfig = &corev1.PodDNSConfig{Nameservers: []string{s.EgressProxy}, Options: []corev1.PodDNSConfigOption{{Name: "ndots", Value: ptr("1")}}}
		pod.Containers[0].Env = append(pod.Containers[0].Env, corev1.EnvVar{
			Name: "OPENGENT_EGRESS_PROXY", Value: "http://" + net.JoinHostPort(s.EgressProxy, strconv.Itoa(EgressConnectPort)),
		})
	}
	return pod
}

func ptr[T any](v T) *T { return &v }

type NamespaceQuota struct {
	Instances   int64
	CPUMillis   int64
	MemoryBytes int64
	DiskBytes   int64
}

type Namespace struct {
	Namespace     *corev1.Namespace
	ResourceQuota *corev1.ResourceQuota
}

// external: og-init requires SETUID/SETGID, which satisfies Kubernetes baseline Pod Security but not restricted.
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
		instQty := *resource.NewQuantity(q.Instances, resource.DecimalSI)
		hard["count/statefulsets.apps"] = instQty
		hard["count/pods"] = instQty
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

const RegistrySecretName = "og-registry"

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
