package eval

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type stubProvisioner struct{}

func (stubProvisioner) ProvisionTrialInstance(context.Context, *sqlc.Queries, pgx.Tx, TrialInstanceRequest) (string, error) {
	return "ins_stub", nil
}

func (stubProvisioner) ReleaseTrialInstance(context.Context, *sqlc.Queries, pgx.Tx, string, string, string) (bool, error) {
	return true, nil
}

type stubTargets struct{}

func (stubTargets) LookupTenantTarget(context.Context, string, string, string) (TenantTarget, error) {
	return TenantTarget{ID: "tgt_1", TenantID: "tnt_1", Ready: true}, nil
}

type stubQuotas struct{}

func (stubQuotas) CheckTenantQuota(context.Context, string, string, int) error { return nil }

type stateFakeRow struct {
	scan func(dest ...any) error
}

func (r stateFakeRow) Scan(dest ...any) error { return r.scan(dest...) }

type stateFakeDB struct {
	sqlc.DBTX
	runRow         *sqlc.EvalRun
	trialRow       *sqlc.EvalTrial
	trialRows      []sqlc.EvalTrial
	apprRow        *sqlc.PluginEvalApproval
	leaseRow       *sqlc.EphemeralInstanceLease
	activeCnt      int64
	finishZero     bool
	gotSuiteID     string
	createdSuiteID string
	ledgerErr      error
	attemptErr     error
}

func scanEvalTrialDest(tr sqlc.EvalTrial, dest []any) error {
	*dest[0].(*string) = tr.ID
	*dest[1].(*string) = tr.TenantID
	*dest[2].(*string) = tr.RunID
	*dest[3].(*string) = tr.SuiteID
	*dest[4].(*string) = tr.RunKind
	*dest[5].(*string) = tr.ArmKey
	*dest[6].(*string) = tr.TargetID
	*dest[7].(*string) = tr.RouteGroupID
	*dest[8].(*string) = tr.AgentVersion
	*dest[9].(*pgtype.Text) = tr.InstanceID
	*dest[10].(*pgtype.Text) = tr.EvalApprovalID
	*dest[11].(*string) = tr.EvalApprovalDigest
	*dest[12].(*int32) = tr.MaxConcurrency
	*dest[13].(*string) = tr.Status
	*dest[14].(*string) = tr.BlockReason
	*dest[15].(*[]byte) = tr.GraderResults
	*dest[16].(*[]byte) = tr.LedgerSummary
	*dest[17].(*pgtype.Timestamptz) = tr.StartedAt
	*dest[18].(*pgtype.Timestamptz) = tr.FinishedAt
	*dest[19].(*pgtype.Timestamptz) = tr.CreatedAt
	*dest[20].(*pgtype.Timestamptz) = tr.UpdatedAt
	*dest[21].(*string) = tr.RequestedModel
	*dest[22].(*string) = tr.SeedStatus
	*dest[23].(*string) = tr.SeedDigestObserved
	*dest[24].(*[]byte) = tr.TaskSpec
	*dest[25].(*string) = tr.DriveState
	*dest[26].(*int32) = tr.DriveAttempts
	*dest[27].(*string) = tr.DriveLastError
	return nil
}

