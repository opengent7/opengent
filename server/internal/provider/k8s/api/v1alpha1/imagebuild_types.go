package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ImageBuild 是一次自定义镜像构建在 K8s 构建机上的期望状态（自定义镜像 CI7a，plan-custom-images.md 4.3）：集群内隧道组件
// 收到 RunImageBuild 后写入它，调和器（Operator 或模式 B 的控制面）把它渲染为构建命名空间中的一次性 Pod，并按 Pod 的
// 状态回写阶段。令牌与规范不写入 ImageBuild，只在 InputSecret 中，并且只挂载进受信容器。
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=ogb
// +kubebuilder:printcolumn:name="Build",type=string,JSONPath=`.spec.buildID`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Code",type=string,JSONPath=`.status.code`
type ImageBuild struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ImageBuildSpec   `json:"spec"`
	Status ImageBuildStatus `json:"status,omitempty"`
}

// ImageBuildSpec 是构建的参数（不含令牌与规范内容）。
type ImageBuildSpec struct {
	// +kubebuilder:validation:Pattern=`^cib_[0-9a-z]{26}$`
	BuildID string `json:"buildID"`
	// +kubebuilder:validation:Pattern=`^tnt_[0-9a-z]{26}$`
	TenantID string `json:"tenantID"`
	// Platform 是目标架构，例如 linux/amd64（Pod 只调度到同架构的节点）。
	// +kubebuilder:validation:Pattern=`^linux/(amd64|arm64)$`
	Platform string `json:"platform"`
	// BuilderImage 是 rootless BuildKit 镜像（不可信的 build 步骤），必须以 digest 固定。
	// +kubebuilder:validation:Pattern=`@sha256:[0-9a-f]{64}$`
	BuilderImage string `json:"builderImage"`
	// TrivyImage 运行漏洞扫描（CI4），必须以 digest 固定。
	// +kubebuilder:validation:Pattern=`@sha256:[0-9a-f]{64}$`
	TrivyImage string `json:"trivyImage"`
	// StepImage 运行受信的 prepare / check / publish 步骤（与 Operator 相同的镜像）。
	// +kubebuilder:validation:MinLength=1
	StepImage string `json:"stepImage"`
	// BaseImage 是 Runtime 镜像，必须以 digest 固定。
	// +kubebuilder:validation:Pattern=`@sha256:[0-9a-f]{64}$`
	BaseImage string `json:"baseImage"`
	// DockerfileSHA256 是修订中 Dockerfile 的摘要，prepare 渲染后核对。
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	DockerfileSHA256 string `json:"dockerfileSHA256"`
	// PushRepository / PushTag 是 publish 的推送目标；重新扫描（RescanImage）不推送，两者为空。构建时必须有，由渲染 Pod 时检查。
	// +kubebuilder:validation:MinLength=1
	// +optional
	PushRepository string `json:"pushRepository,omitempty"`
	// +kubebuilder:validation:MinLength=1
	// +optional
	PushTag string `json:"pushTag,omitempty"`
	// MaxAddedBytes 是新增层（压缩后）合计上限，0 表示不限。
	// +kubebuilder:validation:Minimum=0
	// +optional
	MaxAddedBytes int64 `json:"maxAddedBytes,omitempty"`
	// Resources 是构建容器的资源上限（DiskBytes 为工作卷与 BuildKit 状态卷各自的上限）。
	Resources InstanceResources `json:"resources"`
	// TimeoutSeconds 是 build 步骤的时长上限，超过后调和器删除 Pod 并以 BUILD_TIMEOUT 结束。
	// +kubebuilder:validation:Minimum=1
	TimeoutSeconds int32 `json:"timeoutSeconds"`
	// RuntimeClassName 是 gVisor / Kata 的 RuntimeClass；为空使用集群默认运行时（只允许单租户部署）。
	// +optional
	RuntimeClassName string `json:"runtimeClassName,omitempty"`
	// EgressProxy 是出站代理 Service 的地址：Pod 的 DNS 指向它，受信步骤经它的 CONNECT 端口访问仓库。
	// +optional
	EgressProxy string `json:"egressProxy,omitempty"`
	// RescanImage 不为空时只重新扫描这个已推送的产物（按 digest 固定）：不构建、不推送。
	// +kubebuilder:validation:Pattern=`@sha256:[0-9a-f]{64}$`
	// +optional
	RescanImage string `json:"rescanImage,omitempty"`
	// InputSecret 是同命名空间中保存规范、令牌、请求与结果随机数的 Secret（由隧道组件写入，属主为本对象）。
	// +kubebuilder:validation:MinLength=1
	InputSecret string `json:"inputSecret"`
	// BaseCacheClaim is an optional PVC used to cache pulled base-image OCI layouts across builds.
	// The claim is mounted read-write only by prepare and read-only by the other trusted/build steps.
	// An empty value keeps the per-build emptyDir behavior.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +optional
	BaseCacheClaim string `json:"baseCacheClaim,omitempty"`
	// TrivyCacheClaim is an optional PVC used to cache vulnerability databases across builds.
	// An empty value keeps the per-build emptyDir behavior.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +optional
	TrivyCacheClaim string `json:"trivyCacheClaim,omitempty"`
}

// ImageBuildStatus 是调和器观察到的状态。Phase 取 preparing / building / scanning / publishing（进行中）或 built / failed /
// rejected（结束），与 custom_image_builds.status 的取值相同；Code 为结束时的错误码。
type ImageBuildStatus struct {
	// +optional
	Phase string `json:"phase,omitempty"`
	// +optional
	Code string `json:"code,omitempty"`
	// +optional
	Message string `json:"message,omitempty"`
	// PodUID 是已创建的构建 Pod；Pod 消失后不再重建（避免重复执行构建）。
	// +optional
	PodUID string `json:"podUID,omitempty"`
	// FinishedAt 是进入结束状态的时间（调和器据此清理没有被隧道组件删除的对象）。
	// +optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`
}

// ImageBuildList 是 ImageBuild 的列表。
//
// +kubebuilder:object:root=true
type ImageBuildList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ImageBuild `json:"items"`
}
