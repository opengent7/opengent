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
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type mvkMineModelsFakeDB struct {
	mu                sync.Mutex
	projects          map[string]sqlc.Project
	roles             map[string]string
	routesByTenant    map[string][]sqlc.ListInstanceModelRoutesRow
	providersByTenant map[string][]sqlc.ListModelRouteProvidersRow
	catalogByTenant   map[string][]sqlc.ListModelRouteCatalogEntriesRow
	accountsByTenant  map[string][]sqlc.ListModelRouteAccountsRow
	policyByTenant    map[string][]byte
	projDefaults      map[string][]byte
	projDefaultsNoRow map[string]bool
	failByQuery       map[string]error
	skipHistory       bool

	queriesExecuted []string
	queries         atomic.Int64
}

func (d *mvkMineModelsFakeDB) recordQuery(name string) {
	d.queries.Add(1)
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.queriesExecuted = append(d.queriesExecuted, name)
	d.mu.Unlock()
}

func (d *mvkMineModelsFakeDB) injectedErr(name string) error {
	if d.failByQuery != nil {
		if err, ok := d.failByQuery[name]; ok {
			return err
		}
	}
	return nil
}

func (d *mvkMineModelsFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected Exec in mvkMineModelsFakeDB")
}

func (d *mvkMineModelsFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "-- name: ListInstanceModelRoutes "):
		d.recordQuery("ListInstanceModelRoutes")
		if err := d.injectedErr("ListInstanceModelRoutes"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		rows := slices.Clone(d.routesByTenant[tenantID])
		return &structRows[sqlc.ListInstanceModelRoutesRow]{rows: rows, idx: -1}, nil

	case strings.Contains(query, "-- name: ListModelRouteProviders "):
		d.recordQuery("ListModelRouteProviders")
		if err := d.injectedErr("ListModelRouteProviders"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		pids := args[1].([]string)
		var rows []sqlc.ListModelRouteProvidersRow
		for _, p := range d.providersByTenant[tenantID] {
			if slices.Contains(pids, p.ID) {
				rows = append(rows, p)
			}
		}
		return &structRows[sqlc.ListModelRouteProvidersRow]{rows: rows, idx: -1}, nil

	case strings.Contains(query, "-- name: ListModelRouteCatalogEntries "):
		d.recordQuery("ListModelRouteCatalogEntries")
		if err := d.injectedErr("ListModelRouteCatalogEntries"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		pids := args[1].([]string)
		var rows []sqlc.ListModelRouteCatalogEntriesRow
		for _, e := range d.catalogByTenant[tenantID] {
			if slices.Contains(pids, e.ProviderID) {
				rows = append(rows, e)
			}
		}
		return &structRows[sqlc.ListModelRouteCatalogEntriesRow]{rows: rows, idx: -1}, nil

	case strings.Contains(query, "-- name: ListModelRouteAccounts "):
		d.recordQuery("ListModelRouteAccounts")
		if err := d.injectedErr("ListModelRouteAccounts"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		pids := args[1].([]string)
		var rows []sqlc.ListModelRouteAccountsRow
		for _, a := range d.accountsByTenant[tenantID] {
			if slices.Contains(pids, a.ProviderID) {
				rows = append(rows, a)
			}
		}
		return &structRows[sqlc.ListModelRouteAccountsRow]{rows: rows, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query in mvkMineModelsFakeDB: %s", sqlcQueryName(query))
	}
}

func (d *mvkMineModelsFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetProjectMemberRole "):
		d.recordQuery("GetProjectMemberRole")
		if err := d.injectedErr("GetProjectMemberRole"); err != nil {
			return funcRow{scan: func(...any) error { return err }}
		}
		key := args[0].(string) + ":" + args[1].(string) + ":" + args[2].(string)
		role, ok := d.roles[key]
		if !ok {
			return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = role
			return nil
		}}

	case strings.Contains(query, "-- name: GetProject "):
		d.recordQuery("GetProject")
		if err := d.injectedErr("GetProject"); err != nil {
			return funcRow{scan: func(...any) error { return err }}
		}
		key := args[0].(string) + ":" + args[1].(string)
		proj, ok := d.projects[key]
		if !ok {
			return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		return funcRow{scan: func(dest ...any) error {
			return scanStructFields(proj, dest...)
		}}

	case strings.Contains(query, "-- name: GetTenantSecurityPolicy "):
		d.recordQuery("GetTenantSecurityPolicy")
		if err := d.injectedErr("GetTenantSecurityPolicy"); err != nil {
			return funcRow{scan: func(...any) error { return err }}
		}
		tenantID := args[0].(string)
		raw, ok := d.policyByTenant[tenantID]
		if !ok {
			return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = slices.Clone(raw)
			return nil
		}}

	case strings.Contains(query, "-- name: GetProjectModelGatewayDefaults "):
		d.recordQuery("GetProjectModelGatewayDefaults")
		if err := d.injectedErr("GetProjectModelGatewayDefaults"); err != nil {
			return funcRow{scan: func(...any) error { return err }}
		}
		key := args[0].(string) + ":" + args[1].(string)
		if d.projDefaultsNoRow[key] {
			return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
		}
		raw, ok := d.projDefaults[key]
		if !ok {
			if proj, exists := d.projects[key]; exists {
				raw = proj.ModelGatewayDefaults
			} else {
				return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
			}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = slices.Clone(raw)
			return nil
		}}

	default:
		return funcRow{scan: func(...any) error {
			return fmt.Errorf("unexpected QueryRow in mvkMineModelsFakeDB: %s", sqlcQueryName(query))
		}}
	}
}

type mvkMineModelsDispatchDBTX struct {
	db      sqlc.DBTX
	onQuery func(sql string) error
}

func (d *mvkMineModelsDispatchDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if d.onQuery != nil {
		if err := d.onQuery(sql); err != nil {
			return pgconn.CommandTag{}, err
		}
	}
	return d.db.Exec(ctx, sql, args...)
}

func (d *mvkMineModelsDispatchDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if d.onQuery != nil {
		if err := d.onQuery(sql); err != nil {
			return nil, err
		}
	}
	return d.db.Query(ctx, sql, args...)
}

func (d *mvkMineModelsDispatchDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if d.onQuery != nil {
		if err := d.onQuery(sql); err != nil {
			return funcRow{scan: func(...any) error { return err }}
		}
	}
	return d.db.QueryRow(ctx, sql, args...)
}

type mvkMineModelsBatchStore struct {
	db                 *mvkMineModelsFakeDB
	rttDelay           time.Duration
	skipHistory        bool
	dispatchErrByQuery map[string]error

	mu                   sync.Mutex
	batchScopes          []store.Scope
	batchStepCounts      []int
	withScopeScopes      []store.Scope
	dispatchedQueryNames []string

	batchCalls        atomic.Int64
	withScopeCalls    atomic.Int64
	readWriteTxs      atomic.Int64
	readOnlyTxs       atomic.Int64
	dispatchedQueries atomic.Int64
	rtts              atomic.Int64
}

