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
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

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

const runtimeRolloutRecoveryTimeout = 24 * time.Hour

func runtimeRolloutMetadataCurrent(r sqlc.RuntimeRollout, rv sqlc.RuntimeVersion) bool {
	return r.MetadataRevision == rv.MetadataRevision
}

func forwardRolloutPauseReason(r sqlc.RuntimeRollout, rv sqlc.RuntimeVersion) string {
	if rv.Status == domain.RuntimeBlocked {
		return "target_runtime_blocked"
	}
	if !runtimeRolloutMetadataCurrent(r, rv) || rv.Status != domain.RuntimePublished || !rv.IsDefault {
		return "runtime_metadata_or_default_changed"
	}
	return ""
}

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

		if _, err := q.LockPlatformDefaultRuntimeRevision(ctx); err != nil {
			return err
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
			ID: ids.New(ids.RuntimeRollout), RuntimeVersionID: rv.ID, MetadataRevision: rv.MetadataRevision, Strategy: in.Strategy,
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
		target, err := q.GetRuntimeVersionByID(ctx, r.RuntimeVersionID)
		if err != nil {
			return err
		}
		if !runtimeRolloutMetadataCurrent(r, target) {
			return errs.New(errs.CodeConflict, "rollout rollback snapshot predates runtime metadata")
		}
		rows, err := q.ListRuntimeRolloutInstancesForRollout(ctx, sqlc.ListRuntimeRolloutInstancesForRolloutParams{RolloutID: r.ID})
		if err != nil {
			return err
		}
		for i := range rows {
			if err := s.initializeRollbackInstance(ctx, q, r, &rows[i]); err != nil {
				return err
			}
		}
		if err := q.LockRollbackImageBuilds(ctx, r.ID); err != nil {
			return err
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

func (s *RuntimeRolloutService) updateRollbackProgress(ctx context.Context, q *sqlc.Queries, tr *sqlc.RuntimeRolloutInstance, next, reason string, opID pgtype.Text) error {
	evidence := opID
	if !evidence.Valid {
		evidence = tr.RollbackOperationID
	}
	return s.writeRollbackProgress(ctx, q, tr, next, reason, opID, evidence)
}

func rollbackAuditReason(from, reason string) string {
	code, _, _ := strings.Cut(reason, ":")
	switch code {
	case "target_migrations_unknown", "unknown_t3_migrations", "t3_migrations_unverified", "incompatible_t3_migrations":
		return code
	}
	switch reason {
	case "active_operation", "operation_timeout_manual_recovery", "rollback_wait_timeout_manual_recovery",
		"superseded", "instance_purged", "instance_absent", "instance_recovery_required",
		"instance_archived", "instance_reclaiming", "instance_delete_pending", "instance_deleting",
		"external_runtime_or_image_change", "pending_image_set", "pending_runtime_overridden",
		"not_applied", "missing_previous_runtime", "already_on_previous_runtime",
		"previous_runtime_unavailable", "previous_custom_image_build_unavailable",
		"sandbox_retained_previous_image", "sandbox_rebuild_required", "applied_while_offline",
		"rollback_image_not_restored", "scheduled_on_next_start", "rollback_operation_missing",
		"rollback_operation_mismatch", "verified_after_restart":
		return reason
	}
	if reason != "" {
		return "rollback_operation_failed"
	}
	if from == "" {
		return "rollback_requested"
	}
	return "rollback_progress"
}

func (s *RuntimeRolloutService) writeRollbackProgress(ctx context.Context, q *sqlc.Queries, tr *sqlc.RuntimeRolloutInstance, next, reason string, opID, evidence pgtype.Text) error {
	if tr.RollbackState == next && tr.RollbackReason == reason && tr.RollbackOperationID == opID {
		return nil
	}
	if err := q.UpdateRuntimeRolloutInstanceRollback(ctx, sqlc.UpdateRuntimeRolloutInstanceRollbackParams{
		TenantID: tr.TenantID, RolloutID: tr.RolloutID, InstanceID: tr.InstanceID,
		RollbackState: next, RollbackReason: reason, RollbackOperationID: opID,
	}); err != nil {
		return err
	}
	event := rollbackAuditReason(tr.RollbackState, reason)
	if err := lifecycle.RecordRolloutTransition(ctx, q, s.audit, *tr, "rollback", tr.RollbackState, next, event, evidence); err != nil {
		return err
	}
	tr.RollbackState, tr.RollbackReason, tr.RollbackOperationID = next, reason, opID
	return nil
}

func (s *RuntimeRolloutService) initializeRollbackInstance(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, tr *sqlc.RuntimeRolloutInstance) error {
	if tr.Status == "superseded" {
		return s.updateRollbackProgress(ctx, q, tr, domain.RuntimeRolloutRollbackStateSkippedOverridden, "superseded", pgtype.Text{})
	}
	if tr.Status == "waiting_image" || tr.Status == "pending" {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tr.TenantID, ID: tr.InstanceID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && inst.State == string(domain.StatePurged)) {
			return s.updateRollbackProgress(ctx, q, tr, domain.RuntimeRolloutRollbackStateSkippedOverridden, "instance_purged", pgtype.Text{})
		}
		if err != nil {
			return err
		}
		active, actErr := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if actErr != nil && !errors.Is(actErr, pgx.ErrNoRows) {
			return actErr
		}
		if actErr == nil || isTransientInstanceState(inst.State) {
			return s.writeRollbackProgress(ctx, q, tr, domain.RuntimeRolloutRollbackStateWaitingActiveOp, "active_operation", pgtype.Text{}, optText(active.ID))
		}
		if inst.RuntimeVersionID != r.RuntimeVersionID && effectiveInstanceRuntimeVersionID(inst) != r.RuntimeVersionID {
			if inst.LastRuntimeRolloutID != r.ID || inst.RuntimeVersionMutationSeq != tr.AppliedMutationSeq ||
				hasPendingImage(inst.PendingImage) ||
				(inst.PendingRuntimeVersionID.Valid && inst.PendingRuntimeVersionID.String != r.RuntimeVersionID) {
				return s.updateRollbackProgress(ctx, q, tr, domain.RuntimeRolloutRollbackStateSkippedOverridden, "external_runtime_or_image_change", pgtype.Text{})
			}
			if inst.PendingRuntimeVersionID.Valid && inst.PendingRuntimeVersionID.String == r.RuntimeVersionID {
				if _, perr := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{
					TenantID: inst.TenantID,
					ID:       inst.ID,
				}); perr != nil {
					return perr
				}
			}
			return s.updateRollbackProgress(ctx, q, tr, domain.RuntimeRolloutRollbackStateSkippedNotApplied, "not_applied", pgtype.Text{})
		}
	}
	return s.updateRollbackProgress(ctx, q, tr, domain.RuntimeRolloutRollbackStatePending, "", pgtype.Text{})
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
		var progressByID map[string]sqlc.GetRuntimeRolloutProgressRow
		if len(rows) > 0 {
			rolloutIDs := make([]string, len(rows))
			for i, r := range rows {
				rolloutIDs[i] = r.ID
			}
			progressRows, err := q.ListRuntimeRolloutProgressByIDs(ctx, sqlc.ListRuntimeRolloutProgressByIDsParams{
				RolloutIds: rolloutIDs,
			})
			if err != nil {
				return err
			}
			if len(progressRows) > 0 {
				progressByID = make(map[string]sqlc.GetRuntimeRolloutProgressRow, len(progressRows))
				for _, pr := range progressRows {
					progressByID[pr.RolloutID] = sqlc.GetRuntimeRolloutProgressRow{
						Pending:      pr.Pending,
						WaitingImage: pr.WaitingImage,
						Upgrading:    pr.Upgrading,
						Applied:      pr.Applied,
						Failed:       pr.Failed,
					}
				}
			}
		}
		out.Items, err = mapRowsErr(rows, func(r sqlc.RuntimeRollout) (RuntimeRolloutView, error) {
			prog := progressByID[r.ID]
			return s.viewWithProgress(ctx, q, r, &prog)
		})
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
		if action == "resume" || action == "promote" {
			if _, err := q.LockPlatformDefaultRuntimeRevision(ctx); err != nil {
				return err
			}
		}
		r, err := q.LockRuntimeRollout(ctx, id)
		if err != nil {
			return notFoundOr(err, "runtime rollout")
		}
		previous := r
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
		if action == "resume" || action == "promote" {
			if _, _, err := lockAndCheckRuntimePromotion(ctx, q, promotionOpResumeRollout, r.ID, r.RuntimeVersionID, nil); err != nil {
				return err
			}
			target, err := q.GetRuntimeVersionByID(ctx, r.RuntimeVersionID)
			if err != nil {
				return err
			}
			if forwardRolloutPauseReason(r, target) != "" {
				return errs.New(errs.CodeConflict, "rollout runtime metadata or default changed")
			}
		}
		if previous.Status == "paused" || action == "cancel" {
			if err := s.reconcileForwardRows(ctx, q, previous, action == "cancel"); err != nil {
				return err
			}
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
	candidateSkip          rolloutCandidateAction = "skip"
	candidateWaitOperation rolloutCandidateAction = "wait_operation"
	candidateAdmit         rolloutCandidateAction = "admit"
	candidateWaitImage     rolloutCandidateAction = "waiting_image"
	candidateContinue      rolloutCandidateAction = "continue_pending"
	candidateMarkApplied   rolloutCandidateAction = "mark_applied"
	candidateMarkSuper     rolloutCandidateAction = "mark_superseded"
)

type trackedNonUpgradingAction string

const (
	nonUpgradingKeep       trackedNonUpgradingAction = "keep"
	nonUpgradingApplied    trackedNonUpgradingAction = "applied"
	nonUpgradingSuperseded trackedNonUpgradingAction = "superseded"
	nonUpgradingFailed     trackedNonUpgradingAction = "failed"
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

func rolloutSandboxPresent(inst sqlc.AgentInstance) bool {
	return inst.SandboxImage.Valid || inst.SandboxRuntimeVersionID.Valid
}

func rolloutHasExecutionHistory(inst sqlc.AgentInstance) bool {
	return rolloutSandboxPresent(inst) || inst.LastEnsureOpID.Valid
}

func rolloutSandboxMatches(inst sqlc.AgentInstance, runtimeID, image string) bool {
	return inst.SandboxRuntimeVersionID.Valid && inst.SandboxImage.Valid && runtimeID != "" && image != "" &&
		inst.SandboxRuntimeVersionID.String == runtimeID && inst.SandboxImage.String == image
}

func rolloutSandboxStale(inst sqlc.AgentInstance) bool {
	return rolloutSandboxPresent(inst) && !rolloutSandboxMatches(inst, inst.RuntimeVersionID, inst.Image)
}

func rolloutEvidenceStart(tr sqlc.RuntimeRolloutInstance) pgtype.Timestamptz {
	if tr.RollbackReason == "scheduled_on_next_start" && !tr.RollbackOperationID.Valid {
		return tr.UpdatedAt
	}
	return tr.CreatedAt
}

func appliedRolloutOperation(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, tr sqlc.RuntimeRolloutInstance) (sqlc.Operation, error) {
	if !waitingImageAttrOK(tr.RolloutID, tr, inst) {
		return sqlc.Operation{}, nil
	}
	op, err := q.GetAppliedRolloutOperation(ctx, sqlc.GetAppliedRolloutOperationParams{
		TenantID: tr.TenantID, InstanceID: tr.InstanceID, RolloutID: tr.RolloutID,
		MutationSeq: tr.AppliedMutationSeq, RegisteredAt: rolloutEvidenceStart(tr),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlc.Operation{}, nil
	}
	return op, err
}

func rolloutRecovery(ctx context.Context, q *sqlc.Queries, op sqlc.Operation, tr sqlc.RuntimeRolloutInstance) (sqlc.Operation, error) {
	if op.Status != lifecycle.OpStatusFailed || !op.AppliedRolloutID.Valid || !op.FinishedAt.Valid || !rolloutEnsureOperation(op, tr) {
		return op, nil
	}
	retry, err := q.GetRolloutRecoveryOperation(ctx, sqlc.GetRolloutRecoveryOperationParams{
		TenantID: tr.TenantID, InstanceID: tr.InstanceID, FailedAt: op.FinishedAt,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return op, nil
	}
	return retry, err
}

func rolloutLastEnsure(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, tr sqlc.RuntimeRolloutInstance) (sqlc.Operation, error) {
	if !inst.LastEnsureOpID.Valid {
		return sqlc.Operation{}, nil
	}
	op, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: inst.TenantID, ID: inst.LastEnsureOpID.String})
	if err == nil && op.Type == lifecycle.OpSnapshot && waitingImageAttrOK(tr.RolloutID, tr, inst) {
		op, err = q.GetLegacyRolloutOperationBeforeSnapshot(ctx, sqlc.GetLegacyRolloutOperationBeforeSnapshotParams{
			TenantID: inst.TenantID, InstanceID: inst.ID, LastEnsureID: op.ID, RegisteredAt: rolloutEvidenceStart(tr),
		})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlc.Operation{}, nil
	}
	if err != nil {
		return sqlc.Operation{}, err
	}
	if !rolloutEnsureOperation(op, tr) || (tr.RollbackState == "" && tr.OperationID.Valid && tr.OperationID.String != op.ID) {
		return sqlc.Operation{}, nil
	}
	return op, nil
}

func rolloutFailedOperation(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, tr sqlc.RuntimeRolloutInstance) (sqlc.Operation, error) {
	if !waitingImageAttrOK(tr.RolloutID, tr, inst) || !inst.StateChangedAt.Valid {
		return sqlc.Operation{}, nil
	}
	op, err := q.GetLatestOperation(ctx, sqlc.GetLatestOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlc.Operation{}, nil
	}
	if err != nil {
		return sqlc.Operation{}, err
	}
	if !rolloutEnsureOperation(op, tr) || op.Status != lifecycle.OpStatusFailed || op.ErrorCode != inst.StatusReason ||
		!op.FinishedAt.Valid || !op.FinishedAt.Time.Equal(inst.StateChangedAt.Time) {
		return sqlc.Operation{}, nil
	}
	return op, nil
}

func rolloutFirstTimeEligible(inst sqlc.AgentInstance, target string) bool {
	return inst.DataClass == domain.DataClassDurable &&
		(inst.State == string(domain.StateRunning) || inst.State == string(domain.StateHibernated) || inst.State == string(domain.StateStopped)) &&
		inst.RuntimeVersionID != target &&
		!inst.PendingRuntimeVersionID.Valid &&
		!hasPendingImage(inst.PendingImage) &&
		!rolloutSandboxStale(inst)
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
		if isTransientInstanceState(inst.State) {
			return nonUpgradingKeep
		}
		if inst.PendingRuntimeVersionID.Valid || hasPendingImage(inst.PendingImage) ||
			(rolloutHasExecutionHistory(inst) && !waitingImageAttrOK(rolloutID, tracked, inst)) {
			return nonUpgradingSuperseded
		}
		if rolloutSandboxStale(inst) || inst.State == string(domain.StateFailed) {
			return nonUpgradingFailed
		}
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
	case "waiting_image", "pending":
		switch evaluateTrackedNonUpgrading(r.ID, r.RuntimeVersionID, *tracked, inst) {
		case nonUpgradingApplied:
			return candidateMarkApplied
		case nonUpgradingFailed:
			return candidateSkip
		case nonUpgradingSuperseded:
			return candidateMarkSuper
		default:
			if inst.DataClass != domain.DataClassDurable || !rolloutIncludes(r, inst) {
				return candidateSkip
			}
			if inst.State != string(domain.StateRunning) && inst.State != string(domain.StateHibernated) && inst.State != string(domain.StateStopped) {
				return candidateSkip
			}
			if tracked.Status == "waiting_image" {
				return candidateWaitImage
			}
			return candidateContinue
		}
	default:
		return candidateSkip
	}
}

func countsTowardRemainingEligible(act rolloutCandidateAction) bool {
	return act == candidateAdmit || act == candidateWaitImage || act == candidateContinue || act == candidateWaitOperation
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
	InstanceSandboxStale     bool
	HasExecutionHistory      bool
	ImageReady               bool
	KeepRegisteredPending    bool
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
		((in.InstanceRuntimeID == in.TargetRuntimeID && in.InstancePendingRuntimeID == "") ||
			(in.InstanceRuntimeID != in.TargetRuntimeID && in.InstancePendingRuntimeID == in.TargetRuntimeID))
	if !attrOK {
		if in.OpStatus == lifecycle.OpStatusSucceeded && in.InstanceRuntimeID == in.TargetRuntimeID &&
			!in.HasExecutionHistory && !in.InstanceSandboxStale && !in.InstanceHasPendingImage && in.InstancePendingRuntimeID == "" {
			return upgradingEvalDecision{NextStatus: "applied"}
		}
		return upgradingEvalDecision{NextStatus: "superseded", ClearOperationID: true}
	}
	if in.OpStatus == lifecycle.OpStatusFailed {
		if in.OpErrorCode == lifecycle.ReasonIdleRestartDeferred {
			return upgradingEvalDecision{NextStatus: "pending", ClearOperationID: true}
		}
		return upgradingEvalDecision{NextStatus: "failed"}
	}
	if in.OpStatus == lifecycle.OpStatusSucceeded {
		if in.InstanceRuntimeID == in.TargetRuntimeID && in.InstanceSandboxStale {
			return upgradingEvalDecision{NextStatus: "failed", ClearOperationID: true}
		}
		if in.InstanceRuntimeID == in.TargetRuntimeID {
			return upgradingEvalDecision{NextStatus: "applied"}
		}
		if in.ImageReady || in.KeepRegisteredPending {
			return upgradingEvalDecision{NextStatus: "pending", ClearOperationID: true}
		}
		return upgradingEvalDecision{
			NextStatus:                          "waiting_image",
			ClearOperationID:                    true,
			ClearInstancePendingForWaitingImage: true,
		}
	}
	return upgradingEvalDecision{NextStatus: "failed"}
}

func (s *RuntimeRolloutService) candidates(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, after string) ([]sqlc.AgentInstance, error) {
	return q.ListRuntimeRolloutCandidates(ctx, sqlc.ListRuntimeRolloutCandidatesParams{RuntimeVersionID: r.RuntimeVersionID, AfterID: after, MaxRows: runtimeRolloutBatch})
}

func rolloutCandidate(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, inst sqlc.AgentInstance, tracked *sqlc.RuntimeRolloutInstance) (rolloutCandidateAction, error) {
	if tracked == nil && inst.PendingRuntimeVersionID.Valid && inst.LastRuntimeRolloutID != "" && inst.LastRuntimeRolloutID != r.ID {
		cancelled, err := q.IsCancelledRolloutPending(ctx, sqlc.IsCancelledRolloutPendingParams{
			TenantID: inst.TenantID, InstanceID: inst.ID, RolloutID: inst.LastRuntimeRolloutID,
			MutationSeq: inst.RuntimeVersionMutationSeq, PendingRuntime: inst.PendingRuntimeVersionID.String,
		})
		if err != nil {
			return candidateSkip, err
		}
		if cancelled {
			if isTransientInstanceState(inst.State) && inst.DataClass == domain.DataClassDurable && rolloutIncludes(r, inst) {
				return candidateWaitOperation, nil
			}
			inst.PendingRuntimeVersionID = pgtype.Text{}
		}
	}
	return evaluateRolloutCandidate(r, inst, tracked), nil
}

const runtimeRolloutSweeperConcurrency = 8

func rolloutCandidateWithCancelled(r sqlc.RuntimeRollout, inst sqlc.AgentInstance, tracked *sqlc.RuntimeRolloutInstance, cancelled bool) rolloutCandidateAction {
	if tracked == nil && inst.PendingRuntimeVersionID.Valid && inst.LastRuntimeRolloutID != "" && inst.LastRuntimeRolloutID != r.ID && cancelled {
		if isTransientInstanceState(inst.State) && inst.DataClass == domain.DataClassDurable && rolloutIncludes(r, inst) {
			return candidateWaitOperation
		}
		inst.PendingRuntimeVersionID = pgtype.Text{}
	}
	return evaluateRolloutCandidate(r, inst, tracked)
}

func (s *RuntimeRolloutService) view(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout) (RuntimeRolloutView, error) {
	return s.viewWithProgress(ctx, q, r, nil)
}

func (s *RuntimeRolloutService) viewWithProgress(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, prefetched *sqlc.GetRuntimeRolloutProgressRow) (RuntimeRolloutView, error) {
	var (
		progress sqlc.GetRuntimeRolloutProgressRow
		err      error
	)
	if prefetched != nil {
		progress = *prefetched
	} else {
		progress, err = q.GetRuntimeRolloutProgress(ctx, sqlc.GetRuntimeRolloutProgressParams{RolloutID: r.ID})
		if err != nil {
			return RuntimeRolloutView{}, err
		}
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
		var (
			checkTenants   []string
			checkInstances []string
			checkRollouts  []string
			checkSeqs      []int64
			checkPending   []string
		)
		for _, inst := range rows {
			if _, ok := trackedByInst[inst.ID]; !ok && inst.PendingRuntimeVersionID.Valid && inst.LastRuntimeRolloutID != "" && inst.LastRuntimeRolloutID != r.ID {
				checkTenants = append(checkTenants, inst.TenantID)
				checkInstances = append(checkInstances, inst.ID)
				checkRollouts = append(checkRollouts, inst.LastRuntimeRolloutID)
				checkSeqs = append(checkSeqs, inst.RuntimeVersionMutationSeq)
				checkPending = append(checkPending, inst.PendingRuntimeVersionID.String)
			}
		}
		var cancelledSet map[string]bool
		if len(checkInstances) > 0 {
			cancelledIDs, err := q.ListCancelledRolloutPendingInstances(ctx, sqlc.ListCancelledRolloutPendingInstancesParams{
				TenantIds:       checkTenants,
				InstanceIds:     checkInstances,
				RolloutIds:      checkRollouts,
				MutationSeqs:    checkSeqs,
				PendingRuntimes: checkPending,
			})
			if err != nil {
				return RuntimeRolloutView{}, err
			}
			cancelledSet = make(map[string]bool, len(cancelledIDs))
			for _, id := range cancelledIDs {
				cancelledSet[id] = true
			}
		}
		for _, inst := range rows {
			var trackedPtr *sqlc.RuntimeRolloutInstance
			if tr, ok := trackedByInst[inst.ID]; ok {
				trackedPtr = &tr
			}
			act := rolloutCandidateWithCancelled(r, inst, trackedPtr, cancelledSet[inst.ID])
			if countsTowardRemainingEligible(act) {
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

func (s *RuntimeRolloutService) supersedeInstance(ctx context.Context, q *sqlc.Queries, tr *sqlc.RuntimeRolloutInstance, reason string) error {
	if tr.Status != "pending" && tr.Status != "waiting_image" && tr.Status != "upgrading" {
		return nil
	}
	changed, err := q.MarkRuntimeRolloutInstanceSuperseded(ctx, sqlc.MarkRuntimeRolloutInstanceSupersededParams{
		TenantID: tr.TenantID, RolloutID: tr.RolloutID, InstanceID: tr.InstanceID,
	})
	if err != nil {
		return err
	}
	if changed != 1 {
		return pgx.ErrNoRows
	}
	if err := lifecycle.RecordRolloutTransition(ctx, q, s.audit, *tr, "forward", tr.Status, "superseded", reason, tr.OperationID); err != nil {
		return err
	}
	tr.Status, tr.OperationID = "superseded", pgtype.Text{}
	return nil
}

func (s *RuntimeRolloutService) reconcileCancelledRollouts(ctx context.Context, now time.Time) error {
	page := sqlc.ListCancelledRolloutChangesParams{MaxRows: runtimeRolloutBatch}
	for {
		var rows []sqlc.RuntimeRolloutInstance
		err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			rows, err = q.ListCancelledRolloutChanges(ctx, page)
			return err
		})
		if err != nil {
			return err
		}
		if len(rows) == 1 {
			row := rows[0]
			if err := s.store.WithScope(ctx, store.Scope{TenantID: row.TenantID}, func(q *sqlc.Queries) error {
				return s.reconcileCancelledInstance(ctx, q, row, now)
			}); err != nil {
				return err
			}
		} else if len(rows) > 1 {
			eg, gctx := errgroup.WithContext(ctx)
			eg.SetLimit(runtimeRolloutSweeperConcurrency)
			for _, row := range rows {
				r := row
				eg.Go(func() error {
					return s.store.WithScope(gctx, store.Scope{TenantID: r.TenantID}, func(q *sqlc.Queries) error {
						return s.reconcileCancelledInstance(gctx, q, r, now)
					})
				})
			}
			if err := eg.Wait(); err != nil {
				return err
			}
		}
		if len(rows) < runtimeRolloutBatch {
			return nil
		}
		last := rows[len(rows)-1]
		page.AfterRollout, page.AfterInstance = last.RolloutID, last.InstanceID
	}
}

func (s *RuntimeRolloutService) reconcileCancelledInstance(ctx context.Context, q *sqlc.Queries, row sqlc.RuntimeRolloutInstance, now time.Time) error {
	r, err := q.LockRuntimeRollout(ctx, row.RolloutID)
	if err != nil || r.Status != "cancelled" || r.RollbackStatus != "" {
		return err
	}
	inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: row.TenantID, ID: row.InstanceID})
	purged := errors.Is(err, pgx.ErrNoRows)
	if !purged && (err != nil || isTransientInstanceState(inst.State)) {
		return err
	}
	tr, err := q.GetRuntimeRolloutInstance(ctx, sqlc.GetRuntimeRolloutInstanceParams{TenantID: row.TenantID, InstanceID: row.InstanceID, RolloutID: r.ID})
	if err != nil || tr.RollbackState != "" {
		return err
	}
	if purged {
		return s.supersedeInstance(ctx, q, &tr, "instance_purged")
	}
	if _, err = q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID}); !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if tr.Status == "waiting_image" {
		return s.reconcileNonUpgradingRow(ctx, q, r, tr, inst)
	}
	if tr.Status != "pending" && tr.Status != "upgrading" && tr.Status != "failed" {
		return nil
	}
	if pendingAttrOK(r.ID, r.RuntimeVersionID, tr, inst) {
		target, err := q.LockRuntimeVersionByID(ctx, r.RuntimeVersionID)
		if err != nil {
			return err
		}
		if reason := forwardRolloutPauseReason(r, target); reason != "" {
			inst, err = q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{TenantID: inst.TenantID, ID: inst.ID})
			if err != nil {
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "clearStaleRuntimeRolloutInstance", ResourceType: "instance", ResourceID: inst.ID,
				Params: map[string]any{"rollout_id": r.ID, "runtime_version_id": r.RuntimeVersionID, "reason": reason},
			}); err != nil {
				return err
			}
		} else if inst.CustomImageID.Valid && s.buildEnabled && inst.State != string(domain.StatePurged) {
			if _, err := s.imageReady(ctx, q, inst, r.RuntimeVersionID, false, time.Time{}, now); err != nil {
				return err
			}
		}
	}
	if tr.Status == "upgrading" {
		_, _, err = s.reconcileUpgradingRow(ctx, q, r, tr, inst)
		return err
	}
	return s.reconcileNonUpgradingRow(ctx, q, r, tr, inst)
}

