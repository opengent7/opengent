package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/telemetry"
)

type Service struct {
	store             Store
	audit             *audit.Recorder
	box               *secret.Box
	targets           TargetLookup
	quotas            QuotaChecker
	verifier          VerifyExecutor
	provisioner       TrialInstanceProvisioner
	driveQueue        TrialDriveEnqueuer
	asyncPollInterval time.Duration
	telemetry         TelemetryRecorder
	invariants        *telemetry.InvariantMetrics
	now               func() time.Time
}

type Options struct {
	Store             Store
	Audit             *audit.Recorder
	Box               *secret.Box
	Targets           TargetLookup
	Quotas            QuotaChecker
	Verifier          VerifyExecutor
	Provisioner       TrialInstanceProvisioner
	DriveQueue        TrialDriveEnqueuer
	AsyncPollInterval time.Duration
	Telemetry         TelemetryRecorder
	Invariants        *telemetry.InvariantMetrics
	Now               func() time.Time
}

func NewService(opts Options) *Service {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	poll := opts.AsyncPollInterval
	if poll <= 0 {
		poll = time.Second
	}
	return &Service{
		store:             opts.Store,
		audit:             opts.Audit,
		box:               opts.Box,
		targets:           opts.Targets,
		quotas:            opts.Quotas,
		verifier:          opts.Verifier,
		provisioner:       opts.Provisioner,
		driveQueue:        opts.DriveQueue,
		asyncPollInterval: poll,
		telemetry:         opts.Telemetry,
		invariants:        opts.Invariants,
		now:               nowFn,
	}
}

type CreateSuiteInput struct {
	TenantID     string
	ProjectID    string
	ActorID      string
	Name         string
	Description  string
	SeedKind     string
	SeedRef      string
	SeedDigest   string
	VerifyRecipe oginit.VerifyRequest
}

func (s *Service) CreateSuite(ctx context.Context, in CreateSuiteInput) (Suite, error) {
	if strings.TrimSpace(in.TenantID) == "" || strings.TrimSpace(in.ProjectID) == "" {
		return Suite{}, errs.New(errs.CodeInvalidArgument, "tenant_id and project_id are required")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return Suite{}, errs.New(errs.CodeInvalidArgument, "eval suite name is required")
	}
	seedKind, err := ValidateSuiteSeed(in.SeedKind, in.SeedRef)
	if err != nil {
		return Suite{}, err
	}
	if len(in.VerifyRecipe.Command) > 0 {
		if err := oginit.ValidateVerifyRequest(in.VerifyRecipe); err != nil {
			return Suite{}, errs.Wrap(errs.CodeInvalidArgument, err.Error(), err)
		}
	}
	recipeJSON, err := json.Marshal(in.VerifyRecipe)
	if err != nil {
		return Suite{}, err
	}
	var out Suite
	scope := store.Scope{TenantID: in.TenantID, UserID: in.ActorID}
	err = s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: in.TenantID, ID: in.ProjectID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("project")
			}
			return err
		}
		row, err := q.CreateEvalSuite(ctx, sqlc.CreateEvalSuiteParams{
			ID:             ids.New(ids.EvalSuite),
			TenantID:       in.TenantID,
			ProjectID:      in.ProjectID,
			Name:           name,
			Description:    strings.TrimSpace(in.Description),
			SeedKind:       seedKind,
			SeedRef:        strings.TrimSpace(in.SeedRef),
			SeedDigest:     strings.TrimSpace(in.SeedDigest),
			VerifyRecipe:   recipeJSON,
			CaptureEnabled: false,
			CreatedBy:      in.ActorID,
		})
		if err != nil {
			return err
		}
		out = mapSuiteRow(row)
		return s.recordAudit(ctx, q, in.TenantID, in.ActorID, "createEvalSuite", "eval_suite", out.ID, map[string]any{
			"project_id": out.ProjectID,
			"name":       out.Name,
			"seed_kind":  out.SeedKind,
		})
	})
	if err != nil {
		return Suite{}, fmt.Errorf("create eval suite: %w", err)
	}
	return out, nil
}

type StartRunInput struct {
	TenantID    string
	SuiteID     string
	ActorID     string
	VerdictMode string
	Arms        []ArmSpec
}

func (s *Service) StartRun(ctx context.Context, in StartRunInput) (Run, error) {
	mode := strings.TrimSpace(in.VerdictMode)
	if mode == "" {
		mode = VerdictModeAdvisory
	}
	if mode != VerdictModeAdvisory && mode != VerdictModeEnforced {
		return Run{}, errs.New(errs.CodeInvalidArgument, fmt.Sprintf("unsupported verdict_mode %q", mode))
	}
	arms, err := ValidateArms(RunKindAgentEval, in.Arms)
	if err != nil {
		return Run{}, err
	}
	for _, arm := range arms {
		if _, err := ParseArmAgentVersions(arm, s.provisioner != nil); err != nil {
			return Run{}, err
		}
	}
	armsJSON, err := json.Marshal(arms)
	if err != nil {
		return Run{}, err
	}
	now := s.now().UTC()
	var out Run
	scope := store.Scope{TenantID: in.TenantID, UserID: in.ActorID}
	err = s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: in.TenantID, ID: in.SuiteID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.New(errs.CodeNotFound, "eval suite not found")
			}
			return err
		}
		row, err := q.CreateEvalRun(ctx, sqlc.CreateEvalRunParams{
			ID:          ids.New(ids.EvalRun),
			TenantID:    in.TenantID,
			SuiteID:     in.SuiteID,
			RunKind:     RunKindAgentEval,
			VerdictMode: mode,
			Status:      RunStatusRunning,
			Arms:        armsJSON,
			Summary:     []byte(`{}`),
			CreatedBy:   in.ActorID,
			StartedAt:   pgtype.Timestamptz{Time: now, Valid: true},
		})
		if err != nil {
			return err
		}
		out = mapRunRow(row)
		return s.recordAudit(ctx, q, in.TenantID, in.ActorID, "startEvalRun", "eval_run", out.ID, map[string]any{
			"suite_id":     out.SuiteID,
			"verdict_mode": out.VerdictMode,
			"arm_count":    len(arms),
		})
	})
	if err != nil {
		return Run{}, fmt.Errorf("start eval run: %w", err)
	}
	return out, nil
}

