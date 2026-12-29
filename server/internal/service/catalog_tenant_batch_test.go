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
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type catalogStringRows struct {
	rows []string
	idx  int
}

func (*catalogStringRows) Close()                                       {}
func (*catalogStringRows) Err() error                                   { return nil }
func (*catalogStringRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*catalogStringRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*catalogStringRows) RawValues() [][]byte                          { return nil }
func (*catalogStringRows) Conn() *pgx.Conn                              { return nil }
func (*catalogStringRows) TypeMap() *pgtype.Map                         { return nil }
func (r *catalogStringRows) Next() bool                                 { r.idx++; return r.idx < len(r.rows) }
func (r *catalogStringRows) Values() ([]any, error)                     { return nil, nil }
func (r *catalogStringRows) Scan(dest ...any) error {
	*dest[0].(*string) = r.rows[r.idx]
	return nil
}

type catalogTenantFakeDB struct {
	mu sync.Mutex

	agents         []sqlc.AgentDefinition
	tenantAgents   []sqlc.TenantAgent
	agentVersions  []sqlc.AgentVersion
	rawPolicy      []byte
	defaultRuntime *sqlc.RuntimeVersion
	cliOverrides   []sqlc.RuntimeCliOverride

	legacyProviderTypes []string
	instanceRoutes      []sqlc.ListInstanceModelRoutesRow
	routeProviders      []sqlc.ListModelRouteProvidersRow
	routeCatalogEntries []sqlc.ListModelRouteCatalogEntriesRow
	routeAccounts       []sqlc.ListModelRouteAccountsRow

	listAgentsErr       error
	listTenantAgentsErr error
	listVersionsErr     error
	getPolicyErr        error
	getRuntimeErr       error
	listOverridesErr    error
	listLegacyTypesErr  error
	listRoutesErr       error
	listProvidersErr    error
	listEntriesErr      error
	listAccountsErr     error

	skipHistory bool

	queries       atomic.Int64
	sqlNames      []string
	tenantIDArgs  []string
	providerIDArg [][]string
	upserted      []sqlc.UpsertTenantAgentParams
	lockedTenants []string
	auditActions  []string
	clearedAgents int64
}

func catalogSQLName(query string) string {
	line, _, _ := strings.Cut(query, "\n")
	line = strings.TrimPrefix(line, "-- name: ")
	name, _, _ := strings.Cut(line, " ")
	return strings.TrimSpace(name)
}

func (db *catalogTenantFakeDB) recordSQL(query string) string {
	db.queries.Add(1)
	name := catalogSQLName(query)
	if !db.skipHistory {
		db.mu.Lock()
		db.sqlNames = append(db.sqlNames, name)
		db.mu.Unlock()
	}
	return name
}

