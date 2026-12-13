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

// RunDetail bundles one AgentEval run with its associated trials for GET /eval/runs/{run}.
type RunDetail struct {
	Run    Run     `json:"run"`
	Trials []Trial `json:"trials"`
}

// PruneExpiredPayloads deletes eval_trial_payloads rows whose expires_at <= now (D-144 M4 TTL sweeper).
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

// TenantListSuites lists tenant AgentEval suites (optionally filtered by project_id).
func (s *Service) TenantListSuites(ctx context.Context, projectID string) ([]Suite, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return nil, err
	}
	var out []Suite
	err = s.store.WithScope(ctx, store.Scope{TenantID: tid, UserID: uid}, func(q *sqlc.Queries) error {
		rows, qerr := q.ListEvalSuites(ctx, sqlc.ListEvalSuitesParams{
			TenantID:  tid,
			ProjectID: strings.TrimSpace(projectID),
		})
		if qerr != nil {
			return qerr
		}
		out = make([]Suite, 0, len(rows))
		for _, r := range rows {
			out = append(out, mapSuiteRow(r))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list eval suites: %w", err)
	}
	return out, nil
}

// TenantCreateSuite authorizes tenant admin and creates an AgentEval suite.
func (s *Service) TenantCreateSuite(ctx context.Context, in CreateSuiteInput) (Suite, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Suite{}, err
	}
	in.TenantID = tid
	in.ActorID = uid
	return s.CreateSuite(ctx, in)
}

// TenantGetSuite authorizes tenant admin and loads a single AgentEval suite.
func (s *Service) TenantGetSuite(ctx context.Context, suiteID string) (Suite, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Suite{}, err
	}
	var out Suite
	err = s.store.WithScope(ctx, store.Scope{TenantID: tid, UserID: uid}, func(q *sqlc.Queries) error {
		row, qerr := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tid, ID: suiteID})
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return errs.NotFound("eval suite")
			}
			return qerr
		}
		out = mapSuiteRow(row)
		return nil
	})
	if err != nil {
		return Suite{}, fmt.Errorf("get eval suite %s: %w", suiteID, err)
	}
	return out, nil
}

// TenantSetSuiteCapture authorizes tenant admin and toggles the 3rd-level body-capture gate.
func (s *Service) TenantSetSuiteCapture(ctx context.Context, suiteID string, enabled bool) (Suite, int64, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Suite{}, 0, err
	}
	return s.SetSuiteCaptureEnabled(ctx, tid, suiteID, uid, enabled)
}

// TenantListRuns authorizes tenant admin and lists runs under a suite.
func (s *Service) TenantListRuns(ctx context.Context, suiteID string) ([]Run, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return nil, err
	}
	var out []Run
	err = s.store.WithScope(ctx, store.Scope{TenantID: tid, UserID: uid}, func(q *sqlc.Queries) error {
		if _, qerr := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tid, ID: suiteID}); qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return errs.NotFound("eval suite")
			}
			return qerr
		}
		rows, qerr := q.ListEvalRunsBySuite(ctx, sqlc.ListEvalRunsBySuiteParams{TenantID: tid, SuiteID: suiteID})
		if qerr != nil {
			return qerr
		}
		out = make([]Run, 0, len(rows))
		for _, r := range rows {
			out = append(out, mapRunRow(r))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list eval runs: %w", err)
	}
	return out, nil
}

// TenantStartRun authorizes tenant admin and starts a new AgentEval run.
func (s *Service) TenantStartRun(ctx context.Context, in StartRunInput) (Run, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Run{}, err
	}
	in.TenantID = tid
	in.ActorID = uid
	return s.StartRun(ctx, in)
}

// TenantGetRun authorizes tenant admin and loads a run together with its trials.
func (s *Service) TenantGetRun(ctx context.Context, runID string) (RunDetail, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return RunDetail{}, err
	}
	var out RunDetail
	err = s.store.WithScope(ctx, store.Scope{TenantID: tid, UserID: uid}, func(q *sqlc.Queries) error {
		row, qerr := q.GetEvalRun(ctx, sqlc.GetEvalRunParams{TenantID: tid, ID: runID})
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return errs.NotFound("eval run")
			}
			return qerr
		}
		trows, qerr := q.ListEvalTrialsByRun(ctx, sqlc.ListEvalTrialsByRunParams{TenantID: tid, RunID: runID})
		if qerr != nil {
			return qerr
		}
		out.Run = mapRunRow(row)
		out.Trials = make([]Trial, 0, len(trows))
		for _, tr := range trows {
			m := mapTrialRow(tr)
			if m.InstanceID != "" {
				if st, serr := loadTrialInstanceState(ctx, q, tid, m.InstanceID); serr == nil {
					m.InstanceState = st
				}
			}
			out.Trials = append(out.Trials, m)
		}
		return nil
	})
	if err != nil {
		return RunDetail{}, fmt.Errorf("get eval run %s: %w", runID, err)
	}
	return out, nil
}