type ClaimTrialInput struct {
	TenantID       string
	ProjectID      string
	RunID          string
	SuiteID        string
	ActorID        string
	Arm            ArmSpec
	TargetID       string
	InstanceClass  string
	InstanceID     string
	EvalApprovalID string
	AutoDrive      bool
	AgentDriver    string
	MaxTurns       int
	TaskPrompt     string
	TaskRecipe     *oginit.VerifyRequest
	AutoComplete   *bool
}

func (s *Service) ClaimTrial(ctx context.Context, in ClaimTrialInput) (Trial, error) {
	hasTaskFields := strings.TrimSpace(in.TaskPrompt) != "" ||
		(in.TaskRecipe != nil && len(in.TaskRecipe.Command) > 0) ||
		strings.TrimSpace(in.AgentDriver) != "" ||
		in.MaxTurns != 0 ||
		in.AutoComplete != nil
	if hasTaskFields && !in.AutoDrive {
		return Trial{}, errs.New(errs.CodeInvalidArgument, "set auto_drive=true when supplying task parameters on claimEvalTrial")
	}
	var (
		taskSpec     TrialTaskSpec
		taskSpecJSON = []byte(`{}`)
		driveState   = DriveStateNone
	)
	if in.AutoDrive {
		if s.driveQueue == nil {
			return Trial{}, errs.New(errs.CodeUnavailable, "async eval trial driver queue is not configured")
		}
		var verr error
		taskSpec, verr = ValidateTrialTaskSpec(TrialTaskSpec{
			AgentDriver:  in.AgentDriver,
			MaxTurns:     in.MaxTurns,
			TaskPrompt:   in.TaskPrompt,
			TaskRecipe:   in.TaskRecipe,
			AutoComplete: in.AutoComplete,
			RequestedBy:  in.ActorID,
		})
		if verr != nil {
			return Trial{}, verr
		}
		b, merr := json.Marshal(taskSpec)
		if merr != nil {
			return Trial{}, merr
		}
		taskSpecJSON = b
		driveState = DriveStateQueued
	}
	validatedArms, err := ValidateArms(RunKindAgentEval, []ArmSpec{in.Arm})
	if err != nil {
		return Trial{}, err
	}
	arm := validatedArms[0]
	if _, err := PlanTrialCapacity(ctx, s.targets, s.quotas, in.TenantID, in.ProjectID, in.TargetID, 1); err != nil {
		return Trial{}, err
	}
	approvalID := strings.TrimSpace(in.EvalApprovalID)
	if approvalID == "" {
		approvalID = arm.EvalApprovalID
	}
	now := s.now().UTC()
	var out Trial
	scope := store.Scope{TenantID: in.TenantID, UserID: in.ActorID}
	err = s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		runRow, err := q.GetEvalRun(ctx, sqlc.GetEvalRunParams{TenantID: in.TenantID, ID: in.RunID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("eval run")
			}
			return err
		}
		if runRow.Status != RunStatusRunning {
			return errs.New(errs.CodeInvalidState, fmt.Sprintf("eval run is already terminal (%s)", runRow.Status)).
				WithDetails(map[string]any{"status": runRow.Status})
		}
		if in.SuiteID != "" && runRow.SuiteID != in.SuiteID {
			return errs.New(errs.CodeInvalidArgument, "eval run does not belong to the specified suite").
				WithDetails(map[string]any{"field": "suite_id"})
		}
		suiteID := runRow.SuiteID
		if runModel := mapRunRow(runRow); len(runModel.Arms) > 0 {
			idx := slices.IndexFunc(runModel.Arms, func(d ArmSpec) bool { return d.ArmKey == arm.ArmKey })
			if idx < 0 {
				return errs.New(errs.CodeInvalidArgument, fmt.Sprintf("arm_key %q is not declared in eval run", arm.ArmKey)).
					WithDetails(map[string]any{"field": "arm_key"})
			}
			declared := runModel.Arms[idx]
			if field := armMismatch(in.Arm, declared); field != "" {
				return errs.New(errs.CodeInvalidArgument, fmt.Sprintf("arm %s does not match the declared arm", field)).
					WithDetails(map[string]any{"field": "arm." + field})
			}
			if reqApproval := strings.TrimSpace(in.EvalApprovalID); reqApproval != "" {
				if declared.EvalApprovalID != "" && reqApproval != declared.EvalApprovalID {
					return errs.New(errs.CodeInvalidArgument, "eval_approval_id does not match the declared arm").
						WithDetails(map[string]any{"field": "eval_approval_id"})
				}
				approvalID = reqApproval
			} else {
				approvalID = declared.EvalApprovalID
			}
			arm = declared
		}
		if err := q.LockEvalRouteAdmission(ctx, sqlc.LockEvalRouteAdmissionParams{
			TenantID:     in.TenantID,
			RouteGroupID: arm.RouteGroupID,
		}); err != nil {
			return err
		}
		active, err := q.CountActiveEvalTrialsForRoute(ctx, sqlc.CountActiveEvalTrialsForRouteParams{
			TenantID:     in.TenantID,
			RouteGroupID: arm.RouteGroupID,
		})
		if err != nil {
			return err
		}
		limit, err := ValidateTrialAdmission(RunKindAgentEval, approvalID, arm.MaxConcurrency, active)
		if err != nil {
			return err
		}
		var pinnedDigest string
		var approvalArg pgtype.Text
		if approvalID != "" {
			appr, err := q.GetPluginEvalApprovalByID(ctx, sqlc.GetPluginEvalApprovalByIDParams{
				TenantID: in.TenantID,
				ID:       approvalID,
			})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.New(errs.CodeProviderPluginNotAllowed, "eval plugin approval not found")
				}
				return err
			}
			if appr.RevokedAt.Valid {
				return errs.New(errs.CodeProviderPluginNotAllowed, "eval plugin approval has been revoked").
					WithDetails(map[string]any{"reason": domain.EvalBlockReasonApprovalRevoked})
			}
			if wantPlugin := strings.TrimSpace(arm.PluginID); wantPlugin != "" && appr.PluginID != wantPlugin {
				return errs.New(errs.CodeInvalidArgument, "eval_approval_id does not match arm plugin_id").
					WithDetails(map[string]any{"field": "eval_approval_id"})
			}
			plug, err := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{
				TenantID: in.TenantID,
				ID:       appr.PluginID,
			})
			if err != nil || plug.Status == domain.ProviderPluginStatusDisabled || plug.PackageDigest != appr.IntegrityDigest {
				return errs.New(errs.CodeProviderPluginNotAllowed, "installed plugin digest no longer matches eval approval").
					WithDetails(map[string]any{"reason": domain.EvalBlockReasonDigestChanged})
			}
			pinnedDigest = appr.IntegrityDigest
			approvalArg = pgtype.Text{String: appr.ID, Valid: true}
		}
		var instArg pgtype.Text
		trialID := ids.New(ids.EvalTrial)
		suite, err := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: in.TenantID, ID: suiteID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("eval suite")
			}
			return err
		}
		seedStatus := ""
		if strings.TrimSpace(suite.SeedRef) != "" {
			seedStatus = SeedStatusPending
		}
		if instID := strings.TrimSpace(in.InstanceID); instID != "" {
			if err := checkTrialInstanceBindable(ctx, q, in.TenantID, in.ProjectID, instID); err != nil {
				return err
			}
			instArg = pgtype.Text{String: instID, Valid: true}
		} else if s.provisioner != nil {
			agentVersions, verr := ParseArmAgentVersions(arm, true)
			if verr != nil {
				return verr
			}
			instID, err := s.provisioner.ProvisionTrialInstance(ctx, q, tx, TrialInstanceRequest{
				TenantID:      in.TenantID,
				ProjectID:     in.ProjectID,
				OwnerID:       in.ActorID,
				TrialID:       trialID,
				TargetID:      in.TargetID,
				InstanceClass: strings.TrimSpace(in.InstanceClass),
				SeedKind:      suite.SeedKind,
				SeedRef:       strings.TrimSpace(suite.SeedRef),
				AgentVersions: agentVersions,
				MaxLifetime:   DefaultTrialInstanceLifetime,
			})
			if err != nil {
				return err
			}
			instArg = pgtype.Text{String: instID, Valid: true}
		}
		row, err := q.CreateEvalTrial(ctx, sqlc.CreateEvalTrialParams{
			ID:                 trialID,
			TenantID:           in.TenantID,
			RunID:              in.RunID,
			SuiteID:            suiteID,
			RunKind:            RunKindAgentEval,
			ArmKey:             arm.ArmKey,
			TargetID:           in.TargetID,
			RouteGroupID:       arm.RouteGroupID,
			RequestedModel:     strings.TrimSpace(arm.RequestedModel),
			AgentVersion:       arm.AgentVersion,
			InstanceID:         instArg,
			EvalApprovalID:     approvalArg,
			EvalApprovalDigest: pinnedDigest,
			MaxConcurrency:     limit,
			Status:             TrialStatusRunning,
			SeedStatus:         seedStatus,
			StartedAt:          pgtype.Timestamptz{Time: now, Valid: true},
			TaskSpec:           taskSpecJSON,
			DriveState:         driveState,
		})
		if err != nil {
			return err
		}
		if in.AutoDrive {
			if err := s.driveQueue.EnqueueEvalTrialDriveTx(ctx, tx, in.TenantID, trialID); err != nil {
				return err
			}
		}
		out = mapTrialRow(row)
		if out.InstanceID != "" {
			if st, serr := loadTrialInstanceState(ctx, q, in.TenantID, out.InstanceID); serr == nil {
				out.InstanceState = st
			}
		}
		return s.recordAudit(ctx, q, in.TenantID, in.ActorID, "claimEvalTrial", "eval_trial", out.ID, map[string]any{
			"run_id":           out.RunID,
			"arm_key":          out.ArmKey,
			"target_id":        out.TargetID,
			"requested_model":  out.RequestedModel,
			"eval_approval_id": out.EvalApprovalID,
			"max_concurrency":  out.MaxConcurrency,
			"instance_id":      out.InstanceID,
			"auto_drive":       in.AutoDrive,
			"agent_driver":     taskSpec.AgentDriver,
			"max_turns":        taskSpec.MaxTurns,
			"has_task_prompt":  taskSpec.TaskPrompt != "",
			"has_task_recipe":  taskSpec.TaskRecipe != nil,
		})
	})
	if err != nil {
		return Trial{}, fmt.Errorf("claim eval trial: %w", err)
	}
	return out, nil
}

