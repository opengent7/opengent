package service

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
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
