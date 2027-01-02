package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type finishRunFakeLedger struct {
	requestCount     int64
	inputTokens      int64
	outputTokens     int64
	cacheReadTokens  int64
	cacheWriteTokens int64
	reasoningTokens  int64
	totalLatencyMs   int64
	totalCostAmount  string
	errorCount       int64
	hasEventRow      bool
	attemptCount     int64
	failoverCount    int64
	hasAttemptRow    bool
}

type finishRunFakeDB struct {
	sqlc.DBTX
	mu sync.Mutex

	sqlQueries  atomic.Int64
	queryNames  []string
	runRow      *sqlc.EvalRun
	trialRows   []sqlc.EvalTrial
	trialsByID  map[string]sqlc.EvalTrial
	leases      map[string]sqlc.EphemeralInstanceLease
	ledgers     map[string]finishRunFakeLedger
	raceLatest  map[string]sqlc.EvalTrial
	raceDeleted map[string]bool
	now         pgtype.Timestamptz

	getRunErr          error
	listTrialsErr      error
	getLeaseErr        error
	listLeasesErr      error
	ledgerErr          error
	ledgerBatchErr     error
	attemptErr         error
	attemptBatchErr    error
	finishTrialErr     error
	finishBatchErr     error
	getTrialErr        error
	getTrialsByIDsErr  error
	finishRunErr       error
	finishRunZero      bool
	auditErr           error
	lastAuditAction    string
	lastAuditParamsRaw []byte
	lastFinishedRun    sqlc.EvalRun
	updatedTrialByID   map[string]sqlc.EvalTrial
	lastLeaseInstIDs   []string
	lastLedgerInstIDs  []string
	lastAttemptInstIDs []string
	lastBatchTrialIDs  []string
}

func newFinishRunFakeDB(run sqlc.EvalRun, trials []sqlc.EvalTrial) *finishRunFakeDB {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	byID := make(map[string]sqlc.EvalTrial, len(trials))
	for _, tr := range trials {
		byID[tr.ID] = tr
	}
	return &finishRunFakeDB{
		runRow:           &run,
		trialRows:        trials,
		trialsByID:       byID,
		leases:           make(map[string]sqlc.EphemeralInstanceLease),
		ledgers:          make(map[string]finishRunFakeLedger),
		raceLatest:       make(map[string]sqlc.EvalTrial),
		raceDeleted:      make(map[string]bool),
		updatedTrialByID: make(map[string]sqlc.EvalTrial),
		now:              pgtype.Timestamptz{Time: now, Valid: true},
	}
}

func extractNamedSQL(query string) string {
	const prefix = "-- name: "
	idx := strings.Index(query, prefix)
	if idx < 0 {
		return "unknown"
	}
	rest := query[idx+len(prefix):]
	if sp := strings.IndexAny(rest, " \t\n"); sp >= 0 {
		return rest[:sp]
	}
	return rest
}

func (db *finishRunFakeDB) record(query string) string {
	name := extractNamedSQL(query)
	db.sqlQueries.Add(1)
	db.mu.Lock()
	db.queryNames = append(db.queryNames, name)
	db.mu.Unlock()
	return name
}

func scanFakeEvalRun(r sqlc.EvalRun, dest []any) error {
	*dest[0].(*string) = r.ID
	*dest[1].(*string) = r.TenantID
	*dest[2].(*string) = r.SuiteID
	*dest[3].(*string) = r.RunKind
	*dest[4].(*string) = r.VerdictMode
	*dest[5].(*string) = r.Status
	*dest[6].(*[]byte) = r.Arms
	*dest[7].(*[]byte) = r.Summary
	*dest[8].(*string) = r.CreatedBy
	*dest[9].(*pgtype.Timestamptz) = r.StartedAt
	*dest[10].(*pgtype.Timestamptz) = r.FinishedAt
	*dest[11].(*pgtype.Timestamptz) = r.CreatedAt
	*dest[12].(*pgtype.Timestamptz) = r.UpdatedAt
	return nil
}

func scanFakeEphemeralLease(l sqlc.EphemeralInstanceLease, dest []any) error {
	*dest[0].(*string) = l.ID
	*dest[1].(*string) = l.TenantID
	*dest[2].(*string) = l.InstanceID
	*dest[3].(*string) = l.OwnerKind
	*dest[4].(*string) = l.OwnerRefID
	*dest[5].(*string) = l.ProviderHandle
	*dest[6].(*string) = l.State
	*dest[7].(*int32) = l.DeleteAttempts
	*dest[8].(*string) = l.LastError
	*dest[9].(*pgtype.Timestamptz) = l.ExpiresAt
	*dest[10].(*pgtype.Timestamptz) = l.DeleteRequestedAt
	*dest[11].(*pgtype.Timestamptz) = l.PurgeVerifiedAt
	*dest[12].(*pgtype.Timestamptz) = l.CreatedAt
	*dest[13].(*pgtype.Timestamptz) = l.UpdatedAt
	*dest[14].(*string) = l.TargetID
	*dest[15].(*int32) = l.DataGeneration
	*dest[16].(*string) = l.CurrentDeleteAttemptID
	*dest[17].(*string) = l.VerifiedDeleteAttemptID
	return nil
}

func applyFakeTrialUpdate(tr sqlc.EvalTrial, status, blockReason string, graderJSON, ledgerJSON []byte, now pgtype.Timestamptz) sqlc.EvalTrial {
	tr.Status = status
	tr.BlockReason = blockReason
	tr.GraderResults = slices.Clone(graderJSON)
	tr.LedgerSummary = slices.Clone(ledgerJSON)
	if tr.DriveState == DriveStateQueued || tr.DriveState == DriveStateWaitingSandbox || tr.DriveState == DriveStateRunning {
		if status == TrialStatusPassed || status == TrialStatusFailed {
			tr.DriveState = DriveStateCompleted
		} else {
			tr.DriveState = DriveStateFailed
			if blockReason != "" {
				tr.DriveLastError = blockReason
			}
		}
	}
	tr.FinishedAt = now
	tr.UpdatedAt = now
	return tr
}

type fakeFuncRows struct {
	pgx.Rows
	count int
	idx   int
	scan  func(i int, dest ...any) error
}

func (r *fakeFuncRows) Next() bool {
	r.idx++
	return r.idx < r.count
}

func (r *fakeFuncRows) Scan(dest ...any) error                     { return r.scan(r.idx, dest...) }
func (*fakeFuncRows) Close()                                       {}
func (*fakeFuncRows) Err() error                                   { return nil }
func (*fakeFuncRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*fakeFuncRows) FieldDescriptions() []pgconn.FieldDescription { return nil }

