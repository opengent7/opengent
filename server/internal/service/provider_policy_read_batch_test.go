package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type providerPolicyReadFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	platformPolicy      []byte
	securityPolicy      map[string][]byte
	tenantProviders     map[string][]sqlc.TenantProvider
	agentDefs           []sqlc.AgentDefinition
	tenantAgents        map[string][]sqlc.TenantAgent
	modelProviderTypes  map[string][]string
	instanceModelRoutes map[string][]sqlc.ListInstanceModelRoutesRow
	routeProviders      map[string][]sqlc.ListModelRouteProvidersRow
	routeCatalogEntries map[string][]sqlc.ListModelRouteCatalogEntriesRow
	routeAccounts       map[string][]sqlc.ListModelRouteAccountsRow
	projectRoles        map[string]string
	projectDefaults     map[string][]byte

	errByQuery map[string]error

	ops                   []string
	counts                map[string]int
	capturedProviderIDs   [][]string
	queries               atomic.Int64
	securityPolicyQueries atomic.Int64
}

func (d *providerPolicyReadFakeDB) record(name string) error {
	d.queries.Add(1)
	if name == "GetTenantSecurityPolicy" {
		d.securityPolicyQueries.Add(1)
	}
	if !d.skipHistory {
		d.mu.Lock()
		d.ops = append(d.ops, name)
		if d.counts == nil {
			d.counts = map[string]int{}
		}
		d.counts[name]++
		err := d.errByQuery[name]
		d.mu.Unlock()
		return err
	}
	if len(d.errByQuery) == 0 {
		return nil
	}
	d.mu.Lock()
	err := d.errByQuery[name]
	d.mu.Unlock()
	return err
}

func (d *providerPolicyReadFakeDB) snapshotOps() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.ops...)
}

func (d *providerPolicyReadFakeDB) queryCount(name string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.counts[name]
}

func (d *providerPolicyReadFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "-- name: LockTenantSettings :exec"):
		if err := d.record("LockTenantSettings"); err != nil {
			return pgconn.CommandTag{}, err
		}
		return pgconn.NewCommandTag("SELECT 1"), nil
	case strings.Contains(sql, "-- name: InsertAuditLog :exec"):
		if err := d.record("InsertAuditLog"); err != nil {
			return pgconn.CommandTag{}, err
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in providerPolicyReadFakeDB: %s", sql)
	}
}

func (d *providerPolicyReadFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "-- name: ListTenantProviders :many"):
		if err := d.record("ListTenantProviders"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		rows := slices.Clone(d.tenantProviders[tenantID])
		return &structRows[sqlc.TenantProvider]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListAgentDefinitions :many"):
		if err := d.record("ListAgentDefinitions"); err != nil {
			return nil, err
		}
		rows := slices.Clone(d.agentDefs)
		return &structRows[sqlc.AgentDefinition]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListTenantAgents :many"):
		if err := d.record("ListTenantAgents"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		rows := slices.Clone(d.tenantAgents[tenantID])
		return &structRows[sqlc.TenantAgent]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListTenantModelProviderTypes :many"):
		if err := d.record("ListTenantModelProviderTypes"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		rows := slices.Clone(d.modelProviderTypes[tenantID])
		return &stringRows{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListInstanceModelRoutes :many"):
		if err := d.record("ListInstanceModelRoutes"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		rows := slices.Clone(d.instanceModelRoutes[tenantID])
		return &structRows[sqlc.ListInstanceModelRoutesRow]{rows: rows, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListModelRouteProviders :many"):
		if err := d.record("ListModelRouteProviders"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		providerIDs := args[1].([]string)
		if !d.skipHistory {
			d.mu.Lock()
			d.capturedProviderIDs = append(d.capturedProviderIDs, slices.Clone(providerIDs))
			d.mu.Unlock()
		}
		var out []sqlc.ListModelRouteProvidersRow
		for _, p := range d.routeProviders[tenantID] {
			if slices.Contains(providerIDs, p.ID) {
				out = append(out, p)
			}
		}
		return &structRows[sqlc.ListModelRouteProvidersRow]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListModelRouteCatalogEntries :many"):
		if err := d.record("ListModelRouteCatalogEntries"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		providerIDs := args[1].([]string)
		var out []sqlc.ListModelRouteCatalogEntriesRow
		for _, e := range d.routeCatalogEntries[tenantID] {
			if slices.Contains(providerIDs, e.ProviderID) {
				out = append(out, e)
			}
		}
		return &structRows[sqlc.ListModelRouteCatalogEntriesRow]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListModelRouteAccounts :many"):
		if err := d.record("ListModelRouteAccounts"); err != nil {
			return nil, err
		}
		tenantID := args[0].(string)
		providerIDs := args[1].([]string)
		var out []sqlc.ListModelRouteAccountsRow
		for _, a := range d.routeAccounts[tenantID] {
			if slices.Contains(providerIDs, a.ProviderID) {
				out = append(out, a)
			}
		}
		return &structRows[sqlc.ListModelRouteAccountsRow]{rows: out, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query in providerPolicyReadFakeDB: %s", sql)
	}
}

func (d *providerPolicyReadFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "-- name: GetPlatformProviderPolicy :one"):
		if err := d.record("GetPlatformProviderPolicy"); err != nil {
			return errRow{err: err}
		}
		raw := slices.Clone(d.platformPolicy)
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = raw
			return nil
		}}

	case strings.Contains(sql, "-- name: GetTenantSecurityPolicy :one"):
		if err := d.record("GetTenantSecurityPolicy"); err != nil {
			return errRow{err: err}
		}
		tenantID := args[0].(string)
		raw, ok := d.securityPolicy[tenantID]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		cp := slices.Clone(raw)
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = cp
			return nil
		}}

	case strings.Contains(sql, "-- name: GetProjectMemberRole :one"):
		if err := d.record("GetProjectMemberRole"); err != nil {
			return errRow{err: err}
		}
		key := args[0].(string) + ":" + args[1].(string) + ":" + args[2].(string)
		role, ok := d.projectRoles[key]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = role
			return nil
		}}

	case strings.Contains(sql, "-- name: GetProjectModelGatewayDefaults :one"):
		if err := d.record("GetProjectModelGatewayDefaults"); err != nil {
			return errRow{err: err}
		}
		key := args[0].(string) + ":" + args[1].(string)
		raw, ok := d.projectDefaults[key]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		cp := slices.Clone(raw)
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = cp
			return nil
		}}

	case strings.Contains(sql, "-- name: GetTenantProvider :one"):
		if err := d.record("GetTenantProvider"); err != nil {
			return errRow{err: err}
		}
		tenantID, driver, acpKey := args[0].(string), args[1].(string), args[2].(string)
		for _, r := range d.tenantProviders[tenantID] {
			if r.Driver == driver && r.AcpKey == acpKey {
				row := r
				return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "-- name: UpsertTenantProvider :one"):
		if err := d.record("UpsertTenantProvider"); err != nil {
			return errRow{err: err}
		}
		row := sqlc.TenantProvider{
			TenantID:              args[0].(string),
			Driver:                args[1].(string),
			AcpKey:                args[2].(string),
			Enabled:               args[3].(bool),
			RouteProtocolOverride: args[4].(string),
			DefaultModel:          args[5].(string),
			ConfigOverrides:       args[6].([]byte),
			UpdatedBy:             args[7].(pgtype.Text),
			UpdatedAt:             pgtype.Timestamptz{Time: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC), Valid: true},
		}
		d.mu.Lock()
		existing := d.tenantProviders[row.TenantID]
		replaced := false
		for i := range existing {
			if existing[i].Driver == row.Driver && existing[i].AcpKey == row.AcpKey {
				existing[i] = row
				replaced = true
				break
			}
		}
		if !replaced {
			existing = append(existing, row)
		}
		d.tenantProviders[row.TenantID] = existing
		d.mu.Unlock()
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}

	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow in providerPolicyReadFakeDB: %s", sql)}
	}
}

type providerPolicyReadBaseStore struct {
	db          *providerPolicyReadFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	batchScopes     []store.Scope
	batchStepCounts []int
	withScopeScopes []store.Scope

	batchCalls        atomic.Int64
	withScopeCalls    atomic.Int64
	withScopeTxCalls  atomic.Int64
	readRTTs          atomic.Int64
	writeRTTs         atomic.Int64
	readOnlyTxs       atomic.Int64
	readWriteTxs      atomic.Int64
	repeatableReadTxs atomic.Int64
}

func (s *providerPolicyReadBaseStore) addRTT(readOnly bool, n int64) {
	if readOnly {
		s.readRTTs.Add(n)
	} else {
		s.writeRTTs.Add(n)
	}
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *providerPolicyReadBaseStore) totalRTTs() int64 {
	return s.readRTTs.Load() + s.writeRTTs.Load()
}

func (s *providerPolicyReadBaseStore) recordScope(scope store.Scope) {
	if scope.ReadOnly {
		s.readOnlyTxs.Add(1)
	} else {
		s.readWriteTxs.Add(1)
	}
	if scope.RepeatableRead {
		s.repeatableReadTxs.Add(1)
	}
}

func (s *providerPolicyReadBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *providerPolicyReadBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *providerPolicyReadBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	s.recordScope(scope)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(scope.ReadOnly, 1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(scope.ReadOnly, 1) }}))
	s.addRTT(scope.ReadOnly, 1)
	return err
}

func (s *providerPolicyReadBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeTxCalls.Add(1)
	s.recordScope(scope)
	s.addRTT(scope.ReadOnly, 2)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(scope.ReadOnly, 1) }}), nil)
	s.addRTT(scope.ReadOnly, 1)
	return err
}

type providerPolicyReadFallbackStore struct {
	providerPolicyReadBaseStore
}

type providerPolicyReadBatchStore struct {
	providerPolicyReadBaseStore
}

func (s *providerPolicyReadBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	return storetest.RunReadBatch(s.db, func(captured []storetest.CapturedQuery) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		s.batchCalls.Add(1)
		s.recordScope(scope)
		if !s.skipHistory {
			s.mu.Lock()
			s.batchScopes = append(s.batchScopes, scope)
			s.batchStepCounts = append(s.batchStepCounts, len(captured))
			s.mu.Unlock()
		}
		s.addRTT(true, 1)
		return nil
	}, steps...)
}

type providerPolicyStoreMode struct {
	name  string
	batch bool
	make  func(db *providerPolicyReadFakeDB) (Store, *providerPolicyReadBaseStore)
}

func providerPolicyStoreModes() []providerPolicyStoreMode {
	return []providerPolicyStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *providerPolicyReadFakeDB) (Store, *providerPolicyReadBaseStore) {
				st := &providerPolicyReadBatchStore{providerPolicyReadBaseStore: providerPolicyReadBaseStore{db: db}}
				return st, &st.providerPolicyReadBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *providerPolicyReadFakeDB) (Store, *providerPolicyReadBaseStore) {
				st := &providerPolicyReadFallbackStore{providerPolicyReadBaseStore: providerPolicyReadBaseStore{db: db}}
				return st, &st.providerPolicyReadBaseStore
			},
		},
	}
}

