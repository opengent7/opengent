//go:build integration

package service

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type snapshotFlushHookWriter struct {
	buf       bytes.Buffer
	flushes   int
	onFlush   func(flushNum int) error
	failFlush int
	failErr   error
}

func (w *snapshotFlushHookWriter) Write(p []byte) (int, error) {
	return w.buf.Write(p)
}

func (w *snapshotFlushHookWriter) FlushError() error {
	w.flushes++
	if w.failFlush > 0 && w.flushes == w.failFlush {
		return w.failErr
	}
	if w.onFlush != nil {
		return w.onFlush(w.flushes)
	}
	return nil
}

func TestUsageExportCSV_MultiChunkSnapshotConsistencyPG18(t *testing.T) {
	t.Parallel()
	db := openRuntimeRegistrationTestStore(t)
	tenantID, projectID, adminID := seedVerificationFixture(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	const totalGroups = 1050
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	day := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)

	err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: adminID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, execErr := tx.Exec(ctx, `
			INSERT INTO usage_records (
				id, tenant_id, project_id, user_id, instance_id, target_id, target_scope, instance_class,
				sandbox_level, metric, value, period_start, period_end
			)
			SELECT
				'ur_snap_' || lpad(g::text, 5, '0'),
				$1, $2, $3,
				'ins_snap_' || lpad(g::text, 4, '0'),
				'', 'tenant', 'standard', 'container',
				'instance_running_seconds',
				(2000 - g)::float8,
				$4::timestamptz,
				$4::timestamptz + interval '1 hour'
			FROM generate_series(1, $5) AS g
		`, tenantID, projectID, adminID, day, totalGroups)
		return execErr
	})
	require.NoError(t, err)

	reqCtx := usageReportsCtx(tenantID, adminID, authz.TenantAdmin, false)
	svc := NewUsageService(db, nil)
	svc.SetAudit(audit.NewRecorder(clocktest.New(now)))
	in := UsageReportInput{GroupBy: "instance", From: day, To: day, TZ: "UTC"}

	prep, err := svc.PrepareExportCSV(reqCtx, in, now)
	require.NoError(t, err)
	require.True(t, prep.hasMore)
	require.NotNil(t, prep.snap)
	require.Equal(t, int64(totalGroups), prep.TotalRows)

	err = db.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: adminID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE usage_records SET value = value + 1000 WHERE tenant_id = $1 AND instance_id = 'ins_snap_0501'`, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE usage_records SET value = value - 1200 WHERE tenant_id = $1 AND instance_id = 'ins_snap_0010'`, tenantID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO usage_records (
				id, tenant_id, project_id, user_id, instance_id, target_id, target_scope, instance_class,
				sandbox_level, metric, value, period_start, period_end
			) VALUES (
				'ur_snap_new_9999', $1, $2, $3, 'ins_snap_9999', '', 'tenant', 'standard', 'container',
				'instance_running_seconds', 1200, $4::timestamptz, $4::timestamptz + interval '1 hour'
			)`, tenantID, projectID, adminID, day)
		return err
	})
	require.NoError(t, err)

	midChunkMutated := false
	w := &snapshotFlushHookWriter{
		onFlush: func(flushNum int) error {
			if flushNum != 2 {
				return nil
			}
			midChunkMutated = true
			return db.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: adminID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `UPDATE usage_records SET value = value + 1500 WHERE tenant_id = $1 AND instance_id = 'ins_snap_1001'`, tenantID); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `UPDATE usage_records SET value = value - 900 WHERE tenant_id = $1 AND instance_id = 'ins_snap_0600'`, tenantID)
				return err
			})
		},
	}

	require.NoError(t, svc.WritePreparedExportCSV(reqCtx, prep, w))
	require.True(t, midChunkMutated)
	require.Equal(t, int32(0), db.Pool().Stat().AcquiredConns())

	recs, err := csv.NewReader(bytes.NewReader(w.buf.Bytes())).ReadAll()
	require.NoError(t, err)
	require.Len(t, recs, totalGroups+1)
	seen := make(map[string]bool, totalGroups)
	for i := 1; i <= totalGroups; i++ {
		row := recs[i]
		wantKey := fmt.Sprintf("ins_snap_%04d", i)
		require.Equal(t, wantKey, row[0], "row %d key mismatch", i)
		require.False(t, seen[row[0]], "duplicate key %s", row[0])
		seen[row[0]] = true
		require.Equal(t, strconv.Itoa(2000-i), row[2], "row %d pre-mutation running seconds mismatch", i)
	}
	require.False(t, seen["ins_snap_9999"])

	t.Run("mid_stream_write_error_releases_snapshot", func(t *testing.T) {
		p2, err := svc.PrepareExportCSV(reqCtx, in, now)
		require.NoError(t, err)
		require.NotNil(t, p2.snap)
		boom := errors.New("client disconnected")
		fw := &snapshotFlushHookWriter{failFlush: 2, failErr: boom}
		err = svc.WritePreparedExportCSV(reqCtx, p2, fw)
		require.ErrorIs(t, err, boom)
		require.Equal(t, int32(0), db.Pool().Stat().AcquiredConns())
	})
}

func TestLLMUsageExportCSV_MultiChunkSnapshotConsistencyPG18(t *testing.T) {
	t.Parallel()
	db := openRuntimeRegistrationTestStore(t)
	tenantID, projectID, adminID := seedVerificationFixture(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	const totalGroups = 1050
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	day := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)

	err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: adminID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, execErr := tx.Exec(ctx, `
			INSERT INTO llm_usage_hourly (
				id, tenant_id, user_id, project_id, instance_id, provider_id, model, served_model, target_scope,
				period_start, request_count, failed_count, denied_count, aborted_count, latency_ms, bytes_in, bytes_out,
				cost_currency, cost_status, cost_amount
			)
			SELECT
				'luh_s_' || lpad(g::text, 4, '0'),
				$1, $2, $3, '', NULL,
				'm_' || lpad(g::text, 4, '0'),
				'm_' || lpad(g::text, 4, '0'),
				'tenant',
				$4::timestamptz + interval '1 hour',
				(2000 - g)::bigint,
				0, 0, 0, 100, 64, 128,
				'USD', 'estimated', 0.01
			FROM generate_series(1, $5) AS g
		`, tenantID, adminID, projectID, day, totalGroups)
		return execErr
	})
	require.NoError(t, err)

	reqCtx := usageReportsCtx(tenantID, adminID, authz.TenantAdmin, false)
	svc := NewLLMUsageService(db, nil)
	svc.SetAudit(audit.NewRecorder(clocktest.New(now)))
	in := LLMUsageReportInput{GroupBy: LLMGroupModel, From: day, To: day, TZ: "UTC"}

	prep, err := svc.PrepareExportCSV(reqCtx, in, now)
	require.NoError(t, err)
	require.True(t, prep.hasMore)
	require.NotNil(t, prep.snap)
	require.Equal(t, int64(totalGroups), prep.TotalRows)

	err = db.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: adminID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE llm_usage_hourly SET request_count = request_count + 1000 WHERE tenant_id = $1 AND model = 'm_0501'`, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE llm_usage_hourly SET request_count = request_count - 1200 WHERE tenant_id = $1 AND model = 'm_0010'`, tenantID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO llm_usage_hourly (
				id, tenant_id, user_id, project_id, instance_id, provider_id, model, served_model, target_scope,
				period_start, request_count, failed_count, denied_count, aborted_count, latency_ms, bytes_in, bytes_out,
				cost_currency, cost_status, cost_amount
			) VALUES (
				'luh_s_new_9999', $1, $2, $3, '', NULL, 'm_9999', 'm_9999', 'tenant',
				$4::timestamptz + interval '1 hour', 1200, 0, 0, 0, 100, 64, 128, 'USD', 'estimated', 0.01
			)`, tenantID, adminID, projectID, day)
		return err
	})
	require.NoError(t, err)

	midChunkMutated := false
	w := &snapshotFlushHookWriter{
		onFlush: func(flushNum int) error {
			if flushNum != 2 {
				return nil
			}
			midChunkMutated = true
			return db.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: adminID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `UPDATE llm_usage_hourly SET request_count = request_count + 1500 WHERE tenant_id = $1 AND model = 'm_1001'`, tenantID); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `UPDATE llm_usage_hourly SET request_count = request_count - 900 WHERE tenant_id = $1 AND model = 'm_0600'`, tenantID)
				return err
			})
		},
	}

	require.NoError(t, svc.WritePreparedExportCSV(reqCtx, prep, w))
	require.True(t, midChunkMutated)
	require.Equal(t, int32(0), db.Pool().Stat().AcquiredConns())

	recs, err := csv.NewReader(bytes.NewReader(w.buf.Bytes())).ReadAll()
	require.NoError(t, err)
	require.Len(t, recs, totalGroups+1)
	seen := make(map[string]bool, totalGroups)
	for i := 1; i <= totalGroups; i++ {
		row := recs[i]
		wantKey := fmt.Sprintf("m_%04d", i)
		require.Equal(t, wantKey, row[0], "row %d key mismatch", i)
		require.False(t, seen[row[0]], "duplicate key %s", row[0])
		seen[row[0]] = true
		require.Equal(t, strconv.Itoa(2000-i), row[4], "row %d pre-mutation request_count mismatch", i)
	}
	require.False(t, seen["m_9999"])

	t.Run("mid_stream_write_error_releases_snapshot", func(t *testing.T) {
		p2, err := svc.PrepareExportCSV(reqCtx, in, now)
		require.NoError(t, err)
		require.NotNil(t, p2.snap)
		boom := errors.New("client disconnected")
		fw := &snapshotFlushHookWriter{failFlush: 2, failErr: boom}
		err = svc.WritePreparedExportCSV(reqCtx, p2, fw)
		require.ErrorIs(t, err, boom)
		require.Equal(t, int32(0), db.Pool().Stat().AcquiredConns())
	})
}