func (db *finishRunFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	name := db.record(query)
	switch name {
	case "GetEvalRun":
		if db.getRunErr != nil {
			err := db.getRunErr
			return stateFakeRow{scan: func(...any) error { return err }}
		}
		if db.runRow == nil {
			return stateFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		r := *db.runRow
		return stateFakeRow{scan: func(dest ...any) error { return scanFakeEvalRun(r, dest) }}
	case "GetEphemeralLeaseByInstance":
		if db.getLeaseErr != nil {
			err := db.getLeaseErr
			return stateFakeRow{scan: func(...any) error { return err }}
		}
		instID := args[1].(string)
		l, ok := db.leases[instID]
		if !ok {
			return stateFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		return stateFakeRow{scan: func(dest ...any) error { return scanFakeEphemeralLease(l, dest) }}
	case "SummarizeInstanceLLMLedgerForEval":
		if db.ledgerErr != nil {
			err := db.ledgerErr
			return stateFakeRow{scan: func(...any) error { return err }}
		}
		instID := args[1].(string)
		s := db.ledgers[instID]
		cost := s.totalCostAmount
		if cost == "" {
			cost = "0"
		}
		return stateFakeRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = s.requestCount
			*dest[1].(*int64) = s.inputTokens
			*dest[2].(*int64) = s.outputTokens
			*dest[3].(*int64) = s.cacheReadTokens
			*dest[4].(*int64) = s.cacheWriteTokens
			*dest[5].(*int64) = s.reasoningTokens
			*dest[6].(*int64) = s.totalLatencyMs
			*dest[7].(*string) = cost
			*dest[8].(*int64) = s.errorCount
			return nil
		}}
	case "SummarizeInstanceLLMAttemptsForEval":
		if db.attemptErr != nil {
			err := db.attemptErr
			return stateFakeRow{scan: func(...any) error { return err }}
		}
		instID := args[1].(string)
		s := db.ledgers[instID]
		return stateFakeRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = s.attemptCount
			*dest[1].(*int64) = s.failoverCount
			return nil
		}}
	case "FinishEvalTrial":
		if db.finishTrialErr != nil {
			err := db.finishTrialErr
			return stateFakeRow{scan: func(...any) error { return err }}
		}
		trialID := args[1].(string)
		if _, raced := db.raceLatest[trialID]; raced || db.raceDeleted[trialID] {
			return stateFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		tr, ok := db.trialsByID[trialID]
		if !ok {
			return stateFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		updated := applyFakeTrialUpdate(tr, args[2].(string), args[3].(string), args[4].([]byte), args[5].([]byte), db.now)
		db.mu.Lock()
		db.updatedTrialByID[trialID] = updated
		db.mu.Unlock()
		return stateFakeRow{scan: func(dest ...any) error { return scanEvalTrialDest(updated, dest) }}
	case "GetEvalTrial":
		if db.getTrialErr != nil {
			err := db.getTrialErr
			return stateFakeRow{scan: func(...any) error { return err }}
		}
		trialID := args[1].(string)
		if db.raceDeleted[trialID] {
			return stateFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		if latest, ok := db.raceLatest[trialID]; ok {
			return stateFakeRow{scan: func(dest ...any) error { return scanEvalTrialDest(latest, dest) }}
		}
		tr, ok := db.trialsByID[trialID]
		if !ok {
			return stateFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		return stateFakeRow{scan: func(dest ...any) error { return scanEvalTrialDest(tr, dest) }}
	case "FinishEvalRun":
		if db.finishRunErr != nil {
			err := db.finishRunErr
			return stateFakeRow{scan: func(...any) error { return err }}
		}
		if db.finishRunZero {
			return stateFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		r := *db.runRow
		r.Status = args[2].(string)
		r.Summary = slices.Clone(args[3].([]byte))
		r.FinishedAt = db.now
		r.UpdatedAt = db.now
		db.mu.Lock()
		db.lastFinishedRun = r
		db.mu.Unlock()
		return stateFakeRow{scan: func(dest ...any) error { return scanFakeEvalRun(r, dest) }}
	}
	return stateFakeRow{scan: func(...any) error { return errors.New("unexpected QueryRow: " + query) }}
}

func (db *finishRunFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	name := db.record(query)
	switch name {
	case "ListEvalTrialsByRun":
		if db.listTrialsErr != nil {
			return nil, db.listTrialsErr
		}
		rows := db.trialRows
		return &fakeFuncRows{
			count: len(rows),
			idx:   -1,
			scan:  func(i int, dest ...any) error { return scanEvalTrialDest(rows[i], dest) },
		}, nil
	case "ListEphemeralLeasesByInstances":
		if db.listLeasesErr != nil {
			return nil, db.listLeasesErr
		}
		instIDs := args[1].([]string)
		db.mu.Lock()
		db.lastLeaseInstIDs = slices.Clone(instIDs)
		db.mu.Unlock()
		matched := make([]sqlc.ListEphemeralLeasesByInstancesRow, 0, len(instIDs))
		for _, id := range instIDs {
			if l, ok := db.leases[id]; ok {
				matched = append(matched, sqlc.ListEphemeralLeasesByInstancesRow{
					InstanceID: l.InstanceID,
					OwnerKind:  l.OwnerKind,
					OwnerRefID: l.OwnerRefID,
				})
			}
		}
		return &fakeFuncRows{
			count: len(matched),
			idx:   -1,
			scan: func(i int, dest ...any) error {
				*dest[0].(*string) = matched[i].InstanceID
				*dest[1].(*string) = matched[i].OwnerKind
				*dest[2].(*string) = matched[i].OwnerRefID
				return nil
			},
		}, nil
	case "SummarizeInstanceLLMLedgerForEvalBatch":
		if db.ledgerBatchErr != nil {
			return nil, db.ledgerBatchErr
		}
		instIDs := args[1].([]string)
		db.mu.Lock()
		db.lastLedgerInstIDs = slices.Clone(instIDs)
		db.mu.Unlock()
		type row struct {
			instID string
			s      finishRunFakeLedger
		}
		matched := make([]row, 0, len(instIDs))
		for _, id := range instIDs {
			if s, ok := db.ledgers[id]; ok && s.hasEventRow {
				matched = append(matched, row{instID: id, s: s})
			}
		}
		return &fakeFuncRows{
			count: len(matched),
			idx:   -1,
			scan: func(i int, dest ...any) error {
				cost := matched[i].s.totalCostAmount
				if cost == "" {
					cost = "0"
				}
				*dest[0].(*string) = matched[i].instID
				*dest[1].(*int64) = matched[i].s.requestCount
				*dest[2].(*int64) = matched[i].s.inputTokens
				*dest[3].(*int64) = matched[i].s.outputTokens
				*dest[4].(*int64) = matched[i].s.cacheReadTokens
				*dest[5].(*int64) = matched[i].s.cacheWriteTokens
				*dest[6].(*int64) = matched[i].s.reasoningTokens
				*dest[7].(*int64) = matched[i].s.totalLatencyMs
				*dest[8].(*string) = cost
				*dest[9].(*int64) = matched[i].s.errorCount
				return nil
			},
		}, nil
	case "SummarizeInstanceLLMAttemptsForEvalBatch":
		if db.attemptBatchErr != nil {
			return nil, db.attemptBatchErr
		}
		instIDs := args[1].([]string)
		db.mu.Lock()
		db.lastAttemptInstIDs = slices.Clone(instIDs)
		db.mu.Unlock()
		type row struct {
			instID string
			s      finishRunFakeLedger
		}
		matched := make([]row, 0, len(instIDs))
		for _, id := range instIDs {
			if s, ok := db.ledgers[id]; ok && s.hasAttemptRow {
				matched = append(matched, row{instID: id, s: s})
			}
		}
		return &fakeFuncRows{
			count: len(matched),
			idx:   -1,
			scan: func(i int, dest ...any) error {
				*dest[0].(*string) = matched[i].instID
				*dest[1].(*int64) = matched[i].s.attemptCount
				*dest[2].(*int64) = matched[i].s.failoverCount
				return nil
			},
		}, nil
	case "FinishEvalTrialsBatch":
		if db.finishBatchErr != nil {
			return nil, db.finishBatchErr
		}
		status := args[0].(string)
		blockReason := args[1].(string)
		graderJSON := args[2].([]byte)
		ids := args[4].([]string)
		ledgers := args[5].([]string)
		db.mu.Lock()
		db.lastBatchTrialIDs = slices.Clone(ids)
		db.mu.Unlock()
		updated := make([]sqlc.EvalTrial, 0, len(ids))
		for i, id := range ids {
			if _, raced := db.raceLatest[id]; raced || db.raceDeleted[id] {
				continue
			}
			if tr, ok := db.trialsByID[id]; ok {
				u := applyFakeTrialUpdate(tr, status, blockReason, graderJSON, []byte(ledgers[i]), db.now)
				db.mu.Lock()
				db.updatedTrialByID[id] = u
				db.mu.Unlock()
				updated = append(updated, u)
			}
		}
		slices.Reverse(updated)
		return &fakeFuncRows{
			count: len(updated),
			idx:   -1,
			scan:  func(i int, dest ...any) error { return scanEvalTrialDest(updated[i], dest) },
		}, nil
	case "GetEvalTrialsByIDs":
		if db.getTrialsByIDsErr != nil {
			return nil, db.getTrialsByIDsErr
		}
		ids := args[1].([]string)
		matched := make([]sqlc.EvalTrial, 0, len(ids))
		for _, id := range ids {
			if db.raceDeleted[id] {
				continue
			}
			if latest, ok := db.raceLatest[id]; ok {
				matched = append(matched, latest)
				continue
			}
			if tr, ok := db.trialsByID[id]; ok {
				matched = append(matched, tr)
			}
		}
		return &fakeFuncRows{
			count: len(matched),
			idx:   -1,
			scan:  func(i int, dest ...any) error { return scanEvalTrialDest(matched[i], dest) },
		}, nil
	}
	return nil, errors.New("unexpected Query: " + query)
}

func (db *finishRunFakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	name := db.record(query)
	if name == "InsertAuditLog" {
		if db.auditErr != nil {
			return pgconn.CommandTag{}, db.auditErr
		}
		db.mu.Lock()
		db.lastAuditAction, _ = args[7].(string)
		db.lastAuditParamsRaw, _ = args[10].([]byte)
		db.mu.Unlock()
		return pgconn.CommandTag{}, nil
	}
	return pgconn.CommandTag{}, errors.New("unexpected Exec: " + query)
}

type finishRunFakeStore struct {
	db         *finishRunFakeDB
	committed  int
	rolledBack int
}

func (s *finishRunFakeStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *finishRunFakeStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	if err := fn(sqlc.New(s.db), nil); err != nil {
		s.rolledBack++
		return err
	}
	s.committed++
	return nil
}

type recordingProvisioner struct {
	calls     []string
	retByID   map[string]bool
	errByID   map[string]error
	defaultOk bool
}

func (p *recordingProvisioner) ProvisionTrialInstance(context.Context, *sqlc.Queries, pgx.Tx, TrialInstanceRequest) (string, error) {
	return "ins_rec", nil
}

func (p *recordingProvisioner) ReleaseTrialInstance(_ context.Context, _ *sqlc.Queries, _ pgx.Tx, tenantID, instanceID, trialID string) (bool, error) {
	p.calls = append(p.calls, fmt.Sprintf("%s:%s:%s", tenantID, instanceID, trialID))
	if err, ok := p.errByID[trialID]; ok {
		return false, err
	}
	if v, ok := p.retByID[trialID]; ok {
		return v, nil
	}
	return p.defaultOk, nil
}

type batchRecordingProvisioner struct {
	singleCalls []string
	batchCalls  [][]TrialInstanceRelease
	batchTenant string
	batchReturn int
	batchErr    error
	useCount    bool
}

func (p *batchRecordingProvisioner) ProvisionTrialInstance(context.Context, *sqlc.Queries, pgx.Tx, TrialInstanceRequest) (string, error) {
	return "ins_batch_rec", nil
}

func (p *batchRecordingProvisioner) ReleaseTrialInstance(_ context.Context, _ *sqlc.Queries, _ pgx.Tx, tenantID, instanceID, trialID string) (bool, error) {
	p.singleCalls = append(p.singleCalls, fmt.Sprintf("%s:%s:%s", tenantID, instanceID, trialID))
	return true, nil
}

func (p *batchRecordingProvisioner) ReleaseTrialInstances(_ context.Context, _ *sqlc.Queries, _ pgx.Tx, tenantID string, items []TrialInstanceRelease) (int, error) {
	p.batchTenant = tenantID
	p.batchCalls = append(p.batchCalls, slices.Clone(items))
	if p.batchErr != nil {
		return 0, p.batchErr
	}
	if p.useCount {
		return p.batchReturn, nil
	}
	return len(items), nil
}

func TestFinishRunUsesBatchProvisionerWhenSupported(t *testing.T) {
	t.Parallel()
	arms := []ArmSpec{
		{ArmKey: "arm-a", RouteGroupID: "mrg_arm-a", AgentVersion: "1.0"},
		{ArmKey: "arm-b", RouteGroupID: "mrg_arm-b", AgentVersion: "2.0"},
	}

	t.Run("batches_bound_reconciled_trials_and_records_exact_audit_count", func(t *testing.T) {
		t.Parallel()
		trials := []sqlc.EvalTrial{
			makeTestTrial("evt_1", "arm-a", TrialStatusRunning, "ins_1", DriveStateRunning),
			makeTestTrial("evt_2", "arm-b", TrialStatusQueued, "ins_2", DriveStateQueued),
			makeTestTrial("evt_3", "arm-a", TrialStatusRunning, "ins_3", DriveStateRunning),
			makeTestTrial("evt_raced", "arm-b", TrialStatusRunning, "ins_raced", DriveStateRunning),
			makeTestTrial("evt_unbound", "arm-a", TrialStatusRunning, "ins_unbound", DriveStateRunning),
			makeTestTrial("evt_no_inst", "arm-b", TrialStatusRunning, "", DriveStateNone),
		}
		db := newFinishRunFakeDB(makeTestRunningRun(arms), trials)
		for _, pair := range [][2]string{
			{"ins_1", "evt_1"},
			{"ins_2", "evt_2"},
			{"ins_3", "evt_3"},
			{"ins_raced", "evt_raced"},
		} {
			db.leases[pair[0]] = sqlc.EphemeralInstanceLease{
				ID: "eil_" + pair[1], TenantID: "tnt_1", InstanceID: pair[0],
				OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: pair[1],
			}
		}
		racedDone := makeTestTrial("evt_raced", "arm-b", TrialStatusPassed, "ins_raced", DriveStateCompleted)
		racedDone.GraderResults = []byte(`{"passed":true}`)
		db.raceLatest["evt_raced"] = racedDone

		prov := &batchRecordingProvisioner{useCount: true, batchReturn: 2}
		st := &finishRunFakeStore{db: db}
		svc := NewService(Options{Store: st, Provisioner: prov, Audit: audit.NewRecorder(clock.Real{})})
		run, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1")
		if err != nil {
			t.Fatalf("FinishRun: %v", err)
		}
		if run.Status != RunStatusCompleted {
			t.Fatalf("status = %q, want completed", run.Status)
		}
		if len(prov.singleCalls) != 0 {
			t.Fatalf("expected 0 single ReleaseTrialInstance calls, got %v", prov.singleCalls)
		}
		if len(prov.batchCalls) != 1 || prov.batchTenant != "tnt_1" {
			t.Fatalf("batchCalls = %v tenant = %q, want 1 batch call for tnt_1", prov.batchCalls, prov.batchTenant)
		}
		wantItems := []TrialInstanceRelease{
			{InstanceID: "ins_1", TrialID: "evt_1"},
			{InstanceID: "ins_2", TrialID: "evt_2"},
			{InstanceID: "ins_3", TrialID: "evt_3"},
		}
		if !reflect.DeepEqual(prov.batchCalls[0], wantItems) {
			t.Fatalf("batch items = %+v, want %+v", prov.batchCalls[0], wantItems)
		}
		var auditParams map[string]any
		if err := json.Unmarshal(db.lastAuditParamsRaw, &auditParams); err != nil {
			t.Fatalf("unmarshal audit params: %v", err)
		}
		if db.lastAuditAction != "finishEvalRun" {
			t.Fatalf("audit action = %q, want finishEvalRun", db.lastAuditAction)
		}
		if got := int(auditParams["reconciled_trials"].(float64)); got != 5 {
			t.Fatalf("audit reconciled_trials = %d, want 5", got)
		}
		if got := int(auditParams["released_instances"].(float64)); got != 2 {
			t.Fatalf("audit released_instances = %d, want 2", got)
		}
	})

	t.Run("skips_batch_provisioner_when_no_bound_reconciled_trials", func(t *testing.T) {
		t.Parallel()
		trials := []sqlc.EvalTrial{
			makeTestTrial("evt_1", "arm-a", TrialStatusRunning, "ins_1", DriveStateRunning),
			makeTestTrial("evt_2", "arm-b", TrialStatusRunning, "", DriveStateNone),
		}
		db := newFinishRunFakeDB(makeTestRunningRun(arms), trials)
		prov := &batchRecordingProvisioner{}
		svc := NewService(Options{Store: &finishRunFakeStore{db: db}, Provisioner: prov})
		if _, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1"); err != nil {
			t.Fatalf("FinishRun: %v", err)
		}
		if len(prov.batchCalls) != 0 || len(prov.singleCalls) != 0 {
			t.Fatalf("expected 0 provisioner calls, got batch=%v single=%v", prov.batchCalls, prov.singleCalls)
		}
	})

	t.Run("batch_provisioner_error_rolls_back_tx", func(t *testing.T) {
		t.Parallel()
		trials := []sqlc.EvalTrial{
			makeTestTrial("evt_1", "arm-a", TrialStatusRunning, "ins_1", DriveStateRunning),
			makeTestTrial("evt_2", "arm-b", TrialStatusRunning, "ins_2", DriveStateRunning),
		}
		db := newFinishRunFakeDB(makeTestRunningRun(arms), trials)
		for _, tr := range trials {
			db.leases[tr.InstanceID.String] = sqlc.EphemeralInstanceLease{
				ID: "eil_" + tr.ID, TenantID: "tnt_1", InstanceID: tr.InstanceID.String,
				OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: tr.ID,
			}
		}
		boom := errors.New("batch release failed")
		prov := &batchRecordingProvisioner{batchErr: boom}
		st := &finishRunFakeStore{db: db}
		svc := NewService(Options{Store: st, Provisioner: prov, Audit: audit.NewRecorder(clock.Real{})})
		_, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1")
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if st.committed != 0 || st.rolledBack != 1 {
			t.Fatalf("tx committed=%d rolledBack=%d, want 0/1", st.committed, st.rolledBack)
		}
	})
}

func makeTestRunningRun(arms []ArmSpec) sqlc.EvalRun {
	armsJSON, _ := json.Marshal(arms)
	return sqlc.EvalRun{
		ID:          "evr_1",
		TenantID:    "tnt_1",
		SuiteID:     "evs_1",
		RunKind:     RunKindAgentEval,
		VerdictMode: VerdictModeAdvisory,
		Status:      RunStatusRunning,
		Arms:        armsJSON,
		Summary:     []byte(`{}`),
		CreatedBy:   "usr_1",
	}
}

func makeTestTrial(id, armKey, status, instanceID, driveState string) sqlc.EvalTrial {
	tr := sqlc.EvalTrial{
		ID:             id,
		TenantID:       "tnt_1",
		RunID:          "evr_1",
		SuiteID:        "evs_1",
		RunKind:        RunKindAgentEval,
		ArmKey:         armKey,
		TargetID:       "tgt_1",
		RouteGroupID:   "mrg_" + armKey,
		AgentVersion:   "1.0",
		MaxConcurrency: 1,
		Status:         status,
		GraderResults:  []byte(`{}`),
		LedgerSummary:  []byte(`{}`),
		TaskSpec:       []byte(`{}`),
		DriveState:     driveState,
	}
	if instanceID != "" {
		tr.InstanceID = pgtype.Text{String: instanceID, Valid: true}
	}
	return tr
}

func TestFinishRunBatchSQLQueryCountsAndScaling(t *testing.T) {
	t.Parallel()
	arms := []ArmSpec{
		{ArmKey: "arm-a", RouteGroupID: "mrg_arm-a", AgentVersion: "1.0"},
		{ArmKey: "arm-b", RouteGroupID: "mrg_arm-b", AgentVersion: "2.0"},
	}

	for _, tc := range []struct {
		name        string
		open        int
		terminal    int
		wantQueries int64
	}{
		{name: "N0_empty", open: 0, terminal: 0, wantQueries: 4},
		{name: "N1_single_fast_path", open: 1, terminal: 0, wantQueries: 8},
		{name: "N2_min_batch", open: 2, terminal: 0, wantQueries: 8},
		{name: "N50_open_batch", open: 50, terminal: 0, wantQueries: 8},
		{name: "N200_open_batch", open: 200, terminal: 0, wantQueries: 8},
		{name: "N50_already_terminal", open: 0, terminal: 50, wantQueries: 4},
		{name: "Mixed_20_open_30_terminal", open: 20, terminal: 30, wantQueries: 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			trials := make([]sqlc.EvalTrial, 0, tc.open+tc.terminal)
			for i := range tc.open {
				status := TrialStatusRunning
				if i%2 == 0 {
					status = TrialStatusQueued
				}
				trials = append(trials, makeTestTrial(
					fmt.Sprintf("evt_o_%04d", i),
					arms[i%len(arms)].ArmKey,
					status,
					fmt.Sprintf("ins_o_%04d", i),
					DriveStateRunning,
				))
			}
			passedGrader, _ := json.Marshal(GraderResults{Passed: true})
			passedLedger, _ := json.Marshal(LedgerSummary{RequestCount: 1, InputTokens: 50, TotalLatencyMS: 100, TotalCostAmount: "0.01"})
			for i := range tc.terminal {
				tr := makeTestTrial(fmt.Sprintf("evt_t_%04d", i), arms[i%len(arms)].ArmKey, TrialStatusPassed, "", DriveStateCompleted)
				tr.GraderResults = passedGrader
				tr.LedgerSummary = passedLedger
				trials = append(trials, tr)
			}

			db := newFinishRunFakeDB(makeTestRunningRun(arms), trials)
			for i := range tc.open {
				instID := fmt.Sprintf("ins_o_%04d", i)
				tid := fmt.Sprintf("evt_o_%04d", i)
				db.leases[instID] = sqlc.EphemeralInstanceLease{
					ID: "eil_" + tid, TenantID: "tnt_1", InstanceID: instID,
					OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: tid,
				}
				db.ledgers[instID] = finishRunFakeLedger{
					hasEventRow:     true,
					hasAttemptRow:   true,
					requestCount:    2,
					inputTokens:     100,
					outputTokens:    50,
					totalLatencyMs:  300,
					totalCostAmount: "0.02",
					attemptCount:    3,
					failoverCount:   1,
				}
			}

			st := &finishRunFakeStore{db: db}
			svc := NewService(Options{Store: st, Audit: audit.NewRecorder(clock.Real{})})
			run, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1")
			if err != nil {
				t.Fatalf("FinishRun: %v", err)
			}
			if run.Status != RunStatusCompleted {
				t.Fatalf("status = %q, want completed", run.Status)
			}
			if got := db.sqlQueries.Load(); got != tc.wantQueries {
				t.Fatalf("sql queries = %d, want %d (sequence=%v)", got, tc.wantQueries, db.queryNames)
			}
			if st.committed != 1 || st.rolledBack != 0 {
				t.Fatalf("tx state committed=%d rolledBack=%d", st.committed, st.rolledBack)
			}
			var totalInfra, totalPassed int
			var totalTokens, totalFailovers int64
			for _, a := range run.Summary.Arms {
				totalInfra += a.TrialsInfraErr
				totalPassed += a.TrialsPassed
				totalTokens += a.TotalTokens
				totalFailovers += a.TotalFailovers
			}
			if totalInfra != tc.open || totalPassed != tc.terminal {
				t.Fatalf("arm totals infra=%d passed=%d, want %d/%d", totalInfra, totalPassed, tc.open, tc.terminal)
			}
			wantTokens := int64(tc.open*150 + tc.terminal*50)
			if totalTokens != wantTokens || totalFailovers != int64(tc.open) {
				t.Fatalf("tokens=%d failovers=%d, want %d/%d", totalTokens, totalFailovers, wantTokens, tc.open)
			}
			if tc.open > 0 {
				for i := range tc.open {
					tid := fmt.Sprintf("evt_o_%04d", i)
					u, ok := db.updatedTrialByID[tid]
					if !ok {
						t.Fatalf("missing updated trial %s", tid)
					}
					if u.Status != TrialStatusInfraError || u.BlockReason != finishRunIncompleteReason || u.DriveState != DriveStateFailed {
						t.Fatalf("trial %s state mismatch: status=%q reason=%q drive=%q", tid, u.Status, u.BlockReason, u.DriveState)
					}
				}
			}
		})
	}
}

func TestFinishRunBatchLeaseBindingAndLedgerDefaultsBoundaryMatrix(t *testing.T) {
	t.Parallel()
	arms := []ArmSpec{{ArmKey: "arm-a", RouteGroupID: "mrg_arm-a", AgentVersion: "1.0"}}

	t.Run("mixed_lease_states_shared_instance_and_zero_row_defaults", func(t *testing.T) {
		t.Parallel()
		trials := []sqlc.EvalTrial{
			makeTestTrial("evt_no_inst", "arm-a", TrialStatusQueued, "", DriveStateNone),
			makeTestTrial("evt_no_lease", "arm-a", TrialStatusRunning, "ins_no_lease", DriveStateQueued),
			makeTestTrial("evt_rv_lease", "arm-a", TrialStatusRunning, "ins_rv", DriveStateWaitingSandbox),
			makeTestTrial("evt_wrong_owner", "arm-a", TrialStatusRunning, "ins_shared", DriveStateRunning),
			makeTestTrial("evt_shared_owner", "arm-a", TrialStatusRunning, "ins_shared", DriveStateRunning),
			makeTestTrial("evt_bound_zero_rows", "arm-a", TrialStatusRunning, "ins_zero", DriveStateRunning),
			makeTestTrial("evt_bound_attempts_only", "arm-a", TrialStatusRunning, "ins_att_only", DriveStateRunning),
			makeTestTrial("evt_bound_full", "arm-a", TrialStatusRunning, "ins_full", DriveStateCompleted),
		}
		db := newFinishRunFakeDB(makeTestRunningRun(arms), trials)
		db.leases["ins_rv"] = sqlc.EphemeralInstanceLease{
			ID: "eil_rv", TenantID: "tnt_1", InstanceID: "ins_rv",
			OwnerKind: domain.EphemeralOwnerRuntimeVerification, OwnerRefID: "evt_rv_lease",
		}
		db.leases["ins_shared"] = sqlc.EphemeralInstanceLease{
			ID: "eil_sh", TenantID: "tnt_1", InstanceID: "ins_shared",
			OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_shared_owner",
		}
		db.leases["ins_zero"] = sqlc.EphemeralInstanceLease{
			ID: "eil_z", TenantID: "tnt_1", InstanceID: "ins_zero",
			OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_bound_zero_rows",
		}
		db.leases["ins_att_only"] = sqlc.EphemeralInstanceLease{
			ID: "eil_a", TenantID: "tnt_1", InstanceID: "ins_att_only",
			OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_bound_attempts_only",
		}
		db.leases["ins_full"] = sqlc.EphemeralInstanceLease{
			ID: "eil_f", TenantID: "tnt_1", InstanceID: "ins_full",
			OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_bound_full",
		}
		db.ledgers["ins_shared"] = finishRunFakeLedger{
			hasEventRow: true, hasAttemptRow: true,
			requestCount: 1, inputTokens: 70, outputTokens: 30, totalLatencyMs: 250, totalCostAmount: "0.015",
			attemptCount: 1, failoverCount: 0,
		}
		db.ledgers["ins_att_only"] = finishRunFakeLedger{
			hasEventRow: false, hasAttemptRow: true,
			attemptCount: 2, failoverCount: 1,
		}
		db.ledgers["ins_full"] = finishRunFakeLedger{
			hasEventRow: true, hasAttemptRow: true,
			requestCount: 4, errorCount: 1, inputTokens: 200, outputTokens: 100, cacheReadTokens: 20, cacheWriteTokens: 10, reasoningTokens: 30,
			totalLatencyMs: 900, totalCostAmount: "0.125", attemptCount: 5, failoverCount: 2,
		}

		prov := &recordingProvisioner{
			defaultOk: true,
			retByID:   map[string]bool{"evt_bound_zero_rows": false},
		}
		st := &finishRunFakeStore{db: db}
		svc := NewService(Options{Store: st, Provisioner: prov, Audit: audit.NewRecorder(clock.Real{})})
		run, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1")
		if err != nil {
			t.Fatalf("FinishRun: %v", err)
		}
		if run.Status != RunStatusCompleted {
			t.Fatalf("status = %q, want completed", run.Status)
		}
		if db.sqlQueries.Load() != 8 {
			t.Fatalf("sqlQueries = %d, want 8 (%v)", db.sqlQueries.Load(), db.queryNames)
		}
		if want := []string{"ins_no_lease", "ins_rv", "ins_shared", "ins_zero", "ins_att_only", "ins_full"}; !reflect.DeepEqual(db.lastLeaseInstIDs, want) {
			t.Fatalf("deduped lease instIDs = %v, want %v", db.lastLeaseInstIDs, want)
		}
		if want := []string{"ins_shared", "ins_zero", "ins_att_only", "ins_full"}; !reflect.DeepEqual(db.lastLedgerInstIDs, want) {
			t.Fatalf("bound ledger instIDs = %v, want %v", db.lastLedgerInstIDs, want)
		}
		wantProvCalls := []string{
			"tnt_1:ins_shared:evt_shared_owner",
			"tnt_1:ins_zero:evt_bound_zero_rows",
			"tnt_1:ins_att_only:evt_bound_attempts_only",
			"tnt_1:ins_full:evt_bound_full",
		}
		if !reflect.DeepEqual(prov.calls, wantProvCalls) {
			t.Fatalf("ReleaseTrialInstance calls = %v, want %v", prov.calls, wantProvCalls)
		}

		decodeLedger := func(trialID string) LedgerSummary {
			t.Helper()
			u, ok := db.updatedTrialByID[trialID]
			if !ok {
				t.Fatalf("missing updated trial %s", trialID)
			}
			var ls LedgerSummary
			if err := json.Unmarshal(u.LedgerSummary, &ls); err != nil {
				t.Fatalf("unmarshal ledger for %s: %v", trialID, err)
			}
			return ls
		}
		for _, unboundID := range []string{"evt_no_inst", "evt_no_lease", "evt_rv_lease", "evt_wrong_owner"} {
			if got := decodeLedger(unboundID); got != (LedgerSummary{}) {
				t.Fatalf("unbound trial %s ledger = %+v, want zero struct", unboundID, got)
			}
		}
		if got := decodeLedger("evt_bound_zero_rows"); got != (LedgerSummary{TotalCostAmount: "0"}) {
			t.Fatalf("evt_bound_zero_rows ledger = %+v, want TotalCostAmount=0", got)
		}
		if got := decodeLedger("evt_bound_attempts_only"); got != (LedgerSummary{AttemptCount: 2, FailoverCount: 1, TotalCostAmount: "0"}) {
			t.Fatalf("evt_bound_attempts_only ledger = %+v", got)
		}
		if got := decodeLedger("evt_shared_owner"); got.InputTokens != 70 || got.TotalCostAmount != "0.015" {
			t.Fatalf("evt_shared_owner ledger = %+v", got)
		}
		if got := decodeLedger("evt_bound_full"); got.RequestCount != 4 || got.ErrorCount != 1 || got.FailoverCount != 2 || got.TotalCostAmount != "0.125" {
			t.Fatalf("evt_bound_full ledger = %+v", got)
		}
		if db.updatedTrialByID["evt_no_inst"].DriveState != DriveStateNone {
			t.Fatalf("DriveStateNone should stay empty, got %q", db.updatedTrialByID["evt_no_inst"].DriveState)
		}
		if db.updatedTrialByID["evt_bound_full"].DriveState != DriveStateCompleted {
			t.Fatalf("DriveStateCompleted should stay completed, got %q", db.updatedTrialByID["evt_bound_full"].DriveState)
		}
		if len(run.Summary.Arms) != 1 || run.Summary.Arms[0].TotalCostAmount != "0.14" || run.Summary.Arms[0].TotalFailovers != 3 || run.Summary.Arms[0].TotalTokens != 460 {
			t.Fatalf("unexpected arm summary: %+v", run.Summary.Arms)
		}
	})

	t.Run("all_open_without_instances_skips_lease_and_ledger_queries", func(t *testing.T) {
		t.Parallel()
		trials := []sqlc.EvalTrial{
			makeTestTrial("evt_1", "arm-a", TrialStatusQueued, "", DriveStateNone),
			makeTestTrial("evt_2", "arm-a", TrialStatusRunning, "", DriveStateNone),
			makeTestTrial("evt_3", "arm-a", TrialStatusRunning, "", DriveStateNone),
		}
		db := newFinishRunFakeDB(makeTestRunningRun(arms), trials)
		svc := NewService(Options{Store: &finishRunFakeStore{db: db}, Audit: audit.NewRecorder(clock.Real{})})
		if _, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1"); err != nil {
			t.Fatalf("FinishRun: %v", err)
		}
		if got := db.sqlQueries.Load(); got != 5 {
			t.Fatalf("sqlQueries = %d, want 5 (%v)", got, db.queryNames)
		}
	})

	t.Run("all_open_unbound_instances_skips_ledger_queries", func(t *testing.T) {
		t.Parallel()
		trials := []sqlc.EvalTrial{
			makeTestTrial("evt_1", "arm-a", TrialStatusRunning, "ins_1", DriveStateNone),
			makeTestTrial("evt_2", "arm-a", TrialStatusRunning, "ins_2", DriveStateNone),
		}
		db := newFinishRunFakeDB(makeTestRunningRun(arms), trials)
		svc := NewService(Options{Store: &finishRunFakeStore{db: db}, Audit: audit.NewRecorder(clock.Real{})})
		if _, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1"); err != nil {
			t.Fatalf("FinishRun: %v", err)
		}
		if got := db.sqlQueries.Load(); got != 6 {
			t.Fatalf("sqlQueries = %d, want 6 (%v)", got, db.queryNames)
		}
	})
}

