package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/chatgpt"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSweepSnapshotsB5PreFilterMatrix(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	createdOld := pgtype.Timestamptz{Time: now.Add(-72 * time.Hour), Valid: true}
	createdRecent := pgtype.Timestamptz{Time: now.Add(-10 * time.Hour), Valid: true}
	snap2h := pgtype.Timestamptz{Time: now.Add(-2 * time.Hour), Valid: true}
	snap26h := pgtype.Timestamptz{Time: now.Add(-26 * time.Hour), Valid: true}
	active1h := pgtype.Timestamptz{Time: now.Add(-1 * time.Hour), Valid: true}

	t.Run("skips_nondue_and_passes_due_and_over_retention_and_never_snapshotted", func(t *testing.T) {
		instNonDue := sqlc.AgentInstance{
			ID: "ins_1_nondue", TenantID: "tnt_1", ProjectID: "prj_1", InstanceClass: "standard",
			DataClass: domain.DataClassDurable, State: string(domain.StateRunning), CreatedAt: createdOld, LastActiveAt: active1h,
		}
		instDue := sqlc.AgentInstance{
			ID: "ins_2_due", TenantID: "tnt_1", ProjectID: "prj_1", InstanceClass: "standard",
			DataClass: domain.DataClassDurable, State: string(domain.StateStopped), CreatedAt: createdOld, LastActiveAt: active1h,
		}
		instOverRetain := sqlc.AgentInstance{
			ID: "ins_3_over", TenantID: "tnt_1", ProjectID: "prj_1", InstanceClass: "standard",
			DataClass: domain.DataClassDurable, State: string(domain.StateRunning), CreatedAt: createdOld, LastActiveAt: active1h,
		}
		instNeverSnapRecent := sqlc.AgentInstance{
			ID: "ins_4_recent", TenantID: "tnt_1", ProjectID: "prj_1", InstanceClass: "standard",
			DataClass: domain.DataClassDurable, State: string(domain.StateStopped), CreatedAt: createdRecent,
		}
		instNeverSnapOld := sqlc.AgentInstance{
			ID: "ins_5_old_nosnap", TenantID: "tnt_1", ProjectID: "prj_1", InstanceClass: "standard",
			DataClass: domain.DataClassDurable, State: string(domain.StateStopped), CreatedAt: createdOld,
		}

		cands := []sqlc.AgentInstance{instNonDue, instDue, instOverRetain, instNeverSnapRecent, instNeverSnapOld}
		byID := make(map[string]sqlc.AgentInstance, len(cands))
		for _, c := range cands {
			byID[c.ID] = c
		}

		var (
			mu           sync.Mutex
			checkedIDs   []string
			removedSnaps []string
		)
		remStore := &snapRemoveRecorderStore{}
		st := &snapBenchLatencyStore{
			candidates: cands,
			byID:       byID,
			classesByTen: map[string][]sqlc.InstanceClass{
				"tnt_1": {{ID: "cls_1", TenantID: "tnt_1", Key: "standard"}},
			},
			policiesByTen: map[string][]sqlc.LifecyclePolicy{
				"tnt_1": {{
					ID: "lp_1", TenantID: "tnt_1", Level: string(domain.PolicyTenant), ScopeID: "tnt_1",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
						SnapshotIntervalHours: int64Ptr(24),
						SnapshotRetain:        int64Ptr(3),
					}),
				}},
			},
			statsByInst: map[string]snapStatsBenchRow{
				"tnt_1/ins_1_nondue": {tenantID: "tnt_1", instanceID: "ins_1_nondue", lastCompletedAt: snap2h, scheduledCount: 2},
				"tnt_1/ins_2_due":    {tenantID: "tnt_1", instanceID: "ins_2_due", lastCompletedAt: snap26h, scheduledCount: 2},
				"tnt_1/ins_3_over":   {tenantID: "tnt_1", instanceID: "ins_3_over", lastCompletedAt: snap2h, scheduledCount: 4},
			},
			snapIDsByInst: map[string][]string{
				"ins_1_nondue": {"s1", "s2"},
				"ins_2_due":    {"s3", "s4"},
				"ins_3_over":   {"s5", "s6", "s7", "s8"},
			},
		}
		origQueryRow := st
		trackingStore := &snapTrackingStore{
			snapBenchLatencyStore: origQueryRow,
			onGetInstance: func(id string) {
				mu.Lock()
				checkedIDs = append(checkedIDs, id)
				mu.Unlock()
			},
		}

		svc := NewSnapshotScheduleService(trackingStore, nil, &SnapshotService{store: remStore}, audit.NewRecorder(clocktest.New(now)), slog.New(slog.DiscardHandler))
		if err := svc.SweepSnapshots(t.Context(), now); err != nil {
			t.Fatalf("SweepSnapshots: %v", err)
		}
		slices.Sort(checkedIDs)
		wantChecked := []string{"ins_2_due", "ins_3_over", "ins_5_old_nosnap"}
		if !slices.Equal(checkedIDs, wantChecked) {
			t.Fatalf("checkedIDs = %v, want %v", checkedIDs, wantChecked)
		}
		removedSnaps = remStore.snapshotDeleted()
		if !slices.Equal(removedSnaps, []string{"s8"}) {
			t.Fatalf("removedSnaps = %v, want [s8]", removedSnaps)
		}
	})

	t.Run("batch_stats_error_falls_back_to_per_instance_checks", func(t *testing.T) {
		cases := []struct {
			name         string
			failScopeTx  bool
			failQueryErr bool
		}{
			{name: "stats_query_error", failQueryErr: true},
			{name: "stats_scope_tx_error", failScopeTx: true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				instNonDue := sqlc.AgentInstance{
					ID: "ins_1_nondue", TenantID: "tnt_1", ProjectID: "prj_1", InstanceClass: "standard",
					DataClass: domain.DataClassDurable, State: string(domain.StateRunning), CreatedAt: createdOld, LastActiveAt: active1h,
				}
				instDue := sqlc.AgentInstance{
					ID: "ins_2_due", TenantID: "tnt_1", ProjectID: "prj_1", InstanceClass: "standard",
					DataClass: domain.DataClassDurable, State: string(domain.StateStopped), CreatedAt: createdOld, LastActiveAt: active1h,
				}
				instOverRetain := sqlc.AgentInstance{
					ID: "ins_3_over", TenantID: "tnt_1", ProjectID: "prj_1", InstanceClass: "standard",
					DataClass: domain.DataClassDurable, State: string(domain.StateRunning), CreatedAt: createdOld, LastActiveAt: active1h,
				}
				cands := []sqlc.AgentInstance{instNonDue, instDue, instOverRetain}
				byID := map[string]sqlc.AgentInstance{
					instNonDue.ID:     instNonDue,
					instDue.ID:        instDue,
					instOverRetain.ID: instOverRetain,
				}
				var (
					mu         sync.Mutex
					checkedIDs []string
					writeTxIDs []string
				)
				remStore := &snapRemoveRecorderStore{}
				base := &snapBenchLatencyStore{
					candidates: cands,
					byID:       byID,
					classesByTen: map[string][]sqlc.InstanceClass{
						"tnt_1": {{ID: "cls_1", TenantID: "tnt_1", Key: "standard"}},
					},
					policiesByTen: map[string][]sqlc.LifecyclePolicy{
						"tnt_1": {{
							ID: "lp_1", TenantID: "tnt_1", Level: string(domain.PolicyTenant), ScopeID: "tnt_1",
							Settings: mustLifecycleJSON(t, domain.LifecycleSettings{
								SnapshotIntervalHours: int64Ptr(24),
								SnapshotRetain:        int64Ptr(3),
							}),
						}},
					},
					statsByInst: map[string]snapStatsBenchRow{
						"tnt_1/ins_1_nondue": {tenantID: "tnt_1", instanceID: "ins_1_nondue", lastCompletedAt: snap2h, scheduledCount: 2},
						"tnt_1/ins_2_due":    {tenantID: "tnt_1", instanceID: "ins_2_due", lastCompletedAt: snap26h, scheduledCount: 2},
						"tnt_1/ins_3_over":   {tenantID: "tnt_1", instanceID: "ins_3_over", lastCompletedAt: snap2h, scheduledCount: 4},
					},
					snapIDsByInst: map[string][]string{
						"ins_1_nondue": {"s1", "s2"},
						"ins_2_due":    {"s3", "s4"},
						"ins_3_over":   {"s5", "s6", "s7", "s8"},
					},
				}
				trackingStore := &snapTrackingStore{
					snapBenchLatencyStore: base,
					failBatchStatsTx:      tc.failScopeTx,
					failBatchStatsQuery:   tc.failQueryErr,
					onGetInstance: func(id string) {
						mu.Lock()
						checkedIDs = append(checkedIDs, id)
						mu.Unlock()
					},
					onWriteTx: func(tid string) {
						mu.Lock()
						writeTxIDs = append(writeTxIDs, tid)
						mu.Unlock()
					},
				}
				svc := NewSnapshotScheduleService(trackingStore, nil, &SnapshotService{store: remStore}, audit.NewRecorder(clocktest.New(now)), slog.New(slog.DiscardHandler))
				if err := svc.SweepSnapshots(t.Context(), now); err != nil {
					t.Fatalf("SweepSnapshots must fall back on batch stats error, got: %v", err)
				}
				slices.Sort(checkedIDs)
				wantChecked := []string{"ins_1_nondue", "ins_2_due", "ins_3_over"}
				if !slices.Equal(checkedIDs, wantChecked) {
					t.Fatalf("fallback checkedIDs = %v, want %v", checkedIDs, wantChecked)
				}
				if got := remStore.snapshotDeleted(); !slices.Equal(got, []string{"s8"}) {
					t.Fatalf("fallback removedSnaps = %v, want [s8]", got)
				}
				if len(writeTxIDs) != 1 || writeTxIDs[0] != "tnt_1" {
					t.Fatalf("due instance must still enter write TX on fallback, got writeTxIDs=%v", writeTxIDs)
				}
			})
		}
	})

	t.Run("batch_stats_context_cancel_propagates_without_fallback", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		instDue := sqlc.AgentInstance{
			ID: "ins_due_cancel", TenantID: "tnt_1", ProjectID: "prj_1", InstanceClass: "standard",
			DataClass: domain.DataClassDurable, State: string(domain.StateStopped), CreatedAt: createdOld, LastActiveAt: active1h,
		}
		var checked atomic.Int64
		base := &snapBenchLatencyStore{
			candidates: []sqlc.AgentInstance{instDue},
			byID:       map[string]sqlc.AgentInstance{instDue.ID: instDue},
			classesByTen: map[string][]sqlc.InstanceClass{
				"tnt_1": {{ID: "cls_1", TenantID: "tnt_1", Key: "standard"}},
			},
			policiesByTen: map[string][]sqlc.LifecyclePolicy{
				"tnt_1": {{
					ID: "lp_1", TenantID: "tnt_1", Level: string(domain.PolicyTenant), ScopeID: "tnt_1",
					Settings: mustLifecycleJSON(t, domain.LifecycleSettings{SnapshotIntervalHours: int64Ptr(24)}),
				}},
			},
		}
		trackingStore := &snapTrackingStore{
			snapBenchLatencyStore: base,
			onBatchStatsTx: func() error {
				cancel()
				return context.Canceled
			},
			onGetInstance: func(string) { checked.Add(1) },
		}
		svc := NewSnapshotScheduleService(trackingStore, nil, &SnapshotService{store: &snapRemoveRecorderStore{}}, audit.NewRecorder(clocktest.New(now)), slog.New(slog.DiscardHandler))
		if err := svc.SweepSnapshots(ctx, now); !errors.Is(err, context.Canceled) {
			t.Fatalf("SweepSnapshots(canceled) = %v, want context.Canceled", err)
		}
		if checked.Load() != 0 {
			t.Fatalf("canceled batch stats must not fall back to per-instance checks, got %d", checked.Load())
		}
	})
}

