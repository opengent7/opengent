package domain

import "testing"

func TestDecideRebuildCapture(t *testing.T) {
	tests := []struct {
		name string
		in   RebuildCaptureInput
		want RebuildCaptureOutcome
	}{
		{"failed sandbox with a snapshot falls back to fresh volumes", RebuildCaptureInput{StateFailed, true, true, false}, RebuildCaptureFallback},
		{"failed sandbox without a snapshot is refused", RebuildCaptureInput{StateFailed, true, false, false}, RebuildCaptureRefuse},
		{"failed node instance keeps the old behaviour", RebuildCaptureInput{StateFailed, false, true, false}, RebuildCaptureFail},
		{"failed node instance without snapshot", RebuildCaptureInput{StateFailed, false, false, false}, RebuildCaptureFail},
		// 租户要求确认（待确认第 30 项）：只在本来会回退时才需要确认；没有快照、不能保留卷时的结果不变。
		{"fallback that needs confirmation", RebuildCaptureInput{StateFailed, true, true, true}, RebuildCaptureNeedsConfirmation},
		{"no snapshot is refused even when confirmation is required", RebuildCaptureInput{StateFailed, true, false, true}, RebuildCaptureRefuse},
		{"node instance ignores the confirmation setting", RebuildCaptureInput{StateFailed, false, true, true}, RebuildCaptureFail},
	}
	for _, from := range []InstanceState{StateRunning, StateHibernated, StateStopped, StateUnavailable} {
		for _, keeps := range []bool{true, false} {
			for _, snap := range []bool{true, false} {
				for _, confirm := range []bool{true, false} {
					tests = append(tests, struct {
						name string
						in   RebuildCaptureInput
						want RebuildCaptureOutcome
					}{"readable " + string(from), RebuildCaptureInput{from, keeps, snap, confirm}, RebuildCaptureFail})
				}
			}
		}
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := DecideRebuildCapture(tc.in); got != tc.want {
				t.Fatalf("DecideRebuildCapture(%+v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}