func (db *catalogTenantFakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	name := db.recordSQL(query)
	switch name {
	case "LockTenantSettings":
		if !db.skipHistory && len(args) > 0 {
			db.mu.Lock()
			db.lockedTenants = append(db.lockedTenants, fmt.Sprint(args[0]))
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("SELECT 1"), nil
	case "InsertAuditLog":
		if !db.skipHistory && len(args) >= 8 {
			db.mu.Lock()
			db.auditActions = append(db.auditActions, fmt.Sprint(args[7]))
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case "ClearTenantResolvedAgentVersion":
		return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", db.clearedAgents)), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec %q: %s", name, query)
	}
}

func (db *catalogTenantFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	name := db.recordSQL(query)
	switch name {
	case "ListAgentDefinitions":
		if db.listAgentsErr != nil {
			return nil, db.listAgentsErr
		}
		return &structRows[sqlc.AgentDefinition]{rows: slices.Clone(db.agents), idx: -1}, nil

	case "ListTenantAgents":
		if !db.skipHistory && len(args) > 0 {
			db.mu.Lock()
			db.tenantIDArgs = append(db.tenantIDArgs, fmt.Sprint(args[0]))
			db.mu.Unlock()
		}
		if db.listTenantAgentsErr != nil {
			return nil, db.listTenantAgentsErr
		}
		return &structRows[sqlc.TenantAgent]{rows: slices.Clone(db.tenantAgents), idx: -1}, nil

	case "ListAllAgentVersions":
		if db.listVersionsErr != nil {
			return nil, db.listVersionsErr
		}
		return &structRows[sqlc.AgentVersion]{rows: slices.Clone(db.agentVersions), idx: -1}, nil

	case "ListAgentVersions":
		agentID := fmt.Sprint(args[0])
		var out []sqlc.AgentVersion
		for _, v := range db.agentVersions {
			if v.AgentID == agentID {
				out = append(out, v)
			}
		}
		return &structRows[sqlc.AgentVersion]{rows: out, idx: -1}, nil

	case "ListRuntimeCLIOverrides":
		if db.listOverridesErr != nil {
			return nil, db.listOverridesErr
		}
		return &structRows[sqlc.RuntimeCliOverride]{rows: slices.Clone(db.cliOverrides), idx: -1}, nil

	case "ListTenantModelProviderTypes":
		if !db.skipHistory && len(args) > 0 {
			db.mu.Lock()
			db.tenantIDArgs = append(db.tenantIDArgs, fmt.Sprint(args[0]))
			db.mu.Unlock()
		}
		if db.listLegacyTypesErr != nil {
			return nil, db.listLegacyTypesErr
		}
		return &catalogStringRows{rows: slices.Clone(db.legacyProviderTypes), idx: -1}, nil

	case "ListInstanceModelRoutes":
		if !db.skipHistory && len(args) > 0 {
			db.mu.Lock()
			db.tenantIDArgs = append(db.tenantIDArgs, fmt.Sprint(args[0]))
			db.mu.Unlock()
		}
		if db.listRoutesErr != nil {
			return nil, db.listRoutesErr
		}
		return &structRows[sqlc.ListInstanceModelRoutesRow]{rows: slices.Clone(db.instanceRoutes), idx: -1}, nil

	case "ListModelRouteProviders":
		if !db.skipHistory && len(args) >= 2 {
			db.mu.Lock()
			db.tenantIDArgs = append(db.tenantIDArgs, fmt.Sprint(args[0]))
			if pids, ok := args[1].([]string); ok {
				db.providerIDArg = append(db.providerIDArg, slices.Clone(pids))
			}
			db.mu.Unlock()
		}
		if db.listProvidersErr != nil {
			return nil, db.listProvidersErr
		}
		return &structRows[sqlc.ListModelRouteProvidersRow]{rows: slices.Clone(db.routeProviders), idx: -1}, nil

	case "ListModelRouteCatalogEntries":
		if !db.skipHistory && len(args) >= 2 {
			db.mu.Lock()
			db.tenantIDArgs = append(db.tenantIDArgs, fmt.Sprint(args[0]))
			if pids, ok := args[1].([]string); ok {
				db.providerIDArg = append(db.providerIDArg, slices.Clone(pids))
			}
			db.mu.Unlock()
		}
		if db.listEntriesErr != nil {
			return nil, db.listEntriesErr
		}
		return &structRows[sqlc.ListModelRouteCatalogEntriesRow]{rows: slices.Clone(db.routeCatalogEntries), idx: -1}, nil

	case "ListModelRouteAccounts":
		if !db.skipHistory && len(args) >= 2 {
			db.mu.Lock()
			db.tenantIDArgs = append(db.tenantIDArgs, fmt.Sprint(args[0]))
			if pids, ok := args[1].([]string); ok {
				db.providerIDArg = append(db.providerIDArg, slices.Clone(pids))
			}
			db.mu.Unlock()
		}
		if db.listAccountsErr != nil {
			return nil, db.listAccountsErr
		}
		return &structRows[sqlc.ListModelRouteAccountsRow]{rows: slices.Clone(db.routeAccounts), idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query %q: %s", name, query)
	}
}

func (db *catalogTenantFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	name := db.recordSQL(query)
	switch name {
	case "GetTenantSecurityPolicy":
		if !db.skipHistory && len(args) > 0 {
			db.mu.Lock()
			db.tenantIDArgs = append(db.tenantIDArgs, fmt.Sprint(args[0]))
			db.mu.Unlock()
		}
		if db.getPolicyErr != nil {
			return errRow{err: db.getPolicyErr}
		}
		raw := append([]byte(nil), db.rawPolicy...)
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = raw
			return nil
		}}

	case "GetDefaultRuntimeVersion":
		if db.getRuntimeErr != nil {
			return errRow{err: db.getRuntimeErr}
		}
		if db.defaultRuntime == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		rv := *db.defaultRuntime
		return funcRow{scan: func(dest ...any) error {
			return scanStructFields(rv, dest...)
		}}

	case "GetAgentDefinition":
		ref := fmt.Sprint(args[0])
		for _, a := range db.agents {
			if a.ID == ref || a.Key == ref {
				agent := a
				return funcRow{scan: func(dest ...any) error {
					return scanStructFields(agent, dest...)
				}}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case "GetTenantAgent":
		tenantID := fmt.Sprint(args[0])
		agentID := fmt.Sprint(args[1])
		for _, ta := range db.tenantAgents {
			if ta.TenantID == tenantID && ta.AgentID == agentID {
				row := ta
				return funcRow{scan: func(dest ...any) error {
					return scanStructFields(row, dest...)
				}}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case "UpsertTenantAgent":
		row := sqlc.TenantAgent{
			TenantID:        fmt.Sprint(args[0]),
			AgentID:         fmt.Sprint(args[1]),
			Enabled:         args[2].(bool),
			PinnedVersionID: args[3].(pgtype.Text),
			UpdatedBy:       args[4].(pgtype.Text),
			Channel:         fmt.Sprint(args[5]),
			VersionRange:    fmt.Sprint(args[6]),
			UpgradePolicy:   fmt.Sprint(args[7]),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.upserted = append(db.upserted, sqlc.UpsertTenantAgentParams{
				TenantID:        row.TenantID,
				AgentID:         row.AgentID,
				Enabled:         row.Enabled,
				PinnedVersionID: row.PinnedVersionID,
				UpdatedBy:       row.UpdatedBy,
				Channel:         row.Channel,
				VersionRange:    row.VersionRange,
				UpgradePolicy:   row.UpgradePolicy,
			})
			replaced := false
			for i := range db.tenantAgents {
				if db.tenantAgents[i].TenantID == row.TenantID && db.tenantAgents[i].AgentID == row.AgentID {
					db.tenantAgents[i] = row
					replaced = true
					break
				}
			}
			if !replaced {
				db.tenantAgents = append(db.tenantAgents, row)
			}
			db.mu.Unlock()
		}
		return funcRow{scan: func(dest ...any) error {
			return scanStructFields(row, dest...)
		}}

	case "GetAgentVersion":
		agentID := fmt.Sprint(args[0])
		ver := fmt.Sprint(args[1])
		for _, v := range db.agentVersions {
			if v.AgentID == agentID && v.Version == ver {
				row := v
				return funcRow{scan: func(dest ...any) error {
					return scanStructFields(row, dest...)
				}}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case "GetTenantProvider":
		return errRow{err: pgx.ErrNoRows}

	case "UpsertTenantProvider":
		row := sqlc.TenantProvider{
			TenantID: fmt.Sprint(args[0]),
			Driver:   fmt.Sprint(args[1]),
			AcpKey:   fmt.Sprint(args[2]),
			Enabled:  args[3].(bool),
		}
		return funcRow{scan: func(dest ...any) error {
			return scanStructFields(row, dest...)
		}}

	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow %q: %s", name, query)}
	}
}

type catalogTenantStore struct {
	db          *catalogTenantFakeDB
	enableTx    bool
	rttDelay    time.Duration
	skipHistory bool

	mu               sync.Mutex
	withScopeScopes  []store.Scope
	withScopeTxScope []store.Scope
	batchSizes       []int
	batchQueryNames  [][]string
	directQueryNames []string
	openBatches      atomic.Int64
	closedBatches    atomic.Int64
	lastTx           *catalogBatchTx

	withScopeCalls   atomic.Int64
	withScopeTxCalls atomic.Int64
	sentBatches      atomic.Int64
	directQueries    atomic.Int64
	queryStages      atomic.Int64
	rtts             atomic.Int64
}

func (s *catalogTenantStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *catalogTenantStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *catalogTenantStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *catalogTenantStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&catalogDirectDBTX{store: s}))
	s.addRTT(1)
	return err
}

func (s *catalogTenantStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withScopeTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeTxScope = append(s.withScopeTxScope, scope)
		s.mu.Unlock()
	}
	s.addRTT(2)
	var err error
	if s.enableTx {
		savedAgents := slices.Clone(s.db.tenantAgents)
		savedUpserted := slices.Clone(s.db.upserted)
		tx := &catalogBatchTx{store: s}
		s.mu.Lock()
		s.lastTx = tx
		s.mu.Unlock()
		err = fn(sqlc.New(tx), tx)
		if err != nil {
			s.db.mu.Lock()
			s.db.tenantAgents = savedAgents
			s.db.upserted = savedUpserted
			s.db.mu.Unlock()
		}
	} else {
		err = fn(sqlc.New(&catalogDirectDBTX{store: s}), nil)
	}
	s.addRTT(1)
	return err
}

type catalogDirectDBTX struct {
	store *catalogTenantStore
}

func (d *catalogDirectDBTX) onDirect(query string) {
	d.store.directQueries.Add(1)
	d.store.queryStages.Add(1)
	d.store.addRTT(1)
	if !d.store.skipHistory {
		d.store.mu.Lock()
		d.store.directQueryNames = append(d.store.directQueryNames, catalogSQLName(query))
		d.store.mu.Unlock()
	}
}

func (d *catalogDirectDBTX) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	d.onDirect(query)
	return d.store.db.Exec(ctx, query, args...)
}

func (d *catalogDirectDBTX) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	d.onDirect(query)
	return d.store.db.Query(ctx, query, args...)
}

func (d *catalogDirectDBTX) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	d.onDirect(query)
	return d.store.db.QueryRow(ctx, query, args...)
}

type catalogBatchTx struct {
	pgx.Tx
	store *catalogTenantStore
}

func (t *catalogBatchTx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	return (&catalogDirectDBTX{store: t.store}).Exec(ctx, query, args...)
}

func (t *catalogBatchTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return (&catalogDirectDBTX{store: t.store}).Query(ctx, query, args...)
}

func (t *catalogBatchTx) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return (&catalogDirectDBTX{store: t.store}).QueryRow(ctx, query, args...)
}

