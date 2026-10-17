package k8s

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

func TestObservePhase(t *testing.T) {
	sts := func(gen, observed int64, replicas int32, rev string) *appsv1.StatefulSet {
		return &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Generation: gen},
			Status:     appsv1.StatefulSetStatus{ObservedGeneration: observed, Replicas: replicas, UpdateRevision: rev},
		}
	}
	pod := func(rev string, mutate func(*corev1.Pod)) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{appsv1.ControllerRevisionHashLabelKey: rev}}}
		if mutate != nil {
			mutate(p)
		}
		return p
	}
	ready := func(p *corev1.Pod) {
		p.Status.Conditions = append(p.Status.Conditions, corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue})
	}
	waiting := func(reason string) func(*corev1.Pod) {
		return func(p *corev1.Pod) {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}}}
		}
	}
	running := v1alpha1.AgentInstanceSpec{Running: true}
	stopped := v1alpha1.AgentInstanceSpec{Running: false}
	cases := []struct {
		name  string
		spec  v1alpha1.AgentInstanceSpec
		sts   *appsv1.StatefulSet
		pod   *corev1.Pod
		phase string
	}{
		{"no statefulset yet", running, nil, nil, v1alpha1.PhasePending},
		{"controller has not observed the new generation", running, sts(2, 1, 1, "r1"), pod("r1", ready), v1alpha1.PhasePending},
		{"ready pod from the current revision", running, sts(2, 2, 1, "r2"), pod("r2", ready), v1alpha1.PhaseRunning},
		{"ready pod from an old revision", running, sts(2, 2, 1, "r2"), pod("r1", ready), v1alpha1.PhasePending},
		{"pod not created yet", running, sts(1, 1, 0, "r1"), nil, v1alpha1.PhasePending},
		{"pod starting", running, sts(1, 1, 1, "r1"), pod("r1", nil), v1alpha1.PhasePending},
		{"terminating pod", running, sts(1, 1, 1, "r1"), pod("r1", func(p *corev1.Pod) { ready(p); p.DeletionTimestamp = &metav1.Time{} }), v1alpha1.PhasePending},
		{"image pull failure", running, sts(1, 1, 1, "r1"), pod("r1", waiting("ImagePullBackOff")), v1alpha1.PhaseFailed},
		{"crash loop", running, sts(1, 1, 1, "r1"), pod("r1", waiting("CrashLoopBackOff")), v1alpha1.PhaseFailed},
		{"still creating the container", running, sts(1, 1, 1, "r1"), pod("r1", waiting("ContainerCreating")), v1alpha1.PhasePending},
		{"unschedulable", running, sts(1, 1, 1, "r1"), pod("r1", func(p *corev1.Pod) {
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable}}
		}), v1alpha1.PhaseFailed},
		{"stopped", stopped, sts(2, 2, 0, "r1"), nil, v1alpha1.PhaseStopped},
		{"stopping: pod still present", stopped, sts(2, 2, 0, "r1"), pod("r1", ready), v1alpha1.PhasePending},
		{"stopping: replicas not yet zero", stopped, sts(2, 2, 1, "r1"), nil, v1alpha1.PhasePending},
		{"stopping: generation not observed", stopped, sts(2, 1, 0, "r1"), nil, v1alpha1.PhasePending},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, msg := observePhase(c.spec, c.sts, c.pod)
			if got != c.phase {
				t.Fatalf("phase = %s (%s), want %s", got, msg, c.phase)
			}
		})
	}
}

func TestSettled(t *testing.T) {
	cases := []struct {
		running bool
		phase   string
		want    bool
	}{
		{true, v1alpha1.PhaseRunning, true},
		{true, v1alpha1.PhaseStopped, false},
		{true, v1alpha1.PhaseFailed, true},
		{true, v1alpha1.PhasePending, false},
		{false, v1alpha1.PhaseStopped, true},
		{false, v1alpha1.PhaseRunning, false},
		{false, v1alpha1.PhaseFailed, true},
	}
	for _, c := range cases {
		if got := settled(v1alpha1.AgentInstanceSpec{Running: c.running}, c.phase); got != c.want {
			t.Errorf("settled(running=%v, %s) = %v, want %v", c.running, c.phase, got, c.want)
		}
	}
}
