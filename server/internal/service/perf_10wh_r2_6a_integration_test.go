//go:build integration

package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type r26aCountingTx struct {
	pgx.Tx
	sqlCalls *atomic.Int64
}

func (t *r26aCountingTx) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	t.sqlCalls.Add(1)
	return t.Tx.Exec(ctx, sql, arguments...)
}

func (t *r26aCountingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	t.sqlCalls.Add(1)
	return t.Tx.Query(ctx, sql, args...)
}

func (t *r26aCountingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	t.sqlCalls.Add(1)
	return t.Tx.QueryRow(ctx, sql, args...)
}

type r26aCountingDB struct {
	inner    sqlc.DBTX
	sqlCalls *atomic.Int64
}

func (d *r26aCountingDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.sqlCalls.Add(1)
	return d.inner.Exec(ctx, sql, args...)
}

func (d *r26aCountingDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.sqlCalls.Add(1)
	return d.inner.Query(ctx, sql, args...)
}

func (d *r26aCountingDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	d.sqlCalls.Add(1)
	return d.inner.QueryRow(ctx, sql, args...)
}

type r26aCountingStore struct {
	inner    *store.Store
	sqlCalls atomic.Int64
	txCalls  atomic.Int64
}

func (s *r26aCountingStore) Queries() *sqlc.Queries {
	return sqlc.New(&r26aCountingDB{inner: s.inner.Pool(), sqlCalls: &s.sqlCalls})
}

func (s *r26aCountingStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	s.txCalls.Add(1)
	return s.inner.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		ct := &r26aCountingTx{Tx: tx, sqlCalls: &s.sqlCalls}
		return fn(sqlc.New(ct))
	})
}

func (s *r26aCountingStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.txCalls.Add(1)
	return s.inner.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		ct := &r26aCountingTx{Tx: tx, sqlCalls: &s.sqlCalls}
		return fn(sqlc.New(ct))
	})
}

func (s *r26aCountingStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.txCalls.Add(1)
	return s.inner.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
		ct := &r26aCountingTx{Tx: tx, sqlCalls: &s.sqlCalls}
		return fn(sqlc.New(ct), ct)
	})
}

type r26aMockSMTP struct {
	ln            net.Listener
	greetingDelay time.Duration
	conns         atomic.Int64
	delivered     atomic.Int64
	wg            sync.WaitGroup
}

func startR26AMockSMTP(tb testing.TB, greetingDelay time.Duration) *r26aMockSMTP {
	tb.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	s := &r26aMockSMTP{ln: ln, greetingDelay: greetingDelay}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go s.serve(conn)
		}
	}()
	tb.Cleanup(func() {
		_ = ln.Close()
		s.wg.Wait()
	})
	return s
}

func (s *r26aMockSMTP) serve(conn net.Conn) {
	defer s.wg.Done()
	defer func() { _ = conn.Close() }()
	s.conns.Add(1)
	if s.greetingDelay > 0 {
		time.Sleep(s.greetingDelay)
	}
	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)
	writeLine := func(line string) bool {
		if _, err := w.WriteString(line + "\r\n"); err != nil {
			return false
		}
		return w.Flush() == nil
	}
	if !writeLine("220 r26a.smtp.local ESMTP") {
		return
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		upper := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(upper, "EHLO"):
			if !writeLine("250-r26a.smtp.local") || !writeLine("250 OK") {
				return
			}
		case strings.HasPrefix(upper, "HELO"), strings.HasPrefix(upper, "MAIL FROM:"), strings.HasPrefix(upper, "RCPT TO:"), upper == "RSET":
			if !writeLine("250 OK") {
				return
			}
		case upper == "DATA":
			if !writeLine("354 Go ahead") {
				return
			}
			for {
				dl, derr := r.ReadString('\n')
				if derr != nil {
					return
				}
				if dl == ".\r\n" || dl == ".\n" {
					break
				}
			}
			s.delivered.Add(1)
			if !writeLine("250 Queued") {
				return
			}
		case upper == "QUIT":
			_ = writeLine("221 Bye")
			return
		default:
			if !writeLine("502 Unsupported") {
				return
			}
		}
	}
}

type r26aMockS3 struct {
	rtt             time.Duration
	mu              sync.RWMutex
	keys            map[string]struct{}
	failDelete      error
	listCalls       atomic.Int64
	listPrefixCalls atomic.Int64
	deleteCalls     atomic.Int64
	deleteBatchCall atomic.Int64
	deletedKeys     atomic.Int64
}

func newR26AMockS3(rtt time.Duration) *r26aMockS3 {
	return &r26aMockS3{rtt: rtt, keys: make(map[string]struct{})}
}

func (m *r26aMockS3) put(key string) {
	m.mu.Lock()
	m.keys[key] = struct{}{}
	m.mu.Unlock()
}

func (m *r26aMockS3) List(ctx context.Context, _ objectstore.Scope, prefix string) ([]objectstore.ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.listCalls.Add(1)
	if m.rtt > 0 {
		time.Sleep(m.rtt)
	}
	dir := ""
	if prefix != "" {
		dir = strings.TrimSuffix(prefix, "/") + "/"
	}
	m.mu.RLock()
	var out []objectstore.ObjectInfo
	for k := range m.keys {
		if dir == "" || strings.HasPrefix(k, dir) {
			out = append(out, objectstore.ObjectInfo{Key: k})
		}
	}
	m.mu.RUnlock()
	return out, nil
}

func (m *r26aMockS3) ListKeyPrefix(ctx context.Context, _ objectstore.Scope, keyPrefix string) ([]objectstore.ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.listPrefixCalls.Add(1)
	if m.rtt > 0 {
		time.Sleep(m.rtt)
	}
	m.mu.RLock()
	var out []objectstore.ObjectInfo
	for k := range m.keys {
		if strings.HasPrefix(k, keyPrefix) {
			out = append(out, objectstore.ObjectInfo{Key: k})
		}
	}
	m.mu.RUnlock()
	return out, nil
}