type snapTrackingStore struct {
	*snapBenchLatencyStore
	failBatchStatsTx    bool
	failBatchStatsQuery bool
	onBatchStatsTx      func() error
	onGetInstance       func(id string)
	onWriteTx           func(tenantID string)
}

type snapErrBatchStatsTx struct {
	pgx.Tx
	err error
}

func (t *snapErrBatchStatsTx) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, t.err
}

func (s *snapTrackingStore) WithScopeReadBatch(_ context.Context, _ store.Scope, steps ...func(*sqlc.Queries) error) error {
	s.txCount.Add(1)
	for _, step := range steps {
		if err := step(sqlc.New(s)); err != nil {
			return err
		}
	}
	return nil
}

func (s *snapTrackingStore) WithScopeTx(ctx context.Context, sc store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	if !sc.ReadOnly {
		if s.onWriteTx != nil {
			s.onWriteTx(sc.TenantID)
		}
		return nil
	}
	if s.onBatchStatsTx != nil {
		return s.onBatchStatsTx()
	}
	if s.failBatchStatsTx {
		return errors.New("simulated batch stats scope tx failure")
	}
	if s.failBatchStatsQuery {
		s.txCount.Add(1)
		return fn(sqlc.New(s), &snapErrBatchStatsTx{err: errors.New("simulated batch stats query failure")})
	}
	return s.snapBenchLatencyStore.WithScopeTx(ctx, sc, fn)
}