func (t *catalogBatchTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.store.sentBatches.Add(1)
	t.store.queryStages.Add(1)
	t.store.openBatches.Add(1)
	t.store.addRTT(1)
	if !t.store.skipHistory {
		names := make([]string, 0, len(b.QueuedQueries))
		for _, qq := range b.QueuedQueries {
			names = append(names, catalogSQLName(qq.SQL))
		}
		t.store.mu.Lock()
		t.store.batchSizes = append(t.store.batchSizes, b.Len())
		t.store.batchQueryNames = append(t.store.batchQueryNames, names)
		t.store.mu.Unlock()
	}
	return &catalogBatchResults{
		ctx:     ctx,
		store:   t.store,
		queries: b.QueuedQueries,
	}
}

type catalogBatchResults struct {
	pgx.BatchResults
	ctx     context.Context
	store   *catalogTenantStore
	queries []*pgx.QueuedQuery
	idx     int
	closed  bool
}

func (r *catalogBatchResults) nextQuery() (*pgx.QueuedQuery, error) {
	if r.idx >= len(r.queries) {
		return nil, fmt.Errorf("batch replay consumed more queries than queued (%d)", len(r.queries))
	}
	qq := r.queries[r.idx]
	r.idx++
	return qq, nil
}

func (r *catalogBatchResults) Exec() (pgconn.CommandTag, error) {
	qq, err := r.nextQuery()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.store.db.Exec(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *catalogBatchResults) Query() (pgx.Rows, error) {
	qq, err := r.nextQuery()
	if err != nil {
		return nil, err
	}
	return r.store.db.Query(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *catalogBatchResults) QueryRow() pgx.Row {
	qq, err := r.nextQuery()
	if err != nil {
		return errRow{err: err}
	}
	return r.store.db.QueryRow(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *catalogBatchResults) Close() error {
	if !r.closed {
		r.closed = true
		r.store.closedBatches.Add(1)
	}
	return nil
}

func catalogTenantAdminCtx(tenantID, userID string) context.Context {
	return tenant.With(
		auth.WithIdentity(context.Background(), auth.Identity{UserID: userID}),
		tenant.Scope{TenantID: tenantID, Role: authz.TenantAdmin},
	)
}

func mustCatalogJSON(tb testing.TB, v any) []byte {
	tb.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		tb.Fatalf("marshal json: %v", err)
	}
	return raw
}

func sampleCatalogTenantFixture(tb testing.TB, gatewayMode bool) *catalogTenantFakeDB {
	tb.Helper()
	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC), Valid: true}
	codexPkg := mustCatalogJSON(tb, domain.AgentPackages{
		NPM:       "@openai/codex@2.1.0",
		Integrity: "sha512-" + strings.Repeat("A", 86) + "==",
	})
	overridePkg := mustCatalogJSON(tb, domain.AgentPackages{
		NPM:       "@openai/codex@2.2.0",
		Integrity: "sha512-" + strings.Repeat("B", 86) + "==",
	})
	qwenPkg := mustCatalogJSON(tb, domain.AgentPackages{
		NPM:       "@qwen-code/qwen-code@1.5.0",
		Integrity: "sha512-" + strings.Repeat("C", 86) + "==",
	})

	rawPolicy := []byte(`{"instance_model_gateway":false}`)
	if gatewayMode {
		rawPolicy = []byte(`{"instance_model_gateway":true}`)
	}

	return &catalogTenantFakeDB{
		agents: []sqlc.AgentDefinition{
			{
				ID:               "agt_codex",
				Key:              "codex",
				DisplayName:      "Codex",
				T3Provider:       "codex",
				Kind:             domain.AgentKindBuiltin,
				EnabledByDefault: true,
				VersionPolicy:    []byte(`{"range":">=2.0.0"}`),
				CreatedAt:        now,
				UpdatedAt:        now,
			},
			{
				ID:               "agt_qwen",
				Key:              domain.QwenCodeKey,
				DisplayName:      "Qwen Code",
				Kind:             domain.AgentKindACP,
				EnabledByDefault: false,
				Acp:              mustCatalogJSON(tb, domain.ACPSpec{ModelProviderType: "anthropic"}),
				VersionPolicy:    []byte(`{}`),
				CreatedAt:        now,
				UpdatedAt:        now,
			},
			{
				ID:               "agt_openai_acp",
				Key:              "openai-acp",
				DisplayName:      "OpenAI ACP",
				Kind:             domain.AgentKindACP,
				EnabledByDefault: false,
				Acp:              mustCatalogJSON(tb, domain.ACPSpec{ModelProviderType: "openai"}),
				VersionPolicy:    []byte(`{}`),
				CreatedAt:        now,
				UpdatedAt:        now,
			},
		},
		tenantAgents: []sqlc.TenantAgent{
			{
				TenantID:      "tnt_1",
				AgentID:       "agt_codex",
				Enabled:       true,
				Channel:       "stable",
				UpgradePolicy: domain.TenantAgentUpgradeKeep,
				CreatedAt:     now,
				UpdatedAt:     now,
			},
			{
				TenantID:      "tnt_1",
				AgentID:       "agt_qwen",
				Enabled:       true,
				Channel:       "stable",
				UpgradePolicy: domain.TenantAgentUpgradeKeep,
				CreatedAt:     now,
				UpdatedAt:     now,
			},
		},
		agentVersions: []sqlc.AgentVersion{
			{
				ID:        "av_codex_210",
				AgentID:   "agt_codex",
				Version:   "2.1.0",
				Status:    domain.AgentVersionPublished,
				Channel:   pgtype.Text{String: "stable", Valid: true},
				Packages:  codexPkg,
				CreatedAt: now,
				UpdatedAt: now,
			},
			{
				ID:        "av_qwen_150",
				AgentID:   "agt_qwen",
				Version:   "1.5.0",
				Status:    domain.AgentVersionPublished,
				Channel:   pgtype.Text{String: "stable", Valid: true},
				Packages:  qwenPkg,
				CreatedAt: now,
				UpdatedAt: now,
			},
		},
		rawPolicy: rawPolicy,
		defaultRuntime: &sqlc.RuntimeVersion{
			ID:               "rt_1",
			Version:          "1.10.0",
			Status:           domain.RuntimePublished,
			IsDefault:        true,
			InstalledClis:    []byte(`{"codex":"2.0.0"}`),
			AgentConstraints: []byte(`{"codex":"<3.0.0"}`),
			CreatedAt:        now,
			UpdatedAt:        now,
		},
		cliOverrides: []sqlc.RuntimeCliOverride{
			{
				ID:        "ovr_codex_220",
				Driver:    domain.ProviderDriverCodex,
				Version:   "2.2.0",
				Packages:  overridePkg,
				Status:    domain.CLIOverrideStatusPublished,
				CreatedAt: now,
				UpdatedAt: now,
			},
		},
		legacyProviderTypes: []string{"anthropic"},
		instanceRoutes: []sqlc.ListInstanceModelRoutesRow{
			{
				RouteGroupID: "rg_1",
				Name:         "Claude Route",
				ModelSlug:    "claude-sonnet",
				MembersSnapshot: mustCatalogJSON(tb, []domain.RouteMember{
					{ProviderID: "prov_anth", BackendModel: "claude-sonnet-4", Protocol: "anthropic"},
					{ProviderID: "prov_anth", BackendModel: "claude-sonnet-4", Protocol: "anthropic"},
					{ProviderID: "prov_no_acct", BackendModel: "gpt-5", Protocol: "chat"},
					{ProviderID: "prov_disabled", BackendModel: "gpt-5", Protocol: "chat"},
				}),
			},
		},
		routeProviders: []sqlc.ListModelRouteProvidersRow{
			{
				ID:               "prov_anth",
				Name:             "Anthropic",
				PluginKey:        domain.GatewayPluginOpenGent,
				ProviderKind:     domain.GatewayKindNative,
				AnthropicBaseUrl: "https://api.anthropic.com",
				Status:           domain.GatewayStatusActive,
			},
			{
				ID:           "prov_no_acct",
				Name:         "OpenAI Missing Account",
				PluginKey:    domain.GatewayPluginOpenGent,
				ProviderKind: domain.GatewayKindNative,
				ChatBaseUrl:  "https://api.openai.com/v1",
				Status:       domain.GatewayStatusActive,
			},
			{
				ID:           "prov_disabled",
				Name:         "Disabled OpenAI",
				PluginKey:    domain.GatewayPluginOpenGent,
				ProviderKind: domain.GatewayKindNative,
				ChatBaseUrl:  "https://api.openai.com/v1",
				Status:       "disabled",
			},
		},
		routeCatalogEntries: []sqlc.ListModelRouteCatalogEntriesRow{
			{
				ID:           "mce_1",
				ProviderID:   "prov_anth",
				BackendModel: "claude-sonnet-4",
				Protocols:    []string{"anthropic"},
			},
			{
				ID:           "mce_2",
				ProviderID:   "prov_no_acct",
				BackendModel: "gpt-5",
				Protocols:    []string{"chat"},
			},
			{
				ID:           "mce_3",
				ProviderID:   "prov_disabled",
				BackendModel: "gpt-5",
				Protocols:    []string{"chat"},
			},
		},
		routeAccounts: []sqlc.ListModelRouteAccountsRow{
			{
				ID:         "acct_anth",
				ProviderID: "prov_anth",
				AuthKind:   "api_key",
			},
			{
				ID:         "acct_disabled",
				ProviderID: "prov_disabled",
				AuthKind:   "api_key",
			},
		},
	}
}