type CompleteTrialInput struct {
	TenantID  string
	ProjectID string
	TrialID   string
	ActorID   string
	Mutation  *MutationSummary
	Contract  *ContractCheckSummary
	InfraErr  string
}

type loadedTrialContext struct {
	trial         Trial
	suite         Suite
	instanceBound bool
	instState     string
}

func (s *Service) loadTrialContext(ctx context.Context, scope store.Scope, tenantID, trialID string, extra func(*sqlc.Queries, Trial) error) (loadedTrialContext, error) {
	var out loadedTrialContext
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		trow, err := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: tenantID, ID: trialID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("eval trial")
			}
			return err
		}
		srow, err := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tenantID, ID: trow.SuiteID})
		if err != nil {
			return err
		}
		out.trial = mapTrialRow(trow)
		out.suite = mapSuiteRow(srow)
		if out.trial.InstanceID != "" {
			out.instanceBound, err = trialInstanceLeaseBound(ctx, q, tenantID, out.trial.InstanceID, out.trial.ID)
			if err != nil {
				return err
			}
			out.instState, err = loadTrialInstanceState(ctx, q, tenantID, out.trial.InstanceID)
			if err != nil {
				return err
			}
		}
		if extra != nil {
			return extra(q, out.trial)
		}
		return nil
	}); err != nil {
		return loadedTrialContext{}, fmt.Errorf("load eval trial %s: %w", trialID, err)
	}
	return out, nil
}

