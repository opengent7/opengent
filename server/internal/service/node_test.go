package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestTruncatePreservesUTF8(t *testing.T) {
	got := truncate("ab界", 4)
	if got != "ab" {
		t.Fatalf("truncate returned %q, want %q", got, "ab")
	}
	if !utf8.ValidString(got) {
		t.Fatal("truncate returned invalid UTF-8")
	}
}

func TestNormalizeRuntimesBoundsCountAndCopies(t *testing.T) {
	in := []string{"运行时"}
	out, err := normalizeRuntimes(in)
	if err != nil {
		t.Fatal(err)
	}
	out[0] = "changed"
	if in[0] != "运行时" {
		t.Fatal("normalizeRuntimes must copy the input slice")
	}
	tooMany := make([]string, maxSandboxRuntimes+1)
	if _, err := normalizeRuntimes(tooMany); err == nil {
		t.Fatal("normalizeRuntimes accepted too many runtimes")
	}
}

type blockingNodeDB struct {
	started chan struct{}
	once    sync.Once
}

func (d *blockingNodeDB) Exec(ctx context.Context, _ string, _ ...interface{}) (pgconn.CommandTag, error) {
	d.once.Do(func() { close(d.started) })
	<-ctx.Done()
	return pgconn.CommandTag{}, ctx.Err()
}

func (d *blockingNodeDB) Query(context.Context, string, ...interface{}) (pgx.Rows, error) {
	panic("unexpected query")
}

func (d *blockingNodeDB) QueryRow(context.Context, string, ...interface{}) pgx.Row {
	panic("unexpected query row")
}

type blockingNodeStore struct{ db *blockingNodeDB }

