package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const runtimeRolloutBatch = 200

type RuntimeRolloutService struct {
	store        Store
	queue        *lifecycle.Queue
	notifier     *notify.Notifier
	audit        *audit.Recorder
	logger       *slog.Logger
	buildEnabled bool
	enqueueBuild func(context.Context) error
	activity     ActivityReader
	drainer      IdleDrainer
}

func (s *RuntimeRolloutService) SetActivity(a ActivityReader) { s.activity = a }

func (s *RuntimeRolloutService) SetIdleDrainer(d IdleDrainer) { s.drainer = d }

type idleRestartPermit struct {
	inUse   bool
	holder  string
	runOpID string
}

func (s *RuntimeRolloutService) prepareIdleRestart(ctx context.Context, inst sqlc.AgentInstance, now time.Time) (idleRestartPermit, error) {
	if s.inUse(ctx, inst, now) {
		return idleRestartPermit{inUse: true}, nil
	}
	if s.drainer == nil {
		return idleRestartPermit{inUse: false}, nil
	}
	res, err := s.drainer.AcquireIdleRestartDrain(ctx, inst, "rollout")
	if err != nil {
		return idleRestartPermit{inUse: true}, err
	}
	if !res.Drained {
		return idleRestartPermit{inUse: true}, nil
	}
	if lifecycle.ActivityInUse(res.Activity, nil) || recentWorkWithin(res.Activity.LastWorkEndedAt, domain.ScheduledSnapshotIdle, now) {
		_ = s.drainer.ReleaseIdleDrain(ctx, inst, res.Holder, res.RunOpID, "", nil)
		return idleRestartPermit{inUse: true}, nil
	}
	return idleRestartPermit{inUse: false, holder: res.Holder, runOpID: res.RunOpID}, nil
}

func (s *RuntimeRolloutService) releaseUnusedIdleRestart(ctx context.Context, inst sqlc.AgentInstance, permit idleRestartPermit, attemptedOpID string, txErr error) error {
	if permit.holder == "" || (txErr == nil && attemptedOpID != "") {
		return nil
	}
	return s.drainer.ReleaseIdleDrain(ctx, inst, permit.holder, permit.runOpID, attemptedOpID, txErr)
}

func (s *RuntimeRolloutService) maintenanceWindowOpen(ctx context.Context, tenantID string, now time.Time) (bool, error) {
	var open bool
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		tenant, err := q.GetTenant(ctx, tenantID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		window, err := domain.ParseMaintenanceWindow(tenant.MaintenanceWindow)
		if err != nil {
			return err
		}
		open = window.Contains(now, tenant.DefaultTimezone)
		return nil
	})
	return open, err
}

func claimIdleRestartHolder(ctx context.Context, q *sqlc.Queries, tenantID, holder, opID string) error {
	if holder == "" {
		return nil
	}
	claimed, err := q.ClaimCapabilityDrainHolderForRestart(ctx, sqlc.ClaimCapabilityDrainHolderForRestartParams{
		TenantID:    tenantID,
		Holder:      holder,
		RestartOpID: opID,
	})
	if err != nil {
		return err
	}
	if claimed != 1 {
		return errIdleDrainHolderLost
	}
	return nil
}

func (s *RuntimeRolloutService) inUse(ctx context.Context, inst sqlc.AgentInstance, now time.Time) bool {
	if !lifecycle.IdleCandidate(inst, now) {
		return true
	}
	if s.activity == nil {
		return true
	}
	a, err := s.activity.Activity(ctx, inst)
	if lifecycle.ActivityInUse(a, err) {
		return true
	}
	if a.LastWorkEndedAt != nil {
		ended := a.LastWorkEndedAt.UTC()
		if ended.After(now) {
			ended = now
		}
		if now.Sub(ended) < domain.ScheduledSnapshotIdle {
			return true
		}
	}
	return false
}