func (s *Service) CompleteTrial(ctx context.Context, in CompleteTrialInput) (Trial, error) {
	scope := store.Scope{TenantID: in.TenantID, UserID: in.ActorID}
	loaded, err := s.loadTrialContext(ctx, scope, in.TenantID, in.TrialID, nil)
	if err != nil {
		return Trial{}, err
	}
	tr, suite, instanceBound, instState := loaded.trial, loaded.suite, loaded.instanceBound, loaded.instState
	if tr.Status != TrialStatusQueued && tr.Status != TrialStatusRunning {
		return Trial{}, errs.New(errs.CodeInvalidState, fmt.Sprintf("eval trial is already terminal (%s)", tr.Status)).
			WithDetails(map[string]any{"status": tr.Status})
	}
	if tr.InstanceID != "" && !instanceBound && strings.TrimSpace(in.InfraErr) == "" {
		in.InfraErr = "instance_binding_unverified"
	}
	if instanceBound && strings.TrimSpace(in.InfraErr) == "" {
		switch domain.InstanceState(instState) {
		case domain.StateFailed:
			in.InfraErr = "trial_sandbox_failed"
		case domain.StatePending, domain.StateProvisioning, domain.StateStarting:
			if len(suite.VerifyRecipe.Command) > 0 {
				return Trial{}, errs.New(errs.CodeInvalidState, "trial sandbox is not running yet").
					WithDetails(map[string]any{"instance_id": tr.InstanceID, "instance_state": instState})
			}
		}
	}

	var verifyRes *oginit.VerifyResult
	if in.InfraErr == "" && s.verifier != nil && instanceBound && len(suite.VerifyRecipe.Command) > 0 {
		vr, verr := s.verifier.RunVerify(ctx, in.TenantID, tr.InstanceID, suite.VerifyRecipe)
		if verr != nil {
			in.InfraErr = verr.Error()
		} else {
			verifyRes = vr
		}
	}

	grader := EvaluateDeterministicGraders(verifyRes, in.Mutation, in.Contract)
	var out Trial
	instanceReleased := false
	err = s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		curRow, err := q.LockEvalTrial(ctx, sqlc.LockEvalTrialParams{TenantID: in.TenantID, ID: in.TrialID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("eval trial")
			}
			return err
		}
		unfinalizedBlock := curRow.Status == TrialStatusBlocked && (len(curRow.GraderResults) == 0 || string(curRow.GraderResults) == "{}")
		if curRow.Status != TrialStatusQueued && curRow.Status != TrialStatusRunning && !unfinalizedBlock {
			return errs.New(errs.CodeInvalidState, fmt.Sprintf("eval trial is already terminal (%s)", curRow.Status)).
				WithDetails(map[string]any{"status": curRow.Status})
		}
		status := TrialStatusPassed
		blockReason := ""
		if curRow.Status == TrialStatusBlocked {
			status = TrialStatusBlocked
			blockReason = curRow.BlockReason
		} else if curRow.EvalApprovalID.Valid && curRow.EvalApprovalID.String != "" {
			binding, berr := q.ResolveEvalTrialGatewayBinding(ctx, sqlc.ResolveEvalTrialGatewayBindingParams{
				TenantID: in.TenantID,
				ID:       in.TrialID,
			})
			if berr != nil || !binding.ApprovalActive.Valid || !binding.ApprovalActive.Bool {
				status = TrialStatusBlocked
				blockReason = domain.EvalBlockReasonApprovalRevoked
				if berr == nil && binding.ApprovalDigest != "" && binding.ApprovalDigest != binding.EvalApprovalDigest {
					blockReason = domain.EvalBlockReasonDigestChanged
				}
			}
		}
		if status != TrialStatusBlocked {
			if strings.TrimSpace(in.InfraErr) != "" {
				status = TrialStatusInfraError
				grader.Passed = false
				grader.FailureReason = strings.TrimSpace(in.InfraErr)
			} else if !grader.Passed {
				status = TrialStatusFailed
			}
		}

		var ledger LedgerSummary
		if instanceBound && curRow.InstanceID.Valid && curRow.InstanceID.String != "" {
			ledger, err = summarizeInstanceLLMLedger(ctx, q, in.TenantID, curRow.InstanceID.String)
			if err != nil {
				return err
			}
		}

		graderJSON, _ := json.Marshal(grader)
		ledgerJSON, _ := json.Marshal(ledger)
		updated, err := q.FinishEvalTrial(ctx, sqlc.FinishEvalTrialParams{
			TenantID:      in.TenantID,
			ID:            in.TrialID,
			Status:        status,
			BlockReason:   blockReason,
			GraderResults: graderJSON,
			LedgerSummary: ledgerJSON,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.New(errs.CodeInvalidState, "eval trial is already terminal")
			}
			return err
		}
		out = mapTrialRow(updated)
		if instanceBound && s.provisioner != nil {
			released, rerr := s.provisioner.ReleaseTrialInstance(ctx, q, tx, in.TenantID, tr.InstanceID, tr.ID)
			if rerr != nil {
				return rerr
			}
			instanceReleased = released
		}
		if out.InstanceID != "" {
			if st, serr := loadTrialInstanceState(ctx, q, in.TenantID, out.InstanceID); serr == nil {
				out.InstanceState = st
			}
		}
		return s.recordAudit(ctx, q, in.TenantID, in.ActorID, "completeEvalTrial", "eval_trial", out.ID, map[string]any{
			"status":            out.Status,
			"block_reason":      out.BlockReason,
			"requests":          out.LedgerSummary.RequestCount,
			"failovers":         out.LedgerSummary.FailoverCount,
			"instance_released": instanceReleased,
		})
	})
	if err != nil {
		return Trial{}, fmt.Errorf("complete eval trial %s: %w", in.TrialID, err)
	}
	ExportTrialTelemetry(s.telemetry, in.ProjectID, out, s.now())
	return out, nil
}

