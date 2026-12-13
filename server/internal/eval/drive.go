package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const staleRunningAsyncDriveThreshold = 10 * time.Minute

type DriveTrialInput struct {
	TenantID     string
	ProjectID    string
	TrialID      string
	ActorID      string
	AgentDriver  string
	MaxTurns     int
	TaskPrompt   string
	TaskRecipe   *oginit.VerifyRequest
	AutoComplete *bool
	Async        bool

	fromAsyncWorker bool
}

// DriveTrial automates one claimed AgentEval trial once its ephemeral sandbox is running (or, when
// Async=true, persists the declarative task spec and enqueues a background River job):
//  1. Verifies immutable lease binding (owner_kind=agent_eval && owner_ref_id=trial_id) and live
//     sandbox readiness (409 INVALID_STATE with instance_state while starting; fail-closed infra_error
//     if failed/purged/unbound).
//  2. Materializes the suite seed:
//     - git_ref: executes /opt/opengent/bin/og-eval-seed inside the sandbox via mTLS OpRunVerify
//     and enforces seed_digest match (fail-closed on mismatch).
//     - fork_snapshot_ro: verifies the D-058 one-time restore grant was consumed on this sandbox.
//  3. Optionally runs a declarative task_recipe, single-turn prompt, or multi-turn Coding Agent
//     (/opt/opengent/bin/og-eval-run) targeted strictly at the Arm's model/route group.
//  4. Unless auto_complete=false, immediately runs CompleteTrial (verify_recipe + L5 ledger +
//     same-tx ephemeral sandbox release + metadata-only OTLP export).
func (s *Service) DriveTrial(ctx context.Context, in DriveTrialInput) (Trial, error) {
	if in.Async {
		return s.QueueTrialDrive(ctx, in)
	}
	spec, err := ValidateTrialTaskSpec(TrialTaskSpec{
		AgentDriver:  in.AgentDriver,
		MaxTurns:     in.MaxTurns,
		TaskPrompt:   in.TaskPrompt,
		TaskRecipe:   in.TaskRecipe,
		AutoComplete: in.AutoComplete,
		RequestedBy:  in.ActorID,
	})
	if err != nil {
		return Trial{}, err
	}

	var (
		tr            Trial
		suite         Suite
		instanceBound bool
		instState     string
		armModelSlug  string
	)
	scope := store.Scope{TenantID: in.TenantID, UserID: in.ActorID}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		trow, err := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: in.TenantID, ID: in.TrialID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("eval trial")
			}
			return err
		}
		srow, err := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: in.TenantID, ID: trow.SuiteID})
		if err != nil {
			return err
		}
		tr = mapTrialRow(trow)
		suite = mapSuiteRow(srow)
		if tr.InstanceID != "" {
			instanceBound, err = trialInstanceLeaseBound(ctx, q, in.TenantID, tr.InstanceID, tr.ID)
			if err != nil {
				return err
			}
			instState, err = loadTrialInstanceState(ctx, q, in.TenantID, tr.InstanceID)
			if err != nil {
				return err
			}
		}
		if binding, berr := q.ResolveEvalTrialGatewayBinding(ctx, sqlc.ResolveEvalTrialGatewayBindingParams{
			TenantID: in.TenantID, ID: tr.ID,
		}); berr == nil {
			armModelSlug = strings.TrimSpace(binding.RequestedModel)
			if armModelSlug == "" {
				armModelSlug = strings.TrimSpace(binding.RouteGroupModelSlug)
			}
		}
		return nil
	}); err != nil {
		return Trial{}, fmt.Errorf("load eval trial %s: %w", in.TrialID, err)
	}
	if tr.Status != TrialStatusQueued && tr.Status != TrialStatusRunning {
		return Trial{}, errs.New(errs.CodeInvalidState, fmt.Sprintf("eval trial is already terminal (%s)", tr.Status)).
			WithDetails(map[string]any{"status": tr.Status})
	}
	if !in.fromAsyncWorker && tr.DriveState == DriveStateRunning {
		return Trial{}, errs.New(errs.CodeInvalidState, "eval trial is already being driven asynchronously").
			WithDetails(map[string]any{"drive_state": tr.DriveState})
	}

	autoComplete := true
	if spec.AutoComplete != nil {
		autoComplete = *spec.AutoComplete
	}
	failTrial := func(reason string) (Trial, error) {
		return s.CompleteTrial(ctx, CompleteTrialInput{
			TenantID:  in.TenantID,
			ProjectID: in.ProjectID,
			TrialID:   in.TrialID,
			ActorID:   in.ActorID,
			InfraErr:  reason,
		})
	}

	if tr.InstanceID == "" || !instanceBound {
		return failTrial("instance_binding_unverified")
	}
	switch domain.InstanceState(instState) {
	case domain.StatePending, domain.StateProvisioning, domain.StateStarting:
		return Trial{}, errs.New(errs.CodeInvalidState, "trial sandbox is not running yet").
			WithDetails(map[string]any{"instance_id": tr.InstanceID, "instance_state": instState})
	case domain.StateRunning:
	default:
		reason := "trial_sandbox_unavailable"
		if instState != "" {
			reason = "trial_sandbox_" + instState
		}
		return failTrial(reason)
	}

	// Step 1: Materialize or verify suite seed inside the running ephemeral sandbox.
	if tr.SeedStatus != SeedStatusReady {
		switch suite.SeedKind {
		case SeedKindGitRef:
			if strings.TrimSpace(suite.SeedRef) != "" {
				if s.verifier == nil {
					return failTrial("verify_executor_unavailable_for_seed")
				}
				seedReq, err := BuildGitSeedVerifyRequest(suite.SeedRef, suite.SeedDigest)
				if err != nil {
					_ = s.updateSeedStatus(ctx, scope, in.TenantID, tr.ID, SeedStatusFailed, "")
					return failTrial("invalid_git_seed_ref: " + err.Error())
				}
				vr, verr := s.verifier.RunVerify(ctx, in.TenantID, tr.InstanceID, seedReq)
				if verr != nil || vr == nil || vr.TimedOut || vr.ExitCode != 0 {
					_ = s.updateSeedStatus(ctx, scope, in.TenantID, tr.ID, SeedStatusFailed, "")
					reason := "seed_checkout_failed"
					if verr != nil {
						reason = "seed_checkout_failed: " + verr.Error()
					} else if vr != nil && vr.TimedOut {
						reason = "seed_checkout_timed_out"
					} else if vr != nil {
						reason = fmt.Sprintf("seed_checkout_failed: exit %d", vr.ExitCode)
					}
					return failTrial(reason)
				}
				if err := s.updateSeedStatus(ctx, scope, in.TenantID, tr.ID, SeedStatusReady, strings.TrimSpace(suite.SeedDigest)); err != nil {
					return Trial{}, err
				}
				tr.SeedStatus = SeedStatusReady
				tr.SeedDigestObserved = strings.TrimSpace(suite.SeedDigest)
			}
		case SeedKindForkSnapshotRO:
			var consumed bool
			if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
				grant, gerr := q.GetLatestSnapshotRestoreGrantByDestInstance(ctx, sqlc.GetLatestSnapshotRestoreGrantByDestInstanceParams{
					TenantID:       in.TenantID,
					DestInstanceID: tr.InstanceID,
				})
				if errors.Is(gerr, pgx.ErrNoRows) {
					return nil
				}
				if gerr != nil {
					return gerr
				}
				consumed = grant.SourceSnapshotID == suite.SeedRef && grant.ConsumedAt.Valid && !grant.CancelledAt.Valid
				return nil
			}); err != nil {
				return Trial{}, fmt.Errorf("verify fork_snapshot_ro grant for %s: %w", tr.ID, err)
			}
			if !consumed {
				_ = s.updateSeedStatus(ctx, scope, in.TenantID, tr.ID, SeedStatusFailed, "")
				return failTrial("fork_snapshot_restore_not_consumed")
			}
			if err := s.updateSeedStatus(ctx, scope, in.TenantID, tr.ID, SeedStatusReady, suite.SeedRef); err != nil {
				return Trial{}, err
			}
			tr.SeedStatus = SeedStatusReady
			tr.SeedDigestObserved = suite.SeedRef
		}
	}

	// Step 2: Execute optional task recipe, single-turn prompt, or multi-turn Coding Agent inside the sandbox.
	if spec.TaskRecipe != nil && len(spec.TaskRecipe.Command) > 0 {
		if s.verifier == nil {
			return failTrial("verify_executor_unavailable_for_task")
		}
		vr, verr := s.verifier.RunVerify(ctx, in.TenantID, tr.InstanceID, *spec.TaskRecipe)
		if verr != nil {
			return failTrial("task_recipe_error: " + verr.Error())
		}
		if vr == nil || vr.TimedOut || vr.ExitCode != 0 {
			reason := "task_recipe_failed"
			if vr != nil && vr.TimedOut {
				reason = "task_recipe_timed_out"
			} else if vr != nil {
				reason = fmt.Sprintf("task_recipe_failed: exit %d", vr.ExitCode)
			}
			return failTrial(reason)
		}
	} else if spec.TaskPrompt != "" {
		if s.verifier == nil {
			return failTrial("verify_executor_unavailable_for_task")
		}
		taskReq, err := BuildTaskRunVerifyRequest(TaskRunVerifyOptions{
			Model:    armModelSlug,
			Driver:   spec.AgentDriver,
			MaxTurns: spec.MaxTurns,
			Prompt:   spec.TaskPrompt,
		})
		if err != nil {
			return Trial{}, err
		}
		vr, verr := s.verifier.RunVerify(ctx, in.TenantID, tr.InstanceID, taskReq)
		if verr != nil {
			return failTrial("task_agent_error: " + verr.Error())
		}
		if vr == nil || vr.TimedOut || vr.ExitCode != 0 {
			reason := "task_prompt_failed"
			if spec.AgentDriver != AgentDriverGatewayPrompt {
				reason = fmt.Sprintf("task_agent_%s_failed", spec.AgentDriver)
			}
			if vr != nil && vr.TimedOut {
				reason += "_timed_out"
			} else if vr != nil {
				reason = fmt.Sprintf("%s: exit %d", reason, vr.ExitCode)
			}
			return failTrial(reason)
		}
	}

	if autoComplete {
		return s.CompleteTrial(ctx, CompleteTrialInput{
			TenantID:  in.TenantID,
			ProjectID: in.ProjectID,
			TrialID:   in.TrialID,
			ActorID:   in.ActorID,
		})
	}

	if err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		if in.fromAsyncWorker {
			updated, uerr := q.UpdateEvalTrialDriveState(ctx, sqlc.UpdateEvalTrialDriveStateParams{
				TenantID:          in.TenantID,
				ID:                tr.ID,
				DriveState:        DriveStateCompleted,
				IncrementAttempts: false,
				DriveLastError:    "",
			})
			if uerr != nil {
				return uerr
			}
			tr = mapTrialRow(updated)
		}
		return s.recordAudit(ctx, q, in.TenantID, in.ActorID, "driveEvalTrial", "eval_trial", tr.ID, map[string]any{
			"seed_status":   tr.SeedStatus,
			"agent_driver":  spec.AgentDriver,
			"max_turns":     spec.MaxTurns,
			"auto_complete": false,
		})
	}); err != nil {
		return Trial{}, err
	}
	tr.InstanceState = instState
	return tr, nil
}