func (s *snapTrackingStore) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if containsName(query, "GetInstance") && s.onGetInstance != nil {
		s.onGetInstance(args[1].(string))
	}
	return s.snapBenchLatencyStore.QueryRow(ctx, query, args...)
}

type splitRefreshFakeDB struct {
	mu sync.Mutex

	allowPlatform bool
	allowTenant   bool
	account       sqlc.GetSubscriptionAccountForUpdateRow
	inTx          atomic.Int64
	rotateCalls   atomic.Int64
	metaCalls     atomic.Int64
	errMarkCalls  atomic.Int64
	auditActions  []string
	notified      atomic.Int64
	onBeforeTX2   func()
}

func (d *splitRefreshFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case containsName(sql, "LockSubscriptionAccountRefresh"):
		return pgconn.NewCommandTag("SELECT 0"), nil
	case containsName(sql, "UpdateSecretValue"), containsName(sql, "RotateSecret"):
		d.rotateCalls.Add(1)
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case containsName(sql, "InsertAuditLog"):
		if len(args) >= 8 {
			if act, ok := args[7].(string); ok {
				d.mu.Lock()
				d.auditActions = append(d.auditActions, act)
				d.mu.Unlock()
			}
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	default:
		if len(sql) > 0 && indexOf(sql, "pg_notify") >= 0 {
			d.notified.Add(1)
			return pgconn.NewCommandTag("SELECT 1"), nil
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
}

func (d *splitRefreshFakeDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	return nil, fmt.Errorf("splitRefreshFakeDB unexpected Query: %s", sql)
}

func (d *splitRefreshFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case containsName(sql, "GetModelGatewaySettings"):
		d.mu.Lock()
		v := d.allowPlatform
		d.mu.Unlock()
		return periodicSweeperBytesRow{raw: []byte(fmt.Sprintf(`{"allow_subscription_providers":%t}`, v))}
	case containsName(sql, "GetTenantSecurityPolicy"):
		d.mu.Lock()
		v := d.allowTenant
		d.mu.Unlock()
		return periodicSweeperBytesRow{raw: []byte(fmt.Sprintf(`{"model_gateway_subscription_providers":%t}`, v))}
	case containsName(sql, "GetSubscriptionAccountForUpdate"):
		d.mu.Lock()
		row := d.account
		d.mu.Unlock()
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
	case containsName(sql, "RotateModelGatewaySecret"):
		d.rotateCalls.Add(1)
		d.mu.Lock()
		if enc, ok := args[0].([]byte); ok {
			d.account.SecretValueEnc = append([]byte(nil), enc...)
		}
		if v, ok := args[3].(int16); ok {
			d.account.SecretAadVersion = v
		}
		sec := sqlc.Secret{ID: d.account.SecretID.String, TenantID: d.account.TenantID, Last4: args[1].(string)}
		d.mu.Unlock()
		return funcRow{scan: func(dest ...any) error { return scanStructFields(sec, dest...) }}
	case containsName(sql, "UpdateSubscriptionAccountTokenMeta"):
		d.metaCalls.Add(1)
		d.mu.Lock()
		d.account.TokenVersion++
		if exp, ok := args[3].(pgtype.Timestamptz); ok {
			d.account.TokenExpiresAt = exp
		}
		acc := sqlc.ModelGatewayAccount{ID: d.account.ID, TenantID: d.account.TenantID, Status: domain.AccountStatusActive, TokenVersion: d.account.TokenVersion}
		d.mu.Unlock()
		return funcRow{scan: func(dest ...any) error { return scanStructFields(acc, dest...) }}
	case containsName(sql, "MarkSubscriptionAccountError"):
		d.errMarkCalls.Add(1)
		d.mu.Lock()
		d.account.Status = domain.AccountStatusError
		acc := sqlc.ModelGatewayAccount{ID: d.account.ID, TenantID: d.account.TenantID, Status: domain.AccountStatusError}
		d.mu.Unlock()
		return funcRow{scan: func(dest ...any) error { return scanStructFields(acc, dest...) }}
	default:
		return errRow{err: fmt.Errorf("splitRefreshFakeDB unexpected QueryRow: %s", sql)}
	}
}

type splitRefreshFakeTx struct {
	pgx.Tx
	db *splitRefreshFakeDB
}

func (t *splitRefreshFakeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.db.Exec(ctx, sql, args...)
}

type splitRefreshStore struct {
	db *splitRefreshFakeDB
}

func (s *splitRefreshStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *splitRefreshStore) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *splitRefreshStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	s.db.inTx.Add(1)
	defer s.db.inTx.Add(-1)
	return fn(sqlc.New(s.db))
}