type runtimeRolloutSweepPrefetch struct {
	hasBlocked          bool
	hasCancelled        bool
	hasFailedAutoBuilds bool
	hasWhenIdleImages   bool
	hasRollingBack      bool
	hasOpenRollout      bool
}

func (s *RuntimeRolloutService) prefetchSweepDiscovery(ctx context.Context) (runtimeRolloutSweepPrefetch, bool) {
	var row sqlc.GetRuntimeRolloutSweepDiscoveryRow
	err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true},
		func(q *sqlc.Queries) error {
			var err error
			row, err = q.GetRuntimeRolloutSweepDiscovery(ctx)
			return err
		},
	)
	if err != nil {
		return runtimeRolloutSweepPrefetch{}, false
	}
	return runtimeRolloutSweepPrefetch{
		hasBlocked:          row.HasBlocked,
		hasCancelled:        row.HasCancelled,
		hasFailedAutoBuilds: row.HasFailedAutoBuilds,
		hasWhenIdleImages:   row.HasWhenIdleImages,
		hasRollingBack:      row.HasRollingBack,
		hasOpenRollout:      row.HasOpenRollout,
	}, true
}

func (s *RuntimeRolloutService) Sweep(ctx context.Context, now time.Time) error {
	prefetch, prefetched := s.prefetchSweepDiscovery(ctx)
	mutated := !prefetched
	if mutated || prefetch.hasBlocked {
		mutated = true
		if err := s.sweepBlocked(ctx, now); err != nil {
			return err
		}
	}
	if mutated || prefetch.hasCancelled {
		mutated = true
		if err := s.reconcileCancelledRollouts(ctx, now); err != nil {
			return err
		}
	}
	if mutated || prefetch.hasFailedAutoBuilds {
		mutated = true
		if err := s.notifyFailedAutoBuilds(ctx, now); err != nil {
			return err
		}
	}
	if mutated || prefetch.hasWhenIdleImages {
		mutated = true
		if err := s.sweepWhenIdleImages(ctx, now); err != nil {
			return err
		}
	}
	if mutated || prefetch.hasRollingBack {
		mutated = true
		if err := s.sweepRollbacks(ctx, now); err != nil {
			return err
		}
	}
	if mutated || prefetch.hasOpenRollout {
		if err := s.sweepForward(ctx, now); err != nil {
			return err
		}
	}
	return s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rows, err := q.ClearFailedRolloutChanges(ctx, sqlc.ClearFailedRolloutChangesParams{MaxRows: runtimeRolloutBatch})
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err := q.UpdateRuntimeRolloutInstanceStateAndSeq(ctx, sqlc.UpdateRuntimeRolloutInstanceStateAndSeqParams{
				TenantID: row.TenantID, RolloutID: row.RolloutID, InstanceID: row.ID,
				Status: row.Status, OperationID: row.OperationID, AppliedMutationSeq: row.RuntimeVersionMutationSeq,
			}); err != nil {
				return err
			}
			if err := s.auditFailedRolloutCleanup(ctx, q, row.TenantID, row.ID, row.RolloutID, row.PendingRuntimeVersionID.String); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *RuntimeRolloutService) clearFailedForwardPending(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, tr *sqlc.RuntimeRolloutInstance) error {
	cleared, err := q.SetRolloutPendingRuntime(ctx, sqlc.SetRolloutPendingRuntimeParams{
		TenantID: tr.TenantID, ID: tr.InstanceID, RolloutID: r.ID,
	})
	if err != nil {
		return err
	}
	tr.AppliedMutationSeq = cleared.RuntimeVersionMutationSeq
	if err := lifecycle.UpdateForwardRolloutProgress(ctx, q, s.audit, tr, "failed", "failed_before_apply", tr.OperationID, pgtype.Text{}); err != nil {
		return err
	}
	return s.auditFailedRolloutCleanup(ctx, q, tr.TenantID, tr.InstanceID, r.ID, r.RuntimeVersionID)
}