func catalogTenantModes() []struct {
	name     string
	enableTx bool
} {
	return []struct {
		name     string
		enableTx bool
	}{
		{name: "BatchedTx", enableTx: true},
		{name: "FallbackNilTx", enableTx: false},
	}
}

func assertCatalogReadScope(t *testing.T, st *catalogTenantStore, wantTenantID, wantUserID string) {
	t.Helper()
	wantScope := store.Scope{
		TenantID:       wantTenantID,
		UserID:         wantUserID,
		ReadOnly:       true,
		RepeatableRead: true,
	}
	if st.withScopeCalls.Load() != 0 {
		t.Fatalf("withScopeCalls = %d, want 0 (ListTenantAgents must use WithScopeTx)", st.withScopeCalls.Load())
	}
	if st.withScopeTxCalls.Load() != 1 {
		t.Fatalf("withScopeTxCalls = %d, want 1", st.withScopeTxCalls.Load())
	}
	if len(st.withScopeTxScope) != 1 || st.withScopeTxScope[0] != wantScope {
		t.Fatalf("WithScopeTx scope = %+v, want [%+v]", st.withScopeTxScope, wantScope)
	}
	if st.openBatches.Load() != st.closedBatches.Load() {
		t.Fatalf("openBatches=%d != closedBatches=%d (BatchResults leaked)", st.openBatches.Load(), st.closedBatches.Load())
	}
}

func TestCatalogListTenantAgents_GatewayModeParityAndStaging(t *testing.T) {
	t.Parallel()

	ctx := catalogTenantAdminCtx("tnt_1", "usr_admin")
	var results [][]TenantAgentView

	for _, mode := range catalogTenantModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := sampleCatalogTenantFixture(t, true)
			st := &catalogTenantStore{db: db, enableTx: mode.enableTx}
			svc := NewCatalogService(st, nil, nil)

			got, err := svc.ListTenantAgents(ctx)
			if err != nil {
				t.Fatalf("ListTenantAgents: %v", err)
			}
			assertCatalogReadScope(t, st, "tnt_1", "usr_admin")

			if db.queries.Load() != 10 {
				t.Fatalf("total queries = %d, want 10", db.queries.Load())
			}
			if len(got) != 3 {
				t.Fatalf("len(views) = %d, want 3", len(got))
			}

			byKey := map[string]TenantAgentView{}
			for _, v := range got {
				byKey[v.Agent.Key] = v
			}
			if v := byKey["codex"]; !v.Enabled || v.ImageVersion != "2.0.0" || v.EffectiveVersion != "2.2.0" || v.EffectiveSource != domain.VersionSourceOverride {
				t.Fatalf("unexpected codex view: %+v", v)
			}
			if v := byKey[domain.QwenCodeKey]; !v.Enabled || v.RequiredProviderType != "anthropic" || !v.ProviderAvailable || v.EffectiveVersion != "1.5.0" {
				t.Fatalf("unexpected qwen view: %+v", v)
			}
			if v := byKey["openai-acp"]; v.Enabled || v.RequiredProviderType != "openai" || !v.ProviderAvailable {
				t.Fatalf("unexpected openai-acp view: %+v", v)
			}

			wantProviderIDs := []string{"prov_anth", "prov_no_acct", "prov_disabled"}
			if len(db.providerIDArg) != 3 {
				t.Fatalf("expected 3 Batch-3 providerID queries, got %d", len(db.providerIDArg))
			}
			for i, gotIDs := range db.providerIDArg {
				if !reflect.DeepEqual(gotIDs, wantProviderIDs) {
					t.Fatalf("Batch 3 query[%d] providerIDs = %v, want %v", i, gotIDs, wantProviderIDs)
				}
			}

			if mode.enableTx {
				if st.sentBatches.Load() != 2 {
					t.Fatalf("sentBatches = %d, want 2", st.sentBatches.Load())
				}
				if st.directQueries.Load() != 1 {
					t.Fatalf("directQueries = %d, want 1", st.directQueries.Load())
				}
				if st.queryStages.Load() != 3 {
					t.Fatalf("queryStages = %d, want 3", st.queryStages.Load())
				}
				if st.rtts.Load() != 6 {
					t.Fatalf("rtts = %d, want 6 (BeginTx + set_config + 3 stages + Commit)", st.rtts.Load())
				}
				if !reflect.DeepEqual(st.batchSizes, []int{6, 3}) {
					t.Fatalf("batchSizes = %v, want [6 3]", st.batchSizes)
				}
				wantBatch1 := []string{
					"ListAgentDefinitions",
					"ListTenantAgents",
					"ListAllAgentVersions",
					"GetTenantSecurityPolicy",
					"GetDefaultRuntimeVersion",
					"ListRuntimeCLIOverrides",
				}
				wantBatch3 := []string{
					"ListModelRouteProviders",
					"ListModelRouteCatalogEntries",
					"ListModelRouteAccounts",
				}
				if !reflect.DeepEqual(st.batchQueryNames[0], wantBatch1) {
					t.Fatalf("Batch 1 queries = %v, want %v", st.batchQueryNames[0], wantBatch1)
				}
				if !reflect.DeepEqual(st.directQueryNames, []string{"ListInstanceModelRoutes"}) {
					t.Fatalf("Stage 2 direct queries = %v, want [ListInstanceModelRoutes]", st.directQueryNames)
				}
				if !reflect.DeepEqual(st.batchQueryNames[1], wantBatch3) {
					t.Fatalf("Batch 3 queries = %v, want %v", st.batchQueryNames[1], wantBatch3)
				}
			} else {
				if st.sentBatches.Load() != 0 {
					t.Fatalf("sentBatches = %d, want 0 in fallback mode", st.sentBatches.Load())
				}
				if st.directQueries.Load() != 10 {
					t.Fatalf("directQueries = %d, want 10 in fallback mode", st.directQueries.Load())
				}
			}
			results = append(results, got)
		})
	}
	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("batched vs fallback output mismatch:\nbatched=%+v\nfallback=%+v", results[0], results[1])
	}
}

