package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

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
		if _, _, err := lockAndCheckRuntimePromotion(ctx, q, promotionOpStartRollout, "", rv.ID, nil); err != nil {
			return err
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
	if err := requireHumanSession(ctx); err != nil {
		return RuntimeRolloutView{}, err
	}
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > 500 {
		return RuntimeRolloutView{}, invalidArgument("reason", errors.New("reason must be at most 500 characters"))
	}
	var out RuntimeRolloutView
	err := s.platform(ctx, func(q *sqlc.Queries, userID string) error {
		if _, _, err := lockAndCheckRuntimePromotion(ctx, q, promotionOpRollback, id, "", nil); err != nil {
			return err
		}
		r, err := q.LockRuntimeRollout(ctx, id)
		if err != nil {
			return notFoundOr(err, "runtime rollout")
		}
		if r.RollbackStatus != "" {
			return errs.New(errs.CodeInvalidState, "runtime rollout cannot be rolled back in its current state")
		}
		rows, err := q.ListRuntimeRolloutInstancesForRollout(ctx, sqlc.ListRuntimeRolloutInstancesForRolloutParams{RolloutID: r.ID})
		if err != nil {
			return err
		}
		for i, tr := range rows {
			nextState, nextReason, err := s.initializeRollbackInstance(ctx, q, r, tr)
			if err != nil {
				return err
			}
			rows[i].RollbackState = nextState
			rows[i].RollbackReason = nextReason
		}
		summary := summarizeRollback(rows)
		summaryRaw, err := json.Marshal(summary)
		if err != nil {
			return err
		}
		pauseReason := "rollback"
		if reason != "" {
			pauseReason = "rollback: " + reason
		}
		updated, err := q.StartRuntimeRolloutRollback(ctx, sqlc.StartRuntimeRolloutRollbackParams{
			ID:              r.ID,
			PauseReason:     pauseReason,
			RolledBackBy:    text(userID),
			RollbackSummary: summaryRaw,
		})
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "rollbackRuntimeRollout", ResourceType: "runtime_rollout", ResourceID: updated.ID,
			Params: map[string]any{"runtime_version_id": updated.RuntimeVersionID, "reason": reason, "summary": summary},
		}); err != nil {
			return err
		}
		out, err = s.view(ctx, q, updated)
		return err
	})
	return out, err
}