const finishRunIncompleteReason = "run_finished_before_trial_completed"

var (
	finishRunIncompleteGraderJSON, _ = json.Marshal(GraderResults{Passed: false, FailureReason: finishRunIncompleteReason})
	emptyLedgerSummaryJSON, _        = json.Marshal(LedgerSummary{})
	zeroCostLedgerSummaryJSON, _     = json.Marshal(LedgerSummary{TotalCostAmount: "0"})
	emptyLedgerSummaryStr            = string(emptyLedgerSummaryJSON)
	zeroCostLedgerSummaryStr         = string(zeroCostLedgerSummaryJSON)
)

func marshalLedgerSummaryBytes(ledger LedgerSummary, leaseBound bool) []byte {
	if !leaseBound {
		return emptyLedgerSummaryJSON
	}
	if ledger == (LedgerSummary{TotalCostAmount: "0"}) {
		return zeroCostLedgerSummaryJSON
	}
	b, _ := json.Marshal(ledger)
	return b
}

func marshalLedgerSummaryString(ledger LedgerSummary, leaseBound bool) string {
	if !leaseBound {
		return emptyLedgerSummaryStr
	}
	if ledger == (LedgerSummary{TotalCostAmount: "0"}) {
		return zeroCostLedgerSummaryStr
	}
	b, _ := json.Marshal(ledger)
	return string(b)
}

