package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
)

type RebuildCaptureOutcome int

const (
	RebuildCaptureFail RebuildCaptureOutcome = iota + 1
	RebuildCaptureRefuse
	RebuildCaptureFallback
	RebuildCaptureNeedsConfirmation
)

type RebuildCaptureInput struct {
	From                InstanceState
	KeepsData           bool
	HasSnapshot         bool
	RequireConfirmation bool
}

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