func (s *splitRefreshStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	if s.db.onBeforeTX2 != nil {
		s.db.onBeforeTX2()
	}
	s.db.inTx.Add(1)
	defer s.db.inTx.Add(-1)
	return fn(sqlc.New(s.db), &splitRefreshFakeTx{db: s.db})
}

type hookSubTransport struct {
	fn func(ctx context.Context, req gateway.SubscriptionRefreshTokenRequest) (gateway.SubscriptionRefreshTokenResponse, error)
}

func (*hookSubTransport) StartSubscriptionDevice(context.Context, gateway.SubscriptionStartDeviceRequest) (gateway.SubscriptionStartDeviceResponse, error) {
	return gateway.SubscriptionStartDeviceResponse{}, nil
}

func (*hookSubTransport) PollSubscriptionDevice(context.Context, gateway.SubscriptionPollDeviceRequest) (gateway.SubscriptionPollDeviceResponse, error) {
	return gateway.SubscriptionPollDeviceResponse{}, nil
}

func (*hookSubTransport) ExchangeSubscriptionCode(context.Context, gateway.SubscriptionExchangeCodeRequest) (gateway.SubscriptionExchangeCodeResponse, error) {
	return gateway.SubscriptionExchangeCodeResponse{}, nil
}

func (h *hookSubTransport) RefreshSubscriptionToken(ctx context.Context, req gateway.SubscriptionRefreshTokenRequest) (gateway.SubscriptionRefreshTokenResponse, error) {
	return h.fn(ctx, req)
}

func (*hookSubTransport) FetchSubscriptionUsage(context.Context, gateway.SubscriptionFetchUsageRequest) (gateway.SubscriptionFetchUsageResponse, error) {
	return gateway.SubscriptionFetchUsageResponse{}, nil
}

