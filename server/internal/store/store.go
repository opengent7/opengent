package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct {
	pool *pgxpool.Pool
}

// appRole 非空时每连接执行 SET ROLE，使查询受行级安全（RLS）约束。
func Open(ctx context.Context, url string, maxConns int32, appRole string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		// pgx 报错在未闭合密码引号时可能泄漏密码尾部，禁止透传原始错误。
		return nil, errors.New("parse database url: invalid connection string")
	}
	if maxConns > 0 {
		cfg.MaxConns = maxConns
	}
	// 会话时区固定为 UTC，避免受数据库服务器时区影响。
	cfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	setRole := ""
	if appRole != "" {
		setRole = "SET ROLE " + pgx.Identifier{appRole}.Sanitize()
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		// pgx 默认把 timestamptz 扫描为进程本地时区，这里统一为 UTC。
		conn.TypeMap().RegisterType(&pgtype.Type{
			Name: "timestamptz", OID: pgtype.TimestamptzOID,
			Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC},
		})
		if setRole == "" {
			return nil
		}
		_, err := conn.Exec(ctx, setRole)
		return err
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

func (s *Store) Close() { s.pool.Close() }

func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *Store) Queries() *sqlc.Queries { return sqlc.New(s.pool) }

const (
	// preProjectDeleteCascadesVersion 是 20261212120000_project_delete_cascades.sql 的紧邻前序迁移。
	// 该已合并迁移误设 app.platform_scope='true'（RLS 函数仅认 'on'），在 NOSUPERUSER NOBYPASSRLS
	// 表所有者环境下执行历史孤儿清理时会受 FORCE RLS 屏蔽。遵循已合并迁移不可改写约束，由 Migrate 在
	// 执行 20261212120000 前以正确的 app.platform_scope='on' 幂等清理相同 6 张表的历史孤儿行。
	preProjectDeleteCascadesVersion = int64(20261211120000)
	projectDeleteCascadesVersion    = int64(20261212120000)
	migrateOrchestrationAdvisoryKey = "opengent.store.migrate"
)

// 以表所有者独立连接执行 goose 迁移；应用角色由迁移创建，须先 Migrate 再 Open。
func Migrate(ctx context.Context, url string, logger *slog.Logger) error {
	connCfg, err := pgx.ParseConfig(url)
	if err != nil {
		// 禁止透传底层解析错误，防泄漏数据库密码。
		return errors.New("parse database url: invalid connection string")
	}
	db := stdlib.OpenDB(*connCfg)
	defer func() { _ = db.Close() }()
	// 外层会话锁串行化整个“前序迁移 → RLS 孤儿清理 → 后续迁移”流程，防止多副本在间隙穿插执行 20261212120000。
	lockConn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration orchestration connection: %w", err)
	}
	if _, err := lockConn.ExecContext(ctx, "SELECT pg_advisory_lock(hashtextextended($1::text, 0))", migrateOrchestrationAdvisoryKey); err != nil {
		_ = lockConn.Close()
		return fmt.Errorf("acquire migration orchestration lock: %w", err)
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = lockConn.ExecContext(uctx, "SELECT pg_advisory_unlock(hashtextextended($1::text, 0))", migrateOrchestrationAdvisoryKey)
		_ = lockConn.Close()
	}()
	// PG advisory lock 保证多副本同时启动（含与旧版副本共存）时仅一副本执行迁移。
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return fmt.Errorf("create migration lock: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"), goose.WithSessionLocker(locker))
	if err != nil {
		return fmt.Errorf("create migration provider: %w", err)
	}
	curVer, err := provider.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("read migration version: %w", err)
	}
	if curVer < projectDeleteCascadesVersion {
		preResults, err := provider.UpTo(ctx, preProjectDeleteCascadesVersion)
		if err != nil {
			return fmt.Errorf("run pre-cascade migrations: %w", err)
		}
		for _, r := range preResults {
			logger.InfoContext(ctx, "migration applied", "version", r.Source.Version, "duration", r.Duration)
		}
		// 在无停机滚动升级窗口内，旧版副本可能在清理事务提交后、20261212120000 建外键前再删除项目并制造孤儿行（23503），
		// 或与 DeleteProject 在 agent_instances / projects 锁序上发生死锁（40P01）；有限退避重试清理与迁移，仍保持已合并迁移原文不动。
		const maxCascadeAttempts = 5
		for attempt := 1; attempt <= maxCascadeAttempts; attempt++ {
			err := cleanupProjectOrphansBeforeCascadeMigration(ctx, db)
			if err == nil {
				var cascadeResults []*goose.MigrationResult
				cascadeResults, err = provider.UpTo(ctx, projectDeleteCascadesVersion)
				if err == nil {
					for _, r := range cascadeResults {
						logger.InfoContext(ctx, "migration applied", "version", r.Source.Version, "duration", r.Duration)
					}
					break
				}
			}
			var pgErr *pgconn.PgError
			if attempt < maxCascadeAttempts && errors.As(err, &pgErr) && (pgErr.Code == "23503" || pgErr.Code == "40P01") {
				logger.WarnContext(ctx, "retrying project orphan cleanup before cascade migration after concurrent write conflict",
					"attempt", attempt, "sqlstate", pgErr.Code, "error", err)
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Duration(attempt) * 150 * time.Millisecond):
				}
				continue
			}
			return fmt.Errorf("run cascade migration: %w", err)
		}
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