func (s *Service) FinishRun(ctx context.Context, tenantID, runID, actorID string) (Run, error) {
	var out Run
	scope := store.Scope{TenantID: tenantID, UserID: actorID}
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		runRow, err := q.GetEvalRun(ctx, sqlc.GetEvalRunParams{TenantID: tenantID, ID: runID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("eval run")
			}
			return err
		}
		if runRow.Status != RunStatusRunning {
			return errs.New(errs.CodeInvalidState, fmt.Sprintf("eval run is already terminal (%s)", runRow.Status)).
				WithDetails(map[string]any{"status": runRow.Status})
		}
		runModel := mapRunRow(runRow)
		trialRows, err := q.ListEvalTrialsByRun(ctx, sqlc.ListEvalTrialsByRunParams{
			TenantID: tenantID,
			RunID:    runID,
		})
		if err != nil {
			return err
		}
		trials := make([]Trial, len(trialRows))
		var openIndices []int
		for i, r := range trialRows {
			tr := mapTrialRow(r)
			trials[i] = tr
			if tr.Status == TrialStatusQueued || tr.Status == TrialStatusRunning {
				openIndices = append(openIndices, i)
			}
		}
		reconciledTrials, releasedInstances, err := s.reconcileOpenRunTrials(ctx, q, tx, tenantID, trials, openIndices)
		if err != nil {
			return err
		}
		allBlocked := len(trials) > 0
		anyBlocked := false
		for i := range trials {
			if trials[i].Status == TrialStatusBlocked {
				anyBlocked = true
			} else {
				allBlocked = false
			}
		}
		summary := CompareTrialArms(runModel.VerdictMode, runModel.Arms, trials)
		status := RunStatusCompleted
		if allBlocked && anyBlocked {
			status = RunStatusBlocked
		}
		summaryJSON, _ := json.Marshal(summary)
		row, err := q.FinishEvalRun(ctx, sqlc.FinishEvalRunParams{
			TenantID: tenantID,
			ID:       runID,
			Status:   status,
			Summary:  summaryJSON,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.New(errs.CodeInvalidState, "eval run is already terminal")
			}
			return err
		}
		out = mapRunRow(row)
		return s.recordAudit(ctx, q, tenantID, actorID, "finishEvalRun", "eval_run", out.ID, map[string]any{
			"status":             out.Status,
			"verdict_mode":       out.VerdictMode,
			"arms":               len(summary.Arms),
			"reconciled_trials":  reconciledTrials,
			"released_instances": releasedInstances,
		})
	})
	if err != nil {
		return Run{}, fmt.Errorf("finish eval run %s: %w", runID, err)
	}
	return out, nil
}

type TrialInstanceRelease struct {
	InstanceID string
	TrialID    string
}

type TrialInstanceBatchProvisioner interface {
	ReleaseTrialInstances(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID string, items []TrialInstanceRelease) (released int, err error)
}

func (s *Service) reconcileOpenRunTrials(
	ctx context.Context,
	q *sqlc.Queries,
	tx pgx.Tx,
	tenantID string,
	trials []Trial,
	openIndices []int,
) (int, int, error) {
	if len(openIndices) == 0 {
		return 0, 0, nil
	}
	if len(openIndices) == 1 {
		return s.reconcileSingleOpenRunTrial(ctx, q, tx, tenantID, trials, openIndices[0])
	}
	leaseBound, boundInstIDs, err := trialInstancesLeaseBoundBatch(ctx, q, tenantID, trials, openIndices)
	if err != nil {
		return 0, 0, err
	}
	ledgerByInst, err := summarizeInstanceLLMLedgersBatch(ctx, q, tenantID, boundInstIDs)
	if err != nil {
		return 0, 0, err
	}
	trialIDs := make([]string, len(openIndices))
	ledgerSummaries := make([]string, len(openIndices))
	for pos, idx := range openIndices {
		tr := trials[idx]
		trialIDs[pos] = tr.ID
		var ledger LedgerSummary
		if leaseBound[pos] {
			ledger = ledgerByInst[tr.InstanceID]
		}
		ledgerSummaries[pos] = marshalLedgerSummaryString(ledger, leaseBound[pos])
	}
	updatedRows, err := q.FinishEvalTrialsBatch(ctx, sqlc.FinishEvalTrialsBatchParams{
		TenantID:        tenantID,
		Ids:             trialIDs,
		LedgerSummaries: ledgerSummaries,
		Status:          TrialStatusInfraError,
		BlockReason:     finishRunIncompleteReason,
		GraderResults:   finishRunIncompleteGraderJSON,
	})
	if err != nil {
		return 0, 0, err
	}
	updatedByID := make(map[string]sqlc.EvalTrial, len(updatedRows))
	for _, row := range updatedRows {
		updatedByID[row.ID] = row
	}
	var fetchedByID map[string]sqlc.EvalTrial
	if len(updatedByID) < len(openIndices) {
		missingIDs := make([]string, 0, len(openIndices)-len(updatedByID))
		for _, idx := range openIndices {
			id := trials[idx].ID
			if _, ok := updatedByID[id]; !ok {
				missingIDs = append(missingIDs, id)
			}
		}
		if len(missingIDs) == 1 {
			latest, lerr := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: tenantID, ID: missingIDs[0]})
			if lerr != nil {
				return 0, 0, lerr
			}
			fetchedByID = map[string]sqlc.EvalTrial{latest.ID: latest}
		} else {
			latestRows, lerr := q.GetEvalTrialsByIDs(ctx, sqlc.GetEvalTrialsByIDsParams{TenantID: tenantID, Ids: missingIDs})
			if lerr != nil {
				return 0, 0, lerr
			}
			fetchedByID = make(map[string]sqlc.EvalTrial, len(latestRows))
			for _, row := range latestRows {
				fetchedByID[row.ID] = row
			}
			if len(fetchedByID) < len(missingIDs) {
				return 0, 0, pgx.ErrNoRows
			}
		}
	}
	reconciledTrials := 0
	var toRelease []TrialInstanceRelease
	for pos, idx := range openIndices {
		id := trials[idx].ID
		if updated, ok := updatedByID[id]; ok {
			tr := mapTrialRow(updated)
			trials[idx] = tr
			reconciledTrials++
			if leaseBound[pos] && s.provisioner != nil {
				toRelease = append(toRelease, TrialInstanceRelease{
					InstanceID: tr.InstanceID,
					TrialID:    tr.ID,
				})
			}
			continue
		}
		latest, ok := fetchedByID[id]
		if !ok {
			return 0, 0, pgx.ErrNoRows
		}
		trials[idx] = mapTrialRow(latest)
	}
	releasedInstances := 0
	if len(toRelease) > 0 && s.provisioner != nil {
		if batcher, ok := s.provisioner.(TrialInstanceBatchProvisioner); ok {
			rel, rerr := batcher.ReleaseTrialInstances(ctx, q, tx, tenantID, toRelease)
			if rerr != nil {
				return 0, 0, rerr
			}
			releasedInstances = rel
		} else {
			for _, item := range toRelease {
				rel, rerr := s.provisioner.ReleaseTrialInstance(ctx, q, tx, tenantID, item.InstanceID, item.TrialID)
				if rerr != nil {
					return 0, 0, rerr
				}
				if rel {
					releasedInstances++
				}
			}
		}
	}
	return reconciledTrials, releasedInstances, nil
}