func (s *RuntimeRolloutService) initializeRollbackInstance(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, tr sqlc.RuntimeRolloutInstance) (string, string, error) {
	if tr.Status == "superseded" {
		if err := q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
			TenantID:       tr.TenantID,
			RolloutID:      tr.RolloutID,
			InstanceID:     tr.InstanceID,
			RollbackState:  domain.RuntimeRolloutRollbackStateSkippedOverridden,
			RollbackReason: "superseded",
		}); err != nil {
			return "", "", err
		}
		return domain.RuntimeRolloutRollbackStateSkippedOverridden, "superseded", nil
	}
	if tr.Status == "waiting_image" || tr.Status == "pending" {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tr.TenantID, ID: tr.InstanceID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && inst.State == string(domain.StatePurged)) {
			if uerr := q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
				TenantID:       tr.TenantID,
				RolloutID:      tr.RolloutID,
				InstanceID:     tr.InstanceID,
				RollbackState:  domain.RuntimeRolloutRollbackStateSkippedOverridden,
				RollbackReason: "instance_purged",
			}); uerr != nil {
				return "", "", uerr
			}
			return domain.RuntimeRolloutRollbackStateSkippedOverridden, "instance_purged", nil
		}
		if err != nil {
			return "", "", err
		}
		_, actErr := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if actErr == nil || isTransientInstanceState(inst.State) {
			if uerr := q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
				TenantID:       tr.TenantID,
				RolloutID:      tr.RolloutID,
				InstanceID:     tr.InstanceID,
				RollbackState:  domain.RuntimeRolloutRollbackStateWaitingActiveOp,
				RollbackReason: "active_operation",
			}); uerr != nil {
				return "", "", uerr
			}
			return domain.RuntimeRolloutRollbackStateWaitingActiveOp, "active_operation", nil
		}
		if !errors.Is(actErr, pgx.ErrNoRows) {
			return "", "", actErr
		}
		if inst.RuntimeVersionID != r.RuntimeVersionID && effectiveInstanceRuntimeVersionID(inst) != r.RuntimeVersionID {
			if inst.LastRuntimeRolloutID != r.ID || inst.RuntimeVersionMutationSeq != tr.AppliedMutationSeq ||
				hasPendingImage(inst.PendingImage) ||
				(inst.PendingRuntimeVersionID.Valid && inst.PendingRuntimeVersionID.String != r.RuntimeVersionID) {
				if uerr := q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
					TenantID:       tr.TenantID,
					RolloutID:      tr.RolloutID,
					InstanceID:     tr.InstanceID,
					RollbackState:  domain.RuntimeRolloutRollbackStateSkippedOverridden,
					RollbackReason: "external_runtime_or_image_change",
				}); uerr != nil {
					return "", "", uerr
				}
				return domain.RuntimeRolloutRollbackStateSkippedOverridden, "external_runtime_or_image_change", nil
			}
			if inst.PendingRuntimeVersionID.Valid && inst.PendingRuntimeVersionID.String == r.RuntimeVersionID {
				if _, perr := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{
					TenantID: inst.TenantID,
					ID:       inst.ID,
				}); perr != nil {
					return "", "", perr
				}
			}
			if uerr := q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
				TenantID:       tr.TenantID,
				RolloutID:      tr.RolloutID,
				InstanceID:     tr.InstanceID,
				RollbackState:  domain.RuntimeRolloutRollbackStateSkippedNotApplied,
				RollbackReason: "not_applied",
			}); uerr != nil {
				return "", "", uerr
			}
			return domain.RuntimeRolloutRollbackStateSkippedNotApplied, "not_applied", nil
		}
	}
	if err := q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
		TenantID:      tr.TenantID,
		RolloutID:     tr.RolloutID,
		InstanceID:    tr.InstanceID,
		RollbackState: domain.RuntimeRolloutRollbackStatePending,
	}); err != nil {
		return "", "", err
	}
	return domain.RuntimeRolloutRollbackStatePending, "", nil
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
		if r.RollbackStatus != "" {
			return invalid()
		}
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
			if _, _, err := lockAndCheckRuntimePromotion(ctx, q, promotionOpResumeRollout, r.ID, r.RuntimeVersionID, nil); err != nil {
				return err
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

type rolloutCandidateAction string

const (
	candidateSkip        rolloutCandidateAction = "skip"
	candidateAdmit       rolloutCandidateAction = "admit"
	candidateWaitImage   rolloutCandidateAction = "waiting_image"
	candidateContinue    rolloutCandidateAction = "continue_pending"
	candidateMarkApplied rolloutCandidateAction = "mark_applied"
	candidateMarkSuper   rolloutCandidateAction = "mark_superseded"
)

type trackedNonUpgradingAction string

const (
	nonUpgradingKeep       trackedNonUpgradingAction = "keep"
	nonUpgradingApplied    trackedNonUpgradingAction = "applied"
	nonUpgradingSuperseded trackedNonUpgradingAction = "superseded"
)

func hasPendingImage(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && string(trimmed) != "null"
}

func isTransientInstanceState(state string) bool {
	switch domain.InstanceState(state) {
	case domain.StatePending, domain.StateProvisioning, domain.StateStarting,
		domain.StateStopping, domain.StateRestarting, domain.StateWaking,
		domain.StateHibernating, domain.StateSnapshotting, domain.StateRebuilding:
		return true
	}
	return false
}

func rolloutFirstTimeEligible(inst sqlc.AgentInstance, target string) bool {
	return inst.DataClass == domain.DataClassDurable &&
		(inst.State == string(domain.StateRunning) || inst.State == string(domain.StateHibernated) || inst.State == string(domain.StateStopped)) &&
		inst.RuntimeVersionID != target &&
		!inst.PendingRuntimeVersionID.Valid &&
		!hasPendingImage(inst.PendingImage) &&
		!sandboxImageOf(inst).Stale()
}

func waitingImageAttrOK(rolloutID string, tracked sqlc.RuntimeRolloutInstance, inst sqlc.AgentInstance) bool {
	return inst.LastRuntimeRolloutID == rolloutID &&
		inst.RuntimeVersionMutationSeq == tracked.AppliedMutationSeq &&
		!inst.PendingRuntimeVersionID.Valid &&
		!hasPendingImage(inst.PendingImage)
}

func pendingAttrOK(rolloutID, target string, tracked sqlc.RuntimeRolloutInstance, inst sqlc.AgentInstance) bool {
	return inst.LastRuntimeRolloutID == rolloutID &&
		inst.RuntimeVersionMutationSeq == tracked.AppliedMutationSeq &&
		inst.PendingRuntimeVersionID.Valid &&
		inst.PendingRuntimeVersionID.String == target &&
		!hasPendingImage(inst.PendingImage)
}

func evaluateTrackedNonUpgrading(rolloutID, target string, tracked sqlc.RuntimeRolloutInstance, inst sqlc.AgentInstance) trackedNonUpgradingAction {
	if tracked.Status != "waiting_image" && tracked.Status != "pending" {
		return nonUpgradingKeep
	}
	if inst.State == string(domain.StatePurged) {
		return nonUpgradingSuperseded
	}
	if inst.RuntimeVersionID == target {
		return nonUpgradingApplied
	}
	if tracked.Status == "waiting_image" {
		if !waitingImageAttrOK(rolloutID, tracked, inst) {
			return nonUpgradingSuperseded
		}
		return nonUpgradingKeep
	}
	if !pendingAttrOK(rolloutID, target, tracked, inst) {
		return nonUpgradingSuperseded
	}
	return nonUpgradingKeep
}

func evaluateRolloutCandidate(r sqlc.RuntimeRollout, inst sqlc.AgentInstance, tracked *sqlc.RuntimeRolloutInstance) rolloutCandidateAction {
	if tracked == nil {
		if !rolloutFirstTimeEligible(inst, r.RuntimeVersionID) || !rolloutIncludes(r, inst) {
			return candidateSkip
		}
		return candidateAdmit
	}
	switch tracked.Status {
	case "waiting_image":
		switch evaluateTrackedNonUpgrading(r.ID, r.RuntimeVersionID, *tracked, inst) {
		case nonUpgradingApplied:
			return candidateMarkApplied
		case nonUpgradingSuperseded:
			return candidateMarkSuper
		default:
			if inst.DataClass != domain.DataClassDurable || !rolloutIncludes(r, inst) {
				return candidateSkip
			}
			if inst.State != string(domain.StateRunning) && inst.State != string(domain.StateHibernated) && inst.State != string(domain.StateStopped) {
				return candidateSkip
			}
			return candidateWaitImage
		}
	case "pending":
		switch evaluateTrackedNonUpgrading(r.ID, r.RuntimeVersionID, *tracked, inst) {
		case nonUpgradingApplied:
			return candidateMarkApplied
		case nonUpgradingSuperseded:
			return candidateMarkSuper
		default:
			if inst.DataClass != domain.DataClassDurable || !rolloutIncludes(r, inst) {
				return candidateSkip
			}
			if inst.State != string(domain.StateRunning) && inst.State != string(domain.StateHibernated) && inst.State != string(domain.StateStopped) {
				return candidateSkip
			}
			return candidateContinue
		}
	default:
		return candidateSkip
	}
}

func countsTowardRemainingEligible(act rolloutCandidateAction) bool {
	return act == candidateAdmit || act == candidateWaitImage || act == candidateContinue
}

type upgradingEvalInput struct {
	OpStatus                 string
	OpErrorCode              string
	RolloutID                string
	TargetRuntimeID          string
	AppliedMutationSeq       int64
	InstanceLastRolloutID    string
	InstanceMutationSeq      int64
	InstanceHasPendingImage  bool
	InstanceRuntimeID        string
	InstancePendingRuntimeID string
	ImageReady               bool
}

type upgradingEvalDecision struct {
	Keep                                bool
	NextStatus                          string
	ClearOperationID                    bool
	ClearInstancePendingForWaitingImage bool
}

func evaluateUpgradingTransition(in upgradingEvalInput) upgradingEvalDecision {
	if in.OpStatus == lifecycle.OpStatusPending || in.OpStatus == lifecycle.OpStatusRunning {
		return upgradingEvalDecision{Keep: true, NextStatus: "upgrading"}
	}
	attrOK := in.InstanceLastRolloutID == in.RolloutID &&
		in.InstanceMutationSeq == in.AppliedMutationSeq &&
		!in.InstanceHasPendingImage &&
		(in.InstanceRuntimeID == in.TargetRuntimeID || in.InstancePendingRuntimeID == in.TargetRuntimeID)
	if !attrOK {
		if in.OpStatus == lifecycle.OpStatusSucceeded && in.InstanceRuntimeID == in.TargetRuntimeID {
			return upgradingEvalDecision{NextStatus: "applied"}
		}
		return upgradingEvalDecision{NextStatus: "superseded", ClearOperationID: true}
	}
	if in.OpStatus == lifecycle.OpStatusFailed {
		if in.OpErrorCode == "IDLE_RESTART_DEFERRED" {
			return upgradingEvalDecision{NextStatus: "pending", ClearOperationID: true}
		}
		return upgradingEvalDecision{NextStatus: "failed"}
	}
	if in.OpStatus == lifecycle.OpStatusSucceeded {
		if in.InstanceRuntimeID == in.TargetRuntimeID {
			return upgradingEvalDecision{NextStatus: "applied"}
		}
		if in.ImageReady {
			return upgradingEvalDecision{NextStatus: "pending", ClearOperationID: true}
		}
		return upgradingEvalDecision{
			NextStatus:                          "waiting_image",
			ClearOperationID:                    true,
			ClearInstancePendingForWaitingImage: true,
		}
	}
	if in.InstanceRuntimeID == in.TargetRuntimeID {
		return upgradingEvalDecision{NextStatus: "applied"}
	}
	return upgradingEvalDecision{NextStatus: "superseded", ClearOperationID: true}
}

func (s *RuntimeRolloutService) candidates(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, after string) ([]sqlc.AgentInstance, error) {
	return q.ListRuntimeRolloutCandidates(ctx, sqlc.ListRuntimeRolloutCandidatesParams{RuntimeVersionID: r.RuntimeVersionID, AfterID: after, MaxRows: runtimeRolloutBatch})
}

func (s *RuntimeRolloutService) view(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout) (RuntimeRolloutView, error) {
	progress, err := q.GetRuntimeRolloutProgress(ctx, sqlc.GetRuntimeRolloutProgressParams{RolloutID: r.ID})
	if err != nil {
		return RuntimeRolloutView{}, err
	}
	if r.Status == "cancelled" || r.Status == "completed" || r.RollbackStatus != "" {
		return newRuntimeRolloutView(r, progress, 0), nil
	}
	trackedRows, err := q.ListRuntimeRolloutInstancesForRollout(ctx, sqlc.ListRuntimeRolloutInstancesForRolloutParams{RolloutID: r.ID})
	if err != nil {
		return RuntimeRolloutView{}, err
	}
	trackedByInst := make(map[string]sqlc.RuntimeRolloutInstance, len(trackedRows))
	for _, tr := range trackedRows {
		trackedByInst[tr.InstanceID] = tr
	}
	var remaining int64
	after := ""
	for {
		rows, err := s.candidates(ctx, q, r, after)
		if err != nil {
			return RuntimeRolloutView{}, err
		}
		for _, inst := range rows {
			var trackedPtr *sqlc.RuntimeRolloutInstance
			if tr, ok := trackedByInst[inst.ID]; ok {
				trackedPtr = &tr
			}
			if countsTowardRemainingEligible(evaluateRolloutCandidate(r, inst, trackedPtr)) {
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
	if err := s.sweepRollbacks(ctx, now); err != nil {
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

func (s *RuntimeRolloutService) reconcileUpgradingRow(
	ctx context.Context,
	q *sqlc.Queries,
	r sqlc.RuntimeRollout,
	tr sqlc.RuntimeRolloutInstance,
	inst sqlc.AgentInstance,
) (sqlc.RuntimeRolloutInstance, bool, error) {
	var opStatus, opErrorCode string
	if tr.OperationID.Valid {
		op, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: tr.TenantID, ID: tr.OperationID.String})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return tr, false, err
		}
		if err == nil {
			opStatus, opErrorCode = op.Status, op.ErrorCode
		}
	}
	imgReady := true
	if opStatus == lifecycle.OpStatusSucceeded && inst.RuntimeVersionID != r.RuntimeVersionID && inst.CustomImageID.Valid {
		img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: inst.CustomImageID.String})
		if errors.Is(err, pgx.ErrNoRows) {
			imgReady = false
		} else if err != nil {
			return tr, false, err
		} else {
			_, _, ok, berr := lifecycle.ImageBuildFor(ctx, q, inst, img, r.RuntimeVersionID)
			if berr != nil {
				return tr, false, berr
			}
			imgReady = ok
		}
	}
	dec := evaluateUpgradingTransition(upgradingEvalInput{
		OpStatus:                 opStatus,
		OpErrorCode:              opErrorCode,
		RolloutID:                r.ID,
		TargetRuntimeID:          r.RuntimeVersionID,
		AppliedMutationSeq:       tr.AppliedMutationSeq,
		InstanceLastRolloutID:    inst.LastRuntimeRolloutID,
		InstanceMutationSeq:      inst.RuntimeVersionMutationSeq,
		InstanceHasPendingImage:  hasPendingImage(inst.PendingImage),
		InstanceRuntimeID:        inst.RuntimeVersionID,
		InstancePendingRuntimeID: inst.PendingRuntimeVersionID.String,
		ImageReady:               imgReady,
	})
	if dec.Keep {
		return tr, true, nil
	}
	if dec.ClearInstancePendingForWaitingImage {
		updatedInst, err := q.ClearRolloutPendingForWaitingImage(ctx, sqlc.ClearRolloutPendingForWaitingImageParams{
			TenantID:  inst.TenantID,
			ID:        inst.ID,
			RolloutID: r.ID,
		})
		if err != nil {
			return tr, false, err
		}
		if err := q.UpdateRuntimeRolloutInstanceStateAndSeq(ctx, sqlc.UpdateRuntimeRolloutInstanceStateAndSeqParams{
			TenantID:           tr.TenantID,
			RolloutID:          tr.RolloutID,
			InstanceID:         tr.InstanceID,
			Status:             dec.NextStatus,
			OperationID:        pgtype.Text{},
			AppliedMutationSeq: updatedInst.RuntimeVersionMutationSeq,
		}); err != nil {
			return tr, false, err
		}
		tr.Status = dec.NextStatus
		tr.OperationID = pgtype.Text{}
		tr.AppliedMutationSeq = updatedInst.RuntimeVersionMutationSeq
		return tr, false, nil
	}
	if dec.NextStatus == "superseded" {
		if err := q.MarkRuntimeRolloutInstanceSuperseded(ctx, sqlc.MarkRuntimeRolloutInstanceSupersededParams{
			TenantID:   tr.TenantID,
			RolloutID:  tr.RolloutID,
			InstanceID: tr.InstanceID,
		}); err != nil {
			return tr, false, err
		}
		tr.Status = "superseded"
		tr.OperationID = pgtype.Text{}
		return tr, false, nil
	}
	opID := tr.OperationID
	if dec.ClearOperationID {
		opID = pgtype.Text{}
	}
	if err := q.UpdateRuntimeRolloutInstanceStateAndSeq(ctx, sqlc.UpdateRuntimeRolloutInstanceStateAndSeqParams{
		TenantID:           tr.TenantID,
		RolloutID:          tr.RolloutID,
		InstanceID:         tr.InstanceID,
		Status:             dec.NextStatus,
		OperationID:        opID,
		AppliedMutationSeq: tr.AppliedMutationSeq,
	}); err != nil {
		return tr, false, err
	}
	tr.Status = dec.NextStatus
	tr.OperationID = opID
	return tr, false, nil
}

func (s *RuntimeRolloutService) reconcileNonUpgradingRow(
	ctx context.Context,
	q *sqlc.Queries,
	r sqlc.RuntimeRollout,
	tr sqlc.RuntimeRolloutInstance,
	inst sqlc.AgentInstance,
) error {
	switch evaluateTrackedNonUpgrading(r.ID, r.RuntimeVersionID, tr, inst) {
	case nonUpgradingApplied:
		return q.UpdateRuntimeRolloutInstanceStateAndSeq(ctx, sqlc.UpdateRuntimeRolloutInstanceStateAndSeqParams{
			TenantID:           tr.TenantID,
			RolloutID:          tr.RolloutID,
			InstanceID:         tr.InstanceID,
			Status:             "applied",
			OperationID:        tr.OperationID,
			AppliedMutationSeq: tr.AppliedMutationSeq,
		})
	case nonUpgradingSuperseded:
		return q.MarkRuntimeRolloutInstanceSuperseded(ctx, sqlc.MarkRuntimeRolloutInstanceSupersededParams{
			TenantID:   tr.TenantID,
			RolloutID:  tr.RolloutID,
			InstanceID: tr.InstanceID,
		})
	default:
		return nil
	}
}

func (s *RuntimeRolloutService) refresh(ctx context.Context, id string, now time.Time) error {
	return s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		r, err := q.LockRuntimeRollout(ctx, id)
		if err != nil {
			return err
		}
		rows, err := q.ListRuntimeRolloutInstancesForRollout(ctx, sqlc.ListRuntimeRolloutInstancesForRolloutParams{RolloutID: r.ID})
		if err != nil {
			return err
		}
		for _, tr := range rows {
			if tr.Status != "upgrading" && tr.Status != "waiting_image" && tr.Status != "pending" {
				continue
			}
			inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tr.TenantID, ID: tr.InstanceID})
			if errors.Is(err, pgx.ErrNoRows) {
				if merr := q.MarkRuntimeRolloutInstanceSuperseded(ctx, sqlc.MarkRuntimeRolloutInstanceSupersededParams{
					TenantID:   tr.TenantID,
					RolloutID:  tr.RolloutID,
					InstanceID: tr.InstanceID,
				}); merr != nil {
					return merr
				}
				continue
			}
			if err != nil {
				return err
			}
			if tr.Status == "upgrading" {
				if _, _, err := s.reconcileUpgradingRow(ctx, q, r, tr, inst); err != nil {
					return err
				}
				continue
			}
			if err := s.reconcileNonUpgradingRow(ctx, q, r, tr, inst); err != nil {
				return err
			}
		}
		if r.Status != "active" || r.RollbackStatus != "" {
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
		case (r.Strategy != "canary" || r.CanaryPercent == 100) && v.RemainingEligible == 0 && v.Progress.Pending == 0 && v.Progress.WaitingImage == 0 && v.Progress.Upgrading == 0:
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
	mayRestart := rollout.Strategy != "on_next_start" && candidate.DataClass == domain.DataClassDurable && rolloutIncludes(rollout, candidate)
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
		if err != nil || r.Status != "active" || r.RollbackStatus != "" {
			return err
		}
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: candidate.TenantID, ID: candidate.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		tracked, err := q.GetRuntimeRolloutInstance(ctx, sqlc.GetRuntimeRolloutInstanceParams{TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var trackedPtr *sqlc.RuntimeRolloutInstance
		if err == nil {
			trackedPtr = &tracked
		}
		act := evaluateRolloutCandidate(r, inst, trackedPtr)
		switch act {
		case candidateSkip:
			return nil
		case candidateMarkApplied:
			return q.UpdateRuntimeRolloutInstanceStateAndSeq(ctx, sqlc.UpdateRuntimeRolloutInstanceStateAndSeqParams{
				TenantID:           inst.TenantID,
				RolloutID:          r.ID,
				InstanceID:         inst.ID,
				Status:             "applied",
				OperationID:        tracked.OperationID,
				AppliedMutationSeq: tracked.AppliedMutationSeq,
			})
		case candidateMarkSuper:
			return q.MarkRuntimeRolloutInstanceSuperseded(ctx, sqlc.MarkRuntimeRolloutInstanceSupersededParams{
				TenantID:   inst.TenantID,
				RolloutID:  r.ID,
				InstanceID: inst.ID,
			})
		case candidateAdmit:
			targetRV, rvErr := q.GetRuntimeVersionByID(ctx, r.RuntimeVersionID)
			if rvErr != nil && !errors.Is(rvErr, pgx.ErrNoRows) {
				return rvErr
			}
			if rvErr == nil {
				compat, cerr := checkInstanceRuntimeMigrationCompatibility(ctx, q, inst, targetRV)
				if cerr != nil {
					return cerr
				}
				if !compat.Compatible {
					if err := q.TrackRuntimeRolloutInstanceWithSnapshot(ctx, sqlc.TrackRuntimeRolloutInstanceWithSnapshotParams{
						TenantID:                   inst.TenantID,
						RolloutID:                  r.ID,
						InstanceID:                 inst.ID,
						Status:                     "superseded",
						PreviousRuntimeVersionID:   text(inst.RuntimeVersionID),
						PreviousImage:              inst.Image,
						PreviousCustomImageID:      inst.CustomImageID,
						PreviousCustomImageBuildID: inst.CustomImageBuildID,
						AppliedMutationSeq:         inst.RuntimeVersionMutationSeq,
					}); err != nil {
						return err
					}
					return s.audit.Record(ctx, q, audit.Entry{
						TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "skipIncompatibleRuntimeRolloutInstance", ResourceType: "instance", ResourceID: inst.ID,
						Params: map[string]any{"rollout_id": r.ID, "runtime_version_id": r.RuntimeVersionID, "reason": compat.Reason, "unknown_migrations": compat.Unknown},
					})
				}
			}
			prevRuntimeID := inst.RuntimeVersionID
			prevImage := inst.Image
			prevCustomImageID := inst.CustomImageID
			prevCustomImageBuildID := inst.CustomImageBuildID
			if inst.CustomImageID.Valid {
				ready, err := s.imageReady(ctx, q, inst, r.RuntimeVersionID, false, time.Time{}, now)
				if err != nil {
					return err
				}
				if !ready {
					inst, err = q.SetRolloutWaitingAttribution(ctx, sqlc.SetRolloutWaitingAttributionParams{
						TenantID:  inst.TenantID,
						ID:        inst.ID,
						RolloutID: r.ID,
					})
					if err != nil {
						return err
					}
					if err := q.TrackRuntimeRolloutInstanceWithSnapshot(ctx, sqlc.TrackRuntimeRolloutInstanceWithSnapshotParams{
						TenantID:                   inst.TenantID,
						RolloutID:                  r.ID,
						InstanceID:                 inst.ID,
						Status:                     "waiting_image",
						PreviousRuntimeVersionID:   text(prevRuntimeID),
						PreviousImage:              prevImage,
						PreviousCustomImageID:      prevCustomImageID,
						PreviousCustomImageBuildID: prevCustomImageBuildID,
						AppliedMutationSeq:         inst.RuntimeVersionMutationSeq,
					}); err != nil {
						return err
					}
					return s.audit.Record(ctx, q, audit.Entry{
						TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "waitRuntimeRolloutImage", ResourceType: "instance", ResourceID: inst.ID,
						Params: map[string]any{"rollout_id": r.ID, "runtime_version_id": r.RuntimeVersionID, "custom_image_id": inst.CustomImageID.String},
					})
				}
			}
			inst, err = q.SetRolloutPendingRuntime(ctx, sqlc.SetRolloutPendingRuntimeParams{
				TenantID:         inst.TenantID,
				ID:               inst.ID,
				RuntimeVersionID: text(r.RuntimeVersionID),
				RolloutID:        r.ID,
			})
			if err != nil {
				return err
			}
			if err := q.TrackRuntimeRolloutInstanceWithSnapshot(ctx, sqlc.TrackRuntimeRolloutInstanceWithSnapshotParams{
				TenantID:                   inst.TenantID,
				RolloutID:                  r.ID,
				InstanceID:                 inst.ID,
				Status:                     "pending",
				PreviousRuntimeVersionID:   text(prevRuntimeID),
				PreviousImage:              prevImage,
				PreviousCustomImageID:      prevCustomImageID,
				PreviousCustomImageBuildID: prevCustomImageBuildID,
				AppliedMutationSeq:         inst.RuntimeVersionMutationSeq,
			}); err != nil {
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "scheduleRuntimeRolloutInstance", ResourceType: "instance", ResourceID: inst.ID,
				Params: map[string]any{"rollout_id": r.ID, "runtime_version_id": r.RuntimeVersionID},
			}); err != nil {
				return err
			}
		case candidateWaitImage:
			targetRV, rvErr := q.GetRuntimeVersionByID(ctx, r.RuntimeVersionID)
			if rvErr != nil && !errors.Is(rvErr, pgx.ErrNoRows) {
				return rvErr
			}
			if rvErr == nil {
				compat, cerr := checkInstanceRuntimeMigrationCompatibility(ctx, q, inst, targetRV)
				if cerr != nil {
					return cerr
				}
				if !compat.Compatible {
					if err := q.MarkRuntimeRolloutInstanceSuperseded(ctx, sqlc.MarkRuntimeRolloutInstanceSupersededParams{
						TenantID:   inst.TenantID,
						RolloutID:  r.ID,
						InstanceID: inst.ID,
					}); err != nil {
						return err
					}
					return s.audit.Record(ctx, q, audit.Entry{
						TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "skipIncompatibleRuntimeRolloutInstance", ResourceType: "instance", ResourceID: inst.ID,
						Params: map[string]any{"rollout_id": r.ID, "runtime_version_id": r.RuntimeVersionID, "reason": compat.Reason, "unknown_migrations": compat.Unknown},
					})
				}
			}
			if inst.CustomImageID.Valid {
				ready, err := s.imageReady(ctx, q, inst, r.RuntimeVersionID, false, time.Time{}, now)
				if err != nil {
					return err
				}
				if !ready {
					return nil
				}
			}
			inst, err = q.SetRolloutPendingRuntime(ctx, sqlc.SetRolloutPendingRuntimeParams{
				TenantID:         inst.TenantID,
				ID:               inst.ID,
				RuntimeVersionID: text(r.RuntimeVersionID),
				RolloutID:        r.ID,
			})
			if err != nil {
				return err
			}
			if err := q.UpdateRuntimeRolloutInstanceStateAndSeq(ctx, sqlc.UpdateRuntimeRolloutInstanceStateAndSeqParams{
				TenantID:           inst.TenantID,
				RolloutID:          r.ID,
				InstanceID:         inst.ID,
				Status:             "pending",
				OperationID:        pgtype.Text{},
				AppliedMutationSeq: inst.RuntimeVersionMutationSeq,
			}); err != nil {
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "scheduleRuntimeRolloutInstance", ResourceType: "instance", ResourceID: inst.ID,
				Params: map[string]any{"rollout_id": r.ID, "runtime_version_id": r.RuntimeVersionID},
			}); err != nil {
				return err
			}
		case candidateContinue:
			targetRV, rvErr := q.GetRuntimeVersionByID(ctx, r.RuntimeVersionID)
			if rvErr != nil && !errors.Is(rvErr, pgx.ErrNoRows) {
				return rvErr
			}
			if rvErr == nil {
				compat, cerr := checkInstanceRuntimeMigrationCompatibility(ctx, q, inst, targetRV)
				if cerr != nil {
					return cerr
				}
				if !compat.Compatible {
					if inst.PendingRuntimeVersionID.Valid && inst.PendingRuntimeVersionID.String == r.RuntimeVersionID && inst.LastRuntimeRolloutID == r.ID {
						if _, perr := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{
							TenantID: inst.TenantID,
							ID:       inst.ID,
						}); perr != nil {
							return perr
						}
					}
					if err := q.MarkRuntimeRolloutInstanceSuperseded(ctx, sqlc.MarkRuntimeRolloutInstanceSupersededParams{
						TenantID:   inst.TenantID,
						RolloutID:  r.ID,
						InstanceID: inst.ID,
					}); err != nil {
						return err
					}
					return s.audit.Record(ctx, q, audit.Entry{
						TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "skipIncompatibleRuntimeRolloutInstance", ResourceType: "instance", ResourceID: inst.ID,
						Params: map[string]any{"rollout_id": r.ID, "runtime_version_id": r.RuntimeVersionID, "reason": compat.Reason, "unknown_migrations": compat.Unknown},
					})
				}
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

func isTerminalRollbackState(state string) bool {
	switch state {
	case domain.RuntimeRolloutRollbackStateRolledBack,
		domain.RuntimeRolloutRollbackStateFailed,
		domain.RuntimeRolloutRollbackStateSkippedIncompatible,
		domain.RuntimeRolloutRollbackStateSkippedOverridden,
		domain.RuntimeRolloutRollbackStateSkippedNotApplied:
		return true
	}
	return false
}

type rollbackEvalInput struct {
	RolloutID               string
	TargetRuntimeID         string
	Tracked                 sqlc.RuntimeRolloutInstance
	InstanceFound           bool
	Instance                sqlc.AgentInstance
	HasActiveInstanceOp     bool
	ActiveRolloutOpInFlight bool
	PrevRuntimeFound        bool
	PrevRuntimeStatus       string
	MigrationCompat         runtimeMigrationCompatResult
	PrevCustomBuildUsable   bool
}

type rollbackEvalDecision struct {
	NextState            string
	Reason               string
	ClearRolloutPending  bool
	ExecuteRollback      bool
	PinCustomImageID     string
	PinCustomImageBuild  string
	ResetToStandardImage bool
}

func evaluateRollbackInstance(in rollbackEvalInput) rollbackEvalDecision {
	if isTerminalRollbackState(in.Tracked.RollbackState) {
		return rollbackEvalDecision{NextState: in.Tracked.RollbackState, Reason: in.Tracked.RollbackReason}
	}
	if !in.InstanceFound || in.Instance.State == string(domain.StatePurged) {
		return rollbackEvalDecision{
			NextState: domain.RuntimeRolloutRollbackStateSkippedOverridden,
			Reason:    "instance_purged",
		}
	}
	if in.ActiveRolloutOpInFlight || in.HasActiveInstanceOp || isTransientInstanceState(in.Instance.State) {
		return rollbackEvalDecision{
			NextState: domain.RuntimeRolloutRollbackStateWaitingActiveOp,
			Reason:    "active_operation",
		}
	}
	if in.Tracked.Status == "superseded" {
		return rollbackEvalDecision{
			NextState: domain.RuntimeRolloutRollbackStateSkippedOverridden,
			Reason:    "superseded",
		}
	}
	if in.Instance.LastRuntimeRolloutID != in.RolloutID || in.Instance.RuntimeVersionMutationSeq != in.Tracked.AppliedMutationSeq {
		return rollbackEvalDecision{
			NextState: domain.RuntimeRolloutRollbackStateSkippedOverridden,
			Reason:    "external_runtime_or_image_change",
		}
	}
	if hasPendingImage(in.Instance.PendingImage) {
		return rollbackEvalDecision{
			NextState: domain.RuntimeRolloutRollbackStateSkippedOverridden,
			Reason:    "pending_image_set",
		}
	}
	if in.Instance.PendingRuntimeVersionID.Valid && in.Instance.PendingRuntimeVersionID.String != in.TargetRuntimeID {
		return rollbackEvalDecision{
			NextState: domain.RuntimeRolloutRollbackStateSkippedOverridden,
			Reason:    "pending_runtime_overridden",
		}
	}
	if effectiveInstanceRuntimeVersionID(in.Instance) != in.TargetRuntimeID && in.Instance.RuntimeVersionID != in.TargetRuntimeID {
		return rollbackEvalDecision{
			NextState:           domain.RuntimeRolloutRollbackStateSkippedNotApplied,
			Reason:              "not_applied",
			ClearRolloutPending: in.Instance.PendingRuntimeVersionID.Valid && in.Instance.PendingRuntimeVersionID.String == in.TargetRuntimeID,
		}
	}
	if !in.Tracked.PreviousRuntimeVersionID.Valid || in.Tracked.PreviousRuntimeVersionID.String == "" {
		return rollbackEvalDecision{
			NextState: domain.RuntimeRolloutRollbackStateSkippedNotApplied,
			Reason:    "missing_previous_runtime",
		}
	}
	if in.Tracked.PreviousRuntimeVersionID.String == in.Instance.RuntimeVersionID {
		return rollbackEvalDecision{
			NextState: domain.RuntimeRolloutRollbackStateSkippedNotApplied,
			Reason:    "already_on_previous_runtime",
		}
	}
	switch domain.InstanceState(in.Instance.State) {
	case domain.StateArchived, domain.StateReclaiming, domain.StateDeletePending, domain.StateDeleting:
		return rollbackEvalDecision{
			NextState: domain.RuntimeRolloutRollbackStateSkippedOverridden,
			Reason:    "instance_" + in.Instance.State,
		}
	}
	if !in.PrevRuntimeFound || in.PrevRuntimeStatus == domain.RuntimeBlocked {
		return rollbackEvalDecision{
			NextState: domain.RuntimeRolloutRollbackStateSkippedIncompatible,
			Reason:    "previous_runtime_unavailable",
		}
	}
	if !in.MigrationCompat.Compatible {
		reason := in.MigrationCompat.Reason
		if reason == "" {
			reason = "incompatible_t3_migrations"
		}
		if len(in.MigrationCompat.Unknown) > 0 {
			reason = fmt.Sprintf("%s:%v", reason, in.MigrationCompat.Unknown)
		}
		return rollbackEvalDecision{
			NextState: domain.RuntimeRolloutRollbackStateSkippedIncompatible,
			Reason:    reason,
		}
	}
	if in.Tracked.PreviousCustomImageID.Valid && in.Tracked.PreviousCustomImageID.String != "" {
		if !in.PrevCustomBuildUsable {
			return rollbackEvalDecision{
				NextState: domain.RuntimeRolloutRollbackStateSkippedIncompatible,
				Reason:    "previous_custom_image_build_unavailable",
			}
		}
		return rollbackEvalDecision{
			ExecuteRollback:     true,
			PinCustomImageID:    in.Tracked.PreviousCustomImageID.String,
			PinCustomImageBuild: in.Tracked.PreviousCustomImageBuildID.String,
		}
	}
	return rollbackEvalDecision{
		ExecuteRollback:      true,
		ResetToStandardImage: in.Instance.CustomImageID.Valid,
	}
}

func summarizeRollback(rows []sqlc.RuntimeRolloutInstance) RuntimeRolloutRollbackSummary {
	var s RuntimeRolloutRollbackSummary
	for _, row := range rows {
		switch row.RollbackState {
		case "", domain.RuntimeRolloutRollbackStatePending:
			s.Pending++
		case domain.RuntimeRolloutRollbackStateRollingBack:
			s.RollingBack++
		case domain.RuntimeRolloutRollbackStateRolledBack:
			s.RolledBack++
		case domain.RuntimeRolloutRollbackStateFailed:
			s.Failed++
		case domain.RuntimeRolloutRollbackStateSkippedIncompatible:
			s.SkippedIncompatible++
		case domain.RuntimeRolloutRollbackStateSkippedOverridden:
			s.SkippedOverridden++
		case domain.RuntimeRolloutRollbackStateSkippedNotApplied:
			s.SkippedNotApplied++
		case domain.RuntimeRolloutRollbackStateWaitingActiveOp:
			s.WaitingActiveOp++
		default:
			s.Pending++
		}
	}
	return s
}

func rollbackFinished(summary RuntimeRolloutRollbackSummary, activeRolloutOps int64) bool {
	return summary.Pending == 0 &&
		summary.RollingBack == 0 &&
		summary.WaitingActiveOp == 0 &&
		activeRolloutOps == 0
}

func (s *RuntimeRolloutService) sweepRollbacks(ctx context.Context, _ time.Time) error {
	var rollouts []sqlc.RuntimeRollout
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		rollouts, err = q.ListRollingBackRuntimeRollouts(ctx)
		return err
	}); err != nil {
		return fmt.Errorf("list rolling back runtime rollouts: %w", err)
	}
	for _, r := range rollouts {
		if err := ctx.Err(); err != nil {
			return err
		}
		var rows []sqlc.RuntimeRolloutInstance
		if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			rows, err = q.ListRuntimeRolloutInstancesForRollout(ctx, sqlc.ListRuntimeRolloutInstancesForRolloutParams{RolloutID: r.ID})
			return err
		}); err != nil {
			return fmt.Errorf("list rollback instances for rollout %s: %w", r.ID, err)
		}
		for _, tr := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			if isTerminalRollbackState(tr.RollbackState) {
				continue
			}
			if err := s.advanceRollbackInstance(ctx, r.ID, tr.TenantID, tr.InstanceID); err != nil {
				return fmt.Errorf("advance rollback rollout %s instance %s: %w", r.ID, tr.InstanceID, err)
			}
		}
		if err := s.finalizeRollbackProgress(ctx, r.ID); err != nil {
			return fmt.Errorf("finalize rollback rollout %s: %w", r.ID, err)
		}
	}
	return nil
}

