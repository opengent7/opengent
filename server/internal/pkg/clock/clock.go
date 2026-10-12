// Package clock 提供可注入的时间源，便于测试空闲、过期、锁定等定时逻辑（AGENTS.md §3.7）。
package clock

import "time"

// Clock 返回当前时间。
type Clock interface {
	Now() time.Time
}

// Real 是系统时钟，始终返回 UTC 时间。
type Real struct{}

// Now 返回当前 UTC 时间。
func (Real) Now() time.Time { return time.Now().UTC() }