func (db *stateFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetEvalRun "):
		if db.runRow == nil {
			return stateFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		r := *db.runRow
		return stateFakeRow{scan: func(dest ...any) error {
			*dest[0].(*string) = r.ID
			*dest[1].(*string) = r.TenantID
			*dest[2].(*string) = r.SuiteID
			*dest[3].(*string) = r.RunKind
			*dest[4].(*string) = r.VerdictMode
			*dest[5].(*string) = r.Status
			*dest[6].(*[]byte) = r.Arms
			*dest[7].(*[]byte) = r.Summary
			*dest[8].(*string) = r.CreatedBy
			return nil
		}}
	case strings.Contains(query, "-- name: CountActiveEvalTrialsForRoute "):
		cnt := db.activeCnt
		return stateFakeRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = cnt
			return nil
		}}
	case strings.Contains(query, "-- name: GetPluginEvalApprovalByID "):
		if db.apprRow == nil {
			return stateFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		a := *db.apprRow
		return stateFakeRow{scan: func(dest ...any) error {
			*dest[0].(*string) = a.ID
			*dest[1].(*string) = a.TenantID
			*dest[2].(*string) = a.PluginID
			*dest[3].(*string) = a.Spec
			*dest[4].(*string) = a.Version
			*dest[5].(*string) = a.IntegrityDigest
			*dest[6].(*string) = a.TosAckActor
			*dest[7].(*string) = a.ApprovedBy
			*dest[8].(*pgtype.Timestamptz) = a.ApprovedAt
			*dest[9].(*pgtype.Timestamptz) = a.RevokedAt
			return nil
		}}
	case strings.Contains(query, "-- name: GetEvalSuite "):
		if len(args) > 1 {
			db.gotSuiteID, _ = args[1].(string)
		}
		return stateFakeRow{scan: func(dest ...any) error {
			*dest[0].(*string) = "evs_1"
			*dest[1].(*string) = "tnt_1"
			*dest[2].(*string) = "prj_1"
			*dest[3].(*string) = "Suite"
			*dest[8].(*[]byte) = []byte(`{}`)
			return nil
		}}
	case strings.Contains(query, "-- name: CreateEvalTrial "):
		suiteID, _ := args[3].(string)
		db.createdSuiteID = suiteID
		tr := sqlc.EvalTrial{
			ID:             args[0].(string),
			TenantID:       args[1].(string),
			RunID:          args[2].(string),
			SuiteID:        suiteID,
			RunKind:        args[4].(string),
			ArmKey:         args[5].(string),
			TargetID:       args[6].(string),
			RouteGroupID:   args[7].(string),
			RequestedModel: args[8].(string),
			AgentVersion:   args[9].(string),
			MaxConcurrency: args[13].(int32),
			Status:         args[14].(string),
			SeedStatus:     args[15].(string),
			DriveState:     args[17].(string),
			TaskSpec:       args[18].([]byte),
		}
		return stateFakeRow{scan: func(dest ...any) error { return scanEvalTrialDest(tr, dest) }}
	case strings.Contains(query, "-- name: GetEphemeralLeaseByInstance "):
		if db.leaseRow == nil {
			return stateFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		l := *db.leaseRow
		return stateFakeRow{scan: func(dest ...any) error {
			*dest[0].(*string) = l.ID
			*dest[1].(*string) = l.TenantID
			*dest[2].(*string) = l.InstanceID
			*dest[3].(*string) = l.OwnerKind
			*dest[4].(*string) = l.OwnerRefID
			return nil
		}}
	case strings.Contains(query, "-- name: SummarizeInstanceLLMLedgerForEval "):
		if db.ledgerErr != nil {
			err := db.ledgerErr
			return stateFakeRow{scan: func(...any) error { return err }}
		}
		return stateFakeRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = 1
			*dest[7].(*string) = "0.01"
			return nil
		}}
	case strings.Contains(query, "-- name: SummarizeInstanceLLMAttemptsForEval "):
		if db.attemptErr != nil {
			err := db.attemptErr
			return stateFakeRow{scan: func(...any) error { return err }}
		}
		return stateFakeRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = 2
			*dest[1].(*int64) = 1
			return nil
		}}
	case strings.Contains(query, "-- name: GetEvalTrial "), strings.Contains(query, "-- name: LockEvalTrial "):
		if db.trialRow == nil {
			return stateFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		tr := *db.trialRow
		return stateFakeRow{scan: func(dest ...any) error {
			*dest[0].(*string) = tr.ID
			*dest[1].(*string) = tr.TenantID
			*dest[2].(*string) = tr.RunID
			*dest[3].(*string) = tr.SuiteID
			*dest[4].(*string) = tr.RunKind
			*dest[5].(*string) = tr.ArmKey
			*dest[6].(*string) = tr.TargetID
			*dest[7].(*string) = tr.RouteGroupID
			*dest[13].(*string) = tr.Status
			*dest[15].(*[]byte) = tr.GraderResults
			return nil
		}}
	case strings.Contains(query, "-- name: FinishEvalTrial "), strings.Contains(query, "-- name: FinishEvalRun "):
		if db.finishZero {
			return stateFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
	}
	return stateFakeRow{scan: func(...any) error { return errors.New("unexpected query: " + query) }}
}

func (db *stateFakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "-- name: LockEvalRouteAdmission ") {
		return pgconn.CommandTag{}, nil
	}
	return pgconn.CommandTag{}, errors.New("unexpected exec: " + query)
}

func (db *stateFakeDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(query, "-- name: ListEvalTrialsByRun ") {
		if len(db.trialRows) > 0 {
			return &sliceEvalTrialRows{rows: db.trialRows, idx: -1}, nil
		}
		return &emptyEvalRows{}, nil
	}
	return nil, errors.New("unexpected query: " + query)
}

type sliceEvalTrialRows struct {
	pgx.Rows
	rows []sqlc.EvalTrial
	idx  int
}

func (r *sliceEvalTrialRows) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}