func TestCatalogListTenantAgents_GatewayModeSkipsBatch3WhenEmpty(t *testing.T) {
	t.Parallel()

	ctx := catalogTenantAdminCtx("tnt_1", "usr_admin")
	cases := []struct {
		name   string
		routes []sqlc.ListInstanceModelRoutesRow
	}{
		{name: "EmptyRoutes", routes: nil},
		{
			name: "EmptyProviderIDs",
			routes: []sqlc.ListInstanceModelRoutesRow{
				{RouteGroupID: "rg_empty", Name: "Empty", ModelSlug: "empty", MembersSnapshot: []byte(`[]`)},
			},
		},
	}

	for _, tc := range cases {
		for _, mode := range catalogTenantModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				t.Parallel()
				db := sampleCatalogTenantFixture(t, true)
				db.instanceRoutes = tc.routes
				st := &catalogTenantStore{db: db, enableTx: mode.enableTx}
				svc := NewCatalogService(st, nil, nil)

				got, err := svc.ListTenantAgents(ctx)
				if err != nil {
					t.Fatalf("ListTenantAgents: %v", err)
				}
				assertCatalogReadScope(t, st, "tnt_1", "usr_admin")
				if db.queries.Load() != 7 {
					t.Fatalf("total queries = %d, want 7 (Batch 3 must be skipped)", db.queries.Load())
				}
				for _, qn := range db.sqlNames {
					if qn == "ListModelRouteProviders" || qn == "ListModelRouteCatalogEntries" || qn == "ListModelRouteAccounts" {
						t.Fatalf("unexpected Batch 3 query %q when routes/providers empty", qn)
					}
				}
				if mode.enableTx {
					if !reflect.DeepEqual(st.batchSizes, []int{6}) {
						t.Fatalf("batchSizes = %v, want [6]", st.batchSizes)
					}
					if st.queryStages.Load() != 2 {
						t.Fatalf("queryStages = %d, want 2", st.queryStages.Load())
					}
					if st.rtts.Load() != 5 {
						t.Fatalf("rtts = %d, want 5 (BeginTx + set_config + 2 stages + Commit)", st.rtts.Load())
					}
				}
				for _, v := range got {
					if v.Agent.Kind == domain.AgentKindACP && v.ProviderAvailable {
						t.Fatalf("expected ACP agent %s ProviderAvailable=false when no gateway routes", v.Agent.Key)
					}
				}
			})
		}
	}
}

func TestCatalogListTenantAgents_GatewayAccountAndExternalConnectorFiltering(t *testing.T) {
	t.Parallel()

	ctx := catalogTenantAdminCtx("tnt_1", "usr_admin")

	t.Run("ExcludesInactiveAndNoAccountNativeProviders", func(t *testing.T) {
		t.Parallel()
		for _, mode := range catalogTenantModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := sampleCatalogTenantFixture(t, true)
				db.routeAccounts = []sqlc.ListModelRouteAccountsRow{
					{ID: "acct_disabled", ProviderID: "prov_disabled", AuthKind: "api_key"},
				}
				st := &catalogTenantStore{db: db, enableTx: mode.enableTx}
				svc := NewCatalogService(st, nil, nil)

				got, err := svc.ListTenantAgents(ctx)
				if err != nil {
					t.Fatalf("ListTenantAgents: %v", err)
				}
				for _, v := range got {
					if v.Agent.Kind == domain.AgentKindACP && v.ProviderAvailable {
						t.Fatalf("expected %s ProviderAvailable=false when all active native providers lack accounts", v.Agent.Key)
					}
				}
			})
		}
	})

	t.Run("AllowsExternalConnectorWithoutAccount", func(t *testing.T) {
		t.Parallel()
		for _, mode := range catalogTenantModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := sampleCatalogTenantFixture(t, true)
				db.routeAccounts = nil
				db.routeProviders[1].ProviderKind = domain.GatewayKindExternal
				db.routeProviders[1].InferenceBaseUrl = "https://connector.example.com/v1"
				st := &catalogTenantStore{db: db, enableTx: mode.enableTx}
				svc := NewCatalogService(st, nil, nil)

				got, err := svc.ListTenantAgents(ctx)
				if err != nil {
					t.Fatalf("ListTenantAgents: %v", err)
				}
				for _, v := range got {
					if v.Agent.Key == "openai-acp" && !v.ProviderAvailable {
						t.Fatalf("expected openai-acp ProviderAvailable=true via external connector")
					}
				}
			})
		}
	})
}

func TestCatalogListTenantAgents_LegacyModeSkipsGatewayQueries(t *testing.T) {
	t.Parallel()

	ctx := catalogTenantAdminCtx("tnt_1", "usr_admin")
	var results [][]TenantAgentView

	for _, mode := range catalogTenantModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := sampleCatalogTenantFixture(t, false)
			st := &catalogTenantStore{db: db, enableTx: mode.enableTx}
			svc := NewCatalogService(st, nil, nil)

			got, err := svc.ListTenantAgents(ctx)
			if err != nil {
				t.Fatalf("ListTenantAgents: %v", err)
			}
			assertCatalogReadScope(t, st, "tnt_1", "usr_admin")

			if db.queries.Load() != 7 {
				t.Fatalf("total queries = %d, want 7", db.queries.Load())
			}
			for _, qn := range db.sqlNames {
				if qn == "ListInstanceModelRoutes" || qn == "ListModelRouteProviders" || qn == "ListModelRouteCatalogEntries" || qn == "ListModelRouteAccounts" {
					t.Fatalf("gateway query %q must not run in legacy mode", qn)
				}
			}
			if !slices.Contains(db.sqlNames, "ListTenantModelProviderTypes") {
				t.Fatalf("expected ListTenantModelProviderTypes to run in legacy mode, got %v", db.sqlNames)
			}
			if mode.enableTx {
				if !reflect.DeepEqual(st.batchSizes, []int{6}) {
					t.Fatalf("batchSizes = %v, want [6]", st.batchSizes)
				}
				if !reflect.DeepEqual(st.directQueryNames, []string{"ListTenantModelProviderTypes"}) {
					t.Fatalf("directQueryNames = %v, want [ListTenantModelProviderTypes]", st.directQueryNames)
				}
				if st.queryStages.Load() != 2 {
					t.Fatalf("queryStages = %d, want 2", st.queryStages.Load())
				}
				if st.rtts.Load() != 5 {
					t.Fatalf("rtts = %d, want 5 (BeginTx + set_config + 2 stages + Commit)", st.rtts.Load())
				}
			}
			for _, v := range got {
				switch v.Agent.Key {
				case domain.QwenCodeKey:
					if !v.ProviderAvailable {
						t.Fatalf("expected qwen-code ProviderAvailable=true in legacy mode")
					}
				case "openai-acp":
					if v.ProviderAvailable {
						t.Fatalf("expected openai-acp ProviderAvailable=false in legacy mode")
					}
				}
			}
			results = append(results, got)
		})
	}
	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("legacy batched vs fallback mismatch:\nbatched=%+v\nfallback=%+v", results[0], results[1])
	}
}

