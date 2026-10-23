package service

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/k8s"
)

func TestNewK8sWarnings(t *testing.T) {
	warn := k8s.CheckWarning{Code: k8s.WarningCustomImagePullSecret, Message: "re-apply the RBAC manifest"}
	healthy := func(ws ...k8s.CheckWarning) k8s.CheckResult { return k8s.CheckResult{Reachable: true, Warnings: ws} }
	unhealthy := func(ws ...k8s.CheckWarning) k8s.CheckResult {
		return k8s.CheckResult{Reachable: true, Missing: []string{"create statefulsets.apps"}, Warnings: ws}
	}
	for _, tc := range []struct {
		name        string
		before, now k8s.CheckResult
		want        int
	}{
		{"appears on a healthy cluster", healthy(), healthy(warn), 1},
		{"already notified", healthy(warn), healthy(warn), 0},
		{"cleared", healthy(warn), healthy(), 0},
		{"unhealthy clusters get the failure notice only", healthy(), unhealthy(warn), 0},
		{"still missing after recovering", unhealthy(warn), healthy(warn), 1},
		{"first check", k8s.CheckResult{}, healthy(warn), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := newK8sWarnings(tc.before, tc.now); len(got) != tc.want {
				t.Fatalf("got %v, want %d", got, tc.want)
			}
		})
	}
}