func (r *sliceEvalTrialRows) Scan(dest ...any) error { return scanEvalTrialDest(r.rows[r.idx], dest) }
func (r *sliceEvalTrialRows) Close()                 {}
func (r *sliceEvalTrialRows) Err() error             { return nil }

type emptyEvalRows struct{ pgx.Rows }

func (*emptyEvalRows) Next() bool                                   { return false }
func (*emptyEvalRows) Close()                                       {}
func (*emptyEvalRows) Err() error                                   { return nil }
func (*emptyEvalRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*emptyEvalRows) FieldDescriptions() []pgconn.FieldDescription { return nil }

type stateFakeStore struct {
	db     *stateFakeDB
	called bool
}

func (s *stateFakeStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	s.called = true
	return fn(sqlc.New(s.db))
}

func (s *stateFakeStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.called = true
	return fn(sqlc.New(s.db), nil)
}

func TestStartRunRejectsBareAgentVersionWhenProvisionerEnabled(t *testing.T) {
	st := &stateFakeStore{db: &stateFakeDB{}}
	svc := NewService(Options{
		Store:       st,
		Provisioner: stubProvisioner{},
	})
	_, err := svc.StartRun(context.Background(), StartRunInput{
		TenantID: "tnt_1",
		SuiteID:  "evs_1",
		ActorID:  "usr_1",
		Arms: []ArmSpec{
			{ArmKey: "a", RouteGroupID: "mrg_1", AgentVersion: "v1"},
		},
	})
	if err == nil {
		t.Fatal("expected StartRun with provisioner to reject bare agent_version label")
	}
	if errs.From(err).Code != errs.CodeInvalidArgument {
		t.Fatalf("code = %s, want INVALID_ARGUMENT (err=%v)", errs.From(err).Code, err)
	}
	if st.called {
		t.Fatal("StartRun should fail arm validation before opening a DB transaction")
	}
}

