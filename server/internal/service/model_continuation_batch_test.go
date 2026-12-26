package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type contBindingRecord struct {
	tenantID     string
	projectID    string
	userID       string
	callerKind   string
	instanceID   string
	virtualKeyID string
	responseHash string
	routeGroupID string
	revisionID   string
	memberIndex  int32
	providerID   string
	accountID    string
	expiresAt    time.Time
}

type contGroupRecord struct {
	id                  string
	tenantID            string
	modelSlug           string
	status              string
	publishedRevisionID string
	allowedProjectIDs   []string
	piiMaskingOverride  string
}

type contRevisionRecord struct {
	id               string
	tenantID         string
	routeGroupID     string
	revisionNo       int32
	strategySnapshot []byte
	membersSnapshot  []byte
}

type contFakeDB struct {
	mu sync.Mutex

	bindings      []contBindingRecord
	groups        map[string]contGroupRecord
	revisions     map[string]contRevisionRecord
	tenants       map[string][]byte
	providers     []sqlc.ListModelRouteProvidersRow
	catalog       []sqlc.ListModelRouteCatalogEntriesRow
	accounts      []sqlc.ListModelRouteAccountsRow
	pluginStates  []sqlc.ListTenantModelGatewayPluginStatesRow
	settingsRaw   []byte
	policies      []sqlc.ModelGatewayPolicy
	tenantPlugins []sqlc.ModelGatewayProviderPlugin

	queryCount        atomic.Int64
	routeBuildQueries atomic.Int64
	pluginBatchLoads  atomic.Int64
	joinedLoads       atomic.Int64
}

func newContFakeDB(now time.Time) *contFakeDB {
	var rate pgtype.Numeric
	_ = rate.Scan("1")

	strategyV1, _ := json.Marshal(domain.RouteStrategySnapshot{Strategy: domain.RouteStrategyOrder})
	membersV1, _ := json.Marshal([]domain.RouteMember{
		{ProviderID: "mgw_v1", BackendModel: "gpt-v1", Protocol: domain.GatewayProtocolResponses, Priority: 0, Weight: 1},
		{ProviderID: "mgw_ext", BackendModel: "gpt-ext", Protocol: domain.GatewayProtocolResponses, Priority: 1, Weight: 1},
	})
	strategyV2, _ := json.Marshal(domain.RouteStrategySnapshot{Strategy: domain.RouteStrategyOrder})
	membersV2, _ := json.Marshal([]domain.RouteMember{
		{ProviderID: "mgw_v2", BackendModel: "gpt-v2", Protocol: domain.GatewayProtocolResponses, Priority: 0, Weight: 1},
	})

	db := &contFakeDB{
		bindings: []contBindingRecord{
			{
				tenantID:     "tnt_1",
				projectID:    "prj_1",
				userID:       "usr_1",
				callerKind:   domain.LLMCallerInstance,
				instanceID:   "ins_1",
				responseHash: domain.ContinuationHash("resp_live_v1"),
				routeGroupID: "mrg_1",
				revisionID:   "mrr_v1",
				memberIndex:  0,
				providerID:   "mgw_v1",
				accountID:    "mga_v1_b",
				expiresAt:    now.Add(time.Hour),
			},
			{
				tenantID:     "tnt_1",
				projectID:    "prj_1",
				userID:       "usr_1",
				callerKind:   domain.LLMCallerInstance,
				instanceID:   "ins_1",
				responseHash: domain.ContinuationHash("resp_ext_v1"),
				routeGroupID: "mrg_1",
				revisionID:   "mrr_v1",
				memberIndex:  1,
				providerID:   "mgw_ext",
				accountID:    "",
				expiresAt:    now.Add(time.Hour),
			},
			{
				tenantID:     "tnt_1",
				projectID:    "prj_1",
				userID:       "usr_1",
				callerKind:   domain.LLMCallerVirtualKey,
				instanceID:   "ins_bound",
				virtualKeyID: "mvk_1",
				responseHash: domain.ContinuationHash("resp_vk_v1"),
				routeGroupID: "mrg_1",
				revisionID:   "mrr_v1",
				memberIndex:  0,
				providerID:   "mgw_v1",
				accountID:    "mga_v1_a",
				expiresAt:    now.Add(time.Hour),
			},
		},
		groups: map[string]contGroupRecord{
			"tnt_1|mrg_1": {
				id:                  "mrg_1",
				tenantID:            "tnt_1",
				modelSlug:           "gpt-5",
				status:              domain.RouteGroupPublished,
				publishedRevisionID: "mrr_v2",
				allowedProjectIDs:   []string{"prj_1"},
				piiMaskingOverride:  domain.RoutePIIBypass,
			},
		},
		revisions: map[string]contRevisionRecord{
			"tnt_1|mrg_1|mrr_v1": {
				id:               "mrr_v1",
				tenantID:         "tnt_1",
				routeGroupID:     "mrg_1",
				revisionNo:       1,
				strategySnapshot: strategyV1,
				membersSnapshot:  membersV1,
			},
			"tnt_1|mrg_1|mrr_v2": {
				id:               "mrr_v2",
				tenantID:         "tnt_1",
				routeGroupID:     "mrg_1",
				revisionNo:       2,
				strategySnapshot: strategyV2,
				membersSnapshot:  membersV2,
			},
		},
		tenants: map[string][]byte{
			"tnt_1": []byte(`{"model_gateway_pii_masking":true}`),
		},
		providers: []sqlc.ListModelRouteProvidersRow{
			{
				ID: "mgw_v1", Name: "OpenAI v1", PluginKey: domain.GatewayPluginOpenGent,
				ProviderKind: domain.GatewayKindNative, Conversion: domain.GatewayConversionOpenGent,
				UpstreamProvider: "openai", UpstreamBaseUrl: "https://v1.example.com/v1",
				UpstreamConfig: []byte(`{}`), BaseApi: domain.GatewayProtocolResponses,
				Status: domain.GatewayStatusActive, UpdatedAt: ts(now.Add(-time.Minute)),
				PriceRate: rate, AllowedProjectIds: []string{"prj_1"},
				EffortRounding: domain.EffortRoundInherit, ManagementScope: domain.GatewayManagementScopeNone,
			},
			{
				ID: "mgw_v2", Name: "OpenAI v2", PluginKey: domain.GatewayPluginOpenGent,
				ProviderKind: domain.GatewayKindNative, Conversion: domain.GatewayConversionOpenGent,
				UpstreamProvider: "openai", UpstreamBaseUrl: "https://v2.example.com/v1",
				UpstreamConfig: []byte(`{}`), BaseApi: domain.GatewayProtocolResponses,
				Status: domain.GatewayStatusActive, UpdatedAt: ts(now),
				PriceRate: rate, AllowedProjectIds: []string{"prj_1"},
				EffortRounding: domain.EffortRoundInherit, ManagementScope: domain.GatewayManagementScopeNone,
			},
			{
				ID: "mgw_ext", Name: "Sub2API", PluginKey: domain.GatewayPluginSub2API,
				ProviderKind: domain.GatewayKindExternal, Conversion: domain.GatewayConversionOpenGent,
				InferenceBaseUrl: "https://sub2api.example.com",
				UpstreamConfig:   []byte(`{}`), Status: domain.GatewayStatusActive,
				UpdatedAt: ts(now.Add(-time.Minute)), PriceRate: rate,
				AllowedProjectIds: []string{"prj_1"}, EffortRounding: domain.EffortRoundInherit,
				SingleUpstreamAccount: true, ManagementScope: domain.GatewayManagementScopeNone,
			},
		},
		catalog: []sqlc.ListModelRouteCatalogEntriesRow{
			{
				ID: "mce_v1", ProviderID: "mgw_v1", BackendModel: "gpt-v1",
				Protocols:     []string{domain.GatewayProtocolResponses},
				ContextTokens: pgtype.Int4{Int32: 128000, Valid: true},
				PriceSnapshot: []byte(`{"currency":"USD","input_per_mtok":"2.0","output_per_mtok":"8.0"}`),
			},
			{
				ID: "mce_v2", ProviderID: "mgw_v2", BackendModel: "gpt-v2",
				Protocols:     []string{domain.GatewayProtocolResponses},
				ContextTokens: pgtype.Int4{Int32: 128000, Valid: true},
				PriceSnapshot: []byte(`{"currency":"USD","input_per_mtok":"3.0","output_per_mtok":"12.0"}`),
			},
			{
				ID: "mce_ext", ProviderID: "mgw_ext", BackendModel: "gpt-ext",
				Protocols:     []string{domain.GatewayProtocolResponses},
				ContextTokens: pgtype.Int4{Int32: 128000, Valid: true},
				PriceSnapshot: []byte(`{"currency":"USD","input_per_mtok":"1.0","output_per_mtok":"4.0"}`),
			},
		},
		accounts: []sqlc.ListModelRouteAccountsRow{
			{ID: "mga_v1_a", ProviderID: "mgw_v1", AuthKind: domain.AccountAuthAPIKey, TokenVersion: 1},
			{ID: "mga_v1_b", ProviderID: "mgw_v1", AuthKind: domain.AccountAuthAPIKey, TokenVersion: 2},
			{ID: "mga_v2_a", ProviderID: "mgw_v2", AuthKind: domain.AccountAuthAPIKey, TokenVersion: 1},
		},
		pluginStates: []sqlc.ListTenantModelGatewayPluginStatesRow{
			{
				PluginKey: domain.GatewayPluginOpenGent, PlatformStatus: domain.GatewayPluginAllowed,
				TenantDefaultStatus: domain.GatewayPluginEnabled, TenantStatus: pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true},
			},
			{
				PluginKey: domain.GatewayPluginSub2API, PlatformStatus: domain.GatewayPluginAllowed,
				TenantDefaultStatus: domain.GatewayPluginEnabled, TenantStatus: pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true},
			},
		},
		settingsRaw: []byte(`{}`),
	}
	return db
}

