//go:build integration

package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	defaultPostgresImage    = "postgres:18-alpine"
	templateInitAdvisoryKey = "opengent:storetest:template-init"
	ensureAppRoleSQL        = `DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'opengent_app') THEN
        CREATE ROLE opengent_app NOLOGIN;
    END IF;
END
$$;`
)

var ephemeralPostgresCmd = []string{
	"postgres",
	"-c", "fsync=off",
	"-c", "synchronous_commit=off",
	"-c", "full_page_writes=off",
	"-c", "checkpoint_timeout=1h",
	"-c", "max_wal_size=2GB",
	"-c", "max_connections=300",
}

func PostgresImage() string {
	if v := strings.TrimSpace(os.Getenv("OPENGENT_TEST_PG_IMAGE")); v != "" {
		return v
	}
	return defaultPostgresImage
}

func StartPostgres(ctx context.Context) (url string, terminate func(), err error) {
	if ext := strings.TrimSpace(os.Getenv("OPENGENT_TEST_DATABASE_URL")); ext != "" {
		return ext, func() {}, nil
	}
	opts := []testcontainers.ContainerCustomizer{
		postgres.WithDatabase("opengent"),
		postgres.WithUsername("opengent"),
		postgres.WithPassword("opengent"),
		testcontainers.WithCmd(ephemeralPostgresCmd...),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(60 * time.Second)),
	}
	if strings.TrimSpace(os.Getenv("OPENGENT_TEST_PG_TMPFS")) != "0" {
		opts = append(opts,
			testcontainers.WithEnv(map[string]string{"PGDATA": "/var/lib/postgresql/data"}),
			testcontainers.WithTmpfs(map[string]string{"/var/lib/postgresql/data": "rw,size=2g"}),
		)
	}
	ctr, err := postgres.Run(ctx, PostgresImage(), opts...)
	if err != nil {
		return "", nil, fmt.Errorf("start postgres: %w", err)
	}
	terminate = func() { _ = testcontainers.TerminateContainer(ctr) }
	url, err = ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		terminate()
		return "", nil, err
	}
	return url, terminate, nil
}

type MigrateFunc func(ctx context.Context, dbURL string) error

type PostgresPool struct {
	migrateFn MigrateFunc
	runID     string

	initOnce  sync.Once
	initErr   error
	baseURL   string
	terminate func()
	adminPool *pgxpool.Pool
	external  bool

	templateOnce sync.Once
	templateErr  error
	templateDB   string

	dbMu      sync.Mutex
	seq       atomic.Uint64
	closeOnce sync.Once
	closeErr  error
}

func NewPostgresPool(migrateFn MigrateFunc) *PostgresPool {
	return &PostgresPool{
		migrateFn: migrateFn,
		runID:     newRunID(),
	}
}

func sanitizeRunPrefix(raw string) string {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" || len(trimmed) > 20 {
		return ""
	}
	for i := range len(trimmed) {
		c := trimmed[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return ""
		}
	}
	return trimmed
}

func newRunID() string {
	var b [4]byte
	suffix := fmt.Sprintf("%x", time.Now().UnixNano()&0xffffffff)
	if _, err := rand.Read(b[:]); err == nil {
		suffix = hex.EncodeToString(b[:])
	}
	if prefix := sanitizeRunPrefix(os.Getenv("OPENGENT_TEST_DB_RUN_PREFIX")); prefix != "" {
		return prefix + "_" + suffix
	}
	return suffix
}

func (p *PostgresPool) withAdminAdvisoryLock(ctx context.Context, fn func(context.Context) error) error {
	lockConn, err := p.adminPool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire admin advisory lock connection: %w", err)
	}
	if _, err := lockConn.Exec(ctx, "SELECT pg_advisory_lock(hashtextextended($1::text, 0))", templateInitAdvisoryKey); err != nil {
		lockConn.Release()
		return fmt.Errorf("acquire admin advisory lock: %w", err)
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = lockConn.Exec(uctx, "SELECT pg_advisory_unlock(hashtextextended($1::text, 0))", templateInitAdvisoryKey)
		lockConn.Release()
	}()
	return fn(ctx)
}