func (s *RuntimeRolloutService) auditFailedRolloutCleanup(ctx context.Context, q *sqlc.Queries, tenantID, instanceID, rolloutID, runtimeID string) error {
	return s.audit.Record(ctx, q, audit.Entry{
		TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "clearStaleRuntimeRolloutInstance", ResourceType: "instance", ResourceID: instanceID,
		Params: map[string]any{"rollout_id": rolloutID, "runtime_version_id": runtimeID, "reason": "failed_before_apply"},
	})
}

const (
	actionableForwardRolloutChangesSQL = `
SELECT ri.tenant_id, ri.rollout_id, ri.instance_id, ri.operation_id, ri.status,
       ri.created_at, ri.updated_at, ri.previous_runtime_version_id, ri.previous_image,
       ri.previous_custom_image_id, ri.previous_custom_image_build_id,
       ri.applied_mutation_seq, ri.rollback_state, ri.rollback_operation_id,
       ri.rollback_reason
FROM runtime_rollout_instances ri
JOIN agent_instances i ON i.tenant_id = ri.tenant_id AND i.id = ri.instance_id
WHERE ri.rollout_id = $1 AND ri.rollback_state = ''
  AND (
      (
          ri.status = 'upgrading'
          AND NOT (
              ri.operation_id IS NOT NULL
              AND EXISTS (
                  SELECT 1 FROM operations o
                  WHERE o.tenant_id = ri.tenant_id
                    AND o.id = ri.operation_id
                    AND o.instance_id = ri.instance_id
                    AND o.type = 'restart'
                    AND o.actor_type = 'system'
                    AND o.created_at >= ri.created_at
                    AND o.status IN ('pending', 'running')
              )
          )
      )
      OR (
          ri.status IN ('pending', 'waiting_image')
          AND (
              i.state = 'purged'
              OR i.runtime_version_id = $2
              OR i.last_runtime_rollout_id <> ri.rollout_id
              OR i.runtime_version_mutation_seq <> ri.applied_mutation_seq
              OR (i.pending_image IS NOT NULL AND i.pending_image <> 'null'::jsonb)
              OR (ri.status = 'pending' AND i.pending_runtime_version_id IS DISTINCT FROM $2)
              OR (ri.status = 'waiting_image' AND i.pending_runtime_version_id IS NOT NULL)
          )
      )
  )
ORDER BY ri.instance_id`

	forwardRolloutTrackedBatchSQL = `
SELECT tenant_id, rollout_id, instance_id, operation_id, status, created_at, updated_at,
       previous_runtime_version_id, previous_image, previous_custom_image_id,
       previous_custom_image_build_id, applied_mutation_seq, rollback_state,
       rollback_operation_id, rollback_reason
FROM runtime_rollout_instances
WHERE rollout_id = $1 AND instance_id = ANY($2::text[])`

	tenantMaintenanceWindowsBatchSQL = `
SELECT id, maintenance_window, default_timezone
FROM tenants
WHERE id = ANY($1::text[])`

	actionableRollbackInstancesAllSQL = `
SELECT rri.tenant_id, rri.rollout_id, rri.instance_id, rri.operation_id, rri.status,
       rri.created_at, rri.updated_at, rri.previous_runtime_version_id, rri.previous_image,
       rri.previous_custom_image_id, rri.previous_custom_image_build_id,
       rri.applied_mutation_seq, rri.rollback_state, rri.rollback_operation_id,
       rri.rollback_reason
FROM runtime_rollout_instances rri
WHERE rri.rollout_id = $1
  AND rri.rollback_state NOT IN ('rolled_back', 'failed', 'skipped_incompatible', 'skipped_overridden', 'skipped_not_applied')
ORDER BY rri.instance_id`

	actionableRollbackInstancesFilteredSQL = `
SELECT rri.tenant_id, rri.rollout_id, rri.instance_id, rri.operation_id, rri.status,
       rri.created_at, rri.updated_at, rri.previous_runtime_version_id, rri.previous_image,
       rri.previous_custom_image_id, rri.previous_custom_image_build_id,
       rri.applied_mutation_seq, rri.rollback_state, rri.rollback_operation_id,
       rri.rollback_reason
FROM runtime_rollout_instances rri
WHERE rri.rollout_id = $1
  AND rri.rollback_state NOT IN ('rolled_back', 'failed', 'skipped_incompatible', 'skipped_overridden', 'skipped_not_applied')
  AND NOT (
      rri.rollback_state = 'waiting_active_op'
      AND rri.rollback_reason = 'active_operation'
      AND rri.status <> 'upgrading'
      AND EXISTS (
          SELECT 1 FROM agent_instances ai
          WHERE ai.tenant_id = rri.tenant_id
            AND ai.id = rri.instance_id
            AND ai.state <> 'purged'
      )
      AND EXISTS (
          SELECT 1 FROM operations o
          WHERE o.tenant_id = rri.tenant_id
            AND o.instance_id = rri.instance_id
            AND o.status IN ('pending', 'running')
      )
  )
  AND NOT (
      rri.rollback_state = 'rolling_back'
      AND rri.rollback_operation_id IS NOT NULL
      AND EXISTS (
          SELECT 1 FROM agent_instances ai
          WHERE ai.tenant_id = rri.tenant_id
            AND ai.id = rri.instance_id
            AND ai.state <> 'purged'
            AND ai.last_runtime_rollout_id = rri.rollout_id
            AND ai.runtime_version_mutation_seq = rri.applied_mutation_seq
      )
      AND EXISTS (
          SELECT 1 FROM operations o
          WHERE o.tenant_id = rri.tenant_id
            AND o.id = rri.rollback_operation_id
            AND o.instance_id = rri.instance_id
            AND o.status IN ('pending', 'running')
            AND o.created_at >= rri.created_at
            AND o.type IN ('start', 'wake', 'restart', 'rebuild', 'restore', 'retry')
            AND (o.applied_rollout_id IS NULL) = (o.applied_rollout_seq IS NULL)
            AND (
                o.applied_rollout_id IS NULL
                OR (o.applied_rollout_id = rri.rollout_id AND o.applied_rollout_seq = rri.applied_mutation_seq)
            )
      )
  )
ORDER BY rri.instance_id`

	rollbackSummaryAggregateSQL = `
SELECT
	COUNT(*) FILTER (WHERE rri.rollback_state NOT IN ('rolling_back', 'rolled_back', 'failed', 'skipped_incompatible', 'skipped_overridden', 'skipped_not_applied', 'waiting_active_op'))::bigint AS pending,
	COUNT(*) FILTER (WHERE rri.rollback_state = 'rolling_back')::bigint AS rolling_back,
	COUNT(*) FILTER (WHERE rri.rollback_state = 'rolled_back')::bigint AS rolled_back,
	COUNT(*) FILTER (WHERE rri.rollback_state = 'failed')::bigint AS failed,
	COUNT(*) FILTER (WHERE rri.rollback_state = 'skipped_incompatible')::bigint AS skipped_incompatible,
	COUNT(*) FILTER (WHERE rri.rollback_state = 'skipped_overridden')::bigint AS skipped_overridden,
	COUNT(*) FILTER (WHERE rri.rollback_state = 'skipped_not_applied')::bigint AS skipped_not_applied,
	COUNT(*) FILTER (WHERE rri.rollback_state = 'waiting_active_op')::bigint AS waiting_active_op,
	COUNT(*) FILTER (
		WHERE rri.status = 'upgrading'
		  AND rri.operation_id IS NOT NULL
		  AND NOT (rri.rollback_state = 'failed' AND rri.rollback_reason = 'operation_timeout_manual_recovery')
		  AND EXISTS (
			  SELECT 1 FROM operations o
			  WHERE o.tenant_id = rri.tenant_id
			    AND o.id = rri.operation_id
			    AND o.status IN ('pending', 'running')
		  )
	)::bigint AS active_rollout_ops
FROM runtime_rollout_instances rri
WHERE rri.rollout_id = $1`
)