func (s *RuntimeRolloutService) advanceRollbackInstance(ctx context.Context, rolloutID, tenantID, instanceID string) error {
	return s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		r, err := q.LockRuntimeRollout(ctx, rolloutID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && r.RollbackStatus != domain.RuntimeRolloutRollbackRollingBack) {
			return nil
		}
		if err != nil {
			return err
		}
		tr, err := q.GetRuntimeRolloutInstance(ctx, sqlc.GetRuntimeRolloutInstanceParams{
			TenantID:   tenantID,
			RolloutID:  rolloutID,
			InstanceID: instanceID,
		})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && isTerminalRollbackState(tr.RollbackState)) {
			return nil
		}
		if err != nil {
			return err
		}
		inst, ierr := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
		instFound := ierr == nil
		if ierr != nil && !errors.Is(ierr, pgx.ErrNoRows) {
			return ierr
		}

		if tr.RollbackState == domain.RuntimeRolloutRollbackStateRollingBack {
			return s.reconcileRollingBackInstance(ctx, q, tr, instFound, inst)
		}

		activeRolloutOpInFlight := false
		if instFound && tr.Status == "upgrading" {
			var stillRunning bool
			tr, stillRunning, err = s.reconcileUpgradingRow(ctx, q, r, tr, inst)
			if err != nil {
				return err
			}
			activeRolloutOpInFlight = stillRunning
		}

		hasActiveInstanceOp := false
		if instFound && !activeRolloutOpInFlight {
			if _, aerr := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID}); aerr == nil {
				hasActiveInstanceOp = true
			} else if !errors.Is(aerr, pgx.ErrNoRows) {
				return aerr
			}
		}

		var (
			prevFound       bool
			prevStatus      string
			compat          = runtimeMigrationCompatResult{Compatible: true}
			prevBuildUsable bool
		)
		if instFound && !activeRolloutOpInFlight && !hasActiveInstanceOp && tr.PreviousRuntimeVersionID.Valid && tr.PreviousRuntimeVersionID.String != "" {
			prevRV, perr := q.GetRuntimeVersionByID(ctx, tr.PreviousRuntimeVersionID.String)
			if perr == nil {
				prevFound = true
				prevStatus = prevRV.Status
				compat, err = checkInstanceRuntimeMigrationCompatibility(ctx, q, inst, prevRV)
				if err != nil {
					return err
				}
				if tr.PreviousCustomImageID.Valid && tr.PreviousCustomImageID.String != "" {
					prevBuildUsable, err = rollbackCustomBuildUsable(ctx, q, inst, tr, prevRV.ID)
					if err != nil {
						return err
					}
				}
			} else if !errors.Is(perr, pgx.ErrNoRows) {
				return perr
			}
		}

		dec := evaluateRollbackInstance(rollbackEvalInput{
			RolloutID:               r.ID,
			TargetRuntimeID:         r.RuntimeVersionID,
			Tracked:                 tr,
			InstanceFound:           instFound,
			Instance:                inst,
			HasActiveInstanceOp:     hasActiveInstanceOp,
			ActiveRolloutOpInFlight: activeRolloutOpInFlight,
			PrevRuntimeFound:        prevFound,
			PrevRuntimeStatus:       prevStatus,
			MigrationCompat:         compat,
			PrevCustomBuildUsable:   prevBuildUsable,
		})
		if !dec.ExecuteRollback {
			if dec.ClearRolloutPending {
				if _, perr := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{
					TenantID: inst.TenantID,
					ID:       inst.ID,
				}); perr != nil {
					return perr
				}
			}
			return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
				TenantID:       tr.TenantID,
				RolloutID:      tr.RolloutID,
				InstanceID:     tr.InstanceID,
				RollbackState:  dec.NextState,
				RollbackReason: dec.Reason,
			})
		}

		if inst, err = q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{
			TenantID:         inst.TenantID,
			ID:               inst.ID,
			RuntimeVersionID: text(tr.PreviousRuntimeVersionID.String),
		}); err != nil {
			return err
		}
		if dec.PinCustomImageID != "" {
			imgID := dec.PinCustomImageID
			rawPI, merr := json.Marshal(domain.PendingImage{
				CustomImageID:      &imgID,
				CustomImageBuildID: dec.PinCustomImageBuild,
			})
			if merr != nil {
				return merr
			}
			if inst, err = q.SetPendingImage(ctx, sqlc.SetPendingImageParams{
				TenantID:     inst.TenantID,
				ID:           inst.ID,
				PendingImage: rawPI,
			}); err != nil {
				return err
			}
		} else if dec.ResetToStandardImage {
			if inst, err = q.SetPendingImage(ctx, sqlc.SetPendingImageParams{
				TenantID:     inst.TenantID,
				ID:           inst.ID,
				PendingImage: domain.MarshalPendingImage(""),
			}); err != nil {
				return err
			}
		}

		if inst.State == string(domain.StateRunning) {
			op, _, berr := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpRestart, domain.StateRestarting, lifecycle.Actor{System: true}, "")
			if errors.Is(berr, domain.ErrOperationInProgress) {
				return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
					TenantID:       tr.TenantID,
					RolloutID:      tr.RolloutID,
					InstanceID:     tr.InstanceID,
					RollbackState:  domain.RuntimeRolloutRollbackStateWaitingActiveOp,
					RollbackReason: "active_operation",
				})
			}
			if berr != nil {
				return berr
			}
			return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
				TenantID:            tr.TenantID,
				RolloutID:           tr.RolloutID,
				InstanceID:          tr.InstanceID,
				RollbackState:       domain.RuntimeRolloutRollbackStateRollingBack,
				RollbackOperationID: text(op.ID),
			})
		}
		if inst.State == string(domain.StateStopped) || (inst.State == string(domain.StateHibernated) && !inst.SandboxImage.Valid) {
			appliedInst, applyRes, aerr := lifecycle.ApplyPending(ctx, q, inst)
			if aerr != nil {
				return aerr
			}
			if applyRes.Applied && rollbackSnapshotRestored(tr, appliedInst) {
				return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
					TenantID:       tr.TenantID,
					RolloutID:      tr.RolloutID,
					InstanceID:     tr.InstanceID,
					RollbackState:  domain.RuntimeRolloutRollbackStateRolledBack,
					RollbackReason: "applied_while_offline",
				})
			}
			return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
				TenantID:       tr.TenantID,
				RolloutID:      tr.RolloutID,
				InstanceID:     tr.InstanceID,
				RollbackState:  domain.RuntimeRolloutRollbackStateFailed,
				RollbackReason: "rollback_image_not_restored",
			})
		}
		return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
			TenantID:       tr.TenantID,
			RolloutID:      tr.RolloutID,
			InstanceID:     tr.InstanceID,
			RollbackState:  domain.RuntimeRolloutRollbackStateRollingBack,
			RollbackReason: "scheduled_on_next_start",
		})
	})
}