func (p *PostgresPool) ensureServer(ctx context.Context) error {
	p.initOnce.Do(func() {
		p.external = strings.TrimSpace(os.Getenv("OPENGENT_TEST_DATABASE_URL")) != ""
		baseURL, terminate, err := StartPostgres(ctx)
		if err != nil {
			p.initErr = err
			return
		}
		cfg, err := pgxpool.ParseConfig(baseURL)
		if err != nil {
			terminate()
			p.initErr = fmt.Errorf("parse postgres url: %w", err)
			return
		}
		cfg.MaxConns = 4
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			terminate()
			p.initErr = fmt.Errorf("open admin pool: %w", err)
			return
		}
		if err := pool.Ping(ctx); err != nil {
			pool.Close()
			terminate()
			p.initErr = fmt.Errorf("ping postgres: %w", err)
			return
		}
		p.adminPool = pool
		if err := p.withAdminAdvisoryLock(ctx, func(ctx context.Context) error {
			if _, execErr := p.adminPool.Exec(ctx, ensureAppRoleSQL); execErr != nil {
				return fmt.Errorf("ensure opengent_app role: %w", execErr)
			}
			return nil
		}); err != nil {
			p.adminPool = nil
			pool.Close()
			terminate()
			p.initErr = err
			return
		}
		p.baseURL = baseURL
		p.terminate = terminate
	})
	return p.initErr
}

func isObjectInUseError(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "55006"
}