func providerPolicyCtx(tenantID, userID, tenantRole string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
	if tenantID == "" {
		return ctx
	}
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Slug:       "acme",
		Status:     domain.TenantActive,
		Role:       tenantRole,
		SuperAdmin: superAdmin,
	})
}

func ppMustJSON(tb testing.TB, v any) []byte {
	tb.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		tb.Fatalf("json.Marshal: %v", err)
	}
	return b
}

func newProviderPolicyReadFixtureDB(tb testing.TB) *providerPolicyReadFakeDB {
	tb.Helper()
	const (
		tenantID   = "tnt_pp_1"
		projectID  = "prj_pp_1"
		otherProj  = "prj_pp_other"
		memberID   = "usr_member"
		adminID    = "usr_admin"
		provAnth   = "mgp_anth"
		provOpenAI = "mgp_openai"
		provExt    = "mgp_ext"
		provInact  = "mgp_inactive"
		provOther  = "mgp_other_proj"
	)
	updatedAt := pgtype.Timestamptz{Time: time.Date(2026, 12, 28, 9, 30, 0, 0, time.UTC), Valid: true}
	taUpdatedAt := pgtype.Timestamptz{Time: time.Date(2026, 12, 27, 8, 15, 0, 0, time.UTC), Valid: true}

	qwenSpec := ppMustJSON(tb, domain.ACPSpec{
		RegistryID:        "qwen-code",
		Args:              []string{"--acp"},
		AuthMethodID:      "api_key",
		ModelProviderType: "openai",
		Wrapper:           "/usr/local/bin/qwen-acp",
	})
	extraACPSpec := ppMustJSON(tb, domain.ACPSpec{
		RegistryID:        "goose-acp",
		Args:              []string{"acp"},
		AuthMethodID:      "anthropic_key",
		ModelProviderType: "anthropic",
		Wrapper:           "/usr/local/bin/goose-acp",
	})

	return &providerPolicyReadFakeDB{
		platformPolicy: ppMustJSON(tb, domain.PlatformProviderPolicy{
			AllowPersonalProviderLogin:  true,
			AllowedPersonalLoginDrivers: []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverAntigravity},
		}),
		securityPolicy: map[string][]byte{
			tenantID: ppMustJSON(tb, map[string]any{
				"instance_model_gateway":         true,
				"allow_personal_provider_login":  true,
				"personal_login_drivers":         []string{domain.ProviderDriverAntigravity, domain.ProviderDriverClaudeAgent},
				"allow_member_provider_requests": false,
				"model_gateway_default_models": map[string]any{
					"claude_code": "claude-opus-5",
					"codex":       "gpt-5-mini",
				},
			}),
		},
		tenantProviders: map[string][]sqlc.TenantProvider{
			tenantID: {
				{
					TenantID:              tenantID,
					Driver:                domain.ProviderDriverClaudeAgent,
					Enabled:               true,
					RouteProtocolOverride: domain.GatewayProtocolAnthropic,
					DefaultModel:          "claude-sonnet-4",
					UpdatedAt:             updatedAt,
				},
				{
					TenantID:  tenantID,
					Driver:    domain.ProviderDriverCodex,
					Enabled:   false,
					UpdatedAt: updatedAt,
				},
				{
					TenantID:              tenantID,
					Driver:                domain.ProviderDriverOpenCode,
					Enabled:               true,
					RouteProtocolOverride: domain.GatewayProtocolChat,
					DefaultModel:          "qwen3-coder",
					UpdatedAt:             updatedAt,
				},
				{
					TenantID:  tenantID,
					Driver:    domain.ProviderDriverAntigravity,
					Enabled:   true,
					UpdatedAt: updatedAt,
				},
				{
					TenantID:              tenantID,
					Driver:                domain.ProviderDriverACPRegistry,
					AcpKey:                domain.QwenCodeKey,
					Enabled:               true,
					RouteProtocolOverride: domain.GatewayProtocolChat,
					DefaultModel:          "qwen3-coder",
					UpdatedAt:             updatedAt,
				},
			},
		},
		agentDefs: []sqlc.AgentDefinition{
			{
				ID:          "agt_builtin",
				Key:         "claude-code",
				DisplayName: "Claude Code",
				Kind:        domain.AgentKindBuiltin,
			},
			{
				ID:          "agt_qwen",
				Key:         domain.QwenCodeKey,
				DisplayName: "Qwen Code",
				Kind:        domain.AgentKindACP,
				Acp:         qwenSpec,
			},
			{
				ID:          "agt_goose",
				Key:         "goose-acp",
				DisplayName: "Goose ACP",
				Kind:        domain.AgentKindACP,
				Acp:         extraACPSpec,
			},
			{
				ID:          "agt_empty_acp",
				Key:         "empty-acp",
				DisplayName: "Empty ACP",
				Kind:        domain.AgentKindACP,
			},
		},
		tenantAgents: map[string][]sqlc.TenantAgent{
			tenantID: {
				{
					TenantID:  tenantID,
					AgentID:   "agt_goose",
					Enabled:   true,
					UpdatedAt: taUpdatedAt,
				},
			},
		},
		modelProviderTypes: map[string][]string{
			tenantID: {"anthropic", "openai"},
		},
		instanceModelRoutes: map[string][]sqlc.ListInstanceModelRoutesRow{
			tenantID: {
				{
					RouteGroupID: "mrg_sonnet",
					Name:         "Claude Sonnet 4",
					ModelSlug:    "claude-sonnet-4",
					MembersSnapshot: ppMustJSON(tb, []domain.RouteMember{
						{ProviderID: provAnth, Protocol: domain.GatewayProtocolAnthropic, BackendModel: "claude-sonnet-4", Weight: 1},
					}),
				},
				{
					RouteGroupID: "mrg_opus",
					Name:         "Claude Opus 5",
					ModelSlug:    "claude-opus-5",
					MembersSnapshot: ppMustJSON(tb, []domain.RouteMember{
						{ProviderID: provAnth, Protocol: domain.GatewayProtocolAnthropic, BackendModel: "claude-opus-5", Weight: 1},
					}),
				},
				{
					RouteGroupID: "mrg_gpt5",
					Name:         "GPT-5",
					ModelSlug:    "gpt-5",
					MembersSnapshot: ppMustJSON(tb, []domain.RouteMember{
						{ProviderID: provOpenAI, Protocol: domain.GatewayProtocolResponses, BackendModel: "gpt-5", Weight: 1},
					}),
				},
				{
					RouteGroupID: "mrg_qwen",
					Name:         "Qwen3 Coder",
					ModelSlug:    "qwen3-coder",
					MembersSnapshot: ppMustJSON(tb, []domain.RouteMember{
						{ProviderID: provExt, Protocol: domain.GatewayProtocolChat, BackendModel: "qwen3-coder", Weight: 1},
						{ProviderID: provInact, Protocol: domain.GatewayProtocolChat, BackendModel: "qwen3-coder", Weight: 1},
					}),
				},
				{
					RouteGroupID:      "mrg_other_proj_only",
					Name:              "Other Project Only",
					ModelSlug:         "other-model",
					AllowedProjectIds: []string{otherProj},
					MembersSnapshot: ppMustJSON(tb, []domain.RouteMember{
						{ProviderID: provOther, Protocol: domain.GatewayProtocolChat, BackendModel: "other-model", Weight: 1},
					}),
				},
			},
		},
		routeProviders: map[string][]sqlc.ListModelRouteProvidersRow{
			tenantID: {
				{
					ID:               provAnth,
					Name:             "Native Anthropic",
					PluginKey:        domain.GatewayPluginOpenGent,
					ProviderKind:     domain.GatewayKindNative,
					UpstreamProvider: "anthropic",
					AnthropicBaseUrl: "https://api.anthropic.com",
					Status:           domain.GatewayStatusActive,
				},
				{
					ID:               provOpenAI,
					Name:             "Native OpenAI",
					PluginKey:        domain.GatewayPluginOpenGent,
					ProviderKind:     domain.GatewayKindNative,
					UpstreamProvider: "openai",
					ResponsesBaseUrl: "https://api.openai.com/v1",
					ChatBaseUrl:      "https://api.openai.com/v1",
					Status:           domain.GatewayStatusActive,
				},
				{
					ID:               provExt,
					Name:             "External Chat",
					ProviderKind:     domain.GatewayKindExternal,
					InferenceBaseUrl: "https://ext.example.com/v1",
					Status:           domain.GatewayStatusActive,
				},
				{
					ID:               provInact,
					Name:             "Inactive Provider",
					PluginKey:        domain.GatewayPluginOpenGent,
					ProviderKind:     domain.GatewayKindNative,
					UpstreamProvider: "openai",
					ChatBaseUrl:      "https://inactive.example.com/v1",
					Status:           "disabled",
				},
				{
					ID:                provOther,
					Name:              "Other Project Provider",
					ProviderKind:      domain.GatewayKindExternal,
					InferenceBaseUrl:  "https://other.example.com/v1",
					Status:            domain.GatewayStatusActive,
					AllowedProjectIds: []string{otherProj},
				},
			},
		},
		routeCatalogEntries: map[string][]sqlc.ListModelRouteCatalogEntriesRow{
			tenantID: {
				{ID: "mce_1", ProviderID: provAnth, BackendModel: "claude-sonnet-4", Protocols: []string{domain.GatewayProtocolAnthropic}},
				{ID: "mce_2", ProviderID: provAnth, BackendModel: "claude-opus-5", Protocols: []string{domain.GatewayProtocolAnthropic}},
				{ID: "mce_3", ProviderID: provOpenAI, BackendModel: "gpt-5", Protocols: []string{domain.GatewayProtocolResponses}},
				{ID: "mce_4", ProviderID: provExt, BackendModel: "qwen3-coder", Protocols: []string{domain.GatewayProtocolChat}},
				{ID: "mce_5", ProviderID: provInact, BackendModel: "qwen3-coder", Protocols: []string{domain.GatewayProtocolChat}},
				{ID: "mce_6", ProviderID: provOther, BackendModel: "other-model", Protocols: []string{domain.GatewayProtocolChat}},
			},
		},
		routeAccounts: map[string][]sqlc.ListModelRouteAccountsRow{
			tenantID: {
				{ID: "mga_1", ProviderID: provAnth, AuthKind: "api_key"},
				{ID: "mga_2", ProviderID: provOpenAI, AuthKind: "api_key"},
			},
		},
		projectRoles: map[string]string{
			tenantID + ":" + projectID + ":" + memberID: authz.ProjectMember,
			tenantID + ":" + projectID + ":" + adminID:  authz.ProjectAdmin,
		},
		projectDefaults: map[string][]byte{
			tenantID + ":" + projectID: ppMustJSON(tb, domain.ModelGatewayDefaultModels{
				ClaudeCode: "claude-opus-5",
			}),
		},
	}
}

func legacyGetPlatformProviderPolicy(ctx context.Context, st Store) (domain.PlatformProviderPolicy, error) {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return domain.PlatformProviderPolicy{}, errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	if err := authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, authz.PlatformManageCatalog); err != nil {
		return domain.PlatformProviderPolicy{}, err
	}
	var out domain.PlatformProviderPolicy
	err := st.WithTx(ctx, func(q *sqlc.Queries) error {
		var err error
		out, err = loadPlatformProviderPolicy(ctx, q)
		return err
	})
	if err != nil {
		return domain.PlatformProviderPolicy{}, fmt.Errorf("get platform provider policy: %w", err)
	}
	return out, nil
}