func (db *contFakeDB) matchBinding(args []any) (contBindingRecord, bool) {
	tenantID := args[0].(string)
	respHash := args[1].(string)
	projectID := args[2].(string)
	userID := args[3].(string)
	callerKind := args[4].(string)
	callerID := args[5].(string)
	now := args[6].(pgtype.Timestamptz).Time
	for _, b := range db.bindings {
		if b.tenantID != tenantID || b.responseHash != respHash || b.projectID != projectID || b.userID != userID || b.callerKind != callerKind {
			continue
		}
		switch callerKind {
		case domain.LLMCallerInstance:
			if b.instanceID != callerID {
				continue
			}
		case domain.LLMCallerVirtualKey:
			if b.virtualKeyID != callerID {
				continue
			}
		default:
			continue
		}
		if !b.expiresAt.After(now) {
			continue
		}
		return b, true
	}
	return contBindingRecord{}, false
}

func (db *contFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (db *contFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	db.queryCount.Add(1)
	db.mu.Lock()
	defer db.mu.Unlock()
	switch {
	case strings.Contains(query, "-- name: ListModelRouteProviders "):
		db.routeBuildQueries.Add(1)
		pids := args[1].([]string)
		var rows [][]any
		for _, p := range db.providers {
			if !slices.Contains(pids, p.ID) {
				continue
			}
			rows = append(rows, []any{
				p.ID, p.Name, p.PluginKey, p.ProviderKind, p.Conversion, p.UpstreamProvider, p.UpstreamBaseUrl, p.UpstreamConfig,
				p.BaseApi, p.ChatBaseUrl, p.ResponsesBaseUrl, p.AnthropicBaseUrl, p.GeminiBaseUrl, p.ModelsUrl, p.AuthHeader, p.FetchModels,
				p.InferenceBaseUrl, p.Status, p.UpdatedAt, p.PriceRate, p.CountFree, p.UseFirst, p.NoStandIn,
				p.AllowedProjectIds, p.EffortRounding, p.SingleUpstreamAccount, p.ManagementScope, p.ManagementResult,
				p.DedicatedAttested, p.DedicatedAllowed,
			})
		}
		return &genericSliceRows{rows: rows}, nil
	case strings.Contains(query, "-- name: ListModelRouteCatalogEntries "):
		db.routeBuildQueries.Add(1)
		pids := args[1].([]string)
		var rows [][]any
		for _, e := range db.catalog {
			if !slices.Contains(pids, e.ProviderID) {
				continue
			}
			rows = append(rows, []any{
				e.ID, e.ProviderID, e.BackendModel, e.BackendRouteRef, e.Protocols, e.ContextTokens, e.PriceSnapshot,
			})
		}
		return &genericSliceRows{rows: rows}, nil
	case strings.Contains(query, "-- name: ListModelRouteAccounts "):
		db.routeBuildQueries.Add(1)
		pids := args[1].([]string)
		var rows [][]any
		for _, a := range db.accounts {
			if !slices.Contains(pids, a.ProviderID) {
				continue
			}
			rows = append(rows, []any{
				a.ID, a.ProviderID, a.AuthKind, a.ExternalAccountRef, a.PlanType, a.QuotaSnapshot,
				a.TokenVersion, a.TokenExpiresAt, a.MaxConcurrency, a.MaxRpm,
			})
		}
		return &genericSliceRows{rows: rows}, nil
	case strings.Contains(query, "-- name: ListTenantModelGatewayPluginStates "):
		db.routeBuildQueries.Add(1)
		var rows [][]any
		for _, ps := range db.pluginStates {
			rows = append(rows, []any{
				ps.PluginKey, ps.PlatformStatus, ps.TenantDefaultStatus, ps.AllowDedicatedManagement, ps.TenantStatus,
			})
		}
		return &genericSliceRows{rows: rows}, nil
	case strings.Contains(query, "-- name: ListEnabledModelGatewayPolicies "):
		db.routeBuildQueries.Add(1)
		var rows [][]any
		for _, p := range db.policies {
			rows = append(rows, []any{
				p.ID, p.TenantID, p.Name, p.Description, p.Enabled, p.Priority, p.Mode, p.Conditions, p.Actions,
				p.CreatedBy, p.CreatedAt, p.UpdatedAt,
			})
		}
		return &genericSliceRows{rows: rows}, nil
	case strings.Contains(query, "-- name: ListTenantProviderPluginsByIDs "):
		db.routeBuildQueries.Add(1)
		db.pluginBatchLoads.Add(1)
		tid := args[0].(string)
		ids := args[1].([]string)
		var rows [][]any
		for _, pp := range db.tenantPlugins {
			if pp.TenantID != tid || !slices.Contains(ids, pp.ID) {
				continue
			}
			rows = append(rows, []any{
				pp.ID, pp.TenantID, pp.Spec, pp.PackageName, pp.ResolvedVersion, pp.PackageDigest,
				pp.ProviderID, pp.DisplayName, pp.Website, pp.DefaultNpm, pp.DefaultApiUrl,
				pp.Status, pp.LastError, pp.AuthMethods, pp.PluginOptionsSchema, pp.PluginOptions,
				pp.DiscoveredModels, pp.Capabilities, pp.InstalledAt, pp.SyncedAt, pp.UpdatedAt,
			})
		}
		return &genericSliceRows{rows: rows}, nil
	default:
		return nil, fmt.Errorf("contFakeDB unexpected Query: %s", query)
	}
}

func (db *contFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.queryCount.Add(1)
	db.mu.Lock()
	defer db.mu.Unlock()
	switch {
	case strings.Contains(query, "-- name: GetModelContinuationWithGroupAndRevision "):
		db.joinedLoads.Add(1)
		b, ok := db.matchBinding(args)
		if !ok {
			return genericSingleRow{err: pgx.ErrNoRows}
		}
		g, groupFound := db.groups[b.tenantID+"|"+b.routeGroupID]
		var allowed []string
		if groupFound {
			allowed = g.allowedProjectIDs
			if allowed == nil {
				allowed = []string{}
			}
		} else {
			allowed = []string{}
		}
		rev, revFound := db.revisions[b.tenantID+"|"+b.routeGroupID+"|"+b.revisionID]
		secPolicy, tenantFound := db.tenants[b.tenantID]
		return genericSingleRow{vals: []any{
			b.routeGroupID, b.revisionID, b.memberIndex, b.providerID, b.accountID, ts(b.expiresAt),
			groupFound, g.modelSlug, g.status, allowed, g.piiMaskingOverride,
			revFound, rev.strategySnapshot, rev.membersSnapshot,
			tenantFound, secPolicy,
		}}
	case strings.Contains(query, "-- name: GetModelContinuationBinding "):
		b, ok := db.matchBinding(args)
		if !ok {
			return genericSingleRow{err: pgx.ErrNoRows}
		}
		return genericSingleRow{vals: []any{
			b.routeGroupID, b.revisionID, b.memberIndex, b.providerID, b.accountID, ts(b.expiresAt),
		}}
	case strings.Contains(query, "-- name: GetModelRouteGroup "):
		g, ok := db.groups[args[0].(string)+"|"+args[1].(string)]
		if !ok {
			return genericSingleRow{err: pgx.ErrNoRows}
		}
		return genericSingleRow{vals: []any{
			g.id, g.tenantID, "Group", g.modelSlug, "", domain.RouteStrategyOrder, g.status, int64(1),
			optText(g.publishedRevisionID),
			pgtype.Timestamptz{},
			g.allowedProjectIDs,
			pgtype.Text{},
			pgtype.Timestamptz{},
			pgtype.Timestamptz{},
			[]byte(`{}`), "", "", int32(0), int32(0), "",
			pgtype.Int8{Int64: 1, Valid: true},
			"", "", g.piiMaskingOverride,
		}}
	case strings.Contains(query, "-- name: GetModelRouteRevision "):
		rev, ok := db.revisions[args[0].(string)+"|"+args[1].(string)+"|"+args[2].(string)]
		if !ok {
			return genericSingleRow{err: pgx.ErrNoRows}
		}
		return genericSingleRow{vals: []any{
			rev.id, rev.tenantID, rev.routeGroupID, rev.revisionNo, rev.strategySnapshot, rev.membersSnapshot,
			pgtype.Text{},
			pgtype.Timestamptz{},
			pgtype.Timestamptz{},
			pgtype.Timestamptz{},
		}}
	case strings.Contains(query, "-- name: GetPublishedModelRoute "):
		tid, slug := args[0].(string), args[1].(string)
		for _, g := range db.groups {
			if g.tenantID == tid && g.modelSlug == slug && g.status == domain.RouteGroupPublished {
				rev, ok := db.revisions[tid+"|"+g.id+"|"+g.publishedRevisionID]
				if ok {
					return genericSingleRow{vals: []any{
						g.id, g.allowedProjectIDs, g.piiMaskingOverride, rev.id, rev.strategySnapshot, rev.membersSnapshot,
					}}
				}
			}
		}
		return genericSingleRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "-- name: GetTenantSecurityPolicy "):
		raw, ok := db.tenants[args[0].(string)]
		if !ok {
			return genericSingleRow{err: pgx.ErrNoRows}
		}
		return genericSingleRow{vals: []any{raw}}
	case strings.Contains(query, "-- name: GetModelGatewaySettings "):
		db.routeBuildQueries.Add(1)
		return genericSingleRow{vals: []any{db.settingsRaw}}
	default:
		return genericSingleRow{err: fmt.Errorf("contFakeDB unexpected QueryRow: %s", query)}
	}
}

