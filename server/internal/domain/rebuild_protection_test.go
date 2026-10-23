package domain

import "testing"

func TestDecideRebuildCapture(t *testing.T) {
	tests := []struct {
		name string
		in   RebuildCaptureInput
		want RebuildCaptureOutcome
	}{
		{"failed sandbox with a snapshot falls back to fresh volumes", RebuildCaptureInput{StateFailed, true, true}, RebuildCaptureFallback},
		{"failed sandbox without a snapshot is refused", RebuildCaptureInput{StateFailed, true, false}, RebuildCaptureRefuse},
		{"failed node instance keeps the old behaviour", RebuildCaptureInput{StateFailed, false, true}, RebuildCaptureFail},
		{"failed node instance without snapshot", RebuildCaptureInput{StateFailed, false, false}, RebuildCaptureFail},
	}
	for _, from := range []InstanceState{StateRunning, StateHibernated, StateStopped, StateUnavailable} {
		for _, keeps := range []bool{true, false} {
			for _, snap := range []bool{true, false} {
				tests = append(tests, struct {
					name string
					in   RebuildCaptureInput
					want RebuildCaptureOutcome
				}{"readable " + string(from), RebuildCaptureInput{from, keeps, snap}, RebuildCaptureFail})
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