func (s *RuntimeRolloutService) SetImageBuilds(enabled bool, enqueue func(context.Context) error) {
	s.buildEnabled, s.enqueueBuild = enabled, enqueue
}

func NewRuntimeRolloutService(s Store, q *lifecycle.Queue, n *notify.Notifier, rec *audit.Recorder, logger *slog.Logger) *RuntimeRolloutService {
	return &RuntimeRolloutService{store: s, queue: q, notifier: n, audit: rec, logger: logger}
}

type RuntimeRolloutPage = Page[RuntimeRolloutView]

type CreateRuntimeRolloutInput struct {
	Force                                  bool
	Reason                                 string
	RuntimeVersionID, Strategy             string
	CanaryPercent, FailureThresholdPercent *int
}

func (s *RuntimeRolloutService) platform(ctx context.Context, fn func(*sqlc.Queries, string) error) error {
	p := NewPlatformService(s.store, s.audit, DeploymentInfo{})
	return p.platform(ctx, authz.PlatformManageCatalog, fn)
}

func (s *RuntimeRolloutService) Create(ctx context.Context, in CreateRuntimeRolloutInput) (RuntimeRolloutView, error) {
	var out RuntimeRolloutView
	err := s.platform(ctx, func(q *sqlc.Queries, userID string) error {
		switch in.Strategy {
		case "on_next_start", "when_idle", "scheduled", "canary":
		default:
			return invalidArgument("strategy", errors.New("unknown rollout strategy"))
		}
		canaryPercent, threshold := 100, 20
		if in.CanaryPercent != nil {
			canaryPercent = *in.CanaryPercent
		}
		if in.FailureThresholdPercent != nil {
			threshold = *in.FailureThresholdPercent
		}
		if canaryPercent < 1 || canaryPercent > 100 || threshold < 1 || threshold > 100 {
			return invalidArgument("percent", errors.New("percentages must be between 1 and 100"))
		}
		if in.Strategy != "canary" {
			canaryPercent = 100
		}

		rv, err := q.GetRuntimeVersion(ctx, in.RuntimeVersionID)
		if err != nil {
			return notFoundOr(err, "runtime version")
		}
		if rv.Status != domain.RuntimePublished {
			return invalidArgument("runtime_version_id", errors.New("runtime version must be published"))
		}
		r, err := q.CreateRuntimeRollout(ctx, sqlc.CreateRuntimeRolloutParams{
			ID: ids.New(ids.RuntimeRollout), RuntimeVersionID: rv.ID, Strategy: in.Strategy,
			CanaryPercent: int32(canaryPercent), FailureThresholdPercent: int32(threshold), CreatedBy: userID, //nolint:gosec // validated 1..100
		})
		if err != nil {
			return conflictOr(err, "another runtime rollout is active or paused")
		}
		if _, err := setDefaultRuntime(ctx, q, rv, RuntimeVerificationOverride{Force: in.Force, Reason: in.Reason}); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{Action: "setDefaultRuntime", ResourceType: "runtime_version", ResourceID: rv.ID, Params: map[string]any{"force": in.Force, "reason": in.Reason}}); err != nil {
			return err
		}
		if err := s.record(ctx, q, r, "createRuntimeRollout", false); err != nil {
			return err
		}
		out, err = s.view(ctx, q, r)
		return err
	})
	return out, err
}

func (s *RuntimeRolloutService) Get(ctx context.Context, id string) (RuntimeRolloutView, error) {
	var out RuntimeRolloutView
	err := s.platform(ctx, func(q *sqlc.Queries, _ string) error {
		r, err := q.GetRuntimeRollout(ctx, id)
		if err != nil {
			return notFoundOr(err, "runtime rollout")
		}
		if out, err = s.view(ctx, q, r); err != nil {
			return err
		}
		return s.record(ctx, q, r, "getRuntimeRollout", false)
	})
	return out, err
}