func (s *Service) reconcileSingleOpenRunTrial(
	ctx context.Context,
	q *sqlc.Queries,
	tx pgx.Tx,
	tenantID string,
	trials []Trial,
	idx int,
) (int, int, error) {
	tr := trials[idx]
	var (
		ledger     LedgerSummary
		leaseBound bool
		err        error
	)
	if tr.InstanceID != "" {
		leaseBound, err = trialInstanceLeaseBound(ctx, q, tenantID, tr.InstanceID, tr.ID)
		if err != nil {
			return 0, 0, err
		}
		if leaseBound {
			ledger, err = summarizeInstanceLLMLedger(ctx, q, tenantID, tr.InstanceID)
			if err != nil {
				return 0, 0, err
			}
		}
	}
	updated, uerr := q.FinishEvalTrial(ctx, sqlc.FinishEvalTrialParams{
		TenantID:      tenantID,
		ID:            tr.ID,
		Status:        TrialStatusInfraError,
		BlockReason:   finishRunIncompleteReason,
		GraderResults: finishRunIncompleteGraderJSON,
		LedgerSummary: marshalLedgerSummaryBytes(ledger, leaseBound),
	})
	if uerr != nil {
		if errors.Is(uerr, pgx.ErrNoRows) {
			if latest, lerr := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: tenantID, ID: tr.ID}); lerr == nil {
				trials[idx] = mapTrialRow(latest)
				return 0, 0, nil
			}
		}
		return 0, 0, uerr
	}
	tr = mapTrialRow(updated)
	trials[idx] = tr
	releasedInstances := 0
	if leaseBound && s.provisioner != nil {
		rel, rerr := s.provisioner.ReleaseTrialInstance(ctx, q, tx, tenantID, tr.InstanceID, tr.ID)
		if rerr != nil {
			return 0, 0, rerr
		}
		if rel {
			releasedInstances = 1
		}
	}
	return 1, releasedInstances, nil
}

func summarizeInstanceLLMLedgersBatch(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID string,
	instanceIDs []string,
) (map[string]LedgerSummary, error) {
	if len(instanceIDs) == 0 {
		return nil, nil
	}
	out := make(map[string]LedgerSummary, len(instanceIDs))
	for _, instID := range instanceIDs {
		out[instID] = LedgerSummary{TotalCostAmount: "0"}
	}
	events, err := q.SummarizeInstanceLLMLedgerForEvalBatch(ctx, sqlc.SummarizeInstanceLLMLedgerForEvalBatchParams{
		TenantID:    tenantID,
		InstanceIds: instanceIDs,
	})
	if err != nil {
		return nil, err
	}
	for _, ev := range events {
		s := out[ev.InstanceID]
		s.RequestCount = ev.RequestCount
		s.ErrorCount = ev.ErrorCount
		s.InputTokens = ev.InputTokens
		s.OutputTokens = ev.OutputTokens
		s.CacheReadTokens = ev.CacheReadTokens
		s.CacheWriteToken = ev.CacheWriteTokens
		s.ReasoningTokens = ev.ReasoningTokens
		s.TotalLatencyMS = ev.TotalLatencyMs
		s.TotalCostAmount = ev.TotalCostAmount
		out[ev.InstanceID] = s
	}
	attempts, err := q.SummarizeInstanceLLMAttemptsForEvalBatch(ctx, sqlc.SummarizeInstanceLLMAttemptsForEvalBatchParams{
		TenantID:    tenantID,
		InstanceIds: instanceIDs,
	})
	if err != nil {
		return nil, err
	}
	for _, att := range attempts {
		s := out[att.InstanceID]
		s.AttemptCount = att.AttemptCount
		s.FailoverCount = att.FailoverCount
		out[att.InstanceID] = s
	}
	return out, nil
}

func summarizeInstanceLLMLedger(ctx context.Context, q *sqlc.Queries, tenantID, instanceID string) (LedgerSummary, error) {
	ev, err := q.SummarizeInstanceLLMLedgerForEval(ctx, sqlc.SummarizeInstanceLLMLedgerForEvalParams{
		TenantID:   tenantID,
		InstanceID: instanceID,
	})
	if err != nil {
		return LedgerSummary{}, err
	}
	att, err := q.SummarizeInstanceLLMAttemptsForEval(ctx, sqlc.SummarizeInstanceLLMAttemptsForEvalParams{
		TenantID:   tenantID,
		InstanceID: instanceID,
	})
	if err != nil {
		return LedgerSummary{}, err
	}
	return LedgerSummary{
		RequestCount:    ev.RequestCount,
		AttemptCount:    att.AttemptCount,
		FailoverCount:   att.FailoverCount,
		ErrorCount:      ev.ErrorCount,
		InputTokens:     ev.InputTokens,
		OutputTokens:    ev.OutputTokens,
		CacheReadTokens: ev.CacheReadTokens,
		CacheWriteToken: ev.CacheWriteTokens,
		ReasoningTokens: ev.ReasoningTokens,
		TotalLatencyMS:  ev.TotalLatencyMs,
		TotalCostAmount: ev.TotalCostAmount,
	}, nil
}

