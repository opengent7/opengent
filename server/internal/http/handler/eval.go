package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

func (a *API) requireEvals() error {
	if a.Evals == nil {
		return errs.New(errs.CodeUnavailable, "agent eval service is not configured")
	}
	return nil
}

func (a *API) ListEvalSuites(ctx context.Context, req gen.ListEvalSuitesRequestObject) (gen.ListEvalSuitesResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	items, err := a.Evals.TenantListSuites(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	return gen.ListEvalSuites200JSONResponse{Items: mapSlice(items, evalSuiteDTO)}, nil
}

func (a *API) CreateEvalSuite(ctx context.Context, req gen.CreateEvalSuiteRequestObject) (gen.CreateEvalSuiteResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	s, err := requireBody(req.Body, func(b *gen.CreateEvalSuiteRequest) (eval.Suite, error) {
		in := eval.CreateSuiteInput{
			ProjectID:    b.ProjectId,
			Name:         b.Name,
			Description:  deref(b.Description),
			SeedKind:     enumStr(b.SeedKind),
			SeedRef:      deref(b.SeedRef),
			SeedDigest:   deref(b.SeedDigest),
			VerifyRecipe: evalVerifyRecipeFromDTO(b.VerifyRecipe),
		}
		return a.Evals.TenantCreateSuite(ctx, in)
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateEvalSuite201JSONResponse(evalSuiteDTO(s)), nil
}

func (a *API) GetEvalSuite(ctx context.Context, req gen.GetEvalSuiteRequestObject) (gen.GetEvalSuiteResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	s, err := a.Evals.TenantGetSuite(ctx, req.Suite)
	if err != nil {
		return nil, err
	}
	return gen.GetEvalSuite200JSONResponse(evalSuiteDTO(s)), nil
}

func (a *API) SetEvalSuiteCapture(ctx context.Context, req gen.SetEvalSuiteCaptureRequestObject) (gen.SetEvalSuiteCaptureResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errInvalidBody
	}
	s, purged, err := a.Evals.TenantSetSuiteCapture(ctx, req.Suite, req.Body.CaptureEnabled)
	if err != nil {
		return nil, err
	}
	return gen.SetEvalSuiteCapture200JSONResponse{
		Suite:             evalSuiteDTO(s),
		PurgedPayloadRows: purged,
	}, nil
}

func (a *API) ListEvalRuns(ctx context.Context, req gen.ListEvalRunsRequestObject) (gen.ListEvalRunsResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	items, err := a.Evals.TenantListRuns(ctx, req.Suite)
	if err != nil {
		return nil, err
	}
	return gen.ListEvalRuns200JSONResponse{Items: mapSlice(items, evalRunDTO)}, nil
}

func (a *API) StartEvalRun(ctx context.Context, req gen.StartEvalRunRequestObject) (gen.StartEvalRunResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	run, err := requireBody(req.Body, func(b *gen.StartEvalRunRequest) (eval.Run, error) {
		return a.Evals.TenantStartRun(ctx, eval.StartRunInput{
			SuiteID:     req.Suite,
			VerdictMode: enumStr(b.VerdictMode),
			Arms:        mapSlice(b.Arms, evalArmFromDTO),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.StartEvalRun201JSONResponse(evalRunDTO(run)), nil
}

func (a *API) GetEvalRun(ctx context.Context, req gen.GetEvalRunRequestObject) (gen.GetEvalRunResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	detail, err := a.Evals.TenantGetRun(ctx, req.Run)
	if err != nil {
		return nil, err
	}
	return gen.GetEvalRun200JSONResponse{
		Run:    evalRunDTO(detail.Run),
		Trials: mapSlice(detail.Trials, evalTrialDTO),
	}, nil
}

func (a *API) FinishEvalRun(ctx context.Context, req gen.FinishEvalRunRequestObject) (gen.FinishEvalRunResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	run, err := a.Evals.TenantFinishRun(ctx, req.Run)
	if err != nil {
		return nil, err
	}
	return gen.FinishEvalRun200JSONResponse(evalRunDTO(run)), nil
}

func (a *API) ClaimEvalTrial(ctx context.Context, req gen.ClaimEvalTrialRequestObject) (gen.ClaimEvalTrialResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	tr, err := requireBody(req.Body, func(b *gen.ClaimEvalTrialRequest) (eval.Trial, error) {
		in := eval.ClaimTrialInput{
			TargetID:       b.TargetId,
			InstanceClass:  deref(b.InstanceClass),
			EvalApprovalID: deref(b.EvalApprovalId),
			Arm:            evalArmFromDTO(b.Arm),
			AutoDrive:      deref(b.AutoDrive),
			AgentDriver:    enumStr(b.AgentDriver),
			MaxTurns:       deref(b.MaxTurns),
			TaskPrompt:     deref(b.TaskPrompt),
			AutoComplete:   b.AutoComplete,
		}
		if b.TaskRecipe != nil {
			r := evalVerifyRecipeFromDTO(b.TaskRecipe)
			in.TaskRecipe = &r
		}
		return a.Evals.TenantClaimTrial(ctx, req.Run, in)
	})
	if err != nil {
		return nil, err
	}
	return gen.ClaimEvalTrial201JSONResponse(evalTrialDTO(tr)), nil
}

func (a *API) GetEvalTrial(ctx context.Context, req gen.GetEvalTrialRequestObject) (gen.GetEvalTrialResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	tr, err := a.Evals.TenantGetTrial(ctx, req.Trial)
	if err != nil {
		return nil, err
	}
	return gen.GetEvalTrial200JSONResponse(evalTrialDTO(tr)), nil
}

func (a *API) DriveEvalTrial(ctx context.Context, req gen.DriveEvalTrialRequestObject) (gen.DriveEvalTrialResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	var in eval.DriveTrialInput
	if req.Body != nil {
		in.Async = deref(req.Body.Async)
		in.AgentDriver = enumStr(req.Body.AgentDriver)
		in.MaxTurns = deref(req.Body.MaxTurns)
		in.TaskPrompt = deref(req.Body.TaskPrompt)
		in.AutoComplete = req.Body.AutoComplete
		if req.Body.TaskRecipe != nil {
			r := evalVerifyRecipeFromDTO(req.Body.TaskRecipe)
			in.TaskRecipe = &r
		}
	}
	tr, err := a.Evals.TenantDriveTrial(ctx, req.Trial, in)
	if err != nil {
		return nil, err
	}
	return gen.DriveEvalTrial200JSONResponse(evalTrialDTO(tr)), nil
}

func (a *API) CompleteEvalTrial(ctx context.Context, req gen.CompleteEvalTrialRequestObject) (gen.CompleteEvalTrialResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	var in eval.CompleteTrialInput
	if req.Body != nil {
		in.InfraErr = deref(req.Body.InfraError)
		if req.Body.Mutation != nil {
			in.Mutation = &eval.MutationSummary{
				MutantsTotal:  req.Body.Mutation.MutantsTotal,
				MutantsKilled: req.Body.Mutation.MutantsKilled,
				Skipped:       deref(req.Body.Mutation.Skipped),
			}
		}
		if req.Body.Contract != nil {
			in.Contract = &eval.ContractCheckSummary{
				ChecksTotal:  req.Body.Contract.ChecksTotal,
				ChecksPassed: req.Body.Contract.ChecksPassed,
				ChecksFailed: req.Body.Contract.ChecksFailed,
			}
		}
	}
	tr, err := a.Evals.TenantCompleteTrial(ctx, req.Trial, in)
	if err != nil {
		return nil, err
	}
	return gen.CompleteEvalTrial200JSONResponse(evalTrialDTO(tr)), nil
}

func (a *API) ListEvalTrialPayloads(ctx context.Context, req gen.ListEvalTrialPayloadsRequestObject) (gen.ListEvalTrialPayloadsResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	items, err := a.Evals.TenantReadTrialPayloads(ctx, req.Trial)
	if err != nil {
		return nil, err
	}
	return gen.ListEvalTrialPayloads200JSONResponse{Items: mapSlice(items, evalPayloadDTO)}, nil
}

func (a *API) ListEvalRecordedFixtures(ctx context.Context, req gen.ListEvalRecordedFixturesRequestObject) (gen.ListEvalRecordedFixturesResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	items, err := a.Evals.TenantListRecordedFixtures(ctx, req.Suite)
	if err != nil {
		return nil, err
	}
	return gen.ListEvalRecordedFixtures200JSONResponse{Items: mapSlice(items, evalFixtureDTO)}, nil
}

func (a *API) CreateEvalRecordedFixture(ctx context.Context, req gen.CreateEvalRecordedFixtureRequestObject) (gen.CreateEvalRecordedFixtureResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	f, err := requireBody(req.Body, func(b *gen.CreateEvalRecordedFixtureRequest) (eval.RecordedFixture, error) {
		return a.Evals.TenantCreateRecordedFixture(ctx, req.Suite, eval.CreateRecordedFixtureInput{
			SourceTrialID: b.SourceTrialId,
			SourceKind:    deref(b.SourceKind),
			Name:          b.Name,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateEvalRecordedFixture201JSONResponse(evalFixtureDTO(f)), nil
}

func (a *API) ApproveEvalRecordedFixture(ctx context.Context, req gen.ApproveEvalRecordedFixtureRequestObject) (gen.ApproveEvalRecordedFixtureResponseObject, error) {
	if err := a.requireEvals(); err != nil {
		return nil, err
	}
	f, err := a.Evals.TenantApproveRecordedFixture(ctx, req.Fixture)
	if err != nil {
		return nil, err
	}
	return gen.ApproveEvalRecordedFixture200JSONResponse(evalFixtureDTO(f)), nil
}

func evalVerifyRecipeFromDTO(in *gen.EvalVerifyRecipe) oginit.VerifyRequest {
	if in == nil {
		return oginit.VerifyRequest{}
	}
	return oginit.VerifyRequest{
		RecipeID:       deref(in.RecipeId),
		Workdir:        deref(in.Workdir),
		Command:        deref(in.Command),
		TimeoutSeconds: deref(in.TimeoutSeconds),
		MaxMemoryMB:    deref(in.MaxMemoryMb),
		EgressProfile:  enumStr(in.EgressProfile),
	}
}

func evalVerifyRecipeDTO(in oginit.VerifyRequest) gen.EvalVerifyRecipe {
	return gen.EvalVerifyRecipe{
		RecipeId:       optStr(in.RecipeID),
		Workdir:        optStr(in.Workdir),
		Command:        optSlice(in.Command),
		TimeoutSeconds: optPos(in.TimeoutSeconds),
		MaxMemoryMb:    optPos(in.MaxMemoryMB),
		EgressProfile:  optEnum[gen.EvalVerifyRecipeEgressProfile](in.EgressProfile),
	}
}

func evalSuiteDTO(s eval.Suite) gen.EvalSuite {
	return gen.EvalSuite{
		Id:             s.ID,
		TenantId:       s.TenantID,
		ProjectId:      s.ProjectID,
		Name:           s.Name,
		Description:    s.Description,
		SeedKind:       gen.EvalSuiteSeedKind(s.SeedKind),
		SeedRef:        s.SeedRef,
		SeedDigest:     s.SeedDigest,
		VerifyRecipe:   evalVerifyRecipeDTO(s.VerifyRecipe),
		CaptureEnabled: s.CaptureEnabled,
		CaptureEpoch:   s.CaptureEpoch,
		CreatedBy:      s.CreatedBy,
		CreatedAt:      s.CreatedAt.UTC(),
		UpdatedAt:      s.UpdatedAt.UTC(),
	}
}

func evalArmFromDTO(a gen.EvalArmSpec) eval.ArmSpec {
	var agentVersions map[string]string
	if a.AgentVersions != nil && len(*a.AgentVersions) > 0 {
		agentVersions = make(map[string]string, len(*a.AgentVersions))
		for k, v := range *a.AgentVersions {
			agentVersions[k] = v
		}
	}
	return eval.ArmSpec{
		ArmKey:          a.ArmKey,
		RouteGroupID:    a.RouteGroupId,
		RequestedModel:  deref(a.RequestedModel),
		AgentVersion:    deref(a.AgentVersion),
		AgentVersions:   agentVersions,
		PluginID:        deref(a.PluginId),
		EvalApprovalID:  deref(a.EvalApprovalId),
		MaxConcurrency:  deref(a.MaxConcurrency),
		ShadowDuplicate: deref(a.ShadowDuplicate),
	}
}

func evalArmDTO(a eval.ArmSpec) gen.EvalArmSpec {
	var agentVersions *map[string]string
	if len(a.AgentVersions) > 0 {
		cp := make(map[string]string, len(a.AgentVersions))
		for k, v := range a.AgentVersions {
			cp[k] = v
		}
		agentVersions = &cp
	}
	return gen.EvalArmSpec{
		ArmKey:          a.ArmKey,
		RouteGroupId:    a.RouteGroupID,
		RequestedModel:  optStr(a.RequestedModel),
		AgentVersion:    optStr(a.AgentVersion),
		AgentVersions:   agentVersions,
		PluginId:        optStr(a.PluginID),
		EvalApprovalId:  optStr(a.EvalApprovalID),
		MaxConcurrency:  optPos(a.MaxConcurrency),
		ShadowDuplicate: optBool(a.ShadowDuplicate),
	}
}

func evalRunDTO(r eval.Run) gen.EvalRun {
	arms := make([]gen.EvalArmComparison, 0, len(r.Summary.Arms))
	for _, a := range r.Summary.Arms {
		arms = append(arms, gen.EvalArmComparison{
			ArmKey:           a.ArmKey,
			RouteGroupId:     a.RouteGroupID,
			AgentVersion:     optStr(a.AgentVersion),
			TrialsTotal:      a.TrialsTotal,
			TrialsPassed:     a.TrialsPassed,
			TrialsFailed:     a.TrialsFailed,
			TrialsBlocked:    a.TrialsBlocked,
			TrialsInfraError: a.TrialsInfraErr,
			PassRate:         a.PassRate,
			TotalTokens:      a.TotalTokens,
			TotalFailovers:   a.TotalFailovers,
			AvgLatencyMs:     a.AvgLatencyMS,
			TotalCostAmount:  a.TotalCostAmount,
		})
	}
	verdict := r.Summary.VerdictMode
	if verdict == "" {
		verdict = r.VerdictMode
	}
	fleetStatus := r.Summary.FleetScalingStatus
	if fleetStatus == "" {
		fleetStatus = "not_run_pending_prd_18_2"
	}
	return gen.EvalRun{
		Id:          r.ID,
		TenantId:    r.TenantID,
		SuiteId:     r.SuiteID,
		RunKind:     r.RunKind,
		VerdictMode: gen.EvalRunVerdictMode(r.VerdictMode),
		Status:      r.Status,
		Arms:        mapSlice(r.Arms, evalArmDTO),
		Summary: gen.EvalRunSummary{
			VerdictMode:         verdict,
			ShadowTrafficDenied: true,
			FleetScalingStatus:  fleetStatus,
			Arms:                arms,
		},
		CreatedBy:  r.CreatedBy,
		StartedAt:  optUTC(r.StartedAt),
		FinishedAt: optUTC(r.FinishedAt),
		CreatedAt:  r.CreatedAt.UTC(),
		UpdatedAt:  r.UpdatedAt.UTC(),
	}
}

func evalTrialDTO(tr eval.Trial) gen.EvalTrial {
	gr := gen.EvalGraderResults{
		Passed:        tr.GraderResults.Passed,
		FailureReason: optStr(tr.GraderResults.FailureReason),
	}
	if tr.GraderResults.Verify != nil {
		v := tr.GraderResults.Verify
		gr.Verify = &gen.EvalVerifyResult{
			RecipeId:      v.RecipeID,
			RecipeDigest:  v.RecipeDigest,
			ExitCode:      v.ExitCode,
			DurationMs:    v.DurationMS,
			PassedCount:   v.PassedCount,
			FailedCount:   v.FailedCount,
			SkippedCount:  v.SkippedCount,
			TimedOut:      optBool(v.TimedOut),
			EgressProfile: v.EgressProfile,
			LogPath:       v.LogPath,
			LogTruncated:  optBool(v.LogTruncated),
		}
	}
	if tr.GraderResults.Mutation != nil {
		m := tr.GraderResults.Mutation
		gr.Mutation = &gen.EvalMutationSummary{
			MutantsTotal:  m.MutantsTotal,
			MutantsKilled: m.MutantsKilled,
			Skipped:       optBool(m.Skipped),
		}
	}
	if tr.GraderResults.Contract != nil {
		c := tr.GraderResults.Contract
		gr.Contract = &gen.EvalContractCheckSummary{
			ChecksTotal:  c.ChecksTotal,
			ChecksPassed: c.ChecksPassed,
			ChecksFailed: c.ChecksFailed,
		}
	}
	cost := tr.LedgerSummary.TotalCostAmount
	if cost == "" {
		cost = "0"
	}
	return gen.EvalTrial{
		Id:                 tr.ID,
		TenantId:           tr.TenantID,
		RunId:              tr.RunID,
		SuiteId:            tr.SuiteID,
		RunKind:            tr.RunKind,
		ArmKey:             tr.ArmKey,
		TargetId:           tr.TargetID,
		RouteGroupId:       tr.RouteGroupID,
		RequestedModel:     optStr(tr.RequestedModel),
		AgentVersion:       tr.AgentVersion,
		InstanceId:         optStr(tr.InstanceID),
		InstanceState:      optStr(tr.InstanceState),
		SeedStatus:         optStr(tr.SeedStatus),
		SeedDigestObserved: optStr(tr.SeedDigestObserved),
		DriveState:         optStr(tr.DriveState),
		DriveAttempts:      optPos(tr.DriveAttempts),
		DriveLastError:     optStr(tr.DriveLastError),
		EvalApprovalId:     optStr(tr.EvalApprovalID),
		EvalApprovalDigest: optStr(tr.EvalApprovalDigest),
		MaxConcurrency:     tr.MaxConcurrency,
		Status:             tr.Status,
		BlockReason:        optStr(tr.BlockReason),
		GraderResults:      gr,
		LedgerSummary: gen.EvalLedgerSummary{
			RequestCount:     tr.LedgerSummary.RequestCount,
			AttemptCount:     tr.LedgerSummary.AttemptCount,
			FailoverCount:    tr.LedgerSummary.FailoverCount,
			ErrorCount:       tr.LedgerSummary.ErrorCount,
			InputTokens:      tr.LedgerSummary.InputTokens,
			OutputTokens:     tr.LedgerSummary.OutputTokens,
			CacheReadTokens:  tr.LedgerSummary.CacheReadTokens,
			CacheWriteTokens: tr.LedgerSummary.CacheWriteToken,
			ReasoningTokens:  tr.LedgerSummary.ReasoningTokens,
			TotalLatencyMs:   tr.LedgerSummary.TotalLatencyMS,
			TotalCostAmount:  cost,
		},
		StartedAt:  optUTC(tr.StartedAt),
		FinishedAt: optUTC(tr.FinishedAt),
		CreatedAt:  tr.CreatedAt.UTC(),
		UpdatedAt:  tr.UpdatedAt.UTC(),
	}
}

func evalPayloadDTO(p eval.TrialPayloadView) gen.EvalTrialPayload {
	return gen.EvalTrialPayload{
		Id:             p.ID,
		TrialId:        p.TrialID,
		RequestId:      p.RequestID,
		RequestBody:    p.RequestBody,
		ResponseBody:   p.ResponseBody,
		JudgeRationale: optStr(p.JudgeRationale),
		JudgeScore:     p.JudgeScore,
		Truncated:      p.Truncated,
		OccurredAt:     p.OccurredAt.UTC(),
		ExpiresAt:      p.ExpiresAt.UTC(),
	}
}

func evalFixtureDTO(f eval.RecordedFixture) gen.EvalRecordedFixture {
	findings := make([]gen.EvalSecretScanFinding, 0, len(f.SecretScanFindings))
	for _, fd := range f.SecretScanFindings {
		findings = append(findings, gen.EvalSecretScanFinding{
			Rule:      fd.Rule,
			TurnIndex: fd.TurnIndex,
			Field:     fd.Field,
		})
	}
	return gen.EvalRecordedFixture{
		Id:                 f.ID,
		TenantId:           f.TenantID,
		SuiteId:            f.SuiteID,
		SourceTrialId:      f.SourceTrialID,
		SourceKind:         f.SourceKind,
		Name:               f.Name,
		SecretScanStatus:   gen.EvalRecordedFixtureSecretScanStatus(f.SecretScanStatus),
		SecretScanFindings: findings,
		ApprovedBy:         optStr(f.ApprovedBy),
		ApprovedAt:         optUTC(f.ApprovedAt),
		FixtureDigest:      optStr(f.FixtureDigest),
		CreatedBy:          f.CreatedBy,
		CreatedAt:          f.CreatedAt.UTC(),
		UpdatedAt:          f.UpdatedAt.UTC(),
	}
}
