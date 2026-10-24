package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
)

// RebuildCaptureOutcome 是重建前快照未能完成时的处理方式（D-079）。任何一种都不会在当前数据未保全时删除它。
type RebuildCaptureOutcome int

const (
	// RebuildCaptureFail 表示操作失败（SNAPSHOT_FAILED），不删除任何数据。原数据仍可读取的实例不能被历史快照替换，
	// 稍后可以重试重建。
	RebuildCaptureFail RebuildCaptureOutcome = iota + 1
	// RebuildCaptureRefuse 表示操作失败（DATA_NOT_PROTECTED）。实例已失败且无法读取，又没有可恢复的快照：保留原资源
	// 与卷不动，等待管理员人工导出或修复。
	RebuildCaptureRefuse
	// RebuildCaptureFallback 表示从已有的可用快照恢复到新的一组持久卷；原卷保持不动（只删除计算资源），之后的写入仍在
	// 原卷中，可人工找回。
	RebuildCaptureFallback
	// RebuildCaptureNeedsConfirmation 表示可以回退但租户要求确认（rebuild_snapshot_fallback=require_confirmation，待确认第
	// 30 项）而这次重建没有确认：操作失败（SNAPSHOT_FALLBACK_NOT_CONFIRMED），不删除任何数据；成员再次发起并确认后才回退。
	RebuildCaptureNeedsConfirmation
)

// RebuildCaptureInput 是判断所需的事实。
type RebuildCaptureInput struct {
	// From 是重建前的实例状态。
	From InstanceState
	// KeepsData 表示目标可以只删除计算资源、保留原卷并换用新卷（沙箱目标的 OpenSandbox 驱动）。
	KeepsData bool
	// HasSnapshot 表示有可恢复的快照（显式指定的，或实例最近一份可用快照）。
	HasSnapshot bool
	// RequireConfirmation 表示回退需要确认而这次重建没有确认（操作上的 rebuild_fallback_allowed 为 false）。
	RequireConfirmation bool
}

// DecideRebuildCapture 决定重建前快照失败后的处理。只有已失败（Failed）的实例才可能"无法读取"：其他状态下快照失败多为
// 暂时问题（对象存储、网络），不能用历史快照替换一个仍能读取的实例。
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

// 重建被拒绝（rebuild_data_not_protected）的原因，与 instance.warning 的 data.reason 相同。
const (
	// RebuildWarningNoSnapshot：无法备份当前数据，也没有可恢复的快照（DATA_NOT_PROTECTED）。
	RebuildWarningNoSnapshot = "no_snapshot"
	// RebuildWarningConfirmationRequired：可以从 SnapshotID 恢复，但租户要求确认（SNAPSHOT_FALLBACK_NOT_CONFIRMED）。
	RebuildWarningConfirmationRequired = "confirmation_required"
	// RebuildWarningVolumesNotRetained：Provider 删除沙箱时无法保留原卷（DATA_NOT_PROTECTED）。
	RebuildWarningVolumesNotRetained = "volumes_not_retained"
)

// InstanceRebuildWarning 是保存在实例上的最近一次重建数据保护结果（agent_instances.rebuild_warning，t3code#57）：重建被拒绝
// 时与 instance.warning 同时写入，离线的客户端据此提供"从某时刻的快照恢复"（再次重建并确认）。发起新的重建或重建成功时
// 清除。Code 目前只有 rebuild_data_not_protected；Reason 见 RebuildWarning*。
type InstanceRebuildWarning struct {
	Code                string     `json:"code"`
	Reason              string     `json:"reason"`
	SnapshotID          string     `json:"snapshot_id,omitempty"`
	SnapshotCompletedAt *time.Time `json:"snapshot_completed_at,omitempty"`
	OperationID         string     `json:"operation_id,omitempty"`
	OccurredAt          time.Time  `json:"occurred_at"`
}

// MarshalRebuildWarning 返回 rebuild_warning 的 JSON（时间为 UTC）。
func MarshalRebuildWarning(w InstanceRebuildWarning) []byte {
	w.OccurredAt = w.OccurredAt.UTC()
	if w.SnapshotCompletedAt != nil {
		at := w.SnapshotCompletedAt.UTC()
		w.SnapshotCompletedAt = &at
	}
	b, _ := json.Marshal(w) // 只含字符串与时间，不会失败
	return b
}

// ParseRebuildWarning 解析 rebuild_warning；为空或没有代码时返回 nil（忽略未知键）。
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