type contCountingDBTX struct {
	db     sqlc.DBTX
	onCall func()
}

func (c *contCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if c.onCall != nil {
		c.onCall()
	}
	return c.db.Exec(ctx, sql, args...)
}

func (c *contCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if c.onCall != nil {
		c.onCall()
	}
	return c.db.Query(ctx, sql, args...)
}

func (c *contCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if c.onCall != nil {
		c.onCall()
	}
	return c.db.QueryRow(ctx, sql, args...)
}

type contCaptureDBTX struct {
	queued int
}

func (c *contCaptureDBTX) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	c.queued++
	return pgconn.CommandTag{}, errTestBatchQueued
}

func (c *contCaptureDBTX) Query(context.Context, string, ...any) (pgx.Rows, error) {
	c.queued++
	return nil, errTestBatchQueued
}

func (c *contCaptureDBTX) QueryRow(context.Context, string, ...any) pgx.Row {
	c.queued++
	return contCaptureRow{}
}

type contCaptureRow struct{}

func (contCaptureRow) Scan(...any) error { return errTestBatchQueued }

type contFakeTx struct {
	pgx.Tx
	db    *contFakeDB
	onRTT func()
}

func (t *contFakeTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	if t.onRTT != nil {
		t.onRTT()
	}
	return &contFakeBatchResults{ctx: ctx, db: t.db, items: b.QueuedQueries}
}

type contFakeBatchResults struct {
	ctx   context.Context
	db    *contFakeDB
	items []*pgx.QueuedQuery
	idx   int
}

func (r *contFakeBatchResults) Exec() (pgconn.CommandTag, error) {
	q := r.items[r.idx]
	r.idx++
	return r.db.Exec(r.ctx, q.SQL, q.Arguments...)
}

func (r *contFakeBatchResults) Query() (pgx.Rows, error) {
	q := r.items[r.idx]
	r.idx++
	return r.db.Query(r.ctx, q.SQL, q.Arguments...)
}

func (r *contFakeBatchResults) QueryRow() pgx.Row {
	q := r.items[r.idx]
	r.idx++
	return r.db.QueryRow(r.ctx, q.SQL, q.Arguments...)
}

func (r *contFakeBatchResults) Close() error { return nil }

type contBatchStore struct {
	db       *contFakeDB
	rttDelay time.Duration

	mu          sync.Mutex
	scopes      []store.Scope
	onBatch     func(batchNum int)
	skipHistory bool

	batchCalls     atomic.Int64
	withScopeCalls atomic.Int64
	rtts           atomic.Int64
}

func (s *contBatchStore) addRTT() {
	s.rtts.Add(1)
	if s.rttDelay > 0 {
		time.Sleep(s.rttDelay)
	}
}

func (s *contBatchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *contBatchStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *contBatchStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.addRTT()
	err := fn(sqlc.New(&contCountingDBTX{db: s.db, onCall: s.addRTT}))
	if err == nil {
		s.addRTT()
	}
	return err
}

func (s *contBatchStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withScopeCalls.Add(1)
	s.addRTT()
	s.addRTT()
	tx := &contFakeTx{db: s.db, onRTT: s.addRTT}
	err := fn(sqlc.New(&contCountingDBTX{db: s.db, onCall: s.addRTT}), tx)
	if err == nil {
		s.addRTT()
	}
	return err
}

func (s *contBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	batchNum := int(s.batchCalls.Add(1))
	if !s.skipHistory {
		s.mu.Lock()
		s.scopes = append(s.scopes, scope)
		s.mu.Unlock()
	}

	capDB := &contCaptureDBTX{}
	capQ := sqlc.New(capDB)
	captured := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("step %d is nil", i)
		}
		before := capDB.queued
		err := step(capQ)
		if err != nil && !errors.Is(err, errTestBatchQueued) {
			return err
		}
		delta := capDB.queued - before
		if delta > 1 {
			return fmt.Errorf("step %d queued %d queries (max 1)", i, delta)
		}
		captured[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	s.addRTT()

	var replayCalls int
	repQ := sqlc.New(&contCountingDBTX{db: s.db, onCall: func() { replayCalls++ }})
	for i, step := range steps {
		before := replayCalls
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := replayCalls - before; consumed != captured[i] {
			return fmt.Errorf("step %d consumed %d queries on replay, want %d", i, consumed, captured[i])
		}
	}
	if s.onBatch != nil {
		s.onBatch(batchNum)
	}
	return nil
}

func (s *contBatchStore) batchScopes() []store.Scope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.scopes)
}

type contFallbackStore struct {
	db             *contFakeDB
	withScopeCalls atomic.Int64
}

func (s *contFallbackStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *contFallbackStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *contFallbackStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	return fn(sqlc.New(s.db))
}

func (s *contFallbackStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error { return fn(q, nil) })
}

