package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
)

// 数据安全红线：任一分支均不得在数据未保全时删除原卷。
type RebuildCaptureOutcome int

const (
	RebuildCaptureFail RebuildCaptureOutcome = iota + 1
	// 无可恢复快照时保留原资源与卷不动，等待人工导出或修复。
	RebuildCaptureRefuse
	// 恢复到新卷并仅删计算资源，原卷保留不动以便人工找回快照后的写入。
	RebuildCaptureFallback
	RebuildCaptureNeedsConfirmation
)

type RebuildCaptureInput struct {
	From InstanceState
	// 目标支持仅删计算资源、保留原卷并挂新卷（如 OpenSandbox）。
	KeepsData           bool
	HasSnapshot         bool
	RequireConfirmation bool
}

// 仅 Failed 实例允许回退历史快照；其他状态快照失败多为暂态故障，严禁覆盖仍可读数据。
func DecideRebuildCapture(in RebuildCaptureInput) RebuildCaptureOutcome {
	switch {
	case in.From != StateFailed || !in.KeepsData:
		return RebuildCaptureFail
	case !in.HasSnapshot:
		return RebuildCaptureRefuse
	case in.RequireConfirmation:
		return RebuildCaptureNeedsConfirmation
	}
	return RebuildCaptureFallback
}

const (
	RebuildWarningNoSnapshot           = "no_snapshot"
	RebuildWarningConfirmationRequired = "confirmation_required"
	RebuildWarningVolumesNotRetained   = "volumes_not_retained"
)

type InstanceRebuildWarning struct {
	Code                string     `json:"code"`
	Reason              string     `json:"reason"`
	SnapshotID          string     `json:"snapshot_id,omitempty"`
	SnapshotCompletedAt *time.Time `json:"snapshot_completed_at,omitempty"`
	OperationID         string     `json:"operation_id,omitempty"`
	OccurredAt          time.Time  `json:"occurred_at"`
}

func MarshalRebuildWarning(w InstanceRebuildWarning) []byte {
	w.OccurredAt = w.OccurredAt.UTC()
	if w.SnapshotCompletedAt != nil {
		at := w.SnapshotCompletedAt.UTC()
		w.SnapshotCompletedAt = &at
	}
	b, _ := json.Marshal(w)
	return b
}

func ParseRebuildWarning(raw []byte) (*InstanceRebuildWarning, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var w InstanceRebuildWarning
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, fmt.Errorf("parse rebuild_warning: %w", err)
	}
	if w.Code == "" {
		return nil, nil
	}
	return &w, nil
}
