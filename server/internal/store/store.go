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

func Open(ctx context.Context, url string, maxConns int32, appRole string) (*Store, error) {
	// external: pgx connection-string parse errors can echo password tails when quotes are unclosed, so never return raw parse errors.
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, errors.New("parse database url: invalid connection string")
	}
	if maxConns > 0 {
		cfg.MaxConns = maxConns
	}
	cfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	setRole := ""
	if appRole != "" {
		setRole = "SET ROLE " + pgx.Identifier{appRole}.Sanitize()
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		conn.TypeMap().RegisterType(&pgtype.Type{
			Name: "timestamptz", OID: pgtype.TimestamptzOID,
			// external: pgx scans timestamptz in the process local timezone by default, so normalize to UTC.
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

const migrateOrchestrationAdvisoryKey = "opengent.store.migrate"

type migrationCheckpoint struct {
	name    string
	pre     int64
	target  int64
	cleanup func(ctx context.Context, tx *sql.Tx) error
}

var migrationCheckpoints = []migrationCheckpoint{
	{
		name:    "lifecycle policy orphan cleanup",
		pre:     20261015153641,
		target:  20261015161847,
		cleanup: cleanupLifecyclePolicyOrphans,
	},
	{
		name:    "project orphan cleanup",
		pre:     20261211120000,
		target:  20261212120000,
		cleanup: cleanupProjectOrphans,
	},
}

func Migrate(ctx context.Context, url string, logger *slog.Logger) error {
	connCfg, err := pgx.ParseConfig(url)
	if err != nil {
		return errors.New("parse database url: invalid connection string")
	}
	db := stdlib.OpenDB(*connCfg, stdlib.OptionAfterConnect(func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET app.platform_scope = 'on'")
		return err
	}))
	defer func() { _ = db.Close() }()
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
	logApplied := func(results []*goose.MigrationResult) {
		for _, r := range results {
			logger.InfoContext(ctx, "migration applied", "version", r.Source.Version, "duration", r.Duration)
		}
	}
	for _, cp := range migrationCheckpoints {
		if curVer >= cp.target {
			continue
		}
		if err := runMigrationCheckpoint(ctx, db, provider, cp, logger, logApplied); err != nil {
			return err
		}
		curVer = cp.target
	}
	results, err := provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}
	logApplied(results)
	return nil
}

func runMigrationCheckpoint(ctx context.Context, db *sql.DB, provider *goose.Provider, cp migrationCheckpoint,
	logger *slog.Logger, logApplied func([]*goose.MigrationResult),
) error {
	preResults, err := provider.UpTo(ctx, cp.pre)
	if err != nil {
		return fmt.Errorf("run migrations before %s: %w", cp.name, err)
	}
	logApplied(preResults)
	const maxAttempts = 5
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		err := runPlatformScopeCleanup(ctx, db, cp.cleanup)
		if err == nil {
			var results []*goose.MigrationResult
			results, err = provider.UpTo(ctx, cp.target)
			if err == nil {
				logApplied(results)
				return nil
			}
		}
		var pgErr *pgconn.PgError
		if attempt < maxAttempts && errors.As(err, &pgErr) && (pgErr.Code == "23503" || pgErr.Code == "40P01") {
			logger.WarnContext(ctx, "retrying orphan cleanup before checkpoint migration after concurrent write conflict",
				"checkpoint", cp.name, "attempt", attempt, "sqlstate", pgErr.Code, "error", err)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 150 * time.Millisecond):
			}
			continue
		}
		return fmt.Errorf("run %s migration: %w", cp.name, err)
	}
	return nil
}