func TestModelContinuationLookupAndResolveBoundaryMatrix(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	baseCaller := gateway.ContinuationCaller{
		TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
		CallerKind: domain.LLMCallerInstance, InstanceID: "ins_1",
	}
	liveHash := domain.ContinuationHash("resp_live_v1")

	type matrixCase struct {
		name                 string
		mutate               func(db *contFakeDB)
		caller               gateway.ContinuationCaller
		model                string
		hash                 string
		now                  time.Time
		wantErr              error
		wantRTTs             int64
		wantRouteBuildCalls  int64
		wantRevisionID       string
		wantProviderID       string
		wantAccountID        string
		wantPIIOverride      string
		wantProviderURLMatch string
	}

	cases := []matrixCase{
		{
			name:                "malformed_caller_zero_rtts",
			caller:              gateway.ContinuationCaller{TenantID: "tnt_1", CallerKind: domain.LLMCallerInstance},
			model:               "gpt-5",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationNotFound,
			wantRTTs:            0,
			wantRouteBuildCalls: 0,
		},
		{
			name:                "bad_hash_length_zero_rtts",
			caller:              baseCaller,
			model:               "gpt-5",
			hash:                "short",
			now:                 now,
			wantErr:             gateway.ErrContinuationNotFound,
			wantRTTs:            0,
			wantRouteBuildCalls: 0,
		},
		{
			name:                "missing_binding_1rtt",
			caller:              baseCaller,
			model:               "gpt-5",
			hash:                domain.ContinuationHash("resp_missing"),
			now:                 now,
			wantErr:             gateway.ErrContinuationNotFound,
			wantRTTs:            1,
			wantRouteBuildCalls: 0,
		},
		{
			name:                "foreign_tenant_binding_1rtt",
			caller:              gateway.ContinuationCaller{TenantID: "tnt_other", ProjectID: "prj_1", UserID: "usr_1", CallerKind: domain.LLMCallerInstance, InstanceID: "ins_1"},
			model:               "gpt-5",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationNotFound,
			wantRTTs:            1,
			wantRouteBuildCalls: 0,
		},
		{
			name:                "wrong_user_binding_1rtt",
			caller:              gateway.ContinuationCaller{TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_other", CallerKind: domain.LLMCallerInstance, InstanceID: "ins_1"},
			model:               "gpt-5",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationNotFound,
			wantRTTs:            1,
			wantRouteBuildCalls: 0,
		},
		{
			name:                "wrong_project_binding_1rtt",
			caller:              gateway.ContinuationCaller{TenantID: "tnt_1", ProjectID: "prj_other", UserID: "usr_1", CallerKind: domain.LLMCallerInstance, InstanceID: "ins_1"},
			model:               "gpt-5",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationNotFound,
			wantRTTs:            1,
			wantRouteBuildCalls: 0,
		},
		{
			name:                "wrong_caller_kind_binding_1rtt",
			caller:              gateway.ContinuationCaller{TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1", CallerKind: domain.LLMCallerVirtualKey, VirtualKeyID: "ins_1"},
			model:               "gpt-5",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationNotFound,
			wantRTTs:            1,
			wantRouteBuildCalls: 0,
		},
		{
			name:                "wrong_instance_binding_1rtt",
			caller:              gateway.ContinuationCaller{TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1", CallerKind: domain.LLMCallerInstance, InstanceID: "ins_other"},
			model:               "gpt-5",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationNotFound,
			wantRTTs:            1,
			wantRouteBuildCalls: 0,
		},
		{
			name:                "expired_at_exact_boundary_1rtt",
			caller:              baseCaller,
			model:               "gpt-5",
			hash:                liveHash,
			now:                 now.Add(time.Hour),
			wantErr:             gateway.ErrContinuationNotFound,
			wantRTTs:            1,
			wantRouteBuildCalls: 0,
		},
		{
			name:                "empty_model_with_live_binding_revoked_1rtt",
			caller:              baseCaller,
			model:               "",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationRevoked,
			wantRTTs:            1,
			wantRouteBuildCalls: 0,
		},
		{
			name: "missing_group_revoked_1rtt",
			mutate: func(db *contFakeDB) {
				delete(db.groups, "tnt_1|mrg_1")
			},
			caller:              baseCaller,
			model:               "gpt-other",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationRevoked,
			wantRTTs:            1,
			wantRouteBuildCalls: 0,
		},
		{
			name: "unpublished_group_precedes_model_mismatch_1rtt",
			mutate: func(db *contFakeDB) {
				g := db.groups["tnt_1|mrg_1"]
				g.status = domain.RouteGroupDisabled
				db.groups["tnt_1|mrg_1"] = g
			},
			caller:              baseCaller,
			model:               "gpt-other",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationRevoked,
			wantRTTs:            1,
			wantRouteBuildCalls: 0,
		},
		{
			name: "disallowed_project_precedes_model_mismatch_1rtt",
			mutate: func(db *contFakeDB) {
				g := db.groups["tnt_1|mrg_1"]
				g.allowedProjectIDs = []string{"prj_only_other"}
				db.groups["tnt_1|mrg_1"] = g
			},
			caller:              baseCaller,
			model:               "gpt-other",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationRevoked,
			wantRTTs:            1,
			wantRouteBuildCalls: 0,
		},
		{
			name: "model_mismatch_rejected_precedes_missing_revision_1rtt",
			mutate: func(db *contFakeDB) {
				delete(db.revisions, "tnt_1|mrg_1|mrr_v1")
			},
			caller:              baseCaller,
			model:               "gpt-other",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationModelMismatch,
			wantRTTs:            1,
			wantRouteBuildCalls: 0,
		},
		{
			name: "model_mismatch_tolerated_proceeds_2rtts",
			mutate: func(db *contFakeDB) {
				db.tenants["tnt_1"] = []byte(`{"continuation_model_mismatch":"ignore","model_gateway_pii_masking":true}`)
			},
			caller:              baseCaller,
			model:               "gpt-other",
			hash:                liveHash,
			now:                 now,
			wantRTTs:            2,
			wantRouteBuildCalls: 6,
			wantRevisionID:      "mrr_v1",
			wantProviderID:      "mgw_v1",
			wantAccountID:       "mga_v1_b",
			wantPIIOverride:     domain.RoutePIIBypass,
		},
		{
			name: "missing_pinned_revision_even_when_newer_published_exists_1rtt",
			mutate: func(db *contFakeDB) {
				delete(db.revisions, "tnt_1|mrg_1|mrr_v1")
			},
			caller:              baseCaller,
			model:               "gpt-5",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationRevoked,
			wantRTTs:            1,
			wantRouteBuildCalls: 0,
		},
		{
			name: "pinned_revision_under_wrong_group_revoked_1rtt",
			mutate: func(db *contFakeDB) {
				rev := db.revisions["tnt_1|mrg_1|mrr_v1"]
				delete(db.revisions, "tnt_1|mrg_1|mrr_v1")
				rev.routeGroupID = "mrg_other"
				db.revisions["tnt_1|mrg_other|mrr_v1"] = rev
			},
			caller:              baseCaller,
			model:               "gpt-5",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationRevoked,
			wantRTTs:            1,
			wantRouteBuildCalls: 0,
		},
		{
			name:                "historical_pinned_revision_v1_not_newer_published_v2_2rtts",
			caller:              baseCaller,
			model:               "gpt-5",
			hash:                liveHash,
			now:                 now,
			wantRTTs:            2,
			wantRouteBuildCalls: 6,
			wantRevisionID:      "mrr_v1",
			wantProviderID:      "mgw_v1",
			wantAccountID:       "mga_v1_b",
			wantPIIOverride:     domain.RoutePIIBypass,
		},
		{
			name:                "virtual_key_caller_resolves_2rtts",
			caller:              gateway.ContinuationCaller{TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1", CallerKind: domain.LLMCallerVirtualKey, InstanceID: "ins_bound", VirtualKeyID: "mvk_1"},
			model:               "gpt-5",
			hash:                domain.ContinuationHash("resp_vk_v1"),
			now:                 now,
			wantRTTs:            2,
			wantRouteBuildCalls: 6,
			wantRevisionID:      "mrr_v1",
			wantProviderID:      "mgw_v1",
			wantAccountID:       "mga_v1_a",
			wantPIIOverride:     domain.RoutePIIBypass,
		},
		{
			name:                "external_connector_connection_credential_2rtts",
			caller:              baseCaller,
			model:               "gpt-5",
			hash:                domain.ContinuationHash("resp_ext_v1"),
			now:                 now,
			wantRTTs:            2,
			wantRouteBuildCalls: 6,
			wantRevisionID:      "mrr_v1",
			wantProviderID:      "mgw_ext",
			wantAccountID:       "",
			wantPIIOverride:     domain.RoutePIIBypass,
		},
		{
			name: "external_connector_with_nonempty_account_revoked_2rtts",
			mutate: func(db *contFakeDB) {
				db.bindings[1].accountID = "mga_unexpected"
			},
			caller:              baseCaller,
			model:               "gpt-5",
			hash:                domain.ContinuationHash("resp_ext_v1"),
			now:                 now,
			wantErr:             gateway.ErrContinuationRevoked,
			wantRTTs:            2,
			wantRouteBuildCalls: 6,
		},
		{
			name: "live_account_removed_revoked_2rtts",
			mutate: func(db *contFakeDB) {
				db.accounts = []sqlc.ListModelRouteAccountsRow{
					{ID: "mga_v1_a", ProviderID: "mgw_v1", AuthKind: domain.AccountAuthAPIKey, TokenVersion: 1},
				}
			},
			caller:              baseCaller,
			model:               "gpt-5",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationRevoked,
			wantRTTs:            2,
			wantRouteBuildCalls: 6,
		},
		{
			name: "live_provider_disabled_revoked_2rtts",
			mutate: func(db *contFakeDB) {
				db.providers[0].Status = domain.GatewayStatusDisabled
			},
			caller:              baseCaller,
			model:               "gpt-5",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationRevoked,
			wantRTTs:            2,
			wantRouteBuildCalls: 6,
		},
		{
			name: "member_index_mismatch_revoked_2rtts",
			mutate: func(db *contFakeDB) {
				db.bindings[0].memberIndex = 99
			},
			caller:              baseCaller,
			model:               "gpt-5",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationRevoked,
			wantRTTs:            2,
			wantRouteBuildCalls: 6,
		},
		{
			name: "tenant_provider_plugin_triggers_batch3_3rtts",
			mutate: func(db *contFakeDB) {
				cfgRaw, _ := json.Marshal(domain.UpstreamCloudConfig{
					PluginID:   "mpp_1",
					PluginSpec: "@magpie-community/custom-openai",
				})
				db.providers[0].UpstreamProvider = domain.UpstreamMagpiePlugin
				db.providers[0].UpstreamBaseUrl = domain.MagpiePluginSentinelBaseURL
				db.providers[0].UpstreamConfig = cfgRaw
				db.settingsRaw = []byte(`{"allow_provider_plugins":true,"provider_plugin_allowed_specs":["@magpie-community/*"]}`)
				db.tenants["tnt_1"] = []byte(`{"model_gateway_provider_plugins":true}`)
				db.tenantPlugins = []sqlc.ModelGatewayProviderPlugin{
					{
						ID:            "mpp_1",
						TenantID:      "tnt_1",
						Spec:          "@magpie-community/custom-openai",
						DefaultApiUrl: "https://plugin-override.example.com/v1",
						Status:        domain.ProviderPluginStatusReady,
					},
				}
			},
			caller:               baseCaller,
			model:                "gpt-5",
			hash:                 liveHash,
			now:                  now,
			wantRTTs:             3,
			wantRouteBuildCalls:  7,
			wantRevisionID:       "mrr_v1",
			wantProviderID:       "mgw_v1",
			wantAccountID:        "mga_v1_b",
			wantPIIOverride:      domain.RoutePIIBypass,
			wantProviderURLMatch: "https://plugin-override.example.com/v1",
		},
		{
			name: "disabled_tenant_provider_plugin_revoked_3rtts",
			mutate: func(db *contFakeDB) {
				cfgRaw, _ := json.Marshal(domain.UpstreamCloudConfig{
					PluginID:   "mpp_1",
					PluginSpec: "@magpie-community/custom-openai",
				})
				db.providers[0].UpstreamProvider = domain.UpstreamMagpiePlugin
				db.providers[0].UpstreamBaseUrl = domain.MagpiePluginSentinelBaseURL
				db.providers[0].UpstreamConfig = cfgRaw
				db.settingsRaw = []byte(`{"allow_provider_plugins":true,"provider_plugin_allowed_specs":["@magpie-community/*"]}`)
				db.tenants["tnt_1"] = []byte(`{"model_gateway_provider_plugins":true}`)
				db.tenantPlugins = []sqlc.ModelGatewayProviderPlugin{
					{
						ID:       "mpp_1",
						TenantID: "tnt_1",
						Spec:     "@magpie-community/custom-openai",
						Status:   domain.ProviderPluginStatusDisabled,
					},
				}
			},
			caller:              baseCaller,
			model:               "gpt-5",
			hash:                liveHash,
			now:                 now,
			wantErr:             gateway.ErrContinuationRevoked,
			wantRTTs:            3,
			wantRouteBuildCalls: 7,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"ReadBatch", "FallbackWithScope"} {
				t.Run(mode, func(t *testing.T) {
					db := newContFakeDB(now)
					if tc.mutate != nil {
						tc.mutate(db)
					}

					var (
						svc    *CredentialService
						batchS *contBatchStore
						fallS  *contFallbackStore
					)
					if mode == "ReadBatch" {
						batchS = &contBatchStore{db: db}
						svc = NewCredentialService(batchS, nil)
					} else {
						fallS = &contFallbackStore{db: db}
						svc = NewCredentialService(fallS, nil)
					}

					rt, err := svc.LookupAndResolveContinuation(context.Background(), tc.caller, tc.model, tc.hash, func() time.Time { return tc.now })
					if tc.wantErr != nil {
						if !errors.Is(err, tc.wantErr) {
							t.Fatalf("err = %v, want %v", err, tc.wantErr)
						}
					} else {
						if err != nil {
							t.Fatalf("unexpected err: %v", err)
						}
						if rt.RevisionID != tc.wantRevisionID || len(rt.Members) != 1 || rt.Members[0].ProviderID != tc.wantProviderID {
							t.Fatalf("route = %+v", rt)
						}
						if tc.wantAccountID == "" {
							if !rt.Members[0].ConnectionCredential || len(rt.Members[0].Accounts) != 0 {
								t.Fatalf("expected connection credential member, got %+v", rt.Members[0])
							}
						} else if len(rt.Members[0].Accounts) != 1 || rt.Members[0].Accounts[0] != tc.wantAccountID {
							t.Fatalf("accounts = %v, want [%s]", rt.Members[0].Accounts, tc.wantAccountID)
						}
						if rt.PIIMaskingOverride != tc.wantPIIOverride {
							t.Fatalf("PIIMaskingOverride = %q, want %q", rt.PIIMaskingOverride, tc.wantPIIOverride)
						}
						if tc.wantProviderURLMatch != "" {
							gotURL := rt.ProviderURLs[tc.wantProviderID][wire.Responses].URL
							if gotURL == nil || gotURL.String() != tc.wantProviderURLMatch {
								t.Fatalf("provider URL = %v, want %s", gotURL, tc.wantProviderURLMatch)
							}
						}
					}

					if got := db.routeBuildQueries.Load(); got != tc.wantRouteBuildCalls {
						t.Fatalf("routeBuildQueries = %d, want %d", got, tc.wantRouteBuildCalls)
					}
					if mode == "ReadBatch" {
						if got := batchS.rtts.Load(); got != tc.wantRTTs {
							t.Fatalf("simulated RTTs = %d, want %d", got, tc.wantRTTs)
						}
						if got := batchS.batchCalls.Load(); got != tc.wantRTTs {
							t.Fatalf("WithScopeReadBatch calls = %d, want %d", got, tc.wantRTTs)
						}
						if got := batchS.withScopeCalls.Load(); got != 0 {
							t.Fatalf("WithScope/WithScopeTx calls = %d, want 0", got)
						}
						for i, sc := range batchS.batchScopes() {
							if !sc.ReadOnly || !sc.RepeatableRead {
								t.Fatalf("batch %d scope = %+v, want ReadOnly=true RepeatableRead=true", i+1, sc)
							}
						}
					} else {
						if got := fallS.withScopeCalls.Load(); got != tc.wantRTTs {
							t.Fatalf("fallback WithScope calls = %d, want %d", got, tc.wantRTTs)
						}
					}
				})
			}
		})
	}
}

func TestModelContinuationStandaloneMethodsAndZeroRouteCache(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	db := newContFakeDB(now)
	st := &contBatchStore{db: db}
	svc := NewCredentialService(st, nil)
	svc.SetClock(clocktest.New(now))
	svc.SetCacheTTL(time.Minute)

	caller := gateway.ContinuationCaller{
		TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
		CallerKind: domain.LLMCallerInstance, InstanceID: "ins_1",
	}
	up := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1"}
	hash := domain.ContinuationHash("resp_live_v1")

	cachedRT, err := svc.ResolveModelRoute(context.Background(), up, "gpt-5")
	if err != nil {
		t.Fatalf("ResolveModelRoute: %v", err)
	}
	if cachedRT.RevisionID != "mrr_v2" {
		t.Fatalf("cached RevisionID = %q, want mrr_v2", cachedRT.RevisionID)
	}

	st.rtts.Store(0)
	st.batchCalls.Store(0)
	st.withScopeCalls.Store(0)
	db.joinedLoads.Store(0)

	fastRT, err := svc.LookupAndResolveContinuation(context.Background(), caller, "gpt-5", hash, func() time.Time { return now })
	if err != nil {
		t.Fatalf("LookupAndResolveContinuation: %v", err)
	}
	if fastRT.RevisionID != "mrr_v1" || fastRT.Members[0].ProviderID != "mgw_v1" {
		t.Fatalf("fast continuation returned %+v, want pinned mrr_v1/mgw_v1 (never cached mrr_v2)", fastRT)
	}
	if st.rtts.Load() != 2 || st.batchCalls.Load() != 2 || st.withScopeCalls.Load() != 0 || db.joinedLoads.Load() != 1 {
		t.Fatalf("fast path metrics: rtts=%d batches=%d withScope=%d joined=%d",
			st.rtts.Load(), st.batchCalls.Load(), st.withScopeCalls.Load(), db.joinedLoads.Load())
	}

	st.rtts.Store(0)
	st.batchCalls.Store(0)
	b, err := svc.LookupContinuation(context.Background(), caller, hash, now)
	if err != nil {
		t.Fatalf("LookupContinuation: %v", err)
	}
	if b.RevisionID != "mrr_v1" || st.rtts.Load() != 1 || st.batchCalls.Load() != 1 {
		t.Fatalf("LookupContinuation: binding=%+v rtts=%d batches=%d", b, st.rtts.Load(), st.batchCalls.Load())
	}

	st.rtts.Store(0)
	st.batchCalls.Store(0)
	resRT, err := svc.ResolveContinuationRoute(context.Background(), up, "gpt-5", b)
	if err != nil {
		t.Fatalf("ResolveContinuationRoute: %v", err)
	}
	if resRT.RevisionID != "mrr_v1" || resRT.Members[0].ProviderID != "mgw_v1" || resRT.Members[0].Accounts[0] != "mga_v1_b" ||
		resRT.PIIMaskingOverride != domain.RoutePIIBypass || st.rtts.Load() != 2 || st.batchCalls.Load() != 2 {
		t.Fatalf("ResolveContinuationRoute: rt=%+v rtts=%d batches=%d", resRT, st.rtts.Load(), st.batchCalls.Load())
	}

	st.rtts.Store(0)
	db.routeBuildQueries.Store(0)
	if _, err := svc.ResolveContinuationRoute(context.Background(), up, "gpt-other", b); !errors.Is(err, gateway.ErrContinuationModelMismatch) {
		t.Fatalf("ResolveContinuationRoute mismatch err = %v, want ErrContinuationModelMismatch", err)
	}
	if st.rtts.Load() != 1 || db.routeBuildQueries.Load() != 0 {
		t.Fatalf("ResolveContinuationRoute mismatch rtts=%d routeBuild=%d, want 1 / 0", st.rtts.Load(), db.routeBuildQueries.Load())
	}
}

func TestModelContinuationExpiryDuringPoolWaitAndBatches(t *testing.T) {
	baseNow := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	caller := gateway.ContinuationCaller{
		TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
		CallerKind: domain.LLMCallerInstance, InstanceID: "ins_1",
	}
	hash := domain.ContinuationHash("resp_live_v1")

	cases := []struct {
		name           string
		withPlugins    bool
		mutateBefore   func(db *contFakeDB)
		model          string
		advanceOnBatch int
		advanceBy      time.Duration
		useServiceClk  bool
		wantRTTs       int64
		wantRouteBuild int64
		wantPluginLoad int64
	}{
		{
			name:           "expires_during_batch1_past_boundary",
			model:          "gpt-5",
			advanceOnBatch: 1,
			advanceBy:      time.Hour + time.Second,
			wantRTTs:       1,
			wantRouteBuild: 0,
			wantPluginLoad: 0,
		},
		{
			name:           "expires_during_batch1_exact_boundary",
			model:          "gpt-5",
			advanceOnBatch: 1,
			advanceBy:      time.Hour,
			wantRTTs:       1,
			wantRouteBuild: 0,
			wantPluginLoad: 0,
		},
		{
			name:  "expires_during_batch1_precedes_unpublished_group",
			model: "gpt-5",
			mutateBefore: func(db *contFakeDB) {
				g := db.groups["tnt_1|mrg_1"]
				g.status = domain.RouteGroupDisabled
				db.groups["tnt_1|mrg_1"] = g
			},
			advanceOnBatch: 1,
			advanceBy:      time.Hour,
			wantRTTs:       1,
			wantRouteBuild: 0,
			wantPluginLoad: 0,
		},
		{
			name:           "expires_during_batch1_precedes_model_mismatch",
			model:          "gpt-other",
			advanceOnBatch: 1,
			advanceBy:      time.Hour,
			wantRTTs:       1,
			wantRouteBuild: 0,
			wantPluginLoad: 0,
		},
		{
			name:           "expires_during_batch2_skips_batch3_exact_boundary",
			withPlugins:    true,
			model:          "gpt-5",
			advanceOnBatch: 2,
			advanceBy:      time.Hour,
			wantRTTs:       2,
			wantRouteBuild: 6,
			wantPluginLoad: 0,
		},
		{
			name:           "expires_during_batch2_past_boundary",
			model:          "gpt-5",
			advanceOnBatch: 2,
			advanceBy:      time.Hour + time.Millisecond,
			wantRTTs:       2,
			wantRouteBuild: 6,
			wantPluginLoad: 0,
		},
		{
			name:           "expires_during_batch3_exact_boundary",
			withPlugins:    true,
			model:          "gpt-5",
			advanceOnBatch: 3,
			advanceBy:      time.Hour,
			wantRTTs:       3,
			wantRouteBuild: 7,
			wantPluginLoad: 1,
		},
		{
			name:           "expires_during_batch3_past_boundary_via_service_clock",
			withPlugins:    true,
			model:          "gpt-5",
			advanceOnBatch: 3,
			advanceBy:      time.Hour + time.Second,
			useServiceClk:  true,
			wantRTTs:       3,
			wantRouteBuild: 7,
			wantPluginLoad: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newContFakeDB(baseNow)
			if tc.withPlugins {
				configureBenchmarkPluginDB(db)
			}
			if tc.mutateBefore != nil {
				tc.mutateBefore(db)
			}
			clk := clocktest.New(baseNow)
			st := &contBatchStore{
				db: db,
				onBatch: func(batchNum int) {
					if batchNum == tc.advanceOnBatch {
						clk.Advance(tc.advanceBy)
					}
				},
			}
			svc := NewCredentialService(st, nil)
			var nowFn func() time.Time
			if tc.useServiceClk {
				svc.SetClock(clk)
			} else {
				nowFn = clk.Now
			}

			_, err := svc.LookupAndResolveContinuation(context.Background(), caller, tc.model, hash, nowFn)
			if !errors.Is(err, gateway.ErrContinuationNotFound) {
				t.Fatalf("err = %v, want ErrContinuationNotFound", err)
			}
			if got := st.rtts.Load(); got != tc.wantRTTs {
				t.Fatalf("RTTs = %d, want %d", got, tc.wantRTTs)
			}
			if got := db.routeBuildQueries.Load(); got != tc.wantRouteBuild {
				t.Fatalf("routeBuildQueries = %d, want %d", got, tc.wantRouteBuild)
			}
			if got := db.pluginBatchLoads.Load(); got != tc.wantPluginLoad {
				t.Fatalf("pluginBatchLoads = %d, want %d", got, tc.wantPluginLoad)
			}
		})
	}

	t.Run("standalone_lookup_expires_during_batch1", func(t *testing.T) {
		db := newContFakeDB(baseNow)
		clk := clocktest.New(baseNow)
		st := &contBatchStore{
			db: db,
			onBatch: func(batchNum int) {
				if batchNum == 1 {
					clk.Advance(time.Hour)
				}
			},
		}
		svc := NewCredentialService(st, nil)
		svc.SetClock(clk)
		if _, err := svc.LookupContinuation(context.Background(), caller, hash, clk.Now()); !errors.Is(err, gateway.ErrContinuationNotFound) {
			t.Fatalf("LookupContinuation err = %v, want ErrContinuationNotFound", err)
		}
		for i, sc := range st.batchScopes() {
			if !sc.ReadOnly || !sc.RepeatableRead {
				t.Fatalf("batch %d scope = %+v, want ReadOnly=true RepeatableRead=true", i+1, sc)
			}
		}
	})

	t.Run("standalone_lookup_default_clock_rejects_lagging_now", func(t *testing.T) {
		wallNow := time.Now().UTC()
		db := newContFakeDB(wallNow)
		db.bindings[0].expiresAt = wallNow.Add(-5 * time.Second)
		st := &contBatchStore{db: db}
		svc := NewCredentialService(st, nil)
		laggingNow := wallNow.Add(-10 * time.Second)
		if _, err := svc.LookupContinuation(context.Background(), caller, hash, laggingNow); !errors.Is(err, gateway.ErrContinuationNotFound) {
			t.Fatalf("LookupContinuation lagging now err = %v, want ErrContinuationNotFound", err)
		}
		if got := st.rtts.Load(); got != 1 {
			t.Fatalf("RTTs = %d, want 1", got)
		}
	})

	t.Run("standalone_resolve_default_clock_rejects_expired_binding", func(t *testing.T) {
		wallNow := time.Now().UTC()
		db := newContFakeDB(wallNow)
		st := &contBatchStore{db: db}
		svc := NewCredentialService(st, nil)
		up := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1"}
		expiredBinding := gateway.ContinuationBinding{
			ResponseHash: hash, RouteGroupID: "mrg_1", RevisionID: "mrr_v1",
			MemberIndex: 0, ProviderID: "mgw_v1", AccountID: "mga_v1_b",
			ExpiresAt: wallNow.Add(-time.Second),
		}
		if _, err := svc.ResolveContinuationRoute(context.Background(), up, "gpt-5", expiredBinding); !errors.Is(err, gateway.ErrContinuationNotFound) {
			t.Fatalf("ResolveContinuationRoute expired err = %v, want ErrContinuationNotFound", err)
		}
		if got := st.rtts.Load(); got != 0 {
			t.Fatalf("RTTs = %d, want 0", got)
		}
	})

	for _, phase := range []struct {
		name           string
		expireOnBatch  int
		wantRTTs       int64
		wantPluginLoad int64
	}{
		{name: "standalone_resolve_default_clock_expires_during_batch2", expireOnBatch: 2, wantRTTs: 2, wantPluginLoad: 0},
		{name: "standalone_resolve_default_clock_expires_during_batch3", expireOnBatch: 3, wantRTTs: 3, wantPluginLoad: 1},
	} {
		t.Run(phase.name, func(t *testing.T) {
			wallNow := time.Now().UTC()
			db := newContFakeDB(wallNow)
			configureBenchmarkPluginDB(db)
			binding := gateway.ContinuationBinding{
				ResponseHash: hash, RouteGroupID: "mrg_1", RevisionID: "mrr_v1",
				MemberIndex: 0, ProviderID: "mgw_v1", AccountID: "mga_v1_b",
				ExpiresAt: wallNow.Add(40 * time.Millisecond),
			}
			st := &contBatchStore{
				db: db,
				onBatch: func(batchNum int) {
					if batchNum == phase.expireOnBatch {
						time.Sleep(time.Until(binding.ExpiresAt) + 10*time.Millisecond)
					}
				},
			}
			svc := NewCredentialService(st, nil)
			up := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1"}
			if _, err := svc.ResolveContinuationRoute(context.Background(), up, "gpt-5", binding); !errors.Is(err, gateway.ErrContinuationNotFound) {
				t.Fatalf("ResolveContinuationRoute err = %v, want ErrContinuationNotFound", err)
			}
			if got := st.rtts.Load(); got != phase.wantRTTs {
				t.Fatalf("RTTs = %d, want %d", got, phase.wantRTTs)
			}
			if got := db.pluginBatchLoads.Load(); got != phase.wantPluginLoad {
				t.Fatalf("pluginBatchLoads = %d, want %d", got, phase.wantPluginLoad)
			}
		})
	}
}

func TestModelContinuationCrossBatchSnapshotConsistency(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	caller := gateway.ContinuationCaller{
		TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
		CallerKind: domain.LLMCallerInstance, InstanceID: "ins_1",
	}
	up := gateway.Upstream{TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1"}
	hash := domain.ContinuationHash("resp_live_v1")

	cases := []struct {
		name            string
		withPlugins     bool
		mutateBefore    func(db *contFakeDB)
		mutateAfterB1   func(db *contFakeDB)
		model           string
		wantErr         error
		wantPIIOverride string
		wantRTTs        int64
		wantPluginLoads int64
	}{
		{
			name:        "model_mismatch_tightened_between_batch1_and_batch2",
			withPlugins: true,
			mutateBefore: func(db *contFakeDB) {
				db.tenants["tnt_1"] = []byte(`{"continuation_model_mismatch":"ignore","model_gateway_provider_plugins":true}`)
			},
			mutateAfterB1: func(db *contFakeDB) {
				db.mu.Lock()
				db.tenants["tnt_1"] = []byte(`{"continuation_model_mismatch":"reject","model_gateway_provider_plugins":true}`)
				db.mu.Unlock()
			},
			model:           "gpt-other",
			wantErr:         gateway.ErrContinuationModelMismatch,
			wantRTTs:        2,
			wantPluginLoads: 0,
		},
		{
			name:        "group_unpublished_between_batch1_and_batch2",
			withPlugins: true,
			mutateAfterB1: func(db *contFakeDB) {
				db.mu.Lock()
				g := db.groups["tnt_1|mrg_1"]
				g.status = domain.RouteGroupDisabled
				db.groups["tnt_1|mrg_1"] = g
				db.mu.Unlock()
			},
			model:           "gpt-5",
			wantErr:         gateway.ErrContinuationRevoked,
			wantRTTs:        2,
			wantPluginLoads: 0,
		},
		{
			name:        "group_deleted_between_batch1_and_batch2",
			withPlugins: true,
			mutateAfterB1: func(db *contFakeDB) {
				db.mu.Lock()
				delete(db.groups, "tnt_1|mrg_1")
				db.mu.Unlock()
			},
			model:           "gpt-5",
			wantErr:         gateway.ErrContinuationRevoked,
			wantRTTs:        2,
			wantPluginLoads: 0,
		},
		{
			name:        "project_removed_from_group_between_batch1_and_batch2",
			withPlugins: true,
			mutateAfterB1: func(db *contFakeDB) {
				db.mu.Lock()
				g := db.groups["tnt_1|mrg_1"]
				g.allowedProjectIDs = []string{"prj_other"}
				db.groups["tnt_1|mrg_1"] = g
				db.mu.Unlock()
			},
			model:           "gpt-5",
			wantErr:         gateway.ErrContinuationRevoked,
			wantRTTs:        2,
			wantPluginLoads: 0,
		},
		{
			name: "pii_override_updated_between_batch1_and_batch2_uses_batch2",
			mutateAfterB1: func(db *contFakeDB) {
				db.mu.Lock()
				g := db.groups["tnt_1|mrg_1"]
				g.piiMaskingOverride = domain.RoutePIIForceOn
				db.groups["tnt_1|mrg_1"] = g
				db.mu.Unlock()
			},
			model:           "gpt-5",
			wantPIIOverride: domain.RoutePIIForceOn,
			wantRTTs:        2,
			wantPluginLoads: 0,
		},
		{
			name:        "pii_override_updated_with_plugins_keeps_3rtts_and_repeatable_read",
			withPlugins: true,
			mutateAfterB1: func(db *contFakeDB) {
				db.mu.Lock()
				g := db.groups["tnt_1|mrg_1"]
				g.piiMaskingOverride = domain.RoutePIIForceOn
				db.groups["tnt_1|mrg_1"] = g
				db.mu.Unlock()
			},
			model:           "gpt-5",
			wantPIIOverride: domain.RoutePIIForceOn,
			wantRTTs:        3,
			wantPluginLoads: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newContFakeDB(now)
			if tc.withPlugins {
				configureBenchmarkPluginDB(db)
			}
			if tc.mutateBefore != nil {
				tc.mutateBefore(db)
			}
			st := &contBatchStore{
				db: db,
				onBatch: func(batchNum int) {
					if batchNum == 1 && tc.mutateAfterB1 != nil {
						tc.mutateAfterB1(db)
					}
				},
			}
			svc := NewCredentialService(st, nil)
			rt, err := svc.LookupAndResolveContinuation(context.Background(), caller, tc.model, hash, func() time.Time { return now })
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				if rt.PIIMaskingOverride != tc.wantPIIOverride {
					t.Fatalf("PIIMaskingOverride = %q, want %q", rt.PIIMaskingOverride, tc.wantPIIOverride)
				}
			}
			if got := st.rtts.Load(); got != tc.wantRTTs {
				t.Fatalf("RTTs = %d, want %d", got, tc.wantRTTs)
			}
			if got := db.pluginBatchLoads.Load(); got != tc.wantPluginLoads {
				t.Fatalf("pluginBatchLoads = %d, want %d", got, tc.wantPluginLoads)
			}
			scopes := st.batchScopes()
			if int64(len(scopes)) != tc.wantRTTs {
				t.Fatalf("recorded batch scopes = %d, want %d", len(scopes), tc.wantRTTs)
			}
			for i, sc := range scopes {
				if !sc.ReadOnly || !sc.RepeatableRead {
					t.Fatalf("batch %d scope = %+v, want ReadOnly=true RepeatableRead=true", i+1, sc)
				}
			}
		})
	}

	t.Run("standalone_resolve_fails_closed_when_mismatch_tightened_between_batches", func(t *testing.T) {
		db := newContFakeDB(now)
		db.tenants["tnt_1"] = []byte(`{"continuation_model_mismatch":"ignore"}`)
		st := &contBatchStore{
			db: db,
			onBatch: func(batchNum int) {
				if batchNum == 1 {
					db.mu.Lock()
					db.tenants["tnt_1"] = []byte(`{"continuation_model_mismatch":"reject"}`)
					db.mu.Unlock()
				}
			},
		}
		svc := NewCredentialService(st, nil)
		svc.SetClock(clocktest.New(now))
		b := gateway.ContinuationBinding{
			ResponseHash: hash, RouteGroupID: "mrg_1", RevisionID: "mrr_v1",
			MemberIndex: 0, ProviderID: "mgw_v1", AccountID: "mga_v1_b",
			ExpiresAt: now.Add(time.Hour),
		}
		if _, err := svc.ResolveContinuationRoute(context.Background(), up, "gpt-other", b); !errors.Is(err, gateway.ErrContinuationModelMismatch) {
			t.Fatalf("ResolveContinuationRoute err = %v, want ErrContinuationModelMismatch", err)
		}
		if got := st.rtts.Load(); got != 2 {
			t.Fatalf("RTTs = %d, want 2", got)
		}
		for i, sc := range st.batchScopes() {
			if !sc.ReadOnly || !sc.RepeatableRead {
				t.Fatalf("batch %d scope = %+v, want ReadOnly=true RepeatableRead=true", i+1, sc)
			}
		}
	})
}

