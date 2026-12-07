package domain

import "time"

const (
	MinSnapshotIntervalHours = 6
	MaxSnapshotIntervalHours = 720
	DefaultSnapshotRetain    = 7
	MaxSnapshotRetain        = 30
	// 快照会排空并短暂停止 T3，运行中实例须空闲满此时长才触发。
	ScheduledSnapshotIdle = 30 * time.Minute
)

type ScheduledSnapshotInput struct {
	IntervalHours            int64
	Running                  bool
	LastActive, LastSnapshot *time.Time
	Created                  time.Time
}

func ScheduledSnapshotDue(in ScheduledSnapshotInput, now time.Time) bool {
	if in.IntervalHours <= 0 {
		return false
	}
	interval := time.Duration(in.IntervalHours) * time.Hour
	if in.LastSnapshot != nil {
		if now.Sub(*in.LastSnapshot) < interval {
			return false
		}
		if in.LastActive == nil || !in.LastActive.After(*in.LastSnapshot) {
			return false
		}
	} else if now.Sub(in.Created) < interval {
		return false
	}
	if in.Running && in.LastActive != nil && now.Sub(*in.LastActive) < ScheduledSnapshotIdle {
		return false
	}
	return true
}
