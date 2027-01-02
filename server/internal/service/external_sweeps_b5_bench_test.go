package service

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type extSweepBenchDB struct {
	mu sync.Mutex

	dueTokenRefreshes []sqlc.ListDueSubscriptionTokenRefreshesRow
	dueQuotaRefreshes []sqlc.ListDueSubscriptionQuotaRefreshesRow
	waitingSignins    []sqlc.ListWaitingSubscriptionSigninsRow
	deviceAuths       map[string]sqlc.ModelGatewaySubscriptionSignin
	subAccounts       map[string]sqlc.GetSubscriptionAccountForUpdateRow
	subCreds          map[string]sqlc.GetModelGatewayAccountCredentialRow

	dueModelSync []sqlc.ListDueModelSyncProvidersRow
	gwProviders  map[string]sqlc.ModelGatewayProvider
	catalogRows  map[string][]sqlc.ListModelCatalogEntriesForSyncRow

	dueLeases []sqlc.EphemeralInstanceLease
	leases    map[string]sqlc.EphemeralInstanceLease
	instances map[string]sqlc.AgentInstance

	inTxByTenant map[string]int64
}

func (d *extSweepBenchDB) enterTx(tenantID string) {
	if tenantID == "" {
		return
	}
	d.mu.Lock()
	if d.inTxByTenant == nil {
		d.inTxByTenant = make(map[string]int64)
	}
	d.inTxByTenant[tenantID]++
	d.mu.Unlock()
}

func (d *extSweepBenchDB) leaveTx(tenantID string) {
	if tenantID == "" {
		return
	}
	d.mu.Lock()
	d.inTxByTenant[tenantID]--
	d.mu.Unlock()
}

func (d *extSweepBenchDB) isTenantInTx(tenantID string) bool {
	if tenantID == "" {
		return false
	}
	d.mu.Lock()
	v := d.inTxByTenant[tenantID]
	d.mu.Unlock()
	return v > 0
}

func (d *extSweepBenchDB) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (d *extSweepBenchDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case containsName(sql, "ListDueSubscriptionTokenRefreshes"):
		return &structRows[sqlc.ListDueSubscriptionTokenRefreshesRow]{rows: d.dueTokenRefreshes, idx: -1}, nil
	case containsName(sql, "ListDueSubscriptionQuotaRefreshes"):
		return &structRows[sqlc.ListDueSubscriptionQuotaRefreshesRow]{rows: d.dueQuotaRefreshes, idx: -1}, nil
	case containsName(sql, "ListWaitingSubscriptionSignins"):
		return &structRows[sqlc.ListWaitingSubscriptionSigninsRow]{rows: d.waitingSignins, idx: -1}, nil
	case containsName(sql, "ListDueModelSyncProviders"):
		return &structRows[sqlc.ListDueModelSyncProvidersRow]{rows: d.dueModelSync, idx: -1}, nil
	case containsName(sql, "ListModelCatalogEntriesForSync"):
		key := fmt.Sprintf("%v/%v", args[0], args[1])
		return &structRows[sqlc.ListModelCatalogEntriesForSyncRow]{rows: d.catalogRows[key], idx: -1}, nil
	case containsName(sql, "ListEphemeralLeasesDueForCleanup"):
		return &structRows[sqlc.EphemeralInstanceLease]{rows: d.dueLeases, idx: -1}, nil
	default:
		return nil, fmt.Errorf("extSweepBenchDB unexpected Query: %s", sql)
	}
}