func cleanupProjectOrphansBeforeCascadeMigration(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "SELECT set_config('app.platform_scope', 'on', true)"); err != nil {
		return fmt.Errorf("enable platform scope: %w", err)
	}
	for _, tbl := range []string{
		"secrets",
		"capability_assignments",
		"skills",
		"mcp_servers",
		"instructions",
		"subagents",
	} {
		q := fmt.Sprintf( //nolint:gosec // hardcoded allowlist of table names sanitized via pgx.Identifier
			"DELETE FROM %s r WHERE r.project_id <> '' AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.tenant_id = r.tenant_id AND p.id = r.project_id)",
			pgx.Identifier{tbl}.Sanitize(),
		)
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("cleanup orphan rows in %s: %w", tbl, err)
		}
	}
	return tx.Commit()
}

// 对应 RLS 事务级设置（app.tenant_id/user_id/platform_scope）；零值读不到任何租户行。
type Scope struct {
	TenantID string
	UserID   string
	// 跨租户作用域，调用方须记审计日志。
	Platform bool
	ReadOnly bool
	// REPEATABLE READ 不自动开启 ReadOnly；读写事务须自行处理序列化冲突（SQLSTATE 40001）。
	RepeatableRead bool
}

func (s *Store) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, Scope{}, fn)
}

func (s *Store) WithTenant(ctx context.Context, tenantID, userID string, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, Scope{TenantID: tenantID, UserID: userID}, fn)
}

// 跨租户作用域，调用方须记审计日志。
func (s *Store) WithPlatformScope(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, Scope{Platform: true}, fn)
}

func (s *Store) WithScope(ctx context.Context, scope Scope, fn func(q *sqlc.Queries) error) error {
	return s.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

// 复用同一租借物理连接开启独立事务，避免持会话级 advisory lock 期间在 max_conns=1 时自锁。
type SessionTxRunner interface {
	WithScope(ctx context.Context, scope Scope, fn func(q *sqlc.Queries) error) error
}

type txBeginner interface {
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}

type sessionTxRunner struct {
	conn *pgxpool.Conn
}

func (r *sessionTxRunner) WithScope(ctx context.Context, scope Scope, fn func(q *sqlc.Queries) error) error {
	return runScopeTx(ctx, r.conn, scope, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

func ParsePGLockTimeoutMS(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" || s == "0" {
		return 0
	}
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "ms"):
		s = strings.TrimSuffix(s, "ms")
	case strings.HasSuffix(s, "min"):
		s = strings.TrimSuffix(s, "min")
		mult = 60_000
	case strings.HasSuffix(s, "s"):
		s = strings.TrimSuffix(s, "s")
		mult = 1000
	case strings.HasSuffix(s, "h"):
		s = strings.TrimSuffix(s, "h")
		mult = 3_600_000
	case strings.HasSuffix(s, "d"):
		s = strings.TrimSuffix(s, "d")
		mult = 86_400_000
	}
	v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || v <= 0 {
		return 0
	}
	return v * mult
}