func TestClaimTrialStateAndContractGuards(t *testing.T) {
	armsJSON, _ := json.Marshal([]ArmSpec{
		{ArmKey: "baseline", RouteGroupID: "mrg_1", PluginID: "mpp_1"},
	})
	baseRun := &sqlc.EvalRun{
		ID:          "evr_1",
		TenantID:    "tnt_1",
		SuiteID:     "evs_1",
		RunKind:     RunKindAgentEval,
		VerdictMode: VerdictModeAdvisory,
		Status:      RunStatusRunning,
		Arms:        armsJSON,
		Summary:     []byte(`{}`),
	}

	t.Run("rejects shadow_duplicate arm before DB", func(t *testing.T) {
		st := &stateFakeStore{db: &stateFakeDB{runRow: baseRun}}
		svc := NewService(Options{Store: st, Targets: stubTargets{}, Quotas: stubQuotas{}})
		_, err := svc.ClaimTrial(context.Background(), ClaimTrialInput{
			TenantID: "tnt_1", ProjectID: "prj_1", SuiteID: "evs_1", RunID: "evr_1", TargetID: "tgt_1", ActorID: "usr_1",
			Arm: ArmSpec{ArmKey: "baseline", RouteGroupID: "mrg_1", ShadowDuplicate: true},
		})
		if errs.From(err).Code != errs.CodeInvalidArgument || st.called {
			t.Fatalf("expected pre-DB INVALID_ARGUMENT, got err=%v called=%v", err, st.called)
		}
	})

	t.Run("rejects claim on already-finished run", func(t *testing.T) {
		doneRun := *baseRun
		doneRun.Status = RunStatusCompleted
		st := &stateFakeStore{db: &stateFakeDB{runRow: &doneRun}}
		svc := NewService(Options{Store: st, Targets: stubTargets{}, Quotas: stubQuotas{}})
		_, err := svc.ClaimTrial(context.Background(), ClaimTrialInput{
			TenantID: "tnt_1", ProjectID: "prj_1", SuiteID: "evs_1", RunID: "evr_1", TargetID: "tgt_1", ActorID: "usr_1",
			Arm: ArmSpec{ArmKey: "baseline", RouteGroupID: "mrg_1"},
		})
		if errs.From(err).Code != errs.CodeInvalidState {
			t.Fatalf("code = %s, want INVALID_STATE (err=%v)", errs.From(err).Code, err)
		}
	})

	t.Run("resolves suite_id from run when omitted", func(t *testing.T) {
		db := &stateFakeDB{runRow: baseRun}
		st := &stateFakeStore{db: db}
		svc := NewService(Options{Store: st, Targets: stubTargets{}, Quotas: stubQuotas{}})
		tr, err := svc.ClaimTrial(context.Background(), ClaimTrialInput{
			TenantID: "tnt_1", ProjectID: "prj_1", RunID: "evr_1", TargetID: "tgt_1", ActorID: "usr_1",
			Arm: ArmSpec{ArmKey: "baseline", RouteGroupID: "mrg_1"},
		})
		if err != nil {
			t.Fatalf("ClaimTrial with empty SuiteID failed: %v", err)
		}
		if db.gotSuiteID != "evs_1" || db.createdSuiteID != "evs_1" || tr.SuiteID != "evs_1" {
			t.Fatalf("suite_id propagation gotSuite=%q createdSuite=%q trial=%q, want evs_1", db.gotSuiteID, db.createdSuiteID, tr.SuiteID)
		}
	})

	t.Run("rejects mismatched suite_id", func(t *testing.T) {
		st := &stateFakeStore{db: &stateFakeDB{runRow: baseRun}}
		svc := NewService(Options{Store: st, Targets: stubTargets{}, Quotas: stubQuotas{}})
		_, err := svc.ClaimTrial(context.Background(), ClaimTrialInput{
			TenantID: "tnt_1", ProjectID: "prj_1", SuiteID: "evs_other", RunID: "evr_1", TargetID: "tgt_1", ActorID: "usr_1",
			Arm: ArmSpec{ArmKey: "baseline", RouteGroupID: "mrg_1"},
		})
		if e := errs.From(err); e.Code != errs.CodeInvalidArgument || e.Details["field"] != "suite_id" {
			t.Fatalf("got code=%s details=%v err=%v", e.Code, e.Details, err)
		}
	})

	t.Run("rejects undeclared arm_key", func(t *testing.T) {
		st := &stateFakeStore{db: &stateFakeDB{runRow: baseRun}}
		svc := NewService(Options{Store: st, Targets: stubTargets{}, Quotas: stubQuotas{}})
		_, err := svc.ClaimTrial(context.Background(), ClaimTrialInput{
			TenantID: "tnt_1", ProjectID: "prj_1", SuiteID: "evs_1", RunID: "evr_1", TargetID: "tgt_1", ActorID: "usr_1",
			Arm: ArmSpec{ArmKey: "undeclared", RouteGroupID: "mrg_1"},
		})
		if e := errs.From(err); e.Code != errs.CodeInvalidArgument || e.Details["field"] != "arm_key" {
			t.Fatalf("got code=%s details=%v err=%v", e.Code, e.Details, err)
		}
	})

	t.Run("rejects approval for a different plugin_id", func(t *testing.T) {
		st := &stateFakeStore{db: &stateFakeDB{
			runRow: baseRun,
			apprRow: &sqlc.PluginEvalApproval{
				ID:              "pea_1",
				TenantID:        "tnt_1",
				PluginID:        "mpp_other",
				IntegrityDigest: "sha256:abc",
			},
		}}
		svc := NewService(Options{Store: st, Targets: stubTargets{}, Quotas: stubQuotas{}})
		_, err := svc.ClaimTrial(context.Background(), ClaimTrialInput{
			TenantID: "tnt_1", ProjectID: "prj_1", SuiteID: "evs_1", RunID: "evr_1", TargetID: "tgt_1", ActorID: "usr_1",
			EvalApprovalID: "pea_1",
			Arm:            ArmSpec{ArmKey: "baseline", RouteGroupID: "mrg_1", PluginID: "mpp_1"},
		})
		if e := errs.From(err); e.Code != errs.CodeInvalidArgument || e.Details["field"] != "eval_approval_id" ||
			!strings.Contains(err.Error(), "does not match arm plugin_id") {
			t.Fatalf("got code=%s details=%v err=%v", e.Code, e.Details, err)
		}
	})

	t.Run("rejects arm fields that differ from the declared arm", func(t *testing.T) {
		st := &stateFakeStore{db: &stateFakeDB{runRow: baseRun}}
		svc := NewService(Options{Store: st, Targets: stubTargets{}, Quotas: stubQuotas{}})
		_, err := svc.ClaimTrial(context.Background(), ClaimTrialInput{
			TenantID: "tnt_1", ProjectID: "prj_1", SuiteID: "evs_1", RunID: "evr_1", TargetID: "tgt_1", ActorID: "usr_1",
			Arm: ArmSpec{ArmKey: "baseline", RouteGroupID: "mrg_forged", MaxConcurrency: 8},
		})
		if e := errs.From(err); e.Code != errs.CodeInvalidArgument || e.Details["field"] != "arm.route_group_id" {
			t.Fatalf("got code=%s details=%v err=%v", e.Code, e.Details, err)
		}
	})
}

