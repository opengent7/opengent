package domain

import (
	"errors"
	"hash/fnv"
	"time"
)

// 沙箱平台单次运行上限前的计划内重启（M7-5，plan-m7-sandbox-drivers.md 第四节第 5 点，用户待确认第 100 项）：E2B Pro 与
// Vercel 的一次会话最长 24 小时，到上限时平台暂停或停止沙箱，正在运行的任务被打断、实例在控制面看来仍是运行中。控制器在
// 上限前的一段窗口内、实例空闲时做一次计划内的重启（停止 + 启动，会话随之重置）；到"上限 − 强制余量"仍不空闲时排空后
// 强制重启并通知所有者。

// SessionRestartAction 是对一个运行中实例的判定结果。
type SessionRestartAction string

const (
	// SessionRestartNone 表示本次不重启（不在窗口内、仍在使用，或会话上限未知）。
	SessionRestartNone SessionRestartAction = "none"
	// SessionRestartWhenIdle 表示实例在窗口内且空闲：现在做计划内重启。
	SessionRestartWhenIdle SessionRestartAction = "restart_when_idle"
	// SessionRestartForce 表示已到强制重启时间（或上限已过）：不论是否空闲都重启。
	SessionRestartForce SessionRestartAction = "force_restart"
)

// 不重启的原因（日志与测试用）。
const (
	// SessionReasonUnknownDeadline 表示会话截止时间未知，无法规划轮换。
	SessionReasonUnknownDeadline = "deadline_unknown"
	// SessionReasonBeforeWindow 表示尚未进入会话轮换窗口。
	SessionReasonBeforeWindow = "before_window"
	// SessionReasonRecentAccess 表示实例最近仍有访问，不宜轮换。
	SessionReasonRecentAccess = "recent_access"
	// SessionReasonNeedActivity 表示需要补充实例活动信息才能判断轮换。
	SessionReasonNeedActivity = "activity_needed"
	// SessionReasonActivityUnknown 表示无法确定实例活动情况。
	SessionReasonActivityUnknown = "activity_unknown"
	// SessionReasonActiveRun 表示仍有 Agent 任务正在执行。
	SessionReasonActiveRun = "active_run"
	// SessionReasonTerminal 表示仍有终端进程运行。
	SessionReasonTerminal = "terminal_process"
	// SessionReasonIDE 表示仍有 IDE 连接。
	SessionReasonIDE = "ide_connection"
	// SessionReasonPendingApproval 表示仍有等待用户审批的操作。
	SessionReasonPendingApproval = "pending_approval"
	// SessionReasonScheduledTask 表示近期存在待执行的计划任务。
	SessionReasonScheduledTask = "scheduled_task_soon"
	// SessionReasonIdle 表示实例空闲，允许会话轮换。
	SessionReasonIdle = "idle"
	// SessionReasonForceWindow 表示已进入强制轮换窗口。
	SessionReasonForceWindow = "force_window"
	// SessionReasonDeadlinePassed 表示沙箱会话截止时间已经过去。
	SessionReasonDeadlinePassed = "deadline_passed"
)

// sessionScheduledRunHold 是 T3 定时任务即将运行时不重启的时长（与空闲休眠相同，idle.go 的 scheduledRunHold）。
const sessionScheduledRunHold = 15 * time.Minute

// SessionRestartPolicy 是计划内重启的时间参数（配置 sandbox.session_*，默认值见 DefaultSessionRestartPolicy）。
type SessionRestartPolicy struct {
	// IdleWindow 是上限前开始寻找空闲时机的时长（默认 30 分钟）。
	IdleWindow time.Duration
	// ForceMargin 是上限前强制重启的余量（默认 5 分钟）：留给排空、停止与平台快照。
	ForceMargin time.Duration
	// IdleQuiet 是判定空闲所需的无访问时长（默认 10 分钟）：最近仍经 Gateway 访问的实例视为有人在用。
	IdleQuiet time.Duration
	// Jitter 把窗口起点按实例错开最多这么久（默认 10 分钟）：同时启动的大批实例不会在同一分钟一起重启。
	Jitter time.Duration
}

// DefaultSessionRestartPolicy 返回默认参数（用户待确认第 100 项：上限前 30 分钟起空闲时重启、上限前 5 分钟强制）。
func DefaultSessionRestartPolicy() SessionRestartPolicy {
	return SessionRestartPolicy{IdleWindow: 30 * time.Minute, ForceMargin: 5 * time.Minute, IdleQuiet: 10 * time.Minute, Jitter: 10 * time.Minute}
}

// ErrInvalidSessionRestartPolicy 表示参数不能保证"先窗口、后强制"。
var ErrInvalidSessionRestartPolicy = errors.New("invalid session restart policy")

// Validate 校验参数：强制余量至少 1 分钟；错开后的窗口起点必须早于强制时间（IdleWindow > ForceMargin + Jitter）；
// 无访问时长与错开不为负。
func (p SessionRestartPolicy) Validate() error {
	switch {
	case p.ForceMargin < time.Minute:
		return errors.Join(ErrInvalidSessionRestartPolicy, errors.New("the forced restart margin must be at least 1m"))
	case p.IdleQuiet < 0 || p.Jitter < 0:
		return errors.Join(ErrInvalidSessionRestartPolicy, errors.New("the idle quiet period and the jitter must not be negative"))
	case p.IdleWindow <= p.ForceMargin+p.Jitter:
		return errors.Join(ErrInvalidSessionRestartPolicy, errors.New("the idle restart window must be longer than the forced margin plus the jitter"))
	}
	return nil
}

