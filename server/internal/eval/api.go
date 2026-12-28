package eval

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type RunDetail struct {
	Run    Run     `json:"run"`
	Trials []Trial `json:"trials"`
}

func PruneExpiredPayloads(ctx context.Context, st Store, now time.Time) (int64, error) {
	if st == nil {
		return 0, nil
	}
	var deleted int64
	err := st.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var qerr error
		deleted, qerr = q.DeleteExpiredEvalTrialPayloads(ctx, pgtype.Timestamptz{Time: now.UTC(), Valid: true})
		return qerr
	})
	if err != nil {
		return 0, fmt.Errorf("prune expired eval trial payloads: %w", err)
	}
	return deleted, nil
}

func (s *Service) TenantListSuites(ctx context.Context, projectID string) ([]Suite, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return nil, err
	}
	trimmedProjectID := strings.TrimSpace(projectID)
	var rows []sqlc.EvalSuite
	err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tid, UserID: uid, ReadOnly: true},
		func(q *sqlc.Queries) error {
			res, qerr := q.ListEvalSuites(ctx, sqlc.ListEvalSuitesParams{
				TenantID:  tid,
				ProjectID: trimmedProjectID,
			})
			if qerr != nil {
				return qerr
			}
			rows = res
			return nil
		},
	)
	if err != nil {
		return nil, fmt.Errorf("list eval suites: %w", err)
	}
	out := make([]Suite, 0, len(rows))
	for _, r := range rows {
		out = append(out, mapSuiteRow(r))
	}
	return out, nil
}

func (s *Service) TenantCreateSuite(ctx context.Context, in CreateSuiteInput) (Suite, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Suite{}, err
	}
	in.TenantID = tid
	in.ActorID = uid
	return s.CreateSuite(ctx, in)
}

func (s *Service) TenantGetSuite(ctx context.Context, suiteID string) (Suite, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Suite{}, err
	}
	var row sqlc.EvalSuite
	err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tid, UserID: uid, ReadOnly: true},
		func(q *sqlc.Queries) error {
			res, qerr := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tid, ID: suiteID})
			if qerr != nil {
				if errors.Is(qerr, pgx.ErrNoRows) {
					return errs.NotFound("eval suite")
				}
				return qerr
			}
			row = res
			return nil
		},
	)
	if err != nil {
		return Suite{}, fmt.Errorf("get eval suite %s: %w", suiteID, err)
	}
	return mapSuiteRow(row), nil
}

func (s *Service) TenantSetSuiteCapture(ctx context.Context, suiteID string, enabled bool) (Suite, int64, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Suite{}, 0, err
	}
	return s.SetSuiteCaptureEnabled(ctx, tid, suiteID, uid, enabled)
}

func (s *Service) TenantListRuns(ctx context.Context, suiteID string) ([]Run, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return nil, err
	}
	var rows []sqlc.EvalRun
	err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tid, UserID: uid, ReadOnly: true},
		func(q *sqlc.Queries) error {
			if _, qerr := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tid, ID: suiteID}); qerr != nil {
				if errors.Is(qerr, pgx.ErrNoRows) {
					return errs.NotFound("eval suite")
				}
				return qerr
			}
			return nil
		},
		func(q *sqlc.Queries) error {
			res, qerr := q.ListEvalRunsBySuite(ctx, sqlc.ListEvalRunsBySuiteParams{TenantID: tid, SuiteID: suiteID})
			if qerr != nil {
				return qerr
			}
			rows = res
			return nil
		},
	)
	if err != nil {
		return nil, fmt.Errorf("list eval runs: %w", err)
	}
	out := make([]Run, 0, len(rows))
	for _, r := range rows {
		out = append(out, mapRunRow(r))
	}
	return out, nil
}

func (s *Service) TenantStartRun(ctx context.Context, in StartRunInput) (Run, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Run{}, err
	}
	in.TenantID = tid
	in.ActorID = uid
	return s.StartRun(ctx, in)
}