type tenantWindowCacheEntry struct {
	open bool
	err  error
}

func scanRuntimeRolloutInstanceRow(rows pgx.Rows) (sqlc.RuntimeRolloutInstance, error) {
	var tr sqlc.RuntimeRolloutInstance
	err := rows.Scan(
		&tr.TenantID,
		&tr.RolloutID,
		&tr.InstanceID,
		&tr.OperationID,
		&tr.Status,
		&tr.CreatedAt,
		&tr.UpdatedAt,
		&tr.PreviousRuntimeVersionID,
		&tr.PreviousImage,
		&tr.PreviousCustomImageID,
		&tr.PreviousCustomImageBuildID,
		&tr.AppliedMutationSeq,
		&tr.RollbackState,
		&tr.RollbackOperationID,
		&tr.RollbackReason,
	)
	return tr, err
}

func canSkipForwardCandidateContinue(
	r sqlc.RuntimeRollout,
	inst sqlc.AgentInstance,
	targetRV sqlc.RuntimeVersion,
	targetKnown []int,
	targetMigOK bool,
	hasActivity bool,
	windowOpen bool,
	now time.Time,
) bool {
	if inst.CustomImageID.Valid {
		return false
	}
	if effectiveInstanceRuntimeVersionID(inst) != targetRV.ID {
		if !targetMigOK || (inst.T3MigrationUnverifiedRuntimeID != "" && inst.T3MigrationUnverifiedRuntimeID != targetRV.ID) {
			return false
		}
		recorded, err := domain.ParseT3RecordedMigrations(inst.T3RecordedMigrations)
		if err != nil {
			return false
		}
		compat := domain.EvaluateT3MigrationCompatibility(recorded, targetKnown, inst.T3MigrationUnverifiedRuntimeID, nil, false, targetRV.ID)
		if !compat.Compatible {
			return false
		}
	}
	if r.Strategy == "on_next_start" {
		return true
	}
	if r.Strategy == "scheduled" && !windowOpen {
		return true
	}
	return !hasActivity || !lifecycle.IdleCandidate(inst, now)
}