func TestFinishRunBatchConcurrentCompletionAndVerdictAggregation(t *testing.T) {
	t.Parallel()
	arms := []ArmSpec{{ArmKey: "arm-a", RouteGroupID: "mrg_arm-a", AgentVersion: "1.0"}}

	t.Run("single_raced_trial_uses_GetEvalTrial_and_skips_release", func(t *testing.T) {
		t.Parallel()
		trials := []sqlc.EvalTrial{
			makeTestTrial("evt_1", "arm-a", TrialStatusRunning, "ins_1", DriveStateRunning),
			makeTestTrial("evt_2", "arm-a", TrialStatusRunning, "ins_2", DriveStateRunning),
			makeTestTrial("evt_3", "arm-a", TrialStatusRunning, "ins_3", DriveStateRunning),
		}
		db := newFinishRunFakeDB(makeTestRunningRun(arms), trials)
		for i, tr := range trials {
			db.leases[tr.InstanceID.String] = sqlc.EphemeralInstanceLease{
				ID: fmt.Sprintf("eil_%d", i), TenantID: "tnt_1", InstanceID: tr.InstanceID.String,
				OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: tr.ID,
			}
		}
		passed := makeTestTrial("evt_2", "arm-a", TrialStatusPassed, "ins_2", DriveStateCompleted)
		passed.GraderResults = []byte(`{"passed":true}`)
		passed.LedgerSummary = []byte(`{"request_count":5,"input_tokens":500,"total_latency_ms":600,"total_cost_amount":"0.5"}`)
		db.raceLatest["evt_2"] = passed

		prov := &recordingProvisioner{defaultOk: true}
		svc := NewService(Options{Store: &finishRunFakeStore{db: db}, Provisioner: prov, Audit: audit.NewRecorder(clock.Real{})})
		run, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1")
		if err != nil {
			t.Fatalf("FinishRun: %v", err)
		}
		if run.Status != RunStatusCompleted {
			t.Fatalf("status = %q, want completed", run.Status)
		}
		if got := db.sqlQueries.Load(); got != 9 {
			t.Fatalf("sqlQueries = %d, want 9 (%v)", got, db.queryNames)
		}
		if !slices.Contains(db.queryNames, "GetEvalTrial") || slices.Contains(db.queryNames, "GetEvalTrialsByIDs") {
			t.Fatalf("expected single-row GetEvalTrial fallback, got %v", db.queryNames)
		}
		if want := []string{"tnt_1:ins_1:evt_1", "tnt_1:ins_3:evt_3"}; !reflect.DeepEqual(prov.calls, want) {
			t.Fatalf("prov.calls = %v, want %v", prov.calls, want)
		}
		a := run.Summary.Arms[0]
		if a.TrialsTotal != 3 || a.TrialsPassed != 1 || a.TrialsInfraErr != 2 || a.TotalTokens != 500 || a.TotalCostAmount != "0.5" {
			t.Fatalf("unexpected arm comparison: %+v", a)
		}
	})

	t.Run("multiple_raced_trials_use_GetEvalTrialsByIDs_and_all_blocked_sets_run_blocked", func(t *testing.T) {
		t.Parallel()
		trials := []sqlc.EvalTrial{
			makeTestTrial("evt_already_blocked", "arm-a", TrialStatusBlocked, "", DriveStateFailed),
			makeTestTrial("evt_race_1", "arm-a", TrialStatusRunning, "ins_1", DriveStateRunning),
			makeTestTrial("evt_race_2", "arm-a", TrialStatusRunning, "ins_2", DriveStateRunning),
		}
		db := newFinishRunFakeDB(makeTestRunningRun(arms), trials)
		for _, id := range []string{"evt_race_1", "evt_race_2"} {
			b := makeTestTrial(id, "arm-a", TrialStatusBlocked, "", DriveStateFailed)
			b.BlockReason = domain.EvalBlockReasonApprovalRevoked
			b.GraderResults = []byte(`{"passed":false,"failure_reason":"revoked"}`)
			db.raceLatest[id] = b
		}

		prov := &recordingProvisioner{defaultOk: true}
		svc := NewService(Options{Store: &finishRunFakeStore{db: db}, Provisioner: prov, Audit: audit.NewRecorder(clock.Real{})})
		run, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1")
		if err != nil {
			t.Fatalf("FinishRun: %v", err)
		}
		if run.Status != RunStatusBlocked {
			t.Fatalf("status = %q, want blocked", run.Status)
		}
		if !slices.Contains(db.queryNames, "GetEvalTrialsByIDs") {
			t.Fatalf("expected GetEvalTrialsByIDs batch fallback, got %v", db.queryNames)
		}
		if len(prov.calls) != 0 {
			t.Fatalf("expected 0 release calls for raced trials, got %v", prov.calls)
		}
		if a := run.Summary.Arms[0]; a.TrialsTotal != 3 || a.TrialsBlocked != 3 || a.TrialsInfraErr != 0 {
			t.Fatalf("unexpected arm summary: %+v", a)
		}
	})

	t.Run("blocked_plus_infra_error_completes_run", func(t *testing.T) {
		t.Parallel()
		trials := []sqlc.EvalTrial{
			makeTestTrial("evt_blocked", "arm-a", TrialStatusBlocked, "", DriveStateFailed),
			makeTestTrial("evt_open_1", "arm-a", TrialStatusRunning, "", DriveStateRunning),
			makeTestTrial("evt_open_2", "arm-a", TrialStatusQueued, "", DriveStateQueued),
		}
		db := newFinishRunFakeDB(makeTestRunningRun(arms), trials)
		svc := NewService(Options{Store: &finishRunFakeStore{db: db}})
		run, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1")
		if err != nil {
			t.Fatalf("FinishRun: %v", err)
		}
		if run.Status != RunStatusCompleted {
			t.Fatalf("status = %q, want completed when infra_error mixed with blocked", run.Status)
		}
		if a := run.Summary.Arms[0]; a.TrialsBlocked != 1 || a.TrialsInfraErr != 2 {
			t.Fatalf("unexpected arm summary: %+v", a)
		}
	})

	t.Run("all_already_blocked_sets_run_blocked", func(t *testing.T) {
		t.Parallel()
		trials := []sqlc.EvalTrial{
			makeTestTrial("evt_b1", "arm-a", TrialStatusBlocked, "", DriveStateFailed),
			makeTestTrial("evt_b2", "arm-a", TrialStatusBlocked, "", DriveStateFailed),
		}
		db := newFinishRunFakeDB(makeTestRunningRun(arms), trials)
		svc := NewService(Options{Store: &finishRunFakeStore{db: db}})
		run, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1")
		if err != nil {
			t.Fatalf("FinishRun: %v", err)
		}
		if run.Status != RunStatusBlocked {
			t.Fatalf("status = %q, want blocked", run.Status)
		}
	})

	t.Run("single_open_trial_raced_to_blocked_sets_run_blocked", func(t *testing.T) {
		t.Parallel()
		trials := []sqlc.EvalTrial{
			makeTestTrial("evt_1", "arm-a", TrialStatusRunning, "ins_1", DriveStateRunning),
		}
		db := newFinishRunFakeDB(makeTestRunningRun(arms), trials)
		db.leases["ins_1"] = sqlc.EphemeralInstanceLease{
			ID: "eil_1", TenantID: "tnt_1", InstanceID: "ins_1",
			OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: "evt_1",
		}
		blocked := makeTestTrial("evt_1", "arm-a", TrialStatusBlocked, "ins_1", DriveStateFailed)
		blocked.GraderResults = []byte(`{"passed":false}`)
		db.raceLatest["evt_1"] = blocked
		prov := &recordingProvisioner{defaultOk: true}
		svc := NewService(Options{Store: &finishRunFakeStore{db: db}, Provisioner: prov})
		run, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1")
		if err != nil {
			t.Fatalf("FinishRun: %v", err)
		}
		if run.Status != RunStatusBlocked || len(prov.calls) != 0 {
			t.Fatalf("status=%q provCalls=%v, want blocked and 0 releases", run.Status, prov.calls)
		}
	})
}

