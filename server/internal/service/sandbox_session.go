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

const WarningPlatformSessionLimit = "platform_session_limit"

const WarningPlatformSessionRestartSoon = "platform_session_restart_soon"

type SessionDeadlines interface {
	SessionDrivers() []string
	SessionDeadline(ctx context.Context, inst provider.Instance) (time.Time, bool, error)
}

type NotificationRenderer interface {
	Render(key, locale string, data map[string]any) (title, body string, err error)
}

type SandboxSessionOptions struct {
	Policy domain.SessionRestartPolicy
	// 同目标并发空闲重启上限（默认 5）；强制重启不受限，否则平台会直接停止沙箱。
	MaxRestarts int
	Refresh     time.Duration
}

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

func NewSandboxSessionService(s Store, q *lifecycle.Queue, sessions SessionDeadlines, activity ActivityReader, rec *audit.Recorder,
	notifier NotificationRenderer, opts SandboxSessionOptions, logger *slog.Logger,
) *SandboxSessionService {
	if opts.Policy == (domain.SessionRestartPolicy{}) {
		opts.Policy = domain.DefaultSessionRestartPolicy()
	}
	if opts.MaxRestarts <= 0 {
		opts.MaxRestarts = 5
	}
	if opts.Refresh <= 0 {
		opts.Refresh = 15 * time.Minute
	}
	return &SandboxSessionService{store: s, queue: q, sessions: sessions, activity: activity, audit: rec, notifier: notifier, opts: opts, logger: logger}
}

func (s *SandboxSessionService) Policy() domain.SessionRestartPolicy { return s.opts.Policy }

const sessionReadConcurrency = 8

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

func sessionCurrent(inst sqlc.AgentInstance) bool {
	return inst.SessionDeadline.Valid && inst.SessionCheckedAt.Valid && !inst.SessionCheckedAt.Time.Before(inst.StateChangedAt.Time)
}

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
			// 各 goroutine 只写各自索引；标记属本次运行即可，持久化时间以 DB 为准。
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

// 活跃度读取失败按未知（仍在使用）处理。
func sessionActivity(a runtimeagent.Activity, err error) domain.SessionActivity {
	if err != nil {
		return domain.SessionActivity{}
	}
	return domain.SessionActivity{
		Known: a.Known, ActiveRuns: a.ActiveRuns, TerminalProcesses: a.TerminalProcesses, IDEConnections: a.IDEConnections,
		PendingApproval: a.PendingApprovalSince != nil, NextScheduledRunAt: a.NextScheduledRunAt,
	}
}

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
			return nil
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

func SessionTimes(inst sqlc.AgentInstance, p domain.SessionRestartPolicy) (deadline, planned, forced *time.Time) {
	if inst.State != string(domain.StateRunning) || !sessionCurrent(inst) {
		return nil, nil, nil
	}
	d := inst.SessionDeadline.Time.UTC()
	at, force := p.Plan(d, inst.ID)
	at, force = at.UTC(), force.UTC()
	return &d, &at, &force
}
