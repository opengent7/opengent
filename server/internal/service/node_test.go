package service

import (
	"context"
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
}

func (d *nodeResultProofDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "verified_delete_attempt_id") {
		d.verifiedCalls++
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.NewCommandTag("OK"), nil
}

func (d *nodeResultProofDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	panic("unexpected query")
}

func (d *nodeResultProofDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	if strings.Contains(query, "node_storage_absent_verified") {
		return nodeResultRow{vals: []any{
			d.opID, "tnt_01test", "ins_01test", lifecycle.OpPurge, int32(1), true,
			domain.DataClassEphemeral, int32(2),
			pgtype.Text{String: "tgt_01test", Valid: true},
		}}
	}
	if strings.Contains(query, "execution_targets") {
		var et sqlc.ExecutionTarget
		et.ID = "tgt_01test"
		et.TenantID = "tnt_01test"
		et.Type = d.targetType
		et.AccessMode = d.targetAccessMode
		return nodeResultRow{target: &et}
	}
	return nodeResultRow{err: pgx.ErrNoRows}
}

type nodeResultRow struct {
	vals   []any
	target *sqlc.ExecutionTarget
	err    error
}

func (r nodeResultRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if r.target != nil {
		v := reflect.ValueOf(*r.target)
		for i := range dest {
			if i < v.NumField() {
				reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
			}
		}
		return nil
	}
	for i := range dest {
		if i >= len(r.vals) {
			break
		}
		switch d := dest[i].(type) {
		case *string:
			*d = r.vals[i].(string)
		case *int32:
			*d = r.vals[i].(int32)
		case *bool:
			*d = r.vals[i].(bool)
		case *pgtype.Text:
			*d = r.vals[i].(pgtype.Text)
		}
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
	return fn(sqlc.New(s.db), nil)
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