func (m *r26aMockS3) Delete(ctx context.Context, _ objectstore.Scope, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.deleteCalls.Add(1)
	if m.rtt > 0 {
		time.Sleep(m.rtt)
	}
	m.mu.Lock()
	if m.failDelete != nil {
		err := m.failDelete
		m.mu.Unlock()
		return err
	}
	delete(m.keys, key)
	m.mu.Unlock()
	m.deletedKeys.Add(1)
	return nil
}

func (m *r26aMockS3) DeleteBatch(ctx context.Context, _ objectstore.Scope, keys []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.deleteBatchCall.Add(1)
	if m.rtt > 0 {
		time.Sleep(m.rtt)
	}
	m.mu.Lock()
	if m.failDelete != nil {
		err := m.failDelete
		m.mu.Unlock()
		return err
	}
	for _, k := range keys {
		delete(m.keys, k)
	}
	m.mu.Unlock()
	m.deletedKeys.Add(int64(len(keys)))
	return nil
}

func (m *r26aMockS3) hasKey(key string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.keys[key]
	return ok
}

func (m *r26aMockS3) totalRPCs() int64 {
	return m.listCalls.Load() + m.listPrefixCalls.Load() + m.deleteCalls.Load() + m.deleteBatchCall.Load()
}

func BenchmarkR26ASetSecurityPolicyPG18(b *testing.B) {
	ctx := context.Background()
	db, _ := openIntegrationDB(b)
	smtpSrv := startR26AMockSMTP(b, 20*time.Millisecond)
	mailer, err := notify.NewSMTPMailer(notify.SMTPConfig{
		Addr:    smtpSrv.ln.Addr().String(),
		From:    "OpenGent <noreply@example.test>",
		Timeout: 10 * time.Second,
	})
	if err != nil {
		b.Fatal(err)
	}
	notifier := notify.New(mailer, i18n.MustNew(), "https://console.example.test")

	const memberCount = 500
	tenantID := ids.New(ids.Tenant)
	adminID := ids.New(ids.User)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id) VALUES ($1, 'Perf Corp', 'perf-corp', 'active', 'pln_default')`, tenantID); err != nil {
			return err
		}
		for i := range memberCount {
			uid := ids.New(ids.User)
			role := authz.Member
			if i == 0 {
				uid = adminID
				role = authz.TenantAdmin
			}
			loc := "en-US"
			if i%2 == 1 {
				loc = "zh-CN"
			}
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status, locale) VALUES ($1, $2, $3, 'human', 'active', $4)`,
				uid, fmt.Sprintf("m-%04d@example.test", i), fmt.Sprintf("Member %d", i), loc); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, $3, 'active')`,
				tenantID, uid, role); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatalf("seed SetSecurityPolicy bench: %v", err)
	}

	svc := NewTenantService(db, audit.NewRecorder(clock.Real{}), nil, nil)
	svc.SetNotifier(notifier, slog.New(slog.NewTextHandler(io.Discard, nil)))
	adminCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: adminID}),
		tenant.Scope{TenantID: tenantID, Slug: "perf-corp", Status: domain.TenantActive, Role: authz.TenantAdmin},
	)

	b.ResetTimer()
	for i := range b.N {
		mode := domain.BreakGlassOwnerApproval
		if i%2 == 1 {
			mode = domain.BreakGlassNotify
		}
		if _, err := svc.SetSecurityPolicy(adminCtx, domain.SecurityPolicy{
			MinSandboxLevel:    "standard",
			BreakGlassApproval: mode,
		}, SecurityPolicyOptions{}); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	if err := svc.WaitPolicyNotifications(ctx); err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(smtpSrv.conns.Load())/float64(b.N), "smtp_conns/op")
	b.ReportMetric(float64(smtpSrv.delivered.Load())/float64(b.N), "mails/op")
}

func BenchmarkR26ASetSecurityPolicyEndToEndFlushPG18(b *testing.B) {
	ctx := context.Background()
	db, _ := openIntegrationDB(b)
	smtpSrv := startR26AMockSMTP(b, 20*time.Millisecond)
	mailer, err := notify.NewSMTPMailer(notify.SMTPConfig{
		Addr:    smtpSrv.ln.Addr().String(),
		From:    "OpenGent <noreply@example.test>",
		Timeout: 10 * time.Second,
	})
	if err != nil {
		b.Fatal(err)
	}
	notifier := notify.New(mailer, i18n.MustNew(), "https://console.example.test")

	const memberCount = 500
	tenantID := ids.New(ids.Tenant)
	adminID := ids.New(ids.User)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id) VALUES ($1, 'Perf Flush', 'perf-flush', 'active', 'pln_default')`, tenantID); err != nil {
			return err
		}
		for i := range memberCount {
			uid := ids.New(ids.User)
			role := authz.Member
			if i == 0 {
				uid = adminID
				role = authz.TenantAdmin
			}
			loc := "en-US"
			if i%2 == 1 {
				loc = "zh-CN"
			}
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status, locale) VALUES ($1, $2, $3, 'human', 'active', $4)`,
				uid, fmt.Sprintf("f-%04d@example.test", i), fmt.Sprintf("Member %d", i), loc); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, $3, 'active')`,
				tenantID, uid, role); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatalf("seed SetSecurityPolicy flush bench: %v", err)
	}

	svc := NewTenantService(db, audit.NewRecorder(clock.Real{}), nil, nil)
	svc.SetNotifier(notifier, slog.New(slog.NewTextHandler(io.Discard, nil)))
	adminCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: adminID}),
		tenant.Scope{TenantID: tenantID, Slug: "perf-flush", Status: domain.TenantActive, Role: authz.TenantAdmin},
	)

	b.ResetTimer()
	for i := range b.N {
		mode := domain.BreakGlassOwnerApproval
		if i%2 == 1 {
			mode = domain.BreakGlassNotify
		}
		if _, err := svc.SetSecurityPolicy(adminCtx, domain.SecurityPolicy{
			MinSandboxLevel:    "standard",
			BreakGlassApproval: mode,
		}, SecurityPolicyOptions{}); err != nil {
			b.Fatal(err)
		}
		if err := svc.WaitPolicyNotifications(ctx); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(smtpSrv.conns.Load())/float64(b.N), "smtp_conns/op")
	b.ReportMetric(float64(smtpSrv.delivered.Load())/float64(b.N), "mails/op")
}

