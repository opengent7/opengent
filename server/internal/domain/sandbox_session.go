package domain

import (
	"errors"
	"hash/fnv"
	"time"
)

// E2B Pro / Vercel 单次会话硬上限 24h（超时强停）；窗口内空闲重启，到强制余量则排空强重启。

type SessionRestartAction string

const (
	SessionRestartNone     SessionRestartAction = "none"
	SessionRestartWhenIdle SessionRestartAction = "restart_when_idle"
	SessionRestartForce    SessionRestartAction = "force_restart"
)

const (
	SessionReasonUnknownDeadline   = "deadline_unknown"
	SessionReasonBeforeWindow      = "before_window"
	SessionReasonRecentAccess      = "recent_access"
	SessionReasonNeedActivity      = "activity_needed"
	SessionReasonActivityUnknown   = "activity_unknown"
	SessionReasonActiveRun         = "active_run"
	SessionReasonQueuedRun         = "queued_run"
	SessionReasonBackgroundTask    = "background_task"
	SessionReasonOutstandingEffect = "outstanding_effect"
	SessionReasonActiveWorkflow    = "active_workflow"
	SessionReasonScheduledRunning  = "active_scheduled_task"
	SessionReasonTerminal          = "terminal_process"
	SessionReasonIDE               = "ide_connection"
	SessionReasonPendingApproval   = "pending_approval"
	SessionReasonScheduledTask     = "scheduled_task_soon"
	SessionReasonIdle              = "idle"
	SessionReasonForceWindow       = "force_window"
	SessionReasonDeadlinePassed    = "deadline_passed"
)

// 须与 idle.go 的 scheduledRunHold 保持一致。
const sessionScheduledRunHold = 15 * time.Minute

type SessionRestartPolicy struct {
	IdleWindow  time.Duration
	ForceMargin time.Duration
	IdleQuiet   time.Duration
	Jitter      time.Duration
}

func DefaultSessionRestartPolicy() SessionRestartPolicy {
	return SessionRestartPolicy{IdleWindow: 30 * time.Minute, ForceMargin: 5 * time.Minute, IdleQuiet: 10 * time.Minute, Jitter: 10 * time.Minute}
}

var ErrInvalidSessionRestartPolicy = errors.New("invalid session restart policy")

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

type SessionActivity struct {
	// 为 false（读不到状态）时按使用中处理，避免误重启。
	Known                bool
	ActiveRuns           int
	QueuedRuns           int
	BackgroundTasks      int
	OutstandingEffects   int
	ActiveWorkflows      int
	ActiveScheduledTasks int
	TerminalProcesses    int
	IDEConnections       int
	PendingApproval      bool
	NextScheduledRunAt   *time.Time
}

type SessionRestartInput struct {
	Deadline   time.Time
	Now        time.Time
	Key        string
	LastAccess time.Time
	Activity   *SessionActivity
}

type SessionRestartDecision struct {
	Action             SessionRestartAction
	Reason             string
	PlannedAt, ForceAt time.Time
	NeedActivity       bool
}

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
	case a.QueuedRuns > 0:
		return SessionReasonQueuedRun
	case a.BackgroundTasks > 0:
		return SessionReasonBackgroundTask
	case a.OutstandingEffects > 0:
		return SessionReasonOutstandingEffect
	case a.ActiveWorkflows > 0:
		return SessionReasonActiveWorkflow
	case a.ActiveScheduledTasks > 0:
		return SessionReasonScheduledRunning
	case a.TerminalProcesses > 0:
		return SessionReasonTerminal
	case a.IDEConnections > 0:
		return SessionReasonIDE
	case a.PendingApproval:
		return SessionReasonPendingApproval
	case a.NextScheduledRunAt != nil &&
		a.NextScheduledRunAt.Sub(now) >= -sessionScheduledRunHold &&
		a.NextScheduledRunAt.Sub(now) < sessionScheduledRunHold:
		return SessionReasonScheduledTask
	}
	return ""
}