func TestFinishRunBatchErrorPropagationAndRollback(t *testing.T) {
	t.Parallel()
	arms := []ArmSpec{{ArmKey: "arm-a", RouteGroupID: "mrg_arm-a", AgentVersion: "1.0"}}
	boom := errors.New("db boom")

	makeBoundDB := func() *finishRunFakeDB {
		trials := []sqlc.EvalTrial{
			makeTestTrial("evt_1", "arm-a", TrialStatusRunning, "ins_1", DriveStateRunning),
			makeTestTrial("evt_2", "arm-a", TrialStatusRunning, "ins_2", DriveStateRunning),
			makeTestTrial("evt_3", "arm-a", TrialStatusRunning, "ins_3", DriveStateRunning),
		}
		db := newFinishRunFakeDB(makeTestRunningRun(arms), trials)
		for i, tr := range trials {
			db.leases[tr.InstanceID.String] = sqlc.EphemeralInstanceLease{
				ID: fmt.Sprintf("eil_%d", i), TenantID: "tnt_1", InstanceID: tr.InstanceID.String,
				OwnerKind: domain.EphemeralOwnerAgentEval, OwnerRefID: tr.ID,
			}
		}
		return db
	}

	cases := []struct {
		name     string
		setup    func(db *finishRunFakeDB, prov *recordingProvisioner)
		wantErr  error
		wantCode errs.Code
	}{
		{
			name:     "run_not_found",
			setup:    func(db *finishRunFakeDB, _ *recordingProvisioner) { db.runRow = nil },
			wantCode: errs.CodeNotFound,
		},
		{
			name:    "list_trials_error",
			setup:   func(db *finishRunFakeDB, _ *recordingProvisioner) { db.listTrialsErr = boom },
			wantErr: boom,
		},
		{
			name:    "list_leases_batch_error",
			setup:   func(db *finishRunFakeDB, _ *recordingProvisioner) { db.listLeasesErr = boom },
			wantErr: boom,
		},
		{
			name:    "ledger_batch_error",
			setup:   func(db *finishRunFakeDB, _ *recordingProvisioner) { db.ledgerBatchErr = boom },
			wantErr: boom,
		},
		{
			name:    "attempts_batch_error",
			setup:   func(db *finishRunFakeDB, _ *recordingProvisioner) { db.attemptBatchErr = boom },
			wantErr: boom,
		},
		{
			name:    "finish_trials_batch_error",
			setup:   func(db *finishRunFakeDB, _ *recordingProvisioner) { db.finishBatchErr = boom },
			wantErr: boom,
		},
		{
			name: "single_missing_trial_deleted_returns_ErrNoRows",
			setup: func(db *finishRunFakeDB, _ *recordingProvisioner) {
				db.raceDeleted["evt_2"] = true
			},
			wantErr: pgx.ErrNoRows,
		},
		{
			name: "multi_missing_one_deleted_returns_ErrNoRows",
			setup: func(db *finishRunFakeDB, _ *recordingProvisioner) {
				db.raceLatest["evt_1"] = makeTestTrial("evt_1", "arm-a", TrialStatusPassed, "ins_1", DriveStateCompleted)
				db.raceDeleted["evt_2"] = true
			},
			wantErr: pgx.ErrNoRows,
		},
		{
			name: "multi_missing_query_error",
			setup: func(db *finishRunFakeDB, _ *recordingProvisioner) {
				db.raceLatest["evt_1"] = makeTestTrial("evt_1", "arm-a", TrialStatusPassed, "ins_1", DriveStateCompleted)
				db.raceLatest["evt_2"] = makeTestTrial("evt_2", "arm-a", TrialStatusPassed, "ins_2", DriveStateCompleted)
				db.getTrialsByIDsErr = boom
			},
			wantErr: boom,
		},
		{
			name: "provisioner_release_error_aborts_tx",
			setup: func(_ *finishRunFakeDB, prov *recordingProvisioner) {
				prov.errByID = map[string]error{"evt_2": boom}
			},
			wantErr: boom,
		},
		{
			name:     "finish_eval_run_race_invalid_state",
			setup:    func(db *finishRunFakeDB, _ *recordingProvisioner) { db.finishRunZero = true },
			wantCode: errs.CodeInvalidState,
		},
		{
			name:    "audit_error_rolls_back_tx",
			setup:   func(db *finishRunFakeDB, _ *recordingProvisioner) { db.auditErr = boom },
			wantErr: boom,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := makeBoundDB()
			prov := &recordingProvisioner{defaultOk: true}
			tc.setup(db, prov)
			st := &finishRunFakeStore{db: db}
			svc := NewService(Options{Store: st, Provisioner: prov, Audit: audit.NewRecorder(clock.Real{})})
			_, err := svc.FinishRun(context.Background(), "tnt_1", "evr_1", "usr_1")
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
				t.Fatalf("code = %s, want %s (err=%v)", errs.From(err).Code, tc.wantCode, err)
			}
			if st.committed != 0 || st.rolledBack != 1 {
				t.Fatalf("tx committed=%d rolledBack=%d, want 0/1", st.committed, st.rolledBack)
			}
		})
	}
}