func BenchmarkR26AProjectDeleteSnapshotsPG18(b *testing.B) {
	ctx := context.Background()
	db, _ := openIntegrationDB(b)
	const (
		instCount    = 20
		snapsPerInst = 20
		image        = "registry.example.test/opengent/runtime@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	)

	tenantID := ids.New(ids.Tenant)
	adminID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	targetID := ids.New(ids.Target)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status) VALUES ($1,'v1.0.0',$2,'1.0.0','1.0.0','published')`, rtID, image); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id) VALUES ($1, 'Snap Perf', 'snap-perf', 'active', 'pln_default')`, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status) VALUES ($1, 'admin@snap.test', 'Admin', 'human', 'active')`, adminID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'tenant_admin', 'active')`, tenantID, adminID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'tgt', 'docker')`, targetID, tenantID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		b.Fatalf("seed tenant: %v", err)
	}

	osScope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		b.Fatal(err)
	}
	adminCtx := tenant.With(
		auth.WithIdentity(ctx, auth.Identity{UserID: adminID}),
		tenant.Scope{TenantID: tenantID, Slug: "snap-perf", Status: domain.TenantActive, Role: authz.TenantAdmin},
	)

	var totalSQL, totalTx, totalS3RPCs int64
	b.ResetTimer()
	for iter := range b.N {
		b.StopTimer()
		projectID := ids.New(ids.Project)
		s3 := newR26AMockS3(5 * time.Millisecond)
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug, status) VALUES ($1, $2, $3, $4, 'active')`,
				projectID, tenantID, fmt.Sprintf("Proj %d", iter), fmt.Sprintf("proj-%d-%s", iter, projectID[len(projectID)-6:])); err != nil {
				return err
			}
			for i := range instCount {
				instID := ids.New(ids.Instance)
				if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
					(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, target_id)
					VALUES ($1,$2,$3,$4,$5,'purged','stopped','standard',1000,1073741824,10737418240,$6,$7,$8)`,
					instID, tenantID, projectID, adminID, fmt.Sprintf("inst-%d", i), rtID, image, targetID); err != nil {
					return err
				}
				var prevPackID string
				for range snapsPerInst {
					snapID := ids.New(ids.Snapshot)
					snapKey, err := osScope.Key("instances", instID, "snapshots", snapID)
					if err != nil {
						return err
					}
					s3.put(snapKey + "/index.enc")
					if _, err := tx.Exec(ctx, `INSERT INTO snapshots
						(id, tenant_id, project_id, instance_id, owner_id, type, status, object_key, size_bytes, format_version, index_bytes, referenced_bytes, runtime_version_id, completed_at)
						VALUES ($1,$2,$3,$4,$5,'manual','available',$6,4096,2,512,4096,$7,now())`,
						snapID, tenantID, projectID, instID, adminID, snapKey, rtID); err != nil {
						return err
					}
					packID := fmt.Sprintf("%s-00001", snapID)
					packKey, err := osScope.Key("instances", instID, "packs", packID)
					if err != nil {
						return err
					}
					s3.put(packKey)
					if _, err := tx.Exec(ctx, `INSERT INTO snapshot_packs (id, tenant_id, project_id, instance_id, owner_id, object_key, size_bytes)
						VALUES ($1,$2,$3,$4,$5,$6,4096)`,
						packID, tenantID, projectID, instID, adminID, packKey); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, `INSERT INTO snapshot_pack_refs (tenant_id, snapshot_id, pack_id) VALUES ($1,$2,$3)`,
						tenantID, snapID, packID); err != nil {
						return err
					}
					if prevPackID != "" {
						if _, err := tx.Exec(ctx, `INSERT INTO snapshot_pack_refs (tenant_id, snapshot_id, pack_id) VALUES ($1,$2,$3)`,
							tenantID, snapID, prevPackID); err != nil {
							return err
						}
					}
					prevPackID = packID
				}
			}
			return nil
		}); err != nil {
			b.Fatalf("seed project snapshots: %v", err)
		}

		cs := &r26aCountingStore{inner: db}
		rec := audit.NewRecorder(clock.Real{})
		snapSvc := NewSnapshotService(cs, rec, s3)
		projSvc := NewProjectService(cs, rec, nil, snapSvc)

		b.StartTimer()
		if err := projSvc.Delete(adminCtx, projectID); err != nil {
			b.Fatalf("ProjectService.Delete: %v", err)
		}
		b.StopTimer()
		totalSQL += cs.sqlCalls.Load()
		totalTx += cs.txCalls.Load()
		totalS3RPCs += s3.totalRPCs()
	}
	b.ReportMetric(float64(totalSQL)/float64(b.N), "sql_calls/op")
	b.ReportMetric(float64(totalTx)/float64(b.N), "txs/op")
	b.ReportMetric(float64(totalS3RPCs)/float64(b.N), "s3_rpcs/op")
}

func BenchmarkR26ABreakGlassSweepExpiredPG18(b *testing.B) {
	ctx := context.Background()
	db, _ := openIntegrationDB(b)
	const (
		grantCount = 100
		image      = "registry.example.test/opengent/runtime@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	)

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	tenantID := ids.New(ids.Tenant)
	projectID := ids.New(ids.Project)
	rtID := ids.New(ids.RuntimeVersion)
	targetID := ids.New(ids.Target)
	owners := make([]string, 10)
	requesters := make([]string, 20)
	instIDs := make([]string, 20)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status) VALUES ($1,'v1.0.0',$2,'1.0.0','1.0.0','published')`, rtID, image); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id) VALUES ($1, 'BG Perf', 'bg-perf', 'active', 'pln_default')`, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug, status) VALUES ($1, $2, 'BG Proj', 'bg-proj', 'active')`, projectID, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'tgt', 'docker')`, targetID, tenantID); err != nil {
			return err
		}
		for i := range owners {
			owners[i] = ids.New(ids.User)
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status, locale) VALUES ($1, $2, $3, 'human', 'active', 'en-US')`,
				owners[i], fmt.Sprintf("owner-%02d@bg.test", i), fmt.Sprintf("Owner %d", i)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, tenantID, owners[i]); err != nil {
				return err
			}
		}
		for i := range requesters {
			requesters[i] = ids.New(ids.User)
			loc := "en-US"
			if i%2 == 1 {
				loc = "zh-CN"
			}
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status, locale) VALUES ($1, $2, $3, 'human', 'active', $4)`,
				requesters[i], fmt.Sprintf("req-%02d@bg.test", i), fmt.Sprintf("Req %d", i), loc); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'tenant_admin', 'active')`, tenantID, requesters[i]); err != nil {
				return err
			}
		}
		for i := range instIDs {
			instIDs[i] = ids.New(ids.Instance)
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, target_id)
				VALUES ($1,$2,$3,$4,$5,'stopped','stopped','standard',1000,1073741824,10737418240,$6,$7,$8)`,
				instIDs[i], tenantID, projectID, owners[i%len(owners)], fmt.Sprintf("bg-inst-%02d", i), rtID, image, targetID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatalf("seed BreakGlass bench: %v", err)
	}

	notifier := notify.New(nil, i18n.MustNew(), "https://console.example.test")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	var totalSQL, totalTx int64
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `DELETE FROM break_glass_grants WHERE tenant_id = $1`, tenantID); err != nil {
				return err
			}
			for i := range grantCount {
				gid := ids.New(ids.BreakGlassGrant)
				instIdx := i / 5
				reqIdx := i % len(requesters)
				kind := domain.GrantKindBreakGlass
				if i%5 == 0 {
					kind = domain.GrantKindShare
				}
				if _, err := tx.Exec(ctx, `INSERT INTO break_glass_grants
					(id, tenant_id, project_id, instance_id, owner_id, requester_id, reason, duration_minutes, include_filesystem, approval_mode, status, activated_at, expires_at, sessions_revoked, kind)
					VALUES ($1,$2,$3,$4,$5,$6,'incident investigation benchmark',30,false,'notify','active',$7,$8,true,$9)`,
					gid, tenantID, projectID, instIDs[instIdx], owners[instIdx%len(owners)], requesters[reqIdx], now.Add(-time.Hour), now.Add(-time.Minute), kind); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			b.Fatalf("seed expired grants: %v", err)
		}

		cs := &r26aCountingStore{inner: db}
		svc := NewBreakGlassService(cs, audit.NewRecorder(fixedClock(now)), fixedClock(now), notifier, nil, nil, logger)

		b.StartTimer()
		if err := svc.Sweep(ctx, now); err != nil {
			b.Fatalf("BreakGlassService.Sweep: %v", err)
		}
		b.StopTimer()
		totalSQL += cs.sqlCalls.Load()
		totalTx += cs.txCalls.Load()
	}
	b.ReportMetric(float64(totalSQL)/float64(b.N), "sql_calls/op")
	b.ReportMetric(float64(totalTx)/float64(b.N), "txs/op")
}

func TestRemoveSystemBatchMixedStatesCrashSafetyAndPinsPG18(t *testing.T) {
	ctx := context.Background()
	db, _ := openIntegrationDB(t)
	const image = "registry.example.test/opengent/runtime@sha256:1111111111111111111111111111111111111111111111111111111111111111"

	tenantID := ids.New(ids.Tenant)
	projectID := ids.New(ids.Project)
	adminID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	targetID := ids.New(ids.Target)
	inst1 := ids.New(ids.Instance)
	inst2 := ids.New(ids.Instance)
	instArchived := ids.New(ids.Instance)
	instRecovery := ids.New(ids.Instance)
	instGrant := ids.New(ids.Instance)
	instBusy := ids.New(ids.Instance)
	instCopyPin := ids.New(ids.Instance)
	instCrash := ids.New(ids.Instance)

	osScope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		t.Fatal(err)
	}
	s3 := newR26AMockS3(0)

	snapV2A := ids.New(ids.Snapshot)
	snapV2B := ids.New(ids.Snapshot)
	snapV1 := ids.New(ids.Snapshot)
	snapDeleting := ids.New(ids.Snapshot)
	snapQuiesce := ids.New(ids.Snapshot)
	snapDeferred := ids.New(ids.Snapshot)
	snapInst2A := ids.New(ids.Snapshot)
	snapInst2B := ids.New(ids.Snapshot)
	snapArchived := ids.New(ids.Snapshot)
	snapRecSource := ids.New(ids.Snapshot)
	snapGrantPinned := ids.New(ids.Snapshot)
	snapBusy := ids.New(ids.Snapshot)
	snapCopyPinned := ids.New(ids.Snapshot)
	snapCrash := ids.New(ids.Snapshot)

	keyOf := func(instID, snapID string) string {
		k, kerr := osScope.Key("instances", instID, "snapshots", snapID)
		if kerr != nil {
			t.Fatal(kerr)
		}
		return k
	}
	packKeyOf := func(instID, packID string) string {
		k, kerr := osScope.Key("instances", instID, "packs", packID)
		if kerr != nil {
			t.Fatal(kerr)
		}
		return k
	}

	deferredObjKey := keyOf(inst1, snapDeferred) + "/00000"
	unregPackKey := packKeyOf(inst1, snapV2A+"-unreg")
	sharedPack1 := snapV2A + "-00001"
	sharedPack1Key := packKeyOf(inst1, sharedPack1)
	sharedPack2 := snapInst2A + "-00001"
	sharedPack2Key := packKeyOf(inst2, sharedPack2)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status) VALUES ($1,'v1.0.0',$2,'1.0.0','1.0.0','published')`, rtID, image); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id) VALUES ($1, 'Snap Matrix', 'snap-matrix', 'active', 'pln_default')`, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status) VALUES ($1, 'snap-admin@example.test', 'Admin', 'human', 'active')`, adminID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'tenant_admin', 'active')`, tenantID, adminID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug, status) VALUES ($1, $2, 'Snap Proj', 'snap-proj', 'active')`, projectID, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'tgt', 'docker')`, targetID, tenantID); err != nil {
			return err
		}

		mkInst := func(id, name, state string) error {
			_, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, target_id)
				VALUES ($1,$2,$3,$4,$5,$6,'stopped','standard',1000,1073741824,10737418240,$7,$8,$9)`,
				id, tenantID, projectID, adminID, name, state, rtID, image, targetID)
			return err
		}
		for _, item := range []struct{ id, name, state string }{
			{inst1, "i1", string(domain.StatePurged)},
			{inst2, "i2", string(domain.StatePurged)},
			{instArchived, "i-arch", string(domain.StateArchived)},
			{instRecovery, "i-rec", string(domain.StateStopped)},
			{instGrant, "i-grant", string(domain.StatePurged)},
			{instBusy, "i-busy", string(domain.StateRunning)},
			{instCopyPin, "i-pin", string(domain.StatePurged)},
			{instCrash, "i-crash", string(domain.StatePurged)},
		} {
			if err := mkInst(item.id, item.name, item.state); err != nil {
				return err
			}
		}

		mkSnap := func(id, instID, status, objKey string, fmtVer int, size int64, cleanupPending bool, presignState string) error {
			var completedAt any
			if status == SnapshotAvailable {
				completedAt = time.Now().UTC()
			}
			_, err := tx.Exec(ctx, `INSERT INTO snapshots
				(id, tenant_id, project_id, instance_id, owner_id, type, status, object_key, size_bytes, format_version, runtime_version_id, object_cleanup_pending, presign_state, completed_at)
				VALUES ($1,$2,$3,$4,$5,'manual',$6,$7,$8,$9,$10,$11,$12,$13)`,
				id, tenantID, projectID, instID, adminID, status, objKey, size, fmtVer, rtID, cleanupPending, presignState, completedAt)
			return err
		}

		for _, s := range []struct {
			id, instID, status, objKey string
			fmtVer                     int
			size                       int64
			cleanupPending             bool
			presignState               string
		}{
			{snapV2A, inst1, SnapshotAvailable, keyOf(inst1, snapV2A), 2, 1001, false, "never_presigned"},
			{snapV2B, inst1, SnapshotAvailable, keyOf(inst1, snapV2B), 2, 1002, false, "never_presigned"},
			{snapV1, inst1, SnapshotAvailable, keyOf(inst1, snapV1), 1, 1003, false, "never_presigned"},
			{snapDeleting, inst1, SnapshotDeleting, keyOf(inst1, snapDeleting), 1, 1004, false, "never_presigned"},
			{snapQuiesce, inst1, SnapshotFailed, "", 1, 0, true, "never_presigned"},
			{snapDeferred, inst1, SnapshotFailed, keyOf(inst1, snapDeferred), 1, 0, true, "presigned"},
			{snapInst2A, inst2, SnapshotAvailable, keyOf(inst2, snapInst2A), 2, 2001, false, "never_presigned"},
			{snapInst2B, inst2, SnapshotAvailable, keyOf(inst2, snapInst2B), 2, 2002, false, "never_presigned"},
			{snapArchived, instArchived, SnapshotAvailable, keyOf(instArchived, snapArchived), 1, 3001, false, "never_presigned"},
			{snapRecSource, instRecovery, SnapshotAvailable, keyOf(instRecovery, snapRecSource), 1, 3002, false, "never_presigned"},
			{snapGrantPinned, instGrant, SnapshotAvailable, keyOf(instGrant, snapGrantPinned), 1, 3003, false, "never_presigned"},
			{snapBusy, instBusy, SnapshotAvailable, keyOf(instBusy, snapBusy), 1, 3004, false, "never_presigned"},
			{snapCopyPinned, instCopyPin, SnapshotAvailable, keyOf(instCopyPin, snapCopyPinned), 1, 3005, false, "never_presigned"},
			{snapCrash, instCrash, SnapshotAvailable, keyOf(instCrash, snapCrash), 1, 3006, false, "never_presigned"},
		} {
			if err := mkSnap(s.id, s.instID, s.status, s.objKey, s.fmtVer, s.size, s.cleanupPending, s.presignState); err != nil {
				return err
			}
			if s.objKey != "" {
				s3.put(s.objKey + "/00000")
			}
		}
		s3.put(unregPackKey)
		s3.put(sharedPack1Key)
		s3.put(sharedPack2Key)

		if _, err := tx.Exec(ctx, `INSERT INTO snapshot_packs (id, tenant_id, project_id, instance_id, owner_id, object_key, size_bytes) VALUES ($1,$2,$3,$4,$5,$6,4096), ($7,$2,$3,$8,$5,$9,4096)`,
			sharedPack1, tenantID, projectID, inst1, adminID, sharedPack1Key,
			sharedPack2, inst2, sharedPack2Key); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO snapshot_pack_refs (tenant_id, snapshot_id, pack_id) VALUES ($1,$2,$3), ($1,$4,$3), ($1,$5,$6), ($1,$7,$6)`,
			tenantID, snapV2A, sharedPack1, snapV2B, snapInst2A, sharedPack2, snapInst2B); err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET archive_snapshot_id = $1 WHERE id = $2`, snapArchived, instArchived); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO instance_recoveries (tenant_id, instance_id, project_id, snapshot_id) VALUES ($1,$2,$3,$4)`,
			tenantID, instRecovery, projectID, snapRecSource); err != nil {
			return err
		}
		grantOpID := ids.New(ids.Operation)
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, actor_type) VALUES ($1,$2,$3,$4,'create','succeeded','system')`,
			grantOpID, tenantID, projectID, inst1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO snapshot_restore_grants (id, tenant_id, owner_id, source_snapshot_id, source_instance_id, dest_instance_id, operation_id, expires_at) VALUES ($1,$2,$3,$4,$5,$6,$7,now() + interval '1 hour')`,
			ids.New(ids.Operation), tenantID, adminID, snapGrantPinned, instGrant, inst1, grantOpID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, actor_type) VALUES ($1,$2,$3,$4,'snapshot','running','system')`,
			ids.New(ids.Operation), tenantID, projectID, instBusy); err != nil {
			return err
		}
		intentOpID := ids.New(ids.Operation)
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, actor_type) VALUES ($1,$2,$3,$4,'create','succeeded','system')`,
			intentOpID, tenantID, projectID, instCopyPin); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO sandbox_creation_intents (id, tenant_id, original_project_id, project_id, instance_id, operation_id, target_id, attempt_seq, destination_fingerprint, copy_proof_pin_snapshot_id) VALUES ($1,$2,$3,$3,$4,$5,$6,1,'fp-test',$7)`,
			ids.New(ids.Operation), tenantID, projectID, instCopyPin, intentOpID, targetID, snapCopyPinned); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed PG18 snapshot matrix: %v", err)
	}

	rec := audit.NewRecorder(clock.Real{})
	svc := NewSnapshotService(db, rec, s3)

	t.Run("MixedEligibleQuiesceDeferredDeletingAndMissing", func(t *testing.T) {
		idsBatch := []string{
			snapV2A, snapV2B, snapV1, snapDeleting, snapQuiesce, snapDeferred,
			snapInst2A, snapInst2B, "snp_missing_1", snapV2A,
		}
		if err := svc.RemoveSystemBatch(ctx, tenantID, idsBatch, "project_deleted"); err != nil {
			t.Fatalf("RemoveSystemBatch mixed: %v", err)
		}
		if s3.hasKey(unregPackKey) || s3.hasKey(sharedPack1Key) || s3.hasKey(sharedPack2Key) {
			t.Fatal("expected v2 registered orphan and unregistered packs deleted from S3")
		}
		if !s3.hasKey(deferredObjKey) {
			t.Fatal("deferred snapshot object must NOT be deleted")
		}

		var remainingIDs []string
		var deferredFlag bool
		var packCount int64
		var auditMap map[string]map[string]any
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT id, delete_after_cleanup FROM snapshots WHERE tenant_id = $1 AND instance_id IN ($2, $3)`, tenantID, inst1, inst2)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				var dac bool
				if err := rows.Scan(&id, &dac); err != nil {
					return err
				}
				remainingIDs = append(remainingIDs, id)
				if id == snapDeferred {
					deferredFlag = dac
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM snapshot_packs WHERE tenant_id = $1 AND instance_id IN ($2, $3)`, tenantID, inst1, inst2).Scan(&packCount); err != nil {
				return err
			}
			arows, err := tx.Query(ctx, `SELECT resource_id, params_digest FROM audit_logs WHERE tenant_id = $1 AND action = 'deleteInstanceSnapshot'`, tenantID)
			if err != nil {
				return err
			}
			defer arows.Close()
			auditMap = make(map[string]map[string]any)
			for arows.Next() {
				var rid string
				var raw []byte
				if err := arows.Scan(&rid, &raw); err != nil {
					return err
				}
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				auditMap[rid] = p
			}
			return arows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(remainingIDs, []string{snapDeferred}) || !deferredFlag {
			t.Fatalf("remaining=%v deferredFlag=%v, want [%s] true", remainingIDs, deferredFlag, snapDeferred)
		}
		if packCount != 0 {
			t.Fatalf("packCount = %d, want 0", packCount)
		}
		for _, wantDeleted := range []string{snapV2A, snapV2B, snapV1, snapDeleting, snapQuiesce, snapInst2A, snapInst2B} {
			p, ok := auditMap[wantDeleted]
			if !ok || p["reason"] != "project_deleted" || p["deferred"] != nil {
				t.Fatalf("audit for %s = %v (found=%v), want reason=project_deleted non-deferred", wantDeleted, p, ok)
			}
		}
		if p := auditMap[snapDeferred]; p["deferred"] != true || p["reason"] != "project_deleted" {
			t.Fatalf("audit for deferred %s = %v, want deferred=true", snapDeferred, p)
		}
	})

	t.Run("AllFivePinTypesBlockDeletionAtomically", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			snapID string
		}{
			{"archive_snapshot_id", snapArchived},
			{"instance_recovery", snapRecSource},
			{"restore_grant", snapGrantPinned},
			{"operation_in_progress", snapBusy},
			{"copy_proof_pin", snapCopyPinned},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := svc.RemoveSystemBatch(ctx, tenantID, []string{tc.snapID}, "project_deleted")
				if errs.From(err).Code != errs.CodeInvalidState {
					t.Fatalf("RemoveSystemBatch(%s) err = %v, want INVALID_STATE", tc.name, err)
				}
				var status string
				if qerr := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
					return tx.QueryRow(ctx, `SELECT status FROM snapshots WHERE id = $1`, tc.snapID).Scan(&status)
				}); qerr != nil {
					t.Fatal(qerr)
				}
				if status != SnapshotAvailable {
					t.Fatalf("pinned snapshot %s status mutated to %q", tc.name, status)
				}
			})
		}
	})

	t.Run("CrashSafetyCommitsDeletingBeforeS3AndRetriesCleanly", func(t *testing.T) {
		s3.mu.Lock()
		s3.failDelete = errors.New("s3 503 outage")
		s3.mu.Unlock()

		err := svc.RemoveSystemBatch(ctx, tenantID, []string{snapCrash}, "tenant deleted")
		if errs.From(err).Code != errs.CodeUnavailable {
			t.Fatalf("RemoveSystemBatch during S3 outage = %v, want UNAVAILABLE", err)
		}
		var status string
		if qerr := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT status FROM snapshots WHERE id = $1`, snapCrash).Scan(&status)
		}); qerr != nil {
			t.Fatal(qerr)
		}
		if status != SnapshotDeleting {
			t.Fatalf("status after S3 outage = %q, want deleting", status)
		}

		s3.mu.Lock()
		s3.failDelete = nil
		s3.mu.Unlock()

		if err := svc.RemoveSystemBatch(ctx, tenantID, []string{snapCrash}, "tenant deleted"); err != nil {
			t.Fatalf("RemoveSystemBatch retry = %v", err)
		}
		var count int64
		if qerr := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM snapshots WHERE id = $1`, snapCrash).Scan(&count)
		}); qerr != nil {
			t.Fatal(qerr)
		}
		if count != 0 || s3.hasKey(keyOf(instCrash, snapCrash)+"/00000") {
			t.Fatalf("retry left count=%d or S3 object intact", count)
		}
	})

	t.Run("ProjectDeleteAndTenantPurgeParityPG18", func(t *testing.T) {
		purgeTenantID := ids.New(ids.Tenant)
		purgeProj1 := ids.New(ids.Project)
		purgeProj2 := ids.New(ids.Project)
		purgeAdmin := ids.New(ids.User)
		purgeTarget := ids.New(ids.Target)
		instP1 := ids.New(ids.Instance)
		instP1Orphan := ids.New(ids.Instance)
		instP2 := ids.New(ids.Instance)
		snapP1A := ids.New(ids.Snapshot)
		snapP1B := ids.New(ids.Snapshot)
		snapP2A := ids.New(ids.Snapshot)
		snapP2B := ids.New(ids.Snapshot)

		purgeScope, serr := objectstore.TenantScope(purgeTenantID)
		if serr != nil {
			t.Fatal(serr)
		}
		purgeS3 := newR26AMockS3(0)
		pKey := func(instID, snapID string) string {
			k, kerr := purgeScope.Key("instances", instID, "snapshots", snapID)
			if kerr != nil {
				t.Fatal(kerr)
			}
			return k
		}
		pPackKey := func(instID, packID string) string {
			k, kerr := purgeScope.Key("instances", instID, "packs", packID)
			if kerr != nil {
				t.Fatal(kerr)
			}
			return k
		}

		packP1 := snapP1A + "-00001"
		packOrphan := "orphan-00001"
		packP2 := snapP2A + "-00001"
		extraTenantKey, err := purgeScope.Key("misc", "stray.bin")
		if err != nil {
			t.Fatal(err)
		}

		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id, delete_after) VALUES ($1, 'Purge Parity', 'purge-parity', 'deleting', 'pln_default', now() - interval '1 hour')`, purgeTenantID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status) VALUES ($1, 'purge-admin@example.test', 'Admin', 'human', 'active')`, purgeAdmin); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'tenant_admin', 'active')`, purgeTenantID, purgeAdmin); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'tgt', 'docker')`, purgeTarget, purgeTenantID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug, status) VALUES ($1,$3,'P1','p1','active'), ($2,$3,'P2','p2','active')`, purgeProj1, purgeProj2, purgeTenantID); err != nil {
				return err
			}
			for _, item := range []struct{ id, proj, name string }{
				{instP1, purgeProj1, "ip1"},
				{instP1Orphan, purgeProj1, "ip1o"},
				{instP2, purgeProj2, "ip2"},
			} {
				if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
					(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, target_id)
					VALUES ($1,$2,$3,$4,$5,'purged','stopped','standard',1000,1073741824,10737418240,$6,$7,$8)`,
					item.id, purgeTenantID, item.proj, purgeAdmin, item.name, rtID, image, purgeTarget); err != nil {
					return err
				}
			}
			for _, s := range []struct{ id, proj, inst string }{
				{snapP1A, purgeProj1, instP1},
				{snapP1B, purgeProj1, instP1},
				{snapP2A, purgeProj2, instP2},
				{snapP2B, purgeProj2, instP2},
			} {
				k := pKey(s.inst, s.id)
				purgeS3.put(k + "/index.enc")
				if _, err := tx.Exec(ctx, `INSERT INTO snapshots
					(id, tenant_id, project_id, instance_id, owner_id, type, status, object_key, size_bytes, format_version, runtime_version_id, completed_at)
					VALUES ($1,$2,$3,$4,$5,'manual','available',$6,2048,2,$7,now())`,
					s.id, purgeTenantID, s.proj, s.inst, purgeAdmin, k, rtID); err != nil {
					return err
				}
			}
			purgeS3.put(pPackKey(instP1, packP1))
			purgeS3.put(pPackKey(instP1Orphan, packOrphan))
			purgeS3.put(pPackKey(instP2, packP2))
			purgeS3.put(extraTenantKey)

			if _, err := tx.Exec(ctx, `INSERT INTO snapshot_packs (id, tenant_id, project_id, instance_id, owner_id, object_key, size_bytes) VALUES
				($1,$2,$3,$4,$5,$6,1024),
				($7,$2,$3,$8,$5,$9,1024),
				($10,$2,$11,$12,$5,$13,1024)`,
				packP1, purgeTenantID, purgeProj1, instP1, purgeAdmin, pPackKey(instP1, packP1),
				packOrphan, instP1Orphan, pPackKey(instP1Orphan, packOrphan),
				packP2, purgeProj2, instP2, pPackKey(instP2, packP2)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO snapshot_pack_refs (tenant_id, snapshot_id, pack_id) VALUES ($1,$2,$3), ($1,$4,$3), ($1,$5,$6), ($1,$7,$6)`,
				purgeTenantID, snapP1A, packP1, snapP1B, snapP2A, packP2, snapP2B); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatalf("seed project/tenant purge parity: %v", err)
		}

		pSnapSvc := NewSnapshotService(db, rec, purgeS3)
		projSvc := NewProjectService(db, rec, nil, pSnapSvc)
		adminCtx := tenant.With(
			auth.WithIdentity(ctx, auth.Identity{UserID: purgeAdmin}),
			tenant.Scope{TenantID: purgeTenantID, Slug: "purge-parity", Status: domain.TenantActive, Role: authz.TenantAdmin},
		)
		if err := projSvc.Delete(adminCtx, purgeProj1); err != nil {
			t.Fatalf("ProjectService.Delete(purgeProj1): %v", err)
		}
		if purgeS3.hasKey(pPackKey(instP1, packP1)) || purgeS3.hasKey(pPackKey(instP1Orphan, packOrphan)) {
			t.Fatal("ProjectService.Delete must collect both snapshot-backed and orphan-only instance packs")
		}

		delSvc := NewTenantDeletionService(db, rec, clock.Real{}, nil, nil, pSnapSvc, purgeS3, nil, DefaultTenantDeletionGrace, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err := delSvc.purge(ctx, sqlc.Tenant{ID: purgeTenantID, Slug: "purge-parity", Name: "Purge Parity"}); err != nil {
			t.Fatalf("TenantDeletionService.purge: %v", err)
		}
		if purgeS3.hasKey(pPackKey(instP2, packP2)) || purgeS3.hasKey(extraTenantKey) {
			t.Fatal("TenantDeletionService.purge left tenant objects behind")
		}
		var tenantExists int64
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM tenants WHERE id = $1`, purgeTenantID).Scan(&tenantExists)
		}); err != nil {
			t.Fatal(err)
		}
		if tenantExists != 0 {
			t.Fatalf("tenantExists = %d, want 0 after purge", tenantExists)
		}
	})
}

