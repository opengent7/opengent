package domain

import "time"

// 定时快照的取值范围（需求文档 §5.3.7，M5 P1）。
const (
	// MinSnapshotIntervalHours 是定时快照的最小间隔小时数。
	MinSnapshotIntervalHours = 6
	// MaxSnapshotIntervalHours 是定时快照的最大间隔小时数。
	MaxSnapshotIntervalHours = 720
	// DefaultSnapshotRetain 是定时快照默认保留份数。
	DefaultSnapshotRetain = 7
	// MaxSnapshotRetain 是定时快照最多保留份数。
	MaxSnapshotRetain = 30
	// ScheduledSnapshotIdle 是运行中的实例可以做定时快照前需要的无访问时长：快照会排空并短暂停止 T3。
	ScheduledSnapshotIdle = 30 * time.Minute
)

// ScheduledSnapshotInput 是判断实例是否需要定时快照的输入。
type ScheduledSnapshotInput struct {
	IntervalHours int64
	Running       bool
	// LastActive 是最近一次访问；LastSnapshot 是最近一份可用快照（任何类型）的完成时间。nil 表示没有。
	LastActive, LastSnapshot *time.Time
	Created                  time.Time
}

// ScheduledSnapshotDue 判断是否现在做定时快照：间隔已过（从最近一份快照，或没有快照时从创建算起），之后有过访问
// （没有变化的实例不重复快照），运行中的实例还需要空闲 ScheduledSnapshotIdle。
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
