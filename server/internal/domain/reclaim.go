package domain

import (
	"slices"
	"time"
)

// Ref 绑定当时的最近活跃时间，实例再次活跃后旧提醒自动作废。
type ReclaimNotice struct {
	Ref time.Time
	Day int64
	At  time.Time
	Set bool
}

type ReclaimStep int

const (
	ReclaimNone ReclaimStep = iota
	ReclaimNotify
	ReclaimNow
)

func ReclaimSince(lastActive *time.Time, created time.Time) time.Time {
	if lastActive != nil && lastActive.After(created) {
		return lastActive.UTC()
	}
	return created.UTC()
}

const day = 24 * time.Hour

// 数据保护：最小天数提醒发出后须至少再等该天数才回收（提醒晚发时回收顺延）；无提醒配置则到期即回收。
func PlanReclaim(since time.Time, p Lifecycle, notice ReclaimNotice, now time.Time) (ReclaimStep, int64) {
	due := since.Add(time.Duration(p.ReclaimAfterDays) * day)
	var days []int64
	for _, d := range p.ReclaimNoticeDays {
		if d > 0 && !slices.Contains(days, d) {
			days = append(days, d)
		}
	}
	valid := notice.Set && notice.Ref.Equal(since)
	sent := int64(-1)
	if valid {
		sent = notice.Day
	}
	next := int64(-1)
	for _, d := range days {
		if !now.Before(due.Add(-time.Duration(d)*day)) && (sent < 0 || d < sent) && (next < 0 || d < next) {
			next = d
		}
	}
	if next >= 0 {
		return ReclaimNotify, next
	}
	if now.Before(due) {
		return ReclaimNone, 0
	}
	if len(days) == 0 {
		return ReclaimNow, 0
	}
	last := slices.Min(days)
	if valid && notice.Day == last && !now.Before(notice.At.Add(time.Duration(last)*day)) {
		return ReclaimNow, 0
	}
	return ReclaimNone, 0
}