// 租借连接持有会话级 advisory lock；加锁或解锁失败时强制关闭物理连接，绝不将可能持锁的连接放回池中。
func (s *Store) WithAdvisoryLock(ctx context.Context, lockKey string, fn func(runner SessionTxRunner) error) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire advisory lock conn: %w", err)
	}
	closeOnRelease := false
	defer func() {
		if closeOnRelease {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = conn.Conn().Close(cctx)
			cancel()
		}
		conn.Release()
	}()
	var (
		prevLockTimeout    string
		changedLockTimeout bool
	)
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("acquire advisory lock: %w", context.DeadlineExceeded)
		}
		if err := conn.QueryRow(ctx, "SELECT current_setting('lock_timeout')::text").Scan(&prevLockTimeout); err != nil {
			closeOnRelease = true
			return fmt.Errorf("read advisory lock timeout: %w", err)
		}
		// 将剩余截止时间透传为 PG lock_timeout（不放大原会话上限），使服务端同步中止等待；获锁后恢复。
		ms := max(remaining.Milliseconds(), 1)
		if ms > 50 {
			ms -= 10
		}
		prevMS := ParsePGLockTimeoutMS(prevLockTimeout)
		if prevMS == 0 || ms < prevMS {
			if _, err := conn.Exec(ctx, "SELECT set_config('lock_timeout', $1, false)", fmt.Sprintf("%dms", ms)); err != nil {
				closeOnRelease = true
				return fmt.Errorf("set advisory lock timeout: %w", err)
			}
			changedLockTimeout = true
			defer func() {
				if closeOnRelease {
					return
				}
				rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				if _, rerr := conn.Exec(rctx, "SELECT set_config('lock_timeout', $1, false)", prevLockTimeout); rerr != nil {
					closeOnRelease = true
				}
				cancel()
			}()
		}
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock(hashtextextended($1::text, 0))", lockKey); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			// 服务端已同步中止锁等待并保证未获锁，无需销毁连接，直接映射为 DeadlineExceeded。
			return fmt.Errorf("acquire advisory lock: %w: %w", context.DeadlineExceeded, err)
		}
		// 请求取消与服务端授锁存在竞态：其他错误一律关闭物理连接以释放可能已获的锁。
		closeOnRelease = true
		return fmt.Errorf("acquire advisory lock: %w", err)
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var unlocked bool
		uerr := conn.QueryRow(uctx, "SELECT pg_advisory_unlock(hashtextextended($1::text, 0))", lockKey).Scan(&unlocked)
		if uerr != nil || !unlocked {
			closeOnRelease = true
		}
	}()
	// 立即恢复原会话 lock_timeout，避免影响后续事务 SQL。
	if changedLockTimeout {
		if _, err := conn.Exec(ctx, "SELECT set_config('lock_timeout', $1, false)", prevLockTimeout); err != nil {
			closeOnRelease = true
			return fmt.Errorf("restore advisory lock timeout: %w", err)
		}
	}
	return fn(&sessionTxRunner{conn: conn})
}

// TryWithAdvisoryLock attempts a non-blocking session-level PostgreSQL advisory lock so
// periodic background jobs execute on at most one control-plane replica at a time.
// Returns acquired=false without error when another replica currently holds the lock.
func (s *Store) TryWithAdvisoryLock(ctx context.Context, lockKey string, fn func() error) (bool, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("acquire advisory lock conn: %w", err)
	}
	closeOnRelease := false
	defer func() {
		if closeOnRelease {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = conn.Conn().Close(cctx)
			cancel()
		}
		conn.Release()
	}()
	var acquired bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1::text, 0))", lockKey).Scan(&acquired); err != nil {
		closeOnRelease = true
		return false, fmt.Errorf("try advisory lock %s: %w", lockKey, err)
	}
	if !acquired {
		return false, nil
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var unlocked bool
		uerr := conn.QueryRow(uctx, "SELECT pg_advisory_unlock(hashtextextended($1::text, 0))", lockKey).Scan(&unlocked)
		if uerr != nil || !unlocked {
			closeOnRelease = true
		}
	}()
	return true, fn()
}

func (s *Store) WithScopeTx(ctx context.Context, scope Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return runScopeTx(ctx, s.pool, scope, fn)
}

func runScopeTx(ctx context.Context, beginner txBeginner, scope Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) (err error) {
	opts := pgx.TxOptions{}
	if scope.ReadOnly {
		opts.AccessMode = pgx.ReadOnly
	}
	if scope.RepeatableRead {
		opts.IsoLevel = pgx.RepeatableRead
	}
	tx, err := beginner.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = tx.Rollback(rbCtx)
			cancel()
			panic(p)
		}
		if err != nil {
			rbCtx := ctx
			var cancel context.CancelFunc
			if rbCtx.Err() != nil {
				rbCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			}
			if rbErr := tx.Rollback(rbCtx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
				err = errors.Join(err, fmt.Errorf("rollback: %w", rbErr))
			}
			if cancel != nil {
				cancel()
			}
		}
	}()
	platform := ""
	if scope.Platform {
		platform = "on"
	}
	// 第三参数 true 限定仅当前事务生效。
	if _, err = tx.Exec(ctx,
		"SELECT set_config('app.tenant_id', $1, true), set_config('app.user_id', $2, true), set_config('app.platform_scope', $3, true)",
		scope.TenantID, scope.UserID, platform); err != nil {
		return fmt.Errorf("set scope: %w", err)
	}
	if err = fn(sqlc.New(tx), tx); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

func (s *Store) Pool() *pgxpool.Pool { return s.pool }

func (s *Store) DB() *sql.DB { return stdlib.OpenDBFromPool(s.pool) }