func (p *PostgresPool) execCreateDatabase(ctx context.Context, sql string) error {
	backoff := 20 * time.Millisecond
	const maxAttempts = 20
	for attempt := range maxAttempts {
		p.dbMu.Lock()
		_, err := p.adminPool.Exec(ctx, sql)
		p.dbMu.Unlock()
		if err == nil {
			return nil
		}
		if !isObjectInUseError(err) || attempt == maxAttempts-1 {
			return err
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff = min(backoff*2, 200*time.Millisecond)
	}
	return nil
}

func (p *PostgresPool) ensureTemplate(ctx context.Context) error {
	if err := p.ensureServer(ctx); err != nil {
		return err
	}
	p.templateOnce.Do(func() {
		if p.migrateFn == nil {
			p.templateErr = errors.New("FreshMigratedDB requires a non-nil migrateFn")
			return
		}
		p.templateErr = p.withAdminAdvisoryLock(ctx, func(ctx context.Context) error {
			tplName := "og_migrated_template_" + p.runID
			tplIdent := pgx.Identifier{tplName}.Sanitize()

			if createErr := p.execCreateDatabase(ctx, "CREATE DATABASE "+tplIdent+" STRATEGY FILE_COPY"); createErr != nil {
				return fmt.Errorf("create template database %s: %w", tplName, createErr)
			}

			rollbackTemplate := func(cause error) error {
				cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if dropErr := p.dropDB(cleanCtx, tplName); dropErr != nil {
					return errors.Join(cause, dropErr)
				}
				return cause
			}

			tplURL, err := replaceDatabase(p.baseURL, tplName)
			if err != nil {
				return rollbackTemplate(fmt.Errorf("build template database url: %w", err))
			}
			if err := p.migrateFn(ctx, tplURL); err != nil {
				return rollbackTemplate(fmt.Errorf("migrate template database %s: %w", tplName, err))
			}
			if _, err := p.adminPool.Exec(ctx, "ALTER DATABASE "+tplIdent+" ALLOW_CONNECTIONS false"); err != nil {
				return rollbackTemplate(fmt.Errorf("lock template database %s: %w", tplName, err))
			}
			if err := p.terminateConnections(ctx, tplName); err != nil {
				return rollbackTemplate(err)
			}
			p.templateDB = tplName
			return nil
		})
	})
	return p.templateErr
}

func (p *PostgresPool) terminateConnections(ctx context.Context, dbName string) error {
	if _, err := p.adminPool.Exec(ctx,
		`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`,
		dbName,
	); err != nil {
		return fmt.Errorf("terminate connections to %s: %w", dbName, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var active int
		if err := p.adminPool.QueryRow(ctx,
			`SELECT count(*) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`,
			dbName,
		).Scan(&active); err != nil {
			return fmt.Errorf("check active connections to %s: %w", dbName, err)
		}
		if active == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %d active connections to %s to exit", active, dbName)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (p *PostgresPool) nextDBName() string {
	return fmt.Sprintf("og_t_%s_%d", p.runID, p.seq.Add(1))
}

func (p *PostgresPool) freshEmptyDB(ctx context.Context) (string, string, error) {
	if err := p.ensureServer(ctx); err != nil {
		return "", "", fmt.Errorf("start shared postgres: %w", err)
	}
	dbName := p.nextDBName()
	dbIdent := pgx.Identifier{dbName}.Sanitize()

	if err := p.execCreateDatabase(ctx, "CREATE DATABASE "+dbIdent+" STRATEGY FILE_COPY"); err != nil {
		return "", "", fmt.Errorf("create empty database %s: %w", dbName, err)
	}
	dbURL, err := replaceDatabase(p.baseURL, dbName)
	if err != nil {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		dropErr := p.dropDB(cleanCtx, dbName)
		cancel()
		return "", "", errors.Join(fmt.Errorf("build database url for %s: %w", dbName, err), dropErr)
	}
	return dbName, dbURL, nil
}

func (p *PostgresPool) freshMigratedDB(ctx context.Context) (string, string, error) {
	if err := p.ensureTemplate(ctx); err != nil {
		return "", "", fmt.Errorf("prepare migrated template: %w", err)
	}
	dbName := p.nextDBName()
	dbIdent := pgx.Identifier{dbName}.Sanitize()
	tplIdent := pgx.Identifier{p.templateDB}.Sanitize()

	if err := p.execCreateDatabase(ctx, "CREATE DATABASE "+dbIdent+" TEMPLATE "+tplIdent+" STRATEGY FILE_COPY"); err != nil {
		return "", "", fmt.Errorf("clone template database %s into %s: %w", p.templateDB, dbName, err)
	}
	dbURL, err := replaceDatabase(p.baseURL, dbName)
	if err != nil {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		dropErr := p.dropDB(cleanCtx, dbName)
		cancel()
		return "", "", errors.Join(fmt.Errorf("build database url for %s: %w", dbName, err), dropErr)
	}
	return dbName, dbURL, nil
}

func (p *PostgresPool) FreshEmptyDB(t testing.TB) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	dbName, dbURL, err := p.freshEmptyDB(ctx)
	if err != nil {
		t.Fatalf("storetest: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanCancel()
		if dropErr := p.dropDB(cleanCtx, dbName); dropErr != nil {
			t.Errorf("storetest: cleanup %v", dropErr)
		}
	})
	return dbURL
}

func (p *PostgresPool) OpenMigratedDB(ctx context.Context) (string, func() error, error) {
	dbName, dbURL, err := p.freshMigratedDB(ctx)
	if err != nil {
		return "", nil, err
	}
	cleanup := func() error {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return p.dropDB(cleanCtx, dbName)
	}
	return dbURL, cleanup, nil
}

func (p *PostgresPool) FreshMigratedDB(t testing.TB) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	dbName, dbURL, err := p.freshMigratedDB(ctx)
	if err != nil {
		t.Fatalf("storetest: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanCancel()
		if dropErr := p.dropDB(cleanCtx, dbName); dropErr != nil {
			t.Errorf("storetest: cleanup %v", dropErr)
		}
	})
	return dbURL
}

func (p *PostgresPool) dropDB(ctx context.Context, dbName string) error {
	if p.adminPool == nil || dbName == "" {
		return nil
	}
	if _, err := p.adminPool.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{dbName}.Sanitize()+" WITH (FORCE)"); err != nil {
		return fmt.Errorf("drop database %s: %w", dbName, err)
	}
	return nil
}

func (p *PostgresPool) Close() error {
	if p == nil {
		return nil
	}
	p.closeOnce.Do(func() {
		if p.adminPool != nil {
			if p.external && p.templateDB != "" {
				cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				if err := p.dropDB(cleanCtx, p.templateDB); err != nil {
					p.closeErr = fmt.Errorf("cleanup template database %s: %w", p.templateDB, err)
				}
				cancel()
			}
			p.adminPool.Close()
		}
		if p.terminate != nil {
			p.terminate()
		}
	})
	return p.closeErr
}
