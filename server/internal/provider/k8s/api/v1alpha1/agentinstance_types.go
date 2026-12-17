package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AgentInstance 是一个 OpenGent 实例在集群中的期望状态；控制器把它调和为 StatefulSet、PVC、Service 与 NetworkPolicy。
// 它位于实例所属租户 + 项目的命名空间中（D-047）。
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=ogi
// +kubebuilder:printcolumn:name="Instance",type=string,JSONPath=`.spec.instanceID`
// +kubebuilder:printcolumn:name="Running",type=boolean,JSONPath=`.spec.running`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
type AgentInstance struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AgentInstanceSpec   `json:"spec"`
	Status AgentInstanceStatus `json:"status,omitempty"`
}

// AgentInstanceSpec 是实例的期望状态。
// +kubebuilder:validation:XValidation:rule="(has(self.ephemeral) ? self.ephemeral : false) == (has(oldSelf.ephemeral) ? oldSelf.ephemeral : false)",message="spec.ephemeral is immutable"
type AgentInstanceSpec struct {
	// InstanceID、TenantID、ProjectID 是平台中的 ID（带类型前缀）。
	// +kubebuilder:validation:Pattern=`^ins_[0-9a-z]{26}$`
	InstanceID string `json:"instanceID"`
	// +kubebuilder:validation:Pattern=`^tnt_[0-9a-z]{26}$`
	TenantID string `json:"tenantID"`
	// +kubebuilder:validation:Pattern=`^prj_[0-9a-z]{26}$`
	ProjectID string `json:"projectID"`
	// Image 是 Runtime 镜像，必须以 digest 固定。
	// +kubebuilder:validation:Pattern=`@sha256:[0-9a-f]{64}$`
	Image     string            `json:"image"`
	Resources InstanceResources `json:"resources"`
	// Running 为 true 时 StatefulSet 为 1 副本，否则为 0（休眠与停止，PVC 保留）。
	Running bool `json:"running"`
	// AttemptID 是最近一次期望状态变化对应的操作尝试（"<操作 ID>.<发送次数>"）；控制器按它回报结果。
	// +optional
	AttemptID string `json:"attemptID,omitempty"`
	// RuntimeClassName 由实例规格的沙箱等级映射（例如 gvisor）；为空使用集群默认运行时。
	// +optional
	RuntimeClassName string `json:"runtimeClassName,omitempty"`
	// StorageClassName 是持久卷的 StorageClass；为空使用集群默认。
	// +optional
	StorageClassName string `json:"storageClassName,omitempty"`
	// StopGraceSeconds 是停止时等待 T3 退出的时间（Pod terminationGracePeriodSeconds）。
	// +kubebuilder:validation:Minimum=0
	// +optional
	StopGraceSeconds int32 `json:"stopGraceSeconds,omitempty"`
	// BootstrapSecretName 是同命名空间中保存启动引导变量（平台 CA、实例 ID、实例证书的一次性引导令牌）的 Secret，Pod 以
	// envFrom 引用。引导变量只写进这个 Secret（模式 A 由 Operator、模式 B 由控制面在写入本资源之前写入），不写进
	// AgentInstance：能读取 agentinstances 的集群用户不能借此兑换令牌。为空时为 "<资源名>-bootstrap"（只接受这个名字）。
	// +kubebuilder:validation:MaxLength=253
	// +optional
	BootstrapSecretName string `json:"bootstrapSecretName,omitempty"`
	// BootstrapEnv 已废弃：旧版本把引导变量（含一次性引导令牌）写在这里。新版本不再写入；调和器遇到旧资源时把它移入
	// 引导 Secret 并从资源中清除。保留一个版本供新旧组件混跑，之后删除。
	// +optional
	BootstrapEnv map[string]string `json:"bootstrapEnv,omitempty"`
	// EgressProxy 是出站代理的地址：Pod 的 DNS 直接指向它（plan-execution-runtime 第 3 节，N1）。
	// +optional
	EgressProxy string `json:"egressProxy,omitempty"`
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
	// ImagePullSecret 是命名空间中平台仓库拉取凭据 Secret 的名称（og-registry，自定义镜像 CI2）；镜像不在平台仓库时为空。
	// 凭据本身不写入 AgentInstance。
	// +optional
	ImagePullSecret string `json:"imagePullSecret,omitempty"`
	// Ephemeral 为 true 时表示临时实例（D-144）：跳过 StatefulSet、PVC 与单实例 Headless Service，
	// 改为由 AgentInstance 直接管理的裸 Pod（home 与 workspace 使用带 sizeLimit 的 emptyDir）与命名空间级共享 NetworkPolicy。
	// 创建后不可变（禁止 durable 与 ephemeral 互转）。
	// +optional
	Ephemeral bool `json:"ephemeral,omitempty"`
	// HostUsers 控制 L1（未设置 runtimeClassName）实例 Pod 是否共享宿主机用户命名空间（K8s v1.36 GA User Namespaces）。
	// 为 false 且未设置 runtimeClassName 时 Pod 设置 hostUsers: false；gVisor / Kata 等独立沙箱运行时忽略此字段。
	// +optional
	HostUsers *bool `json:"hostUsers,omitempty"`
}

// InstanceResources 是实例的资源上限。
type InstanceResources struct {
	// +kubebuilder:validation:Minimum=1
	CPUMillis int64 `json:"cpuMillis"`
	// +kubebuilder:validation:Minimum=1
	MemoryBytes int64 `json:"memoryBytes"`
	// DiskBytes 是持久卷的大小。
	// +kubebuilder:validation:Minimum=1
	DiskBytes int64 `json:"diskBytes"`
}

const (
	PhasePending = "Pending"
	PhaseRunning = "Running"
	PhaseStopped = "Stopped"
	PhaseFailed  = "Failed"
)

// AgentInstanceStatus 是控制器观察到的状态。
type AgentInstanceStatus struct {
	// +optional
	Phase string `json:"phase,omitempty"`
	// ObservedAttemptID 是已完成调和的尝试；与 spec.attemptID 相同时该尝试的结果即为 Phase / Message。
	// +optional
	ObservedAttemptID string `json:"observedAttemptID,omitempty"`
	// +optional
	Message string `json:"message,omitempty"`
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// AgentInstanceList 是 AgentInstance 的列表。
//
// +kubebuilder:object:root=true
type AgentInstanceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AgentInstance `json:"items"`
}
