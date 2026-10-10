//go:build integration

package store

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// startPostgres 启动一个临时 PostgreSQL 并返回已迁移的 Store。
func startPostgres(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	ctr, err := postgres.Run(ctx, "postgres:16-alpine",
		postgres.WithDatabase("opengent"), postgres.WithUsername("opengent"), postgres.WithPassword("opengent"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(60*time.Second)))
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(ctr) })
	url, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, url, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.Migrate(ctx, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return s
}

func TestMigrateIsIdempotent(t *testing.T) {
	s := startPostgres(t)
	if err := s.Migrate(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
}

func TestWithTxCommitAndRollback(t *testing.T) {
	s := startPostgres(t)
	ctx := context.Background()

	// 提交：事务内写入，提交后可读
	if err := s.WithTx(ctx, func(q *sqlc.Queries) error {
		return q.UpsertSchemaInfo(ctx, sqlc.UpsertSchemaInfoParams{Key: "committed", Value: "v"})
	}); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Queries().GetSchemaInfo(ctx, "committed"); err != nil || v != "v" {
		t.Fatalf("committed row: %q, %v", v, err)
	}

	// 回滚：事务内写入后返回错误，写入不可见
	sentinel := errors.New("fail")
	err := s.WithTx(ctx, func(q *sqlc.Queries) error {
		if err := q.UpsertSchemaInfo(ctx, sqlc.UpsertSchemaInfoParams{Key: "rolled-back", Value: "v"}); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}
	if _, err := s.Queries().GetSchemaInfo(ctx, "rolled-back"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("rolled-back row must not exist, got err=%v", err)
	}
}