// QueueTrialDrive persists the declarative task spec on an active trial and enqueues a background
// River job in the same transaction so the trial automatically waits for sandbox readiness and runs.
func (s *Service) QueueTrialDrive(ctx context.Context, in DriveTrialInput) (Trial, error) {
	if s.driveQueue == nil {
		return Trial{}, errs.New(errs.CodeUnavailable, "async eval trial driver queue is not configured")
	}
	spec, err := ValidateTrialTaskSpec(TrialTaskSpec{
		AgentDriver:  in.AgentDriver,
		MaxTurns:     in.MaxTurns,
		TaskPrompt:   in.TaskPrompt,
		TaskRecipe:   in.TaskRecipe,
		AutoComplete: in.AutoComplete,
		RequestedBy:  in.ActorID,
	})
	if err != nil {
		return Trial{}, err
	}
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return Trial{}, err
	}
	var out Trial
	scope := store.Scope{TenantID: in.TenantID, UserID: in.ActorID}
	if err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, qerr := q.LockEvalTrial(ctx, sqlc.LockEvalTrialParams{TenantID: in.TenantID, ID: in.TrialID})
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return errs.NotFound("eval trial")
			}
			return qerr
		}
		if cur.Status != TrialStatusQueued && cur.Status != TrialStatusRunning {
			return errs.New(errs.CodeInvalidState, fmt.Sprintf("eval trial is already terminal (%s)", cur.Status)).
				WithDetails(map[string]any{"status": cur.Status})
		}
		if cur.DriveState == DriveStateRunning {
			return errs.New(errs.CodeInvalidState, "eval trial is already being driven asynchronously").
				WithDetails(map[string]any{"drive_state": cur.DriveState})
		}
		updated, uerr := q.QueueEvalTrialDrive(ctx, sqlc.QueueEvalTrialDriveParams{
			TenantID: in.TenantID,
			ID:       in.TrialID,
			TaskSpec: specJSON,
		})
		if uerr != nil {
			return uerr
		}
		if err := s.driveQueue.EnqueueEvalTrialDriveTx(ctx, tx, in.TenantID, in.TrialID); err != nil {
			return err
		}
		out = mapTrialRow(updated)
		if out.InstanceID != "" {
			if st, serr := loadTrialInstanceState(ctx, q, in.TenantID, out.InstanceID); serr == nil {
				out.InstanceState = st
			}
		}
		return s.recordAudit(ctx, q, in.TenantID, in.ActorID, "queueEvalTrialDrive", "eval_trial", out.ID, map[string]any{
			"agent_driver":    spec.AgentDriver,
			"max_turns":       spec.MaxTurns,
			"has_task_prompt": spec.TaskPrompt != "",
			"has_task_recipe": spec.TaskRecipe != nil,
		})
	}); err != nil {
		return Trial{}, fmt.Errorf("queue eval trial drive %s: %w", in.TrialID, err)
	}
	return out, nil
}

