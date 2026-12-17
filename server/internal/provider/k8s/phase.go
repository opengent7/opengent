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

var podFailureReasons = map[string]bool{
	"ErrImagePull": true, "ImagePullBackOff": true, "InvalidImageName": true,
	"CreateContainerConfigError": true, "CreateContainerError": true, "CrashLoopBackOff": true,
}

const DefaultScheduleTimeout = 10 * time.Minute

// 控制面与隧道按此前缀识别调度等待/超时，变更会破坏兼容。
const (
	MessageWaitingForScheduling = provider.DetailWaitingForScheduling
	MessageUnschedulable        = "unschedulable: "
)

func (r Result) Unschedulable() bool {
	return r.Phase == v1alpha1.PhaseFailed && strings.HasPrefix(r.Message, MessageUnschedulable)
}

// Running 要求 Pod 就绪且属于当前模板 revision，防止模板更新期间误将旧 Pod 就绪当作本次结果。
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
	return observePodStatus(pod, now, scheduleTimeout)
}

// observeEphemeralPhase 观察无 StatefulSet 的轻量临时实例裸 Pod 阶段。
func observeEphemeralPhase(spec v1alpha1.AgentInstanceSpec, wantSpecHash string, pod *corev1.Pod, now time.Time, scheduleTimeout time.Duration) (phase, message string) {
	if !spec.Running {
		if pod == nil {
			return v1alpha1.PhaseStopped, ""
		}
		return v1alpha1.PhasePending, "stopping"
	}
	if pod == nil || pod.DeletionTimestamp != nil {
		return v1alpha1.PhasePending, "waiting for the pod"
	}
	if wantSpecHash != "" && pod.Annotations[AnnotationPodSpecHash] != wantSpecHash {
		return v1alpha1.PhasePending, "updating the pod"
	}
	if spec.AttemptID != "" && pod.Annotations[AnnotationPodAttempt] != spec.AttemptID {
		return v1alpha1.PhasePending, "updating the pod"
	}
	if pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded {
		msg := strings.TrimSpace(pod.Status.Reason + ": " + pod.Status.Message)
		if msg == ":" || msg == "" {
			msg = fmt.Sprintf("pod terminated in phase %s", pod.Status.Phase)
		}
		return v1alpha1.PhaseFailed, msg
	}
	return observePodStatus(pod, now, scheduleTimeout)
}

func observePodStatus(pod *corev1.Pod, now time.Time, scheduleTimeout time.Duration) (phase, message string) {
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
