package domain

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