func rollbackSnapshotRestored(tr sqlc.RuntimeRolloutInstance, inst sqlc.AgentInstance) bool {
	if !tr.PreviousRuntimeVersionID.Valid || inst.RuntimeVersionID != tr.PreviousRuntimeVersionID.String {
		return false
	}
	if tr.PreviousImage != "" && inst.Image != tr.PreviousImage {
		return false
	}
	if inst.CustomImageID.Valid != tr.PreviousCustomImageID.Valid || inst.CustomImageID.String != tr.PreviousCustomImageID.String {
		return false
	}
	if inst.CustomImageBuildID.Valid != tr.PreviousCustomImageBuildID.Valid || inst.CustomImageBuildID.String != tr.PreviousCustomImageBuildID.String {
		return false
	}
	if inst.PendingRuntimeVersionID.Valid || hasPendingImage(inst.PendingImage) {
		return false
	}
	return true
}

func (s *RuntimeRolloutService) reconcileRollingBackInstance(
	ctx context.Context,
	q *sqlc.Queries,
	tr sqlc.RuntimeRolloutInstance,
	instFound bool,
	inst sqlc.AgentInstance,
) error {
	if !tr.RollbackOperationID.Valid {
		if tr.RollbackReason == "scheduled_on_next_start" {
			if !instFound || inst.State == string(domain.StatePurged) {
				return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
					TenantID:       tr.TenantID,
					RolloutID:      tr.RolloutID,
					InstanceID:     tr.InstanceID,
					RollbackState:  domain.RuntimeRolloutRollbackStateSkippedNotApplied,
					RollbackReason: "instance_absent",
				})
			}
			activeOp, aerr := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{
				TenantID:   inst.TenantID,
				InstanceID: inst.ID,
			})
			if aerr == nil {
				if activeOp.Type == lifecycle.OpStart || activeOp.Type == lifecycle.OpWake ||
					activeOp.Type == lifecycle.OpRestart || activeOp.Type == lifecycle.OpRebuild {
					return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
						TenantID:            tr.TenantID,
						RolloutID:           tr.RolloutID,
						InstanceID:          tr.InstanceID,
						RollbackState:       domain.RuntimeRolloutRollbackStateRollingBack,
						RollbackOperationID: text(activeOp.ID),
						RollbackReason:      tr.RollbackReason,
					})
				}
				return nil
			}
			if !errors.Is(aerr, pgx.ErrNoRows) {
				return aerr
			}
			if inst.State == string(domain.StateStarting) || inst.State == string(domain.StateRebuilding) {
				return nil
			}
			if rollbackSnapshotRestored(tr, inst) {
				latestOp, lerr := q.GetLatestOperation(ctx, sqlc.GetLatestOperationParams{
					TenantID:   inst.TenantID,
					InstanceID: inst.ID,
				})
				if lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
					return lerr
				}
				if lerr == nil && (latestOp.Type == lifecycle.OpStart || latestOp.Type == lifecycle.OpWake ||
					latestOp.Type == lifecycle.OpRestart || latestOp.Type == lifecycle.OpRebuild) {
					switch latestOp.Status {
					case lifecycle.OpStatusPending, lifecycle.OpStatusRunning:
						return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
							TenantID:            tr.TenantID,
							RolloutID:           tr.RolloutID,
							InstanceID:          tr.InstanceID,
							RollbackState:       domain.RuntimeRolloutRollbackStateRollingBack,
							RollbackOperationID: text(latestOp.ID),
							RollbackReason:      tr.RollbackReason,
						})
					case lifecycle.OpStatusFailed:
						reason := latestOp.ErrorMessage
						if reason == "" {
							reason = "rollback_operation_failed"
						}
						return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
							TenantID:            tr.TenantID,
							RolloutID:           tr.RolloutID,
							InstanceID:          tr.InstanceID,
							RollbackState:       domain.RuntimeRolloutRollbackStateFailed,
							RollbackOperationID: text(latestOp.ID),
							RollbackReason:      reason,
						})
					}
				}
				if sandboxImageOf(inst).Stale() {
					return nil
				}
				return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
					TenantID:       tr.TenantID,
					RolloutID:      tr.RolloutID,
					InstanceID:     tr.InstanceID,
					RollbackState:  domain.RuntimeRolloutRollbackStateRolledBack,
					RollbackReason: "verified_after_restart",
				})
			}
			if !inst.PendingRuntimeVersionID.Valid || inst.PendingRuntimeVersionID.String != tr.PreviousRuntimeVersionID.String {
				return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
					TenantID:       tr.TenantID,
					RolloutID:      tr.RolloutID,
					InstanceID:     tr.InstanceID,
					RollbackState:  domain.RuntimeRolloutRollbackStateSkippedOverridden,
					RollbackReason: "external_runtime_or_image_change",
				})
			}
			return nil
		}
		return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
			TenantID:       tr.TenantID,
			RolloutID:      tr.RolloutID,
			InstanceID:     tr.InstanceID,
			RollbackState:  domain.RuntimeRolloutRollbackStateFailed,
			RollbackReason: "rollback_operation_missing",
		})
	}
	op, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: tr.TenantID, ID: tr.RollbackOperationID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
			TenantID:       tr.TenantID,
			RolloutID:      tr.RolloutID,
			InstanceID:     tr.InstanceID,
			RollbackState:  domain.RuntimeRolloutRollbackStateFailed,
			RollbackReason: "rollback_operation_missing",
		})
	}
	if err != nil {
		return err
	}
	switch op.Status {
	case lifecycle.OpStatusPending, lifecycle.OpStatusRunning:
		return nil
	case lifecycle.OpStatusSucceeded:
		if instFound && rollbackSnapshotRestored(tr, inst) && !sandboxImageOf(inst).Stale() {
			return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
				TenantID:            tr.TenantID,
				RolloutID:           tr.RolloutID,
				InstanceID:          tr.InstanceID,
				RollbackState:       domain.RuntimeRolloutRollbackStateRolledBack,
				RollbackOperationID: tr.RollbackOperationID,
			})
		}
		return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
			TenantID:            tr.TenantID,
			RolloutID:           tr.RolloutID,
			InstanceID:          tr.InstanceID,
			RollbackState:       domain.RuntimeRolloutRollbackStateFailed,
			RollbackOperationID: tr.RollbackOperationID,
			RollbackReason:      "rollback_image_not_restored",
		})
	default:
		if op.ErrorCode == "IDLE_RESTART_DEFERRED" {
			return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
				TenantID:      tr.TenantID,
				RolloutID:     tr.RolloutID,
				InstanceID:    tr.InstanceID,
				RollbackState: domain.RuntimeRolloutRollbackStatePending,
			})
		}
		reason := op.ErrorCode
		if reason == "" {
			reason = op.ErrorMessage
		}
		if reason == "" {
			reason = "rollback_operation_failed"
		}
		return q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
			TenantID:            tr.TenantID,
			RolloutID:           tr.RolloutID,
			InstanceID:          tr.InstanceID,
			RollbackState:       domain.RuntimeRolloutRollbackStateFailed,
			RollbackOperationID: tr.RollbackOperationID,
			RollbackReason:      reason,
		})
	}
}

