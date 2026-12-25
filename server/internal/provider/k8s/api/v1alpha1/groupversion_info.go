// +kubebuilder:object:generate=true
// +groupName=opengent.io
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var GroupVersion = schema.GroupVersion{Group: "opengent.io", Version: "v1alpha1"}

func AddToScheme(s *runtime.Scheme) error {
	s.AddKnownTypes(GroupVersion, &AgentInstance{}, &AgentInstanceList{}, &ImageBuild{}, &ImageBuildList{})
	metav1.AddToGroupVersion(s, GroupVersion)
	return nil
}