// Plan 返回会话上限 deadline 对应的计划内重启时间 plannedAt（窗口起点，按 key 确定地错开）与强制重启时间 forceAt。
// key 通常是实例 ID：同一实例每次计算结果相同。
func (p SessionRestartPolicy) Plan(deadline time.Time, key string) (plannedAt, forceAt time.Time) {
	forceAt = deadline.Add(-p.ForceMargin)
	plannedAt = deadline.Add(-p.IdleWindow)
	if p.Jitter >= time.Second {
		h := fnv.New32a()
		_, _ = h.Write([]byte(key))
		plannedAt = plannedAt.Add(time.Duration(int64(h.Sum32())%int64(p.Jitter/time.Second)) * time.Second)
	}
	if !plannedAt.Before(forceAt) {
		plannedAt = forceAt
	}
	return plannedAt, forceAt
}

// SessionActivity 是实例内的活跃度（Runtime Agent 的 GET /v1/activity，D-030）中判定能否重启所需的部分。
type SessionActivity struct {
	// Known 为 false 表示 Runtime Agent 读不到 T3 或进程状态：按"在使用"处理。
	Known             bool
	ActiveRuns        int
	TerminalProcesses int
	IDEConnections    int
	PendingApproval   bool
	// NextScheduledRunAt 是 T3 定时任务的最早下次运行时间（没有时为 nil）。
	NextScheduledRunAt *time.Time
}

// SessionRestartInput 是一次判定的输入。
type SessionRestartInput struct {
	// Deadline 是当前会话的硬上限；零值表示未知（驱动没有报告），不重启。
	Deadline time.Time
	Now      time.Time
	// Key 用于窗口起点的错开（实例 ID）。
	Key string
	// LastAccess 是最近一次访问或转为运行的时间（last_active_at 与 state_changed_at 中较晚者）。
	LastAccess time.Time
	// Activity 是实例内的活跃度；为 nil 表示尚未查询（判定需要时返回 NeedActivity）。
	Activity *SessionActivity
}

// SessionRestartDecision 是判定结果。
type SessionRestartDecision struct {
	Action SessionRestartAction
	// Reason 说明判定（SessionReason*）。
	Reason string
	// PlannedAt 与 ForceAt 见 SessionRestartPolicy.Plan；会话上限未知时为零值。
	PlannedAt, ForceAt time.Time
	// NeedActivity 表示实例在窗口内且没有最近的访问，需要查询实例内活跃度后再判定一次。
	NeedActivity bool
}

// DecideSessionRestart 判定是否在会话上限前重启运行中的实例（纯函数，时间由调用方注入）：
//   - 上限未知、或还没到窗口起点：不重启；
//   - 到达强制时间（含上限已过）：强制重启；
//   - 窗口内：最近 IdleQuiet 内有访问则不重启；否则需要实例内活跃度，空闲（没有进行中的回合、终端前台进程、IDE 连接、
//     待处理的权限确认，15 分钟内没有定时任务，活跃度可读）时重启。
func DecideSessionRestart(p SessionRestartPolicy, in SessionRestartInput) SessionRestartDecision {
	if in.Deadline.IsZero() {
		return SessionRestartDecision{Action: SessionRestartNone, Reason: SessionReasonUnknownDeadline}
	}
	d := SessionRestartDecision{Action: SessionRestartNone}
	d.PlannedAt, d.ForceAt = p.Plan(in.Deadline, in.Key)
	switch {
	case !in.Now.Before(in.Deadline):
		d.Action, d.Reason = SessionRestartForce, SessionReasonDeadlinePassed
		return d
	case !in.Now.Before(d.ForceAt):
		d.Action, d.Reason = SessionRestartForce, SessionReasonForceWindow
		return d
	case in.Now.Before(d.PlannedAt):
		d.Reason = SessionReasonBeforeWindow
		return d
	case in.Now.Sub(in.LastAccess) < p.IdleQuiet:
		d.Reason = SessionReasonRecentAccess
		return d
	case in.Activity == nil:
		d.Reason, d.NeedActivity = SessionReasonNeedActivity, true
		return d
	}
	if reason := sessionBusy(*in.Activity, in.Now); reason != "" {
		d.Reason = reason
		return d
	}
	d.Action, d.Reason = SessionRestartWhenIdle, SessionReasonIdle
	return d
}

func sessionBusy(a SessionActivity, now time.Time) string {
	switch {
	case !a.Known:
		return SessionReasonActivityUnknown
	case a.ActiveRuns > 0:
		return SessionReasonActiveRun
	case a.TerminalProcesses > 0:
		return SessionReasonTerminal
	case a.IDEConnections > 0:
		return SessionReasonIDE
	case a.PendingApproval:
		return SessionReasonPendingApproval
	case a.NextScheduledRunAt != nil && a.NextScheduledRunAt.Sub(now) < sessionScheduledRunHold:
		return SessionReasonScheduledTask
	}
	return ""
}