func rollbackCustomBuildUsable(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, tr sqlc.RuntimeRolloutInstance, prevRuntimeID string) (bool, error) {
	if tr.PreviousCustomImageBuildID.Valid && tr.PreviousCustomImageBuildID.String != "" {
		b, err := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{
			TenantID: inst.TenantID,
			ID:       tr.PreviousCustomImageBuildID.String,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return b.Status == domain.BuildSucceeded &&
			b.ImageRef != "" &&
			b.CustomImageID == tr.PreviousCustomImageID.String &&
			b.RuntimeVersionID == prevRuntimeID, nil
	}
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: tr.PreviousCustomImageID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, _, ok, err := lifecycle.ImageBuildFor(ctx, q, inst, img, prevRuntimeID)
	return ok, err
}

func (s *RuntimeRolloutService) finalizeRollbackProgress(ctx context.Context, rolloutID string) error {
	return s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		r, err := q.LockRuntimeRollout(ctx, rolloutID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && r.RollbackStatus != domain.RuntimeRolloutRollbackRollingBack) {
			return nil
		}
		if err != nil {
			return err
		}
		rows, err := q.ListRuntimeRolloutInstancesForRollout(ctx, sqlc.ListRuntimeRolloutInstancesForRolloutParams{RolloutID: r.ID})
		if err != nil {
			return err
		}
		var activeRolloutOps int64
		for _, row := range rows {
			if row.Status != "upgrading" || !row.OperationID.Valid {
				continue
			}
			op, oerr := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: row.TenantID, ID: row.OperationID.String})
			if errors.Is(oerr, pgx.ErrNoRows) {
				continue
			}
			if oerr != nil {
				return oerr
			}
			if op.Status == lifecycle.OpStatusPending || op.Status == lifecycle.OpStatusRunning {
				activeRolloutOps++
			}
		}
		summary := summarizeRollback(rows)
		summaryRaw, err := json.Marshal(summary)
		if err != nil {
			return err
		}
		done := rollbackFinished(summary, activeRolloutOps)
		nextStatus := domain.RuntimeRolloutRollbackRollingBack
		if done {
			nextStatus = domain.RuntimeRolloutRollbackRolledBack
		}
		if _, err := q.UpdateRuntimeRolloutRollbackProgress(ctx, sqlc.UpdateRuntimeRolloutRollbackProgressParams{
			ID:              r.ID,
			RollbackStatus:  nextStatus,
			RollbackSummary: summaryRaw,
		}); err != nil {
			return err
		}
		if !done {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorType: audit.ActorSystem, ActorID: "system",
			Action: "completeRuntimeRolloutRollback", ResourceType: "runtime_rollout", ResourceID: r.ID,
			Params: map[string]any{"runtime_version_id": r.RuntimeVersionID, "summary": summary},
		})
	})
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
