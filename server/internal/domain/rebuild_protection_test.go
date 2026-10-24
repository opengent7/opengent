package domain

import (
	"strings"
	"testing"
	"time"
)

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

// TestRebuildWarningRoundTrip 覆盖 t3code#57：保存的重建保护结果可以读回（时间为 UTC，快照时间可选），空值与没有代码的值
// 读成 nil，未知键被忽略。
func TestRebuildWarningRoundTrip(t *testing.T) {
	at := time.Date(2026, 10, 24, 9, 30, 0, 0, time.FixedZone("CST", 8*3600))
	snapAt := at.Add(-time.Hour)
	raw := MarshalRebuildWarning(InstanceRebuildWarning{
		Code: "rebuild_data_not_protected", Reason: RebuildWarningConfirmationRequired, SnapshotID: "snp_1",
		SnapshotCompletedAt: &snapAt, OperationID: "op_1", OccurredAt: at,
	})
	if !strings.Contains(string(raw), `"snapshot_completed_at":"2026-10-24T00:30:00Z"`) || !strings.Contains(string(raw), `"occurred_at":"2026-10-24T01:30:00Z"`) {
		t.Fatalf("times are not stored in UTC: %s", raw)
	}
	w, err := ParseRebuildWarning(raw)
	if err != nil || w == nil || w.Code != "rebuild_data_not_protected" || w.Reason != RebuildWarningConfirmationRequired ||
		w.SnapshotID != "snp_1" || w.OperationID != "op_1" || !w.OccurredAt.Equal(at) || w.SnapshotCompletedAt == nil ||
		!w.SnapshotCompletedAt.Equal(snapAt) {
		t.Fatalf("round trip = %+v, %v", w, err)
	}
	raw = MarshalRebuildWarning(InstanceRebuildWarning{Code: "rebuild_data_not_protected", Reason: RebuildWarningNoSnapshot, OccurredAt: at})
	if strings.Contains(string(raw), "snapshot_") {
		t.Fatalf("empty snapshot fields must be omitted: %s", raw)
	}
	if w, err := ParseRebuildWarning(raw); err != nil || w == nil || w.SnapshotCompletedAt != nil || w.SnapshotID != "" {
		t.Fatalf("no-snapshot warning = %+v, %v", w, err)
	}
	for _, raw := range []string{"", "  ", "null", "{}", `{"reason":"no_snapshot"}`} {
		if w, err := ParseRebuildWarning([]byte(raw)); err != nil || w != nil {
			t.Fatalf("ParseRebuildWarning(%q) = %+v, %v; want nil", raw, w, err)
		}
	}
	if w, err := ParseRebuildWarning([]byte(`{"code":"rebuild_data_not_protected","reason":"r","future":true}`)); err != nil || w == nil {
		t.Fatalf("unknown keys must be ignored: %+v, %v", w, err)
	}
	if _, err := ParseRebuildWarning([]byte(`{`)); err == nil {
		t.Fatal("invalid JSON must be reported")
	}
}
