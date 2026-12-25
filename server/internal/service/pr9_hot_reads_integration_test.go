//go:build integration

package service

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/envid"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type pr9HookedTxDBTX struct {
	pgx.Tx
	onQuery func(sql string)
}

func (h *pr9HookedTxDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if h.onQuery != nil {
		h.onQuery(sql)
	}
	return h.Tx.Query(ctx, sql, args...)
}

func (h *pr9HookedTxDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if h.onQuery != nil {
		h.onQuery(sql)
	}
	return h.Tx.QueryRow(ctx, sql, args...)
}

type pr9HookedStore struct {
	*store.Store
	onQuery func(sql string)
}

func (h *pr9HookedStore) WithScope(ctx context.Context, sc store.Scope, fn func(q *sqlc.Queries) error) error {
	return h.WithScopeTx(ctx, sc, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return fn(sqlc.New(&pr9HookedTxDBTX{Tx: tx, onQuery: h.onQuery}))
	})
}

func pr9IntCtx(tenantID, userID, role string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID})
	return tenant.With(ctx, tenant.Scope{TenantID: tenantID, Slug: "t1", Status: "active", Role: role})
}

func TestPR9InstanceSnapshotRepeatableReadRolloutIsolationIntegration(t *testing.T) {
	ctx := t.Context()
	db, _ := startServicePG(t)
	tenantID, _, projectID, owner1ID, _, rtID := seedServiceFixture(t, db)
	rec := audit.NewRecorder(clock.Real{})

	instID := ids.New(ids.Instance)
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: tenantID, ProjectID: projectID, OwnerID: owner1ID, Name: "snap-race",
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rtID, Image: "ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running' WHERE id = $1`, instID)
		return err
	}))

	rollout := func(target string) {
		t.Helper()
		_, err := SetEnvironmentIDRollout(ctx, db, rec, target, "test:pr9")
		require.NoError(t, err)
	}
	markApplied := func() int64 {
		t.Helper()
		rollout(domain.EnvironmentIDRolloutComplete)
		var rev int64
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: instID})
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE agent_instances SET environment_id_status = 'applied' WHERE tenant_id = $1 AND id = $2 AND environment_id_run_op_id = $3`,
				tenantID, instID, inst.EnvironmentIDRunOpID.String)
			if err != nil {
				return err
			}
			inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: instID})
			if err != nil {
				return err
			}
			rev = inst.Revision
			return nil
		}))
		return rev
	}

	memberCtx := pr9IntCtx(tenantID, owner1ID, "member")

	preRev := markApplied()
	var fired sync.Once
	hs := &pr9HookedStore{
		Store: db,
		onQuery: func(sql string) {
			if strings.Contains(sql, "-- name: GetEnvironmentIDRolloutState ") {
				fired.Do(func() { rollout(domain.EnvironmentIDRolloutPending) })
			}
		},
	}
	svc := NewInstanceService(hs, rec, clock.Real{}, nil, ConnectOptions{})
	snap, err := svc.GetSnapshot(memberCtx, instID)
	require.NoError(t, err)
	require.Equal(t, preRev, snap.Instance.Revision, "RepeatableRead must keep pre-rollback revision consistent with snapshot gate")
	env := snap.Gate.For(snap.Instance)
	require.Equal(t, envid.ForInstance(instID), env.ID)
	require.Equal(t, "applied", env.Status)

	freshSvc := NewInstanceService(db, rec, clock.Real{}, nil, ConnectOptions{})
	afterRollback, err := freshSvc.GetSnapshot(memberCtx, instID)
	require.NoError(t, err)
	require.Greater(t, afterRollback.Instance.Revision, preRev)
	envAfter := afterRollback.Gate.For(afterRollback.Instance)
	require.Equal(t, "confirming", envAfter.Status)
	require.True(t, envAfter.Pending)

	preABARev := markApplied()
	var firedABA sync.Once
	hsABA := &pr9HookedStore{
		Store: db,
		onQuery: func(sql string) {
			if strings.Contains(sql, "-- name: GetEnvironmentIDRolloutState ") {
				firedABA.Do(func() {
					rollout(domain.EnvironmentIDRolloutPending)
					rollout(domain.EnvironmentIDRolloutComplete)
				})
			}
		},
	}
	abaSvc := NewInstanceService(hsABA, rec, clock.Real{}, nil, ConnectOptions{})
	listSnap, err := abaSvc.ListSnapshot(memberCtx, InstanceFilter{Scope: "mine"}, 50, "")
	require.NoError(t, err)
	require.Len(t, listSnap.Page.Items, 1)
	require.Equal(t, preABARev, listSnap.Page.Items[0].Revision)

	postABA, err := freshSvc.ListSnapshot(memberCtx, InstanceFilter{Scope: "mine"}, 50, "")
	require.NoError(t, err)
	require.Len(t, postABA.Page.Items, 1)
	postEnv := postABA.Gate.For(postABA.Page.Items[0])
	require.Equal(t, "confirming", postEnv.Status)
	require.True(t, postEnv.Pending)
}

func TestPR9AuditRecordFailurePG18RLSIntegration(t *testing.T) {
	ctx := t.Context()
	db, _ := startServicePG(t)
	tenantID, _, _, owner1ID, _, _ := seedServiceFixture(t, db)
	auditSvc := NewAuditService(db, audit.NewRecorder(clock.Real{}))

	tenantCtx := pr9IntCtx(tenantID, owner1ID, "member")
	require.NoError(t, auditSvc.RecordFailure(tenantCtx, audit.Entry{
		Action: "deleteInstance", ResourceType: "instance", ResourceID: "ins_rls_1",
	}))

	require.NoError(t, auditSvc.RecordFailure(context.Background(), audit.Entry{
		Action: "login", ResourceType: "session", ResourceID: "ses_rls_1",
	}))

	idemTenantID := ids.New(ids.AuditLog)
	require.NoError(t, auditSvc.RecordFailure(tenantCtx, audit.Entry{
		ID: idemTenantID, Action: "deleteInstance", ResourceType: "instance", ResourceID: "ins_rls_idem",
	}))
	require.NoError(t, auditSvc.RecordFailure(tenantCtx, audit.Entry{
		ID: idemTenantID, Action: "deleteInstance", ResourceType: "instance", ResourceID: "ins_rls_idem",
	}))

	idemPlatID := ids.New(ids.AuditLog)
	require.NoError(t, auditSvc.RecordFailure(context.Background(), audit.Entry{
		ID: idemPlatID, Action: "login", ResourceType: "session", ResourceID: "ses_rls_idem",
	}))
	require.NoError(t, auditSvc.RecordFailure(context.Background(), audit.Entry{
		ID: idemPlatID, Action: "login", ResourceType: "session", ResourceID: "ses_rls_idem",
	}))

	var count int
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE resource_id IN ('ins_rls_1', 'ses_rls_1', 'ins_rls_idem', 'ses_rls_idem') AND result = 'failure'`).Scan(&count)
	}))
	require.Equal(t, 4, count)
}

