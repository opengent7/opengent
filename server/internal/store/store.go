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

// Store 持有连接池。
type Store struct {
	pool *pgxpool.Pool
}

// Open 创建连接池并验证连通性。appRole 非空时，每个连接建立后执行 SET ROLE，
// 使应用以受行级安全约束的角色查询（超级用户与表所有者以外的身份）。
func Open(ctx context.Context, url string, maxConns int32, appRole string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		// pgx 对格式错误的连接串只能尽力脱敏；未闭合的密码引号可能把密码尾部带入错误文本。
		return nil, errors.New("parse database url: invalid connection string")
	}
	if maxConns > 0 {
		cfg.MaxConns = maxConns
	}
	// 会话时区固定为 UTC：API 时间一律为 RFC 3339 UTC（AGENTS.md §3.3），不随数据库服务器的时区设置变化。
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

// Close 关闭连接池。
func (s *Store) Close() { s.pool.Close() }

// Ping 检查数据库连通性。
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Queries 返回不在事务中的查询对象。
func (s *Store) Queries() *sqlc.Queries { return sqlc.New(s.pool) }

// Migrate 执行内嵌的 goose 迁移到最新版本。迁移使用独立连接，以连接串中的用户
// （表所有者）身份执行，不切换到应用角色。应用角色由迁移创建，因此必须先迁移再 Open。
func Migrate(ctx context.Context, url string, logger *slog.Logger) error {
	connCfg, err := pgx.ParseConfig(url)
	if err != nil {
		// 与 Open 相同，解析错误不能携带原始连接串或底层错误，避免泄漏数据库密码。
		return errors.New("parse database url: invalid connection string")
	}
	db := stdlib.OpenDB(*connCfg)
	defer func() { _ = db.Close() }()
	// 多副本同时启动时（Helm 部署），PostgreSQL advisory lock 保证只有一个副本执行迁移，其余等待后发现已是最新。
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return fmt.Errorf("create migration lock: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"), goose.WithSessionLocker(locker))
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

// Scope 是一次数据库访问的作用域，对应行级安全策略读取的事务级设置
// （app.tenant_id、app.user_id、app.platform_scope，见 00002_core.sql）。
// 零值表示不访问任何租户数据：租户表在未设置作用域时读不到任何行。
type Scope struct {
	TenantID string
	UserID   string
	// Platform 表示超级管理员的跨租户操作，必须显式使用并写审计（AGENTS.md §3.5）。
	Platform bool
	// ReadOnly 以只读事务执行（BEGIN READ ONLY）：任何写入都会失败。用于只需要读取的平台作用域查询，例如虚拟 Key 的定位。
	ReadOnly bool
	// RepeatableRead 使用 PostgreSQL REPEATABLE READ 隔离级别，使事务内的多次查询共享同一 MVCC 快照。
	// 该标志不会自动开启 ReadOnly（只读快照查询应同时设置 ReadOnly: true）；用于读写事务时调用方需自行处理并发序列化冲突（SQLSTATE 40001）。
	RepeatableRead bool
}

// WithTx 在无租户作用域的事务中执行 fn，用于用户、会话等非租户表。
func (s *Store) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, Scope{}, fn)
}

// WithTenant 在指定租户（与可选用户）的作用域内执行 fn。
func (s *Store) WithTenant(ctx context.Context, tenantID, userID string, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, Scope{TenantID: tenantID, UserID: userID}, fn)
}

// WithPlatformScope 在跨租户作用域内执行 fn。调用方负责写审计。
func (s *Store) WithPlatformScope(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, Scope{Platform: true}, fn)
}

// WithScope 在一个事务中设置作用域后执行 fn；fn 返回错误或 panic 时回滚。
func (s *Store) WithScope(ctx context.Context, scope Scope, fn func(q *sqlc.Queries) error) error {
	return s.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

// SessionTxRunner 在已租借的单条会话连接上按顺序开启独立作用域事务。
// 每次调用 WithScope 都复用同一条物理连接（BEGIN → set_config → fn → COMMIT/ROLLBACK），
// 不向连接池申请额外连接，避免在持有会话级 advisory lock 期间因连接池耗尽（例如 max_conns=1）而自锁。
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

// ParsePGLockTimeoutMS 解析 PostgreSQL current_setting('lock_timeout') 返回值（如 "0"、"80ms"、"5s"、"2min"）为毫秒数；
// "0" 或无法识别的非正值返回 0（表示未限制）。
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

// WithAdvisoryLock 从连接池租借一条连接并获取会话级 PostgreSQL advisory lock
// （键为 hashtextextended(lockKey, 0)），随后执行 fn(runner)；返回或 panic 时解锁并归还连接。
// 若加锁或解锁阶段出错，会强制关闭底层物理连接再归还，绝不将可能持有会话锁的连接放回池中。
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
		// 将剩余时间透传给 PostgreSQL lock_timeout（留少量裕度使服务端先于客户端断连同步中止等待），
		// 若会话原有 lock_timeout 更短则保留原值，并在加锁后恢复原会话设置。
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
		// 请求取消与服务端授锁可能竞态：其他错误一律关闭物理连接，让服务端会话结束时释放任何可能已获得的锁。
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
	// 加锁成功后立即恢复原会话 lock_timeout，避免影响后续事务内正常 SQL。
	if changedLockTimeout {
		if _, err := conn.Exec(ctx, "SELECT set_config('lock_timeout', $1, false)", prevLockTimeout); err != nil {
			closeOnRelease = true
			return fmt.Errorf("restore advisory lock timeout: %w", err)
		}
	}
	return fn(&sessionTxRunner{conn: conn})
}

// WithScopeTx 同 WithScope，同时把事务交给 fn，用于在同一事务中写入任务队列（River 的 InsertTx）。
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
	// set_config 的第三个参数 true 表示只在当前事务内生效。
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

// Pool 返回连接池（以应用角色查询），供任务队列使用。
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// DB 返回 database/sql 句柄，仅供测试与工具使用。
func (s *Store) DB() *sql.DB { return stdlib.OpenDBFromPool(s.pool) }
