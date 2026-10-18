package domain

import (
	"slices"
	"time"
)

// ReclaimNotice 是实例上已发出的回收提醒（需求文档 §5.3.4）。Ref 是提醒针对的最近活跃时间：实例再次活跃后与当前值不同，
// 已发的提醒作废。
type ReclaimNotice struct {
	Ref time.Time
	Day int64
	At  time.Time
	Set bool
}

// ReclaimStep 是回收检查的结论。
type ReclaimStep int

const (
	// ReclaimNone 表示还没到提醒或回收的时间。
	ReclaimNone ReclaimStep = iota
	// ReclaimNotify 表示要发出到期前 Day 天的提醒。
	ReclaimNotify
	// ReclaimNow 表示开始回收。
	ReclaimNow
)

// ReclaimSince 是回收计时的起点：最近一次访问，没有访问时为创建时间（需求文档 §5.3.4"自 last_active_at 起算"）。
func ReclaimSince(lastActive *time.Time, created time.Time) time.Time {
	if lastActive != nil && lastActive.After(created) {
		return lastActive.UTC()
	}
	return created.UTC()
}

const day = 24 * time.Hour

// PlanReclaim 判定一个休眠或停止的实例现在应当发提醒、回收还是什么都不做。到期时间为 since + reclaim_after；到期前
// reclaim_notice_days 中的每个时间点各提醒一次（同时越过多个时间点时只发最近的一次）。为保证所有者在回收前收到提醒，
// 最后一次（天数最小的）提醒发出后至少经过该天数才回收：提醒晚发（例如策略刚修改、实例刚停止）时回收相应推迟。
// 没有配置提醒时到期即回收。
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
	// 已越过、且比已发提醒更晚的时间点中最近的一个。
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
