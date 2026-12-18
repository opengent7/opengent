package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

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

type ImageBuildSpec struct {
	// +kubebuilder:validation:Pattern=`^cib_[0-9a-z]{26}$`
	BuildID string `json:"buildID"`
	// +kubebuilder:validation:Pattern=`^tnt_[0-9a-z]{26}$`
	TenantID string `json:"tenantID"`
	// +kubebuilder:validation:Pattern=`^linux/(amd64|arm64)$`
	Platform string `json:"platform"`
	// +kubebuilder:validation:Pattern=`@sha256:[0-9a-f]{64}$`
	BuilderImage string `json:"builderImage"`
	// +kubebuilder:validation:Pattern=`@sha256:[0-9a-f]{64}$`
	TrivyImage string `json:"trivyImage"`
	// +kubebuilder:validation:MinLength=1
	StepImage string `json:"stepImage"`
	// +kubebuilder:validation:Pattern=`@sha256:[0-9a-f]{64}$`
	BaseImage string `json:"baseImage"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	DockerfileSHA256 string `json:"dockerfileSHA256"`
	// +kubebuilder:validation:MinLength=1
	PushRepository string `json:"pushRepository,omitempty"`
	// +kubebuilder:validation:MinLength=1
	PushTag string `json:"pushTag,omitempty"`
	// +kubebuilder:validation:Minimum=0
	MaxAddedBytes int64             `json:"maxAddedBytes,omitempty"`
	Resources     InstanceResources `json:"resources"`
	// +kubebuilder:validation:Minimum=1
	TimeoutSeconds   int32  `json:"timeoutSeconds"`
	RuntimeClassName string `json:"runtimeClassName,omitempty"`
	EgressProxy      string `json:"egressProxy,omitempty"`
	// +kubebuilder:validation:Pattern=`@sha256:[0-9a-f]{64}$`
	RescanImage string `json:"rescanImage,omitempty"`
	// +kubebuilder:validation:MinLength=1
	InputSecret string `json:"inputSecret"`
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	BaseCacheClaim string `json:"baseCacheClaim,omitempty"`
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	TrivyCacheClaim string `json:"trivyCacheClaim,omitempty"`
}

type ImageBuildStatus struct {
	Phase      string       `json:"phase,omitempty"`
	Code       string       `json:"code,omitempty"`
	Message    string       `json:"message,omitempty"`
	PodUID     string       `json:"podUID,omitempty"`
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`
}

// +kubebuilder:object:root=true
type ImageBuildList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ImageBuild `json:"items"`
}