func TestCatalogListTenantAgents_DefaultRuntimeFallbackParity(t *testing.T) {
	t.Parallel()

	ctx := catalogTenantAdminCtx("tnt_1", "usr_admin")
	cases := []struct {
		name string
		err  error
	}{
		{name: "ErrNoRows", err: pgx.ErrNoRows},
		{name: "NonErrNoRowsError", err: errors.New("synthetic runtime lookup error")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var results [][]TenantAgentView
			for _, mode := range catalogTenantModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := sampleCatalogTenantFixture(t, false)
					db.defaultRuntime = nil
					db.getRuntimeErr = tc.err
					st := &catalogTenantStore{db: db, enableTx: mode.enableTx}
					svc := NewCatalogService(st, nil, nil)

					got, err := svc.ListTenantAgents(ctx)
					if err != nil {
						t.Fatalf("ListTenantAgents must not fail when GetDefaultRuntimeVersion returns %v: %v", tc.err, err)
					}
					assertCatalogReadScope(t, st, "tnt_1", "usr_admin")
					if !slices.Contains(db.sqlNames, "ListRuntimeCLIOverrides") {
						t.Fatalf("ListRuntimeCLIOverrides must still run after GetDefaultRuntimeVersion error")
					}
					for _, v := range got {
						if v.Agent.Key == "codex" {
							if v.ImageVersion != "" {
								t.Fatalf("expected empty ImageVersion when default runtime missing, got %q", v.ImageVersion)
							}
							if v.EffectiveVersion != "2.2.0" || v.EffectiveSource != domain.VersionSourceOverride {
								t.Fatalf("unexpected codex version resolution without default runtime: %+v", v)
							}
						}
					}
					results = append(results, got)
				})
			}
			if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
				t.Fatalf("missing-runtime batched vs fallback mismatch:\nbatched=%+v\nfallback=%+v", results[0], results[1])
			}
		})
	}
}

func TestCatalogListTenantAgents_SecurityPolicyEdgeCases(t *testing.T) {
	t.Parallel()

	ctx := catalogTenantAdminCtx("tnt_1", "usr_admin")

	t.Run("MissingSecurityPolicy_ErrNoRows", func(t *testing.T) {
		t.Parallel()
		for _, mode := range catalogTenantModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := sampleCatalogTenantFixture(t, true)
				db.getPolicyErr = pgx.ErrNoRows
				st := &catalogTenantStore{db: db, enableTx: mode.enableTx}
				svc := NewCatalogService(st, nil, nil)

				got, err := svc.ListTenantAgents(ctx)
				if !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("err = %v, want errors.Is(_, pgx.ErrNoRows)", err)
				}
				if got != nil {
					t.Fatalf("expected nil result on error, got %+v", got)
				}
				if !strings.HasPrefix(err.Error(), "tenant agents: ") {
					t.Fatalf("unexpected wrap prefix: %q", err.Error())
				}
				assertCatalogReadScope(t, st, "tnt_1", "usr_admin")
				for _, qn := range db.sqlNames {
					if qn == "ListTenantModelProviderTypes" || qn == "ListInstanceModelRoutes" {
						t.Fatalf("Stage 2 query %q must not run when GetTenantSecurityPolicy fails", qn)
					}
				}
			})
		}
	})

	t.Run("EmptyPolicyBytesDefaultsToGatewayMode", func(t *testing.T) {
		t.Parallel()
		for _, raw := range [][]byte{nil, []byte(`{}`)} {
			for _, mode := range catalogTenantModes() {
				name := fmt.Sprintf("raw=%q/%s", string(raw), mode.name)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					db := sampleCatalogTenantFixture(t, true)
					db.rawPolicy = raw
					st := &catalogTenantStore{db: db, enableTx: mode.enableTx}
					svc := NewCatalogService(st, nil, nil)

					got, err := svc.ListTenantAgents(ctx)
					if err != nil {
						t.Fatalf("ListTenantAgents: %v", err)
					}
					if len(got) != 3 {
						t.Fatalf("len(views) = %d, want 3", len(got))
					}
					if !slices.Contains(db.sqlNames, "ListInstanceModelRoutes") {
						t.Fatalf("default security policy must enable gateway mode; queries=%v", db.sqlNames)
					}
				})
			}
		}
	})

	t.Run("InvalidSecurityPolicyJSON", func(t *testing.T) {
		t.Parallel()
		for _, mode := range catalogTenantModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := sampleCatalogTenantFixture(t, true)
				db.rawPolicy = []byte(`{invalid`)
				st := &catalogTenantStore{db: db, enableTx: mode.enableTx}
				svc := NewCatalogService(st, nil, nil)

				_, err := svc.ListTenantAgents(ctx)
				if err == nil || !strings.Contains(err.Error(), "parse security policy") {
					t.Fatalf("err = %v, want parse security policy error", err)
				}
				assertCatalogReadScope(t, st, "tnt_1", "usr_admin")
				for _, qn := range db.sqlNames {
					if qn == "ListTenantModelProviderTypes" || qn == "ListInstanceModelRoutes" {
						t.Fatalf("Stage 2 query %q must not run when security policy JSON is invalid", qn)
					}
				}
			})
		}
	})
}

