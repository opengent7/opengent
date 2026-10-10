// Package store 封装 PostgreSQL 访问：连接池、内嵌迁移与事务边界（AGENTS.md §3.2、§3.8）。
//
// 查询代码由 sqlc 生成在 internal/store/sqlc；service 层通过 WithTx 获取事务内的查询对象。
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Store 持有连接池。
type Store struct {
	pool *pgxpool.Pool
}

// Open 创建连接池并验证连通性。
func Open(ctx context.Context, url string, maxConns int32) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	if maxConns > 0 {
		cfg.MaxConns = maxConns
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return &Store{pool: pool}, nil
}

// Close 关闭连接池。
func (s *Store) Close() { s.pool.Close() }

// Ping 检查数据库连通性。
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Queries 返回不在事务中的查询对象。
func (s *Store) Queries() *sqlc.Queries { return sqlc.New(s.pool) }

// Migrate 执行内嵌的 goose 迁移到最新版本。
func (s *Store) Migrate(ctx context.Context, logger *slog.Logger) error {
	db := stdlib.OpenDBFromPool(s.pool)
	defer func() { _ = db.Close() }()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"))
	if err != nil {
		return fmt.Errorf("create migration provider: %w", err)
	}
	results, err := provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}
	for _, r := range results {
		logger.InfoContext(ctx, "migration applied", "version", r.Source.Version, "duration", r.Duration)
	}
	return nil
}

// WithTx 在一个事务中执行 fn；fn 返回错误或 panic 时回滚。
func (s *Store) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) (err error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback(ctx)
			panic(p)
		}
		if err != nil {
			if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
				err = errors.Join(err, fmt.Errorf("rollback: %w", rbErr))
			}
		}
	}()
	if err = fn(sqlc.New(tx)); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// DB 返回 database/sql 句柄，仅供测试与工具使用。
func (s *Store) DB() *sql.DB { return stdlib.OpenDBFromPool(s.pool) }
