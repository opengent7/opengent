package eval

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type DriveTrialInput struct {
	TenantID     string
	ProjectID    string
	TrialID      string
	ActorID      string
	TaskPrompt   string
	TaskRecipe   *oginit.VerifyRequest
	AutoComplete *bool
}

// DriveTrial automates one claimed AgentEval trial once its ephemeral sandbox is running:
//  1. Verifies immutable lease binding (owner_kind=agent_eval && owner_ref_id=trial_id) and live
//     sandbox readiness (409 INVALID_STATE with instance_state while starting; fail-closed infra_error
//     if failed/purged/unbound).
//  2. Materializes the suite seed:
//     - git_ref: executes /opt/opengent/bin/og-eval-seed inside the sandbox via mTLS OpRunVerify
//     and enforces seed_digest match (fail-closed on mismatch).
//     - fork_snapshot_ro: verifies the D-058 one-time restore grant was consumed on this sandbox.
//  3. Optionally runs a declarative task_recipe or prompt turn (/opt/opengent/bin/og-eval-run)
//     targeted strictly at the Arm's model/route group.
//  4. Unless auto_complete=false, immediately runs CompleteTrial (verify_recipe + L5 ledger +
//     same-tx ephemeral sandbox release + metadata-only OTLP export).
func (s *Service) DriveTrial(ctx context.Context, in DriveTrialInput) (Trial, error) {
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

	autoComplete := true
	if in.AutoComplete != nil {
		autoComplete = *in.AutoComplete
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

	// Step 2: Execute optional task recipe or prompt turn inside the sandbox.
	if in.TaskRecipe != nil && len(in.TaskRecipe.Command) > 0 {
		if s.verifier == nil {
			return failTrial("verify_executor_unavailable_for_task")
		}
		taskReq := *in.TaskRecipe
		if !strings.HasPrefix(taskReq.RecipeID, "eval-") {
			if taskReq.RecipeID == "" {
				taskReq.RecipeID = "eval-task-recipe"
			} else {
				taskReq.RecipeID = "eval-task-" + taskReq.RecipeID
			}
		}
		if err := oginit.ValidateVerifyRequest(taskReq); err != nil {
			return Trial{}, errs.Wrap(errs.CodeInvalidArgument, err.Error(), err)
		}
		vr, verr := s.verifier.RunVerify(ctx, in.TenantID, tr.InstanceID, taskReq)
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
	} else if strings.TrimSpace(in.TaskPrompt) != "" {
		if s.verifier == nil {
			return failTrial("verify_executor_unavailable_for_task")
		}
		promptReq, err := BuildPromptTaskVerifyRequest(armModelSlug, in.TaskPrompt)
		if err != nil {
			return Trial{}, err
		}
		vr, verr := s.verifier.RunVerify(ctx, in.TenantID, tr.InstanceID, promptReq)
		if verr != nil {
			return failTrial("task_prompt_error: " + verr.Error())
		}
		if vr == nil || vr.TimedOut || vr.ExitCode != 0 {
			reason := "task_prompt_failed"
			if vr != nil && vr.TimedOut {
				reason = "task_prompt_timed_out"
			} else if vr != nil {
				reason = fmt.Sprintf("task_prompt_failed: exit %d", vr.ExitCode)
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
		return s.recordAudit(ctx, q, in.TenantID, in.ActorID, "driveEvalTrial", "eval_trial", tr.ID, map[string]any{
			"seed_status":   tr.SeedStatus,
			"auto_complete": false,
		})
	}); err != nil {
		return Trial{}, err
	}
	tr.InstanceState = instState
	return tr, nil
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
