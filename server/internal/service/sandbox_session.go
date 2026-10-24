package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// WarningPlatformSessionLimit 是"实例在沙箱平台的单次运行上限前一直不空闲，已被强制重启"的实例警告代码（M7-5，
// instance.warning 的 data.code；data 另有 session_deadline、operation_id、target_id）。
const WarningPlatformSessionLimit = "platform_session_limit"

// WarningPlatformSessionRestartSoon 是"实例一直不空闲，即将被强制重启"的提前提醒（第 137 项，平台设置
// session_restart_warning_minutes > 0 时；data 另有 forced_restart_at、session_deadline、target_id）。
const WarningPlatformSessionRestartSoon = "platform_session_restart_soon"

// SessionDeadlines 读取实例当前会话的上限（*sandbox.Router 满足）。
type SessionDeadlines interface {
	// SessionDrivers 返回会话有硬上限的驱动名。
	SessionDrivers() []string
	SessionDeadline(ctx context.Context, inst provider.Instance) (time.Time, bool, error)
}

// NotificationRenderer 渲染站内通知的标题与正文（*notify.Notifier 满足）。
type NotificationRenderer interface {
	Render(key, locale string, data map[string]any) (title, body string, err error)
}

// SandboxSessionOptions 是计划内重启的参数（配置 sandbox.session_*）。
type SandboxSessionOptions struct {
	Policy domain.SessionRestartPolicy
	// MaxRestarts 是同一目标上同时进行的重启数上限（含成员发起的重启）：达到时本轮跳过该目标的空闲重启，下一轮再试。
	// 强制重启不受限（错过上限时平台会直接停止沙箱）。默认 5。
	MaxRestarts int
	// Refresh 是重新读取会话上限的间隔（同一次运行内上限不变，定期核对平台侧的变化），默认 15 分钟。
	Refresh time.Duration
}

// SandboxSessionService 在沙箱平台的单次运行上限前计划内重启运行中的实例（M7-5，plan-m7-sandbox-drivers.md 第四节第 5 点，
// 用户待确认第 100 项）：周期任务（lifecycle 的 sandbox_session_sweep，每分钟）读取并记录各实例当前会话的上限，在上限前的
// 窗口内、实例空闲时发起系统重启（排空 → 停止 → 启动：E2B 为暂停 + 恢复，Vercel 为停止快照 + 冷启动，数据保留）；到强制
// 时间仍不空闲则强制重启，发出实例警告 platform_session_limit 并通知所有者。重启与其他变更类操作冲突时下一轮再试。
type SandboxSessionService struct {
	store    Store
	queue    *lifecycle.Queue
	sessions SessionDeadlines
	activity ActivityReader
	audit    *audit.Recorder
	notifier NotificationRenderer
	opts     SandboxSessionOptions
	logger   *slog.Logger
}

// NewSandboxSessionService 创建服务；notifier 为 nil 时不发站内通知（警告与审计照常）。
func NewSandboxSessionService(s Store, q *lifecycle.Queue, sessions SessionDeadlines, activity ActivityReader, rec *audit.Recorder,
	notifier NotificationRenderer, opts SandboxSessionOptions, logger *slog.Logger,
) *SandboxSessionService {
	if opts.Policy == (domain.SessionRestartPolicy{}) {
		opts.Policy = domain.DefaultSessionRestartPolicy() // 未配置（测试直接构造的配置）时用默认值；部署配置已经过校验
	}
	if opts.MaxRestarts <= 0 {
		opts.MaxRestarts = 5
	}
	if opts.Refresh <= 0 {
		opts.Refresh = 15 * time.Minute
	}
	return &SandboxSessionService{store: s, queue: q, sessions: sessions, activity: activity, audit: rec, notifier: notifier, opts: opts, logger: logger}
}

// Policy 返回计划内重启的时间参数（实例接口计算 planned_restart_at 时使用同一组参数）。
func (s *SandboxSessionService) Policy() domain.SessionRestartPolicy { return s.opts.Policy }

// sessionReadConcurrency 是同时读取会话上限的实例数（每个是一次平台 API 读取）。
const sessionReadConcurrency = 8