func (s *RuntimeRolloutService) sweepForwardPooled(ctx context.Context, pool *pgxpool.Pool, r sqlc.RuntimeRollout, now time.Time) error {
	var (
		targetRV     sqlc.RuntimeVersion
		targetLoaded bool
		targetKnown  []int
		targetMigOK  bool
		windowByTen  = map[string]tenantWindowCacheEntry{}
	)
	after := ""
	for {
		var rows []sqlc.AgentInstance
		var targetErr error
		if err := runPlatformBatchSQL(ctx, pool, true, func(b *pgx.Batch) {
			capQ := sqlc.New(&serviceBatchCaptureDBTX{batch: b})
			if !targetLoaded {
				_, _ = capQ.GetRuntimeVersionByID(ctx, r.RuntimeVersionID)
			}
			_, _ = capQ.ListRuntimeRolloutCandidates(ctx, sqlc.ListRuntimeRolloutCandidatesParams{
				RuntimeVersionID: r.RuntimeVersionID,
				AfterID:          after,
				MaxRows:          runtimeRolloutBatch,
			})
		}, func(br pgx.BatchResults) error {
			repQ := sqlc.New(&serviceBatchReplayDBTX{br: br})
			if !targetLoaded {
				targetRV, targetErr = repQ.GetRuntimeVersionByID(ctx, r.RuntimeVersionID)
				if targetErr != nil && !errors.Is(targetErr, pgx.ErrNoRows) {
					return targetErr
				}
			}
			var cerr error
			rows, cerr = repQ.ListRuntimeRolloutCandidates(ctx, sqlc.ListRuntimeRolloutCandidatesParams{
				RuntimeVersionID: r.RuntimeVersionID,
				AfterID:          after,
				MaxRows:          runtimeRolloutBatch,
			})
			return cerr
		}); err != nil {
			return err
		}
		if !targetLoaded {
			targetLoaded = true
			if errors.Is(targetErr, pgx.ErrNoRows) || forwardRolloutPauseReason(r, targetRV) != "" {
				return nil
			}
			if parsed, perr := domain.ParseRuntimeT3V2Migrations(targetRV.T3V2Migrations); perr == nil {
				targetKnown = parsed
				targetMigOK = true
			}
		}
		if len(rows) > 0 {
			instIDs := make([]string, len(rows))
			var (
				checkTenants    []string
				checkInstances  []string
				checkRollouts   []string
				checkSeqs       []int64
				checkPending    []string
				uncachedTenants []string
				seenUncached    map[string]struct{}
			)
			for i, inst := range rows {
				instIDs[i] = inst.ID
				if inst.PendingRuntimeVersionID.Valid && inst.LastRuntimeRolloutID != "" && inst.LastRuntimeRolloutID != r.ID {
					checkTenants = append(checkTenants, inst.TenantID)
					checkInstances = append(checkInstances, inst.ID)
					checkRollouts = append(checkRollouts, inst.LastRuntimeRolloutID)
					checkSeqs = append(checkSeqs, inst.RuntimeVersionMutationSeq)
					checkPending = append(checkPending, inst.PendingRuntimeVersionID.String)
				}
				if r.Strategy == "scheduled" {
					if _, cached := windowByTen[inst.TenantID]; !cached {
						if seenUncached == nil {
							seenUncached = make(map[string]struct{})
						}
						if _, dup := seenUncached[inst.TenantID]; !dup {
							seenUncached[inst.TenantID] = struct{}{}
							uncachedTenants = append(uncachedTenants, inst.TenantID)
						}
					}
				}
			}

			trackedByInst := make(map[string]sqlc.RuntimeRolloutInstance, len(rows))
			var cancelledSet map[string]bool
			if err := runPlatformBatchSQL(ctx, pool, true, func(b *pgx.Batch) {
				b.Queue(forwardRolloutTrackedBatchSQL, r.ID, instIDs)
				if len(checkInstances) > 0 {
					capQ := sqlc.New(&serviceBatchCaptureDBTX{batch: b})
					_, _ = capQ.ListCancelledRolloutPendingInstances(ctx, sqlc.ListCancelledRolloutPendingInstancesParams{
						TenantIds:       checkTenants,
						InstanceIds:     checkInstances,
						RolloutIds:      checkRollouts,
						MutationSeqs:    checkSeqs,
						PendingRuntimes: checkPending,
					})
				}
				if len(uncachedTenants) > 0 {
					b.Queue(tenantMaintenanceWindowsBatchSQL, uncachedTenants)
				}
			}, func(br pgx.BatchResults) error {
				tRows, err := br.Query()
				if err != nil {
					return err
				}
				for tRows.Next() {
					tr, serr := scanRuntimeRolloutInstanceRow(tRows)
					if serr != nil {
						tRows.Close()
						return serr
					}
					trackedByInst[tr.InstanceID] = tr
				}
				if err := tRows.Err(); err != nil {
					tRows.Close()
					return err
				}
				tRows.Close()

				if len(checkInstances) > 0 {
					repQ := sqlc.New(&serviceBatchReplayDBTX{br: br})
					cIDs, cerr := repQ.ListCancelledRolloutPendingInstances(ctx, sqlc.ListCancelledRolloutPendingInstancesParams{
						TenantIds:       checkTenants,
						InstanceIds:     checkInstances,
						RolloutIds:      checkRollouts,
						MutationSeqs:    checkSeqs,
						PendingRuntimes: checkPending,
					})
					if cerr != nil {
						return cerr
					}
					cancelledSet = make(map[string]bool, len(cIDs))
					for _, id := range cIDs {
						cancelledSet[id] = true
					}
				}
				if len(uncachedTenants) > 0 {
					wRows, werr := br.Query()
					if werr != nil {
						return werr
					}
					for _, tid := range uncachedTenants {
						windowByTen[tid] = tenantWindowCacheEntry{}
					}
					for wRows.Next() {
						var (
							tid    string
							rawWin []byte
							defTZ  string
						)
						if serr := wRows.Scan(&tid, &rawWin, &defTZ); serr != nil {
							wRows.Close()
							return serr
						}
						win, perr := domain.ParseMaintenanceWindow(rawWin)
						if perr != nil {
							windowByTen[tid] = tenantWindowCacheEntry{err: perr}
						} else {
							windowByTen[tid] = tenantWindowCacheEntry{open: win.Contains(now, defTZ)}
						}
					}
					if err := wRows.Err(); err != nil {
						wRows.Close()
						return err
					}
					wRows.Close()
				}
				return nil
			}); err != nil {
				return err
			}

			for _, inst := range rows {
				if err := ctx.Err(); err != nil {
					return err
				}
				var trackedPtr *sqlc.RuntimeRolloutInstance
				if tr, ok := trackedByInst[inst.ID]; ok && tr.TenantID == inst.TenantID {
					trackedPtr = &tr
				}
				act := rolloutCandidateWithCancelled(r, inst, trackedPtr, cancelledSet[inst.ID])
				if act == candidateSkip || act == candidateWaitOperation {
					continue
				}
				var (
					hasCachedWindow  bool
					cachedWindowOpen bool
				)
				if r.Strategy == "scheduled" {
					wEntry, ok := windowByTen[inst.TenantID]
					if ok && wEntry.err == nil {
						hasCachedWindow = true
						cachedWindowOpen = wEntry.open
					}
				}
				if act == candidateContinue &&
					(r.Strategy != "scheduled" || hasCachedWindow) &&
					canSkipForwardCandidateContinue(r, inst, targetRV, targetKnown, targetMigOK, s.activity != nil, cachedWindowOpen, now) {
					continue
				}
				if err := s.advanceWithWindow(ctx, r, inst, now, hasCachedWindow, cachedWindowOpen); err != nil {
					return fmt.Errorf("advance runtime rollout instance %s: %w", inst.ID, err)
				}
			}
		}
		if len(rows) < runtimeRolloutBatch {
			return nil
		}
		after = rows[len(rows)-1].ID
	}
}

func (s *RuntimeRolloutService) sweepForward(ctx context.Context, now time.Time) error {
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
	active, err := s.refresh(ctx, r.ID, now)
	if err != nil || !active {
		return err
	}
	if pool := storePool(s.store); pool != nil {
		if err := s.sweepForwardPooled(ctx, pool, r, now); err != nil {
			return err
		}
		_, err = s.refresh(ctx, r.ID, now)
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
	_, err = s.refresh(ctx, r.ID, now)
	return err
}

func (s *RuntimeRolloutService) reconcileUpgradingRow(
	ctx context.Context,
	q *sqlc.Queries,
	r sqlc.RuntimeRollout,
	tr sqlc.RuntimeRolloutInstance,
	inst sqlc.AgentInstance,
) (sqlc.RuntimeRolloutInstance, bool, error) {
	op, err := lifecycle.RolloutRestartOperation(ctx, q, tr)
	if err != nil {
		return tr, false, err
	}
	recoverable := op.Status == lifecycle.OpStatusFailed && op.AppliedRolloutID.Valid && waitingImageAttrOK(r.ID, tr, inst)
	if (op.Status == lifecycle.OpStatusSucceeded || recoverable) && isTransientInstanceState(inst.State) {
		return tr, false, nil
	}
	var recoveryID pgtype.Text
	if recoverable {
		op, err = rolloutRecovery(ctx, q, op, tr)
		if err != nil {
			return tr, false, err
		}
		if op.Status == lifecycle.OpStatusSucceeded {
			recoveryID = text(op.ID)
		}
	}
	imgReady := true
	if op.Status == lifecycle.OpStatusSucceeded && inst.RuntimeVersionID != r.RuntimeVersionID && inst.CustomImageID.Valid {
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
	stale := rolloutSandboxStale(inst)
	if op.Status == lifecycle.OpStatusSucceeded {
		if op.AppliedRolloutID.Valid || recoveryID.Valid {
			stale = stale || !rolloutEnsureOperation(op, tr) || !op.EnsureDispatched
		} else if !stale && rolloutSandboxPresent(inst) && inst.LastEnsureOpID != tr.OperationID {
			executor, err := rolloutLastEnsure(ctx, q, inst, tr)
			if err != nil {
				return tr, false, err
			}
			stale = executor.ID != op.ID
		}
	}
	dec := evaluateUpgradingTransition(upgradingEvalInput{
		OpStatus:                 op.Status,
		OpErrorCode:              op.ErrorCode,
		RolloutID:                r.ID,
		TargetRuntimeID:          r.RuntimeVersionID,
		AppliedMutationSeq:       tr.AppliedMutationSeq,
		InstanceLastRolloutID:    inst.LastRuntimeRolloutID,
		InstanceMutationSeq:      inst.RuntimeVersionMutationSeq,
		InstanceHasPendingImage:  hasPendingImage(inst.PendingImage),
		InstanceRuntimeID:        inst.RuntimeVersionID,
		InstancePendingRuntimeID: inst.PendingRuntimeVersionID.String,
		InstanceSandboxStale:     stale,
		HasExecutionHistory:      rolloutHasExecutionHistory(inst),
		ImageReady:               imgReady,
		KeepRegisteredPending:    (r.Status == "paused" || r.Status == "cancelled") && r.RollbackStatus == "",
	})
	if dec.Keep {
		return tr, true, nil
	}
	if dec.ClearInstancePendingForWaitingImage {
		updatedInst, err := q.SetRolloutPendingRuntime(ctx, sqlc.SetRolloutPendingRuntimeParams{
			TenantID:  inst.TenantID,
			ID:        inst.ID,
			RolloutID: r.ID,
		})
		if err != nil {
			return tr, false, err
		}
		tr.AppliedMutationSeq = updatedInst.RuntimeVersionMutationSeq
	}
	if dec.NextStatus == "superseded" {
		err = s.supersedeInstance(ctx, q, &tr, "rollout_ownership_changed")
		return tr, false, err
	}
	if dec.NextStatus == "failed" && (r.Status == "active" || r.Status == "paused") && r.RollbackStatus == "" && pendingAttrOK(r.ID, r.RuntimeVersionID, tr, inst) {
		active, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return tr, false, err
		}
		if errors.Is(err, pgx.ErrNoRows) || (op.Status == lifecycle.OpStatusFailed && active.ID != op.ID) {
			err = s.clearFailedForwardPending(ctx, q, r, &tr)
			return tr, false, err
		}
	}
	opID := tr.OperationID
	if dec.ClearOperationID {
		opID = pgtype.Text{}
	} else if dec.NextStatus == "applied" && recoveryID.Valid {
		opID = recoveryID
	}
	err = lifecycle.UpdateForwardRolloutProgress(ctx, q, s.audit, &tr, dec.NextStatus, "restart_result", opID, recoveryID)
	return tr, false, err
}

func (s *RuntimeRolloutService) reconcileNonUpgradingRow(
	ctx context.Context,
	q *sqlc.Queries,
	r sqlc.RuntimeRollout,
	tr sqlc.RuntimeRolloutInstance,
	inst sqlc.AgentInstance,
) error {
	action := evaluateTrackedNonUpgrading(r.ID, r.RuntimeVersionID, tr, inst)
	switch action {
	case nonUpgradingApplied, nonUpgradingFailed:
		op, err := appliedRolloutOperation(ctx, q, inst, tr)
		if err != nil {
			return err
		}
		applied := action == nonUpgradingApplied
		if op.ID != "" {
			op, err = rolloutRecovery(ctx, q, op, tr)
			applied = rolloutEnsureOperation(op, tr) && op.EnsureDispatched && !rolloutSandboxStale(inst)
		} else if inst.State == string(domain.StateFailed) {
			op, err = rolloutFailedOperation(ctx, q, inst, tr)
		} else {
			op, err = rolloutLastEnsure(ctx, q, inst, tr)
		}
		if err != nil {
			return err
		}
		offline := op.ID == "" && !rolloutHasExecutionHistory(inst)
		if applied && (offline || op.Status == lifecycle.OpStatusSucceeded) {
			return lifecycle.UpdateForwardRolloutProgress(ctx, q, s.audit, &tr, "applied", "runtime_applied", tr.OperationID, optText(op.ID))
		}
		return lifecycle.UpdateForwardRolloutProgress(ctx, q, s.audit, &tr, "failed", "runtime_apply_failed", pgtype.Text{}, optText(op.ID))
	case nonUpgradingSuperseded:
		return s.supersedeInstance(ctx, q, &tr, "rollout_ownership_changed")
	default:
		return nil
	}
}

func (s *RuntimeRolloutService) reconcileForwardRows(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, cancelling bool) error {
	return s.reconcileForwardRowsTx(ctx, nil, q, r, cancelling)
}

func (s *RuntimeRolloutService) reconcileForwardRowsTx(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, r sqlc.RuntimeRollout, cancelling bool) error {
	var (
		rows []sqlc.RuntimeRolloutInstance
		err  error
	)
	if tx != nil && !cancelling {
		qRows, qerr := tx.Query(ctx, actionableForwardRolloutChangesSQL, r.ID, r.RuntimeVersionID)
		if qerr != nil {
			return qerr
		}
		for qRows.Next() {
			tr, serr := scanRuntimeRolloutInstanceRow(qRows)
			if serr != nil {
				qRows.Close()
				return serr
			}
			rows = append(rows, tr)
		}
		if err := qRows.Err(); err != nil {
			qRows.Close()
			return err
		}
		qRows.Close()
	} else {
		rows, err = q.ListForwardRolloutChanges(ctx, sqlc.ListForwardRolloutChangesParams{
			RolloutID: r.ID, TargetRuntime: text(r.RuntimeVersionID), Paused: r.Status == "paused", Cancelling: cancelling,
		})
		if err != nil {
			return err
		}
	}
	for _, tr := range rows {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tr.TenantID, ID: tr.InstanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			if err := s.supersedeInstance(ctx, q, &tr, "instance_purged"); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		switch tr.Status {
		case "failed":
			if pendingAttrOK(r.ID, r.RuntimeVersionID, tr, inst) {
				err = s.clearFailedForwardPending(ctx, q, r, &tr)
			}
		case "upgrading":
			_, _, err = s.reconcileUpgradingRow(ctx, q, r, tr, inst)
		default:
			err = s.reconcileNonUpgradingRow(ctx, q, r, tr, inst)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *RuntimeRolloutService) refreshBody(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, id string, now time.Time) (bool, error) {
	r, err := q.LockRuntimeRollout(ctx, id)
	if err != nil || r.RollbackStatus != "" {
		return false, err
	}
	if r.Status == "paused" {
		return false, s.reconcileForwardRowsTx(ctx, tx, q, r, false)
	}
	if r.Status != "active" {
		return false, nil
	}
	target, err := q.GetRuntimeVersionByID(ctx, r.RuntimeVersionID)
	if err != nil {
		return false, err
	}
	if reason := forwardRolloutPauseReason(r, target); reason != "" {
		r.Status = "paused"
		if err := s.reconcileForwardRowsTx(ctx, tx, q, r, false); err != nil {
			return false, err
		}
		return false, s.pauseRollout(ctx, q, r, reason, now)
	}
	if err := s.reconcileForwardRowsTx(ctx, tx, q, r, false); err != nil {
		return false, err
	}
	progress, err := q.GetRuntimeRolloutProgress(ctx, sqlc.GetRuntimeRolloutProgressParams{RolloutID: r.ID})
	if err != nil {
		return false, err
	}
	if r.Strategy == "canary" && domain.RuntimeRolloutAutoPause(progress.Applied, progress.Failed, r.FailureThresholdPercent) {
		return false, s.pauseRollout(ctx, q, r, "failure_threshold_exceeded", now)
	}
	if (r.Strategy == "canary" && r.CanaryPercent < 100) || progress.Pending != 0 || progress.WaitingImage != 0 || progress.Upgrading != 0 {
		return true, nil
	}
	v, err := s.viewWithProgress(ctx, q, r, &progress)
	if err != nil {
		return false, err
	}
	if v.RemainingEligible != 0 {
		return true, nil
	}
	r, err = q.ChangeRuntimeRollout(ctx, sqlc.ChangeRuntimeRolloutParams{ID: r.ID, Status: "completed", CanaryPercent: r.CanaryPercent})
	if err != nil {
		return false, err
	}
	return false, s.record(ctx, q, r, "completeRuntimeRollout", true)
}

func (s *RuntimeRolloutService) refresh(ctx context.Context, id string, now time.Time) (bool, error) {
	active := false
	if pool := storePool(s.store); pool != nil {
		err := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			var rerr error
			active, rerr = s.refreshBody(ctx, tx, q, id, now)
			return rerr
		})
		return active, err
	}
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var rerr error
		active, rerr = s.refreshBody(ctx, nil, q, id, now)
		return rerr
	})
	return active, err
}