func (d *extSweepBenchDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case containsName(sql, "GetModelGatewaySettings"):
		return periodicSweeperBytesRow{raw: []byte(`{"allow_subscription_providers":true}`)}
	case containsName(sql, "GetTenantSecurityPolicy"):
		return periodicSweeperBytesRow{raw: []byte(`{"model_gateway_subscription_providers":true}`)}
	case containsName(sql, "GetSubscriptionAccountForUpdate"):
		key := fmt.Sprintf("%v/%v", args[0], args[1])
		d.mu.Lock()
		row, ok := d.subAccounts[key]
		d.mu.Unlock()
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
	case containsName(sql, "GetModelGatewayAccountCredential"):
		key := fmt.Sprintf("%v/%v", args[0], args[2])
		d.mu.Lock()
		row, ok := d.subCreds[key]
		d.mu.Unlock()
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
	case containsName(sql, "GetSubscriptionAccountQuotaForUpdate"):
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*pgtype.Timestamptz) = pgtype.Timestamptz{}
			*dest[1].(*[]byte) = nil
			*dest[2].(*string) = "plus"
			return nil
		}}
	case containsName(sql, "UpdateSubscriptionAccountQuota"):
		return funcRow{scan: func(dest ...any) error {
			return scanStructFields(sqlc.ModelGatewayAccount{ID: args[4].(string), TenantID: args[3].(string), PlanType: "plus"}, dest...)
		}}
	case containsName(sql, "RotateModelGatewaySecret"):
		return funcRow{scan: func(dest ...any) error {
			return scanStructFields(sqlc.Secret{ID: args[5].(string), TenantID: args[4].(string), Last4: args[1].(string)}, dest...)
		}}
	case containsName(sql, "UpdateSubscriptionAccountTokenMeta"):
		return funcRow{scan: func(dest ...any) error {
			return scanStructFields(sqlc.ModelGatewayAccount{ID: args[5].(string), TenantID: args[4].(string), Status: domain.AccountStatusActive}, dest...)
		}}
	case containsName(sql, "GetSecret"):
		return funcRow{scan: func(dest ...any) error { return scanStructFields(sqlc.Secret{Last4: "9999"}, dest...) }}
	case containsName(sql, "GetModelGatewaySubscriptionSignin"):
		key := fmt.Sprintf("%v/%v", args[0], args[1])
		d.mu.Lock()
		row, ok := d.deviceAuths[key]
		d.mu.Unlock()
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
	case containsName(sql, "GetModelGatewayProviderForUpdate"):
		key := fmt.Sprintf("%v/%v", args[0], args[1])
		d.mu.Lock()
		row, ok := d.gwProviders[key]
		d.mu.Unlock()
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
	case containsName(sql, "RecordModelGatewayProviderSync"):
		key := fmt.Sprintf("%v/%v", args[4], args[5])
		d.mu.Lock()
		row := d.gwProviders[key]
		d.mu.Unlock()
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
	case containsName(sql, "LockInstance"):
		key := fmt.Sprintf("%v/%v", args[0], args[1])
		d.mu.Lock()
		row, ok := d.instances[key]
		d.mu.Unlock()
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
	case containsName(sql, "BindEphemeralLeaseDeleteAttempt"):
		key := fmt.Sprintf("%v/%v", args[4], args[5])
		d.mu.Lock()
		row, ok := d.leases[key]
		d.mu.Unlock()
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		row.CurrentDeleteAttemptID, _ = args[3].(string)
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
	case containsName(sql, "LockEphemeralLeaseByInstance"), containsName(sql, "MarkEphemeralLeasePurgedVerified"):
		key := fmt.Sprintf("%v/%v", args[0], args[1])
		d.mu.Lock()
		row, ok := d.leases[key]
		d.mu.Unlock()
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
	case containsName(sql, "UpdateInstanceState"):
		key := fmt.Sprintf("%v/%v", args[3], args[4])
		d.mu.Lock()
		row, ok := d.instances[key]
		d.mu.Unlock()
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
	default:
		return errRow{err: fmt.Errorf("extSweepBenchDB unexpected QueryRow: %s", sql)}
	}
}