// SweepSessions 检查一次：刷新运行中实例的会话上限，强制重启到期的实例，再在目标的并发上限内重启窗口内空闲的实例。
// 单个实例的失败只记录日志，不影响其他实例。
func (s *SandboxSessionService) SweepSessions(ctx context.Context, now time.Time) error {
	drivers := s.sessions.SessionDrivers()
	if len(drivers) == 0 {
		return nil
	}
	var insts []sqlc.AgentInstance
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		insts, err = q.ListSessionCappedInstances(ctx, drivers)
		return err
	}); err != nil {
		return fmt.Errorf("list session-capped instances: %w", err)
	}
	if len(insts) == 0 {
		return nil
	}
	s.refreshDeadlines(ctx, insts, now)
	settings, err := s.settings(ctx)
	if err != nil {
		return err
	}

	type candidate struct {
		inst sqlc.AgentInstance
		dec  domain.SessionRestartDecision
	}
	var forced, idle []candidate
	targets := map[string]bool{}
	for _, inst := range insts {
		dec := domain.DecideSessionRestart(s.opts.Policy, s.input(inst, now, nil))
		switch {
		case dec.Action == domain.SessionRestartForce:
			forced = append(forced, candidate{inst, dec})
		case dec.NeedActivity:
			idle = append(idle, candidate{inst, dec})
			s.warnBeforeForce(ctx, inst, settings, now)
		default:
			s.warnBeforeForce(ctx, inst, settings, now)
			continue
		}
		targets[inst.TargetID.String] = true
	}
	if len(forced)+len(idle) == 0 {
		return nil
	}
	restarting, err := s.restartingByTarget(ctx, targets)
	if err != nil {
		return err
	}
	// 越接近上限越先处理。
	byDeadline := func(a, b candidate) int { return a.inst.SessionDeadline.Time.Compare(b.inst.SessionDeadline.Time) }
	slices.SortFunc(forced, byDeadline)
	slices.SortFunc(idle, byDeadline)
	for _, c := range forced {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		started, err := s.restart(ctx, c.inst, c.dec, true, settings, now)
		if err != nil {
			s.logger.WarnContext(ctx, "forced session restart failed", "instance_id", c.inst.ID, "tenant_id", c.inst.TenantID, "error", err)
			continue
		}
		if started {
			restarting[c.inst.TargetID.String]++
		}
	}
	for _, c := range idle {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if restarting[c.inst.TargetID.String] >= s.opts.MaxRestarts {
			s.logger.DebugContext(ctx, "session restart deferred: too many restarts on the target", "instance_id", c.inst.ID,
				"target_id", c.inst.TargetID.String, "restarting", restarting[c.inst.TargetID.String])
			continue
		}
		// 查询实例内活跃度时不持有行锁（网络调用）。
		a, aerr := s.activity.Activity(ctx, c.inst)
		act := sessionActivity(a, aerr)
		dec := domain.DecideSessionRestart(s.opts.Policy, s.input(c.inst, now, &act))
		if dec.Action != domain.SessionRestartWhenIdle {
			s.logger.DebugContext(ctx, "session restart waits for an idle moment", "instance_id", c.inst.ID, "reason", dec.Reason)
			continue
		}
		started, err := s.restart(ctx, c.inst, dec, false, settings, now)
		if err != nil {
			s.logger.WarnContext(ctx, "planned session restart failed", "instance_id", c.inst.ID, "tenant_id", c.inst.TenantID, "error", err)
			continue
		}
		if started {
			restarting[c.inst.TargetID.String]++
		}
	}
	return nil
}

func (s *SandboxSessionService) input(inst sqlc.AgentInstance, now time.Time, act *domain.SessionActivity) domain.SessionRestartInput {
	in := domain.SessionRestartInput{Now: now, Key: inst.ID, LastAccess: inst.StateChangedAt.Time, Activity: act}
	if inst.LastActiveAt.Valid && inst.LastActiveAt.Time.After(in.LastAccess) {
		in.LastAccess = inst.LastActiveAt.Time
	}
	if sessionCurrent(inst) {
		in.Deadline = inst.SessionDeadline.Time.UTC()
	}
	return in
}

// sessionCurrent 报告实例上记录的会话上限属于当前这次运行（在转为当前状态之后读取）。
func sessionCurrent(inst sqlc.AgentInstance) bool {
	return inst.SessionDeadline.Valid && inst.SessionCheckedAt.Valid && !inst.SessionCheckedAt.Time.Before(inst.StateChangedAt.Time)
}

