// +kubebuilder:object:generate=true
// +groupName=opengent.io
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var GroupVersion = schema.GroupVersion{Group: "opengent.io", Version: "v1alpha1"}

func AddToScheme(s *runtime.Scheme) error {
	s.AddKnownTypes(GroupVersion, &AgentInstance{}, &AgentInstanceList{}, &ImageBuild{}, &ImageBuildList{})
	metav1AddToGroupVersion(s)
	return nil
}