func (s *RuntimeRolloutService) Rollback(ctx context.Context, id, reason string) (RuntimeRolloutView, error) {
	var out RuntimeRolloutView
	err := s.platform(ctx, func(q *sqlc.Queries, userID string) error {
		r, err := q.LockRuntimeRollout(ctx, id)
		if err != nil {
			return notFoundOr(err, "runtime rollout")
		}
		pauseReason := "rollback"
		if reason != "" {
			pauseReason = "rollback: " + reason
		}
		updated, ok, err := markRolloutRollbackStarted(ctx, q, r, userID, pauseReason)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.CodeInvalidState, "runtime rollout cannot be rolled back in its current state")
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "rollbackRuntimeRollout", ResourceType: "runtime_rollout", ResourceID: updated.ID,
			Params: map[string]any{"runtime_version_id": updated.RuntimeVersionID, "reason": reason},
		}); err != nil {
			return err
		}
		out, err = s.view(ctx, q, updated)
		return err
	})
	return out, err
}

func markRolloutRollbackStarted(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, userID, pauseReason string) (sqlc.RuntimeRollout, bool, error) {
	updated, err := q.StartRuntimeRolloutRollback(ctx, sqlc.StartRuntimeRolloutRollbackParams{
		ID: r.ID, PauseReason: pauseReason, RolledBackBy: text(userID), RollbackSummary: []byte("{}"),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false, nil
	}
	return updated, err == nil, err
}

func (s *RuntimeRolloutService) List(ctx context.Context, pageSize int, token string) (RuntimeRolloutPage, error) {
	out := RuntimeRolloutPage{Items: []RuntimeRolloutView{}}
	err := s.platform(ctx, func(q *sqlc.Queries, _ string) error {
		cursor, err := pagination.Decode(token)
		if err != nil {
			return invalidArgument("page_token", err)
		}
		after := ""
		if cursor != nil {
			after = cursor.ID
		}
		n := pagination.PageSize(pageSize)
		rows, err := q.ListRuntimeRollouts(ctx, sqlc.ListRuntimeRolloutsParams{AfterID: after, MaxRows: pageLimit(n)})
		if err != nil {
			return err
		}
		if len(rows) > n {
			out.NextPageToken = pagination.Encode(pagination.Cursor{ID: rows[n-1].ID})
			rows = rows[:n]
		}
		out.Items, err = mapRowsErr(rows, func(r sqlc.RuntimeRollout) (RuntimeRolloutView, error) { return s.view(ctx, q, r) })
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "listRuntimeRollouts", ResourceType: "runtime_rollout"})
	})
	return out, err
}

func (s *RuntimeRolloutService) Change(ctx context.Context, id, action string, percent int) (RuntimeRolloutView, error) {
	var out RuntimeRolloutView
	err := s.platform(ctx, func(q *sqlc.Queries, _ string) error {
		r, err := q.LockRuntimeRollout(ctx, id)
		if err != nil {
			return notFoundOr(err, "runtime rollout")
		}
		invalid := func() error { return errs.New(errs.CodeInvalidState, "invalid rollout state or action") }
		switch action {
		case "pause":
			if r.Status != "active" {
				return invalid()
			}
			r.Status, r.PauseReason = "paused", "manual"
		case "resume":
			if r.Status != "paused" {
				return invalid()
			}
			r.Status, r.PauseReason = "active", ""
		case "cancel":
			if r.Status != "active" && r.Status != "paused" {
				return invalid()
			}
			r.Status, r.PauseReason = "cancelled", ""
		case "promote":
			if r.Strategy != "canary" || (r.Status != "active" && r.Status != "paused") {
				return invalid()
			}
			if percent <= int(r.CanaryPercent) || percent > 100 {
				return invalidArgument("canary_percent", errors.New("percentage must increase and be at most 100"))
			}
			r.CanaryPercent = int32(percent) //nolint:gosec // validated 1..100
		default:
			return invalid()
		}
		r, err = q.ChangeRuntimeRollout(ctx, sqlc.ChangeRuntimeRolloutParams{ID: r.ID, Status: r.Status, PauseReason: r.PauseReason, CanaryPercent: r.CanaryPercent})
		if err != nil {
			return err
		}
		if err := s.record(ctx, q, r, action+"RuntimeRollout", false); err != nil {
			return err
		}
		out, err = s.view(ctx, q, r)
		return err
	})
	return out, err
}