// StepAsyncDrive implements lifecycle.EvalTrialDriver for the River background worker.
// It inspects sandbox readiness inside a short transaction (snoozing via retryAfter > 0 without
// consuming retry attempts while pending/provisioning/starting), releases the DB transaction before
// running mTLS sandbox verification/agent execution, and fails closed on terminal sandbox/lease faults.
func (s *Service) StepAsyncDrive(ctx context.Context, tenantID, trialID string) (time.Duration, error) {
	now := s.now().UTC()
	var (
		projectID  string
		spec       TrialTaskSpec
		action     string // "done", "snooze", "fail", "run"
		failReason string
		retryAfter time.Duration
	)
	scope := store.Scope{TenantID: tenantID}
	if err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		tr, err := q.LockEvalTrial(ctx, sqlc.LockEvalTrialParams{TenantID: tenantID, ID: trialID})
		if errors.Is(err, pgx.ErrNoRows) {
			action = "done"
			return nil
		}
		if err != nil {
			return err
		}
		if tr.Status != TrialStatusQueued && tr.Status != TrialStatusRunning {
			if tr.DriveState == DriveStateQueued || tr.DriveState == DriveStateWaitingSandbox || tr.DriveState == DriveStateRunning {
				finalDrive := DriveStateFailed
				if tr.Status == TrialStatusPassed || tr.Status == TrialStatusFailed {
					finalDrive = DriveStateCompleted
				}
				_, err = q.UpdateEvalTrialDriveState(ctx, sqlc.UpdateEvalTrialDriveStateParams{
					TenantID:          tenantID,
					ID:                trialID,
					DriveState:        finalDrive,
					IncrementAttempts: false,
					DriveLastError:    tr.BlockReason,
				})
				if err != nil {
					return err
				}
			}
			action = "done"
			return nil
		}
		if tr.DriveState == DriveStateNone || tr.DriveState == DriveStateCompleted || tr.DriveState == DriveStateFailed {
			action = "done"
			return nil
		}
		suite, err := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tenantID, ID: tr.SuiteID})
		if err != nil {
			return err
		}
		projectID = suite.ProjectID
		if len(tr.TaskSpec) > 0 {
			if uerr := json.Unmarshal(tr.TaskSpec, &spec); uerr != nil {
				failReason = "invalid_task_spec"
				action = "fail"
				_, _ = q.UpdateEvalTrialDriveState(ctx, sqlc.UpdateEvalTrialDriveStateParams{
					TenantID:       tenantID,
					ID:             trialID,
					DriveState:     DriveStateFailed,
					DriveLastError: failReason,
				})
				return nil
			}
		}

		if !tr.InstanceID.Valid || strings.TrimSpace(tr.InstanceID.String) == "" {
			failReason = "instance_binding_unverified"
			action = "fail"
		} else {
			lease, lerr := q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{
				TenantID:   tenantID,
				InstanceID: tr.InstanceID.String,
			})
			switch {
			case errors.Is(lerr, pgx.ErrNoRows):
				failReason = "instance_binding_unverified"
				action = "fail"
			case lerr != nil:
				return lerr
			case lease.OwnerKind != domain.EphemeralOwnerAgentEval || lease.OwnerRefID != trialID:
				failReason = "instance_binding_unverified"
				action = "fail"
			case lease.State != domain.EphemeralLeaseActive:
				failReason = "trial_lease_" + lease.State
				action = "fail"
			case lease.ExpiresAt.Valid && !lease.ExpiresAt.Time.After(now):
				failReason = "trial_lease_expired"
				action = "fail"
			}
		}
		if action == "fail" {
			_, err = q.UpdateEvalTrialDriveState(ctx, sqlc.UpdateEvalTrialDriveStateParams{
				TenantID:       tenantID,
				ID:             trialID,
				DriveState:     DriveStateFailed,
				DriveLastError: failReason,
			})
			return err
		}

		instState, err := loadTrialInstanceState(ctx, q, tenantID, tr.InstanceID.String)
		if err != nil {
			return err
		}
		switch domain.InstanceState(instState) {
		case domain.StatePending, domain.StateProvisioning, domain.StateStarting:
			if tr.DriveState != DriveStateWaitingSandbox || tr.DriveLastError != "" {
				if _, err := q.UpdateEvalTrialDriveState(ctx, sqlc.UpdateEvalTrialDriveStateParams{
					TenantID:       tenantID,
					ID:             trialID,
					DriveState:     DriveStateWaitingSandbox,
					DriveLastError: "",
				}); err != nil {
					return err
				}
			}
			action = "snooze"
			retryAfter = s.asyncPollInterval
			if tr.CreatedAt.Valid && now.Sub(tr.CreatedAt.Time) > 30*time.Second {
				retryAfter = min(3*s.asyncPollInterval, 5*time.Second)
			}
			return nil
		case domain.StateRunning:
			if _, err := q.UpdateEvalTrialDriveState(ctx, sqlc.UpdateEvalTrialDriveStateParams{
				TenantID:          tenantID,
				ID:                trialID,
				DriveState:        DriveStateRunning,
				IncrementAttempts: true,
				DriveLastError:    "",
			}); err != nil {
				return err
			}
			action = "run"
			return nil
		default:
			failReason = "trial_sandbox_unavailable"
			if instState != "" {
				failReason = "trial_sandbox_" + instState
			}
			action = "fail"
			_, err = q.UpdateEvalTrialDriveState(ctx, sqlc.UpdateEvalTrialDriveStateParams{
				TenantID:       tenantID,
				ID:             trialID,
				DriveState:     DriveStateFailed,
				DriveLastError: failReason,
			})
			return err
		}
	}); err != nil {
		return 0, fmt.Errorf("step async eval trial %s: %w", trialID, err)
	}

	switch action {
	case "done":
		return 0, nil
	case "snooze":
		return retryAfter, nil
	case "fail":
		_, err := s.CompleteTrial(ctx, CompleteTrialInput{
			TenantID:  tenantID,
			ProjectID: projectID,
			TrialID:   trialID,
			InfraErr:  failReason,
		})
		return 0, err
	}

	// Execute seed checkout + optional task/agent + optional grading outside any DB transaction.
	res, err := s.DriveTrial(ctx, DriveTrialInput{
		TenantID:        tenantID,
		ProjectID:       projectID,
		TrialID:         trialID,
		AgentDriver:     spec.AgentDriver,
		MaxTurns:        spec.MaxTurns,
		TaskPrompt:      spec.TaskPrompt,
		TaskRecipe:      spec.TaskRecipe,
		AutoComplete:    spec.AutoComplete,
		fromAsyncWorker: true,
	})
	if err != nil {
		var appErr *errs.Error
		if errors.As(err, &appErr) {
			switch appErr.Code {
			case errs.CodeInvalidState:
				if st, ok := appErr.Details["instance_state"].(string); ok && st != "" {
					_ = s.setDriveState(ctx, tenantID, trialID, DriveStateWaitingSandbox, "")
					return s.asyncPollInterval, nil
				}
				return 0, nil
			case errs.CodeInvalidArgument:
				// Permanent configuration/spec error (e.g., missing Arm model slug): fail closed once.
				_, ferr := s.CompleteTrial(ctx, CompleteTrialInput{
					TenantID:  tenantID,
					ProjectID: projectID,
					TrialID:   trialID,
					InfraErr:  appErr.Message,
				})
				_ = s.setDriveState(ctx, tenantID, trialID, DriveStateFailed, appErr.Message)
				return 0, ferr
			}
		}
		_ = s.setDriveState(ctx, tenantID, trialID, DriveStateQueued, err.Error())
		return 0, err
	}

	finalDrive := DriveStateCompleted
	lastErr := ""
	switch res.Status {
	case TrialStatusInfraError, TrialStatusBlocked, TrialStatusCancelled:
		finalDrive = DriveStateFailed
		lastErr = res.GraderResults.FailureReason
		if lastErr == "" {
			lastErr = res.BlockReason
		}
	}
	if res.DriveState != finalDrive || res.DriveLastError != lastErr {
		_ = s.setDriveState(ctx, tenantID, trialID, finalDrive, lastErr)
	}
	return 0, nil
}