func containsName(sql, name string) bool {
	return len(sql) > 0 && (indexOf(sql, "-- name: "+name+" ") >= 0 || indexOf(sql, "-- name: "+name+":") >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

type extSweepBenchStore struct {
	db *extSweepBenchDB
}

func (s *extSweepBenchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *extSweepBenchStore) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *extSweepBenchStore) WithScope(_ context.Context, sc store.Scope, fn func(*sqlc.Queries) error) error {
	s.db.enterTx(sc.TenantID)
	defer s.db.leaveTx(sc.TenantID)
	return fn(sqlc.New(s.db))
}

func (s *extSweepBenchStore) WithScopeTx(_ context.Context, sc store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.db.enterTx(sc.TenantID)
	defer s.db.leaveTx(sc.TenantID)
	return fn(sqlc.New(s.db), nil)
}

func (s *extSweepBenchStore) WithScopeReadBatch(_ context.Context, _ store.Scope, steps ...func(*sqlc.Queries) error) error {
	return storetest.RunReadBatch(s.db, func(_ []storetest.CapturedQuery) error { return nil }, steps...)
}

type delaySubTransport struct {
	db             *extSweepBenchDB
	rtt            time.Duration
	stragglerMatch string
	stragglerDelay time.Duration
	tenantByCred   map[string]string
	txHeldNanos    atomic.Int64
	calls          atomic.Int64
}

func (t *delaySubTransport) wait(ctx context.Context, id string) error {
	d := t.rtt
	if t.stragglerMatch != "" && id == t.stragglerMatch {
		d = t.stragglerDelay
	}
	inTx := t.db.isTenantInTx(t.tenantByCred[id])
	start := time.Now()
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-tm.C:
	}
	if inTx {
		t.txHeldNanos.Add(int64(time.Since(start)))
	}
	t.calls.Add(1)
	return nil
}

func (*delaySubTransport) StartSubscriptionDevice(context.Context, gateway.SubscriptionStartDeviceRequest) (gateway.SubscriptionStartDeviceResponse, error) {
	return gateway.SubscriptionStartDeviceResponse{}, nil
}

func (t *delaySubTransport) PollSubscriptionDevice(ctx context.Context, req gateway.SubscriptionPollDeviceRequest) (gateway.SubscriptionPollDeviceResponse, error) {
	if err := t.wait(ctx, req.DeviceID); err != nil {
		return gateway.SubscriptionPollDeviceResponse{}, err
	}
	return gateway.SubscriptionPollDeviceResponse{OK: true, Status: "pending"}, nil
}

func (*delaySubTransport) ExchangeSubscriptionCode(context.Context, gateway.SubscriptionExchangeCodeRequest) (gateway.SubscriptionExchangeCodeResponse, error) {
	return gateway.SubscriptionExchangeCodeResponse{}, nil
}

func (t *delaySubTransport) RefreshSubscriptionToken(ctx context.Context, req gateway.SubscriptionRefreshTokenRequest) (gateway.SubscriptionRefreshTokenResponse, error) {
	if err := t.wait(ctx, req.CredentialJSON); err != nil {
		return gateway.SubscriptionRefreshTokenResponse{}, err
	}
	exp := time.Date(2027, 1, 3, 12, 0, 0, 0, time.UTC)
	return gateway.SubscriptionRefreshTokenResponse{
		OK:             true,
		CredentialJSON: `{"access_token":"new","refresh_token":"rt_new_1234"}`,
		PlanType:       "plus",
		TokenExpiresAt: &exp,
	}, nil
}

func (t *delaySubTransport) FetchSubscriptionUsage(ctx context.Context, req gateway.SubscriptionFetchUsageRequest) (gateway.SubscriptionFetchUsageResponse, error) {
	if err := t.wait(ctx, req.ExternalAccountRef); err != nil {
		return gateway.SubscriptionFetchUsageResponse{}, err
	}
	return gateway.SubscriptionFetchUsageResponse{
		OK:       true,
		PlanType: "plus",
		Snapshot: &domain.SubscriptionQuotaSnapshot{PlanType: "plus"},
	}, nil
}