// refreshDeadlines 为记录过期（属于上一次运行、从未读取或超过 Refresh）的实例读取会话上限并记录；读取失败只记录日志，
// 保留原记录（下一轮重试）。insts 中的记录随之更新。
func (s *SandboxSessionService) refreshDeadlines(ctx context.Context, insts []sqlc.AgentInstance, now time.Time) {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(sessionReadConcurrency)
	for i := range insts {
		inst := insts[i]
		stale := !inst.SessionCheckedAt.Valid || inst.SessionCheckedAt.Time.Before(inst.StateChangedAt.Time) ||
			now.Sub(inst.SessionCheckedAt.Time) >= s.opts.Refresh
		if !stale {
			continue
		}
		g.Go(func() error {
			rctx, cancel := context.WithTimeout(gctx, 30*time.Second)
			deadline, ok, err := s.sessions.SessionDeadline(rctx, provider.Instance{ID: inst.ID, TenantID: inst.TenantID, ProjectID: inst.ProjectID, TargetID: inst.TargetID.String})
			cancel()
			if err != nil {
				s.logger.WarnContext(ctx, "read sandbox session deadline", "instance_id", inst.ID, "tenant_id", inst.TenantID, "error", err)
				return nil
			}
			var at pgtype.Timestamptz
			if ok {
				at = ts(deadline.UTC())
			}
			if err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
				return q.RecordInstanceSessionDeadline(ctx, sqlc.RecordInstanceSessionDeadlineParams{
					Deadline: at, TenantID: inst.TenantID, ID: inst.ID, StateChangedAt: inst.StateChangedAt,
				})
			}); err != nil {
				s.logger.WarnContext(ctx, "record sandbox session deadline", "instance_id", inst.ID, "error", err)
				return nil
			}
			// 判定只用本轮读到的值（各 goroutine 只写自己的元素）；记录时间以数据库为准，这里只需标记"属于当前这次运行"。
			insts[i].SessionDeadline, insts[i].SessionCheckedAt = at, inst.StateChangedAt
			return nil
		})
	}
	_ = g.Wait()
}

func (s *SandboxSessionService) restartingByTarget(ctx context.Context, targets map[string]bool) (map[string]int, error) {
	out := map[string]int{}
	targetIDs := make([]string, 0, len(targets))
	for t := range targets {
		targetIDs = append(targetIDs, t)
	}
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rows, err := q.CountRestartingInstancesByTarget(ctx, targetIDs)
		for _, r := range rows {
			out[r.TargetID] = int(r.Restarting)
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("count restarting instances: %w", err)
	}
	return out, nil
}

// sessionActivity 把 Runtime Agent 的活跃度转换为判定输入；读取失败按"未知"（在使用）处理。
func sessionActivity(a runtimeagent.Activity, err error) domain.SessionActivity {
	if err != nil {
		return domain.SessionActivity{}
	}
	return domain.SessionActivity{
		Known: a.Known, ActiveRuns: a.ActiveRuns, TerminalProcesses: a.TerminalProcesses, IDEConnections: a.IDEConnections,
		PendingApproval: a.PendingApprovalSince != nil, NextScheduledRunAt: a.NextScheduledRunAt,
	}
}

// restart 在租户作用域的事务中发起系统重启：实例仍是同一次运行、期望状态为运行时才开始；已有进行中的变更类操作时不发起
// （started 为 false，下一轮再试）。写审计；强制重启另发实例警告并通知所有者。
func (s *SandboxSessionService) restart(ctx context.Context, inst sqlc.AgentInstance, dec domain.SessionRestartDecision, forced bool,
	settings domain.SandboxInstanceSettings, now time.Time,
) (started bool, err error) {
	mode := "idle"
	if forced {
		mode = "forced"
	}
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.State != string(domain.StateRunning) || cur.DesiredState != "running" || !cur.StateChangedAt.Time.Equal(inst.StateChangedAt.Time) {
			return nil // 期间状态变化（停止、休眠、已重启）：会话随之结束或由下一轮重新判断
		}
		op, _, err := lifecycle.Begin(ctx, q, tx, s.queue, cur, lifecycle.OpRestart, domain.StateRestarting, lifecycle.Actor{System: true}, "")
		if errors.Is(err, domain.ErrOperationInProgress) {
			s.logger.InfoContext(ctx, "session restart postponed: another operation is in progress", "instance_id", inst.ID, "mode", mode)
			return nil
		}
		if errors.Is(err, domain.ErrInvalidState) {
			s.logger.WarnContext(ctx, "session restart not allowed in the current state", "instance_id", inst.ID, "error", err)
			return nil
		}
		if err != nil {
			return err
		}
		started = true
		deadline := inst.SessionDeadline.Time.UTC()
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "sandbox-session",
			Action: "restartInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{
				"reason": WarningPlatformSessionLimit, "mode": mode, "decision": dec.Reason, "operation_id": op.ID,
				"target_id": inst.TargetID.String, "session_deadline": deadline,
			},
		}); err != nil {
			return err
		}
		s.logger.InfoContext(ctx, "restarting instance before the sandbox session limit", "instance_id", inst.ID, "tenant_id", inst.TenantID,
			"mode", mode, "session_deadline", deadline, "operation_id", op.ID)
		if !forced {
			return nil
		}
		if err := lifecycle.EmitInstanceWarning(ctx, q, cur, map[string]any{
			"code": WarningPlatformSessionLimit, "session_deadline": deadline, "operation_id": op.ID, "target_id": inst.TargetID.String,
		}); err != nil {
			return err
		}
		return s.notify(ctx, q, cur, WarningPlatformSessionLimit, deadline, settings.SessionRestartNotifyTenantAdmins, now)
	})
	return started, err
}