// SweepPendingAsyncDrives implements lifecycle.EvalTrialDriver periodic reconciliation,
// re-enqueuing any active async trial whose River job may have been delayed or lost.
func (s *Service) SweepPendingAsyncDrives(ctx context.Context, now time.Time) error {
	if s.driveQueue == nil {
		return nil
	}
	staleBefore := pgtype.Timestamptz{Time: now.UTC().Add(-staleRunningAsyncDriveThreshold), Valid: true}
	var rows []sqlc.ListPendingAsyncEvalTrialsRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var qerr error
		rows, qerr = q.ListPendingAsyncEvalTrials(ctx, staleBefore)
		return qerr
	}); err != nil {
		return fmt.Errorf("list pending async eval trials: %w", err)
	}
	var firstErr error
	for _, row := range rows {
		if err := s.driveQueue.EnqueueEvalTrialDrive(ctx, row.TenantID, row.ID); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *Service) setDriveState(ctx context.Context, tenantID, trialID, state, lastErr string) error {
	return s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.UpdateEvalTrialDriveState(ctx, sqlc.UpdateEvalTrialDriveStateParams{
			TenantID:          tenantID,
			ID:                trialID,
			DriveState:        state,
			IncrementAttempts: false,
			DriveLastError:    lastErr,
		})
		return err
	})
}

func (s *Service) updateSeedStatus(ctx context.Context, scope store.Scope, tenantID, trialID, status, digest string) error {
	return s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.UpdateEvalTrialSeedStatus(ctx, sqlc.UpdateEvalTrialSeedStatusParams{
			TenantID:           tenantID,
			ID:                 trialID,
			SeedStatus:         status,
			SeedDigestObserved: digest,
		})
		return err
	})
}