func (s *mvkMineModelsBatchStore) chargeRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 && n > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *mvkMineModelsBatchStore) recordTxMode(readOnly bool) {
	if readOnly {
		s.readOnlyTxs.Add(1)
	} else {
		s.readWriteTxs.Add(1)
	}
}

func (s *mvkMineModelsBatchStore) recordDispatched(name string) {
	s.dispatchedQueries.Add(1)
	if s.skipHistory {
		return
	}
	s.mu.Lock()
	s.dispatchedQueryNames = append(s.dispatchedQueryNames, name)
	s.mu.Unlock()
}

func (s *mvkMineModelsBatchStore) dispatchedCount(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, q := range s.dispatchedQueryNames {
		if q == name {
			n++
		}
	}
	return n
}

func (s *mvkMineModelsBatchStore) dispatchCallback() func(sql string) error {
	return func(sql string) error {
		name := sqlcQueryName(sql)
		s.recordDispatched(name)
		s.chargeRTT(1)
		if s.dispatchErrByQuery != nil {
			if err, ok := s.dispatchErrByQuery[name]; ok {
				return err
			}
		}
		return nil
	}
}

func (s *mvkMineModelsBatchStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *mvkMineModelsBatchStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.recordTxMode(scope.ReadOnly)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.chargeRTT(1)
	err := fn(sqlc.New(&mvkMineModelsDispatchDBTX{db: s.db, onQuery: s.dispatchCallback()}))
	s.chargeRTT(1)
	return err
}

func (s *mvkMineModelsBatchStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error { return fn(q, nil) })
}

func (s *mvkMineModelsBatchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *mvkMineModelsBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	s.recordTxMode(true)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}
	return storetest.RunReadBatch(s.db, func(captured []storetest.CapturedQuery) error {
		s.dispatchedQueries.Add(int64(len(captured)))
		if !s.skipHistory {
			s.mu.Lock()
			for _, cq := range captured {
				s.dispatchedQueryNames = append(s.dispatchedQueryNames, sqlcQueryName(cq.SQL))
			}
			s.mu.Unlock()
		}
		s.chargeRTT(1)
		if s.dispatchErrByQuery != nil {
			for _, cq := range captured {
				if err, ok := s.dispatchErrByQuery[sqlcQueryName(cq.SQL)]; ok {
					return err
				}
			}
		}
		return nil
	}, steps...)
}

type mvkMineModelsFallbackStore struct {
	inner *mvkMineModelsBatchStore
}

func (s *mvkMineModelsFallbackStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.inner.WithTx(ctx, fn)
}

func (s *mvkMineModelsFallbackStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	return s.inner.WithScope(ctx, scope, fn)
}

func (s *mvkMineModelsFallbackStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.inner.WithScopeTx(ctx, scope, fn)
}

func (s *mvkMineModelsFallbackStore) Queries() *sqlc.Queries { return s.inner.Queries() }

type mvkMineModelsStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *mvkMineModelsFakeDB) (Store, *mvkMineModelsBatchStore)
}

func mvkMineModelsStoreModes() []mvkMineModelsStoreMode {
	return []mvkMineModelsStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *mvkMineModelsFakeDB) (Store, *mvkMineModelsBatchStore) {
				st := &mvkMineModelsBatchStore{db: db}
				return st, st
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *mvkMineModelsFakeDB) (Store, *mvkMineModelsBatchStore) {
				st := &mvkMineModelsBatchStore{db: db}
				return &mvkMineModelsFallbackStore{inner: st}, st
			},
		},
	}
}

func mvkMineModelsCtx(tenantID, userID, tenantRole string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Slug:       "acme",
		Status:     domain.TenantActive,
		Role:       tenantRole,
		SuperAdmin: superAdmin,
	})
}

func runLegacyListMineModels(ctx context.Context, svc *ModelVirtualKeyService, projectID string) ([]ModelKeyModel, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	tenantID, userID := sc.TenantID, p.UserID
	if projectID == "" {
		return nil, invalidArgument("project_id", errors.New("project_id is required"))
	}
	var out []ModelKeyModel
	err = svc.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, func(q *sqlc.Queries) error {
		role, err := projectRole(ctx, q, tenantID, projectID, userID)
		if err != nil {
			return err
		}
		if err := authz.CanProject(p, role, authz.ProjectRead); err != nil {
			return err
		}
		if role == "" {
			if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: projectID}); err != nil {
				return notFoundOr(err, "project")
			}
		}
		routes, err := listProjectGatewayRoutesForProtocols(ctx, q, tenantID, projectID, virtualKeyGatewayProtocols)
		if err != nil {
			return err
		}
		for _, proto := range virtualKeyGatewayProtocols {
			for _, m := range routes.Models[proto] {
				out = append(out, ModelKeyModel{
					Protocol: proto, Slug: m.Slug, Name: m.Name,
					RouteGroupID: routes.RouteGroupBySlug[m.Slug],
				})
			}
		}
		return nil
	})
	return out, err
}

func mustMarshalRouteMembers(members []domain.RouteMember) []byte {
	b, err := json.Marshal(members)
	if err != nil {
		panic(err)
	}
	return b
}