func (*hookSubTransport) RevokeSubscriptionToken(context.Context, gateway.SubscriptionRevokeTokenRequest) (gateway.SubscriptionRevokeTokenResponse, error) {
	return gateway.SubscriptionRevokeTokenResponse{}, nil
}

func (*hookSubTransport) EvictSubscriptionSession(context.Context, gateway.SubscriptionEvictSessionRequest) error {
	return nil
}

type captureAlertEmitter struct {
	mu     sync.Mutex
	events []notify.AlertPayload
}

func (c *captureAlertEmitter) EmitAlert(_ context.Context, _ string, payload notify.AlertPayload) {
	c.mu.Lock()
	c.events = append(c.events, payload)
	c.mu.Unlock()
}

func TestRefreshSubscriptionAccountTokenSplitTXMatrix(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	box, err := secret.New(make([]byte, 32))
	requireNoErr := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	requireNoErr(t, err)

	seal := func(t *testing.T, tid, sid, cred string) []byte {
		t.Helper()
		enc, serr := box.Seal([]byte(cred), secretPurpose(tid, sid))
		requireNoErr(t, serr)
		return enc
	}

	makeBaseDB := func(t *testing.T, cred string) *splitRefreshFakeDB {
		return &splitRefreshFakeDB{
			allowPlatform: true,
			allowTenant:   true,
			account: sqlc.GetSubscriptionAccountForUpdateRow{
				ID:                     "mga_1",
				TenantID:               "tnt_1",
				ProviderID:             "mgp_1",
				SecretID:               text("sec_1"),
				Status:                 domain.AccountStatusActive,
				UpstreamProvider:       domain.UpstreamChatGPT,
				TokenExpiresAt:         ts(now.Add(2 * time.Minute)),
				TokenVersion:           1,
				UpdatedAt:              ts(now.Add(-time.Hour)),
				SecretValueEnc:         seal(t, "tnt_1", "sec_1", cred),
				SecretBoundDestination: "subscription:chatgpt",
			},
		}
	}

	t.Run("http_runs_outside_tx_and_audits_success", func(t *testing.T) {
		db := makeBaseDB(t, `{"access_token":"old","refresh_token":"rt_old_1111"}`)
		var sawInTx int64 = -1
		exp := now.Add(2 * time.Hour)
		svc := NewModelGatewayService(&splitRefreshStore{db: db}, audit.NewRecorder(clocktest.New(now)), box)
		svc.clock = clocktest.New(now)
		svc.subscriptions = &hookSubTransport{fn: func(_ context.Context, _ gateway.SubscriptionRefreshTokenRequest) (gateway.SubscriptionRefreshTokenResponse, error) {
			sawInTx = db.inTx.Load()
			return gateway.SubscriptionRefreshTokenResponse{
				OK:             true,
				CredentialJSON: `{"access_token":"new","refresh_token":"rt_new_2222"}`,
				TokenExpiresAt: &exp,
			}, nil
		}}

		out, rerr := svc.refreshSubscriptionAccountTokenInternal(t.Context(), "tnt_1", "mga_1", chatgpt.RefreshReasonExpiry)
		requireNoErr(t, rerr)
		if sawInTx != 0 {
			t.Fatalf("HTTP ran inside DB TX: inTx=%d, want 0", sawInTx)
		}
		if out != `{"access_token":"new","refresh_token":"rt_new_2222"}` {
			t.Fatalf("unexpected out: %s", out)
		}
		if db.rotateCalls.Load() != 1 || db.metaCalls.Load() != 1 || db.notified.Load() != 1 {
			t.Fatalf("rotate=%d meta=%d notified=%d, want 1/1/1", db.rotateCalls.Load(), db.metaCalls.Load(), db.notified.Load())
		}
		if !slices.Contains(db.auditActions, "refreshModelAccountCredential") {
			t.Fatalf("expected refreshModelAccountCredential audit, got %v", db.auditActions)
		}
	})

	t.Run("d129_disabled_before_tx2_aborts_commit", func(t *testing.T) {
		db := makeBaseDB(t, `{"access_token":"old","refresh_token":"rt_old_1111"}`)
		exp := now.Add(2 * time.Hour)
		svc := NewModelGatewayService(&splitRefreshStore{db: db}, audit.NewRecorder(clocktest.New(now)), box)
		svc.clock = clocktest.New(now)
		svc.subscriptions = &hookSubTransport{fn: func(_ context.Context, _ gateway.SubscriptionRefreshTokenRequest) (gateway.SubscriptionRefreshTokenResponse, error) {
			db.mu.Lock()
			db.allowTenant = false
			db.mu.Unlock()
			return gateway.SubscriptionRefreshTokenResponse{
				OK:             true,
				CredentialJSON: `{"access_token":"new","refresh_token":"rt_new_2222"}`,
				TokenExpiresAt: &exp,
			}, nil
		}}

		_, rerr := svc.refreshSubscriptionAccountTokenInternal(t.Context(), "tnt_1", "mga_1", chatgpt.RefreshReasonExpiry)
		if errs.From(rerr).Code != errs.CodeSubscriptionProviderNotAllowed {
			t.Fatalf("err = %v, want CodeSubscriptionProviderNotAllowed", rerr)
		}
		if db.rotateCalls.Load() != 0 || db.metaCalls.Load() != 0 {
			t.Fatalf("TX 2 must not rotate when D-129 disabled mid-flight: rotate=%d meta=%d", db.rotateCalls.Load(), db.metaCalls.Load())
		}
	})

	t.Run("cross_replica_concurrent_refresh_wins_without_clobbering", func(t *testing.T) {
		db := makeBaseDB(t, `{"access_token":"old","refresh_token":"rt_old_1111"}`)
		winnerCred := `{"access_token":"winner","refresh_token":"rt_winner_7777"}`
		winnerEnc := seal(t, "tnt_1", "sec_1", winnerCred)
		exp := now.Add(2 * time.Hour)
		svc := NewModelGatewayService(&splitRefreshStore{db: db}, audit.NewRecorder(clocktest.New(now)), box)
		svc.clock = clocktest.New(now)
		svc.subscriptions = &hookSubTransport{fn: func(_ context.Context, _ gateway.SubscriptionRefreshTokenRequest) (gateway.SubscriptionRefreshTokenResponse, error) {
			db.mu.Lock()
			db.account.TokenVersion = 2
			db.account.TokenExpiresAt = ts(now.Add(3 * time.Hour))
			db.account.SecretValueEnc = winnerEnc
			db.mu.Unlock()
			return gateway.SubscriptionRefreshTokenResponse{
				OK:             true,
				CredentialJSON: `{"access_token":"stale_loser","refresh_token":"rt_loser_8888"}`,
				TokenExpiresAt: &exp,
			}, nil
		}}

		out, rerr := svc.refreshSubscriptionAccountTokenInternal(t.Context(), "tnt_1", "mga_1", chatgpt.RefreshReasonExpiry)
		requireNoErr(t, rerr)
		if out != winnerCred {
			t.Fatalf("out = %s, want winning concurrent credential %s", out, winnerCred)
		}
		if db.rotateCalls.Load() != 0 || db.metaCalls.Load() != 0 {
			t.Fatalf("losing refresh must not clobber secret/meta: rotate=%d meta=%d", db.rotateCalls.Load(), db.metaCalls.Load())
		}
	})

	t.Run("cross_replica_winner_prevents_stale_permanent_gone_from_revoking", func(t *testing.T) {
		db := makeBaseDB(t, `{"access_token":"old","refresh_token":"rt_old_1111"}`)
		winnerCred := `{"access_token":"winner","refresh_token":"rt_winner_9999"}`
		winnerEnc := seal(t, "tnt_1", "sec_1", winnerCred)
		alerts := &captureAlertEmitter{}
		svc := NewModelGatewayService(&splitRefreshStore{db: db}, audit.NewRecorder(clocktest.New(now)), box)
		svc.clock = clocktest.New(now)
		svc.alerts = alerts
		svc.subscriptions = &hookSubTransport{fn: func(_ context.Context, _ gateway.SubscriptionRefreshTokenRequest) (gateway.SubscriptionRefreshTokenResponse, error) {
			db.mu.Lock()
			db.account.TokenVersion = 2
			db.account.SecretValueEnc = winnerEnc
			db.mu.Unlock()
			return gateway.SubscriptionRefreshTokenResponse{OK: false, PermanentGone: true}, nil
		}}

		out, rerr := svc.refreshSubscriptionAccountTokenInternal(t.Context(), "tnt_1", "mga_1", chatgpt.RefreshReasonExpiry)
		requireNoErr(t, rerr)
		if out != winnerCred {
			t.Fatalf("out = %s, want %s", out, winnerCred)
		}
		if db.errMarkCalls.Load() != 0 || len(alerts.events) != 0 {
			t.Fatalf("stale permanent_gone after concurrent winner must not revoke account: errMark=%d alerts=%d", db.errMarkCalls.Load(), len(alerts.events))
		}
	})

	t.Run("concurrent_quota_only_updated_at_does_not_discard_rotated_token", func(t *testing.T) {
		db := makeBaseDB(t, `{"access_token":"old","refresh_token":"rt_old_1111"}`)
		exp := now.Add(2 * time.Hour)
		svc := NewModelGatewayService(&splitRefreshStore{db: db}, audit.NewRecorder(clocktest.New(now)), box)
		svc.clock = clocktest.New(now)
		svc.subscriptions = &hookSubTransport{fn: func(_ context.Context, _ gateway.SubscriptionRefreshTokenRequest) (gateway.SubscriptionRefreshTokenResponse, error) {
			db.mu.Lock()
			db.account.UpdatedAt = ts(now)
			db.account.ObservedAt = ts(now)
			db.mu.Unlock()
			return gateway.SubscriptionRefreshTokenResponse{
				OK:             true,
				CredentialJSON: `{"access_token":"fresh","refresh_token":"rt_fresh_4444"}`,
				TokenExpiresAt: &exp,
			}, nil
		}}

		out, rerr := svc.refreshSubscriptionAccountTokenInternal(t.Context(), "tnt_1", "mga_1", chatgpt.RefreshReasonExpiry)
		requireNoErr(t, rerr)
		if out != `{"access_token":"fresh","refresh_token":"rt_fresh_4444"}` || db.rotateCalls.Load() != 1 || db.metaCalls.Load() != 1 {
			t.Fatalf("quota-only update must not discard rotated token: out=%s rotate=%d meta=%d", out, db.rotateCalls.Load(), db.metaCalls.Load())
		}
	})

	t.Run("in_process_per_account_gate_deduplicates_concurrent_triggers", func(t *testing.T) {
		db := makeBaseDB(t, `{"access_token":"old","refresh_token":"rt_old_1111"}`)
		newCred := `{"access_token":"fresh","refresh_token":"rt_fresh_5555"}`
		exp := now.Add(2 * time.Hour)
		var httpCalls atomic.Int64
		svc := NewModelGatewayService(&splitRefreshStore{db: db}, audit.NewRecorder(clocktest.New(now)), box)
		svc.clock = clocktest.New(now)
		svc.subscriptions = &hookSubTransport{fn: func(_ context.Context, _ gateway.SubscriptionRefreshTokenRequest) (gateway.SubscriptionRefreshTokenResponse, error) {
			httpCalls.Add(1)
			time.Sleep(40 * time.Millisecond)
			return gateway.SubscriptionRefreshTokenResponse{
				OK:             true,
				CredentialJSON: newCred,
				TokenExpiresAt: &exp,
			}, nil
		}}

		var wg sync.WaitGroup
		const callers = 6
		outs := make([]string, callers)
		errsGot := make([]error, callers)
		for i := range callers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				outs[idx], errsGot[idx] = svc.refreshSubscriptionAccountTokenInternal(t.Context(), "tnt_1", "mga_1", chatgpt.RefreshReasonExpiry)
			}(i)
		}
		wg.Wait()
		for i := range callers {
			requireNoErr(t, errsGot[i])
			if outs[i] != newCred {
				t.Fatalf("caller %d got %s, want %s", i, outs[i], newCred)
			}
		}
		if httpCalls.Load() != 1 {
			t.Fatalf("httpCalls = %d, want 1 (in-process gate must deduplicate concurrent triggers)", httpCalls.Load())
		}
		subscriptionRefreshMu.Lock()
		_, leaked := subscriptionRefreshGates[subscriptionRefreshKey{svc: svc, tenantID: "tnt_1", accountID: "mga_1"}]
		subscriptionRefreshMu.Unlock()
		if leaked {
			t.Fatal("in-process refresh gate map entry leaked after all callers returned")
		}
	})

	t.Run("permanent_gone_marks_error_audits_and_alerts", func(t *testing.T) {
		db := makeBaseDB(t, `{"access_token":"old","refresh_token":"rt_old_1111"}`)
		alerts := &captureAlertEmitter{}
		svc := NewModelGatewayService(&splitRefreshStore{db: db}, audit.NewRecorder(clocktest.New(now)), box)
		svc.clock = clocktest.New(now)
		svc.alerts = alerts
		svc.subscriptions = &hookSubTransport{fn: func(_ context.Context, _ gateway.SubscriptionRefreshTokenRequest) (gateway.SubscriptionRefreshTokenResponse, error) {
			return gateway.SubscriptionRefreshTokenResponse{OK: false, PermanentGone: true}, nil
		}}

		_, rerr := svc.refreshSubscriptionAccountTokenInternal(t.Context(), "tnt_1", "mga_1", chatgpt.RefreshReasonExpiry)
		if errs.From(rerr).Code != errs.CodeUpstreamAccountRevoked {
			t.Fatalf("err = %v, want CodeUpstreamAccountRevoked", rerr)
		}
		if db.errMarkCalls.Load() != 1 || len(alerts.events) != 1 || !slices.Contains(db.auditActions, "markModelGatewayAccountError") {
			t.Fatalf("errMark=%d alerts=%d audits=%v", db.errMarkCalls.Load(), len(alerts.events), db.auditActions)
		}
	})
}