func TestPR9PreviewDeleteCatalogProvidersSecretsIntegration(t *testing.T) {
	ctx := t.Context()
	db, _ := startServicePG(t)
	tenantID, otherTenantID, projectID, owner1ID, owner2ID, rtID := seedServiceFixture(t, db)
	rec := audit.NewRecorder(clock.Real{})
	box := newTestSecretBox(t)

	ins1 := ids.New(ids.Instance)
	ins2 := ids.New(ids.Instance)
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		for _, pair := range []struct{ id, owner, name string }{
			{ins1, owner1ID, "own-1"},
			{ins2, owner2ID, "other-2"},
		} {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: pair.id, TenantID: tenantID, ProjectID: projectID, OwnerID: pair.owner, Name: pair.name,
				InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
				RuntimeVersionID: rtID, Image: "ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				SandboxLevel: "standard",
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'stopped' WHERE id = $1`, pair.id); err != nil {
				return err
			}
		}
		return nil
	}))
	instSvc := NewInstanceService(db, rec, clock.Real{}, nil, ConnectOptions{})
	prev, err := instSvc.PreviewDelete(pr9IntCtx(tenantID, owner1ID, "member"), []string{ins2, "ins_missing", ins1, ins1}, false)
	require.NoError(t, err)
	require.Len(t, prev.Items, 1, "owner2's instance and missing ID must be omitted")
	require.Equal(t, ins1, prev.Items[0].InstanceID)

	v1 := ids.New(ids.RuntimeVerification)
	v2 := ids.New(ids.RuntimeVerification)
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO runtime_verifications (id, runtime_version_id, status, tenant_id, report, created_by, metadata_revision, created_at)
			VALUES ($1, $2, 'failed', $3, '{}'::jsonb, 'sys', 0, now() - interval '1 minute'),
			       ($4, $2, 'passed', $3, '{}'::jsonb, 'sys', 0, now())`, v1, rtID, tenantID, v2)
		return err
	}))
	catSvc := NewCatalogService(db, rec, clock.Real{})
	runtimes, err := catSvc.ListRuntimes(ctx)
	require.NoError(t, err)
	var foundRT *RuntimeVersionView
	for i := range runtimes {
		if runtimes[i].ID == rtID {
			foundRT = &runtimes[i]
			break
		}
	}
	require.NotNil(t, foundRT)
	require.NotNil(t, foundRT.LatestVerification)
	require.Equal(t, v2, foundRT.LatestVerification.ID)
	require.Equal(t, "passed", foundRT.LatestVerification.Status)

	sec1 := ids.New(ids.Secret)
	mp1 := ids.New(ids.ModelProvider)
	encKey, err := box.Seal([]byte("sk-live-secret-9876"), secretPurpose(tenantID, sec1))
	require.NoError(t, err)
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if _, err := q.CreateSecret(ctx, sqlc.CreateSecretParams{
			ID: sec1, TenantID: tenantID, Scope: domain.SecretScopeTenant, Name: "mp-key", Type: domain.SecretTypeAPIKey,
			ValueEnc: encKey, Last4: "9876", AllowedProjectIds: []string{},
		}); err != nil {
			return err
		}
		_, err := q.CreateModelProvider(ctx, sqlc.CreateModelProviderParams{
			ID: mp1, TenantID: tenantID, Type: "openai", Name: "OpenAI", BaseUrl: "https://api.openai.com/v1",
			SecretID: text(sec1), AllowedProjectIds: []string{}, Models: []byte(`[]`),
			ApiKeyEnc: encKey, ApiKeyLast4: "0000", CredentialMode: domain.CredentialSubstitute,
		})
		return err
	}))
	mpSvc := NewModelProviderService(db, rec, box)
	adminCtx := pr9IntCtx(tenantID, owner1ID, "tenant_admin")
	listMP, err := mpSvc.List(adminCtx)
	require.NoError(t, err)
	require.Len(t, listMP, 1)
	require.Equal(t, "9876", listMP[0].KeyLast4)
	gotMP, err := mpSvc.Get(adminCtx, mp1)
	require.NoError(t, err)
	require.Equal(t, "9876", gotMP.KeyLast4)
	otherList, err := mpSvc.List(pr9IntCtx(otherTenantID, owner2ID, "tenant_admin"))
	require.NoError(t, err)
	require.Empty(t, otherList)

	secSvc := NewSecretService(db, rec, box)
	var bindIDs []string
	require.NoError(t, db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		for i := 0; i < 5; i++ {
			id := ids.New(ids.Secret)
			enc, err := box.Seal([]byte(fmt.Sprintf("val-%d", i)), secretPurpose(tenantID, id))
			if err != nil {
				return err
			}
			if _, err := q.CreateSecret(ctx, sqlc.CreateSecretParams{
				ID: id, TenantID: tenantID, Scope: domain.SecretScopeTenant, Name: fmt.Sprintf("bind-%d", i),
				Type: domain.SecretTypeEnv, EnvName: fmt.Sprintf("PR9_ENV_%d", i), FileName: fmt.Sprintf("pr9_env_%d", i),
				ValueEnc: enc, Last4: "1111", AllowedProjectIds: []string{},
			}); err != nil {
				return err
			}
			bindIDs = append(bindIDs, id)
		}
		return nil
	}))
	bound, err := secSvc.SetBindings(pr9IntCtx(tenantID, owner1ID, "member"), ins1, bindIDs)
	require.NoError(t, err)
	require.Len(t, bound, 5)
	listed, err := secSvc.ListBindings(pr9IntCtx(tenantID, owner1ID, "member"), ins1)
	require.NoError(t, err)
	require.Len(t, listed, 5)
	for _, b := range listed {
		require.True(t, b.Usable)
	}
}