func (s *Service) recordAudit(ctx context.Context, q *sqlc.Queries, tenantID, actorID, action, resType, resID string, params map[string]any) error {
	if s.audit == nil {
		return nil
	}
	actorType := audit.ActorUser
	if strings.TrimSpace(actorID) == "" {
		actorType = audit.ActorSystem
		actorID = "agent-eval"
	}
	return s.audit.Record(ctx, q, audit.Entry{
		TenantID:     tenantID,
		ActorType:    actorType,
		ActorID:      actorID,
		Action:       action,
		ResourceType: resType,
		ResourceID:   resID,
		Params:       params,
	})
}

func mapSuiteRow(r sqlc.EvalSuite) Suite {
	out := Suite{
		ID:             r.ID,
		TenantID:       r.TenantID,
		ProjectID:      r.ProjectID,
		Name:           r.Name,
		Description:    r.Description,
		SeedKind:       r.SeedKind,
		SeedRef:        r.SeedRef,
		SeedDigest:     r.SeedDigest,
		CaptureEnabled: r.CaptureEnabled,
		CaptureEpoch:   r.CaptureEpoch,
		CreatedBy:      r.CreatedBy,
		CreatedAt:      r.CreatedAt.Time.UTC(),
		UpdatedAt:      r.UpdatedAt.Time.UTC(),
	}
	if len(r.VerifyRecipe) > 0 {
		_ = json.Unmarshal(r.VerifyRecipe, &out.VerifyRecipe)
	}
	return out
}

func mapRunRow(r sqlc.EvalRun) Run {
	out := Run{
		ID:          r.ID,
		TenantID:    r.TenantID,
		SuiteID:     r.SuiteID,
		RunKind:     r.RunKind,
		VerdictMode: r.VerdictMode,
		Status:      r.Status,
		CreatedBy:   r.CreatedBy,
		CreatedAt:   r.CreatedAt.Time.UTC(),
		UpdatedAt:   r.UpdatedAt.Time.UTC(),
	}
	if r.StartedAt.Valid {
		t := r.StartedAt.Time.UTC()
		out.StartedAt = &t
	}
	if r.FinishedAt.Valid {
		t := r.FinishedAt.Time.UTC()
		out.FinishedAt = &t
	}
	if len(r.Arms) > 0 {
		_ = json.Unmarshal(r.Arms, &out.Arms)
	}
	if len(r.Summary) > 0 {
		_ = json.Unmarshal(r.Summary, &out.Summary)
	}
	return out
}

func mapTrialRow(r sqlc.EvalTrial) Trial {
	out := Trial{
		ID:                 r.ID,
		TenantID:           r.TenantID,
		RunID:              r.RunID,
		SuiteID:            r.SuiteID,
		RunKind:            r.RunKind,
		ArmKey:             r.ArmKey,
		TargetID:           r.TargetID,
		RouteGroupID:       r.RouteGroupID,
		RequestedModel:     r.RequestedModel,
		AgentVersion:       r.AgentVersion,
		InstanceID:         r.InstanceID.String,
		SeedStatus:         r.SeedStatus,
		SeedDigestObserved: r.SeedDigestObserved,
		DriveState:         r.DriveState,
		DriveAttempts:      r.DriveAttempts,
		DriveLastError:     r.DriveLastError,
		EvalApprovalID:     r.EvalApprovalID.String,
		EvalApprovalDigest: r.EvalApprovalDigest,
		MaxConcurrency:     r.MaxConcurrency,
		Status:             r.Status,
		BlockReason:        r.BlockReason,
		CreatedAt:          r.CreatedAt.Time.UTC(),
		UpdatedAt:          r.UpdatedAt.Time.UTC(),
	}
	if r.StartedAt.Valid {
		t := r.StartedAt.Time.UTC()
		out.StartedAt = &t
	}
	if r.FinishedAt.Valid {
		t := r.FinishedAt.Time.UTC()
		out.FinishedAt = &t
	}
	if len(r.GraderResults) > 0 {
		_ = json.Unmarshal(r.GraderResults, &out.GraderResults)
	}
	if len(r.LedgerSummary) > 0 {
		_ = json.Unmarshal(r.LedgerSummary, &out.LedgerSummary)
	}
	return out
}

func armMismatch(req, declared ArmSpec) string {
	for _, f := range []struct{ name, req, declared string }{
		{"route_group_id", req.RouteGroupID, declared.RouteGroupID},
		{"plugin_id", req.PluginID, declared.PluginID},
		{"requested_model", req.RequestedModel, declared.RequestedModel},
		{"agent_version", req.AgentVersion, declared.AgentVersion},
	} {
		if v := strings.TrimSpace(f.req); v != "" && v != strings.TrimSpace(f.declared) {
			return f.name
		}
	}
	return ""
}