func (s *RuntimeRolloutService) pauseRollout(ctx context.Context, q *sqlc.Queries, r sqlc.RuntimeRollout, reason string, now time.Time) error {
	paused, err := q.ChangeRuntimeRollout(ctx, sqlc.ChangeRuntimeRolloutParams{ID: r.ID, Status: "paused", PauseReason: reason, CanaryPercent: r.CanaryPercent})
	if err != nil {
		return err
	}
	if err := s.record(ctx, q, paused, "autoPauseRuntimeRollout", true); err != nil {
		return err
	}
	return s.notifyRolloutPaused(ctx, q, paused, now)
}

func (s *RuntimeRolloutService) advance(ctx context.Context, rollout sqlc.RuntimeRollout, candidate sqlc.AgentInstance, now time.Time) error {
	return s.advanceWithWindow(ctx, rollout, candidate, now, false, false)
}

func (s *RuntimeRolloutService) advanceWithWindow(ctx context.Context, rollout sqlc.RuntimeRollout, candidate sqlc.AgentInstance, now time.Time, hasCachedWindow, cachedWindowOpen bool) error {
	permit := idleRestartPermit{inUse: true}
	mayRestart := rollout.Strategy != "on_next_start" && candidate.DataClass == domain.DataClassDurable && rolloutIncludes(rollout, candidate)
	if mayRestart && rollout.Strategy == "scheduled" && lifecycle.IdleCandidate(candidate, now) {
		if hasCachedWindow {
			mayRestart = cachedWindowOpen
		} else {
			open, err := s.maintenanceWindowOpen(ctx, candidate.TenantID, now)
			if err != nil {
				return err
			}
			mayRestart = open
		}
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
		target, err := q.GetRuntimeVersionByID(ctx, r.RuntimeVersionID)
		if err != nil {
			return err
		}
		if forwardRolloutPauseReason(r, target) != "" {
			return nil
		}
		tracked, err := q.GetRuntimeRolloutInstance(ctx, sqlc.GetRuntimeRolloutInstanceParams{TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var trackedPtr *sqlc.RuntimeRolloutInstance
		if err == nil {
			trackedPtr = &tracked
		}
		act, err := rolloutCandidate(ctx, q, r, inst, trackedPtr)
		if err != nil {
			return err
		}
		switch act {
		case candidateSkip, candidateWaitOperation:
			return nil
		case candidateMarkApplied, candidateMarkSuper:
			return s.reconcileNonUpgradingRow(ctx, q, r, tracked, inst)
		}
		compat, err := checkInstanceRuntimeMigrationCompatibility(ctx, q, inst, target)
		if err != nil {
			return err
		}
		if !compat.Compatible {
			if act == candidateAdmit {
				err = q.TrackRuntimeRolloutInstanceWithSnapshot(ctx, sqlc.TrackRuntimeRolloutInstanceWithSnapshotParams{
					TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID, Status: "superseded",
					PreviousRuntimeVersionID: text(inst.RuntimeVersionID), PreviousImage: inst.Image,
					PreviousCustomImageID: inst.CustomImageID, PreviousCustomImageBuildID: inst.CustomImageBuildID,
					AppliedMutationSeq: inst.RuntimeVersionMutationSeq,
				})
			} else {
				if act == candidateContinue && pendingAttrOK(r.ID, r.RuntimeVersionID, tracked, inst) {
					if _, err := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
						return err
					}
				}
				err = s.supersedeInstance(ctx, q, &tracked, "incompatible_migrations")
			}
			if err != nil {
				return err
			}
			return s.audit.Record(ctx, q, audit.Entry{
				TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "skipIncompatibleRuntimeRolloutInstance", ResourceType: "instance", ResourceID: inst.ID,
				Params: map[string]any{"rollout_id": r.ID, "runtime_version_id": r.RuntimeVersionID, "reason": compat.Reason, "unknown_migrations": compat.Unknown},
			})
		}
		switch act {
		case candidateContinue:
			if inst.CustomImageID.Valid {
				ready, err := s.imageReady(ctx, q, inst, r.RuntimeVersionID, false, time.Time{}, now)
				if err != nil || !ready {
					return err
				}
			}
		case candidateAdmit:
			carryPending := false
			if inst.PendingRuntimeVersionID.Valid {
				if _, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID}); !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				owner, err := q.GetPendingRolloutForShare(ctx, sqlc.GetPendingRolloutForShareParams{
					TenantID: inst.TenantID, InstanceID: inst.ID, RolloutID: inst.LastRuntimeRolloutID,
				})
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				if err != nil {
					return err
				}
				if owner.Status != "cancelled" || owner.RollbackStatus != "" {
					return nil
				}
				carryPending = owner.RuntimeVersionID == r.RuntimeVersionID && runtimeRolloutMetadataCurrent(owner, target)
				previous, err := q.GetRuntimeRolloutInstance(ctx, sqlc.GetRuntimeRolloutInstanceParams{
					TenantID: inst.TenantID, InstanceID: inst.ID, RolloutID: owner.ID,
				})
				if err != nil {
					return err
				}
				if err := s.supersedeInstance(ctx, q, &previous, "rollout_replaced"); err != nil {
					return err
				}
				if !carryPending {
					inst, err = q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{TenantID: inst.TenantID, ID: inst.ID})
					if err != nil {
						return err
					}
				}
			}
			prevRuntimeID := inst.RuntimeVersionID
			prevImage := inst.Image
			prevCustomImageID := inst.CustomImageID
			prevCustomImageBuildID := inst.CustomImageBuildID
			ready := true
			if inst.CustomImageID.Valid {
				ready, err = s.imageReady(ctx, q, inst, r.RuntimeVersionID, false, time.Time{}, now)
				if err != nil {
					return err
				}
				if !ready && !carryPending {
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
			if !ready {
				return nil
			}
		case candidateWaitImage:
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
			tracked.AppliedMutationSeq = inst.RuntimeVersionMutationSeq
			if err := lifecycle.UpdateForwardRolloutProgress(ctx, q, s.audit, &tracked, "pending", "image_ready", pgtype.Text{}, pgtype.Text{}); err != nil {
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
		upgrading, err := q.MarkRuntimeRolloutUpgrading(ctx, sqlc.MarkRuntimeRolloutUpgradingParams{
			TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID, OperationID: text(op.ID),
		})
		if err != nil {
			return err
		}
		if err := lifecycle.RecordRolloutTransition(ctx, q, s.audit, upgrading, "forward", "pending", upgrading.Status, "restart_dispatched", upgrading.OperationID); err != nil {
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
		if rolloutSandboxStale(in.Instance) {
			return rollbackEvalDecision{NextState: domain.RuntimeRolloutRollbackStateFailed, Reason: "sandbox_rebuild_required"}
		}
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
	if !in.PrevRuntimeFound || (in.PrevRuntimeStatus != domain.RuntimePublished && in.PrevRuntimeStatus != domain.RuntimeDeprecated) {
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

func rolloutRecoveryExpired(r sqlc.RuntimeRollout, now time.Time) bool {
	start := r.RolledBackAt
	if !start.Valid {
		start = r.CreatedAt
	}
	return !start.Valid || !now.Before(start.Time.Add(runtimeRolloutRecoveryTimeout))
}

func (s *RuntimeRolloutService) listActionableRollbackInstancesPooled(ctx context.Context, pool *pgxpool.Pool, r sqlc.RuntimeRollout, now time.Time) ([]sqlc.RuntimeRolloutInstance, error) {
	query := actionableRollbackInstancesFilteredSQL
	if rolloutRecoveryExpired(r, now) {
		query = actionableRollbackInstancesAllSQL
	}
	var out []sqlc.RuntimeRolloutInstance
	err := runPlatformBatchSQL(ctx, pool, true, func(b *pgx.Batch) {
		b.Queue(query, r.ID)
	}, func(br pgx.BatchResults) error {
		rows, err := br.Query()
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			tr, serr := scanRuntimeRolloutInstanceRow(rows)
			if serr != nil {
				return serr
			}
			out = append(out, tr)
		}
		return rows.Err()
	})
	return out, err
}

func (s *RuntimeRolloutService) sweepRollbacks(ctx context.Context, now time.Time) error {
	var rollouts []sqlc.RuntimeRollout
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		rollouts, err = q.ListRollingBackRuntimeRollouts(ctx)
		return err
	}); err != nil {
		return fmt.Errorf("list rolling back runtime rollouts: %w", err)
	}
	pool := storePool(s.store)
	for _, r := range rollouts {
		if err := ctx.Err(); err != nil {
			return err
		}
		var rows []sqlc.RuntimeRolloutInstance
		if pool != nil {
			var err error
			rows, err = s.listActionableRollbackInstancesPooled(ctx, pool, r, now)
			if err != nil {
				return fmt.Errorf("list rollback instances for rollout %s: %w", r.ID, err)
			}
		} else {
			if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
				var err error
				rows, err = q.ListRuntimeRolloutInstancesForRollout(ctx, sqlc.ListRuntimeRolloutInstancesForRolloutParams{RolloutID: r.ID})
				return err
			}); err != nil {
				return fmt.Errorf("list rollback instances for rollout %s: %w", r.ID, err)
			}
		}
		for _, tr := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			if isTerminalRollbackState(tr.RollbackState) {
				continue
			}
			if err := s.advanceRollbackInstance(ctx, r.ID, tr.TenantID, tr.InstanceID, now); err != nil {
				return fmt.Errorf("advance rollback rollout %s instance %s: %w", r.ID, tr.InstanceID, err)
			}
		}
		if err := s.finalizeRollbackProgress(ctx, r.ID); err != nil {
			return fmt.Errorf("finalize rollback rollout %s: %w", r.ID, err)
		}
	}
	return nil
}