func rolloutIncludes(r sqlc.RuntimeRollout, inst sqlc.AgentInstance) bool {
	return r.Strategy != "canary" || domain.RuntimeRolloutBucket(inst.ID) < uint32(r.CanaryPercent) //nolint:gosec // DB CHECK 1..100
}

func (s *RuntimeRolloutService) candidates(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, after string) ([]sqlc.AgentInstance, error) {
	return q.ListRuntimeRolloutCandidates(ctx, sqlc.ListRuntimeRolloutCandidatesParams{RuntimeVersionID: r.RuntimeVersionID, AfterID: after, MaxRows: runtimeRolloutBatch})
}

func (s *RuntimeRolloutService) view(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout) (RuntimeRolloutView, error) {
	progress, err := q.GetRuntimeRolloutProgress(ctx, sqlc.GetRuntimeRolloutProgressParams{RolloutID: r.ID})
	if err != nil {
		return RuntimeRolloutView{}, err
	}
	var remaining int64
	after := ""
	for {
		rows, err := s.candidates(ctx, q, r, after)
		if err != nil {
			return RuntimeRolloutView{}, err
		}
		for _, inst := range rows {
			if rolloutIncludes(r, inst) {
				remaining++
			}
		}
		if len(rows) < runtimeRolloutBatch {
			return newRuntimeRolloutView(r, progress, remaining), nil
		}
		after = rows[len(rows)-1].ID
	}
}

func (s *RuntimeRolloutService) record(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, action string, system bool) error {
	entry := audit.Entry{
		Action: action, ResourceType: "runtime_rollout", ResourceID: r.ID,
		Params: map[string]any{"runtime_version_id": r.RuntimeVersionID, "strategy": r.Strategy, "canary_percent": r.CanaryPercent, "status": r.Status, "pause_reason": r.PauseReason},
	}
	if system {
		entry.ActorType, entry.ActorID = audit.ActorSystem, "system"
	}
	return s.audit.Record(ctx, q, entry)
}

func (s *RuntimeRolloutService) Sweep(ctx context.Context, now time.Time) error {
	if err := s.sweepBlocked(ctx, now); err != nil {
		return err
	}
	if err := s.notifyFailedAutoBuilds(ctx, now); err != nil {
		return err
	}
	if err := s.sweepWhenIdleImages(ctx, now); err != nil {
		return err
	}
	var r sqlc.RuntimeRollout
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		r, err = q.GetOpenRuntimeRollout(ctx)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.refresh(ctx, r.ID, now); err != nil {
		return err
	}
	after := ""
	for {
		var rows []sqlc.AgentInstance
		err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			rows, err = s.candidates(ctx, q, r, after)
			return err
		})
		if err != nil {
			return err
		}
		for _, inst := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.advance(ctx, r, inst, now); err != nil {
				return fmt.Errorf("advance runtime rollout instance %s: %w", inst.ID, err)
			}
		}
		if len(rows) < runtimeRolloutBatch {
			break
		}
		after = rows[len(rows)-1].ID
	}
	return s.refresh(ctx, r.ID, now)
}