// settings 读取平台的沙箱实例设置（第 137 项：强制重启的通知范围与提前提醒）。
func (s *SandboxSessionService) settings(ctx context.Context) (domain.SandboxInstanceSettings, error) {
	var out domain.SandboxInstanceSettings
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		out, err = sandboxInstanceSettings(ctx, q)
		return err
	})
	if err != nil {
		return out, fmt.Errorf("load sandbox instance settings: %w", err)
	}
	return out, nil
}

// warnBeforeForce 在平台设置了提前提醒（session_restart_warning_minutes > 0，第 137 项）、实例进入强制重启前的提醒窗口时，
// 提醒所有者一次（每次运行只提醒一次，多副本由 MarkInstanceSessionWarned 去重）：实例警告 platform_session_restart_soon
// （forced_restart_at、session_deadline、target_id）与站内通知。失败只记录日志。
func (s *SandboxSessionService) warnBeforeForce(ctx context.Context, inst sqlc.AgentInstance, settings domain.SandboxInstanceSettings, now time.Time) {
	if settings.SessionRestartWarningMinutes <= 0 || !sessionCurrent(inst) {
		return
	}
	if inst.SessionWarnedAt.Valid && !inst.SessionWarnedAt.Time.Before(inst.StateChangedAt.Time) {
		return
	}
	deadline := inst.SessionDeadline.Time.UTC()
	_, force := s.opts.Policy.Plan(deadline, inst.ID)
	if !settings.SessionRestartWarnDue(force, now) {
		return
	}
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		n, err := q.MarkInstanceSessionWarned(ctx, sqlc.MarkInstanceSessionWarnedParams{
			At: ts(now), TenantID: inst.TenantID, ID: inst.ID, StateChangedAt: inst.StateChangedAt,
		})
		if err != nil || n == 0 {
			return err
		}
		if err := lifecycle.EmitInstanceWarning(ctx, q, inst, map[string]any{
			"code": WarningPlatformSessionRestartSoon, "forced_restart_at": force.UTC(), "session_deadline": deadline,
			"target_id": inst.TargetID.String,
		}); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "sandbox-session",
			Action: "warnInstanceRestart", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{
				"reason": WarningPlatformSessionRestartSoon, "forced_restart_at": force.UTC(), "session_deadline": deadline,
				"warning_minutes": settings.SessionRestartWarningMinutes,
			},
		}); err != nil {
			return err
		}
		return s.notify(ctx, q, inst, WarningPlatformSessionRestartSoon, deadline, false, now)
	})
	if err != nil {
		s.logger.WarnContext(ctx, "warn before forced session restart", "instance_id", inst.ID, "tenant_id", inst.TenantID, "error", err)
	}
}

// notify 给实例所有者（admins 为 true 时另外给租户管理员，第 137 项）发站内通知（按各自的语言）。通知只含实例名与 ID。
func (s *SandboxSessionService) notify(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, key string, deadline time.Time,
	admins bool, now time.Time,
) error {
	if s.notifier == nil {
		return nil
	}
	u, err := q.GetUser(ctx, inst.OwnerID)
	if err != nil {
		return fmt.Errorf("load instance owner: %w", err)
	}
	type recipient struct{ id, locale string }
	to := []recipient{{u.ID, u.Locale.String}}
	if admins {
		rows, err := q.ListTenantAdminContacts(ctx, inst.TenantID)
		if err != nil {
			return err
		}
		for _, a := range rows {
			if a.ID != u.ID {
				to = append(to, recipient{a.ID, a.Locale.String})
			}
		}
	}
	ref, err := json.Marshal(map[string]string{
		"instance_id": inst.ID, "target_id": inst.TargetID.String, "session_deadline": deadline.Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	for _, r := range to {
		title, body, err := s.notifier.Render(key, i18n.Resolve(r.locale), map[string]any{"Instance": inst.Name})
		if err != nil {
			return err
		}
		if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{
			ID: ids.New(ids.Notification), UserID: r.id, TenantID: text(inst.TenantID), Type: "instance." + key,
			Title: title, Body: body, Data: ref, CreatedAt: ts(now),
		}); err != nil {
			return err
		}
	}
	return nil
}

// SessionTimes 返回运行中实例当前会话的上限、计划内重启时间与最迟强制重启时间（实例接口的 session_deadline /
// planned_restart_at / forced_restart_at）：只对记录属于当前这次运行的实例给出。
func SessionTimes(inst sqlc.AgentInstance, p domain.SessionRestartPolicy) (deadline, planned, forced *time.Time) {
	if inst.State != string(domain.StateRunning) || !sessionCurrent(inst) {
		return nil, nil, nil
	}
	d := inst.SessionDeadline.Time.UTC()
	at, force := p.Plan(d, inst.ID)
	at, force = at.UTC(), force.UTC()
	return &d, &at, &force
}