func TestCompleteTrialAndFinishRunRejectAlreadyTerminalState(t *testing.T) {
	t.Run("CompleteTrial rejects already completed trial", func(t *testing.T) {
		st := &stateFakeStore{db: &stateFakeDB{
			trialRow: &sqlc.EvalTrial{
				ID:            "evt_1",
				TenantID:      "tnt_1",
				RunID:         "evr_1",
				SuiteID:       "evs_1",
				RunKind:       RunKindAgentEval,
				Status:        TrialStatusPassed,
				GraderResults: []byte(`{"passed":true}`),
			},
		}}
		svc := NewService(Options{Store: st})
		_, err := svc.CompleteTrial(context.Background(), CompleteTrialInput{
			TenantID: "tnt_1", TrialID: "evt_1", ActorID: "usr_1",
		})
		if errs.From(err).Code != errs.CodeInvalidState {
			t.Fatalf("code = %s, want INVALID_STATE (err=%v)", errs.From(err).Code, err)
		}
	})

	t.Run("FinishRun rejects already completed run", func(t *testing.T) {
		st := &stateFakeStore{db: &stateFakeDB{
			runRow: &sqlc.EvalRun{
				ID:          "evr_1",
				TenantID:    "tnt_1",
				SuiteID:     "evs_1",
				RunKind:     RunKindAgentEval,
				VerdictMode: VerdictModeAdvisory,
				Status:      RunStatusCompleted,
				Arms:        []byte(`[]`),
				Summary:     []byte(`{}`),
			},
		}}
		svc := NewService(Options{Store: st})
		_, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1")
		if errs.From(err).Code != errs.CodeInvalidState {
			t.Fatalf("code = %s, want INVALID_STATE (err=%v)", errs.From(err).Code, err)
		}
	})

	t.Run("FinishRun maps FinishEvalRun ErrNoRows race to INVALID_STATE", func(t *testing.T) {
		st := &stateFakeStore{db: &stateFakeDB{
			runRow: &sqlc.EvalRun{
				ID:          "evr_1",
				TenantID:    "tnt_1",
				SuiteID:     "evs_1",
				RunKind:     RunKindAgentEval,
				VerdictMode: VerdictModeAdvisory,
				Status:      RunStatusRunning,
				Arms:        []byte(`[]`),
				Summary:     []byte(`{}`),
			},
			finishZero: true,
		}}
		svc := NewService(Options{Store: st})
		_, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1")
		if errs.From(err).Code != errs.CodeInvalidState {
			t.Fatalf("code = %s, want INVALID_STATE (err=%v)", errs.From(err).Code, err)
		}
	})

	t.Run("FinishRun propagates ledger and attempt query errors", func(t *testing.T) {
		ledgerBoom := errors.New("ledger boom")
		attemptBoom := errors.New("attempt boom")
		runningTrial := sqlc.EvalTrial{
			ID:         "evt_1",
			TenantID:   "tnt_1",
			RunID:      "evr_1",
			SuiteID:    "evs_1",
			RunKind:    RunKindAgentEval,
			Status:     TrialStatusRunning,
			InstanceID: pgtype.Text{String: "ins_1", Valid: true},
		}
		boundLease := &sqlc.EphemeralInstanceLease{
			ID:         "eil_1",
			TenantID:   "tnt_1",
			InstanceID: "ins_1",
			OwnerKind:  domain.EphemeralOwnerAgentEval,
			OwnerRefID: "evt_1",
		}
		runningRun := &sqlc.EvalRun{
			ID:          "evr_1",
			TenantID:    "tnt_1",
			SuiteID:     "evs_1",
			RunKind:     RunKindAgentEval,
			VerdictMode: VerdictModeAdvisory,
			Status:      RunStatusRunning,
			Arms:        []byte(`[]`),
			Summary:     []byte(`{}`),
		}
		for _, tc := range []struct {
			name       string
			ledgerErr  error
			attemptErr error
			wantErr    error
		}{
			{name: "ledger error", ledgerErr: ledgerBoom, wantErr: ledgerBoom},
			{name: "attempt error", attemptErr: attemptBoom, wantErr: attemptBoom},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st := &stateFakeStore{db: &stateFakeDB{
					runRow:     runningRun,
					trialRows:  []sqlc.EvalTrial{runningTrial},
					leaseRow:   boundLease,
					ledgerErr:  tc.ledgerErr,
					attemptErr: tc.attemptErr,
				}}
				svc := NewService(Options{Store: st})
				_, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1")
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("FinishRun err = %v, want %v", err, tc.wantErr)
				}
			})
		}
	})
}