func (s *RuntimeRolloutService) refresh(ctx context.Context, id string, now time.Time) error {
	return s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		r, err := q.LockRuntimeRollout(ctx, id)
		if err != nil {
			return err
		}
		tenants, err := q.ListRuntimeRolloutTenants(ctx, sqlc.ListRuntimeRolloutTenantsParams{RolloutID: r.ID})
		if err != nil {
			return err
		}
		for _, tenantID := range tenants {
			if err := q.RefreshRuntimeRolloutProgress(ctx, sqlc.RefreshRuntimeRolloutProgressParams{TenantID: tenantID, RolloutID: r.ID, Target: r.RuntimeVersionID}); err != nil {
				return err
			}
			if err := q.RefreshPendingRuntimeRolloutProgress(ctx, sqlc.RefreshPendingRuntimeRolloutProgressParams{TenantID: tenantID, RolloutID: r.ID, RuntimeVersionID: r.RuntimeVersionID}); err != nil {
				return err
			}
		}
		if r.Status != "active" {
			return nil
		}
		v, err := s.view(ctx, q, r)
		if err != nil {
			return err
		}
		target, err := q.GetRuntimeVersion(ctx, r.RuntimeVersionID)
		if err != nil {
			return err
		}
		action := ""
		switch {
		case target.Status == domain.RuntimeBlocked:
			r.Status, r.PauseReason, action = "paused", "target_runtime_blocked", "autoPauseRuntimeRollout"
		case r.Strategy == "canary" && domain.RuntimeRolloutAutoPause(v.Progress.Applied, v.Progress.Failed, r.FailureThresholdPercent):
			r.Status, r.PauseReason, action = "paused", "failure_threshold_exceeded", "autoPauseRuntimeRollout"
		case (r.Strategy != "canary" || r.CanaryPercent == 100) && v.RemainingEligible == 0 && v.Progress.Pending == 0 && v.Progress.Upgrading == 0:
			r.Status, action = "completed", "completeRuntimeRollout"
		}
		if action == "" {
			return nil
		}
		if _, err := q.ChangeRuntimeRollout(ctx, sqlc.ChangeRuntimeRolloutParams{ID: r.ID, Status: r.Status, PauseReason: r.PauseReason, CanaryPercent: r.CanaryPercent}); err != nil {
			return err
		}
		if err := s.record(ctx, q, r, action, true); err != nil {
			return err
		}
		if r.Status == "paused" {
			return s.notifyRolloutPaused(ctx, q, r, now)
		}
		return nil
	})
}