func runPlatformScopeCleanup(ctx context.Context, db *sql.DB, cleanup func(context.Context, *sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "SELECT set_config('app.platform_scope', 'on', true)"); err != nil {
		return fmt.Errorf("enable platform scope: %w", err)
	}
	if err := cleanup(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func cleanupLifecyclePolicyOrphans(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM lifecycle_policies p
WHERE (p.level = 'project' AND NOT EXISTS (
    SELECT 1 FROM projects r WHERE r.tenant_id = p.tenant_id AND r.id = p.scope_id
)) OR (p.level = 'target' AND NOT EXISTS (
    SELECT 1 FROM execution_targets r WHERE r.tenant_id = p.tenant_id AND r.id = p.scope_id
)) OR (p.level = 'instance_class' AND NOT EXISTS (
    SELECT 1 FROM instance_classes r WHERE r.tenant_id = p.tenant_id AND r.id = p.scope_id
)) OR (p.level = 'instance' AND NOT EXISTS (
    SELECT 1 FROM agent_instances r WHERE r.tenant_id = p.tenant_id AND r.id = p.scope_id
))`); err != nil {
		return fmt.Errorf("cleanup orphan lifecycle policies: %w", err)
	}
	return nil
}

func cleanupProjectOrphans(ctx context.Context, tx *sql.Tx) error {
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
	return nil
}

type Scope struct {
	TenantID       string
	UserID         string
	Platform       bool
	ReadOnly       bool
	RepeatableRead bool
}

func (s *Store) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, Scope{}, fn)
}

func (s *Store) WithTenant(ctx context.Context, tenantID, userID string, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, Scope{TenantID: tenantID, UserID: userID}, fn)
}

func (s *Store) WithPlatformScope(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, Scope{Platform: true}, fn)
}

func (s *Store) WithScope(ctx context.Context, scope Scope, fn func(q *sqlc.Queries) error) error {
	return s.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

type SessionTxRunner interface {
	WithScope(ctx context.Context, scope Scope, fn func(q *sqlc.Queries) error) error
}

type sessionTxRunner struct {
	conn *pgxpool.Conn
}

func (r *sessionTxRunner) WithScope(ctx context.Context, scope Scope, fn func(q *sqlc.Queries) error) error {
	return runScopeTxOnConn(ctx, r.conn.Conn(), nil, scope, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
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
			return fmt.Errorf("acquire advisory lock: %w: %w", context.DeadlineExceeded, err)
		}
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
	if changedLockTimeout {
		if _, err := conn.Exec(ctx, "SELECT set_config('lock_timeout', $1, false)", prevLockTimeout); err != nil {
			closeOnRelease = true
			return fmt.Errorf("restore advisory lock timeout: %w", err)
		}
	}
	return fn(&sessionTxRunner{conn: conn})
}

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

const setScopeSQL = "SELECT set_config('app.tenant_id', $1, true), set_config('app.user_id', $2, true), set_config('app.platform_scope', $3, true)"

func scopeBeginSQL(scope Scope) string {
	switch {
	case scope.RepeatableRead && scope.ReadOnly:
		return "begin isolation level repeatable read read only"
	case scope.RepeatableRead:
		return "begin isolation level repeatable read"
	case scope.ReadOnly:
		return "begin read only"
	default:
		return "begin"
	}
}

func scopePlatformArg(scope Scope) string {
	if scope.Platform {
		return "on"
	}
	return ""
}

func closeConnBestEffort(ctx context.Context, conn *pgx.Conn) {
	if conn == nil || conn.IsClosed() {
		return
	}
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	closeCtx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
	_ = conn.Close(closeCtx)
	cancel()
}

func cleanupTxConn(ctx context.Context, conn *pgx.Conn) {
	if conn == nil || conn.IsClosed() {
		return
	}
	pgConn := conn.PgConn()
	if pgConn.IsBusy() {
		closeConnBestEffort(ctx, conn)
		return
	}
	if pgConn.TxStatus() != 'I' {
		baseCtx := context.Background()
		if ctx != nil {
			baseCtx = context.WithoutCancel(ctx)
		}
		rbCtx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
		_, rbErr := conn.Exec(rbCtx, "rollback")
		cancel()
		if rbErr != nil || conn.IsClosed() || conn.PgConn().IsBusy() || conn.PgConn().TxStatus() != 'I' {
			closeConnBestEffort(ctx, conn)
		}
	}
}

func (s *Store) WithScopeTx(ctx context.Context, scope Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	return runScopeTxOnConn(ctx, conn.Conn(), conn.Release, scope, fn)
}

func runScopeTxOnConn(ctx context.Context, conn *pgx.Conn, release func(), scope Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) (err error) {
	batch := &pgx.Batch{}
	batch.Queue(scopeBeginSQL(scope))
	batch.Queue(setScopeSQL, scope.TenantID, scope.UserID, scopePlatformArg(scope))

	br := conn.SendBatch(ctx, batch)
	handOff := false
	defer func() {
		if handOff {
			return
		}
		_ = br.Close()
		cleanupTxConn(ctx, conn)
		if release != nil {
			release()
		}
	}()

	if _, beginErr := br.Exec(); beginErr != nil {
		return fmt.Errorf("begin tx: %w", beginErr)
	}
	if _, scopeErr := br.Exec(); scopeErr != nil {
		return fmt.Errorf("set scope: %w", scopeErr)
	}
	if closeErr := br.Close(); closeErr != nil {
		return fmt.Errorf("set scope: %w", closeErr)
	}

	tx := &scopedTx{conn: conn, release: release}
	handOff = true

	committed := false
	defer func() {
		if committed {
			return
		}
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if rbErr := tx.Rollback(rbCtx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			err = errors.Join(err, fmt.Errorf("rollback: %w", rbErr))
		}
	}()
	if err = fn(sqlc.New(tx), tx); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	committed = true
	return nil
}

type scopedTx struct {
	conn         *pgx.Conn
	release      func()
	savepointNum int64
	closed       bool
}

func (tx *scopedTx) releaseConn() {
	if tx.release != nil {
		rel := tx.release
		tx.release = nil
		rel()
	}
}

func (tx *scopedTx) Begin(ctx context.Context) (pgx.Tx, error) {
	if tx.closed {
		return nil, pgx.ErrTxClosed
	}
	tx.savepointNum++
	if _, err := tx.conn.Exec(ctx, "savepoint sp_"+strconv.FormatInt(tx.savepointNum, 10)); err != nil {
		return nil, err
	}
	return &scopedNestedTx{tx: tx, savepointNum: tx.savepointNum}, nil
}

func (tx *scopedTx) Commit(ctx context.Context) error {
	if tx.closed {
		return pgx.ErrTxClosed
	}
	tx.closed = true
	defer tx.releaseConn()

	tag, err := tx.conn.Exec(ctx, "commit")
	if err != nil {
		if !tx.conn.IsClosed() && (tx.conn.PgConn().IsBusy() || tx.conn.PgConn().TxStatus() != 'I') {
			closeConnBestEffort(ctx, tx.conn)
		}
		return err
	}
	if tag.String() == "ROLLBACK" {
		return pgx.ErrTxCommitRollback
	}
	return nil
}

func (tx *scopedTx) Rollback(ctx context.Context) error {
	if tx.closed {
		return pgx.ErrTxClosed
	}
	tx.closed = true
	defer tx.releaseConn()

	_, err := tx.conn.Exec(ctx, "rollback")
	if err != nil || (!tx.conn.IsClosed() && (tx.conn.PgConn().IsBusy() || tx.conn.PgConn().TxStatus() != 'I')) {
		closeConnBestEffort(ctx, tx.conn)
	}
	return err
}

func (tx *scopedTx) CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error) {
	if tx.closed {
		return 0, pgx.ErrTxClosed
	}
	return tx.conn.CopyFrom(ctx, tableName, columnNames, rowSrc)
}

func (tx *scopedTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	if tx.closed {
		return closedBatchResults{err: pgx.ErrTxClosed}
	}
	return tx.conn.SendBatch(ctx, b)
}

func (tx *scopedTx) LargeObjects() pgx.LargeObjects {
	return pgx.LargeObjects{}
}

func (tx *scopedTx) Prepare(ctx context.Context, name, sql string) (*pgconn.StatementDescription, error) {
	if tx.closed {
		return nil, pgx.ErrTxClosed
	}
	return tx.conn.Prepare(ctx, name, sql)
}

func (tx *scopedTx) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	if tx.closed {
		return pgconn.CommandTag{}, pgx.ErrTxClosed
	}
	return tx.conn.Exec(ctx, sql, arguments...)
}

func (tx *scopedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if tx.closed {
		return closedRows{err: pgx.ErrTxClosed}, pgx.ErrTxClosed
	}
	return tx.conn.Query(ctx, sql, args...)
}

func (tx *scopedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if tx.closed {
		return batchErrorRow{err: pgx.ErrTxClosed}
	}
	return tx.conn.QueryRow(ctx, sql, args...)
}

func (tx *scopedTx) Conn() *pgx.Conn {
	return tx.conn
}

type scopedNestedTx struct {
	tx           pgx.Tx
	savepointNum int64
	closed       bool
}

func (sp *scopedNestedTx) Begin(ctx context.Context) (pgx.Tx, error) {
	if sp.closed {
		return nil, pgx.ErrTxClosed
	}
	return sp.tx.Begin(ctx)
}

func (sp *scopedNestedTx) Commit(ctx context.Context) error {
	if sp.closed {
		return pgx.ErrTxClosed
	}
	_, err := sp.tx.Exec(ctx, "release savepoint sp_"+strconv.FormatInt(sp.savepointNum, 10))
	sp.closed = true
	return err
}

func (sp *scopedNestedTx) Rollback(ctx context.Context) error {
	if sp.closed {
		return pgx.ErrTxClosed
	}
	_, err := sp.tx.Exec(ctx, "rollback to savepoint sp_"+strconv.FormatInt(sp.savepointNum, 10))
	sp.closed = true
	return err
}

func (sp *scopedNestedTx) CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error) {
	if sp.closed {
		return 0, pgx.ErrTxClosed
	}
	return sp.tx.CopyFrom(ctx, tableName, columnNames, rowSrc)
}

func (sp *scopedNestedTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	if sp.closed {
		return closedBatchResults{err: pgx.ErrTxClosed}
	}
	return sp.tx.SendBatch(ctx, b)
}

func (sp *scopedNestedTx) LargeObjects() pgx.LargeObjects {
	return sp.tx.LargeObjects()
}

func (sp *scopedNestedTx) Prepare(ctx context.Context, name, sql string) (*pgconn.StatementDescription, error) {
	if sp.closed {
		return nil, pgx.ErrTxClosed
	}
	return sp.tx.Prepare(ctx, name, sql)
}

func (sp *scopedNestedTx) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	if sp.closed {
		return pgconn.CommandTag{}, pgx.ErrTxClosed
	}
	return sp.tx.Exec(ctx, sql, arguments...)
}

func (sp *scopedNestedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if sp.closed {
		return closedRows{err: pgx.ErrTxClosed}, pgx.ErrTxClosed
	}
	return sp.tx.Query(ctx, sql, args...)
}

func (sp *scopedNestedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if sp.closed {
		return batchErrorRow{err: pgx.ErrTxClosed}
	}
	return sp.tx.QueryRow(ctx, sql, args...)
}

func (sp *scopedNestedTx) Conn() *pgx.Conn {
	return sp.tx.Conn()
}

type closedRows struct{ err error }

func (r closedRows) Close()                                       {}
func (r closedRows) Err() error                                   { return r.err }
func (r closedRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r closedRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r closedRows) Next() bool                                   { return false }
func (r closedRows) Scan(_ ...any) error                          { return r.err }
func (r closedRows) Values() ([]any, error)                       { return nil, r.err }
func (r closedRows) RawValues() [][]byte                          { return nil }
func (r closedRows) Conn() *pgx.Conn                              { return nil }
func (r closedRows) TypeMap() *pgtype.Map                         { return nil }

type closedBatchResults struct{ err error }

func (r closedBatchResults) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, r.err }
func (r closedBatchResults) Query() (pgx.Rows, error)         { return closedRows(r), r.err }
func (r closedBatchResults) QueryRow() pgx.Row                { return batchErrorRow(r) }
func (r closedBatchResults) Close() error                     { return r.err }

func (s *Store) Pool() *pgxpool.Pool { return s.pool }

func (s *Store) DB() *sql.DB { return stdlib.OpenDBFromPool(s.pool) }

func (s *Store) Notify(ctx context.Context, channel, payload string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	if _, err := s.pool.Exec(ctx, "SELECT pg_notify($1, $2)", channel, payload); err != nil {
		return fmt.Errorf("notify %s: %w", channel, err)
	}
	return nil
}