func TestBreakGlassSweepExpiredBatchLivePG18(t *testing.T) {
	ctx := context.Background()
	db, _ := openIntegrationDB(t)
	const (
		grantCount = 100
		image      = "registry.example.test/opengent/runtime@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	)

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	tenantA := ids.New(ids.Tenant)
	tenantB := ids.New(ids.Tenant)
	projA := ids.New(ids.Project)
	projB := ids.New(ids.Project)
	rtID := ids.New(ids.RuntimeVersion)
	tgtA := ids.New(ids.Target)
	tgtB := ids.New(ids.Target)
	owners := make([]string, 10)
	requesters := make([]string, 20)
	instsA := make([]string, 10)
	instsB := make([]string, 10)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status) VALUES ($1,'v1.0.0',$2,'1.0.0','1.0.0','published')`, rtID, image); err != nil {
			return err
		}
		for _, ten := range []struct{ id, slug, proj, tgt string }{
			{tenantA, "bg-live-a", projA, tgtA},
			{tenantB, "bg-live-b", projB, tgtB},
		} {
			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, plan_id) VALUES ($1,$2,$2,'active','pln_default')`, ten.id, ten.slug); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug, status) VALUES ($1,$2,'P','p','active')`, ten.proj, ten.id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1,$2,'t','docker')`, ten.tgt, ten.id); err != nil {
				return err
			}
		}
		for i := range owners {
			owners[i] = ids.New(ids.User)
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status, locale) VALUES ($1,$2,$3,'human','active','en-US')`,
				owners[i], fmt.Sprintf("live-owner-%02d@bg.test", i), fmt.Sprintf("Owner %d", i)); err != nil {
				return err
			}
		}
		for i := range requesters {
			requesters[i] = ids.New(ids.User)
			loc := "en-US"
			if i%2 == 1 {
				loc = "zh-CN"
			}
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, kind, status, locale) VALUES ($1,$2,$3,'human','active',$4)`,
				requesters[i], fmt.Sprintf("live-req-%02d@bg.test", i), fmt.Sprintf("Req %d", i), loc); err != nil {
				return err
			}
		}
		for i := range 10 {
			instsA[i] = ids.New(ids.Instance)
			instsB[i] = ids.New(ids.Instance)
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, target_id)
				VALUES ($1,$2,$3,$4,$5,'stopped','stopped','standard',1000,1073741824,10737418240,$6,$7,$8)`,
				instsA[i], tenantA, projA, owners[i], fmt.Sprintf("inst-a-%02d", i), rtID, image, tgtA); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
				(id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, target_id)
				VALUES ($1,$2,$3,$4,$5,'stopped','stopped','standard',1000,1073741824,10737418240,$6,$7,$8)`,
				instsB[i], tenantB, projB, owners[i], fmt.Sprintf("inst-b-%02d", i), rtID, image, tgtB); err != nil {
				return err
			}
		}
		for i := range grantCount {
			gid := ids.New(ids.BreakGlassGrant)
			tenID, prjID, instID, ownerID := tenantA, projA, instsA[i/10], owners[i/10]
			if i%2 == 1 {
				tenID, prjID, instID, ownerID = tenantB, projB, instsB[i/10], owners[i/10]
			}
			reqID := requesters[i%len(requesters)]
			kind := domain.GrantKindBreakGlass
			if i%5 == 0 {
				kind = domain.GrantKindShare
			}
			if kind == domain.GrantKindBreakGlass && i%4 == 0 {
				if _, err := tx.Exec(ctx, `INSERT INTO break_glass_grants
					(id, tenant_id, project_id, instance_id, owner_id, requester_id, reason, duration_minutes, include_filesystem, approval_mode, status, approval_deadline, sessions_revoked, kind)
					VALUES ($1,$2,$3,$4,$5,$6,'incident investigation timeout check',30,false,'owner_approval','pending',$7,true,$8)`,
					gid, tenID, prjID, instID, ownerID, reqID, now.Add(-time.Minute), kind); err != nil {
					return err
				}
			} else {
				if _, err := tx.Exec(ctx, `INSERT INTO break_glass_grants
					(id, tenant_id, project_id, instance_id, owner_id, requester_id, reason, duration_minutes, include_filesystem, approval_mode, status, activated_at, expires_at, sessions_revoked, kind)
					VALUES ($1,$2,$3,$4,$5,$6,'incident investigation expiry check',30,false,'notify','active',$7,$8,true,$9)`,
					gid, tenID, prjID, instID, ownerID, reqID, now.Add(-time.Hour), now.Add(-time.Minute), kind); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed BreakGlass live test: %v", err)
	}

	bm := &tenantDelBatchMailer{}
	notifier := notify.New(bm, i18n.MustNew(), "https://console.example.test")
	cs := &r26aCountingStore{inner: db}
	svc := NewBreakGlassService(cs, audit.NewRecorder(fixedClock(now)), fixedClock(now), notifier, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	if err := svc.Sweep(ctx, now); err != nil {
		t.Fatalf("Sweep live PG18: %v", err)
	}
	if got := cs.sqlCalls.Load(); got > 20 {
		t.Fatalf("sqlCalls = %d, want <= 20 (was 424+ before batching)", got)
	}

	var notifCount, expireAuditCount, timeoutAuditCount int64
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE tenant_id IN ($1, $2)`, tenantA, tenantB).Scan(&notifCount); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id IN ($1, $2) AND action = 'expireBreakGlassGrant'`, tenantA, tenantB).Scan(&expireAuditCount); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id IN ($1, $2) AND action = 'timeoutBreakGlassGrant'`, tenantA, tenantB).Scan(&timeoutAuditCount)
	}); err != nil {
		t.Fatal(err)
	}
	if notifCount != grantCount {
		t.Fatalf("persisted notifications = %d, want %d", notifCount, grantCount)
	}
	if expireAuditCount != 80 || timeoutAuditCount != 20 {
		t.Fatalf("audits expire=%d timeout=%d, want 80/20", expireAuditCount, timeoutAuditCount)
	}
	totalEmails := 0
	for _, b := range bm.batches {
		totalEmails += len(b.recipients)
	}
	if totalEmails != grantCount {
		t.Fatalf("post-commit emails sent = %d, want %d", totalEmails, grantCount)
	}
}