func (s *RuntimeRolloutService) advance(ctx context.Context, rollout sqlc.RuntimeRollout, candidate sqlc.AgentInstance, now time.Time) error {
	permit := idleRestartPermit{inUse: true}
	mayRestart := rollout.Strategy != "on_next_start" && rolloutIncludes(rollout, candidate)
	if mayRestart && rollout.Strategy == "scheduled" && lifecycle.IdleCandidate(candidate, now) {
		open, err := s.maintenanceWindowOpen(ctx, candidate.TenantID, now)
		if err != nil {
			return err
		}
		mayRestart = open
	}
	if mayRestart {
		var perr error
		permit, perr = s.prepareIdleRestart(ctx, candidate, now)
		if perr != nil {
			return perr
		}
	}
	var attemptedOpID string
	txErr := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		attemptedOpID = ""
		r, err := q.LockRuntimeRollout(ctx, rollout.ID)
		if err != nil || r.Status != "active" {
			return err
		}
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: candidate.TenantID, ID: candidate.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !runtimeRolloutEligible(inst, r.RuntimeVersionID) || !rolloutIncludes(r, inst) {
			return nil
		}
		tracked, err := q.GetRuntimeRolloutInstance(ctx, sqlc.GetRuntimeRolloutInstanceParams{TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		untracked := errors.Is(err, pgx.ErrNoRows)
		if !untracked && tracked.Status != "pending" && tracked.Status != "waiting_image" {
			return nil
		}
		if inst.PendingRuntimeVersionID.Valid && (inst.PendingRuntimeVersionID.String != r.RuntimeVersionID || untracked) {
			return nil
		}
		if !inst.PendingRuntimeVersionID.Valid && inst.CustomImageID.Valid {
			ready, err := s.imageReady(ctx, q, inst, r.RuntimeVersionID, false, time.Time{}, now)
			if err != nil {
				return err
			}
			if !ready {
				if untracked {
					if err := q.TrackWaitingRuntimeRolloutInstance(ctx, sqlc.TrackWaitingRuntimeRolloutInstanceParams{TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID}); err != nil {
						return err
					}
					return s.audit.Record(ctx, q, audit.Entry{
						TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "waitRuntimeRolloutImage", ResourceType: "instance", ResourceID: inst.ID,
						Params: map[string]any{"rollout_id": r.ID, "runtime_version_id": r.RuntimeVersionID, "custom_image_id": inst.CustomImageID.String},
					})
				}
				return nil
			}
			if !untracked && tracked.Status == "waiting_image" {
				if _, err := q.ResumeWaitingRuntimeRolloutInstance(ctx, sqlc.ResumeWaitingRuntimeRolloutInstanceParams{TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID}); err != nil {
					return err
				}
			}
		}
		if !inst.PendingRuntimeVersionID.Valid {
			if _, err := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{TenantID: inst.TenantID, ID: inst.ID, RuntimeVersionID: text(r.RuntimeVersionID)}); err != nil {
				return err
			}
			if err := q.TrackRuntimeRolloutInstance(ctx, sqlc.TrackRuntimeRolloutInstanceParams{TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID}); err != nil {
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "scheduleRuntimeRolloutInstance", ResourceType: "instance", ResourceID: inst.ID,
				Params: map[string]any{"rollout_id": r.ID, "runtime_version_id": r.RuntimeVersionID},
			}); err != nil {
				return err
			}
		}
		restart := r.Strategy == "when_idle" || r.Strategy == "canary"
		if r.Strategy == "scheduled" {
			tenant, err := q.GetTenant(ctx, inst.TenantID)
			if err != nil {
				return err
			}
			window, err := domain.ParseMaintenanceWindow(tenant.MaintenanceWindow)
			if err != nil {
				return err
			}
			restart = window.Contains(now, tenant.DefaultTimezone)
		}
		if !restart {
			return nil
		}
		inUse := permit.inUse || !lifecycle.SameRuntimeRun(candidate, inst, permit.runOpID)
		op, err := s.restartIdle(ctx, q, tx, inst, inUse, now)
		if err != nil || op == nil {
			return err
		}
		if err := claimIdleRestartHolder(ctx, q, inst.TenantID, permit.holder, op.ID); err != nil {
			return err
		}
		if err := q.MarkRuntimeRolloutUpgrading(ctx, sqlc.MarkRuntimeRolloutUpgradingParams{TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID, OperationID: text(op.ID)}); err != nil {
			return err
		}
		attemptedOpID = op.ID
		return nil
	})
	if errors.Is(txErr, errIdleDrainHolderLost) {
		return nil
	}
	if rerr := s.releaseUnusedIdleRestart(ctx, candidate, permit, attemptedOpID, txErr); rerr != nil && txErr == nil {
		return rerr
	}
	return txErr
}

func runtimeRolloutEligible(inst sqlc.AgentInstance, target string) bool {
	return inst.RuntimeVersionID != target && (inst.State == "running" || inst.State == "hibernated" || inst.State == "stopped")
}

func (s *RuntimeRolloutService) restartIdle(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, inst sqlc.AgentInstance, inUse bool, now time.Time) (*sqlc.Operation, error) {
	if inUse {
		return nil, nil
	}
	op, err := lifecycle.RestartIfIdle(ctx, q, tx, s.queue, inst, now)
	if err != nil || op == nil {
		return nil, err
	}
	if err := s.audit.Record(ctx, q, audit.Entry{TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "rolloutRestartInstance", ResourceType: "instance", ResourceID: inst.ID, Params: map[string]any{"operation_id": op.ID}}); err != nil {
		return nil, err
	}
	return op, nil
}
