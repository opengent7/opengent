package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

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

// +kubebuilder:validation:XValidation:rule="(has(self.ephemeral) ? self.ephemeral : false) == (has(oldSelf.ephemeral) ? oldSelf.ephemeral : false)",message="spec.ephemeral is immutable"
type AgentInstanceSpec struct {
	AllowCreateData *bool  `json:"allowCreateData,omitempty"`
	DataGeneration  int32  `json:"dataGeneration,omitempty"`
	DataOwnerOpID   string `json:"dataOwnerOpID,omitempty"`
	// +kubebuilder:validation:Pattern=`^ins_[0-9a-z]{26}$`
	InstanceID string `json:"instanceID"`
	// +kubebuilder:validation:Pattern=`^tnt_[0-9a-z]{26}$`
	TenantID string `json:"tenantID"`
	// +kubebuilder:validation:Pattern=`^prj_[0-9a-z]{26}$`
	ProjectID string `json:"projectID"`
	// +kubebuilder:validation:Pattern=`@sha256:[0-9a-f]{64}$`
	Image            string            `json:"image"`
	Resources        InstanceResources `json:"resources"`
	Running          bool              `json:"running"`
	AttemptID        string            `json:"attemptID,omitempty"`
	RuntimeClassName string            `json:"runtimeClassName,omitempty"`
	StorageClassName string            `json:"storageClassName,omitempty"`
	// +kubebuilder:validation:Minimum=0
	StopGraceSeconds int32 `json:"stopGraceSeconds,omitempty"`
	// +kubebuilder:validation:MaxLength=253
	BootstrapSecretName string            `json:"bootstrapSecretName,omitempty"`
	BootstrapEnv        map[string]string `json:"bootstrapEnv,omitempty"`
	EgressProxy         string            `json:"egressProxy,omitempty"`
	NodeSelector        map[string]string `json:"nodeSelector,omitempty"`
	ImagePullSecret     string            `json:"imagePullSecret,omitempty"`
	Ephemeral           bool              `json:"ephemeral,omitempty"`
	HostUsers           *bool             `json:"hostUsers,omitempty"`
}

type InstanceResources struct {
	// +kubebuilder:validation:Minimum=1
	CPUMillis int64 `json:"cpuMillis"`
	// +kubebuilder:validation:Minimum=1
	MemoryBytes int64 `json:"memoryBytes"`
	// +kubebuilder:validation:Minimum=1
	DiskBytes int64 `json:"diskBytes"`
}

const (
	PhasePending = "Pending"
	PhaseRunning = "Running"
	PhaseStopped = "Stopped"
	PhaseFailed  = "Failed"
)

type AgentInstanceStatus struct {
	DataGeneration       int32              `json:"dataGeneration,omitempty"`
	DataOwnerOpID        string             `json:"dataOwnerOpID,omitempty"`
	DataCreationConsumed bool               `json:"dataCreationConsumed,omitempty"`
	HomePVCUID           string             `json:"homePVCUID,omitempty"`
	Phase                string             `json:"phase,omitempty"`
	ObservedAttemptID    string             `json:"observedAttemptID,omitempty"`
	Message              string             `json:"message,omitempty"`
	Conditions           []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
type AgentInstanceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AgentInstance `json:"items"`
}