func sampleMineModelsDB() *mvkMineModelsFakeDB {
	tenantPolicy, _ := json.Marshal(map[string]any{
		"model_gateway_default_models": domain.ModelGatewayDefaultModels{
			ClaudeCode: "claude-sonnet",
			Codex:      "gpt-5",
		},
	})
	proj1Defaults := domain.ModelGatewayDefaultModels{
		ClaudeCode: "claude-opus",
	}.JSON()

	return &mvkMineModelsFakeDB{
		projects: map[string]sqlc.Project{
			"tnt_1:prj_1": {
				ID:                   "prj_1",
				TenantID:             "tnt_1",
				Name:                 "Alpha",
				Slug:                 "alpha",
				Status:               domain.ProjectActive,
				ModelGatewayDefaults: proj1Defaults,
			},
			"tnt_1:prj_empty": {
				ID:       "prj_empty",
				TenantID: "tnt_1",
				Name:     "Empty",
				Slug:     "empty",
				Status:   domain.ProjectActive,
			},
			"tnt_1:prj_nodef": {
				ID:       "prj_nodef",
				TenantID: "tnt_1",
				Name:     "NoDefaults",
				Slug:     "no-defaults",
				Status:   domain.ProjectActive,
			},
			"tnt_1:prj_filtered": {
				ID:       "prj_filtered",
				TenantID: "tnt_1",
				Name:     "FilteredOut",
				Slug:     "filtered-out",
				Status:   domain.ProjectActive,
			},
			"tnt_2:prj_other": {
				ID:       "prj_other",
				TenantID: "tnt_2",
				Name:     "OtherTenant",
				Slug:     "other-tenant",
				Status:   domain.ProjectActive,
			},
		},
		roles: map[string]string{
			"tnt_1:prj_1:usr_tadmin_in_proj":     authz.ProjectAdmin,
			"tnt_1:prj_1:usr_padmin":             authz.ProjectAdmin,
			"tnt_1:prj_1:usr_member":             authz.ProjectMember,
			"tnt_1:prj_1:usr_auditor_in_proj":    authz.ProjectMember,
			"tnt_1:prj_1:usr_weird_role":         "viewer",
			"tnt_1:prj_empty:usr_member":         authz.ProjectMember,
			"tnt_1:prj_nodef:usr_member":         authz.ProjectMember,
			"tnt_1:prj_filtered:usr_member":      authz.ProjectMember,
			"tnt_2:prj_other:usr_member":         authz.ProjectMember,
			"tnt_1:prj_empty:usr_tadmin_in_proj": authz.ProjectAdmin,
		},
		routesByTenant: map[string][]sqlc.ListInstanceModelRoutesRow{
			"tnt_1": {
				{
					RouteGroupID:      "rg_claude_haiku",
					Name:              "Claude Haiku",
					ModelSlug:         "claude-haiku",
					AllowedProjectIds: []string{"prj_1", "prj_nodef"},
					MembersSnapshot: mustMarshalRouteMembers([]domain.RouteMember{
						{ProviderID: "mgp_anth", BackendModel: "claude-haiku-4", Protocol: adapter.GatewayAnthropic},
					}),
				},
				{
					RouteGroupID:      "rg_claude_opus",
					Name:              "Claude Opus",
					ModelSlug:         "claude-opus",
					AllowedProjectIds: []string{"prj_1", "prj_nodef"},
					MembersSnapshot: mustMarshalRouteMembers([]domain.RouteMember{
						{ProviderID: "mgp_anth", BackendModel: "claude-opus-4", Protocol: adapter.GatewayAnthropic},
					}),
				},
				{
					RouteGroupID:      "rg_claude_sonnet",
					Name:              "Claude Sonnet",
					ModelSlug:         "claude-sonnet",
					AllowedProjectIds: []string{"prj_1", "prj_nodef"},
					MembersSnapshot: mustMarshalRouteMembers([]domain.RouteMember{
						{ProviderID: "mgp_anth", BackendModel: "claude-sonnet-4", Protocol: adapter.GatewayAnthropic},
					}),
				},
				{
					RouteGroupID:      "rg_gpt4",
					Name:              "GPT-4.1",
					ModelSlug:         "gpt-4.1",
					AllowedProjectIds: []string{"prj_1", "prj_nodef"},
					MembersSnapshot: mustMarshalRouteMembers([]domain.RouteMember{
						{ProviderID: "mgp_oai", BackendModel: "gpt-4.1", Protocol: adapter.GatewayResponses},
					}),
				},
				{
					RouteGroupID:      "rg_gpt5",
					Name:              "GPT-5",
					ModelSlug:         "gpt-5",
					AllowedProjectIds: []string{"prj_1", "prj_nodef"},
					MembersSnapshot: mustMarshalRouteMembers([]domain.RouteMember{
						{ProviderID: "mgp_oai", BackendModel: "gpt-5", Protocol: adapter.GatewayResponses},
					}),
				},
				{
					RouteGroupID:      "rg_gemini",
					Name:              "Gemini 2.5 Pro",
					ModelSlug:         "gemini-2.5-pro",
					AllowedProjectIds: []string{"prj_1", "prj_nodef"},
					MembersSnapshot: mustMarshalRouteMembers([]domain.RouteMember{
						{ProviderID: "mgp_gem", BackendModel: "gemini-2.5-pro", Protocol: domain.GatewayProtocolGemini},
					}),
				},
				{
					RouteGroupID:      "rg_filtered_only",
					Name:              "Inactive Provider Model",
					ModelSlug:         "inactive-model",
					AllowedProjectIds: []string{"prj_filtered"},
					MembersSnapshot: mustMarshalRouteMembers([]domain.RouteMember{
						{ProviderID: "mgp_disabled", BackendModel: "disabled-1", Protocol: adapter.GatewayAnthropic},
					}),
				},
			},
		},
		providersByTenant: map[string][]sqlc.ListModelRouteProvidersRow{
			"tnt_1": {
				{
					ID:               "mgp_anth",
					Name:             "Anthropic",
					PluginKey:        domain.GatewayPluginOpenGent,
					ProviderKind:     domain.GatewayKindNative,
					UpstreamProvider: "anthropic",
					Status:           domain.GatewayStatusActive,
					AnthropicBaseUrl: "https://api.anthropic.example/v1",
				},
				{
					ID:               "mgp_oai",
					Name:             "OpenAI",
					PluginKey:        domain.GatewayPluginOpenGent,
					ProviderKind:     domain.GatewayKindNative,
					UpstreamProvider: "openai",
					Status:           domain.GatewayStatusActive,
					ResponsesBaseUrl: "https://api.openai.example/v1",
					ChatBaseUrl:      "https://api.openai.example/v1",
				},
				{
					ID:               "mgp_gem",
					Name:             "Gemini",
					ProviderKind:     domain.GatewayKindExternal,
					Status:           domain.GatewayStatusActive,
					InferenceBaseUrl: "https://generativelanguage.example/v1beta",
				},
				{
					ID:               "mgp_disabled",
					Name:             "Disabled",
					PluginKey:        domain.GatewayPluginOpenGent,
					ProviderKind:     domain.GatewayKindNative,
					UpstreamProvider: "anthropic",
					Status:           domain.GatewayStatusDisabled,
					AnthropicBaseUrl: "https://disabled.example/v1",
				},
			},
		},
		catalogByTenant: map[string][]sqlc.ListModelRouteCatalogEntriesRow{
			"tnt_1": {
				{ID: "cat_1", ProviderID: "mgp_anth", BackendModel: "claude-haiku-4", Protocols: []string{adapter.GatewayAnthropic}},
				{ID: "cat_2", ProviderID: "mgp_anth", BackendModel: "claude-opus-4", Protocols: []string{adapter.GatewayAnthropic}},
				{ID: "cat_3", ProviderID: "mgp_anth", BackendModel: "claude-sonnet-4", Protocols: []string{adapter.GatewayAnthropic}},
				{ID: "cat_4", ProviderID: "mgp_oai", BackendModel: "gpt-4.1", Protocols: []string{adapter.GatewayResponses}},
				{ID: "cat_5", ProviderID: "mgp_oai", BackendModel: "gpt-5", Protocols: []string{adapter.GatewayResponses}},
				{ID: "cat_6", ProviderID: "mgp_gem", BackendModel: "gemini-2.5-pro", Protocols: []string{domain.GatewayProtocolGemini}},
				{ID: "cat_7", ProviderID: "mgp_disabled", BackendModel: "disabled-1", Protocols: []string{adapter.GatewayAnthropic}},
			},
		},
		accountsByTenant: map[string][]sqlc.ListModelRouteAccountsRow{
			"tnt_1": {
				{ID: "acc_1", ProviderID: "mgp_anth", AuthKind: "api_key"},
				{ID: "acc_2", ProviderID: "mgp_oai", AuthKind: "api_key"},
			},
		},
		policyByTenant: map[string][]byte{
			"tnt_1": tenantPolicy,
		},
		projDefaults:      map[string][]byte{},
		projDefaultsNoRow: map[string]bool{},
	}
}