func TestAgentEvalSQLPreservesSingleRowAndD144CallerKindInvariants(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "store", "queries", "agent_eval.sql"))
	if err != nil {
		t.Fatalf("read agent_eval.sql: %v", err)
	}
	content := string(raw)
	for _, required := range []string{
		"-- name: FinishEvalTrial :one",
		"-- name: SummarizeInstanceLLMLedgerForEval :one",
		"-- name: SummarizeInstanceLLMAttemptsForEval :one",
		"-- name: GetEvalTrialsByIDs :many",
		"-- name: FinishEvalTrialsBatch :many",
		"-- name: SummarizeInstanceLLMLedgerForEvalBatch :many",
		"-- name: SummarizeInstanceLLMAttemptsForEvalBatch :many",
	} {
		if !strings.Contains(content, required) {
			t.Fatalf("agent_eval.sql missing query header %q", required)
		}
	}
	for _, batchName := range []string{
		"-- name: SummarizeInstanceLLMLedgerForEvalBatch :many",
		"-- name: SummarizeInstanceLLMAttemptsForEvalBatch :many",
	} {
		idx := strings.Index(content, batchName)
		block := content[idx:]
		if next := strings.Index(block[len(batchName):], "-- name:"); next >= 0 {
			block = block[:len(batchName)+next]
		}
		if !strings.Contains(block, "caller_kind = 'instance'") || !strings.Contains(block, "GROUP BY instance_id") {
			t.Fatalf("%s missing D-144 caller_kind='instance' or GROUP BY instance_id:\n%s", batchName, block)
		}
	}
}