// TenantFinishRun authorizes tenant admin and finishes an AgentEval run.
func (s *Service) TenantFinishRun(ctx context.Context, runID string) (Run, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Run{}, err
	}
	return s.FinishRun(ctx, tid, runID, uid)
}

// TenantClaimTrial authorizes tenant admin, derives suite & project from the existing run, and claims a trial.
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

// TenantGetTrial authorizes tenant admin and loads a single trial including live sandbox state.
func (s *Service) TenantGetTrial(ctx context.Context, trialID string) (Trial, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Trial{}, err
	}
	var out Trial
	err = s.store.WithScope(ctx, store.Scope{TenantID: tid, UserID: uid}, func(q *sqlc.Queries) error {
		row, qerr := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: tid, ID: trialID})
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return errs.NotFound("eval trial")
			}
			return qerr
		}
		out = mapTrialRow(row)
		if out.InstanceID != "" {
			st, serr := loadTrialInstanceState(ctx, q, tid, out.InstanceID)
			if serr != nil {
				return serr
			}
			out.InstanceState = st
		}
		return nil
	})
	if err != nil {
		return Trial{}, fmt.Errorf("get eval trial %s: %w", trialID, err)
	}
	return out, nil
}

// TenantDriveTrial authorizes tenant admin and drives a claimed trial (seed checkout -> task -> optional complete).
func (s *Service) TenantDriveTrial(ctx context.Context, trialID string, in DriveTrialInput) (Trial, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Trial{}, err
	}
	var projectID string
	if err := s.store.WithScope(ctx, store.Scope{TenantID: tid, UserID: uid}, func(q *sqlc.Queries) error {
		tr, qerr := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: tid, ID: trialID})
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return errs.NotFound("eval trial")
			}
			return qerr
		}
		suite, qerr := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tid, ID: tr.SuiteID})
		if qerr != nil {
			return qerr
		}
		projectID = suite.ProjectID
		return nil
	}); err != nil {
		return Trial{}, err
	}
	in.TenantID = tid
	in.ProjectID = projectID
	in.TrialID = trialID
	in.ActorID = uid
	return s.DriveTrial(ctx, in)
}

// TenantCompleteTrial authorizes tenant admin, derives project_id from the trial's suite, and completes the trial.
func (s *Service) TenantCompleteTrial(ctx context.Context, trialID string, in CompleteTrialInput) (Trial, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return Trial{}, err
	}
	var projectID string
	if err := s.store.WithScope(ctx, store.Scope{TenantID: tid, UserID: uid}, func(q *sqlc.Queries) error {
		tr, qerr := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: tid, ID: trialID})
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return errs.NotFound("eval trial")
			}
			return qerr
		}
		suite, qerr := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tid, ID: tr.SuiteID})
		if qerr != nil {
			return qerr
		}
		projectID = suite.ProjectID
		return nil
	}); err != nil {
		return Trial{}, err
	}
	in.TenantID = tid
	in.ProjectID = projectID
	in.TrialID = trialID
	in.ActorID = uid
	return s.CompleteTrial(ctx, in)
}

// TenantReadTrialPayloads enforces tenant admin + live 3-level capture gate + decryption + audit.
func (s *Service) TenantReadTrialPayloads(ctx context.Context, trialID string) ([]TrialPayloadView, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return nil, err
	}
	return s.ReadTrialPayloads(ctx, tid, trialID, uid)
}

// TenantListRecordedFixtures lists tenant-private recorded fixtures under a suite.
func (s *Service) TenantListRecordedFixtures(ctx context.Context, suiteID string) ([]RecordedFixture, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return nil, err
	}
	var out []RecordedFixture
	err = s.store.WithScope(ctx, store.Scope{TenantID: tid, UserID: uid}, func(q *sqlc.Queries) error {
		if _, qerr := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tid, ID: suiteID}); qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return errs.NotFound("eval suite")
			}
			return qerr
		}
		rows, qerr := q.ListEvalRecordedFixturesBySuite(ctx, sqlc.ListEvalRecordedFixturesBySuiteParams{
			TenantID: tid,
			SuiteID:  suiteID,
		})
		if qerr != nil {
			return qerr
		}
		out = make([]RecordedFixture, 0, len(rows))
		for _, r := range rows {
			out = append(out, mapRecordedFixtureRow(r))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list eval recorded fixtures: %w", err)
	}
	return out, nil
}

// TenantCreateRecordedFixture authorizes tenant admin and creates a secret-scanned candidate fixture.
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

// TenantApproveRecordedFixture authorizes tenant admin and executes the human approval gate.
func (s *Service) TenantApproveRecordedFixture(ctx context.Context, fixtureID string) (RecordedFixture, error) {
	tid, uid, err := authorizeTenantAdmin(ctx)
	if err != nil {
		return RecordedFixture{}, err
	}
	return s.ApproveRecordedFixture(ctx, tid, fixtureID, uid)
}