func (s *blockingNodeStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *blockingNodeStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *blockingNodeStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func (s *blockingNodeStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func TestNodeDisconnectedPropagatesCancellation(t *testing.T) {
	db := &blockingNodeDB{started: make(chan struct{})}
	svc := &NodeService{store: &blockingNodeStore{db: db}, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		svc.NodeDisconnected(ctx, "nod_test", time.Now())
		close(done)
	}()
	select {
	case <-db.started:
	case <-time.After(time.Second):
		t.Fatal("NodeDisconnected did not reach the store")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("NodeDisconnected did not return after context cancellation")
	}
}

type nodeResultProofDB struct {
	targetType       string
	targetAccessMode string
	opID             string
	verifiedCalls    int
	proof            *sqlc.RecordOperationNodeResultWithProofRow
	operation        sqlc.Operation
	dataCalls        int
	recordCalls      int
	casMiss          bool
	rolledBack       bool
}

func (d *nodeResultProofDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "MarkInstanceDataVerified") {
		d.dataCalls++
		if d.casMiss {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	if strings.Contains(query, "verified_delete_attempt_id") {
		d.verifiedCalls++
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.NewCommandTag("OK"), nil
}

func (d *nodeResultProofDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	panic("unexpected query")
}

func (d *nodeResultProofDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	if strings.Contains(query, "RecordOperationNodeResultWithProof") {
		d.recordCalls++
		if d.proof != nil {
			d.proof.NodeDataGeneration = args[3].(int32)
			d.proof.NodeDataOwnerOpID = args[4].(string)
			d.proof.NodeDataVerified = args[5].(bool)
			return nodeResultRow{value: *d.proof}
		}
		return nodeResultRow{value: sqlc.RecordOperationNodeResultWithProofRow{
			ID: d.opID, TenantID: "tnt_01test", InstanceID: "ins_01test", Type: lifecycle.OpPurge, Attempts: 1,
			NodeStorageAbsentVerified: true, Phase: "await_delete", DataClass: domain.DataClassEphemeral, DataGeneration: 2,
			TargetID: pgtype.Text{String: "tgt_01test", Valid: true},
		}}
	}
	if strings.Contains(query, "GetOperation") {
		return nodeResultRow{value: d.operation}
	}
	if strings.Contains(query, "execution_targets") {
		var et sqlc.ExecutionTarget
		et.ID = "tgt_01test"
		et.TenantID = "tnt_01test"
		et.Type = d.targetType
		et.AccessMode = d.targetAccessMode
		return nodeResultRow{value: et}
	}
	return nodeResultRow{err: pgx.ErrNoRows}
}

type nodeResultRow struct {
	value any
	err   error
}

func (r nodeResultRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	v := reflect.ValueOf(r.value)
	if v.NumField() != len(dest) {
		return errors.New("unexpected number of node result columns")
	}
	for i := range dest {
		field := reflect.ValueOf(dest[i]).Elem()
		if field.Type() != v.Field(i).Type() {
			return errors.New("unexpected node result column type")
		}
		field.Set(v.Field(i))
	}
	return nil
}

type nodeResultProofStore struct{ db *nodeResultProofDB }

func (s *nodeResultProofStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *nodeResultProofStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *nodeResultProofStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	err := fn(sqlc.New(s.db), nil)
	s.db.rolledBack = err != nil
	return err
}
func (s *nodeResultProofStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func TestNodeServiceResultExcludesK8sModeBFromTrustingNodeStorageProof(t *testing.T) {
	opID := ids.New(ids.Operation)
	cases := []struct {
		name       string
		targetType string
		accessMode string
		wantRecord int
	}{
		{name: "k8s_mode_b_excluded", targetType: "kubernetes", accessMode: AccessModeAPI, wantRecord: 0},
		{name: "k8s_mode_a_recorded", targetType: "kubernetes", accessMode: AccessModeAgent, wantRecord: 1},
		{name: "docker_node_recorded", targetType: "docker", accessMode: AccessModeAgent, wantRecord: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := &nodeResultProofDB{
				targetType:       tc.targetType,
				targetAccessMode: tc.accessMode,
				opID:             opID,
			}
			svc := &NodeService{store: &nodeResultProofStore{db: db}, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			err := svc.result(context.Background(), "nod_01test", &tunnelv1.OperationResult{
				OperationId:           opID + ".1",
				Ok:                    true,
				StorageAbsentVerified: true,
			})
			if err != nil {
				t.Fatalf("result: %v", err)
			}
			if db.verifiedCalls != tc.wantRecord {
				t.Fatalf("RecordEphemeralLeaseVerifiedAttempt calls = %d, want %d", db.verifiedCalls, tc.wantRecord)
			}
		})
	}
}

func TestNodeServiceResultDataReceipts(t *testing.T) {
	owner, opID := ids.New(ids.Operation), ids.New(ids.Operation)
	for _, tc := range []struct {
		name      string
		change    func(*nodeResultProofDB)
		wantCalls int
		rollback  bool
	}{
		{"initial generation", nil, 1, false},
		{"snapshot", func(d *nodeResultProofDB) { d.proof.Phase = "await_snapshot_ensure" }, 1, false},
		{"wrong phase", func(d *nodeResultProofDB) { d.proof.Phase = "await_stop" }, 0, true},
		{"ephemeral", func(d *nodeResultProofDB) { d.proof.DataClass = domain.DataClassEphemeral }, 0, true},
		{"late generation", func(d *nodeResultProofDB) { d.proof.DataGeneration++ }, 0, true},
		{"different owner", func(d *nodeResultProofDB) { d.proof.DataOwnerOpID = opID }, 0, true},
		{"missing receipt", func(d *nodeResultProofDB) { d.proof.NodeDataVerified = false; d.proof.NodeDataOwnerOpID = "" }, 0, true},
		{"cancelled", func(d *nodeResultProofDB) { d.operation.CancelRequestedAt.Valid = true }, 0, true},
		{"withdrawn", func(d *nodeResultProofDB) { d.operation.WithdrawReason = "cancelled" }, 0, true},
		{"lost CAS", func(d *nodeResultProofDB) { d.casMiss = true }, 1, true},
		{"legacy", func(d *nodeResultProofDB) {
			d.proof.NodeDataVerified = false
			d.proof.NodeDataOwnerOpID = ""
			d.proof.DataOwnerOpID = ""
		}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &nodeResultProofDB{proof: &sqlc.RecordOperationNodeResultWithProofRow{
				ID: opID, TenantID: "tnt_test", InstanceID: "ins_test", Type: lifecycle.OpStart, Phase: "await_ensure", Attempts: 1,
				DataClass: domain.DataClassDurable, DataOwnerOpID: owner, NodeDataOwnerOpID: owner, NodeDataVerified: true,
			}}
			if tc.change != nil {
				tc.change(db)
			}
			svc := &NodeService{store: &nodeResultProofStore{db: db}}
			err := svc.result(t.Context(), "nod_test", &tunnelv1.OperationResult{OperationId: opID + ".1", Ok: true, DataOwnerOpId: db.proof.NodeDataOwnerOpID, DataVerified: db.proof.NodeDataVerified})
			if err != nil || db.recordCalls != 1 || db.dataCalls != tc.wantCalls || db.rolledBack != tc.rollback {
				t.Fatalf("result error=%v records=%d verifications=%d rollback=%v", err, db.recordCalls, db.dataCalls, db.rolledBack)
			}
		})
	}
}

func TestNodeServiceResultRejectsMalformedReceipt(t *testing.T) {
	op := ids.New(ids.Operation)
	db := &nodeResultProofDB{}
	svc := &NodeService{store: &nodeResultProofStore{db: db}}
	for _, suffix := range []string{"", ".0", ".-1", ".+1", ".01", ".1.1", ".2147483648"} {
		if err := svc.result(t.Context(), "nod_test", &tunnelv1.OperationResult{OperationId: op + suffix, Ok: true}); err != nil {
			t.Fatal(err)
		}
	}
	for _, res := range []*tunnelv1.OperationResult{
		{Ok: true, DataVerified: true},
		{Ok: true, DataOwnerOpId: op},
		{Ok: true, DataGeneration: 1},
		{Ok: true, DataVerified: true, DataOwnerOpId: op + ".1"},
		{Ok: true, DataVerified: true, DataOwnerOpId: op, DataGeneration: -1},
		{DataVerified: true, DataOwnerOpId: op},
		{Ok: true, DataVerified: true, DataOwnerOpId: op, StorageAbsentVerified: true},
	} {
		res.OperationId = op + ".1"
		if err := svc.result(t.Context(), "nod_test", res); err != nil {
			t.Fatal(err)
		}
	}
	if db.recordCalls != 0 {
		t.Fatalf("malformed receipts reached storage %d times", db.recordCalls)
	}
}

func TestNodeServiceResultOnlyPreservesPreflightGrant(t *testing.T) {
	owner := ids.New(ids.Operation)
	for _, tc := range []struct {
		name, code, opID, receiptOwner string
		wantOwner                      string
	}{
		{"rejected grant", lifecycle.ReasonHostFirewallUnhealthy, owner, owner, owner},
		{"rejected verification", lifecycle.ReasonHostFirewallUnhealthy, owner, "", ""},
		{"different operation", lifecycle.ReasonHostFirewallUnhealthy, ids.New(ids.Operation), owner, ""},
		{"backend failure", "PROVIDER_ERROR", owner, owner, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &nodeResultProofDB{proof: &sqlc.RecordOperationNodeResultWithProofRow{
				ID: tc.opID, TenantID: "tnt_test", InstanceID: "ins_test", Type: lifecycle.OpCreate, Phase: "await_ensure", Attempts: 1,
				DataClass: domain.DataClassDurable, DataOwnerOpID: owner, NodeDataOwnerOpID: tc.receiptOwner,
			}}
			svc := &NodeService{store: &nodeResultProofStore{db: db}}
			err := svc.result(t.Context(), "nod_test", &tunnelv1.OperationResult{OperationId: tc.opID + ".1", ErrorCode: tc.code, DataOwnerOpId: tc.receiptOwner})
			if err != nil || db.rolledBack || db.proof.NodeDataOwnerOpID != tc.wantOwner || db.dataCalls != 0 {
				t.Fatalf("result error=%v owner=%q verified=%d rollback=%v", err, db.proof.NodeDataOwnerOpID, db.dataCalls, db.rolledBack)
			}
		})
	}
}