func legacyListTenantProvidersView(ctx context.Context, st Store) (TenantProviderListView, error) {
	sc, _, err := tenantAuth(ctx, authz.AgentManage)
	if err != nil {
		return TenantProviderListView{}, err
	}
	var out TenantProviderListView
	err = st.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		views, plat, err := buildTenantProviderViews(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		out = TenantProviderListView{
			Items:                               views,
			PlatformPersonalLoginEnabled:        plat.AllowPersonalProviderLogin,
			PlatformAllowedPersonalLoginDrivers: slices.Clone(plat.AllowedPersonalLoginDrivers),
		}
		if out.PlatformAllowedPersonalLoginDrivers == nil {
			out.PlatformAllowedPersonalLoginDrivers = []string{}
		}
		return nil
	})
	if err != nil {
		return TenantProviderListView{}, fmt.Errorf("list tenant providers: %w", err)
	}
	return out, nil
}

func legacyGetMyProviderConfigs(ctx context.Context, st Store, gatewayEnabled bool, publicURL, projectID string) (MyProviderConfigsView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return MyProviderConfigsView{}, err
	}
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return MyProviderConfigsView{}, invalidArgument("project_id", errors.New("project_id is required"))
	}
	out := MyProviderConfigsView{
		ProjectID:                    projectID,
		DisabledDrivers:              []string{},
		PersonalLoginAllowedDrivers:  []string{},
		PlatformPersonalLoginDrivers: []string{},
		AllowMemberProviderRequests:  true,
		Items:                        []domain.ProviderRewriteSpec{},
	}
	if gatewayEnabled && publicURL != "" {
		out.GatewayAvailable = true
		out.Endpoints = &ModelGatewayEndpoints{
			Anthropic: config.ModelGatewayEndpoint(publicURL, "/m/anthropic"),
			Chat:      config.ModelGatewayEndpoint(publicURL, "/m/chat/v1"),
			Responses: config.ModelGatewayEndpoint(publicURL, "/m/responses/v1"),
		}
	}
	err = st.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		role, err := projectRole(ctx, q, sc.TenantID, projectID, p.UserID)
		if err != nil {
			return err
		}
		if role == "" {
			return errs.NotFound("project")
		}
		routes, err := listProjectGatewayRoutes(ctx, q, sc.TenantID, projectID)
		if err != nil {
			return err
		}
		availableProtocols := make([]string, 0, len(instanceGatewayProtocols))
		for _, proto := range instanceGatewayProtocols {
			if len(routes.Models[proto]) > 0 {
				availableProtocols = append(availableProtocols, proto)
			}
		}
		state, err := loadTenantProviderState(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		platPolicy, secPolicy, effPersonal, err := loadTenantEffectivePersonalLogin(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		out.AllowMemberProviderRequests = secPolicy.AllowMemberProviderRequests
		if platPolicy.AllowPersonalProviderLogin {
			out.PlatformPersonalLoginDrivers = slices.Clone(platPolicy.AllowedPersonalLoginDrivers)
		}
		if out.PlatformPersonalLoginDrivers == nil {
			out.PlatformPersonalLoginDrivers = []string{}
		}
		anyEnabled := false
		anyACPEnabled := false
		for _, def := range domain.ProviderCatalog() {
			if def.Driver == domain.ProviderDriverACPRegistry {
				continue
			}
			row, hasRow := state.byKey[providerKey(def.Driver, "")]
			enabled := def.DefaultEnabled
			protoOverride := ""
			defaultModel := ""
			if hasRow {
				enabled = row.Enabled
				protoOverride = row.RouteProtocolOverride
				defaultModel = row.DefaultModel
			}
			if !enabled {
				out.DisabledDrivers = append(out.DisabledDrivers, def.Driver)
				continue
			}
			anyEnabled = true
			if slices.Contains(effPersonal, def.Driver) {
				out.PersonalLoginAllowedDrivers = append(out.PersonalLoginAllowedDrivers, def.Driver)
			}
			if len(def.SupportedProtocols) == 0 {
				continue
			}
			proto := domain.ResolveProviderProtocol(def, protoOverride, availableProtocols)
			models := adapterModelsToRewrite(routes.Models[proto])
			if len(models) == 0 {
				continue
			}
			if spec, ok := domain.BuildProviderRewriteSpec(domain.ProviderRewriteInput{
				Driver:       def.Driver,
				DisplayName:  def.DisplayName,
				Protocol:     proto,
				DefaultModel: defaultModel,
				Models:       models,
			}); ok {
				spec.PersonalLoginAllowed = slices.Contains(effPersonal, def.Driver)
				out.Items = append(out.Items, spec)
			}
		}
		for _, a := range state.acpAgents {
			if !a.enabled {
				continue
			}
			anyEnabled = true
			anyACPEnabled = true
			proto := a.spec.DefaultProtocol()
			if a.protocolOverride != "" {
				proto = a.protocolOverride
			}
			models := adapterModelsToRewrite(routes.Models[proto])
			if len(models) == 0 {
				continue
			}
			if spec, ok := domain.BuildProviderRewriteSpec(domain.ProviderRewriteInput{
				Driver:       domain.ProviderDriverACPRegistry,
				ACPKey:       a.agent.Key,
				DisplayName:  a.agent.DisplayName,
				Protocol:     proto,
				DefaultModel: a.defaultModel,
				Models:       models,
				CommandPath:  a.spec.Wrapper,
				CommandArgs:  a.spec.Args,
				AuthMethodID: a.spec.AuthMethodID,
			}); ok {
				out.Items = append(out.Items, spec)
			}
		}
		if !anyACPEnabled {
			out.DisabledDrivers = append(out.DisabledDrivers, domain.ProviderDriverACPRegistry)
		}
		out.AllProvidersDisabled = !anyEnabled
		return nil
	})
	if err != nil {
		return MyProviderConfigsView{}, fmt.Errorf("my provider configs: %w", err)
	}
	return out, nil
}

func TestProviderPolicyGetPlatformProviderPolicyReadBatch(t *testing.T) {
	t.Parallel()

	t.Run("auth_before_read_zero_db_queries", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name     string
			ctx      context.Context
			wantCode errs.Code
		}{
			{
				name:     "unauthenticated",
				ctx:      context.Background(),
				wantCode: errs.CodeUnauthenticated,
			},
			{
				name:     "tenant_admin_forbidden",
				ctx:      providerPolicyCtx("tnt_pp_1", "usr_admin", authz.TenantAdmin, false),
				wantCode: errs.CodePermissionDenied,
			},
			{
				name:     "member_forbidden",
				ctx:      providerPolicyCtx("tnt_pp_1", "usr_member", authz.Member, false),
				wantCode: errs.CodePermissionDenied,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, mode := range providerPolicyStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newProviderPolicyReadFixtureDB(t)
						db.errByQuery = map[string]error{"GetPlatformProviderPolicy": errors.New("must not query")}
						st, base := mode.make(db)
						svc := NewProviderPolicyService(st, nil, true, "https://gw.example.com")

						_, err := svc.GetPlatformProviderPolicy(tc.ctx)
						if errs.From(err).Code != tc.wantCode {
							t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, tc.wantCode, err)
						}
						if db.queries.Load() != 0 || base.totalRTTs() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("unauthorized GetPlatformProviderPolicy touched DB: queries=%d rtts=%d batch=%d withScope=%d",
								db.queries.Load(), base.totalRTTs(), base.batchCalls.Load(), base.withScopeCalls.Load())
						}
					})
				}
			})
		}
	})

	t.Run("happy_path_parity_and_rtt_reduction_3_to_1", func(t *testing.T) {
		t.Parallel()
		superCtx := providerPolicyCtx("", "usr_super", "", true)
		legacyDB := newProviderPolicyReadFixtureDB(t)
		legacySt := &providerPolicyReadBatchStore{providerPolicyReadBaseStore: providerPolicyReadBaseStore{db: legacyDB}}
		want, err := legacyGetPlatformProviderPolicy(superCtx, legacySt)
		if err != nil {
			t.Fatalf("legacyGetPlatformProviderPolicy: %v", err)
		}
		if legacySt.totalRTTs() != 3 || legacySt.writeRTTs.Load() != 3 || legacySt.readRTTs.Load() != 0 {
			t.Fatalf("legacy RTTs = total:%d rw:%d ro:%d, want 3/3/0",
				legacySt.totalRTTs(), legacySt.writeRTTs.Load(), legacySt.readRTTs.Load())
		}

		results := map[string]domain.PlatformProviderPolicy{}
		for _, mode := range providerPolicyStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newProviderPolicyReadFixtureDB(t)
				st, base := mode.make(db)
				svc := NewProviderPolicyService(st, nil, true, "https://gw.example.com")

				got, err := svc.GetPlatformProviderPolicy(superCtx)
				if err != nil {
					t.Fatalf("GetPlatformProviderPolicy: %v", err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("output mismatch:\ngot  = %+v\nwant = %+v", got, want)
				}
				if db.queries.Load() != 1 || !reflect.DeepEqual(db.snapshotOps(), []string{"GetPlatformProviderPolicy"}) {
					t.Fatalf("ops = %v (count=%d), want [GetPlatformProviderPolicy]", db.snapshotOps(), db.queries.Load())
				}
				if base.readWriteTxs.Load() != 0 || base.writeRTTs.Load() != 0 {
					t.Fatalf("expected 0 RW txs/RTTs, got rwTx=%d rwRTTs=%d", base.readWriteTxs.Load(), base.writeRTTs.Load())
				}
				if mode.batch {
					if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 || base.totalRTTs() != 1 || base.readRTTs.Load() != 1 {
						t.Fatalf("batch metrics = calls:%d withScope:%d total:%d ro:%d, want 1/0/1/1",
							base.batchCalls.Load(), base.withScopeCalls.Load(), base.totalRTTs(), base.readRTTs.Load())
					}
					wantScopes := []store.Scope{{Platform: true, ReadOnly: true}}
					if !reflect.DeepEqual(base.batchScopes, wantScopes) || !reflect.DeepEqual(base.batchStepCounts, []int{1}) {
						t.Fatalf("batchScopes=%+v steps=%v, want %+v [1]", base.batchScopes, base.batchStepCounts, wantScopes)
					}
				} else {
					if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 1 || base.readOnlyTxs.Load() != 1 {
						t.Fatalf("fallback metrics = batch:%d withScope:%d roTx:%d, want 0/1/1",
							base.batchCalls.Load(), base.withScopeCalls.Load(), base.readOnlyTxs.Load())
					}
					wantScopes := []store.Scope{{Platform: true, ReadOnly: true}}
					if !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
						t.Fatalf("withScopeScopes=%+v, want %+v", base.withScopeScopes, wantScopes)
					}
				}
				results[mode.name] = got
			})
		}
		if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("cross-mode mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("db_and_parse_errors_parity", func(t *testing.T) {
		t.Parallel()
		superCtx := providerPolicyCtx("", "usr_super", "", true)
		boom := errors.New("platform policy query failed")

		for _, tc := range []struct {
			name     string
			dbErr    error
			badJSON  bool
			wantSubs string
		}{
			{name: "db_error", dbErr: boom, wantSubs: "platform policy query failed"},
			{name: "parse_error", badJSON: true, wantSubs: "get platform provider policy:"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				legDB := newProviderPolicyReadFixtureDB(t)
				if tc.dbErr != nil {
					legDB.errByQuery = map[string]error{"GetPlatformProviderPolicy": tc.dbErr}
				}
				if tc.badJSON {
					legDB.platformPolicy = []byte(`{invalid-json`)
				}
				legSt := &providerPolicyReadBatchStore{providerPolicyReadBaseStore: providerPolicyReadBaseStore{db: legDB}}
				_, wantErr := legacyGetPlatformProviderPolicy(superCtx, legSt)
				if wantErr == nil {
					t.Fatal("expected legacy error")
				}

				for _, mode := range providerPolicyStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newProviderPolicyReadFixtureDB(t)
						if tc.dbErr != nil {
							db.errByQuery = map[string]error{"GetPlatformProviderPolicy": tc.dbErr}
						}
						if tc.badJSON {
							db.platformPolicy = []byte(`{invalid-json`)
						}
						st, base := mode.make(db)
						svc := NewProviderPolicyService(st, nil, true, "https://gw.example.com")

						_, err := svc.GetPlatformProviderPolicy(superCtx)
						if err == nil || err.Error() != wantErr.Error() {
							t.Fatalf("err = %v, want %v", err, wantErr)
						}
						if tc.dbErr != nil && !errors.Is(err, tc.dbErr) {
							t.Fatalf("err %v does not wrap %v", err, tc.dbErr)
						}
						if !strings.Contains(err.Error(), tc.wantSubs) {
							t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSubs)
						}
						if db.queries.Load() != 1 {
							t.Fatalf("queries = %d, want 1", db.queries.Load())
						}
						if mode.batch && (base.totalRTTs() != 1 || !reflect.DeepEqual(base.batchStepCounts, []int{1})) {
							t.Fatalf("batch RTTs=%d steps=%v, want 1 [1]", base.totalRTTs(), base.batchStepCounts)
						}
					})
				}
			})
		}
	})
}