func (s *RuntimeRolloutService) advanceRollbackInstance(ctx context.Context, rolloutID, tenantID, instanceID string, now time.Time) error {
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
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
			return s.reconcileRollingBackInstance(ctx, q, tr, instFound, inst, rolloutRecoveryExpired(r, now))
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

		var blockingOp pgtype.Text
		if activeRolloutOpInFlight {
			blockingOp = tr.OperationID
		} else if instFound {
			active, aerr := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID})
			if aerr != nil && !errors.Is(aerr, pgx.ErrNoRows) {
				return aerr
			}
			blockingOp = optText(active.ID)
		}

		var (
			prevFound       bool
			prevStatus      string
			compat          = runtimeMigrationCompatResult{Compatible: true}
			prevBuildUsable bool
		)
		if instFound && !blockingOp.Valid && tr.PreviousRuntimeVersionID.Valid && tr.PreviousRuntimeVersionID.String != "" {
			prevRV, perr := q.LockRuntimeVersionByID(ctx, tr.PreviousRuntimeVersionID.String)
			if perr == nil {
				prevFound = tr.PreviousImage != "" && ((tr.PreviousCustomImageID.Valid && tr.PreviousCustomImageID.String != "") ||
					(!tr.PreviousCustomImageID.Valid && !tr.PreviousCustomImageBuildID.Valid && tr.PreviousImage == prevRV.ImageRef))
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
			HasActiveInstanceOp:     blockingOp.Valid && !activeRolloutOpInFlight,
			ActiveRolloutOpInFlight: activeRolloutOpInFlight,
			PrevRuntimeFound:        prevFound,
			PrevRuntimeStatus:       prevStatus,
			MigrationCompat:         compat,
			PrevCustomBuildUsable:   prevBuildUsable,
		})
		if dec.NextState == domain.RuntimeRolloutRollbackStateWaitingActiveOp {
			if rolloutRecoveryExpired(r, now) {
				return s.writeRollbackProgress(ctx, q, &tr, domain.RuntimeRolloutRollbackStateFailed, "operation_timeout_manual_recovery", pgtype.Text{}, blockingOp)
			}
			return s.writeRollbackProgress(ctx, q, &tr, dec.NextState, dec.Reason, pgtype.Text{}, blockingOp)
		}
		if !dec.ExecuteRollback {
			if dec.ClearRolloutPending {
				if _, perr := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{
					TenantID: inst.TenantID,
					ID:       inst.ID,
				}); perr != nil {
					return perr
				}
			}
			return s.updateRollbackProgress(ctx, q, &tr, dec.NextState, dec.Reason, pgtype.Text{})
		}
		_, recoveryErr := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if recoveryErr == nil {
			return s.updateRollbackProgress(ctx, q, &tr, domain.RuntimeRolloutRollbackStateFailed, "instance_recovery_required", pgtype.Text{})
		}
		if !errors.Is(recoveryErr, pgx.ErrNoRows) {
			return recoveryErr
		}
		if rolloutSandboxPresent(inst) {
			if rolloutSandboxMatches(inst, tr.PreviousRuntimeVersionID.String, tr.PreviousImage) {
				op, err := rolloutLastEnsure(ctx, q, inst, tr)
				if err != nil {
					return err
				}
				if op.Status == lifecycle.OpStatusSucceeded {
					if _, err := q.ApplyRolloutInstanceRuntimeImage(ctx, sqlc.ApplyRolloutInstanceRuntimeImageParams{
						TenantID: inst.TenantID, ID: inst.ID, RuntimeVersionID: tr.PreviousRuntimeVersionID.String, Image: tr.PreviousImage,
						CustomImageID: tr.PreviousCustomImageID, CustomImageBuildID: tr.PreviousCustomImageBuildID,
					}); err != nil {
						return err
					}
					return s.updateRollbackProgress(ctx, q, &tr, domain.RuntimeRolloutRollbackStateSkippedNotApplied, "sandbox_retained_previous_image", pgtype.Text{})
				}
			}
			return s.updateRollbackProgress(ctx, q, &tr, domain.RuntimeRolloutRollbackStateFailed, "sandbox_rebuild_required", pgtype.Text{})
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
		inst, err = q.SetRolloutPendingRuntime(ctx, sqlc.SetRolloutPendingRuntimeParams{
			TenantID: inst.TenantID, ID: inst.ID, RuntimeVersionID: tr.PreviousRuntimeVersionID, RolloutID: r.ID,
		})
		if err != nil {
			return err
		}
		tr.AppliedMutationSeq = inst.RuntimeVersionMutationSeq
		if err := q.UpdateRuntimeRolloutInstanceStateAndSeq(ctx, sqlc.UpdateRuntimeRolloutInstanceStateAndSeqParams{
			TenantID: tr.TenantID, RolloutID: tr.RolloutID, InstanceID: tr.InstanceID,
			Status: tr.Status, OperationID: tr.OperationID, AppliedMutationSeq: inst.RuntimeVersionMutationSeq,
		}); err != nil {
			return err
		}

		if inst.State == string(domain.StateRunning) {
			op, _, berr := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpRestart, domain.StateRestarting, lifecycle.Actor{System: true}, "")
			if berr != nil {
				return berr
			}
			return s.updateRollbackProgress(ctx, q, &tr, domain.RuntimeRolloutRollbackStateRollingBack, "", text(op.ID))
		}
		if inst.State == string(domain.StateStopped) || inst.State == string(domain.StateHibernated) {
			if err := s.updateRollbackProgress(ctx, q, &tr, domain.RuntimeRolloutRollbackStateRollingBack, "", pgtype.Text{}); err != nil {
				return err
			}
			appliedInst, applyRes, aerr := lifecycle.ApplyPending(ctx, q, inst)
			if aerr != nil {
				return aerr
			}
			if applyRes.Applied && rollbackSnapshotRestored(tr, appliedInst) {
				return s.updateRollbackProgress(ctx, q, &tr, domain.RuntimeRolloutRollbackStateRolledBack, "applied_while_offline", pgtype.Text{})
			}
			return s.updateRollbackProgress(ctx, q, &tr, domain.RuntimeRolloutRollbackStateFailed, "rollback_image_not_restored", pgtype.Text{})
		}
		return s.updateRollbackProgress(ctx, q, &tr, domain.RuntimeRolloutRollbackStateRollingBack, "scheduled_on_next_start", pgtype.Text{})
	})
	if errors.Is(err, domain.ErrOperationInProgress) {
		return nil
	}
	return err
}

