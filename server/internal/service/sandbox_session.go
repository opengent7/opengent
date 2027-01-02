package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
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
	Policy      domain.SessionRestartPolicy
	MaxRestarts int
	Refresh     time.Duration
}

type SandboxSessionService struct {
	store       Store
	queue       *lifecycle.Queue
	sessions    SessionDeadlines
	activity    ActivityReader
	drainer     IdleDrainer
	audit       *audit.Recorder
	notifier    NotificationRenderer
	opts        SandboxSessionOptions
	logger      *slog.Logger
	restartHook func(context.Context, sqlc.AgentInstance, domain.SessionRestartDecision, bool, domain.SandboxInstanceSettings, time.Time) (bool, error)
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

func (s *SandboxSessionService) SetIdleDrainer(d IdleDrainer) { s.drainer = d }

const (
	sessionReadConcurrency         = 8
	sandboxSessionSweepConcurrency = 16
	sandboxSessionOpTimeout        = 30 * time.Second
)

func (s *SandboxSessionService) SweepSessions(ctx context.Context, now time.Time) error {
	drivers := s.sessions.SessionDrivers()
	if len(drivers) == 0 {
		return nil
	}
	var insts []sqlc.AgentInstance
	if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		rows, err := q.ListSessionCappedInstances(ctx, drivers)
		if err != nil {
			return err
		}
		insts = rows
		return nil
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
	var (
		forced []candidate
		idle   []candidate
		warn   []sqlc.AgentInstance
	)
	targets := map[string]bool{}
	for _, inst := range insts {
		dec := domain.DecideSessionRestart(s.opts.Policy, s.input(inst, now, nil))
		switch {
		case dec.Action == domain.SessionRestartForce:
			forced = append(forced, candidate{inst, dec})
		case dec.NeedActivity:
			idle = append(idle, candidate{inst, dec})
			if s.shouldWarnBeforeForce(inst, settings, now) {
				warn = append(warn, inst)
			}
		default:
			if s.shouldWarnBeforeForce(inst, settings, now) {
				warn = append(warn, inst)
			}
			continue
		}
		targets[inst.TargetID.String] = true
	}
	if len(warn) > 0 {
		var wg errgroup.Group
		wg.SetLimit(sandboxSessionSweepConcurrency)
		for _, inst := range warn {
			if ctx.Err() != nil {
				break
			}
			item := inst
			wg.Go(func() error {
				if ctx.Err() != nil {
					return nil
				}
				wctx, cancel := context.WithTimeout(ctx, sandboxSessionOpTimeout)
				s.warnBeforeForce(wctx, item, settings, now)
				cancel()
				return nil
			})
		}
		_ = wg.Wait()
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if len(forced)+len(idle) == 0 {
		return nil
	}
	restarting, err := s.restartingByTarget(ctx, targets)
	if err != nil {
		return err
	}
	byDeadline := func(a, b candidate) int {
		if cmp := a.inst.SessionDeadline.Time.Compare(b.inst.SessionDeadline.Time); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.inst.ID, b.inst.ID)
	}
	slices.SortFunc(forced, byDeadline)
	slices.SortFunc(idle, byDeadline)
	var restartingMu sync.Mutex

	if len(forced) > 0 {
		var fg errgroup.Group
		fg.SetLimit(sandboxSessionSweepConcurrency)
		for _, c := range forced {
			if ctx.Err() != nil {
				break
			}
			cand := c
			fg.Go(func() error {
				if ctx.Err() != nil {
					return nil
				}
				rctx, cancel := context.WithTimeout(ctx, sandboxSessionOpTimeout)
				started, err := s.restart(rctx, cand.inst, cand.dec, true, settings, now)
				cancel()
				if err != nil {
					s.logger.WarnContext(ctx, "forced session restart failed", "instance_id", cand.inst.ID, "tenant_id", cand.inst.TenantID, "error", err)
					return nil
				}
				if started {
					restartingMu.Lock()
					restarting[cand.inst.TargetID.String]++
					restartingMu.Unlock()
				}
				return nil
			})
		}
		_ = fg.Wait()
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if len(idle) > 0 {
		type idleProbeResult struct {
			ready bool
			dec   domain.SessionRestartDecision
		}
		probeResults := make([]idleProbeResult, len(idle))
		var pg errgroup.Group
		pg.SetLimit(sandboxSessionSweepConcurrency)
		for i, c := range idle {
			if ctx.Err() != nil {
				break
			}
			targetID := c.inst.TargetID.String
			if cur := restarting[targetID]; cur >= s.opts.MaxRestarts {
				s.logger.DebugContext(ctx, "session restart deferred: too many restarts on the target", "instance_id", c.inst.ID,
					"target_id", targetID, "restarting", cur)
				continue
			}
			idx := i
			cand := c
			pg.Go(func() error {
				if ctx.Err() != nil {
					return nil
				}
				actCtx, actCancel := context.WithTimeout(ctx, sandboxSessionOpTimeout)
				a, aerr := s.activity.Activity(actCtx, cand.inst)
				actCancel()
				act := sessionActivity(a, aerr)
				in := s.input(cand.inst, now, &act)
				if aerr == nil && a.LastWorkEndedAt != nil {
					ended := a.LastWorkEndedAt.UTC()
					if ended.After(now) {
						ended = now
					}
					if ended.After(in.LastAccess) {
						in.LastAccess = ended
					}
				}
				dec := domain.DecideSessionRestart(s.opts.Policy, in)
				if dec.Action != domain.SessionRestartWhenIdle {
					s.logger.DebugContext(ctx, "session restart waits for an idle moment", "instance_id", cand.inst.ID, "reason", dec.Reason)
					return nil
				}
				probeResults[idx] = idleProbeResult{ready: true, dec: dec}
				return nil
			})
		}
		_ = pg.Wait()
		if err := ctx.Err(); err != nil {
			return err
		}

		type readyCandidate struct {
			cand candidate
			dec  domain.SessionRestartDecision
		}
		byTarget := make(map[string][]readyCandidate)
		var targetOrder []string
		for i, res := range probeResults {
			if !res.ready {
				continue
			}
			targetID := idle[i].inst.TargetID.String
			if _, exists := byTarget[targetID]; !exists {
				targetOrder = append(targetOrder, targetID)
			}
			byTarget[targetID] = append(byTarget[targetID], readyCandidate{cand: idle[i], dec: res.dec})
		}

		if len(targetOrder) > 0 {
			var ig errgroup.Group
			ig.SetLimit(sandboxSessionSweepConcurrency)
			for _, targetID := range targetOrder {
				if ctx.Err() != nil {
					break
				}
				tid := targetID
				queue := byTarget[tid]
				cur := restarting[tid]
				ig.Go(func() error {
					for _, item := range queue {
						if ctx.Err() != nil {
							return nil
						}
						if cur >= s.opts.MaxRestarts {
							s.logger.DebugContext(ctx, "session restart deferred: too many restarts on the target", "instance_id", item.cand.inst.ID,
								"target_id", tid, "restarting", cur)
							continue
						}
						rctx, rcancel := context.WithTimeout(ctx, sandboxSessionOpTimeout)
						restartFn := s.restart
						if s.restartHook != nil {
							restartFn = s.restartHook
						}
						started, err := restartFn(rctx, item.cand.inst, item.dec, false, settings, now)
						rcancel()
						if err != nil {
							s.logger.WarnContext(ctx, "planned session restart failed", "instance_id", item.cand.inst.ID, "tenant_id", item.cand.inst.TenantID, "error", err)
							continue
						}
						if started {
							cur++
						}
					}
					return nil
				})
			}
			_ = ig.Wait()
			if err := ctx.Err(); err != nil {
				return err
			}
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

func sessionCurrentValues(stateChangedAt, sessionDeadline, sessionCheckedAt pgtype.Timestamptz) bool {
	return sessionDeadline.Valid && sessionCheckedAt.Valid && !sessionCheckedAt.Time.Before(stateChangedAt.Time)
}

func sessionCurrent(inst sqlc.AgentInstance) bool {
	return sessionCurrentValues(inst.StateChangedAt, inst.SessionDeadline, inst.SessionCheckedAt)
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
			insts[i].SessionDeadline, insts[i].SessionCheckedAt = at, inst.StateChangedAt
			return nil
		})
	}
	_ = g.Wait()
}

func (s *SandboxSessionService) restartingByTarget(ctx context.Context, targets map[string]bool) (map[string]int, error) {
	var out map[string]int
	targetIDs := make([]string, 0, len(targets))
	for t := range targets {
		targetIDs = append(targetIDs, t)
	}
	err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		rows, err := q.CountRestartingInstancesByTarget(ctx, targetIDs)
		if err != nil {
			return err
		}
		counts := make(map[string]int, len(rows))
		for _, r := range rows {
			counts[r.TargetID] = int(r.Restarting)
		}
		out = counts
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("count restarting instances: %w", err)
	}
	return out, nil
}

func sessionActivity(a runtimeagent.Activity, err error) domain.SessionActivity {
	if err != nil {
		return domain.SessionActivity{}
	}
	return domain.SessionActivity{
		Known:                a.Known,
		ActiveRuns:           a.ActiveRuns,
		QueuedRuns:           a.QueuedRuns,
		BackgroundTasks:      a.BackgroundTasks,
		OutstandingEffects:   a.OutstandingEffects,
		ActiveWorkflows:      a.ActiveWorkflows,
		ActiveScheduledTasks: a.ActiveScheduledTasks,
		TerminalProcesses:    a.TerminalProcesses,
		IDEConnections:       a.IDEConnections,
		PendingApproval:      a.PendingApprovalSince != nil || a.LatestPendingApprovalAt != nil,
		NextScheduledRunAt:   a.NextScheduledRunAt,
	}
}

func (s *SandboxSessionService) restart(ctx context.Context, inst sqlc.AgentInstance, dec domain.SessionRestartDecision, forced bool,
	settings domain.SandboxInstanceSettings, now time.Time,
) (started bool, err error) {
	mode := "idle"
	if forced {
		mode = "forced"
	}
	var (
		holder  string
		runOpID string
	)
	if !forced && s.drainer != nil {
		drainRes, derr := s.drainer.AcquireIdleRestartDrain(ctx, inst, "session")
		if derr != nil {
			return false, derr
		}
		if !drainRes.Drained {
			s.logger.DebugContext(ctx, "session restart deferred during conditional drain",
				"instance_id", inst.ID, "reason", drainRes.Reason)
			return false, nil
		}
		postAct := sessionActivity(drainRes.Activity, nil)
		postIn := s.input(inst, now, &postAct)
		if drainRes.Activity.LastWorkEndedAt != nil {
			ended := drainRes.Activity.LastWorkEndedAt.UTC()
			if ended.After(now) {
				ended = now
			}
			if ended.After(postIn.LastAccess) {
				postIn.LastAccess = ended
			}
		}
		postDec := domain.DecideSessionRestart(s.opts.Policy, postIn)
		if postDec.Action != domain.SessionRestartWhenIdle {
			_ = s.drainer.ReleaseIdleDrain(ctx, inst, drainRes.Holder, drainRes.RunOpID, "", nil)
			s.logger.DebugContext(ctx, "session restart deferred after conditional drain",
				"instance_id", inst.ID, "reason", postDec.Reason)
			return false, nil
		}
		dec = postDec
		holder = drainRes.Holder
		runOpID = drainRes.RunOpID
	}
	var attemptedOpID string
	txErr := s.store.WithScopeTx(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		attemptedOpID = ""
		started = false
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
		if !forced {
			if !lifecycle.SameRuntimeRun(inst, cur, runOpID) {
				return nil
			}
			if cur.LastActiveAt.Valid && (!inst.LastActiveAt.Valid || cur.LastActiveAt.Time.After(inst.LastActiveAt.Time)) {
				return nil
			}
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
		if holder != "" {
			claimed, cerr := q.ClaimCapabilityDrainHolderForRestart(ctx, sqlc.ClaimCapabilityDrainHolderForRestartParams{
				TenantID:    cur.TenantID,
				Holder:      holder,
				RestartOpID: op.ID,
			})
			if cerr != nil {
				return cerr
			}
			if claimed != 1 {
				return errIdleDrainHolderLost
			}
		}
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
			attemptedOpID = op.ID
			started = true
			return nil
		}
		if err := lifecycle.EmitInstanceWarning(ctx, q, cur, map[string]any{
			"code": WarningPlatformSessionLimit, "session_deadline": deadline, "operation_id": op.ID, "target_id": inst.TargetID.String,
		}); err != nil {
			return err
		}
		if err := s.notify(ctx, q, cur, WarningPlatformSessionLimit, deadline, settings.SessionRestartNotifyTenantAdmins, now); err != nil {
			return err
		}
		attemptedOpID = op.ID
		started = true
		return nil
	})
	if errors.Is(txErr, errIdleDrainHolderLost) {
		return false, nil
	}
	if holder != "" && (txErr != nil || attemptedOpID == "") {
		if rerr := s.drainer.ReleaseIdleDrain(ctx, inst, holder, runOpID, attemptedOpID, txErr); rerr != nil && txErr == nil {
			return false, rerr
		}
	}
	if txErr != nil {
		return false, txErr
	}
	return started, nil
}