func (s *Service) TenantGetRun(ctx context.Context, runID string) (RunDetail, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return RunDetail{}, err
	}
	var (
		runRow    sqlc.EvalRun
		trialRows []sqlc.ListEvalTrialsWithInstanceStateByRunRow
	)
	// ListEvalTrialsWithInstanceStateByRun LEFT JOINs agent_instances on
	// (tenant_id, instance_id) with COALESCE(i.state, ''), so NULL, empty,
	// purged/absent, and cross-tenant instance_ids all cleanly resolve to ""
	// in a single query without per-trial follow-up lookups. Unlike the prior
	// best-effort loadTrialInstanceState loop, SQL/scan errors on the joined
	// query fail closed (matching PostgreSQL's transaction-abort behavior).
	err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tid, UserID: uid, ReadOnly: true},
		func(q *sqlc.Queries) error {
			res, qerr := q.GetEvalRun(ctx, sqlc.GetEvalRunParams{TenantID: tid, ID: runID})
			if qerr != nil {
				if errors.Is(qerr, pgx.ErrNoRows) {
					return errs.NotFound("eval run")
				}
				return qerr
			}
			runRow = res
			return nil
		},
		func(q *sqlc.Queries) error {
			res, qerr := q.ListEvalTrialsWithInstanceStateByRun(ctx, sqlc.ListEvalTrialsWithInstanceStateByRunParams{
				TenantID: tid,
				RunID:    runID,
			})
			if qerr != nil {
				return qerr
			}
			trialRows = res
			return nil
		},
	)
	if err != nil {
		return RunDetail{}, fmt.Errorf("get eval run %s: %w", runID, err)
	}
	out := RunDetail{
		Run:    mapRunRow(runRow),
		Trials: make([]Trial, 0, len(trialRows)),
	}
	for _, tr := range trialRows {
		out.Trials = append(out.Trials, mapListTrialWithInstanceStateRow(tr))
	}
	return out, nil
}

func (s *Service) TenantFinishRun(ctx context.Context, runID string) (Run, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Run{}, err
	}
	return s.FinishRun(ctx, tid, runID, uid)
}

func (s *Service) TenantClaimTrial(ctx context.Context, runID string, in ClaimTrialInput) (Trial, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Trial{}, err
	}
	var suiteID, projectID string
	if err := s.store.WithScope(ctx, store.Scope{TenantID: tid, UserID: uid}, func(q *sqlc.Queries) error {
		run, qerr := q.GetEvalRun(ctx, sqlc.GetEvalRunParams{TenantID: tid, ID: runID})
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return errs.NotFound("eval run")
			}
			return qerr
		}
		suite, qerr := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tid, ID: run.SuiteID})
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return errs.NotFound("eval suite")
			}
			return qerr
		}
		suiteID = suite.ID
		projectID = suite.ProjectID
		return nil
	}); err != nil {
		return Trial{}, err
	}
	in.TenantID = tid
	in.ProjectID = projectID
	in.RunID = runID
	in.SuiteID = suiteID
	in.ActorID = uid
	return s.ClaimTrial(ctx, in)
}

func (s *Service) TenantGetTrial(ctx context.Context, trialID string) (Trial, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Trial{}, err
	}
	var row sqlc.GetEvalTrialWithInstanceStateRow
	err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tid, UserID: uid, ReadOnly: true},
		func(q *sqlc.Queries) error {
			res, qerr := q.GetEvalTrialWithInstanceState(ctx, sqlc.GetEvalTrialWithInstanceStateParams{
				TenantID: tid,
				ID:       trialID,
			})
			if qerr != nil {
				if errors.Is(qerr, pgx.ErrNoRows) {
					return errs.NotFound("eval trial")
				}
				return qerr
			}
			row = res
			return nil
		},
	)
	if err != nil {
		return Trial{}, fmt.Errorf("get eval trial %s: %w", trialID, err)
	}
	return mapGetTrialWithInstanceStateRow(row), nil
}

func (s *Service) authorizeTenantTrialProject(ctx context.Context, trialID string) (tenantID, userID, projectID string, err error) {
	tenantID, userID, err = authorizeTenantAdmin(ctx)
	if err != nil {
		return "", "", "", err
	}
	err = s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries) error {
		tr, qerr := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: tenantID, ID: trialID})
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return errs.NotFound("eval trial")
			}
			return qerr
		}
		suite, qerr := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tenantID, ID: tr.SuiteID})
		if qerr != nil {
			return qerr
		}
		projectID = suite.ProjectID
		return nil
	})
	if err != nil {
		return "", "", "", err
	}
	return tenantID, userID, projectID, nil
}

func (s *Service) TenantDriveTrial(ctx context.Context, trialID string, in DriveTrialInput) (Trial, error) {
	tid, uid, projectID, err := s.authorizeTenantTrialProject(ctx, trialID)
	if err != nil {
		return Trial{}, err
	}
	in.TenantID = tid
	in.ProjectID = projectID
	in.TrialID = trialID
	in.ActorID = uid
	return s.DriveTrial(ctx, in)
}

func (s *Service) TenantCompleteTrial(ctx context.Context, trialID string, in CompleteTrialInput) (Trial, error) {
	tid, uid, projectID, err := s.authorizeTenantTrialProject(ctx, trialID)
	if err != nil {
		return Trial{}, err
	}
	in.TenantID = tid
	in.ProjectID = projectID
	in.TrialID = trialID
	in.ActorID = uid
	return s.CompleteTrial(ctx, in)
}

func (s *Service) TenantReadTrialPayloads(ctx context.Context, trialID string) ([]TrialPayloadView, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return nil, err
	}
	return s.ReadTrialPayloads(ctx, tid, trialID, uid)
}