func rollbackSnapshotRestored(tr sqlc.RuntimeRolloutInstance, inst sqlc.AgentInstance) bool {
	if !tr.PreviousRuntimeVersionID.Valid || tr.PreviousRuntimeVersionID.String == "" || inst.RuntimeVersionID != tr.PreviousRuntimeVersionID.String ||
		tr.PreviousCustomImageID.Valid != tr.PreviousCustomImageBuildID.Valid ||
		inst.LastRuntimeRolloutID != tr.RolloutID || inst.RuntimeVersionMutationSeq != tr.AppliedMutationSeq {
		return false
	}
	if tr.PreviousImage == "" || inst.Image != tr.PreviousImage || rolloutSandboxStale(inst) {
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

func rolloutEnsureOperation(op sqlc.Operation, tr sqlc.RuntimeRolloutInstance) bool {
	if op.InstanceID != tr.InstanceID || op.TenantID != tr.TenantID || op.CreatedAt.Time.Before(tr.CreatedAt.Time) {
		return false
	}
	if op.AppliedRolloutID.Valid != op.AppliedRolloutSeq.Valid {
		return false
	}
	if op.AppliedRolloutID.Valid && (op.AppliedRolloutID.String != tr.RolloutID || op.AppliedRolloutSeq.Int64 != tr.AppliedMutationSeq) {
		return false
	}
	switch op.Type {
	case lifecycle.OpStart, lifecycle.OpWake, lifecycle.OpRestart, lifecycle.OpRebuild, lifecycle.OpRestore, lifecycle.OpRetry:
		return true
	}
	return false
}

func (s *RuntimeRolloutService) reconcileRollingBackInstance(
	ctx context.Context,
	q *sqlc.Queries,
	tr sqlc.RuntimeRolloutInstance,
	instFound bool,
	inst sqlc.AgentInstance,
	expired bool,
) error {
	update := func(state, reason string, opID pgtype.Text) error {
		return s.updateRollbackProgress(ctx, q, &tr, state, reason, opID)
	}
	wait := func(evidence pgtype.Text) error {
		if expired {
			return s.writeRollbackProgress(ctx, q, &tr, domain.RuntimeRolloutRollbackStateFailed, "rollback_wait_timeout_manual_recovery", tr.RollbackOperationID, evidence)
		}
		return nil
	}
	var op, active sqlc.Operation
	var err error
	overridden := instFound && inst.State != string(domain.StatePurged) &&
		(inst.LastRuntimeRolloutID != tr.RolloutID || inst.RuntimeVersionMutationSeq != tr.AppliedMutationSeq)
	if instFound && (!tr.RollbackOperationID.Valid || overridden || isTransientInstanceState(inst.State)) {
		active, err = q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	blockingOp := optText(active.ID)
	if overridden && (tr.RollbackOperationID.Valid || tr.RollbackReason == "scheduled_on_next_start") {
		if blockingOp.Valid || isTransientInstanceState(inst.State) {
			return wait(blockingOp)
		}
		return update(domain.RuntimeRolloutRollbackStateSkippedOverridden, "external_runtime_or_image_change", tr.RollbackOperationID)
	}
	verified := false
	if tr.RollbackOperationID.Valid {
		op, err = q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: tr.TenantID, ID: tr.RollbackOperationID.String})
		if err == nil && instFound && isTransientInstanceState(inst.State) && (op.Status == lifecycle.OpStatusSucceeded || op.Status == lifecycle.OpStatusFailed) {
			return wait(blockingOp)
		}
		if err == nil && op.Status == lifecycle.OpStatusSucceeded && !op.AppliedRolloutID.Valid && inst.LastEnsureOpID.Valid && inst.LastEnsureOpID.String != op.ID {
			var last sqlc.Operation
			last, err = rolloutLastEnsure(ctx, q, inst, tr)
			verified = last.ID == op.ID
		}
	} else if tr.RollbackReason == "scheduled_on_next_start" {
		if !instFound || inst.State == string(domain.StatePurged) {
			return update(domain.RuntimeRolloutRollbackStateSkippedNotApplied, "instance_absent", pgtype.Text{})
		}
		op, err = appliedRolloutOperation(ctx, q, inst, tr)
		if err != nil {
			return err
		}
		switch {
		case op.ID != "":
			if active.ID != op.ID && (blockingOp.Valid || isTransientInstanceState(inst.State)) {
				return wait(blockingOp)
			}
		case blockingOp.Valid:
			op = active
		case isTransientInstanceState(inst.State), inst.PendingRuntimeVersionID.Valid && inst.PendingRuntimeVersionID == tr.PreviousRuntimeVersionID:
			return wait(pgtype.Text{})
		case inst.State == string(domain.StateFailed):
			op, err = rolloutFailedOperation(ctx, q, inst, tr)
		case inst.LastEnsureOpID.Valid:
			op, err = rolloutLastEnsure(ctx, q, inst, tr)
			verified = op.ID != ""
		default:
			op, err = q.GetLatestOperation(ctx, sqlc.GetLatestOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		}
		if err == nil && (!rolloutEnsureOperation(op, tr) || op.CreatedAt.Time.Before(tr.UpdatedAt.Time)) {
			return wait(blockingOp)
		}
	} else {
		return update(domain.RuntimeRolloutRollbackStateFailed, "rollback_operation_missing", pgtype.Text{})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return update(domain.RuntimeRolloutRollbackStateFailed, "rollback_operation_missing", tr.RollbackOperationID)
	}
	if err != nil {
		return err
	}
	if !rolloutEnsureOperation(op, tr) {
		return update(domain.RuntimeRolloutRollbackStateFailed, "rollback_operation_mismatch", tr.RollbackOperationID)
	}
	if op.Status == lifecycle.OpStatusFailed && waitingImageAttrOK(tr.RolloutID, tr, inst) {
		op, err = rolloutRecovery(ctx, q, op, tr)
		if err != nil {
			return err
		}
		verified = op.Status == lifecycle.OpStatusSucceeded && op.EnsureDispatched && rolloutEnsureOperation(op, tr)
	}
	switch op.Status {
	case lifecycle.OpStatusPending, lifecycle.OpStatusRunning:
		if expired {
			return update(domain.RuntimeRolloutRollbackStateFailed, "operation_timeout_manual_recovery", text(op.ID))
		}
		if !tr.RollbackOperationID.Valid {
			return update(domain.RuntimeRolloutRollbackStateRollingBack, tr.RollbackReason, text(op.ID))
		}
		return nil
	case lifecycle.OpStatusSucceeded:
		if !tr.RollbackOperationID.Valid && rolloutSandboxStale(inst) {
			return wait(text(op.ID))
		}
		if op.AppliedRolloutID.Valid {
			verified = op.EnsureDispatched
		} else if !inst.LastEnsureOpID.Valid || inst.LastEnsureOpID.String == op.ID {
			verified = true
		}
		if verified && instFound && inst.State != string(domain.StatePurged) && rollbackSnapshotRestored(tr, inst) {
			return update(domain.RuntimeRolloutRollbackStateRolledBack, "verified_after_restart", text(op.ID))
		}
		return update(domain.RuntimeRolloutRollbackStateFailed, "rollback_image_not_restored", text(op.ID))
	default:
		if op.ErrorCode == "IDLE_RESTART_DEFERRED" && !expired {
			return s.writeRollbackProgress(ctx, q, &tr, domain.RuntimeRolloutRollbackStatePending, "", pgtype.Text{}, text(op.ID))
		}
		reason := op.ErrorCode
		if reason == "" {
			reason = "rollback_operation_failed"
		}
		return update(domain.RuntimeRolloutRollbackStateFailed, reason, text(op.ID))
	}
}

func rollbackCustomBuildUsable(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, tr sqlc.RuntimeRolloutInstance, prevRuntimeID string) (bool, error) {
	if tr.PreviousCustomImageBuildID.Valid && tr.PreviousCustomImageBuildID.String != "" {
		buildID := tr.PreviousCustomImageBuildID.String
		b, err := lifecycle.LockUsableImageBuild(ctx, q, inst.TenantID, buildID)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return b.Status == domain.BuildSucceeded &&
			b.ImageRef != "" && b.ImageRef == tr.PreviousImage &&
			b.CustomImageID == tr.PreviousCustomImageID.String &&
			(!b.ProjectID.Valid || b.ProjectID.String == inst.ProjectID) &&
			b.RuntimeVersionID == prevRuntimeID, nil
	}
	return false, nil
}

const rollbackOpStatusBatchSize = 256

func countActiveRollbackOps(ctx context.Context, q *sqlc.Queries, rows []sqlc.RuntimeRolloutInstance) (int64, error) {
	type opKey struct {
		tenantID string
		opID     string
	}
	var (
		eligibleKeys []opKey
		tenantOrder  []string
		byTenant     map[string][]string
		seen         map[opKey]struct{}
	)
	for _, row := range rows {
		if row.Status != "upgrading" || !row.OperationID.Valid {
			continue
		}
		if row.RollbackState == domain.RuntimeRolloutRollbackStateFailed && row.RollbackReason == "operation_timeout_manual_recovery" {
			continue
		}
		key := opKey{tenantID: row.TenantID, opID: row.OperationID.String}
		eligibleKeys = append(eligibleKeys, key)
		if seen == nil {
			seen = make(map[opKey]struct{})
			byTenant = make(map[string][]string)
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		if _, ok := byTenant[row.TenantID]; !ok {
			tenantOrder = append(tenantOrder, row.TenantID)
		}
		byTenant[row.TenantID] = append(byTenant[row.TenantID], row.OperationID.String)
	}
	if len(eligibleKeys) == 0 {
		return 0, nil
	}

	statusByKey := make(map[opKey]string, len(seen))
	for _, tenantID := range tenantOrder {
		opIDs := byTenant[tenantID]
		for start := 0; start < len(opIDs); start += rollbackOpStatusBatchSize {
			end := min(start+rollbackOpStatusBatchSize, len(opIDs))
			opRows, err := q.ListOperationStatusesByIDs(ctx, sqlc.ListOperationStatusesByIDsParams{
				TenantID: tenantID,
				Ids:      opIDs[start:end],
			})
			if err != nil {
				return 0, err
			}
			for _, op := range opRows {
				statusByKey[opKey{tenantID: tenantID, opID: op.ID}] = op.Status
			}
		}
	}

	var activeRolloutOps int64
	for _, key := range eligibleKeys {
		status, ok := statusByKey[key]
		if !ok {
			continue
		}
		if status == lifecycle.OpStatusPending || status == lifecycle.OpStatusRunning {
			activeRolloutOps++
		}
	}
	return activeRolloutOps, nil
}

func (s *RuntimeRolloutService) finalizeRollbackProgress(ctx context.Context, rolloutID string) error {
	if pool := storePool(s.store); pool != nil {
		return s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			r, err := q.LockRuntimeRollout(ctx, rolloutID)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && r.RollbackStatus != domain.RuntimeRolloutRollbackRollingBack) {
				return nil
			}
			if err != nil {
				return err
			}
			var (
				summary          RuntimeRolloutRollbackSummary
				activeRolloutOps int64
			)
			if err := tx.QueryRow(ctx, rollbackSummaryAggregateSQL, r.ID).Scan(
				&summary.Pending,
				&summary.RollingBack,
				&summary.RolledBack,
				&summary.Failed,
				&summary.SkippedIncompatible,
				&summary.SkippedOverridden,
				&summary.SkippedNotApplied,
				&summary.WaitingActiveOp,
				&activeRolloutOps,
			); err != nil {
				return err
			}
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
		activeRolloutOps, err := countActiveRollbackOps(ctx, q, rows)
		if err != nil {
			return err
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