func TestModelVirtualKeyListMineModelsBatchParity(t *testing.T) {
	t.Parallel()

	t.Run("validation_and_auth_reject_before_db", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name      string
			ctx       context.Context
			projectID string
			wantCode  errs.Code
		}{
			{
				name:      "empty_project_id",
				ctx:       mvkMineModelsCtx("tnt_1", "usr_member", authz.Member, false),
				projectID: "",
				wantCode:  errs.CodeInvalidArgument,
			},
			{
				name:      "missing_identity",
				ctx:       context.Background(),
				projectID: "prj_1",
				wantCode:  errs.CodeInternal,
			},
			{
				name: "missing_tenant_scope",
				ctx: auth.WithIdentity(context.Background(), auth.Identity{
					UserID: "usr_member",
				}),
				projectID: "prj_1",
				wantCode:  errs.CodeInternal,
			},
			{
				name:      "outsider_empty_tenant_role",
				ctx:       mvkMineModelsCtx("tnt_1", "usr_outside", "", false),
				projectID: "prj_1",
				wantCode:  errs.CodeNotFound,
			},
			{
				name:      "unknown_tenant_role",
				ctx:       mvkMineModelsCtx("tnt_1", "usr_weird", "guest", false),
				projectID: "prj_1",
				wantCode:  errs.CodePermissionDenied,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				legacyDB := sampleMineModelsDB()
				legacySt := &mvkMineModelsBatchStore{db: legacyDB}
				legacyOut, legacyErr := runLegacyListMineModels(tc.ctx, NewModelVirtualKeyService(legacySt, nil, nil, true, "https://gw.example"), tc.projectID)
				require.Error(t, legacyErr)
				require.Nil(t, legacyOut)
				require.Equal(t, tc.wantCode, errs.From(legacyErr).Code)
				require.Equal(t, int64(0), legacySt.dispatchedQueries.Load())

				for _, mode := range mvkMineModelsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleMineModelsDB()
						st, baseSt := mode.make(db)
						svc := NewModelVirtualKeyService(st, nil, nil, true, "https://gw.example")
						out, err := svc.ListMineModels(tc.ctx, tc.projectID)
						require.Error(t, err)
						require.Nil(t, out)
						require.Equal(t, legacyErr.Error(), err.Error())
						require.Equal(t, tc.wantCode, errs.From(err).Code)
						require.Equal(t, int64(0), baseSt.dispatchedQueries.Load())
						require.Equal(t, int64(0), baseSt.rtts.Load())
						require.Equal(t, int64(0), baseSt.readWriteTxs.Load())
					})
				}
			})
		}
	})

	t.Run("role_and_route_matrix_parity", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name             string
			userID           string
			tenantRole       string
			superAdmin       bool
			projectID        string
			mutateDB         func(*mvkMineModelsFakeDB)
			wantCode         errs.Code
			wantFirstAnth    string
			wantFirstResp    string
			wantCount        int
			wantBatchRTTs    int64
			wantBatchQueries int64
			wantBatchSteps   []int
			wantRepeatables  []bool
			forbidQueries    []string
		}{
			{
				name:             "super_admin_populated_with_project_defaults",
				userID:           "usr_super",
				tenantRole:       "",
				superAdmin:       true,
				projectID:        "prj_1",
				wantFirstAnth:    "claude-opus",
				wantFirstResp:    "gpt-5",
				wantCount:        8,
				wantBatchRTTs:    4,
				wantBatchQueries: 7,
				wantBatchSteps:   []int{1, 1, 3, 2},
				wantRepeatables:  []bool{false, false, true, true},
				forbidQueries:    []string{"GetProjectMemberRole"},
			},
			{
				name:             "tenant_admin_without_project_role_populated",
				userID:           "usr_tadmin",
				tenantRole:       authz.TenantAdmin,
				projectID:        "prj_1",
				wantFirstAnth:    "claude-opus",
				wantFirstResp:    "gpt-5",
				wantCount:        8,
				wantBatchRTTs:    4,
				wantBatchQueries: 7,
				wantBatchSteps:   []int{1, 1, 3, 2},
				wantRepeatables:  []bool{false, false, true, true},
				forbidQueries:    []string{"GetProjectMemberRole"},
			},
			{
				name:             "tenant_admin_with_project_role_populated",
				userID:           "usr_tadmin_in_proj",
				tenantRole:       authz.TenantAdmin,
				projectID:        "prj_1",
				wantFirstAnth:    "claude-opus",
				wantFirstResp:    "gpt-5",
				wantCount:        8,
				wantBatchRTTs:    4,
				wantBatchQueries: 7,
				wantBatchSteps:   []int{1, 1, 3, 2},
				wantRepeatables:  []bool{false, false, true, true},
				forbidQueries:    []string{"GetProjectMemberRole"},
			},
			{
				name:             "project_admin_populated",
				userID:           "usr_padmin",
				tenantRole:       authz.Member,
				projectID:        "prj_1",
				wantFirstAnth:    "claude-opus",
				wantFirstResp:    "gpt-5",
				wantCount:        8,
				wantBatchRTTs:    4,
				wantBatchQueries: 7,
				wantBatchSteps:   []int{1, 1, 3, 2},
				wantRepeatables:  []bool{false, false, true, true},
				forbidQueries:    []string{"GetProject"},
			},
			{
				name:             "project_member_populated",
				userID:           "usr_member",
				tenantRole:       authz.Member,
				projectID:        "prj_1",
				wantFirstAnth:    "claude-opus",
				wantFirstResp:    "gpt-5",
				wantCount:        8,
				wantBatchRTTs:    4,
				wantBatchQueries: 7,
				wantBatchSteps:   []int{1, 1, 3, 2},
				wantRepeatables:  []bool{false, false, true, true},
				forbidQueries:    []string{"GetProject"},
			},
			{
				name:             "auditor_with_project_role_populated",
				userID:           "usr_auditor_in_proj",
				tenantRole:       authz.Auditor,
				projectID:        "prj_1",
				wantFirstAnth:    "claude-opus",
				wantFirstResp:    "gpt-5",
				wantCount:        8,
				wantBatchRTTs:    4,
				wantBatchQueries: 7,
				wantBatchSteps:   []int{1, 1, 3, 2},
				wantRepeatables:  []bool{false, false, true, true},
				forbidQueries:    []string{"GetProject"},
			},
			{
				name:             "populated_without_project_defaults_uses_tenant_defaults",
				userID:           "usr_member",
				tenantRole:       authz.Member,
				projectID:        "prj_nodef",
				wantFirstAnth:    "claude-sonnet",
				wantFirstResp:    "gpt-5",
				wantCount:        8,
				wantBatchRTTs:    4,
				wantBatchQueries: 7,
				wantBatchSteps:   []int{1, 1, 3, 2},
				wantRepeatables:  []bool{false, false, true, true},
			},
			{
				name:       "populated_with_err_no_rows_on_project_defaults",
				userID:     "usr_member",
				tenantRole: authz.Member,
				projectID:  "prj_1",
				mutateDB: func(db *mvkMineModelsFakeDB) {
					db.projDefaultsNoRow["tnt_1:prj_1"] = true
				},
				wantFirstAnth:    "claude-sonnet",
				wantFirstResp:    "gpt-5",
				wantCount:        8,
				wantBatchRTTs:    4,
				wantBatchQueries: 7,
				wantBatchSteps:   []int{1, 1, 3, 2},
				wantRepeatables:  []bool{false, false, true, true},
			},
			{
				name:       "populated_with_malformed_policy_and_project_defaults_ignored",
				userID:     "usr_member",
				tenantRole: authz.Member,
				projectID:  "prj_1",
				mutateDB: func(db *mvkMineModelsFakeDB) {
					db.policyByTenant["tnt_1"] = []byte("{not-json")
					db.projDefaults["tnt_1:prj_1"] = []byte("{not-json")
				},
				wantFirstAnth:    "claude-haiku",
				wantFirstResp:    "claude-haiku",
				wantCount:        8,
				wantBatchRTTs:    4,
				wantBatchQueries: 7,
				wantBatchSteps:   []int{1, 1, 3, 2},
				wantRepeatables:  []bool{false, false, true, true},
			},
			{
				name:             "empty_routes_member_2rtt_zero_detail_or_defaults_queries",
				userID:           "usr_member",
				tenantRole:       authz.Member,
				projectID:        "prj_empty",
				wantCount:        0,
				wantBatchRTTs:    2,
				wantBatchQueries: 2,
				wantBatchSteps:   []int{1, 1},
				wantRepeatables:  []bool{false, false},
				forbidQueries: []string{
					"GetProject",
					"ListModelRouteProviders",
					"ListModelRouteCatalogEntries",
					"ListModelRouteAccounts",
					"GetTenantSecurityPolicy",
					"GetProjectModelGatewayDefaults",
				},
			},
			{
				name:             "empty_routes_admin_2rtt_zero_detail_or_defaults_queries",
				userID:           "usr_tadmin",
				tenantRole:       authz.TenantAdmin,
				projectID:        "prj_empty",
				wantCount:        0,
				wantBatchRTTs:    2,
				wantBatchQueries: 2,
				wantBatchSteps:   []int{1, 1},
				wantRepeatables:  []bool{false, false},
				forbidQueries: []string{
					"GetProjectMemberRole",
					"ListModelRouteProviders",
					"ListModelRouteCatalogEntries",
					"ListModelRouteAccounts",
					"GetTenantSecurityPolicy",
					"GetProjectModelGatewayDefaults",
				},
			},
			{
				name:             "providers_filtered_to_zero_models_skips_stage4_defaults",
				userID:           "usr_member",
				tenantRole:       authz.Member,
				projectID:        "prj_filtered",
				wantCount:        0,
				wantBatchRTTs:    3,
				wantBatchQueries: 5,
				wantBatchSteps:   []int{1, 1, 3},
				wantRepeatables:  []bool{false, false, true},
				forbidQueries: []string{
					"GetProject",
					"GetTenantSecurityPolicy",
					"GetProjectModelGatewayDefaults",
				},
			},
			{
				name:             "non_member_returns_not_found_zero_route_queries",
				userID:           "usr_non_member",
				tenantRole:       authz.Member,
				projectID:        "prj_1",
				wantCode:         errs.CodeNotFound,
				wantBatchRTTs:    1,
				wantBatchQueries: 1,
				wantBatchSteps:   []int{1},
				wantRepeatables:  []bool{false},
				forbidQueries: []string{
					"GetProject",
					"ListInstanceModelRoutes",
					"ListModelRouteProviders",
					"ListModelRouteCatalogEntries",
					"ListModelRouteAccounts",
					"GetTenantSecurityPolicy",
					"GetProjectModelGatewayDefaults",
				},
			},
			{
				name:             "auditor_non_member_returns_not_found_zero_route_queries",
				userID:           "usr_auditor_non_member",
				tenantRole:       authz.Auditor,
				projectID:        "prj_1",
				wantCode:         errs.CodeNotFound,
				wantBatchRTTs:    1,
				wantBatchQueries: 1,
				wantBatchSteps:   []int{1},
				wantRepeatables:  []bool{false},
				forbidQueries: []string{
					"GetProject",
					"ListInstanceModelRoutes",
					"ListModelRouteProviders",
					"ListModelRouteCatalogEntries",
					"ListModelRouteAccounts",
					"GetTenantSecurityPolicy",
					"GetProjectModelGatewayDefaults",
				},
			},
			{
				name:             "unknown_project_role_returns_permission_denied_zero_route_queries",
				userID:           "usr_weird_role",
				tenantRole:       authz.Member,
				projectID:        "prj_1",
				wantCode:         errs.CodePermissionDenied,
				wantBatchRTTs:    1,
				wantBatchQueries: 1,
				wantBatchSteps:   []int{1},
				wantRepeatables:  []bool{false},
				forbidQueries: []string{
					"GetProject",
					"ListInstanceModelRoutes",
					"ListModelRouteProviders",
					"ListModelRouteCatalogEntries",
					"ListModelRouteAccounts",
					"GetTenantSecurityPolicy",
					"GetProjectModelGatewayDefaults",
				},
			},
			{
				name:             "missing_project_tenant_admin_returns_not_found_zero_route_queries",
				userID:           "usr_tadmin",
				tenantRole:       authz.TenantAdmin,
				projectID:        "prj_missing",
				wantCode:         errs.CodeNotFound,
				wantBatchRTTs:    1,
				wantBatchQueries: 1,
				wantBatchSteps:   []int{1},
				wantRepeatables:  []bool{false},
				forbidQueries: []string{
					"GetProjectMemberRole",
					"ListInstanceModelRoutes",
					"ListModelRouteProviders",
					"ListModelRouteCatalogEntries",
					"ListModelRouteAccounts",
					"GetTenantSecurityPolicy",
					"GetProjectModelGatewayDefaults",
				},
			},
			{
				name:             "cross_tenant_project_super_admin_returns_not_found_zero_route_queries",
				userID:           "usr_super",
				tenantRole:       "",
				superAdmin:       true,
				projectID:        "prj_other",
				wantCode:         errs.CodeNotFound,
				wantBatchRTTs:    1,
				wantBatchQueries: 1,
				wantBatchSteps:   []int{1},
				wantRepeatables:  []bool{false},
				forbidQueries: []string{
					"GetProjectMemberRole",
					"ListInstanceModelRoutes",
					"ListModelRouteProviders",
					"ListModelRouteCatalogEntries",
					"ListModelRouteAccounts",
					"GetTenantSecurityPolicy",
					"GetProjectModelGatewayDefaults",
				},
			},
			{
				name:             "cross_tenant_project_member_returns_not_found_zero_route_queries",
				userID:           "usr_member",
				tenantRole:       authz.Member,
				projectID:        "prj_other",
				wantCode:         errs.CodeNotFound,
				wantBatchRTTs:    1,
				wantBatchQueries: 1,
				wantBatchSteps:   []int{1},
				wantRepeatables:  []bool{false},
				forbidQueries: []string{
					"GetProject",
					"ListInstanceModelRoutes",
					"ListModelRouteProviders",
					"ListModelRouteCatalogEntries",
					"ListModelRouteAccounts",
					"GetTenantSecurityPolicy",
					"GetProjectModelGatewayDefaults",
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := mvkMineModelsCtx("tnt_1", tc.userID, tc.tenantRole, tc.superAdmin)

				legacyDB := sampleMineModelsDB()
				if tc.mutateDB != nil {
					tc.mutateDB(legacyDB)
				}
				legacySt := &mvkMineModelsBatchStore{db: legacyDB}
				legacyOut, legacyErr := runLegacyListMineModels(ctx, NewModelVirtualKeyService(legacySt, nil, nil, true, "https://gw.example"), tc.projectID)
				if tc.wantCode != "" {
					require.Error(t, legacyErr)
					require.Equal(t, tc.wantCode, errs.From(legacyErr).Code)
					require.Nil(t, legacyOut)
				} else {
					require.NoError(t, legacyErr)
					if tc.wantCount == 0 {
						require.Empty(t, legacyOut)
					} else {
						require.GreaterOrEqual(t, len(legacyOut), tc.wantCount)
					}
				}

				for _, mode := range mvkMineModelsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleMineModelsDB()
						if tc.mutateDB != nil {
							tc.mutateDB(db)
						}
						st, baseSt := mode.make(db)
						svc := NewModelVirtualKeyService(st, nil, nil, true, "https://gw.example")

						gotOut, gotErr := svc.ListMineModels(ctx, tc.projectID)
						require.Equal(t, int64(0), baseSt.readWriteTxs.Load())
						for _, fq := range tc.forbidQueries {
							require.Equal(t, 0, baseSt.dispatchedCount(fq), "query %s must not be dispatched", fq)
						}

						if tc.wantCode != "" {
							require.Error(t, gotErr)
							require.Nil(t, gotOut)
							require.Equal(t, tc.wantCode, errs.From(gotErr).Code)
							require.Equal(t, legacyErr.Error(), gotErr.Error())
						} else {
							require.NoError(t, gotErr)
							require.Equal(t, legacyOut, gotOut)
							if tc.wantCount == 0 {
								require.Nil(t, gotOut)
							}
							if tc.wantFirstAnth != "" {
								var firstAnth string
								for _, m := range gotOut {
									if m.Protocol == adapter.GatewayAnthropic {
										firstAnth = m.Slug
										break
									}
								}
								require.Equal(t, tc.wantFirstAnth, firstAnth)
							}
							if tc.wantFirstResp != "" {
								var firstResp string
								for _, m := range gotOut {
									if m.Protocol == adapter.GatewayResponses {
										firstResp = m.Slug
										break
									}
								}
								require.Equal(t, tc.wantFirstResp, firstResp)
							}
						}

						if mode.usesBatch {
							require.Equal(t, tc.wantBatchRTTs, baseSt.rtts.Load())
							require.Equal(t, tc.wantBatchQueries, baseSt.dispatchedQueries.Load())
							require.Equal(t, tc.wantBatchSteps, baseSt.batchStepCounts)
							require.Len(t, baseSt.batchScopes, len(tc.wantRepeatables))
							for i, sc := range baseSt.batchScopes {
								require.Equal(t, "tnt_1", sc.TenantID)
								require.Equal(t, tc.userID, sc.UserID)
								require.True(t, sc.ReadOnly)
								require.Equal(t, tc.wantRepeatables[i], sc.RepeatableRead, "stage %d RepeatableRead mismatch", i+1)
							}
						}
					})
				}
			})
		}
	})

	t.Run("db_and_decode_error_parity_and_stage_short_circuit", func(t *testing.T) {
		t.Parallel()
		roleErr := errors.New("boom: role query")
		projErr := errors.New("boom: project query")
		routesErr := errors.New("boom: routes query")
		provErr := errors.New("boom: providers query")
		catErr := errors.New("boom: catalog query")
		acctErr := errors.New("boom: accounts query")
		polErr := errors.New("boom: policy query")
		defErr := errors.New("boom: defaults query")

		cases := []struct {
			name          string
			userID        string
			tenantRole    string
			projectID     string
			failByQuery   map[string]error
			mutateDB      func(*mvkMineModelsFakeDB)
			wantErr       error
			wantErrSubstr string
			wantBatchRTTs int64
			forbidQueries []string
		}{
			{
				name:          "stage1_member_role_db_error",
				userID:        "usr_member",
				tenantRole:    authz.Member,
				projectID:     "prj_1",
				failByQuery:   map[string]error{"GetProjectMemberRole": roleErr},
				wantErr:       roleErr,
				wantBatchRTTs: 1,
				forbidQueries: []string{"ListInstanceModelRoutes", "ListModelRouteProviders", "GetTenantSecurityPolicy", "GetProjectModelGatewayDefaults"},
			},
			{
				name:          "stage1_admin_get_project_db_error",
				userID:        "usr_tadmin",
				tenantRole:    authz.TenantAdmin,
				projectID:     "prj_1",
				failByQuery:   map[string]error{"GetProject": projErr},
				wantErr:       projErr,
				wantBatchRTTs: 1,
				forbidQueries: []string{"ListInstanceModelRoutes", "ListModelRouteProviders", "GetTenantSecurityPolicy", "GetProjectModelGatewayDefaults"},
			},
			{
				name:          "stage2_routes_db_error",
				userID:        "usr_member",
				tenantRole:    authz.Member,
				projectID:     "prj_1",
				failByQuery:   map[string]error{"ListInstanceModelRoutes": routesErr},
				wantErr:       routesErr,
				wantBatchRTTs: 2,
				forbidQueries: []string{"ListModelRouteProviders", "ListModelRouteCatalogEntries", "ListModelRouteAccounts", "GetTenantSecurityPolicy", "GetProjectModelGatewayDefaults"},
			},
			{
				name:       "stage2_invalid_members_snapshot_json",
				userID:     "usr_member",
				tenantRole: authz.Member,
				projectID:  "prj_1",
				mutateDB: func(db *mvkMineModelsFakeDB) {
					db.routesByTenant["tnt_1"][0].MembersSnapshot = []byte("{bad-json")
				},
				wantErrSubstr: "decode members of route group rg_claude_haiku",
				wantBatchRTTs: 2,
				forbidQueries: []string{"ListModelRouteProviders", "ListModelRouteCatalogEntries", "ListModelRouteAccounts", "GetTenantSecurityPolicy", "GetProjectModelGatewayDefaults"},
			},
			{
				name:          "stage3_providers_error_precedes_catalog_and_accounts",
				userID:        "usr_member",
				tenantRole:    authz.Member,
				projectID:     "prj_1",
				failByQuery:   map[string]error{"ListModelRouteProviders": provErr, "ListModelRouteCatalogEntries": catErr, "ListModelRouteAccounts": acctErr},
				wantErr:       provErr,
				wantBatchRTTs: 3,
				forbidQueries: []string{"GetTenantSecurityPolicy", "GetProjectModelGatewayDefaults"},
			},
			{
				name:          "stage3_catalog_error_precedes_accounts",
				userID:        "usr_member",
				tenantRole:    authz.Member,
				projectID:     "prj_1",
				failByQuery:   map[string]error{"ListModelRouteCatalogEntries": catErr, "ListModelRouteAccounts": acctErr},
				wantErr:       catErr,
				wantBatchRTTs: 3,
				forbidQueries: []string{"GetTenantSecurityPolicy", "GetProjectModelGatewayDefaults"},
			},
			{
				name:          "stage3_accounts_error",
				userID:        "usr_member",
				tenantRole:    authz.Member,
				projectID:     "prj_1",
				failByQuery:   map[string]error{"ListModelRouteAccounts": acctErr},
				wantErr:       acctErr,
				wantBatchRTTs: 3,
				forbidQueries: []string{"GetTenantSecurityPolicy", "GetProjectModelGatewayDefaults"},
			},
			{
				name:          "stage4_policy_error_precedes_project_defaults",
				userID:        "usr_member",
				tenantRole:    authz.Member,
				projectID:     "prj_1",
				failByQuery:   map[string]error{"GetTenantSecurityPolicy": polErr, "GetProjectModelGatewayDefaults": defErr},
				wantErr:       polErr,
				wantBatchRTTs: 4,
			},
			{
				name:          "stage4_project_defaults_db_error",
				userID:        "usr_member",
				tenantRole:    authz.Member,
				projectID:     "prj_1",
				failByQuery:   map[string]error{"GetProjectModelGatewayDefaults": defErr},
				wantErr:       defErr,
				wantBatchRTTs: 4,
			},
			{
				name:          "stage4_admin_project_defaults_db_error",
				userID:        "usr_tadmin",
				tenantRole:    authz.TenantAdmin,
				projectID:     "prj_1",
				failByQuery:   map[string]error{"GetProjectModelGatewayDefaults": defErr},
				wantErr:       defErr,
				wantBatchRTTs: 4,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := mvkMineModelsCtx("tnt_1", tc.userID, tc.tenantRole, false)

				legacyDB := sampleMineModelsDB()
				legacyDB.failByQuery = tc.failByQuery
				if tc.mutateDB != nil {
					tc.mutateDB(legacyDB)
				}
				legacySt := &mvkMineModelsBatchStore{db: legacyDB}
				legacyOut, legacyErr := runLegacyListMineModels(ctx, NewModelVirtualKeyService(legacySt, nil, nil, true, "https://gw.example"), tc.projectID)
				require.Error(t, legacyErr)
				require.Nil(t, legacyOut)

				for _, mode := range mvkMineModelsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleMineModelsDB()
						db.failByQuery = tc.failByQuery
						if tc.mutateDB != nil {
							tc.mutateDB(db)
						}
						st, baseSt := mode.make(db)
						svc := NewModelVirtualKeyService(st, nil, nil, true, "https://gw.example")

						gotOut, gotErr := svc.ListMineModels(ctx, tc.projectID)
						require.Error(t, gotErr)
						require.NotErrorIs(t, gotErr, storetest.ErrBatchQueued)
						require.Nil(t, gotOut)
						require.Equal(t, legacyErr.Error(), gotErr.Error())
						if tc.wantErr != nil {
							require.ErrorIs(t, gotErr, tc.wantErr)
						}
						if tc.wantErrSubstr != "" {
							require.Contains(t, gotErr.Error(), tc.wantErrSubstr)
						}
						for _, fq := range tc.forbidQueries {
							require.Equal(t, 0, baseSt.dispatchedCount(fq), "query %s must not be dispatched", fq)
						}
						if mode.usesBatch {
							require.Equal(t, tc.wantBatchRTTs, baseSt.rtts.Load())
						}
					})
				}
			})
		}
	})

	t.Run("stage_dispatch_error_precedence", func(t *testing.T) {
		t.Parallel()
		stage1Err := errors.New("dispatch stage1")
		stage2Err := errors.New("dispatch stage2")
		stage3Err := errors.New("dispatch stage3")
		stage4Err := errors.New("dispatch stage4")

		cases := []struct {
			name               string
			userID             string
			tenantRole         string
			projectID          string
			dispatchErrByQuery map[string]error
			wantErr            error
			wantCode           errs.Code
			wantBatchRTTs      int64
			forbidQueries      []string
		}{
			{
				name:               "stage1_member_dispatch_err_skips_stage2_3_4",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_1",
				dispatchErrByQuery: map[string]error{"GetProjectMemberRole": stage1Err, "ListInstanceModelRoutes": stage2Err},
				wantErr:            stage1Err,
				wantBatchRTTs:      1,
				forbidQueries:      []string{"ListInstanceModelRoutes", "ListModelRouteProviders", "GetTenantSecurityPolicy", "GetProjectModelGatewayDefaults"},
			},
			{
				name:               "stage1_admin_dispatch_err_skips_stage2_3_4",
				userID:             "usr_tadmin",
				tenantRole:         authz.TenantAdmin,
				projectID:          "prj_1",
				dispatchErrByQuery: map[string]error{"GetProject": stage1Err, "ListInstanceModelRoutes": stage2Err},
				wantErr:            stage1Err,
				wantBatchRTTs:      1,
				forbidQueries:      []string{"ListInstanceModelRoutes", "ListModelRouteProviders", "GetTenantSecurityPolicy", "GetProjectModelGatewayDefaults"},
			},
			{
				name:               "unauthorized_member_never_hits_stage2_dispatch_err",
				userID:             "usr_non_member",
				tenantRole:         authz.Member,
				projectID:          "prj_1",
				dispatchErrByQuery: map[string]error{"ListInstanceModelRoutes": stage2Err, "ListModelRouteProviders": stage3Err, "GetTenantSecurityPolicy": stage4Err},
				wantCode:           errs.CodeNotFound,
				wantBatchRTTs:      1,
				forbidQueries:      []string{"ListInstanceModelRoutes", "ListModelRouteProviders", "GetTenantSecurityPolicy", "GetProjectModelGatewayDefaults"},
			},
			{
				name:               "stage2_dispatch_err_skips_stage3_4",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_1",
				dispatchErrByQuery: map[string]error{"ListInstanceModelRoutes": stage2Err, "ListModelRouteProviders": stage3Err, "GetTenantSecurityPolicy": stage4Err},
				wantErr:            stage2Err,
				wantBatchRTTs:      2,
				forbidQueries:      []string{"ListModelRouteProviders", "ListModelRouteCatalogEntries", "ListModelRouteAccounts", "GetTenantSecurityPolicy", "GetProjectModelGatewayDefaults"},
			},
			{
				name:               "empty_route_never_hits_stage3_or_stage4_dispatch_err",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_empty",
				dispatchErrByQuery: map[string]error{"ListModelRouteProviders": stage3Err, "GetTenantSecurityPolicy": stage4Err},
				wantBatchRTTs:      2,
				forbidQueries:      []string{"ListModelRouteProviders", "ListModelRouteCatalogEntries", "ListModelRouteAccounts", "GetTenantSecurityPolicy", "GetProjectModelGatewayDefaults"},
			},
			{
				name:               "stage3_dispatch_err_skips_stage4",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_1",
				dispatchErrByQuery: map[string]error{"ListModelRouteProviders": stage3Err, "GetTenantSecurityPolicy": stage4Err},
				wantErr:            stage3Err,
				wantBatchRTTs:      3,
				forbidQueries:      []string{"GetTenantSecurityPolicy", "GetProjectModelGatewayDefaults"},
			},
			{
				name:               "filtered_to_zero_models_never_hits_stage4_dispatch_err",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_filtered",
				dispatchErrByQuery: map[string]error{"GetTenantSecurityPolicy": stage4Err, "GetProjectModelGatewayDefaults": stage4Err},
				wantBatchRTTs:      3,
				forbidQueries:      []string{"GetTenantSecurityPolicy", "GetProjectModelGatewayDefaults"},
			},
			{
				name:               "stage4_dispatch_err_propagates",
				userID:             "usr_member",
				tenantRole:         authz.Member,
				projectID:          "prj_1",
				dispatchErrByQuery: map[string]error{"GetTenantSecurityPolicy": stage4Err},
				wantErr:            stage4Err,
				wantBatchRTTs:      4,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := mvkMineModelsCtx("tnt_1", tc.userID, tc.tenantRole, false)
				errTexts := make(map[string]string, 2)
				for _, mode := range mvkMineModelsStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := sampleMineModelsDB()
						st, baseSt := mode.make(db)
						baseSt.dispatchErrByQuery = tc.dispatchErrByQuery
						svc := NewModelVirtualKeyService(st, nil, nil, true, "https://gw.example")

						out, err := svc.ListMineModels(ctx, tc.projectID)
						for _, fq := range tc.forbidQueries {
							require.Equal(t, 0, baseSt.dispatchedCount(fq), "query %s must not be dispatched", fq)
						}
						if mode.usesBatch {
							require.Equal(t, tc.wantBatchRTTs, baseSt.rtts.Load())
						}
						if tc.wantErr != nil {
							require.ErrorIs(t, err, tc.wantErr)
							require.Nil(t, out)
							errTexts[mode.name] = err.Error()
						} else if tc.wantCode != "" {
							require.Error(t, err)
							require.Equal(t, tc.wantCode, errs.From(err).Code)
							require.Nil(t, out)
							errTexts[mode.name] = err.Error()
						} else {
							require.NoError(t, err)
							require.Nil(t, out)
						}
					})
				}
				if len(errTexts) == 2 {
					require.Equal(t, errTexts["WithScopeReadBatch"], errTexts["FallbackWithScope"])
				}
			})
		}
	})
}