func TestPR9TenantExportStreamingDoesNotPinDBPoolIntegration(t *testing.T) {
	ctx := t.Context()
	db, _ := startServicePG(t)
	tenantID, _, _, owner1ID, _, _ := seedServiceFixture(t, db)
	rec := audit.NewRecorder(clock.Real{})

	require.NoError(t, db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		for i := 0; i < 20; i++ {
			if err := rec.Record(ctx, q, audit.Entry{
				TenantID: tenantID, ActorType: audit.ActorUser, ActorID: owner1ID,
				Action: "updateInstance", ResourceType: "instance", ResourceID: fmt.Sprintf("ins_%d", i),
			}); err != nil {
				return err
			}
		}
		return nil
	}))

	exportSvc := NewTenantExportService(db, rec, clock.Real{})
	adminCtx := pr9IntCtx(tenantID, owner1ID, "tenant_admin")
	prep, err := exportSvc.PrepareExport(adminCtx, TenantExportInput{})
	require.NoError(t, err)

	paused := make(chan struct{})
	resume := make(chan struct{})
	var pauseOnce sync.Once
	var zipBuf bytes.Buffer
	pw := &blockingWriter{
		dst: &zipBuf,
		beforeWrite: func() {
			pauseOnce.Do(func() {
				close(paused)
				<-resume
			})
		},
	}

	done := make(chan error, 1)
	go func() {
		_, err := exportSvc.StreamExport(adminCtx, prep, pw)
		done <- err
	}()

	<-paused
	conns := make([]*pgx.Conn, 0, 5)
	pool := db.Pool()
	var acquired []*store.Store
	_ = acquired
	var held []interface{ Release() }
	for i := 0; i < 5; i++ {
		acqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		c, err := pool.Acquire(acqCtx)
		cancel()
		require.NoError(t, err, "export writer must not hold any DB pool connection while blocked on client write (conn %d/5)", i+1)
		held = append(held, c)
		conns = append(conns, c.Conn())
	}
	for _, c := range held {
		c.Release()
	}
	_ = conns
	close(resume)

	require.NoError(t, <-done)
	zr, err := zip.NewReader(bytes.NewReader(zipBuf.Bytes()), int64(zipBuf.Len()))
	require.NoError(t, err)
	require.Len(t, zr.File, 5)

	var startedCnt, completedCnt int
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE params_digest->>'phase' = 'started' AND result = 'success'),
		                                count(*) FILTER (WHERE params_digest->>'phase' = 'completed' AND result = 'success')
		                         FROM audit_logs WHERE tenant_id = $1 AND action = 'exportTenantData'`, tenantID).Scan(&startedCnt, &completedCnt)
	}))
	require.Equal(t, 1, startedCnt)
	require.Equal(t, 1, completedCnt)

	_, err = exportSvc.StreamExport(adminCtx, prep, errWriter{err: errors.New("client reset")})
	require.Error(t, err)
	var failedCnt int
	require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND action = 'exportTenantData' AND result = 'failure' AND params_digest->>'phase' = 'failed'`, tenantID).Scan(&failedCnt)
	}))
	require.Equal(t, 1, failedCnt)
}

type blockingWriter struct {
	dst         io.Writer
	beforeWrite func()
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	if w.beforeWrite != nil {
		w.beforeWrite()
	}
	return w.dst.Write(p)
}

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }
