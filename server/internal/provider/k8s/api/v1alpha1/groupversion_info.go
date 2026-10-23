// Package v1alpha1 是 OpenGent 的 CRD（opengent.io/v1alpha1）：实例 AgentInstance（plan-execution-runtime.md 第 3 节）与
// 自定义镜像构建 ImageBuild（plan-custom-images.md 4.3，CI7a）。
// Operator（K8s 模式 A）与控制面（模式 B）共用这组类型。
// +kubebuilder:object:generate=true
// +groupName=opengent.io
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// GroupVersion 是本组 API 的组与版本。
var GroupVersion = schema.GroupVersion{Group: "opengent.io", Version: "v1alpha1"}

// AddToScheme 把本组类型注册到 scheme。
func AddToScheme(s *runtime.Scheme) error {
	s.AddKnownTypes(GroupVersion, &AgentInstance{}, &AgentInstanceList{}, &ImageBuild{}, &ImageBuildList{})
	metav1AddToGroupVersion(s)
	return nil
}