func BenchmarkModelVirtualKeyListMineModelsBatch(b *testing.B) {
	memberCtx := mvkMineModelsCtx("tnt_1", "usr_member", authz.Member, false)
	adminCtx := mvkMineModelsCtx("tnt_1", "usr_tadmin", authz.TenantAdmin, false)

	newBenchHarness := func(rttDelay time.Duration) (*mvkMineModelsBatchStore, *ModelVirtualKeyService) {
		db := sampleMineModelsDB()
		db.skipHistory = true
		st := &mvkMineModelsBatchStore{db: db, rttDelay: rttDelay, skipHistory: true}
		return st, NewModelVirtualKeyService(st, nil, nil, true, "https://gw.example")
	}

	report := func(b *testing.B, st *mvkMineModelsBatchStore) {
		b.Helper()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(st.readOnlyTxs.Load())/float64(b.N), "ro_tx/op")
		b.ReportMetric(float64(st.readWriteTxs.Load())/float64(b.N), "rw_tx/op")
		b.ReportMetric(float64(st.dispatchedQueries.Load())/float64(b.N), "queries/op")
	}

	scenarios := []struct {
		name        string
		ctx         context.Context
		projectID   string
		beforeLabel string
		afterLabel  string
	}{
		{
			name:        "Populated/Member",
			ctx:         memberCtx,
			projectID:   "prj_1",
			beforeLabel: "before-RO-9rtt",
			afterLabel:  "after-RO-4rtt",
		},
		{
			name:        "Populated/Admin",
			ctx:         adminCtx,
			projectID:   "prj_1",
			beforeLabel: "before-RO-10rtt",
			afterLabel:  "after-RO-4rtt",
		},
		{
			name:        "EmptyRoute/Member",
			ctx:         memberCtx,
			projectID:   "prj_empty",
			beforeLabel: "before-RO-4rtt",
			afterLabel:  "after-RO-2rtt",
		},
	}

	for _, rttDelay := range []time.Duration{0, time.Millisecond} {
		suffix := "0ms"
		if rttDelay > 0 {
			suffix = "1ms"
		}
		for _, sc := range scenarios {
			b.Run(sc.name+"/"+sc.beforeLabel+"-"+suffix, func(b *testing.B) {
				st, svc := newBenchHarness(rttDelay)
				b.ResetTimer()
				for b.Loop() {
					if _, err := runLegacyListMineModels(sc.ctx, svc, sc.projectID); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				report(b, st)
			})
			b.Run(sc.name+"/"+sc.afterLabel+"-"+suffix, func(b *testing.B) {
				st, svc := newBenchHarness(rttDelay)
				b.ResetTimer()
				for b.Loop() {
					if _, err := svc.ListMineModels(sc.ctx, sc.projectID); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				report(b, st)
			})
		}
	}
}