func legacyContinuationLookupAndResolve(
	ctx context.Context,
	svc *CredentialService,
	c gateway.ContinuationCaller,
	model, responseHash string,
	now time.Time,
) (gateway.ModelRoute, error) {
	callerID, ok := continuationCallerID(c)
	if !ok || len(responseHash) != 64 {
		return gateway.ModelRoute{}, gateway.ErrContinuationNotFound
	}
	var bindRow sqlc.GetModelContinuationBindingRow
	err := svc.store.WithScope(ctx, store.Scope{TenantID: c.TenantID}, func(q *sqlc.Queries) error {
		var err error
		bindRow, err = q.GetModelContinuationBinding(ctx, sqlc.GetModelContinuationBindingParams{
			TenantID: c.TenantID, ResponseHash: responseHash, ProjectID: c.ProjectID, UserID: c.UserID, CallerKind: c.CallerKind,
			CallerID: callerID, Now: ts(now.UTC()),
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.ModelRoute{}, gateway.ErrContinuationNotFound
	}
	if err != nil {
		return gateway.ModelRoute{}, err
	}
	b := gateway.ContinuationBinding{
		ResponseHash: responseHash, RouteGroupID: bindRow.RouteGroupID, RevisionID: bindRow.RevisionID,
		MemberIndex: int(bindRow.MemberIndex), ProviderID: bindRow.ProviderID, AccountID: bindRow.AccountID,
		ExpiresAt: bindRow.ExpiresAt.Time.UTC(),
	}
	caller := gateway.Upstream{TenantID: c.TenantID, ProjectID: c.ProjectID, UserID: c.UserID}
	var out gateway.ModelRoute
	err = svc.store.WithScopeTx(ctx, store.Scope{TenantID: caller.TenantID, ReadOnly: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		g, err := q.GetModelRouteGroup(ctx, sqlc.GetModelRouteGroupParams{TenantID: caller.TenantID, ID: b.RouteGroupID})
		if errors.Is(err, pgx.ErrNoRows) {
			return gateway.ErrContinuationRevoked
		}
		if err != nil {
			return err
		}
		if g.Status != domain.RouteGroupPublished || !domain.ProjectAllowed(g.AllowedProjectIds, caller.ProjectID) {
			return gateway.ErrContinuationRevoked
		}
		if g.ModelSlug != model {
			policy, err := loadSecurityPolicy(ctx, q, caller.TenantID)
			if err != nil {
				return err
			}
			if !policy.IgnoreContinuationModelMismatch() {
				return gateway.ErrContinuationModelMismatch
			}
		}
		rev, err := q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{TenantID: caller.TenantID, RouteGroupID: g.ID, ID: b.RevisionID})
		if errors.Is(err, pgx.ErrNoRows) {
			return gateway.ErrContinuationRevoked
		}
		if err != nil {
			return err
		}
		rt, err := svc.buildModelRoute(ctx, q, tx, caller, g.ID, g.ModelSlug, rev.ID, rev.StrategySnapshot, rev.MembersSnapshot)
		if err != nil {
			return err
		}
		rt.PIIMaskingOverride = domain.NormalizeRoutePIIOverride(g.PiiMaskingOverride)
		member, ok := boundMember(rt, b)
		if !ok {
			return gateway.ErrContinuationRevoked
		}
		out = member
		return nil
	})
	return out, err
}

func configureBenchmarkPluginDB(db *contFakeDB) {
	cfgRaw, _ := json.Marshal(domain.UpstreamCloudConfig{
		PluginID:   "mpp_1",
		PluginSpec: "@magpie-community/custom-openai",
	})
	db.providers[0].UpstreamProvider = domain.UpstreamMagpiePlugin
	db.providers[0].UpstreamBaseUrl = domain.MagpiePluginSentinelBaseURL
	db.providers[0].UpstreamConfig = cfgRaw
	db.settingsRaw = []byte(`{"allow_provider_plugins":true,"provider_plugin_allowed_specs":["@magpie-community/*"]}`)
	db.tenants["tnt_1"] = []byte(`{"model_gateway_provider_plugins":true}`)
	db.tenantPlugins = []sqlc.ModelGatewayProviderPlugin{
		{
			ID:            "mpp_1",
			TenantID:      "tnt_1",
			Spec:          "@magpie-community/custom-openai",
			DefaultApiUrl: "https://plugin-override.example.com/v1",
			Status:        domain.ProviderPluginStatusReady,
		},
	}
}

func BenchmarkContinuationRouteComparison(b *testing.B) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	caller := gateway.ContinuationCaller{
		TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
		CallerKind: domain.LLMCallerInstance, InstanceID: "ins_1",
	}
	hash := domain.ContinuationHash("resp_live_v1")
	ctx := context.Background()

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_Legacy_NoPlugins_9RTTs", func(b *testing.B) {
				db := newContFakeDB(now)
				st := &contBatchStore{db: db, rttDelay: rtt.delay, skipHistory: true}
				svc := NewCredentialService(st, nil)

				b.ResetTimer()
				for range b.N {
					rt, err := legacyContinuationLookupAndResolve(ctx, svc, caller, "gpt-5", hash, now)
					if err != nil || rt.RevisionID != "mrr_v1" {
						b.Fatalf("legacy: rt=%+v err=%v", rt, err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(db.queryCount.Load())/float64(b.N), "queries/op")
			})

			b.Run("After_ReadBatch_NoPlugins_2RTTs", func(b *testing.B) {
				db := newContFakeDB(now)
				st := &contBatchStore{db: db, rttDelay: rtt.delay, skipHistory: true}
				svc := NewCredentialService(st, nil)
				nowFn := func() time.Time { return now }

				b.ResetTimer()
				for range b.N {
					rt, err := svc.LookupAndResolveContinuation(ctx, caller, "gpt-5", hash, nowFn)
					if err != nil || rt.RevisionID != "mrr_v1" {
						b.Fatalf("fast: rt=%+v err=%v", rt, err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(db.queryCount.Load())/float64(b.N), "queries/op")
			})

			b.Run("Before_Legacy_WithPlugins_10RTTs", func(b *testing.B) {
				db := newContFakeDB(now)
				configureBenchmarkPluginDB(db)
				st := &contBatchStore{db: db, rttDelay: rtt.delay, skipHistory: true}
				svc := NewCredentialService(st, nil)

				b.ResetTimer()
				for range b.N {
					rt, err := legacyContinuationLookupAndResolve(ctx, svc, caller, "gpt-5", hash, now)
					if err != nil || rt.RevisionID != "mrr_v1" {
						b.Fatalf("legacy plugins: rt=%+v err=%v", rt, err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(db.queryCount.Load())/float64(b.N), "queries/op")
			})

			b.Run("After_ReadBatch_WithPlugins_3RTTs", func(b *testing.B) {
				db := newContFakeDB(now)
				configureBenchmarkPluginDB(db)
				st := &contBatchStore{db: db, rttDelay: rtt.delay, skipHistory: true}
				svc := NewCredentialService(st, nil)
				nowFn := func() time.Time { return now }

				b.ResetTimer()
				for range b.N {
					rt, err := svc.LookupAndResolveContinuation(ctx, caller, "gpt-5", hash, nowFn)
					if err != nil || rt.RevisionID != "mrr_v1" {
						b.Fatalf("fast plugins: rt=%+v err=%v", rt, err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(db.queryCount.Load())/float64(b.N), "queries/op")
			})
		})
	}
}