func TestCatalogListTenantAgents_ErrorPriorityParity(t *testing.T) {
	t.Parallel()

	ctx := catalogTenantAdminCtx("tnt_1", "usr_admin")
	errAgents := errors.New("agents boom")
	errTenantAgents := errors.New("tenant agents boom")
	errVersions := errors.New("versions boom")
	errPolicy := errors.New("policy boom")
	errOverrides := errors.New("overrides boom")
	errLegacyTypes := errors.New("legacy types boom")
	errRoutes := errors.New("routes boom")
	errProviders := errors.New("providers boom")
	errEntries := errors.New("entries boom")
	errAccounts := errors.New("accounts boom")

	cases := []struct {
		name        string
		gatewayMode bool
		mutate      func(db *catalogTenantFakeDB)
		wantErr     error
		wantSubstr  string
		forbidSQL   []string
	}{
		{
			name:        "Batch1_AgentsBeatsTenantAgents",
			gatewayMode: true,
			mutate: func(db *catalogTenantFakeDB) {
				db.listAgentsErr = errAgents
				db.listTenantAgentsErr = errTenantAgents
			},
			wantErr:   errAgents,
			forbidSQL: []string{"ListInstanceModelRoutes", "ListTenantModelProviderTypes"},
		},
		{
			name:        "Batch1_TenantAgentsBeatsVersions",
			gatewayMode: true,
			mutate: func(db *catalogTenantFakeDB) {
				db.listTenantAgentsErr = errTenantAgents
				db.listVersionsErr = errVersions
			},
			wantErr:   errTenantAgents,
			forbidSQL: []string{"ListInstanceModelRoutes"},
		},
		{
			name:        "Batch1_VersionsBeatsPolicy",
			gatewayMode: true,
			mutate: func(db *catalogTenantFakeDB) {
				db.listVersionsErr = errVersions
				db.getPolicyErr = errPolicy
			},
			wantErr:   errVersions,
			forbidSQL: []string{"ListInstanceModelRoutes"},
		},
		{
			name:        "Batch1_PolicyBeatsOverrides",
			gatewayMode: true,
			mutate: func(db *catalogTenantFakeDB) {
				db.getPolicyErr = errPolicy
				db.listOverridesErr = errOverrides
			},
			wantErr:   errPolicy,
			forbidSQL: []string{"ListInstanceModelRoutes"},
		},
		{
			name:        "Batch1_OverridesStopsBeforeStage2",
			gatewayMode: true,
			mutate: func(db *catalogTenantFakeDB) {
				db.listOverridesErr = errOverrides
			},
			wantErr:   errOverrides,
			forbidSQL: []string{"ListInstanceModelRoutes", "ListModelRouteProviders"},
		},
		{
			name:        "Stage2_LegacyProviderTypesError",
			gatewayMode: false,
			mutate: func(db *catalogTenantFakeDB) {
				db.listLegacyTypesErr = errLegacyTypes
			},
			wantErr: errLegacyTypes,
		},
		{
			name:        "Stage2_GatewayRoutesErrorSkipsBatch3",
			gatewayMode: true,
			mutate: func(db *catalogTenantFakeDB) {
				db.listRoutesErr = errRoutes
			},
			wantErr:   errRoutes,
			forbidSQL: []string{"ListModelRouteProviders", "ListModelRouteCatalogEntries", "ListModelRouteAccounts"},
		},
		{
			name:        "Stage2_InvalidRouteMembersSkipsBatch3",
			gatewayMode: true,
			mutate: func(db *catalogTenantFakeDB) {
				db.instanceRoutes = []sqlc.ListInstanceModelRoutesRow{
					{RouteGroupID: "rg_bad", MembersSnapshot: []byte(`{bad`)},
				}
			},
			wantSubstr: "decode members of route group rg_bad",
			forbidSQL:  []string{"ListModelRouteProviders", "ListModelRouteCatalogEntries", "ListModelRouteAccounts"},
		},
		{
			name:        "Batch3_ProvidersBeatsEntriesAndAccounts",
			gatewayMode: true,
			mutate: func(db *catalogTenantFakeDB) {
				db.listProvidersErr = errProviders
				db.listEntriesErr = errEntries
				db.listAccountsErr = errAccounts
			},
			wantErr: errProviders,
		},
		{
			name:        "Batch3_EntriesBeatsAccounts",
			gatewayMode: true,
			mutate: func(db *catalogTenantFakeDB) {
				db.listEntriesErr = errEntries
				db.listAccountsErr = errAccounts
			},
			wantErr: errEntries,
		},
		{
			name:        "Batch3_AccountsError",
			gatewayMode: true,
			mutate: func(db *catalogTenantFakeDB) {
				db.listAccountsErr = errAccounts
			},
			wantErr: errAccounts,
		},
	}

	for _, tc := range cases {
		for _, mode := range catalogTenantModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				t.Parallel()
				db := sampleCatalogTenantFixture(t, tc.gatewayMode)
				tc.mutate(db)
				st := &catalogTenantStore{db: db, enableTx: mode.enableTx}
				svc := NewCatalogService(st, nil, nil)

				_, err := svc.ListTenantAgents(ctx)
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if tc.wantSubstr != "" && !strings.Contains(err.Error(), tc.wantSubstr) {
					t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSubstr)
				}
				assertCatalogReadScope(t, st, "tnt_1", "usr_admin")
				for _, forbidden := range tc.forbidSQL {
					if slices.Contains(db.sqlNames, forbidden) {
						t.Fatalf("forbidden query %q ran; executed=%v", forbidden, db.sqlNames)
					}
				}
			})
		}
	}
}

func TestCatalogListTenantAgents_AuthDeniedSkipsStore(t *testing.T) {
	t.Parallel()

	db := sampleCatalogTenantFixture(t, true)
	st := &catalogTenantStore{db: db, enableTx: true}
	svc := NewCatalogService(st, nil, nil)

	memberCtx := tenant.With(
		auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_member"}),
		tenant.Scope{TenantID: "tnt_1", Role: authz.Member},
	)
	if _, err := svc.ListTenantAgents(memberCtx); err == nil {
		t.Fatal("expected permission error for member role")
	}
	if st.withScopeTxCalls.Load() != 0 || st.withScopeCalls.Load() != 0 || db.queries.Load() != 0 {
		t.Fatalf("expected 0 store/db calls on auth failure, got withScopeTx=%d withScope=%d queries=%d",
			st.withScopeTxCalls.Load(), st.withScopeCalls.Load(), db.queries.Load())
	}
}

func TestCatalogUpdateTenantAgent_UnaffectedWritePath(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	db := sampleCatalogTenantFixture(t, false)
	st := &catalogTenantStore{db: db, enableTx: true}
	rec := audit.NewRecorder(clocktest.New(now))
	svc := NewCatalogService(st, rec, clocktest.New(now))

	ctx := catalogTenantAdminCtx("tnt_1", "usr_admin")
	channel := "beta"
	got, err := svc.UpdateTenantAgent(ctx, "codex", TenantAgentUpdate{Channel: &channel})
	if err != nil {
		t.Fatalf("UpdateTenantAgent: %v", err)
	}
	if got.Channel != "beta" {
		t.Fatalf("expected codex channel=beta after update, got %q", got.Channel)
	}
	if st.withScopeCalls.Load() != 1 || st.withScopeTxCalls.Load() != 0 {
		t.Fatalf("UpdateTenantAgent must stay on WithScope (write path): withScope=%d withScopeTx=%d",
			st.withScopeCalls.Load(), st.withScopeTxCalls.Load())
	}
	wantWriteScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin"}
	if len(st.withScopeScopes) != 1 || st.withScopeScopes[0] != wantWriteScope {
		t.Fatalf("UpdateTenantAgent scope = %+v, want [%+v] (must not set ReadOnly/RepeatableRead)", st.withScopeScopes, wantWriteScope)
	}
	if !reflect.DeepEqual(db.lockedTenants, []string{"tnt_1"}) {
		t.Fatalf("lockedTenants = %v, want [tnt_1]", db.lockedTenants)
	}
	if len(db.upserted) != 1 || db.upserted[0].AgentID != "agt_codex" || db.upserted[0].Channel != "beta" {
		t.Fatalf("unexpected upserted rows: %+v", db.upserted)
	}
	if !reflect.DeepEqual(db.auditActions, []string{"updateTenantAgent"}) {
		t.Fatalf("auditActions = %v, want [updateTenantAgent]", db.auditActions)
	}
}

type recordingCatalogSyncer struct {
	mu    sync.Mutex
	calls []string
	txs   []pgx.Tx
	err   error
}