func (s *Service) TenantListRecordedFixtures(ctx context.Context, suiteID string) ([]RecordedFixture, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return nil, err
	}
	var rows []sqlc.EvalRecordedFixture
	err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tid, UserID: uid, ReadOnly: true},
		func(q *sqlc.Queries) error {
			if _, qerr := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tid, ID: suiteID}); qerr != nil {
				if errors.Is(qerr, pgx.ErrNoRows) {
					return errs.NotFound("eval suite")
				}
				return qerr
			}
			return nil
		},
		func(q *sqlc.Queries) error {
			res, qerr := q.ListEvalRecordedFixturesBySuite(ctx, sqlc.ListEvalRecordedFixturesBySuiteParams{
				TenantID: tid,
				SuiteID:  suiteID,
			})
			if qerr != nil {
				return qerr
			}
			rows = res
			return nil
		},
	)
	if err != nil {
		return nil, fmt.Errorf("list eval recorded fixtures: %w", err)
	}
	out := make([]RecordedFixture, 0, len(rows))
	for _, r := range rows {
		out = append(out, mapRecordedFixtureRow(r))
	}
	return out, nil
}

func (s *Service) TenantCreateRecordedFixture(ctx context.Context, suiteID string, in CreateRecordedFixtureInput) (RecordedFixture, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return RecordedFixture{}, err
	}
	in.TenantID = tid
	in.SuiteID = suiteID
	in.ActorID = uid
	return s.CreateRecordedFixtureCandidate(ctx, in)
}

func (s *Service) TenantApproveRecordedFixture(ctx context.Context, fixtureID string) (RecordedFixture, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return RecordedFixture{}, err
	}
	return s.ApproveRecordedFixture(ctx, tid, fixtureID, uid)
}

func mapListTrialWithInstanceStateRow(r sqlc.ListEvalTrialsWithInstanceStateByRunRow) Trial {
	out := mapTrialRow(sqlc.EvalTrial{
		ID:                 r.ID,
		TenantID:           r.TenantID,
		RunID:              r.RunID,
		SuiteID:            r.SuiteID,
		RunKind:            r.RunKind,
		ArmKey:             r.ArmKey,
		TargetID:           r.TargetID,
		RouteGroupID:       r.RouteGroupID,
		AgentVersion:       r.AgentVersion,
		InstanceID:         r.InstanceID,
		EvalApprovalID:     r.EvalApprovalID,
		EvalApprovalDigest: r.EvalApprovalDigest,
		MaxConcurrency:     r.MaxConcurrency,
		Status:             r.Status,
		BlockReason:        r.BlockReason,
		GraderResults:      r.GraderResults,
		LedgerSummary:      r.LedgerSummary,
		StartedAt:          r.StartedAt,
		FinishedAt:         r.FinishedAt,
		CreatedAt:          r.CreatedAt,
		UpdatedAt:          r.UpdatedAt,
		RequestedModel:     r.RequestedModel,
		SeedStatus:         r.SeedStatus,
		SeedDigestObserved: r.SeedDigestObserved,
		TaskSpec:           r.TaskSpec,
		DriveState:         r.DriveState,
		DriveAttempts:      r.DriveAttempts,
		DriveLastError:     r.DriveLastError,
	})
	out.InstanceState = r.InstanceState
	return out
}

func mapGetTrialWithInstanceStateRow(r sqlc.GetEvalTrialWithInstanceStateRow) Trial {
	out := mapTrialRow(sqlc.EvalTrial{
		ID:                 r.ID,
		TenantID:           r.TenantID,
		RunID:              r.RunID,
		SuiteID:            r.SuiteID,
		RunKind:            r.RunKind,
		ArmKey:             r.ArmKey,
		TargetID:           r.TargetID,
		RouteGroupID:       r.RouteGroupID,
		AgentVersion:       r.AgentVersion,
		InstanceID:         r.InstanceID,
		EvalApprovalID:     r.EvalApprovalID,
		EvalApprovalDigest: r.EvalApprovalDigest,
		MaxConcurrency:     r.MaxConcurrency,
		Status:             r.Status,
		BlockReason:        r.BlockReason,
		GraderResults:      r.GraderResults,
		LedgerSummary:      r.LedgerSummary,
		StartedAt:          r.StartedAt,
		FinishedAt:         r.FinishedAt,
		CreatedAt:          r.CreatedAt,
		UpdatedAt:          r.UpdatedAt,
		RequestedModel:     r.RequestedModel,
		SeedStatus:         r.SeedStatus,
		SeedDigestObserved: r.SeedDigestObserved,
		TaskSpec:           r.TaskSpec,
		DriveState:         r.DriveState,
		DriveAttempts:      r.DriveAttempts,
		DriveLastError:     r.DriveLastError,
	})
	out.InstanceState = r.InstanceState
	return out
}