func (*delaySubTransport) RevokeSubscriptionToken(context.Context, gateway.SubscriptionRevokeTokenRequest) (gateway.SubscriptionRevokeTokenResponse, error) {
	return gateway.SubscriptionRevokeTokenResponse{}, nil
}

func (*delaySubTransport) EvictSubscriptionSession(context.Context, gateway.SubscriptionEvictSessionRequest) error {
	return nil
}

type delayModelSyncTester struct {
	rtt            time.Duration
	stragglerID    string
	stragglerDelay time.Duration
	calls          atomic.Int64
}

func (*delayModelSyncTester) TestModelConnection(context.Context, string, string) (gateway.ConnectionTestResult, error) {
	return gateway.ConnectionTestResult{}, nil
}

func (*delayModelSyncTester) TestModelAccount(context.Context, string, string, string) (gateway.ConnectionTestResult, error) {
	return gateway.ConnectionTestResult{}, nil
}

func (t *delayModelSyncTester) ListUpstreamModels(ctx context.Context, _, id string) (gateway.ModelDiscoveryResult, error) {
	d := t.rtt
	if t.stragglerID != "" && id == t.stragglerID {
		d = t.stragglerDelay
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ctx.Done():
		return gateway.ModelDiscoveryResult{}, ctx.Err()
	case <-tm.C:
	}
	t.calls.Add(1)
	return gateway.ModelDiscoveryResult{Models: []modelgateway.UpstreamModel{{ID: "gpt-5"}}}, nil
}

type delayEphemeralProvider struct {
	rtt            time.Duration
	stragglerID    string
	stragglerDelay time.Duration
	calls          atomic.Int64
}

func (p *delayEphemeralProvider) wait(ctx context.Context, id string) error {
	d := p.rtt
	if p.stragglerID != "" && id == p.stragglerID {
		d = p.stragglerDelay
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-tm.C:
	}
	return nil
}

func (p *delayEphemeralProvider) Delete(ctx context.Context, r provider.DeleteRequest) error {
	if err := p.wait(ctx, r.Instance.ID); err != nil {
		return err
	}
	p.calls.Add(1)
	return nil
}

func (p *delayEphemeralProvider) VerifyEphemeralAbsent(_ context.Context, _ provider.Instance, _ string) (bool, error) {
	return true, nil
}

