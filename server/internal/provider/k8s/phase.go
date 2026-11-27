package k8s

import (
	"fmt"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

// podFailureReasons 是容器等待原因中视为启动失败的取值：镜像不可用、配置错误或反复崩溃。控制面按启动失败处理并按
// 重试规则重新下发，与 Docker 目标拉取镜像或启动容器失败一致。
var podFailureReasons = map[string]bool{
	"ErrImagePull": true, "ImagePullBackOff": true, "InvalidImageName": true,
	"CreateContainerConfigError": true, "CreateContainerError": true, "CrashLoopBackOff": true,
}

// DefaultScheduleTimeout 是实例 Pod 无法调度时等待的默认时间：集群的节点自动扩缩器加节点通常需要几分钟。
const DefaultScheduleTimeout = 10 * time.Minute

// 实例 Pod 无法调度时阶段消息的前缀：等待期间为 Pending + MessageWaitingForScheduling，超时后为 Failed + MessageUnschedulable。
// 控制面与隧道组件按前缀识别，因为 AgentInstance 的状态只有阶段与消息。
const (
	MessageWaitingForScheduling = provider.DetailWaitingForScheduling
	MessageUnschedulable        = "unschedulable: "
)

// Unschedulable 表示这次失败是 Pod 在等待时间内没有被调度（集群容量不足、架构或 RuntimeClass 不满足）。
func (r Result) Unschedulable() bool {
	return r.Phase == v1alpha1.PhaseFailed && strings.HasPrefix(r.Message, MessageUnschedulable)
}

// observePhase 由 StatefulSet（取自 apply 的响应，反映最新 generation）与实例 Pod（可能为 nil）推导实例阶段。
// 运行中要求 Pod 就绪且来自当前模板版本，避免模板更新期间把旧 Pod 的就绪当作本次尝试的结果。Pod 无法调度时，从 Pod
// 创建起等待 scheduleTimeout 后才判为失败。
func observePhase(spec v1alpha1.AgentInstanceSpec, sts *appsv1.StatefulSet, pod *corev1.Pod, now time.Time, scheduleTimeout time.Duration) (phase, message string) {
	if sts == nil {
		return v1alpha1.PhasePending, "creating resources"
	}
	if sts.Status.ObservedGeneration < sts.Generation {
		return v1alpha1.PhasePending, "waiting for the statefulset controller"
	}
	if !spec.Running {
		if pod == nil && sts.Status.Replicas == 0 {
			return v1alpha1.PhaseStopped, ""
		}
		return v1alpha1.PhasePending, "stopping"
	}
	if pod == nil || pod.DeletionTimestamp != nil {
		return v1alpha1.PhasePending, "waiting for the pod"
	}
	if rev := sts.Status.UpdateRevision; rev != "" && pod.Labels[appsv1.ControllerRevisionHashLabelKey] != rev {
		return v1alpha1.PhasePending, "updating the pod"
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable {
			if now.Sub(pod.CreationTimestamp.Time) < scheduleTimeout {
				return v1alpha1.PhasePending, MessageWaitingForScheduling + c.Message
			}
			return v1alpha1.PhaseFailed, MessageUnschedulable + c.Message
		}
	}
	for _, cs := range append(append([]corev1.ContainerStatus{}, pod.Status.InitContainerStatuses...), pod.Status.ContainerStatuses...) {
		if w := cs.State.Waiting; w != nil && podFailureReasons[w.Reason] {
			return v1alpha1.PhaseFailed, fmt.Sprintf("%s: %s", w.Reason, w.Message)
		}
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return v1alpha1.PhaseRunning, ""
		}
	}
	return v1alpha1.PhasePending, "starting"
}

// settled 表示该阶段是 spec 期望状态的最终结果（成功或失败），可以回报对应尝试的结果。
func settled(spec v1alpha1.AgentInstanceSpec, phase string) bool {
	switch phase {
	case v1alpha1.PhaseFailed:
		return true
	case v1alpha1.PhaseRunning:
		return spec.Running
	case v1alpha1.PhaseStopped:
		return !spec.Running
	}
	return false
}