func TestProviderPolicyListTenantProvidersViewReadBatch(t *testing.T) {
	t.Parallel()
	const (
		tenantID = "tnt_pp_1"
		adminID  = "usr_admin"
	)
	adminCtx := providerPolicyCtx(tenantID, adminID, authz.TenantAdmin, false)

	t.Run("auth_before_read_zero_db_queries", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			ctx      context.Context
			wantCode errs.Code
		}{
			{name: "missing_tenant_scope", ctx: context.Background(), wantCode: errs.CodeInternal},
			{name: "missing_identity_with_tenant", ctx: tenant.With(context.Background(), tenant.Scope{TenantID: tenantID}), wantCode: errs.CodeInternal},
			{name: "member_forbidden", ctx: providerPolicyCtx(tenantID, "usr_member", authz.Member, false), wantCode: errs.CodePermissionDenied},
			{name: "auditor_forbidden", ctx: providerPolicyCtx(tenantID, "usr_auditor", authz.Auditor, false), wantCode: errs.CodePermissionDenied},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, mode := range providerPolicyStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newProviderPolicyReadFixtureDB(t)
						st, base := mode.make(db)
						svc := NewProviderPolicyService(st, nil, true, "https://gw.example.com")

						_, err := svc.ListTenantProvidersView(tc.ctx)
						if errs.From(err).Code != tc.wantCode {
							t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, tc.wantCode, err)
						}
						if db.queries.Load() != 0 || base.totalRTTs() != 0 {
							t.Fatalf("unauthorized ListTenantProvidersView hit DB: queries=%d rtts=%d", db.queries.Load(), base.totalRTTs())
						}
					})
				}
			})
		}
	})

	t.Run("gateway_with_routes_12_to_3_rtts_and_sec_policy_dedup", func(t *testing.T) {
		t.Parallel()
		legDB := newProviderPolicyReadFixtureDB(t)
		legSt := &providerPolicyReadBatchStore{providerPolicyReadBaseStore: providerPolicyReadBaseStore{db: legDB}}
		want, err := legacyListTenantProvidersView(adminCtx, legSt)
		if err != nil {
			t.Fatalf("legacyListTenantProvidersView: %v", err)
		}
		if legSt.totalRTTs() != 12 || legSt.writeRTTs.Load() != 12 || legDB.queries.Load() != 10 || legDB.securityPolicyQueries.Load() != 2 {
			t.Fatalf("legacy metrics: total=%d rw=%d queries=%d secPolicyQ=%d, want 12/12/10/2",
				legSt.totalRTTs(), legSt.writeRTTs.Load(), legDB.queries.Load(), legDB.securityPolicyQueries.Load())
		}

		results := map[string]TenantProviderListView{}
		for _, mode := range providerPolicyStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newProviderPolicyReadFixtureDB(t)
				db.errByQuery = map[string]error{
					"ListTenantModelProviderTypes": errors.New("gateway mode must not query ListTenantModelProviderTypes"),
				}
				st, base := mode.make(db)
				svc := NewProviderPolicyService(st, nil, true, "https://gw.example.com")

				got, err := svc.ListTenantProvidersView(adminCtx)
				if err != nil {
					t.Fatalf("ListTenantProvidersView: %v", err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("parity mismatch vs buildTenantProviderViews:\ngot  = %+v\nwant = %+v", got, want)
				}
				if db.queryCount("ListTenantModelProviderTypes") != 0 {
					t.Fatalf("ListTenantModelProviderTypes = %d, want 0 in gateway mode (ops=%v)",
						db.queryCount("ListTenantModelProviderTypes"), db.snapshotOps())
				}
				if db.queries.Load() != 9 {
					t.Fatalf("total queries = %d, want 9 (ops=%v)", db.queries.Load(), db.snapshotOps())
				}
				if db.securityPolicyQueries.Load() != 1 {
					t.Fatalf("GetTenantSecurityPolicy queries = %d, want 1 (eliminated duplicate)", db.securityPolicyQueries.Load())
				}
				if base.readWriteTxs.Load() != 0 || base.writeRTTs.Load() != 0 {
					t.Fatalf("expected 0 RW txs/RTTs, got rwTx=%d rwRTTs=%d", base.readWriteTxs.Load(), base.writeRTTs.Load())
				}
				wantProviderIDs := [][]string{{"mgp_anth", "mgp_openai", "mgp_ext", "mgp_inactive", "mgp_other_proj"}}
				if !reflect.DeepEqual(db.capturedProviderIDs, wantProviderIDs) {
					t.Fatalf("capturedProviderIDs = %v, want %v", db.capturedProviderIDs, wantProviderIDs)
				}
				singleScope := store.Scope{TenantID: tenantID, UserID: adminID, ReadOnly: true}
				rrScope := store.Scope{TenantID: tenantID, UserID: adminID, ReadOnly: true, RepeatableRead: true}
				wantScopes := []store.Scope{rrScope, singleScope, rrScope}
				if mode.batch {
					if base.batchCalls.Load() != 3 || base.withScopeCalls.Load() != 0 || base.totalRTTs() != 3 || base.readRTTs.Load() != 3 {
						t.Fatalf("batch metrics: calls=%d withScope=%d total=%d ro=%d, want 3/0/3/3",
							base.batchCalls.Load(), base.withScopeCalls.Load(), base.totalRTTs(), base.readRTTs.Load())
					}
					if base.repeatableReadTxs.Load() != 2 {
						t.Fatalf("repeatableReadTxs = %d, want 2", base.repeatableReadTxs.Load())
					}
					if !reflect.DeepEqual(base.batchScopes, wantScopes) {
						t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, wantScopes)
					}
					if !reflect.DeepEqual(base.batchStepCounts, []int{5, 1, 3}) {
						t.Fatalf("batchStepCounts = %v, want [5 1 3]", base.batchStepCounts)
					}
				} else {
					if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 3 || base.repeatableReadTxs.Load() != 2 {
						t.Fatalf("fallback metrics: batch=%d withScope=%d rrTx=%d, want 0/3/2",
							base.batchCalls.Load(), base.withScopeCalls.Load(), base.repeatableReadTxs.Load())
					}
					if !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
						t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScopes)
					}
				}
				results[mode.name] = got

				items, err := svc.ListTenantProviders(adminCtx)
				if err != nil {
					t.Fatalf("ListTenantProviders wrapper: %v", err)
				}
				if !reflect.DeepEqual(items, want.Items) {
					t.Fatalf("ListTenantProviders wrapper mismatch")
				}
			})
		}
		if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("cross-mode parity mismatch")
		}
	})

	t.Run("stage3_skipped_2_rtts_when_direct_mode_or_no_route_providers", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			directMode  bool
			mutate      func(db *providerPolicyReadFakeDB)
			wantRoutes  int
			wantTypes   int
			wantQueries int64
		}{
			{
				name:       "direct_mode_skips_routes_and_ignores_routes_error_and_corrupt_snapshot",
				directMode: true,
				mutate: func(db *providerPolicyReadFakeDB) {
					db.securityPolicy[tenantID] = ppMustJSON(t, map[string]any{
						"instance_model_gateway": false,
					})
					db.platformPolicy = ppMustJSON(t, domain.PlatformProviderPolicy{AllowPersonalProviderLogin: false})
					db.instanceModelRoutes[tenantID] = []sqlc.ListInstanceModelRoutesRow{
						{RouteGroupID: "mrg_corrupt", Name: "Corrupt", ModelSlug: "bad", MembersSnapshot: []byte(`{bad-json`)},
					}
				},
				wantRoutes:  0,
				wantTypes:   1,
				wantQueries: 6,
			},
			{
				name: "gateway_enabled_zero_routes",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.instanceModelRoutes[tenantID] = nil
				},
				wantRoutes:  1,
				wantTypes:   0,
				wantQueries: 6,
			},
			{
				name: "gateway_enabled_routes_with_empty_members",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.instanceModelRoutes[tenantID] = []sqlc.ListInstanceModelRoutesRow{
						{RouteGroupID: "mrg_empty", Name: "Empty", ModelSlug: "empty", MembersSnapshot: []byte(`[]`)},
					}
				},
				wantRoutes:  1,
				wantTypes:   0,
				wantQueries: 6,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				legDB := newProviderPolicyReadFixtureDB(t)
				tc.mutate(legDB)
				legSt := &providerPolicyReadBatchStore{providerPolicyReadBaseStore: providerPolicyReadBaseStore{db: legDB}}
				want, err := legacyListTenantProvidersView(adminCtx, legSt)
				if err != nil {
					t.Fatalf("legacyListTenantProvidersView: %v", err)
				}
				if legSt.totalRTTs() != 9 || legDB.queries.Load() != 7 || legDB.securityPolicyQueries.Load() != 2 {
					t.Fatalf("legacy metrics: rtts=%d queries=%d secPolicyQ=%d, want 9/7/2",
						legSt.totalRTTs(), legDB.queries.Load(), legDB.securityPolicyQueries.Load())
				}

				for _, mode := range providerPolicyStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newProviderPolicyReadFixtureDB(t)
						tc.mutate(db)
						db.errByQuery = map[string]error{
							"ListModelRouteProviders":      errors.New("stage 3 must not run"),
							"ListModelRouteCatalogEntries": errors.New("stage 3 must not run"),
							"ListModelRouteAccounts":       errors.New("stage 3 must not run"),
						}
						if tc.directMode {
							db.errByQuery["ListInstanceModelRoutes"] = errors.New("direct mode must not query ListInstanceModelRoutes")
						} else {
							db.errByQuery["ListTenantModelProviderTypes"] = errors.New("gateway mode must not query ListTenantModelProviderTypes")
						}
						st, base := mode.make(db)
						svc := NewProviderPolicyService(st, nil, true, "https://gw.example.com")

						got, err := svc.ListTenantProvidersView(adminCtx)
						if err != nil {
							t.Fatalf("ListTenantProvidersView: %v", err)
						}
						if !reflect.DeepEqual(got, want) {
							t.Fatalf("parity mismatch:\ngot  = %+v\nwant = %+v", got, want)
						}
						if got.PlatformAllowedPersonalLoginDrivers == nil {
							t.Fatal("PlatformAllowedPersonalLoginDrivers must be non-nil")
						}
						if db.queries.Load() != tc.wantQueries {
							t.Fatalf("total queries = %d, want %d (ops=%v)", db.queries.Load(), tc.wantQueries, db.snapshotOps())
						}
						if db.securityPolicyQueries.Load() != 1 {
							t.Fatalf("GetTenantSecurityPolicy = %d, want 1", db.securityPolicyQueries.Load())
						}
						if db.queryCount("ListInstanceModelRoutes") != tc.wantRoutes {
							t.Fatalf("ListInstanceModelRoutes = %d, want %d (ops=%v)",
								db.queryCount("ListInstanceModelRoutes"), tc.wantRoutes, db.snapshotOps())
						}
						if db.queryCount("ListTenantModelProviderTypes") != tc.wantTypes {
							t.Fatalf("ListTenantModelProviderTypes = %d, want %d (ops=%v)",
								db.queryCount("ListTenantModelProviderTypes"), tc.wantTypes, db.snapshotOps())
						}
						if db.queryCount("ListModelRouteProviders") != 0 ||
							db.queryCount("ListModelRouteCatalogEntries") != 0 ||
							db.queryCount("ListModelRouteAccounts") != 0 {
							t.Fatalf("stage 3 queries must not run: ops=%v", db.snapshotOps())
						}
						singleScope := store.Scope{TenantID: tenantID, UserID: adminID, ReadOnly: true}
						rrScope := store.Scope{TenantID: tenantID, UserID: adminID, ReadOnly: true, RepeatableRead: true}
						wantScopes := []store.Scope{rrScope, singleScope}
						if mode.batch {
							if base.batchCalls.Load() != 2 || base.totalRTTs() != 2 || base.readRTTs.Load() != 2 || base.repeatableReadTxs.Load() != 1 {
								t.Fatalf("batch metrics: calls=%d rtts=%d ro=%d rrTx=%d, want 2/2/2/1",
									base.batchCalls.Load(), base.totalRTTs(), base.readRTTs.Load(), base.repeatableReadTxs.Load())
							}
							if !reflect.DeepEqual(base.batchScopes, wantScopes) || !reflect.DeepEqual(base.batchStepCounts, []int{5, 1}) {
								t.Fatalf("batchScopes=%+v steps=%v, want %+v [5 1]", base.batchScopes, base.batchStepCounts, wantScopes)
							}
						} else {
							if base.withScopeCalls.Load() != 2 || !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
								t.Fatalf("fallback scopes=%+v, want %+v", base.withScopeScopes, wantScopes)
							}
						}
					})
				}
			})
		}
	})

	t.Run("db_and_parse_error_precedence_matrix", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name           string
			mutate         func(db *providerPolicyReadFakeDB)
			wantSubs       string
			wantRoutes     int
			wantTypes      int
			wantStage3     int
			wantBatchRTT   int64
			wantBatchSteps []int
		}{
			{
				name: "stage1_ListTenantProviders_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{"ListTenantProviders": errors.New("tp boom")}
				},
				wantSubs:       "tp boom",
				wantRoutes:     0,
				wantTypes:      0,
				wantStage3:     0,
				wantBatchRTT:   1,
				wantBatchSteps: []int{5},
			},
			{
				name: "stage1_ListAgentDefinitions_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{"ListAgentDefinitions": errors.New("agents boom")}
				},
				wantSubs:       "agents boom",
				wantRoutes:     0,
				wantTypes:      0,
				wantStage3:     0,
				wantBatchRTT:   1,
				wantBatchSteps: []int{5},
			},
			{
				name: "stage1_ListTenantAgents_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{"ListTenantAgents": errors.New("ta boom")}
				},
				wantSubs:       "ta boom",
				wantRoutes:     0,
				wantTypes:      0,
				wantStage3:     0,
				wantBatchRTT:   1,
				wantBatchSteps: []int{5},
			},
			{
				name: "stage1_ACPSpec_parse_err_beats_security_policy_db_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.agentDefs[1].Acp = []byte(`{bad-acp`)
					db.errByQuery = map[string]error{"GetTenantSecurityPolicy": errors.New("sec db boom")}
				},
				wantSubs:       "decode acp spec of qwen-code",
				wantRoutes:     0,
				wantTypes:      0,
				wantStage3:     0,
				wantBatchRTT:   1,
				wantBatchSteps: []int{5},
			},
			{
				name: "stage1_GetTenantSecurityPolicy_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{"GetTenantSecurityPolicy": errors.New("sec boom")}
				},
				wantSubs:       "sec boom",
				wantRoutes:     0,
				wantTypes:      0,
				wantStage3:     0,
				wantBatchRTT:   1,
				wantBatchSteps: []int{5},
			},
			{
				name: "stage1_SecurityPolicy_parse_err_beats_platform_policy_and_skips_stage2",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.securityPolicy[tenantID] = []byte(`{bad-sec`)
					db.errByQuery = map[string]error{
						"GetPlatformProviderPolicy":    errors.New("plat db boom"),
						"ListInstanceModelRoutes":      errors.New("routes db boom"),
						"ListTenantModelProviderTypes": errors.New("types db boom"),
					}
				},
				wantSubs:       "list tenant providers:",
				wantRoutes:     0,
				wantTypes:      0,
				wantStage3:     0,
				wantBatchRTT:   1,
				wantBatchSteps: []int{5},
			},
			{
				name: "stage1_GetPlatformProviderPolicy_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{"GetPlatformProviderPolicy": errors.New("plat boom")}
				},
				wantSubs:       "plat boom",
				wantRoutes:     0,
				wantTypes:      0,
				wantStage3:     0,
				wantBatchRTT:   1,
				wantBatchSteps: []int{5},
			},
			{
				name: "stage1_PlatformProviderPolicy_parse_err_skips_stage2_gateway",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.platformPolicy = []byte(`{bad-plat`)
					db.errByQuery = map[string]error{
						"ListInstanceModelRoutes": errors.New("stage2 routes boom"),
						"ListModelRouteProviders": errors.New("stage3 boom"),
					}
				},
				wantSubs:       "list tenant providers:",
				wantRoutes:     0,
				wantTypes:      0,
				wantStage3:     0,
				wantBatchRTT:   1,
				wantBatchSteps: []int{5},
			},
			{
				name: "stage1_PlatformProviderPolicy_parse_err_skips_stage2_direct",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.securityPolicy[tenantID] = ppMustJSON(t, map[string]any{"instance_model_gateway": false})
					db.platformPolicy = []byte(`{bad-plat`)
					db.errByQuery = map[string]error{
						"ListTenantModelProviderTypes": errors.New("stage2 types boom"),
					}
				},
				wantSubs:       "list tenant providers:",
				wantRoutes:     0,
				wantTypes:      0,
				wantStage3:     0,
				wantBatchRTT:   1,
				wantBatchSteps: []int{5},
			},
			{
				name: "stage2_direct_ListTenantModelProviderTypes_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.securityPolicy[tenantID] = ppMustJSON(t, map[string]any{"instance_model_gateway": false})
					db.errByQuery = map[string]error{
						"ListTenantModelProviderTypes": errors.New("types boom"),
						"ListInstanceModelRoutes":      errors.New("direct mode must not query routes"),
					}
				},
				wantSubs:       "types boom",
				wantRoutes:     0,
				wantTypes:      1,
				wantStage3:     0,
				wantBatchRTT:   2,
				wantBatchSteps: []int{5, 1},
			},
			{
				name: "stage2_gateway_ListInstanceModelRoutes_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{
						"ListInstanceModelRoutes":      errors.New("routes boom"),
						"ListTenantModelProviderTypes": errors.New("gateway mode must not query types"),
					}
				},
				wantSubs:       "routes boom",
				wantRoutes:     1,
				wantTypes:      0,
				wantStage3:     0,
				wantBatchRTT:   2,
				wantBatchSteps: []int{5, 1},
			},
			{
				name: "stage2_gateway_MembersSnapshot_parse_err_skips_stage3",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.instanceModelRoutes[tenantID][0].MembersSnapshot = []byte(`{bad-members`)
					db.errByQuery = map[string]error{
						"ListTenantModelProviderTypes": errors.New("types boom"),
						"ListModelRouteProviders":      errors.New("stage3 boom"),
					}
				},
				wantSubs:       "decode members of route group mrg_sonnet",
				wantRoutes:     1,
				wantTypes:      0,
				wantStage3:     0,
				wantBatchRTT:   2,
				wantBatchSteps: []int{5, 1},
			},
			{
				name: "stage3_ListModelRouteProviders_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{
						"ListTenantModelProviderTypes": errors.New("gateway mode must not query types"),
						"ListModelRouteProviders":      errors.New("route providers boom"),
					}
				},
				wantSubs:       "route providers boom",
				wantRoutes:     1,
				wantTypes:      0,
				wantStage3:     1,
				wantBatchRTT:   3,
				wantBatchSteps: []int{5, 1, 3},
			},
			{
				name: "stage3_ListModelRouteCatalogEntries_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{
						"ListTenantModelProviderTypes": errors.New("gateway mode must not query types"),
						"ListModelRouteCatalogEntries": errors.New("route entries boom"),
					}
				},
				wantSubs:       "route entries boom",
				wantRoutes:     1,
				wantTypes:      0,
				wantStage3:     1,
				wantBatchRTT:   3,
				wantBatchSteps: []int{5, 1, 3},
			},
			{
				name: "stage3_ListModelRouteAccounts_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{
						"ListTenantModelProviderTypes": errors.New("gateway mode must not query types"),
						"ListModelRouteAccounts":       errors.New("route accounts boom"),
					}
				},
				wantSubs:       "route accounts boom",
				wantRoutes:     1,
				wantTypes:      0,
				wantStage3:     1,
				wantBatchRTT:   3,
				wantBatchSteps: []int{5, 1, 3},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				errMsgs := map[string]string{}
				for _, mode := range providerPolicyStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newProviderPolicyReadFixtureDB(t)
						tc.mutate(db)
						st, base := mode.make(db)
						svc := NewProviderPolicyService(st, nil, true, "https://gw.example.com")

						_, err := svc.ListTenantProvidersView(adminCtx)
						if err == nil {
							t.Fatal("expected error, got nil")
						}
						if !strings.Contains(err.Error(), tc.wantSubs) {
							t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSubs)
						}
						if db.queryCount("ListInstanceModelRoutes") != tc.wantRoutes {
							t.Fatalf("ListInstanceModelRoutes = %d, want %d (ops=%v)",
								db.queryCount("ListInstanceModelRoutes"), tc.wantRoutes, db.snapshotOps())
						}
						if db.queryCount("ListTenantModelProviderTypes") != tc.wantTypes {
							t.Fatalf("ListTenantModelProviderTypes = %d, want %d (ops=%v)",
								db.queryCount("ListTenantModelProviderTypes"), tc.wantTypes, db.snapshotOps())
						}
						if db.queryCount("ListModelRouteProviders") != tc.wantStage3 {
							t.Fatalf("ListModelRouteProviders count = %d, want %d", db.queryCount("ListModelRouteProviders"), tc.wantStage3)
						}
						if mode.batch {
							if base.totalRTTs() != tc.wantBatchRTT {
								t.Fatalf("batch RTTs = %d, want %d", base.totalRTTs(), tc.wantBatchRTT)
							}
							if !reflect.DeepEqual(base.batchStepCounts, tc.wantBatchSteps) {
								t.Fatalf("batchStepCounts = %v, want %v", base.batchStepCounts, tc.wantBatchSteps)
							}
						}
						errMsgs[mode.name] = err.Error()
					})
				}
				if errMsgs["WithScopeReadBatch"] != errMsgs["FallbackWithScope"] {
					t.Fatalf("error mismatch between modes: batch=%q fallback=%q",
						errMsgs["WithScopeReadBatch"], errMsgs["FallbackWithScope"])
				}
			})
		}
	})

	t.Run("update_tenant_provider_keeps_tx_local_buildTenantProviderViews", func(t *testing.T) {
		t.Parallel()
		db := newProviderPolicyReadFixtureDB(t)
		st := &providerPolicyReadBatchStore{providerPolicyReadBaseStore: providerPolicyReadBaseStore{db: db}}
		svc := NewProviderPolicyService(st, audit.NewRecorder(clock.Real{}), true, "https://gw.example.com")
		enabled := true

		got, err := svc.UpdateTenantProvider(adminCtx, domain.ProviderDriverCodex, UpdateTenantProviderInput{
			Enabled: &enabled,
		})
		if err != nil {
			t.Fatalf("UpdateTenantProvider: %v", err)
		}
		if !got.Enabled || !got.Configured || got.Driver != domain.ProviderDriverCodex {
			t.Fatalf("unexpected updated view: %+v", got)
		}
		if st.batchCalls.Load() != 0 || st.withScopeTxCalls.Load() != 1 {
			t.Fatalf("UpdateTenantProvider must remain TX-local without WithScopeReadBatch: batchCalls=%d withScopeTxCalls=%d",
				st.batchCalls.Load(), st.withScopeTxCalls.Load())
		}
	})
}