func BenchmarkExternalSweeps_B5(b *testing.B) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	box, err := secret.New(make([]byte, 32))
	if err != nil {
		b.Fatal(err)
	}
	const n = 50
	const rtt = 50 * time.Millisecond

	profiles := []struct {
		name           string
		stragglerDelay time.Duration
	}{
		{name: "N50_50ms_RTT", stragglerDelay: 0},
		{name: "N50_50ms_RTT_plus_1s_straggler", stragglerDelay: time.Second},
	}

	for _, prof := range profiles {
		b.Run("SweepSubscriptionTokenRefreshes/"+prof.name, func(b *testing.B) {
			db := &extSweepBenchDB{subAccounts: make(map[string]sqlc.GetSubscriptionAccountForUpdateRow, n)}
			tenantByCred := make(map[string]string, n)
			var stragglerCred string
			for i := range n {
				tid := fmt.Sprintf("tnt_%02d", i)
				aid := fmt.Sprintf("mga_%02d", i)
				sid := fmt.Sprintf("sec_%02d", i)
				cred := fmt.Sprintf(`{"access_token":"old_%02d","refresh_token":"rt_%02d"}`, i, i)
				tenantByCred[cred] = tid
				if i == 0 {
					stragglerCred = cred
				}
				enc, err := box.Seal([]byte(cred), secretPurpose(tid, sid))
				if err != nil {
					b.Fatal(err)
				}
				db.dueTokenRefreshes = append(db.dueTokenRefreshes, sqlc.ListDueSubscriptionTokenRefreshesRow{
					TenantID: tid, ProviderID: "mgp_1", ID: aid, UpstreamProvider: domain.UpstreamChatGPT,
				})
				db.subAccounts[tid+"/"+aid] = sqlc.GetSubscriptionAccountForUpdateRow{
					ID:                     aid,
					TenantID:               tid,
					ProviderID:             "mgp_1",
					SecretID:               text(sid),
					Status:                 domain.AccountStatusActive,
					UpstreamProvider:       domain.UpstreamChatGPT,
					TokenExpiresAt:         ts(now.Add(2 * time.Minute)),
					TokenVersion:           1,
					UpdatedAt:              ts(now.Add(-time.Hour)),
					SecretValueEnc:         enc,
					SecretBoundDestination: "subscription:chatgpt",
					SecretAadVersion:       0,
				}
			}
			tr := &delaySubTransport{db: db, rtt: rtt, tenantByCred: tenantByCred}
			if prof.stragglerDelay > 0 {
				tr.stragglerMatch = stragglerCred
				tr.stragglerDelay = prof.stragglerDelay
			}
			svc := NewModelGatewayService(&extSweepBenchStore{db: db}, audit.NewRecorder(clocktest.New(now)), box)
			svc.clock = clocktest.New(now)
			svc.logger = discardLogger()
			svc.subscriptions = tr

			var totalTXHeldNS int64
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				tr.txHeldNanos.Store(0)
				if err := svc.SweepSubscriptionTokenRefreshes(b.Context()); err != nil {
					b.Fatal(err)
				}
				totalTXHeldNS += tr.txHeldNanos.Load()
			}
			b.StopTimer()
			b.ReportMetric(float64(totalTXHeldNS)/float64(b.N)/float64(time.Millisecond), "tx-held-http-ms/op")
		})

		b.Run("SweepSubscriptionQuotaRefreshes/"+prof.name, func(b *testing.B) {
			db := &extSweepBenchDB{subCreds: make(map[string]sqlc.GetModelGatewayAccountCredentialRow, n)}
			for i := range n {
				tid := fmt.Sprintf("tnt_%02d", i)
				aid := fmt.Sprintf("mga_%02d", i)
				sid := fmt.Sprintf("sec_%02d", i)
				enc, err := box.Seal([]byte(`{"access_token":"tok"}`), secretPurpose(tid, sid))
				if err != nil {
					b.Fatal(err)
				}
				db.dueQuotaRefreshes = append(db.dueQuotaRefreshes, sqlc.ListDueSubscriptionQuotaRefreshesRow{
					TenantID: tid, ProviderID: "mgp_1", ID: aid, UpstreamProvider: domain.UpstreamChatGPT,
				})
				db.subCreds[tid+"/"+aid] = sqlc.GetModelGatewayAccountCredentialRow{
					SecretID:           sid,
					ValueEnc:           enc,
					BoundDestination:   "subscription:chatgpt",
					UpstreamProvider:   domain.UpstreamChatGPT,
					ExternalAccountRef: fmt.Sprintf("ext_%02d", i),
				}
			}
			tr := &delaySubTransport{db: db, rtt: rtt}
			if prof.stragglerDelay > 0 {
				tr.stragglerMatch = "ext_00"
				tr.stragglerDelay = prof.stragglerDelay
			}
			svc := NewModelGatewayService(&extSweepBenchStore{db: db}, audit.NewRecorder(clocktest.New(now)), box)
			svc.clock = clocktest.New(now)
			svc.logger = discardLogger()
			svc.subscriptions = tr

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := svc.SweepSubscriptionQuotaRefreshes(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run("SweepSubscriptionSignins/"+prof.name, func(b *testing.B) {
			db := &extSweepBenchDB{deviceAuths: make(map[string]sqlc.ModelGatewaySubscriptionSignin, n)}
			for i := range n {
				tid := fmt.Sprintf("tnt_%02d", i)
				sid := fmt.Sprintf("mgs_%02d", i)
				raw, _ := json.Marshal(signinEncryptedState{DeviceID: fmt.Sprintf("dev_%02d", i), UserCode: "ABCD"})
				enc, err := box.Seal(raw, signinStatePurpose(tid, sid))
				if err != nil {
					b.Fatal(err)
				}
				db.waitingSignins = append(db.waitingSignins, sqlc.ListWaitingSubscriptionSigninsRow{
					TenantID:         tid,
					ID:               sid,
					UpstreamProvider: domain.UpstreamChatGPT,
					PollIntervalSec:  5,
					UpdatedAt:        ts(now.Add(-10 * time.Second)),
					ExpiresAt:        ts(now.Add(10 * time.Minute)),
				})
				db.deviceAuths[tid+"/"+sid] = sqlc.ModelGatewaySubscriptionSignin{
					ID:               sid,
					TenantID:         tid,
					ProviderID:       "mgp_1",
					UpstreamProvider: domain.UpstreamChatGPT,
					Status:           domain.SigninStatusWaiting,
					StateEnc:         enc,
					ExpiresAt:        ts(now.Add(10 * time.Minute)),
				}
			}
			tr := &delaySubTransport{db: db, rtt: rtt}
			if prof.stragglerDelay > 0 {
				tr.stragglerMatch = "dev_00"
				tr.stragglerDelay = prof.stragglerDelay
			}
			svc := NewModelGatewayService(&extSweepBenchStore{db: db}, audit.NewRecorder(clocktest.New(now)), box)
			svc.clock = clocktest.New(now)
			svc.logger = discardLogger()
			svc.subscriptions = tr

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := svc.SweepSubscriptionSignins(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run("SweepModelSync/"+prof.name, func(b *testing.B) {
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
			tester := &delayModelSyncTester{rtt: rtt}
			if prof.stragglerDelay > 0 {
				tester.stragglerID = "mgw_00"
				tester.stragglerDelay = prof.stragglerDelay
			}
			svc := NewModelGatewayService(&extSweepBenchStore{db: db}, audit.NewRecorder(clocktest.New(now)), box).
				WithConnectionTester(tester).
				WithModelSync(nil, clocktest.New(now), DefaultModelSyncInterval, discardLogger())

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := svc.SweepModelSync(b.Context(), now); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run("EphemeralLeaseSweeper_Sweep/"+prof.name, func(b *testing.B) {
			db := &extSweepBenchDB{
				leases:    make(map[string]sqlc.EphemeralInstanceLease, n),
				instances: make(map[string]sqlc.AgentInstance, n),
			}
			for i := range n {
				tid := fmt.Sprintf("tnt_%02d", i)
				iid := fmt.Sprintf("ins_%02d", i)
				lease := sqlc.EphemeralInstanceLease{
					ID:             fmt.Sprintf("el_%02d", i),
					TenantID:       tid,
					InstanceID:     iid,
					TargetID:       "tgt_1",
					ProviderHandle: "h-" + iid,
					DataGeneration: 1,
					State:          domain.EphemeralLeaseActive,
					ExpiresAt:      ts(now.Add(-time.Minute)),
				}
				db.dueLeases = append(db.dueLeases, lease)
				db.leases[tid+"/"+iid] = lease
				db.instances[tid+"/"+iid] = sqlc.AgentInstance{
					ID:             iid,
					TenantID:       tid,
					ProjectID:      "prj_1",
					TargetID:       text("tgt_1"),
					DataClass:      domain.DataClassEphemeral,
					DataGeneration: 1,
				}
			}
			prov := &delayEphemeralProvider{rtt: rtt}
			if prof.stragglerDelay > 0 {
				prov.stragglerID = "ins_00"
				prov.stragglerDelay = prof.stragglerDelay
			}
			sweeper := NewEphemeralLeaseSweeper(&extSweepBenchStore{db: db}, audit.NewRecorder(clocktest.New(now)), func(context.Context, sqlc.AgentInstance) EphemeralCleanupProvider {
				return prov
			}, discardLogger())

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := sweeper.Sweep(b.Context(), now); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
