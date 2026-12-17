package k8s

import (
	"strings"
	"testing"
	"time"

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
	now := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	unschedulable := func(age time.Duration) func(*corev1.Pod) {
		return func(p *corev1.Pod) {
			p.CreationTimestamp = metav1.NewTime(now.Add(-age))
			p.Status.Conditions = []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: "0/3 nodes are available",
			}}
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
		{"unschedulable within the wait", running, sts(1, 1, 1, "r1"), pod("r1", unschedulable(time.Minute)), v1alpha1.PhasePending},
		{"unschedulable past the wait", running, sts(1, 1, 1, "r1"), pod("r1", unschedulable(11*time.Minute)), v1alpha1.PhaseFailed},
		{"stopped", stopped, sts(2, 2, 0, "r1"), nil, v1alpha1.PhaseStopped},
		{"stopping: pod still present", stopped, sts(2, 2, 0, "r1"), pod("r1", ready), v1alpha1.PhasePending},
		{"stopping: replicas not yet zero", stopped, sts(2, 2, 1, "r1"), nil, v1alpha1.PhasePending},
		{"stopping: generation not observed", stopped, sts(2, 1, 0, "r1"), nil, v1alpha1.PhasePending},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, msg := observePhase(c.spec, c.sts, c.pod, now, DefaultScheduleTimeout)
			if got != c.phase {
				t.Fatalf("phase = %s (%s), want %s", got, msg, c.phase)
			}
		})
	}
}

func TestObservePhaseUnschedulableMessages(t *testing.T) {
	now := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Generation: 1},
		Status:     appsv1.StatefulSetStatus{ObservedGeneration: 1, Replicas: 1, UpdateRevision: "r1"},
	}
	pod := func(age time.Duration) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{appsv1.ControllerRevisionHashLabelKey: "r1"}, CreationTimestamp: metav1.NewTime(now.Add(-age))},
			Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: "0/3 nodes: Insufficient memory",
			}}},
		}
	}
	running := v1alpha1.AgentInstanceSpec{Running: true}
	phase, msg := observePhase(running, sts, pod(4*time.Minute), now, 5*time.Minute)
	if phase != v1alpha1.PhasePending || msg != MessageWaitingForScheduling+"0/3 nodes: Insufficient memory" {
		t.Fatalf("waiting: %s %q", phase, msg)
	}
	phase, msg = observePhase(running, sts, pod(5*time.Minute), now, 5*time.Minute)
	if phase != v1alpha1.PhaseFailed || !strings.HasPrefix(msg, MessageUnschedulable) || !strings.Contains(msg, "Insufficient memory") {
		t.Fatalf("timed out: %s %q", phase, msg)
	}
	if r := (Result{Phase: phase, Message: msg}); !r.Unschedulable() {
		t.Fatalf("result %+v should be unschedulable", r)
	}
	if r := (Result{Phase: v1alpha1.PhaseFailed, Message: "CrashLoopBackOff: back-off"}); r.Unschedulable() {
		t.Fatalf("result %+v is not unschedulable", r)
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

func TestObserveEphemeralPhase(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	pod := func(hash string, mutate func(*corev1.Pod)) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{AnnotationPodSpecHash: hash}}}
		if mutate != nil {
			mutate(p)
		}
		return p
	}
	ready := func(p *corev1.Pod) {
		p.Status.Conditions = append(p.Status.Conditions, corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue})
	}
	running := v1alpha1.AgentInstanceSpec{Running: true, Ephemeral: true}
	stopped := v1alpha1.AgentInstanceSpec{Running: false, Ephemeral: true}
	cases := []struct {
		name  string
		spec  v1alpha1.AgentInstanceSpec
		pod   *corev1.Pod
		phase string
	}{
		{"stopped without pod", stopped, nil, v1alpha1.PhaseStopped},
		{"stopping with pod still present", stopped, pod("h1", ready), v1alpha1.PhasePending},
		{"running without pod", running, nil, v1alpha1.PhasePending},
		{"running with stale spec hash", running, pod("old", ready), v1alpha1.PhasePending},
		{"running terminating pod", running, pod("h1", func(p *corev1.Pod) { ready(p); p.DeletionTimestamp = &metav1.Time{} }), v1alpha1.PhasePending},
		{"running evicted pod", running, pod("h1", func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed; p.Status.Reason = "Evicted" }), v1alpha1.PhaseFailed},
		{"running image pull error", running, pod("h1", func(p *corev1.Pod) {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}}
		}), v1alpha1.PhaseFailed},
		{"running unschedulable within timeout", running, pod("h1", func(p *corev1.Pod) {
			p.CreationTimestamp = metav1.NewTime(now.Add(-time.Minute))
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: "0/2 nodes"}}
		}), v1alpha1.PhasePending},
		{"running unschedulable past timeout", running, pod("h1", func(p *corev1.Pod) {
			p.CreationTimestamp = metav1.NewTime(now.Add(-11 * time.Minute))
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: "0/2 nodes"}}
		}), v1alpha1.PhaseFailed},
		{"running ready pod matching hash", running, pod("h1", ready), v1alpha1.PhaseRunning},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, msg := observeEphemeralPhase(c.spec, "h1", c.pod, now, DefaultScheduleTimeout)
			if got != c.phase {
				t.Fatalf("phase = %s (%s), want %s", got, msg, c.phase)
			}
		})
	}
}