func (s *SandboxSessionService) settings(ctx context.Context) (domain.SandboxInstanceSettings, error) {
	var out domain.SandboxInstanceSettings
	err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		settings, err := sandboxInstanceSettings(ctx, q)
		if err != nil {
			return err
		}
		out = settings
		return nil
	})
	if err != nil {
		return out, fmt.Errorf("load sandbox instance settings: %w", err)
	}
	return out, nil
}

func (s *SandboxSessionService) shouldWarnBeforeForce(inst sqlc.AgentInstance, settings domain.SandboxInstanceSettings, now time.Time) bool {
	if settings.SessionRestartWarningMinutes <= 0 || !sessionCurrent(inst) {
		return false
	}
	if inst.SessionWarnedAt.Valid && !inst.SessionWarnedAt.Time.Before(inst.StateChangedAt.Time) {
		return false
	}
	deadline := inst.SessionDeadline.Time.UTC()
	_, force := s.opts.Policy.Plan(deadline, inst.ID)
	return settings.SessionRestartWarnDue(force, now)
}

func (s *SandboxSessionService) warnBeforeForce(ctx context.Context, inst sqlc.AgentInstance, settings domain.SandboxInstanceSettings, now time.Time) {
	if !s.shouldWarnBeforeForce(inst, settings, now) {
		return
	}
	deadline := inst.SessionDeadline.Time.UTC()
	_, force := s.opts.Policy.Plan(deadline, inst.ID)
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

func sessionTimesValues(id, state string, stateChangedAt, sessionDeadline, sessionCheckedAt pgtype.Timestamptz, p domain.SessionRestartPolicy) (deadline, planned, forced *time.Time) {
	if state != string(domain.StateRunning) || !sessionCurrentValues(stateChangedAt, sessionDeadline, sessionCheckedAt) {
		return nil, nil, nil
	}
	d := sessionDeadline.Time.UTC()
	at, force := p.Plan(d, id)
	at, force = at.UTC(), force.UTC()
	return &d, &at, &force
}

func SessionTimes(inst sqlc.AgentInstance, p domain.SessionRestartPolicy) (deadline, planned, forced *time.Time) {
	return sessionTimesValues(inst.ID, inst.State, inst.StateChangedAt, inst.SessionDeadline, inst.SessionCheckedAt, p)
}