func TestProviderPolicyGetMyProviderConfigsReadBatch(t *testing.T) {
	t.Parallel()
	const (
		tenantID  = "tnt_pp_1"
		projectID = "prj_pp_1"
		memberID  = "usr_member"
		outsider  = "usr_outsider"
		publicURL = "https://gw.example.com"
	)
	memberCtx := providerPolicyCtx(tenantID, memberID, authz.Member, false)
	outsiderCtx := providerPolicyCtx(tenantID, outsider, authz.Member, false)

	t.Run("pre_db_auth_and_validation_zero_db_queries", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			ctx       context.Context
			projectID string
			wantCode  errs.Code
		}{
			{name: "missing_tenant_scope", ctx: context.Background(), projectID: projectID, wantCode: errs.CodeInternal},
			{name: "missing_identity_with_tenant", ctx: tenant.With(context.Background(), tenant.Scope{TenantID: tenantID}), projectID: projectID, wantCode: errs.CodeInternal},
			{name: "no_tenant_role", ctx: providerPolicyCtx(tenantID, memberID, "", false), projectID: projectID, wantCode: errs.CodeNotFound},
			{name: "empty_project_id", ctx: memberCtx, projectID: "", wantCode: errs.CodeInvalidArgument},
			{name: "whitespace_project_id", ctx: memberCtx, projectID: "   ", wantCode: errs.CodeInvalidArgument},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, mode := range providerPolicyStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newProviderPolicyReadFixtureDB(t)
						st, base := mode.make(db)
						svc := NewProviderPolicyService(st, nil, true, publicURL)

						_, err := svc.GetMyProviderConfigs(tc.ctx, tc.projectID)
						if errs.From(err).Code != tc.wantCode {
							t.Fatalf("code = %q, want %q (err=%v)", errs.From(err).Code, tc.wantCode, err)
						}
						if db.queries.Load() != 0 || base.totalRTTs() != 0 {
							t.Fatalf("pre-DB failure touched DB: queries=%d rtts=%d", db.queries.Load(), base.totalRTTs())
						}
					})
				}
			})
		}
	})

	t.Run("stage1_auth_before_read_zero_downstream_queries_for_unauthorized_or_hidden_project", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			ctx       context.Context
			projectID string
			roleErr   error
			wantCode  errs.Code
		}{
			{
				name:      "outsider_not_member_of_project",
				ctx:       outsiderCtx,
				projectID: projectID,
				wantCode:  errs.CodeNotFound,
			},
			{
				name:      "nonexistent_hidden_project",
				ctx:       memberCtx,
				projectID: "prj_hidden",
				wantCode:  errs.CodeNotFound,
			},
			{
				name:      "role_lookup_db_error",
				ctx:       memberCtx,
				projectID: projectID,
				roleErr:   errors.New("role lookup failed"),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				legDB := newProviderPolicyReadFixtureDB(t)
				if tc.roleErr != nil {
					legDB.errByQuery = map[string]error{"GetProjectMemberRole": tc.roleErr}
				}
				legSt := &providerPolicyReadBatchStore{providerPolicyReadBaseStore: providerPolicyReadBaseStore{db: legDB}}
				_, wantErr := legacyGetMyProviderConfigs(tc.ctx, legSt, true, publicURL, tc.projectID)
				if wantErr == nil {
					t.Fatal("expected legacy error")
				}

				for _, mode := range providerPolicyStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newProviderPolicyReadFixtureDB(t)
						db.errByQuery = map[string]error{
							"ListInstanceModelRoutes":        errors.New("stage 2 must not run"),
							"GetProjectModelGatewayDefaults": errors.New("stage 2 must not run"),
							"ListTenantProviders":            errors.New("stage 2 must not run"),
							"ListAgentDefinitions":           errors.New("stage 2 must not run"),
							"ListTenantAgents":               errors.New("stage 2 must not run"),
							"GetPlatformProviderPolicy":      errors.New("stage 2 must not run"),
							"GetTenantSecurityPolicy":        errors.New("stage 2 must not run"),
							"ListModelRouteProviders":        errors.New("stage 3 must not run"),
							"ListModelRouteCatalogEntries":   errors.New("stage 3 must not run"),
							"ListModelRouteAccounts":         errors.New("stage 3 must not run"),
						}
						if tc.roleErr != nil {
							db.errByQuery["GetProjectMemberRole"] = tc.roleErr
						}
						st, base := mode.make(db)
						svc := NewProviderPolicyService(st, nil, true, publicURL)

						_, err := svc.GetMyProviderConfigs(tc.ctx, tc.projectID)
						if err == nil || err.Error() != wantErr.Error() {
							t.Fatalf("err = %v, want %v", err, wantErr)
						}
						if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
							t.Fatalf("code = %q, want %q", errs.From(err).Code, tc.wantCode)
						}
						if tc.roleErr != nil && !errors.Is(err, tc.roleErr) {
							t.Fatalf("err %v does not wrap %v", err, tc.roleErr)
						}
						wantOps := []string{"GetProjectMemberRole"}
						if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
							t.Fatalf("downstream queries leaked on Stage-1 failure: ops=%v, want %v", db.snapshotOps(), wantOps)
						}
						if mode.batch {
							if base.batchCalls.Load() != 1 || base.totalRTTs() != 1 || !reflect.DeepEqual(base.batchStepCounts, []int{1}) {
								t.Fatalf("batch metrics: calls=%d rtts=%d steps=%v, want 1/1/[1]",
									base.batchCalls.Load(), base.totalRTTs(), base.batchStepCounts)
							}
							if base.batchScopes[0].RepeatableRead || !base.batchScopes[0].ReadOnly {
								t.Fatalf("stage 1 scope = %+v, want ReadOnly=true RepeatableRead=false", base.batchScopes[0])
							}
						}
					})
				}
			})
		}
	})

	t.Run("with_routes_14_to_3_rtts_sec_policy_dedup_and_parity", func(t *testing.T) {
		t.Parallel()
		mutateWithDisallowedCorruptGroup := func(db *providerPolicyReadFakeDB) {
			db.instanceModelRoutes[tenantID] = append(db.instanceModelRoutes[tenantID], sqlc.ListInstanceModelRoutesRow{
				RouteGroupID:      "mrg_other_corrupt",
				Name:              "Other Project Corrupt",
				ModelSlug:         "other-corrupt",
				AllowedProjectIds: []string{"prj_other_only"},
				MembersSnapshot:   []byte(`{invalid-json-must-be-skipped`),
			})
		}

		legDB := newProviderPolicyReadFixtureDB(t)
		mutateWithDisallowedCorruptGroup(legDB)
		legSt := &providerPolicyReadBatchStore{providerPolicyReadBaseStore: providerPolicyReadBaseStore{db: legDB}}
		want, err := legacyGetMyProviderConfigs(memberCtx, legSt, true, publicURL, projectID)
		if err != nil {
			t.Fatalf("legacyGetMyProviderConfigs: %v", err)
		}
		if legSt.totalRTTs() != 14 || legDB.queries.Load() != 12 || legDB.securityPolicyQueries.Load() != 2 {
			t.Fatalf("legacy metrics: rtts=%d queries=%d secPolicyQ=%d, want 14/12/2",
				legSt.totalRTTs(), legDB.queries.Load(), legDB.securityPolicyQueries.Load())
		}

		results := map[string]MyProviderConfigsView{}
		for _, mode := range providerPolicyStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newProviderPolicyReadFixtureDB(t)
				mutateWithDisallowedCorruptGroup(db)
				st, base := mode.make(db)
				svc := NewProviderPolicyService(st, nil, true, publicURL)

				got, err := svc.GetMyProviderConfigs(memberCtx, projectID)
				if err != nil {
					t.Fatalf("GetMyProviderConfigs: %v", err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("parity mismatch vs legacy:\ngot  = %+v\nwant = %+v", got, want)
				}
				if db.securityPolicyQueries.Load() != 1 {
					t.Fatalf("GetTenantSecurityPolicy queries = %d, want 1 (eliminated duplicate)", db.securityPolicyQueries.Load())
				}
				if db.queries.Load() != 11 {
					t.Fatalf("total queries = %d, want 11 (ops=%v)", db.queries.Load(), db.snapshotOps())
				}
				if base.readWriteTxs.Load() != 0 || base.writeRTTs.Load() != 0 {
					t.Fatalf("expected 0 RW txs/RTTs, got rwTx=%d rwRTTs=%d", base.readWriteTxs.Load(), base.writeRTTs.Load())
				}
				wantProviderIDs := [][]string{{"mgp_anth", "mgp_openai", "mgp_ext", "mgp_inactive"}}
				if !reflect.DeepEqual(db.capturedProviderIDs, wantProviderIDs) {
					t.Fatalf("capturedProviderIDs = %v, want %v", db.capturedProviderIDs, wantProviderIDs)
				}
				stage1Scope := store.Scope{TenantID: tenantID, UserID: memberID, ReadOnly: true}
				stageRRScope := store.Scope{TenantID: tenantID, UserID: memberID, ReadOnly: true, RepeatableRead: true}
				wantScopes := []store.Scope{stage1Scope, stageRRScope, stageRRScope}
				if mode.batch {
					if base.batchCalls.Load() != 3 || base.withScopeCalls.Load() != 0 || base.totalRTTs() != 3 || base.readRTTs.Load() != 3 {
						t.Fatalf("batch metrics: calls=%d withScope=%d total=%d ro=%d, want 3/0/3/3",
							base.batchCalls.Load(), base.withScopeCalls.Load(), base.totalRTTs(), base.readRTTs.Load())
					}
					if !reflect.DeepEqual(base.batchScopes, wantScopes) || !reflect.DeepEqual(base.batchStepCounts, []int{1, 6, 4}) {
						t.Fatalf("batchScopes=%+v steps=%v, want %+v [1 6 4]", base.batchScopes, base.batchStepCounts, wantScopes)
					}
				} else {
					if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 3 || !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
						t.Fatalf("fallback metrics: batch=%d withScope=%d scopes=%+v",
							base.batchCalls.Load(), base.withScopeCalls.Load(), base.withScopeScopes)
					}
				}
				results[mode.name] = got
			})
		}
		if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("cross-mode parity mismatch")
		}
	})

	t.Run("stage3_skipped_2_rtts_and_optional_defaults_edge_cases", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name           string
			gatewayEnabled bool
			publicURL      string
			mutate         func(db *providerPolicyReadFakeDB)
			wantBatchRTTs  int64
			wantBatchSteps []int
			wantStage3     int
			wantDefaults   int
			wantQueries    int64
		}{
			{
				name:           "no_routes_for_project_2_rtts",
				gatewayEnabled: true,
				publicURL:      publicURL,
				mutate: func(db *providerPolicyReadFakeDB) {
					db.instanceModelRoutes[tenantID] = []sqlc.ListInstanceModelRoutesRow{
						{
							RouteGroupID:      "mrg_other",
							Name:              "Other",
							ModelSlug:         "other",
							AllowedProjectIds: []string{"prj_other_only"},
							MembersSnapshot:   ppMustJSON(t, []domain.RouteMember{{ProviderID: "mgp_other", Protocol: domain.GatewayProtocolChat}}),
						},
					}
				},
				wantBatchRTTs:  2,
				wantBatchSteps: []int{1, 6},
				wantStage3:     0,
				wantDefaults:   0,
				wantQueries:    7,
			},
			{
				name:           "routes_with_empty_members_2_rtts",
				gatewayEnabled: true,
				publicURL:      publicURL,
				mutate: func(db *providerPolicyReadFakeDB) {
					db.instanceModelRoutes[tenantID] = []sqlc.ListInstanceModelRoutesRow{
						{
							RouteGroupID:    "mrg_empty",
							Name:            "Empty",
							ModelSlug:       "empty",
							MembersSnapshot: []byte(`[]`),
						},
					}
				},
				wantBatchRTTs:  2,
				wantBatchSteps: []int{1, 6},
				wantStage3:     0,
				wantDefaults:   0,
				wantQueries:    7,
			},
			{
				name:           "missing_project_defaults_row_ignored",
				gatewayEnabled: true,
				publicURL:      publicURL,
				mutate: func(db *providerPolicyReadFakeDB) {
					delete(db.projectDefaults, tenantID+":"+projectID)
				},
				wantBatchRTTs:  3,
				wantBatchSteps: []int{1, 6, 4},
				wantStage3:     1,
				wantDefaults:   1,
				wantQueries:    11,
			},
			{
				name:           "corrupt_project_defaults_json_ignored",
				gatewayEnabled: true,
				publicURL:      publicURL,
				mutate: func(db *providerPolicyReadFakeDB) {
					db.projectDefaults[tenantID+":"+projectID] = []byte(`{corrupt-defaults`)
				},
				wantBatchRTTs:  3,
				wantBatchSteps: []int{1, 6, 4},
				wantStage3:     1,
				wantDefaults:   1,
				wantQueries:    11,
			},
			{
				name:           "all_providers_disabled_and_gateway_disabled",
				gatewayEnabled: false,
				publicURL:      "",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.instanceModelRoutes[tenantID] = nil
					db.platformPolicy = ppMustJSON(t, domain.PlatformProviderPolicy{AllowPersonalProviderLogin: false})
					var rows []sqlc.TenantProvider
					for _, def := range domain.ProviderCatalog() {
						if def.Driver == domain.ProviderDriverACPRegistry {
							continue
						}
						rows = append(rows, sqlc.TenantProvider{TenantID: tenantID, Driver: def.Driver, Enabled: false})
					}
					db.tenantProviders[tenantID] = rows
					db.tenantAgents[tenantID] = nil
				},
				wantBatchRTTs:  2,
				wantBatchSteps: []int{1, 6},
				wantStage3:     0,
				wantDefaults:   0,
				wantQueries:    7,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				legDB := newProviderPolicyReadFixtureDB(t)
				tc.mutate(legDB)
				legSt := &providerPolicyReadBatchStore{providerPolicyReadBaseStore: providerPolicyReadBaseStore{db: legDB}}
				want, err := legacyGetMyProviderConfigs(memberCtx, legSt, tc.gatewayEnabled, tc.publicURL, projectID)
				if err != nil {
					t.Fatalf("legacyGetMyProviderConfigs: %v", err)
				}
				if tc.wantStage3 == 0 && (legSt.totalRTTs() != 9 || legDB.queries.Load() != 7 || legDB.queryCount("GetProjectModelGatewayDefaults") != 0) {
					t.Fatalf("legacy NoRoutes metrics: rtts=%d queries=%d defaults=%d, want 9/7/0",
						legSt.totalRTTs(), legDB.queries.Load(), legDB.queryCount("GetProjectModelGatewayDefaults"))
				}

				for _, mode := range providerPolicyStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newProviderPolicyReadFixtureDB(t)
						tc.mutate(db)
						if tc.wantStage3 == 0 {
							db.errByQuery = map[string]error{
								"ListModelRouteProviders":        errors.New("stage 3 must not run"),
								"ListModelRouteCatalogEntries":   errors.New("stage 3 must not run"),
								"ListModelRouteAccounts":         errors.New("stage 3 must not run"),
								"GetProjectModelGatewayDefaults": errors.New("no-routes must not query project defaults"),
							}
						}
						st, base := mode.make(db)
						svc := NewProviderPolicyService(st, nil, tc.gatewayEnabled, tc.publicURL)

						got, err := svc.GetMyProviderConfigs(memberCtx, projectID)
						if err != nil {
							t.Fatalf("GetMyProviderConfigs: %v", err)
						}
						if !reflect.DeepEqual(got, want) {
							t.Fatalf("parity mismatch:\ngot  = %+v\nwant = %+v", got, want)
						}
						if db.queries.Load() != tc.wantQueries {
							t.Fatalf("total queries = %d, want %d (ops=%v)", db.queries.Load(), tc.wantQueries, db.snapshotOps())
						}
						if db.queryCount("ListModelRouteProviders") != tc.wantStage3 {
							t.Fatalf("ListModelRouteProviders = %d, want %d", db.queryCount("ListModelRouteProviders"), tc.wantStage3)
						}
						if db.queryCount("GetProjectModelGatewayDefaults") != tc.wantDefaults {
							t.Fatalf("GetProjectModelGatewayDefaults = %d, want %d (ops=%v)",
								db.queryCount("GetProjectModelGatewayDefaults"), tc.wantDefaults, db.snapshotOps())
						}
						if mode.batch {
							if base.totalRTTs() != tc.wantBatchRTTs {
								t.Fatalf("batch RTTs = %d, want %d", base.totalRTTs(), tc.wantBatchRTTs)
							}
							if !reflect.DeepEqual(base.batchStepCounts, tc.wantBatchSteps) {
								t.Fatalf("batchStepCounts = %v, want %v", base.batchStepCounts, tc.wantBatchSteps)
							}
						}
					})
				}
			})
		}
	})

	t.Run("db_and_parse_error_precedence_matrix", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name           string
			mutate         func(db *providerPolicyReadFakeDB)
			wantSubs       string
			wantStage3     int
			wantDefaults   int
			wantBatchRTT   int64
			wantBatchSteps []int
		}{
			{
				name: "stage2_ListInstanceModelRoutes_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{"ListInstanceModelRoutes": errors.New("routes boom")}
				},
				wantSubs:       "routes boom",
				wantStage3:     0,
				wantDefaults:   0,
				wantBatchRTT:   2,
				wantBatchSteps: []int{1, 6},
			},
			{
				name: "stage2_MembersSnapshot_parse_err_beats_tenant_providers_and_skips_stage3",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.instanceModelRoutes[tenantID][0].MembersSnapshot = []byte(`{bad-members`)
					db.errByQuery = map[string]error{
						"ListTenantProviders":            errors.New("tp boom"),
						"GetProjectModelGatewayDefaults": errors.New("defaults boom"),
					}
				},
				wantSubs:       "decode members of route group mrg_sonnet",
				wantStage3:     0,
				wantDefaults:   0,
				wantBatchRTT:   2,
				wantBatchSteps: []int{1, 6},
			},
			{
				name: "stage2_ListTenantProviders_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{"ListTenantProviders": errors.New("tp boom")}
				},
				wantSubs:       "tp boom",
				wantStage3:     0,
				wantDefaults:   0,
				wantBatchRTT:   2,
				wantBatchSteps: []int{1, 6},
			},
			{
				name: "stage2_ListAgentDefinitions_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{"ListAgentDefinitions": errors.New("agents boom")}
				},
				wantSubs:       "agents boom",
				wantStage3:     0,
				wantDefaults:   0,
				wantBatchRTT:   2,
				wantBatchSteps: []int{1, 6},
			},
			{
				name: "stage2_ListTenantAgents_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{"ListTenantAgents": errors.New("ta boom")}
				},
				wantSubs:       "ta boom",
				wantStage3:     0,
				wantDefaults:   0,
				wantBatchRTT:   2,
				wantBatchSteps: []int{1, 6},
			},
			{
				name: "stage2_ACPSpec_parse_err_beats_platform_policy_db_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.agentDefs[1].Acp = []byte(`{bad-acp`)
					db.errByQuery = map[string]error{"GetPlatformProviderPolicy": errors.New("plat boom")}
				},
				wantSubs:       "decode acp spec of qwen-code",
				wantStage3:     0,
				wantDefaults:   0,
				wantBatchRTT:   2,
				wantBatchSteps: []int{1, 6},
			},
			{
				name: "stage2_GetPlatformProviderPolicy_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{"GetPlatformProviderPolicy": errors.New("plat boom")}
				},
				wantSubs:       "plat boom",
				wantStage3:     0,
				wantDefaults:   0,
				wantBatchRTT:   2,
				wantBatchSteps: []int{1, 6},
			},
			{
				name: "stage2_PlatformProviderPolicy_parse_err_beats_sec_policy_db_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.platformPolicy = []byte(`{bad-plat`)
					db.errByQuery = map[string]error{"GetTenantSecurityPolicy": errors.New("sec boom")}
				},
				wantSubs:       "my provider configs:",
				wantStage3:     0,
				wantDefaults:   0,
				wantBatchRTT:   2,
				wantBatchSteps: []int{1, 6},
			},
			{
				name: "stage2_GetTenantSecurityPolicy_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{"GetTenantSecurityPolicy": errors.New("sec boom")}
				},
				wantSubs:       "sec boom",
				wantStage3:     0,
				wantDefaults:   0,
				wantBatchRTT:   2,
				wantBatchSteps: []int{1, 6},
			},
			{
				name: "stage2_SecurityPolicy_parse_err_skips_stage3",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.securityPolicy[tenantID] = []byte(`{bad-sec`)
					db.errByQuery = map[string]error{
						"ListModelRouteProviders":        errors.New("stage3 boom"),
						"GetProjectModelGatewayDefaults": errors.New("stage3 defaults boom"),
					}
				},
				wantSubs:       "my provider configs:",
				wantStage3:     0,
				wantDefaults:   0,
				wantBatchRTT:   2,
				wantBatchSteps: []int{1, 6},
			},
			{
				name: "stage3_ListModelRouteProviders_err_beats_defaults_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{
						"ListModelRouteProviders":        errors.New("route providers boom"),
						"GetProjectModelGatewayDefaults": errors.New("defaults db boom"),
					}
				},
				wantSubs:       "route providers boom",
				wantStage3:     1,
				wantDefaults:   0,
				wantBatchRTT:   3,
				wantBatchSteps: []int{1, 6, 4},
			},
			{
				name: "stage3_ListModelRouteCatalogEntries_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{"ListModelRouteCatalogEntries": errors.New("route entries boom")}
				},
				wantSubs:       "route entries boom",
				wantStage3:     1,
				wantDefaults:   0,
				wantBatchRTT:   3,
				wantBatchSteps: []int{1, 6, 4},
			},
			{
				name: "stage3_ListModelRouteAccounts_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{"ListModelRouteAccounts": errors.New("route accounts boom")}
				},
				wantSubs:       "route accounts boom",
				wantStage3:     1,
				wantDefaults:   0,
				wantBatchRTT:   3,
				wantBatchSteps: []int{1, 6, 4},
			},
			{
				name: "stage3_GetProjectModelGatewayDefaults_db_err",
				mutate: func(db *providerPolicyReadFakeDB) {
					db.errByQuery = map[string]error{"GetProjectModelGatewayDefaults": errors.New("defaults db boom")}
				},
				wantSubs:       "defaults db boom",
				wantStage3:     1,
				wantDefaults:   1,
				wantBatchRTT:   3,
				wantBatchSteps: []int{1, 6, 4},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				errMsgs := map[string]string{}
				for _, mode := range providerPolicyStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newProviderPolicyReadFixtureDB(t)
						tc.mutate(db)
						st, base := mode.make(db)
						svc := NewProviderPolicyService(st, nil, true, publicURL)

						_, err := svc.GetMyProviderConfigs(memberCtx, projectID)
						if err == nil {
							t.Fatal("expected error, got nil")
						}
						if !strings.Contains(err.Error(), tc.wantSubs) {
							t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSubs)
						}
						if db.queryCount("ListModelRouteProviders") != tc.wantStage3 {
							t.Fatalf("ListModelRouteProviders = %d, want %d", db.queryCount("ListModelRouteProviders"), tc.wantStage3)
						}
						if db.queryCount("GetProjectModelGatewayDefaults") != tc.wantDefaults {
							t.Fatalf("GetProjectModelGatewayDefaults = %d, want %d (ops=%v)",
								db.queryCount("GetProjectModelGatewayDefaults"), tc.wantDefaults, db.snapshotOps())
						}
						if mode.batch {
							if base.totalRTTs() != tc.wantBatchRTT {
								t.Fatalf("batch RTTs = %d, want %d", base.totalRTTs(), tc.wantBatchRTT)
							}
							if !reflect.DeepEqual(base.batchStepCounts, tc.wantBatchSteps) {
								t.Fatalf("batchStepCounts = %v, want %v", base.batchStepCounts, tc.wantBatchSteps)
							}
						}
						errMsgs[mode.name] = err.Error()
					})
				}
				if errMsgs["WithScopeReadBatch"] != errMsgs["FallbackWithScope"] {
					t.Fatalf("error mismatch between modes: batch=%q fallback=%q",
						errMsgs["WithScopeReadBatch"], errMsgs["FallbackWithScope"])
				}
			})
		}
	})
}