func TestExternalSweepsBoundedConcurrencyAndIsolation(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	box, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	const n = 24

	t.Run("SweepModelSync_bounded_16_and_isolates_failure_and_straggler", func(t *testing.T) {
		db := &extSweepBenchDB{
			gwProviders: make(map[string]sqlc.ModelGatewayProvider, n),
			catalogRows: make(map[string][]sqlc.ListModelCatalogEntriesForSyncRow, n),
		}
		for i := range n {
			tid := fmt.Sprintf("tnt_%02d", i)
			pid := fmt.Sprintf("mgw_%02d", i)
			db.dueModelSync = append(db.dueModelSync, sqlc.ListDueModelSyncProvidersRow{TenantID: tid, ID: pid})
			db.gwProviders[tid+"/"+pid] = sqlc.ModelGatewayProvider{ID: pid, TenantID: tid, Name: "P", ModelSync: "on", FetchModels: true}
			db.catalogRows[tid+"/"+pid] = []sqlc.ListModelCatalogEntriesForSyncRow{{ID: "mce_1", BackendModel: "gpt-5", ModelSlug: "gpt-5", Enabled: true}}
		}
		var inFlight, maxInFlight, healthyDone atomic.Int64
		tester := &modelSyncStubTester{
			fn: func(ctx context.Context, _, id string) (gateway.ModelDiscoveryResult, error) {
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				defer inFlight.Add(-1)
				if id == "mgw_00" {
					return gateway.ModelDiscoveryResult{}, errors.New("boom single provider")
				}
				if id == "mgw_01" {
					time.Sleep(250 * time.Millisecond)
				} else {
					time.Sleep(30 * time.Millisecond)
				}
				if ctx.Err() != nil {
					return gateway.ModelDiscoveryResult{}, ctx.Err()
				}
				healthyDone.Add(1)
				return gateway.ModelDiscoveryResult{Models: []modelgateway.UpstreamModel{{ID: "gpt-5"}}}, nil
			},
		}
		svc := NewModelGatewayService(&extSweepBenchStore{db: db}, audit.NewRecorder(clocktest.New(now)), box).
			WithConnectionTester(tester).
			WithModelSync(nil, clocktest.New(now), DefaultModelSyncInterval, discardLogger())

		start := time.Now()
		if err := svc.SweepModelSync(t.Context(), now); err != nil {
			t.Fatalf("SweepModelSync: %v", err)
		}
		elapsed := time.Since(start)
		if healthyDone.Load() != n-1 {
			t.Fatalf("healthyDone = %d, want %d", healthyDone.Load(), n-1)
		}
		if maxInFlight.Load() < 2 || maxInFlight.Load() > externalSweepConcurrency {
			t.Fatalf("maxInFlight = %d, want in [2, %d]", maxInFlight.Load(), externalSweepConcurrency)
		}
		if elapsed > 600*time.Millisecond {
			t.Fatalf("parallel sweep took %v, want <600ms", elapsed)
		}
	})

	t.Run("EphemeralLeaseSweeper_isolates_failure_and_returns_first_error", func(t *testing.T) {
		db := &extSweepBenchDB{
			leases:    make(map[string]sqlc.EphemeralInstanceLease, n),
			instances: make(map[string]sqlc.AgentInstance, n),
		}
		for i := range n {
			tid := fmt.Sprintf("tnt_%02d", i)
			iid := fmt.Sprintf("ins_%02d", i)
			lease := sqlc.EphemeralInstanceLease{
				ID: fmt.Sprintf("el_%02d", i), TenantID: tid, InstanceID: iid,
				TargetID: "tgt_1", ProviderHandle: "h-" + iid, DataGeneration: 1,
				State: domain.EphemeralLeaseActive, ExpiresAt: ts(now.Add(-time.Minute)),
			}
			db.dueLeases = append(db.dueLeases, lease)
			db.leases[tid+"/"+iid] = lease
			db.instances[tid+"/"+iid] = sqlc.AgentInstance{
				ID: iid, TenantID: tid, ProjectID: "prj_1", TargetID: text("tgt_1"),
				DataClass: domain.DataClassEphemeral, DataGeneration: 1,
			}
		}
		var inFlight, maxInFlight, healthyDone atomic.Int64
		prov := &fnEphemeralProvider{
			delFn: func(ctx context.Context, r provider.DeleteRequest) error {
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				defer inFlight.Add(-1)
				if r.Instance.ID == "ins_00" {
					return errors.New("provider delete boom")
				}
				time.Sleep(30 * time.Millisecond)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				healthyDone.Add(1)
				return nil
			},
		}
		sweeper := NewEphemeralLeaseSweeper(&extSweepBenchStore{db: db}, audit.NewRecorder(clocktest.New(now)), func(context.Context, sqlc.AgentInstance) EphemeralCleanupProvider {
			return prov
		}, discardLogger())

		err := sweeper.Sweep(t.Context(), now)
		if err == nil {
			t.Fatal("expected first error from failing lease ins_00")
		}
		if healthyDone.Load() != n-1 {
			t.Fatalf("healthyDone = %d, want %d (failing sibling must not cancel healthy siblings)", healthyDone.Load(), n-1)
		}
		if maxInFlight.Load() < 2 || maxInFlight.Load() > externalSweepConcurrency {
			t.Fatalf("maxInFlight = %d, want in [2, %d]", maxInFlight.Load(), externalSweepConcurrency)
		}
	})
}

type fnEphemeralProvider struct {
	delFn func(ctx context.Context, r provider.DeleteRequest) error
}

func (p *fnEphemeralProvider) Delete(ctx context.Context, r provider.DeleteRequest) error {
	return p.delFn(ctx, r)
}

func (*fnEphemeralProvider) VerifyEphemeralAbsent(context.Context, provider.Instance, string) (bool, error) {
	return true, nil
}