func (r *recordingCatalogSyncer) EnqueueCapabilitySync(_ context.Context, tx pgx.Tx, tenantID, instanceID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, tenantID+":"+instanceID)
	r.txs = append(r.txs, tx)
	return r.err
}

func TestCatalogUpdateAndUpgradeTenantAgent_CapabilitySyncMatrix(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	boolPtr := func(v bool) *bool { return &v }
	strPtr := func(v string) *string { return &v }

	cases := []struct {
		name        string
		agentRef    string
		dropQwenRow bool
		update      TenantAgentUpdate
		wantSyncs   []string
	}{
		{
			name:      "acp enable enqueues capability sync",
			agentRef:  "qwen-code",
			update:    TenantAgentUpdate{Enabled: boolPtr(true)},
			wantSyncs: []string{"tnt_1:"},
		},
		{
			name:      "acp disable enqueues capability sync",
			agentRef:  "qwen-code",
			update:    TenantAgentUpdate{Enabled: boolPtr(false)},
			wantSyncs: []string{"tnt_1:"},
		},
		{
			name:      "acp pinned version enqueues capability sync",
			agentRef:  "qwen-code",
			update:    TenantAgentUpdate{PinnedVersion: strPtr("1.5.0")},
			wantSyncs: []string{"tnt_1:"},
		},
		{
			name:      "acp version range update enqueues capability sync",
			agentRef:  "qwen-code",
			update:    TenantAgentUpdate{VersionRange: strPtr("^1.0.0")},
			wantSyncs: []string{"tnt_1:"},
		},
		{
			name:      "acp upgrade policy update enqueues capability sync",
			agentRef:  "qwen-code",
			update:    TenantAgentUpdate{UpgradePolicy: strPtr(domain.TenantAgentUpgradeFollowLatest)},
			wantSyncs: []string{"tnt_1:"},
		},
		{
			name:        "acp unconfigured noop does not enqueue capability sync",
			agentRef:    "qwen-code",
			dropQwenRow: true,
			update:      TenantAgentUpdate{},
			wantSyncs:   nil,
		},
		{
			name:      "acp configured empty update does not enqueue capability sync",
			agentRef:  "qwen-code",
			update:    TenantAgentUpdate{},
			wantSyncs: nil,
		},
		{
			name:      "cli agent channel update does not enqueue acp capability sync",
			agentRef:  "codex",
			update:    TenantAgentUpdate{Channel: strPtr("beta")},
			wantSyncs: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := sampleCatalogTenantFixture(t, false)
			if tc.dropQwenRow {
				db.tenantAgents = slices.DeleteFunc(db.tenantAgents, func(row sqlc.TenantAgent) bool {
					return row.AgentID == "agt_qwen"
				})
			}
			st := &catalogTenantStore{db: db, enableTx: true}
			rec := audit.NewRecorder(clocktest.New(now))
			syncer := &recordingCatalogSyncer{}
			svc := NewCatalogService(st, rec, clocktest.New(now))
			svc.SetInstanceSyncer(syncer)

			ctx := catalogTenantAdminCtx("tnt_1", "usr_admin")
			if _, err := svc.UpdateTenantAgent(ctx, tc.agentRef, tc.update); err != nil {
				t.Fatalf("UpdateTenantAgent: %v", err)
			}
			if st.withScopeTxCalls.Load() != 1 || st.withScopeCalls.Load() != 0 {
				t.Fatalf("wired syncer must run inside WithScopeTx: tx=%d scope=%d", st.withScopeTxCalls.Load(), st.withScopeCalls.Load())
			}
			if !reflect.DeepEqual(syncer.calls, tc.wantSyncs) {
				t.Fatalf("syncer calls = %v, want %v", syncer.calls, tc.wantSyncs)
			}
			for i, tx := range syncer.txs {
				if tx == nil || tx != st.lastTx {
					t.Fatalf("syncer.txs[%d] = %v, want active transaction %p", i, tx, st.lastTx)
				}
			}
		})
	}

	t.Run("enqueue failure fails UpdateTenantAgent and rolls back transaction", func(t *testing.T) {
		t.Parallel()
		db := sampleCatalogTenantFixture(t, false)
		origEnabled := false
		for _, row := range db.tenantAgents {
			if row.AgentID == "agt_qwen" {
				origEnabled = row.Enabled
			}
		}
		st := &catalogTenantStore{db: db, enableTx: true}
		rec := audit.NewRecorder(clocktest.New(now))
		wantErr := errors.New("river enqueue unavailable")
		syncer := &recordingCatalogSyncer{err: wantErr}
		svc := NewCatalogService(st, rec, clocktest.New(now))
		svc.SetInstanceSyncer(syncer)

		nextEnabled := !origEnabled
		_, err := svc.UpdateTenantAgent(catalogTenantAdminCtx("tnt_1", "usr_admin"), "qwen-code", TenantAgentUpdate{Enabled: &nextEnabled})
		if !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
		if len(syncer.txs) != 1 || syncer.txs[0] == nil || syncer.txs[0] != st.lastTx {
			t.Fatalf("expected syncer to receive active tx on failure: %+v", syncer.txs)
		}
		for _, row := range db.tenantAgents {
			if row.AgentID == "agt_qwen" && row.Enabled != origEnabled {
				t.Fatalf("expected rolled-back enabled=%v, got %v", origEnabled, row.Enabled)
			}
		}
	})

	t.Run("upgrade instances enqueues capability sync in tx and propagates errors", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			agentRef   string
			affected   int64
			enqueueErr error
			wantSyncs  []string
		}{
			{"acp affected>0", "qwen-code", 2, nil, []string{"tnt_1:"}},
			{"acp affected=0", "qwen-code", 0, nil, nil},
			{"cli affected>0", "codex", 2, nil, nil},
			{"acp enqueue error propagates", "qwen-code", 1, errors.New("queue down"), []string{"tnt_1:"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				db := sampleCatalogTenantFixture(t, false)
				db.clearedAgents = tc.affected
				st := &catalogTenantStore{db: db, enableTx: true}
				rec := audit.NewRecorder(clocktest.New(now))
				syncer := &recordingCatalogSyncer{err: tc.enqueueErr}
				svc := NewCatalogService(st, rec, clocktest.New(now))
				svc.SetInstanceSyncer(syncer)

				got, err := svc.UpgradeTenantAgentInstances(catalogTenantAdminCtx("tnt_1", "usr_admin"), tc.agentRef)
				if tc.enqueueErr != nil {
					if !errors.Is(err, tc.enqueueErr) {
						t.Fatalf("err = %v, want %v", err, tc.enqueueErr)
					}
				} else {
					if err != nil {
						t.Fatalf("UpgradeTenantAgentInstances: %v", err)
					}
					if got.AffectedInstances != tc.affected {
						t.Fatalf("affected = %d, want %d", got.AffectedInstances, tc.affected)
					}
				}
				if !reflect.DeepEqual(syncer.calls, tc.wantSyncs) {
					t.Fatalf("syncer calls = %v, want %v", syncer.calls, tc.wantSyncs)
				}
				for i, tx := range syncer.txs {
					if tx == nil || tx != st.lastTx {
						t.Fatalf("syncer.txs[%d] = %v, want active transaction %p", i, tx, st.lastTx)
					}
				}
			})
		}
	})
}