func BenchmarkProviderPolicyReadsBatch(b *testing.B) {
	const (
		tenantID  = "tnt_pp_1"
		projectID = "prj_pp_1"
		memberID  = "usr_member"
		adminID   = "usr_admin"
		publicURL = "https://gw.example.com"
	)
	superCtx := providerPolicyCtx("", "usr_super", "", true)
	adminCtx := providerPolicyCtx(tenantID, adminID, authz.TenantAdmin, false)
	memberCtx := providerPolicyCtx(tenantID, memberID, authz.Member, false)

	newBenchStore := func(rtt time.Duration, mutate func(db *providerPolicyReadFakeDB)) (*providerPolicyReadFakeDB, *providerPolicyReadBatchStore) {
		db := newProviderPolicyReadFixtureDB(b)
		if mutate != nil {
			mutate(db)
		}
		db.skipHistory = true
		st := &providerPolicyReadBatchStore{
			providerPolicyReadBaseStore: providerPolicyReadBaseStore{
				db:          db,
				rttDelay:    rtt,
				skipHistory: true,
			},
		}
		return db, st
	}

	reportMetrics := func(b *testing.B, db *providerPolicyReadFakeDB, st *providerPolicyReadBatchStore) {
		b.Helper()
		n := float64(b.N)
		b.ReportMetric(float64(st.totalRTTs())/n, "rtts/op")
		b.ReportMetric(float64(st.readRTTs.Load())/n, "ro_rtts/op")
		b.ReportMetric(float64(st.writeRTTs.Load())/n, "rw_rtts/op")
		b.ReportMetric(float64(db.queries.Load())/n, "queries/op")
		b.ReportMetric(float64(db.securityPolicyQueries.Load())/n, "sec_policy_q/op")
	}

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("GetPlatformProviderPolicy/Before_RW_WithTx_3RTTs", func(b *testing.B) {
				db, st := newBenchStore(rtt.delay, nil)
				b.ResetTimer()
				for b.Loop() {
					if _, err := legacyGetPlatformProviderPolicy(superCtx, st); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, st)
			})

			b.Run("GetPlatformProviderPolicy/After_RO_ReadBatch_1RTT", func(b *testing.B) {
				db, st := newBenchStore(rtt.delay, nil)
				svc := NewProviderPolicyService(st, nil, true, publicURL)
				b.ResetTimer()
				for b.Loop() {
					if _, err := svc.GetPlatformProviderPolicy(superCtx); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, st)
			})

			b.Run("ListTenantProvidersView_Gateway/Before_RW_WithScope_12RTTs", func(b *testing.B) {
				db, st := newBenchStore(rtt.delay, nil)
				b.ResetTimer()
				for b.Loop() {
					if _, err := legacyListTenantProvidersView(adminCtx, st); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, st)
			})

			b.Run("ListTenantProvidersView_Gateway/After_RO_ReadBatch_3RTTs", func(b *testing.B) {
				db, st := newBenchStore(rtt.delay, nil)
				svc := NewProviderPolicyService(st, nil, true, publicURL)
				b.ResetTimer()
				for b.Loop() {
					if _, err := svc.ListTenantProvidersView(adminCtx); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, st)
			})

			b.Run("ListTenantProvidersView_Direct/Before_RW_WithScope_9RTTs", func(b *testing.B) {
				db, st := newBenchStore(rtt.delay, func(db *providerPolicyReadFakeDB) {
					db.securityPolicy[tenantID] = ppMustJSON(b, map[string]any{"instance_model_gateway": false})
				})
				b.ResetTimer()
				for b.Loop() {
					if _, err := legacyListTenantProvidersView(adminCtx, st); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, st)
			})

			b.Run("ListTenantProvidersView_Direct/After_RO_ReadBatch_2RTTs", func(b *testing.B) {
				db, st := newBenchStore(rtt.delay, func(db *providerPolicyReadFakeDB) {
					db.securityPolicy[tenantID] = ppMustJSON(b, map[string]any{"instance_model_gateway": false})
				})
				svc := NewProviderPolicyService(st, nil, true, publicURL)
				b.ResetTimer()
				for b.Loop() {
					if _, err := svc.ListTenantProvidersView(adminCtx); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, st)
			})

			b.Run("GetMyProviderConfigs_WithRoutes/Before_RO_WithScope_14RTTs", func(b *testing.B) {
				db, st := newBenchStore(rtt.delay, nil)
				b.ResetTimer()
				for b.Loop() {
					if _, err := legacyGetMyProviderConfigs(memberCtx, st, true, publicURL, projectID); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, st)
			})

			b.Run("GetMyProviderConfigs_WithRoutes/After_RO_ReadBatch_3RTTs", func(b *testing.B) {
				db, st := newBenchStore(rtt.delay, nil)
				svc := NewProviderPolicyService(st, nil, true, publicURL)
				b.ResetTimer()
				for b.Loop() {
					if _, err := svc.GetMyProviderConfigs(memberCtx, projectID); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, st)
			})

			b.Run("GetMyProviderConfigs_NoRoutes/Before_RO_WithScope_9RTTs", func(b *testing.B) {
				db, st := newBenchStore(rtt.delay, func(db *providerPolicyReadFakeDB) {
					db.instanceModelRoutes[tenantID] = nil
				})
				b.ResetTimer()
				for b.Loop() {
					if _, err := legacyGetMyProviderConfigs(memberCtx, st, true, publicURL, projectID); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, st)
			})

			b.Run("GetMyProviderConfigs_NoRoutes/After_RO_ReadBatch_2RTTs", func(b *testing.B) {
				db, st := newBenchStore(rtt.delay, func(db *providerPolicyReadFakeDB) {
					db.instanceModelRoutes[tenantID] = nil
				})
				svc := NewProviderPolicyService(st, nil, true, publicURL)
				b.ResetTimer()
				for b.Loop() {
					if _, err := svc.GetMyProviderConfigs(memberCtx, projectID); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				reportMetrics(b, db, st)
			})
		})
	}
}
