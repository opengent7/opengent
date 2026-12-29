package service

import (
	"bytes"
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
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type gatewayModelsDedupFixture struct {
	securityPolicyRaw   []byte
	securityPolicyErr   error
	platformProviderRaw []byte
	projectDefaultsRaw  []byte
	projectDefaultsErr  error
	agentPkgSettingsRaw []byte
	tenantPkgPolicyRaw  []byte

	routes          []sqlc.ListInstanceModelRoutesRow
	routeProviders  []sqlc.ListModelRouteProvidersRow
	routeCatalog    []sqlc.ListModelRouteCatalogEntriesRow
	routeAccounts   []sqlc.ListModelRouteAccountsRow
	ephemeralLease  *sqlc.EphemeralInstanceLease
	evalTrial       *sqlc.EvalTrial
	onPool          bool
	tenantProviders []sqlc.TenantProvider
	agents          []sqlc.AgentDefinition
	tenantAgents    []sqlc.TenantAgent
	agentVersions   []sqlc.AgentVersion
	cliOverrides    []sqlc.RuntimeCliOverride

	runtimeVersion  *sqlc.RuntimeVersion
	nodeArchCluster *sqlc.GetNodeArchAndClusterRow
	targetType      string
	targetNodes     []sqlc.ListTargetNodesArchAndClusterRow
	retainedBases   []sqlc.ListRetainedSandboxBasesRow
	customImage     *sqlc.CustomImage
	ensureBuild     *sqlc.CustomImageBuild
	runtimeVariants []sqlc.RuntimeVersionVariant
	instanceSecrets []sqlc.Secret
	mcpServers      []sqlc.McpServer
	projectRole     string
}

type emittedWarningRecord struct {
	TenantID   string
	ProjectID  string
	InstanceID string
	OwnerID    string
	Type       string
	Data       string
}

type gatewayModelsDedupStore struct {
	mu        sync.Mutex
	fixture   *gatewayModelsDedupFixture
	snapshot  *gatewayModelsDedupFixture
	dbLatency time.Duration

	afterSecurityPolicyRead func()
	emitEventErrs           []error

	scopes       []store.Scope
	totalQueries atomic.Int64
	byName       map[string]int64
	events       []emittedWarningRecord
	auditEntries []struct {
		action string
		params map[string]any
	}
}

func (f *gatewayModelsDedupFixture) cloneSnapshot() *gatewayModelsDedupFixture {
	cp := *f
	cp.securityPolicyRaw = append([]byte(nil), f.securityPolicyRaw...)
	cp.platformProviderRaw = append([]byte(nil), f.platformProviderRaw...)
	cp.projectDefaultsRaw = append([]byte(nil), f.projectDefaultsRaw...)
	cp.agentPkgSettingsRaw = append([]byte(nil), f.agentPkgSettingsRaw...)
	cp.tenantPkgPolicyRaw = append([]byte(nil), f.tenantPkgPolicyRaw...)
	return &cp
}

func newGatewayModelsDedupStore(f *gatewayModelsDedupFixture, latency time.Duration) *gatewayModelsDedupStore {
	return &gatewayModelsDedupStore{
		fixture:   f,
		dbLatency: latency,
		byName:    map[string]int64{},
	}
}

func (s *gatewayModelsDedupStore) resetCounts() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.totalQueries.Store(0)
	s.byName = map[string]int64{}
	s.scopes = nil
	s.events = nil
}

func (s *gatewayModelsDedupStore) queryCount(name string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byName[name]
}

func (s *gatewayModelsDedupStore) queryCountsCopy() map[string]int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int64, len(s.byName))
	for k, v := range s.byName {
		out[k] = v
	}
	return out
}

func (s *gatewayModelsDedupStore) recordQuery(sql string) {
	if s.dbLatency > 0 {
		time.Sleep(s.dbLatency)
	}
	s.totalQueries.Add(1)
	name := sql
	if first, _, ok := strings.Cut(sql, "\n"); ok {
		name = strings.TrimSpace(strings.TrimPrefix(first, "-- name:"))
		if n, _, ok := strings.Cut(name, " "); ok {
			name = n
		}
	}
	s.mu.Lock()
	s.byName[name]++
	s.mu.Unlock()
}

func (s *gatewayModelsDedupStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s))
}

func (s *gatewayModelsDedupStore) WithScope(_ context.Context, sc store.Scope, fn func(q *sqlc.Queries) error) error {
	s.mu.Lock()
	s.scopes = append(s.scopes, sc)
	if sc.RepeatableRead {
		s.snapshot = s.fixture.cloneSnapshot()
	} else {
		s.snapshot = nil
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.snapshot = nil
		s.mu.Unlock()
	}()
	return fn(sqlc.New(s))
}

func (s *gatewayModelsDedupStore) activeFixtureLocked() *gatewayModelsDedupFixture {
	if s.snapshot != nil {
		return s.snapshot
	}
	return s.fixture
}

func (s *gatewayModelsDedupStore) WithScopeTx(_ context.Context, sc store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.mu.Lock()
	s.scopes = append(s.scopes, sc)
	s.mu.Unlock()
	return fn(sqlc.New(s), nil)
}

func (s *gatewayModelsDedupStore) Queries() *sqlc.Queries { return sqlc.New(s) }

func (s *gatewayModelsDedupStore) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	s.recordQuery(sql)
	if strings.Contains(sql, "-- name: EmitInstanceEvent ") {
		s.mu.Lock()
		if len(s.scopes) > 0 && s.scopes[len(s.scopes)-1].ReadOnly {
			s.mu.Unlock()
			return pgconn.CommandTag{}, errors.New("cannot execute EmitInstanceEvent in read-only transaction")
		}
		if len(s.emitEventErrs) > 0 {
			nextErr := s.emitEventErrs[0]
			s.emitEventErrs = s.emitEventErrs[1:]
			if nextErr != nil {
				s.mu.Unlock()
				return pgconn.CommandTag{}, nextErr
			}
		}
		var data string
		if raw, ok := args[5].([]byte); ok {
			data = string(raw)
		}
		s.events = append(s.events, emittedWarningRecord{
			TenantID:   args[0].(string),
			ProjectID:  args[1].(string),
			InstanceID: args[2].(string),
			OwnerID:    args[3].(string),
			Type:       args[4].(string),
			Data:       data,
		})
		s.mu.Unlock()
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	if strings.Contains(sql, "-- name: InsertAuditLog ") {
		s.mu.Lock()
		action, _ := args[7].(string)
		rawBytes, _ := args[10].([]byte)
		var params map[string]any
		_ = json.Unmarshal(rawBytes, &params)
		s.auditEntries = append(s.auditEntries, struct {
			action string
			params map[string]any
		}{action: action, params: params})
		s.mu.Unlock()
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in gatewayModelsDedupStore: %s", sql)
}

func (s *gatewayModelsDedupStore) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	s.recordQuery(sql)
	s.mu.Lock()
	f := s.activeFixtureLocked()
	s.mu.Unlock()

	switch {
	case strings.Contains(sql, "-- name: ListInstanceModelRoutes "):
		return newPR9StructRows(f.routes), nil
	case strings.Contains(sql, "-- name: ListModelRouteProviders "):
		return newPR9StructRows(f.routeProviders), nil
	case strings.Contains(sql, "-- name: ListModelRouteCatalogEntries "):
		return newPR9StructRows(f.routeCatalog), nil
	case strings.Contains(sql, "-- name: ListModelRouteAccounts "):
		return newPR9StructRows(f.routeAccounts), nil
	case strings.Contains(sql, "-- name: ListTenantProviders "):
		return newPR9StructRows(f.tenantProviders), nil
	case strings.Contains(sql, "-- name: ListAgentDefinitions "):
		return newPR9StructRows(f.agents), nil
	case strings.Contains(sql, "-- name: ListTenantAgents "):
		return newPR9StructRows(f.tenantAgents), nil
	case strings.Contains(sql, "-- name: ListAllAgentVersions "):
		return newPR9StructRows(f.agentVersions), nil
	case strings.Contains(sql, "-- name: ListRuntimeCLIOverrides "):
		return newPR9StructRows(f.cliOverrides), nil
	case strings.Contains(sql, "-- name: ListTargetNodesArchAndCluster "):
		return newPR9StructRows(f.targetNodes), nil
	case strings.Contains(sql, "-- name: ListRetainedSandboxBases "):
		return newPR9StructRows(f.retainedBases), nil
	case strings.Contains(sql, "-- name: ListRuntimeVersionVariants "):
		return newPR9StructRows(f.runtimeVariants), nil
	case strings.Contains(sql, "-- name: ListInstanceSecretBindings "):
		return newPR9StructRows(f.instanceSecrets), nil
	case strings.Contains(sql, "-- name: ListMcpServers "):
		return newPR9StructRows(f.mcpServers), nil
	default:
		return nil, fmt.Errorf("unexpected Query in gatewayModelsDedupStore: %s", sql)
	}
}

func (s *gatewayModelsDedupStore) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	s.recordQuery(sql)
	s.mu.Lock()
	f := s.activeFixtureLocked()
	var afterSecHook func()
	if strings.Contains(sql, "-- name: GetTenantSecurityPolicy ") && s.afterSecurityPolicyRead != nil {
		afterSecHook = s.afterSecurityPolicyRead
		s.afterSecurityPolicyRead = nil
	}
	s.mu.Unlock()
	if afterSecHook != nil {
		afterSecHook()
	}

	switch {
	case strings.Contains(sql, "-- name: GetTenantSecurityPolicy "):
		if f.securityPolicyErr != nil {
			return fakeSingleRow{scanFn: func(...any) error { return f.securityPolicyErr }}
		}
		raw := append([]byte(nil), f.securityPolicyRaw...)
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*[]byte) = raw
			return nil
		}}
	case strings.Contains(sql, "-- name: GetProjectModelGatewayDefaults "):
		if f.projectDefaultsErr != nil {
			return fakeSingleRow{scanFn: func(...any) error { return f.projectDefaultsErr }}
		}
		raw := append([]byte(nil), f.projectDefaultsRaw...)
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*[]byte) = raw
			return nil
		}}
	case strings.Contains(sql, "-- name: GetEphemeralLeaseByInstance "):
		if f.ephemeralLease == nil {
			return pr9StructRow[sqlc.EphemeralInstanceLease]{err: pgx.ErrNoRows}
		}
		return pr9StructRow[sqlc.EphemeralInstanceLease]{item: *f.ephemeralLease}
	case strings.Contains(sql, "-- name: GetEvalTrial "):
		if f.evalTrial == nil {
			return pr9StructRow[sqlc.EvalTrial]{err: pgx.ErrNoRows}
		}
		return pr9StructRow[sqlc.EvalTrial]{item: *f.evalTrial}
	case strings.Contains(sql, "-- name: InstanceOnPool "):
		onPool := f.onPool
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*bool) = onPool
			return nil
		}}
	case strings.Contains(sql, "-- name: GetPlatformProviderPolicy "):
		raw := append([]byte(nil), f.platformProviderRaw...)
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*[]byte) = raw
			return nil
		}}
	case strings.Contains(sql, "-- name: GetRuntimeVersionByID "):
		if f.runtimeVersion == nil {
			return pr9StructRow[sqlc.RuntimeVersion]{err: pgx.ErrNoRows}
		}
		return pr9StructRow[sqlc.RuntimeVersion]{item: *f.runtimeVersion}
	case strings.Contains(sql, "-- name: GetNodeArchAndCluster "):
		if f.nodeArchCluster == nil {
			return pr9StructRow[sqlc.GetNodeArchAndClusterRow]{err: pgx.ErrNoRows}
		}
		return pr9StructRow[sqlc.GetNodeArchAndClusterRow]{item: *f.nodeArchCluster}
	case strings.Contains(sql, "-- name: GetTargetType "):
		if f.targetType == "" {
			return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
		}
		tt := f.targetType
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = tt
			return nil
		}}
	case strings.Contains(sql, "-- name: GetCustomImage "):
		if f.customImage == nil {
			return pr9StructRow[sqlc.CustomImage]{err: pgx.ErrNoRows}
		}
		return pr9StructRow[sqlc.CustomImage]{item: *f.customImage}
	case strings.Contains(sql, "-- name: GetEnsureImageBuild "):
		if f.ensureBuild == nil {
			return pr9StructRow[sqlc.CustomImageBuild]{err: pgx.ErrNoRows}
		}
		return pr9StructRow[sqlc.CustomImageBuild]{item: *f.ensureBuild}
	case strings.Contains(sql, "-- name: GetAgentPackageSettings "):
		raw := append([]byte(nil), f.agentPkgSettingsRaw...)
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*[]byte) = raw
			return nil
		}}
	case strings.Contains(sql, "-- name: GetTenantAgentPackagePolicy "):
		raw := append([]byte(nil), f.tenantPkgPolicyRaw...)
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*[]byte) = raw
			return nil
		}}
	case strings.Contains(sql, "-- name: GetPlatformSettings "):
		return pr9StructRow[sqlc.PlatformSetting]{item: sqlc.PlatformSetting{SecretEnv: []byte(`{}`)}}
	case strings.Contains(sql, "-- name: GetProjectMemberRole "):
		role := f.projectRole
		if role == "" {
			return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
		}
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = role
			return nil
		}}
	default:
		return fakeSingleRow{scanFn: func(...any) error {
			return fmt.Errorf("unexpected QueryRow in gatewayModelsDedupStore: %s", sql)
		}}
	}
}

func (s *ModelProviderService) legacyInstanceGatewayModels(ctx context.Context, inst sqlc.AgentInstance, opts lifecycle.ConfigOptions) (runtimeagent.ModelsRequest, bool, error) {
	out := runtimeagent.ModelsRequest{ModelProviders: []adapter.ModelProvider{}}
	ok := false
	err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		rawPolicy, err := q.GetTenantSecurityPolicy(ctx, inst.TenantID)
		if err != nil {
			return err
		}
		policy, err := domain.ParseSecurityPolicy(rawPolicy)
		if err != nil {
			return err
		}
		if domain.InstanceModelSourceFor(policy, s.gatewayEnabled, opts.Substitute && opts.ModelGateway) != domain.ModelSourceGateway {
			return nil
		}
		routes, err := listInstanceGatewayRoutes(ctx, q, inst)
		if err != nil {
			return err
		}
		onPool, err := q.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if err != nil {
			return err
		}
		providerPol, err := resolveInstanceProviderPolicy(ctx, q, inst.TenantID, routes.availableProtocols(), onPool)
		if err != nil {
			return err
		}
		if len(providerPol.poolDisabledDrivers) > 0 {
			if err := lifecycle.EmitInstanceWarning(ctx, q, inst, poolGVisorIncompatibleWarning(providerPol.poolDisabledDrivers)); err != nil {
				return err
			}
		}
		out.PersonalLoginPolicySet = true
		out.PersonalLoginDrivers = providerPol.personalLoginDrivers
		var allowed map[string]bool
		if providerPol.enforced {
			allowed = providerPol.neededProtocols
			out.DriverPolicyEnforced = true
			out.DriverPolicies = providerPol.driverPolicies
		}
		cfg := runtimeagent.ConfigRequest{
			DriverPolicies: out.DriverPolicies, DriverPolicyEnforced: out.DriverPolicyEnforced,
			PersonalLoginDrivers: out.PersonalLoginDrivers,
		}
		rt, err := loadAgentDeliveryRuntime(ctx, q, inst, agentRuntimeRunning)
		if err != nil {
			return err
		}
		if err := filterObservedCLIs(ctx, q, inst, rt, &cfg, opts.ModelSyncStatus, nil); err != nil {
			return err
		}
		out.DriverPolicies, out.DriverPolicyEnforced = cfg.DriverPolicies, cfg.DriverPolicyEnforced
		out.PersonalLoginDrivers = cfg.PersonalLoginDrivers
		out.ModelProviders = append(out.ModelProviders, routes.entriesForProtocols(allowed)...)
		out.ApplyRemovals = policy.ApplyModelRemovals()
		allowUnrouted := !policy.AllModelEnvManaged()
		out.AllowUnroutedMemberModelEnv = &allowUnrouted
		out.ManagedModelTypesSet = true
		if policy.AllModelEnvManaged() {
			out.ManagedModelTypes = slices.Clone(domain.ModelProviderTypes)
		} else {
			out.ManagedModelTypes = routes.managedTypes()
		}
		ok = true
		return nil
	})
	if err != nil {
		return out, false, fmt.Errorf("instance gateway models of %s: %w", inst.ID, err)
	}
	return out, ok, nil
}

func mustMarshalTestJSON(t testing.TB, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return b
}

func newPopulatedGatewayModelsFixture(t testing.TB) (*gatewayModelsDedupFixture, sqlc.AgentInstance) {
	t.Helper()
	const (
		tenantID  = "tnt_dedup"
		projectID = "prj_dedup"
		instID    = "ins_dedup"
		rtID      = "rtv_dedup"
		imageRef  = "ghcr.io/opengent/runtime:v1.4.0"
	)

	secPolicy := domain.DefaultSecurityPolicy()
	secPolicy.InstanceModelGateway = true
	secPolicy.AllowPersonalProviderLogin = true
	secPolicy.PersonalLoginDrivers = []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverCodex}
	secPolicy.ModelGatewayDefaultModels = domain.ModelGatewayDefaultModels{
		ClaudeCode: "claude-sonnet-4-5",
		Codex:      "gpt-5.3-codex",
		ACP:        "qwen3-coder",
	}

	platPolicy := domain.PlatformProviderPolicy{
		AllowPersonalProviderLogin:  true,
		AllowedPersonalLoginDrivers: []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverCodex, domain.ProviderDriverOpenCode},
	}

	projDefaults := domain.ModelGatewayDefaultModels{
		ClaudeCode: "claude-opus-4-6",
	}

	anthMembers := mustMarshalTestJSON(t, []domain.RouteMember{
		{ProviderID: "mp_anth", Protocol: adapter.GatewayAnthropic, BackendModel: "claude-sonnet-4-5"},
	})
	anthOpusMembers := mustMarshalTestJSON(t, []domain.RouteMember{
		{ProviderID: "mp_anth", Protocol: adapter.GatewayAnthropic, BackendModel: "claude-opus-4-6"},
	})
	respMembers := mustMarshalTestJSON(t, []domain.RouteMember{
		{ProviderID: "mp_oai", Protocol: adapter.GatewayResponses, BackendModel: "gpt-5.3-codex"},
	})
	chatMembers := mustMarshalTestJSON(t, []domain.RouteMember{
		{ProviderID: "mp_oai", Protocol: adapter.GatewayChat, BackendModel: "qwen3-coder"},
	})

	qwenACPSpec := mustMarshalTestJSON(t, domain.ACPSpec{
		RegistryID:        "qwen-code",
		Wrapper:           "/opt/opengent/bin/qwen",
		ModelProviderType: "openai",
	})
	disabledACPSpec := mustMarshalTestJSON(t, domain.ACPSpec{
		RegistryID:        "disabled-acp",
		Wrapper:           "/opt/opengent/bin/disabled-acp",
		ModelProviderType: "anthropic",
	})

	cliInstalled := mustMarshalTestJSON(t, map[string]string{
		"claude-code": "2.1.5",
		"codex":       "0.50.0",
		"opencode":    "1.2.0",
	})

	claudePkgs := mustMarshalTestJSON(t, domain.AgentPackages{
		NPM:       "@anthropic-ai/claude-code@2.1.5",
		Integrity: "sha512-claude215",
	})
	codexPkgs := mustMarshalTestJSON(t, domain.AgentPackages{
		NPM:       "@openai/codex@0.50.0",
		Integrity: "sha512-codex050",
	})

	f := &gatewayModelsDedupFixture{
		securityPolicyRaw:   mustMarshalTestJSON(t, secPolicy),
		platformProviderRaw: mustMarshalTestJSON(t, platPolicy),
		projectDefaultsRaw:  mustMarshalTestJSON(t, projDefaults),
		agentPkgSettingsRaw: mustMarshalTestJSON(t, domain.AgentPackageSettings{
			CLISource:           domain.AgentCLISourceImage,
			AllowTenantOverride: true,
		}),
		tenantPkgPolicyRaw: mustMarshalTestJSON(t, domain.TenantAgentPackagePolicy{
			CLISource: domain.AgentCLISourceImage,
		}),
		routes: []sqlc.ListInstanceModelRoutesRow{
			{RouteGroupID: "rg_sonnet", Name: "Sonnet", ModelSlug: "claude-sonnet-4-5", MembersSnapshot: anthMembers},
			{RouteGroupID: "rg_opus", Name: "Opus", ModelSlug: "claude-opus-4-6", MembersSnapshot: anthOpusMembers},
			{RouteGroupID: "rg_codex", Name: "Codex", ModelSlug: "gpt-5.3-codex", MembersSnapshot: respMembers},
			{RouteGroupID: "rg_qwen", Name: "Qwen", ModelSlug: "qwen3-coder", MembersSnapshot: chatMembers},
		},
		routeProviders: []sqlc.ListModelRouteProvidersRow{
			{
				ID:               "mp_anth",
				Name:             "Anthropic",
				ProviderKind:     domain.GatewayKindExternal,
				Status:           domain.GatewayStatusActive,
				InferenceBaseUrl: "https://api.anthropic.example/v1",
				AnthropicBaseUrl: "https://api.anthropic.example/v1",
			},
			{
				ID:               "mp_oai",
				Name:             "OpenAI",
				ProviderKind:     domain.GatewayKindExternal,
				Status:           domain.GatewayStatusActive,
				InferenceBaseUrl: "https://api.openai.example/v1",
				ResponsesBaseUrl: "https://api.openai.example/v1",
				ChatBaseUrl:      "https://api.openai.example/v1",
			},
		},
		routeCatalog: []sqlc.ListModelRouteCatalogEntriesRow{
			{ID: "ce_1", ProviderID: "mp_anth", BackendModel: "claude-sonnet-4-5", Protocols: []string{adapter.GatewayAnthropic}},
			{ID: "ce_2", ProviderID: "mp_anth", BackendModel: "claude-opus-4-6", Protocols: []string{adapter.GatewayAnthropic}},
			{ID: "ce_3", ProviderID: "mp_oai", BackendModel: "gpt-5.3-codex", Protocols: []string{adapter.GatewayResponses}},
			{ID: "ce_4", ProviderID: "mp_oai", BackendModel: "qwen3-coder", Protocols: []string{adapter.GatewayChat}},
		},
		tenantProviders: []sqlc.TenantProvider{
			{TenantID: tenantID, Driver: domain.ProviderDriverClaudeAgent, Enabled: true, DefaultModel: "claude-opus-4-6"},
			{TenantID: tenantID, Driver: domain.ProviderDriverCodex, Enabled: true, DefaultModel: "gpt-5.3-codex"},
			{TenantID: tenantID, Driver: domain.ProviderDriverOpenCode, Enabled: true, RouteProtocolOverride: adapter.GatewayChat},
			{TenantID: tenantID, Driver: domain.ProviderDriverACPRegistry, AcpKey: "qwen-code", Enabled: true, RouteProtocolOverride: adapter.GatewayChat},
			{TenantID: tenantID, Driver: domain.ProviderDriverACPRegistry, AcpKey: "disabled-acp", Enabled: false},
		},
		agents: []sqlc.AgentDefinition{
			{ID: "ag_claude", Key: "claude-code", DisplayName: "Claude Code", Kind: domain.AgentKindBuiltin, EnabledByDefault: true},
			{ID: "ag_codex", Key: "codex", DisplayName: "Codex", Kind: domain.AgentKindBuiltin, EnabledByDefault: true},
			{ID: "ag_opencode", Key: "opencode", DisplayName: "OpenCode", Kind: domain.AgentKindBuiltin, EnabledByDefault: false},
			{ID: "ag_qwen", Key: "qwen-code", DisplayName: "Qwen Code", Kind: domain.AgentKindACP, Acp: qwenACPSpec},
			{ID: "ag_disabled_acp", Key: "disabled-acp", DisplayName: "Disabled ACP", Kind: domain.AgentKindACP, Acp: disabledACPSpec},
			{ID: "ag_custom", Key: "custom-tool", DisplayName: "Custom Tool", Kind: "custom"},
		},
		tenantAgents: []sqlc.TenantAgent{
			{TenantID: tenantID, AgentID: "ag_claude", Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeKeep},
			{TenantID: tenantID, AgentID: "ag_codex", Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeKeep},
			{TenantID: tenantID, AgentID: "ag_opencode", Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeKeep},
			{TenantID: tenantID, AgentID: "ag_qwen", Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeKeep},
			{TenantID: tenantID, AgentID: "ag_disabled_acp", Enabled: false, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeKeep},
		},
		agentVersions: []sqlc.AgentVersion{
			{ID: "av_claude_1", AgentID: "ag_claude", Version: "2.1.5", Status: domain.AgentVersionPublished, Channel: text("stable"), Packages: claudePkgs},
			{ID: "av_codex_1", AgentID: "ag_codex", Version: "0.50.0", Status: domain.AgentVersionPublished, Channel: text("stable"), Packages: codexPkgs},
		},
		runtimeVersion: &sqlc.RuntimeVersion{
			ID:                 rtID,
			Version:            "1.4.0",
			ImageRef:           imageRef,
			Status:             "published",
			InstalledClis:      cliInstalled,
			InstalledClisKnown: true,
			Features:           []string{domain.RuntimeFeatureProviderHotReload},
		},
		nodeArchCluster: &sqlc.GetNodeArchAndClusterRow{
			Arch: domain.PlatformAMD64,
		},
	}

	inst := sqlc.AgentInstance{
		ID:               instID,
		TenantID:         tenantID,
		ProjectID:        projectID,
		OwnerID:          "usr_dedup",
		RuntimeVersionID: rtID,
		Image:            imageRef,
		NodeID:           pgtype.Text{String: "node_1", Valid: true},
		TargetID:         pgtype.Text{String: "tgt_1", Valid: true},
		DataClass:        "standard",
	}
	return f, inst
}

func TestInstanceGatewayModelsDedup_QueryCountsAndWritableScope(t *testing.T) {
	fixture, inst := newPopulatedGatewayModelsFixture(t)
	opts := lifecycle.ConfigOptions{Substitute: true, ModelGateway: true}

	legacyStore := newGatewayModelsDedupStore(fixture, 0)
	legacySvc := &ModelProviderService{store: legacyStore, gatewayEnabled: true}
	wantReq, wantOK, err := legacySvc.legacyInstanceGatewayModels(t.Context(), inst, opts)
	if err != nil {
		t.Fatalf("legacyInstanceGatewayModels: %v", err)
	}
	legacyCounts := legacyStore.queryCountsCopy()
	legacyTotal := legacyStore.totalQueries.Load()

	dedupStore := newGatewayModelsDedupStore(fixture, 0)
	dedupSvc := &ModelProviderService{store: dedupStore, gatewayEnabled: true}
	gotReq, gotOK, err := dedupSvc.InstanceGatewayModels(t.Context(), inst, opts)
	if err != nil {
		t.Fatalf("InstanceGatewayModels: %v", err)
	}
	dedupCounts := dedupStore.queryCountsCopy()
	dedupTotal := dedupStore.totalQueries.Load()

	if legacyCounts["GetTenantSecurityPolicy"] != 3 {
		t.Fatalf("legacy GetTenantSecurityPolicy = %d, want 3", legacyCounts["GetTenantSecurityPolicy"])
	}
	if legacyCounts["ListAgentDefinitions"] != 2 {
		t.Fatalf("legacy ListAgentDefinitions = %d, want 2", legacyCounts["ListAgentDefinitions"])
	}
	if legacyCounts["ListTenantAgents"] != 2 {
		t.Fatalf("legacy ListTenantAgents = %d, want 2", legacyCounts["ListTenantAgents"])
	}

	if got := dedupCounts["GetTenantSecurityPolicy"]; got != 1 {
		t.Fatalf("GetTenantSecurityPolicy = %d, want 1", got)
	}
	if got := dedupCounts["ListAgentDefinitions"]; got != 1 {
		t.Fatalf("ListAgentDefinitions = %d, want 1", got)
	}
	if got := dedupCounts["ListTenantAgents"]; got != 1 {
		t.Fatalf("ListTenantAgents = %d, want 1", got)
	}
	if legacyTotal-dedupTotal != 4 {
		t.Fatalf("total query reduction = %d (legacy=%d, dedup=%d), want 4", legacyTotal-dedupTotal, legacyTotal, dedupTotal)
	}

	for name, cnt := range dedupCounts {
		if cnt > 1 {
			t.Errorf("unexpected duplicate SQL query %q executed %d times inside InstanceGatewayModels", name, cnt)
		}
	}

	if len(dedupStore.scopes) != 1 {
		t.Fatalf("WithScope calls = %d, want 1", len(dedupStore.scopes))
	}
	if dedupStore.scopes[0].ReadOnly {
		t.Fatalf("WithScope must remain writable (ReadOnly: false), got ReadOnly: true")
	}
	if !dedupStore.scopes[0].RepeatableRead {
		t.Fatalf("WithScope must enable RepeatableRead snapshot isolation, got RepeatableRead: false")
	}
	if dedupStore.scopes[0].TenantID != inst.TenantID {
		t.Fatalf("WithScope TenantID = %q, want %q", dedupStore.scopes[0].TenantID, inst.TenantID)
	}

	if gotOK != wantOK || !gotOK {
		t.Fatalf("ok = %v, want %v", gotOK, wantOK)
	}
	if !reflect.DeepEqual(gotReq, wantReq) {
		t.Fatalf("ModelsRequest mismatch:\ngot:  %+v\nwant: %+v", gotReq, wantReq)
	}
	if len(gotReq.ModelProviders) != 3 {
		t.Fatalf("ModelProviders = %+v, want 3 protocols (anthropic, responses, chat)", gotReq.ModelProviders)
	}
	if gotReq.ModelProviders[0].Gateway != adapter.GatewayAnthropic || gotReq.ModelProviders[0].Models[0].Slug != "claude-opus-4-6" {
		t.Fatalf("project default ordering not applied: %+v", gotReq.ModelProviders[0])
	}
	if !reflect.DeepEqual(gotReq.PersonalLoginDrivers, []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverCodex}) {
		t.Fatalf("PersonalLoginDrivers = %v, want [claudeAgent codex]", gotReq.PersonalLoginDrivers)
	}
}

func TestInstanceGatewayModelsDedup_ParityMatrix(t *testing.T) {
	type scenario struct {
		name           string
		mutate         func(t *testing.T, f *gatewayModelsDedupFixture, inst *sqlc.AgentInstance, opts *lifecycle.ConfigOptions)
		wantErr        error
		wantOK         bool
		wantWarnings   int
		maxSecPolicy   int64
		maxAgentDefs   int64
		maxTenantAgent int64
	}

	cases := []scenario{
		{
			name: "security_policy_personal_login_blocked_by_tenant",
			mutate: func(t *testing.T, f *gatewayModelsDedupFixture, _ *sqlc.AgentInstance, _ *lifecycle.ConfigOptions) {
				pol := domain.DefaultSecurityPolicy()
				pol.InstanceModelGateway = true
				pol.AllowPersonalProviderLogin = false
				f.securityPolicyRaw = mustMarshalTestJSON(t, pol)
			},
			wantOK:         true,
			maxSecPolicy:   1,
			maxAgentDefs:   1,
			maxTenantAgent: 1,
		},
		{
			name: "security_policy_empty_bytes_default_policy",
			mutate: func(_ *testing.T, f *gatewayModelsDedupFixture, _ *sqlc.AgentInstance, _ *lifecycle.ConfigOptions) {
				f.securityPolicyRaw = nil
			},
			wantOK:         domain.DefaultSecurityPolicy().InstanceModelGateway,
			maxSecPolicy:   1,
			maxAgentDefs:   1,
			maxTenantAgent: 1,
		},
		{
			name: "security_policy_missing_pgx_err_no_rows",
			mutate: func(_ *testing.T, f *gatewayModelsDedupFixture, _ *sqlc.AgentInstance, _ *lifecycle.ConfigOptions) {
				f.securityPolicyErr = pgx.ErrNoRows
			},
			wantErr:        pgx.ErrNoRows,
			wantOK:         false,
			maxSecPolicy:   1,
			maxAgentDefs:   0,
			maxTenantAgent: 0,
		},
		{
			name: "project_defaults_missing_pgx_err_no_rows_fallback_to_tenant_defaults",
			mutate: func(_ *testing.T, f *gatewayModelsDedupFixture, _ *sqlc.AgentInstance, _ *lifecycle.ConfigOptions) {
				f.projectDefaultsErr = pgx.ErrNoRows
			},
			wantOK:         true,
			maxSecPolicy:   1,
			maxAgentDefs:   1,
			maxTenantAgent: 1,
		},
		{
			name: "gateway_disabled_in_policy_early_return",
			mutate: func(t *testing.T, f *gatewayModelsDedupFixture, _ *sqlc.AgentInstance, _ *lifecycle.ConfigOptions) {
				pol := domain.DefaultSecurityPolicy()
				pol.InstanceModelGateway = false
				f.securityPolicyRaw = mustMarshalTestJSON(t, pol)
			},
			wantOK:         false,
			maxSecPolicy:   1,
			maxAgentDefs:   0,
			maxTenantAgent: 0,
		},
		{
			name: "pool_disabled_drivers_emits_warning_in_same_writable_tx",
			mutate: func(_ *testing.T, f *gatewayModelsDedupFixture, _ *sqlc.AgentInstance, _ *lifecycle.ConfigOptions) {
				f.onPool = true
				f.tenantProviders = append(f.tenantProviders, sqlc.TenantProvider{
					TenantID: "tnt_dedup",
					Driver:   domain.ProviderDriverCursor,
					Enabled:  true,
				})
			},
			wantOK:         true,
			wantWarnings:   1,
			maxSecPolicy:   1,
			maxAgentDefs:   1,
			maxTenantAgent: 1,
		},
		{
			name: "empty_route_groups",
			mutate: func(_ *testing.T, f *gatewayModelsDedupFixture, _ *sqlc.AgentInstance, _ *lifecycle.ConfigOptions) {
				f.routes = nil
			},
			wantOK:         true,
			maxSecPolicy:   1,
			maxAgentDefs:   1,
			maxTenantAgent: 1,
		},
		{
			name: "empty_agents_and_tenant_agents_zero_rows_no_requery",
			mutate: func(_ *testing.T, f *gatewayModelsDedupFixture, _ *sqlc.AgentInstance, _ *lifecycle.ConfigOptions) {
				f.agents = nil
				f.tenantAgents = nil
			},
			wantOK:         true,
			maxSecPolicy:   1,
			maxAgentDefs:   1,
			maxTenantAgent: 1,
		},
		{
			name: "ephemeral_eval_lease_filters_route_group_and_model",
			mutate: func(_ *testing.T, f *gatewayModelsDedupFixture, inst *sqlc.AgentInstance, _ *lifecycle.ConfigOptions) {
				inst.DataClass = domain.DataClassEphemeral
				f.ephemeralLease = &sqlc.EphemeralInstanceLease{
					ID:         "el_1",
					TenantID:   inst.TenantID,
					InstanceID: inst.ID,
					OwnerKind:  domain.EphemeralOwnerAgentEval,
					OwnerRefID: "tr_1",
				}
				f.evalTrial = &sqlc.EvalTrial{
					ID:             "tr_1",
					TenantID:       inst.TenantID,
					RouteGroupID:   "rg_opus",
					RequestedModel: "claude-opus-4-6",
				}
			},
			wantOK:         true,
			maxSecPolicy:   1,
			maxAgentDefs:   1,
			maxTenantAgent: 1,
		},
		{
			name: "custom_image_and_observed_cli_inventory_with_blocked_override",
			mutate: func(t *testing.T, f *gatewayModelsDedupFixture, inst *sqlc.AgentInstance, opts *lifecycle.ConfigOptions) {
				customImgID := "cimg_1"
				buildID := "cib_1"
				baseImg := "ghcr.io/opengent/runtime:v1.4.0-base"
				customImgRef := "ghcr.io/opengent/custom:c1"
				inst.Image = customImgRef
				inst.CustomImageID = pgtype.Text{String: customImgID, Valid: true}
				inst.CustomImageBuildID = pgtype.Text{String: buildID, Valid: true}
				f.customImage = &sqlc.CustomImage{
					ID:        customImgID,
					TenantID:  inst.TenantID,
					ProjectID: pgtype.Text{String: inst.ProjectID, Valid: true},
				}
				f.ensureBuild = &sqlc.CustomImageBuild{
					ID:               buildID,
					TenantID:         inst.TenantID,
					ProjectID:        pgtype.Text{String: inst.ProjectID, Valid: true},
					CustomImageID:    customImgID,
					RuntimeVersionID: inst.RuntimeVersionID,
					ImageRef:         customImgRef,
					BaseImageRef:     baseImg,
					Platform:         domain.PlatformAMD64,
				}
				f.runtimeVariants = []sqlc.RuntimeVersionVariant{
					{
						RuntimeVersionID: inst.RuntimeVersionID,
						VariantKey:       "base",
						Platform:         domain.PlatformAMD64,
						ImageRef:         baseImg,
						InstalledClis:    mustMarshalTestJSON(t, map[string]string{"claude-code": "2.1.5", "codex": "0.50.0", "opencode": "1.2.0"}),
						Features:         []string{domain.RuntimeFeatureProviderHotReload},
					},
				}
				f.cliOverrides = []sqlc.RuntimeCliOverride{
					{
						ID:      "ov_block_codex",
						Driver:  domain.ProviderDriverCodex,
						Version: "0.50.0",
						Status:  domain.CLIOverrideStatusBlocked,
					},
				}
				opts.ModelSyncStatus = &runtimeagent.StatusResponse{
					Manifest: &domain.RuntimeManifest{
						CLIs: map[string]string{
							"claude-code": "2.1.5",
							"codex":       "0.50.0",
							"opencode":    "1.2.0",
						},
						CLIsKnown: true,
					},
				}
			},
			wantOK:         true,
			maxSecPolicy:   1,
			maxAgentDefs:   1,
			maxTenantAgent: 1,
		},
		{
			name: "retained_sandbox_image_with_managed_cli_source",
			mutate: func(t *testing.T, f *gatewayModelsDedupFixture, inst *sqlc.AgentInstance, _ *lifecycle.ConfigOptions) {
				retainedImg := "ghcr.io/opengent/custom:retained-1"
				baseImg := "ghcr.io/opengent/runtime:v1.4.0-ret"
				inst.SandboxImage = pgtype.Text{String: retainedImg, Valid: true}
				inst.SandboxRuntimeVersionID = pgtype.Text{String: inst.RuntimeVersionID, Valid: true}
				f.retainedBases = []sqlc.ListRetainedSandboxBasesRow{
					{BaseImageRef: baseImg, Platform: domain.PlatformAMD64},
				}
				f.runtimeVariants = []sqlc.RuntimeVersionVariant{
					{
						RuntimeVersionID: inst.RuntimeVersionID,
						VariantKey:       "ret",
						Platform:         domain.PlatformAMD64,
						ImageRef:         baseImg,
						InstalledClis:    mustMarshalTestJSON(t, map[string]string{"claude-code": "2.1.5", "codex": "0.50.0"}),
						Features:         []string{domain.RuntimeFeatureProviderHotReload},
					},
				}
				f.agentPkgSettingsRaw = mustMarshalTestJSON(t, domain.AgentPackageSettings{
					CLISource:           domain.AgentCLISourceManaged,
					AllowTenantOverride: true,
				})
				f.tenantPkgPolicyRaw = mustMarshalTestJSON(t, domain.TenantAgentPackagePolicy{
					CLISource: domain.AgentCLISourceManaged,
				})
			},
			wantOK:         true,
			maxSecPolicy:   1,
			maxAgentDefs:   1,
			maxTenantAgent: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture, inst := newPopulatedGatewayModelsFixture(t)
			opts := lifecycle.ConfigOptions{Substitute: true, ModelGateway: true}
			tc.mutate(t, fixture, &inst, &opts)

			legacyStore := newGatewayModelsDedupStore(fixture, 0)
			legacySvc := &ModelProviderService{store: legacyStore, gatewayEnabled: true}
			wantReq, wantOK, wantErr := legacySvc.legacyInstanceGatewayModels(t.Context(), inst, opts)

			dedupStore := newGatewayModelsDedupStore(fixture, 0)
			dedupSvc := &ModelProviderService{store: dedupStore, gatewayEnabled: true}
			gotReq, gotOK, gotErr := dedupSvc.InstanceGatewayModels(t.Context(), inst, opts)

			if tc.wantErr != nil {
				if !errors.Is(gotErr, tc.wantErr) {
					t.Fatalf("gotErr = %v, want %v", gotErr, tc.wantErr)
				}
				if !errors.Is(wantErr, tc.wantErr) {
					t.Fatalf("legacy wantErr = %v, want %v", wantErr, tc.wantErr)
				}
			} else {
				if gotErr != nil || wantErr != nil {
					t.Fatalf("unexpected error: gotErr=%v, wantErr=%v", gotErr, wantErr)
				}
			}

			if gotOK != wantOK || gotOK != tc.wantOK {
				t.Fatalf("ok = %v (legacy=%v), want %v", gotOK, wantOK, tc.wantOK)
			}
			if !reflect.DeepEqual(gotReq, wantReq) {
				t.Fatalf("ModelsRequest mismatch:\ngot:  %+v\nwant: %+v", gotReq, wantReq)
			}
			if len(dedupStore.events) != tc.wantWarnings || !reflect.DeepEqual(dedupStore.events, legacyStore.events) {
				t.Fatalf("emitted warnings mismatch: got=%+v, legacy=%+v, wantCount=%d", dedupStore.events, legacyStore.events, tc.wantWarnings)
			}
			if len(dedupStore.scopes) != 1 || dedupStore.scopes[0].ReadOnly || !dedupStore.scopes[0].RepeatableRead {
				t.Fatalf("expected single writable RepeatableRead WithScope tx, got %+v", dedupStore.scopes)
			}

			if got := dedupStore.queryCount("GetTenantSecurityPolicy"); got > tc.maxSecPolicy {
				t.Errorf("GetTenantSecurityPolicy = %d, want <= %d", got, tc.maxSecPolicy)
			}
			if got := dedupStore.queryCount("ListAgentDefinitions"); got > tc.maxAgentDefs {
				t.Errorf("ListAgentDefinitions = %d, want <= %d", got, tc.maxAgentDefs)
			}
			if got := dedupStore.queryCount("ListTenantAgents"); got > tc.maxTenantAgent {
				t.Errorf("ListTenantAgents = %d, want <= %d", got, tc.maxTenantAgent)
			}
			for name, cnt := range dedupStore.queryCountsCopy() {
				if cnt > 1 {
					t.Errorf("duplicate query %q executed %d times", name, cnt)
				}
			}
		})
	}
}

func TestInstanceGatewayModelsDedup_ExternalCallersStillLoadFresh(t *testing.T) {
	fixture, inst := newPopulatedGatewayModelsFixture(t)
	st := newGatewayModelsDedupStore(fixture, 0)
	q := sqlc.New(st)

	pol1, err := resolveInstanceProviderPolicy(t.Context(), q, inst.TenantID, []string{adapter.GatewayAnthropic, adapter.GatewayResponses, adapter.GatewayChat}, false)
	if err != nil {
		t.Fatalf("resolveInstanceProviderPolicy #1: %v", err)
	}
	if len(pol1.personalLoginDrivers) == 0 {
		t.Fatalf("expected personal login drivers initially, got %v", pol1.personalLoginDrivers)
	}
	if st.queryCount("GetTenantSecurityPolicy") != 1 || st.queryCount("ListAgentDefinitions") != 1 || st.queryCount("ListTenantAgents") != 1 {
		t.Fatalf("unexpected initial counts: %v", st.queryCountsCopy())
	}

	polDisabled := domain.DefaultSecurityPolicy()
	polDisabled.InstanceModelGateway = true
	polDisabled.AllowPersonalProviderLogin = false
	fixture.securityPolicyRaw = mustMarshalTestJSON(t, polDisabled)

	pol2, err := resolveInstanceProviderPolicy(t.Context(), q, inst.TenantID, []string{adapter.GatewayAnthropic, adapter.GatewayResponses, adapter.GatewayChat}, false)
	if err != nil {
		t.Fatalf("resolveInstanceProviderPolicy #2: %v", err)
	}
	if len(pol2.personalLoginDrivers) != 0 {
		t.Fatalf("expected fresh read to reflect disabled personal login, got %v", pol2.personalLoginDrivers)
	}
	if st.queryCount("GetTenantSecurityPolicy") != 2 || st.queryCount("ListAgentDefinitions") != 2 || st.queryCount("ListTenantAgents") != 2 {
		t.Fatalf("expected second fresh load, got counts: %v", st.queryCountsCopy())
	}

	st.resetCounts()
	cat, err := loadAgentDeliveryCatalog(t.Context(), q, inst.TenantID, []sqlc.RuntimeCliOverride{})
	if err != nil {
		t.Fatalf("loadAgentDeliveryCatalog: %v", err)
	}
	if len(cat.agents) != len(fixture.agents) || len(cat.byAgent) != len(fixture.tenantAgents) {
		t.Fatalf("unexpected catalog contents: agents=%d byAgent=%d", len(cat.agents), len(cat.byAgent))
	}
	if st.queryCount("ListAgentDefinitions") != 1 || st.queryCount("ListTenantAgents") != 1 {
		t.Fatalf("loadAgentDeliveryCatalog must query fresh rows, got counts: %v", st.queryCountsCopy())
	}

	st.resetCounts()
	routes, err := listInstanceGatewayRoutes(t.Context(), q, inst)
	if err != nil {
		t.Fatalf("listInstanceGatewayRoutes: %v", err)
	}
	if len(routes.Models[adapter.GatewayAnthropic]) == 0 {
		t.Fatalf("expected anthropic routes")
	}
	if st.queryCount("GetTenantSecurityPolicy") != 1 {
		t.Fatalf("listInstanceGatewayRoutes must query GetTenantSecurityPolicy once, got %d", st.queryCount("GetTenantSecurityPolicy"))
	}
}

func TestInstanceGatewayModelsDedup_PreloadedSlicesNotMutated(t *testing.T) {
	fixture, inst := newPopulatedGatewayModelsFixture(t)
	st := newGatewayModelsDedupStore(fixture, 0)
	q := sqlc.New(st)

	preloaded := preloadedAgentCatalogRows{
		agents:       append([]sqlc.AgentDefinition(nil), fixture.agents...),
		tenantAgents: append([]sqlc.TenantAgent(nil), fixture.tenantAgents...),
	}
	origFirstKey := preloaded.agents[0].Key

	cat, err := loadAgentDeliveryCatalogWithPreloaded(t.Context(), q, inst.TenantID, []sqlc.RuntimeCliOverride{}, &preloaded)
	if err != nil {
		t.Fatalf("loadAgentDeliveryCatalogWithPreloaded: %v", err)
	}
	cat.agents[0].Key = "mutated-key"
	if preloaded.agents[0].Key != origFirstKey {
		t.Fatalf("preloaded.agents was mutated in place: got %q, want %q", preloaded.agents[0].Key, origFirstKey)
	}
	if st.queryCount("ListAgentDefinitions") != 0 || st.queryCount("ListTenantAgents") != 0 {
		t.Fatalf("expected 0 redundant queries when preloaded, got %v", st.queryCountsCopy())
	}
}

func TestInstanceGatewayModelsDedup_RepeatableReadSnapshotPreventsPhantomPersonalLogin(t *testing.T) {
	fixture, inst := newPopulatedGatewayModelsFixture(t)
	opts := lifecycle.ConfigOptions{Substitute: true, ModelGateway: true}

	tenantAllow := domain.DefaultSecurityPolicy()
	tenantAllow.InstanceModelGateway = true
	tenantAllow.AllowPersonalProviderLogin = true
	tenantAllow.PersonalLoginDrivers = []string{domain.ProviderDriverClaudeAgent}
	fixture.securityPolicyRaw = mustMarshalTestJSON(t, tenantAllow)

	platformDeny := domain.PlatformProviderPolicy{
		AllowPersonalProviderLogin:  false,
		AllowedPersonalLoginDrivers: []string{},
	}
	fixture.platformProviderRaw = mustMarshalTestJSON(t, platformDeny)

	fixture.onPool = true
	fixture.tenantProviders = append(fixture.tenantProviders, sqlc.TenantProvider{
		TenantID: inst.TenantID,
		Driver:   domain.ProviderDriverCursor,
		Enabled:  true,
	})

	st := newGatewayModelsDedupStore(fixture, 0)
	st.afterSecurityPolicyRead = func() {
		tenantRevoked := domain.DefaultSecurityPolicy()
		tenantRevoked.InstanceModelGateway = true
		tenantRevoked.AllowPersonalProviderLogin = false
		tenantRevoked.PersonalLoginDrivers = []string{}

		platformEnabled := domain.PlatformProviderPolicy{
			AllowPersonalProviderLogin:  true,
			AllowedPersonalLoginDrivers: []string{domain.ProviderDriverClaudeAgent},
		}

		st.mu.Lock()
		fixture.securityPolicyRaw = mustMarshalTestJSON(t, tenantRevoked)
		fixture.platformProviderRaw = mustMarshalTestJSON(t, platformEnabled)
		st.mu.Unlock()
	}

	svc := &ModelProviderService{store: st, gatewayEnabled: true}
	got, ok, err := svc.InstanceGatewayModels(t.Context(), inst, opts)
	if err != nil || !ok {
		t.Fatalf("InstanceGatewayModels: ok=%v err=%v", ok, err)
	}
	if len(st.scopes) != 1 || st.scopes[0].ReadOnly || !st.scopes[0].RepeatableRead {
		t.Fatalf("expected single writable RepeatableRead scope, got %+v", st.scopes)
	}
	if len(got.PersonalLoginDrivers) != 0 {
		t.Fatalf("phantom personal login granted across concurrent revocation: %v", got.PersonalLoginDrivers)
	}
	if len(st.events) != 1 || st.events[0].Type != lifecycle.EventInstanceWarning {
		t.Fatalf("expected EmitInstanceEvent warning inside writable RepeatableRead tx, got %+v", st.events)
	}
}

func TestInstanceGatewayModelsDedup_RepeatableReadSerializationRetryOnWarning(t *testing.T) {
	fixture, inst := newPopulatedGatewayModelsFixture(t)
	fixture.onPool = true
	fixture.tenantProviders = append(fixture.tenantProviders, sqlc.TenantProvider{
		TenantID: inst.TenantID,
		Driver:   domain.ProviderDriverCursor,
		Enabled:  true,
	})
	opts := lifecycle.ConfigOptions{Substitute: true, ModelGateway: true}

	st := newGatewayModelsDedupStore(fixture, 0)
	st.emitEventErrs = []error{&pgconn.PgError{Code: "40001", Message: "could not serialize access due to concurrent update"}}

	svc := &ModelProviderService{store: st, gatewayEnabled: true}
	got, ok, err := svc.InstanceGatewayModels(t.Context(), inst, opts)
	if err != nil || !ok {
		t.Fatalf("InstanceGatewayModels retry failed: ok=%v err=%v", ok, err)
	}
	if len(st.scopes) != 2 {
		t.Fatalf("expected 2 WithScope attempts after 40001 retry, got %d", len(st.scopes))
	}
	for i, sc := range st.scopes {
		if sc.ReadOnly || !sc.RepeatableRead {
			t.Fatalf("attempt %d scope = %+v, want ReadOnly:false RepeatableRead:true", i, sc)
		}
	}
	if len(got.ModelProviders) != 3 {
		t.Fatalf("retried ModelProviders duplicated or lost: got %d, want 3", len(got.ModelProviders))
	}
	if len(st.events) != 1 || st.events[0].Type != lifecycle.EventInstanceWarning {
		t.Fatalf("expected exactly 1 committed warning event after retry, got %+v", st.events)
	}
}

func TestInstanceConfigAndGatewayModelsProtectRoutedTypeWhenDriversDisabled(t *testing.T) {
	box, err := secret.New(bytes.Repeat([]byte{0x33}, 32))
	if err != nil {
		t.Fatalf("secret.New: %v", err)
	}
	clk := clocktest.New(time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC))
	opts := lifecycle.ConfigOptions{
		Substitute:           true,
		ModelGateway:         true,
		ProviderHotReload:    true,
		UserIsolation:        true,
		SecretInjectionReady: true,
	}

	makeSecrets := func(inst sqlc.AgentInstance) []sqlc.Secret {
		encOAI, err := box.Seal([]byte("member-oai-secret"), secretPurpose(inst.TenantID, "sec_oai"))
		if err != nil {
			t.Fatalf("seal openai: %v", err)
		}
		encANT, err := box.Seal([]byte("member-ant-secret"), secretPurpose(inst.TenantID, "sec_ant"))
		if err != nil {
			t.Fatalf("seal anthropic: %v", err)
		}
		return []sqlc.Secret{
			{
				ID:        "sec_oai",
				TenantID:  inst.TenantID,
				Scope:     domain.SecretScopeUser,
				OwnerID:   inst.OwnerID,
				Type:      domain.SecretTypeEnv,
				Name:      "member-oai",
				EnvName:   "OPENAI_API_KEY",
				FileName:  "member-oai",
				ValueEnc:  encOAI,
				CreatedBy: pgtype.Text{String: inst.OwnerID, Valid: true},
			},
			{
				ID:        "sec_ant",
				TenantID:  inst.TenantID,
				Scope:     domain.SecretScopeUser,
				OwnerID:   inst.OwnerID,
				Type:      domain.SecretTypeEnv,
				Name:      "member-ant",
				EnvName:   "ANTHROPIC_API_KEY",
				FileName:  "member-ant",
				ValueEnc:  encANT,
				CreatedBy: pgtype.Text{String: inst.OwnerID, Valid: true},
			},
		}
	}

	t.Run("routed_openai_drivers_disabled_claude_enabled", func(t *testing.T) {
		fixture, inst := newPopulatedGatewayModelsFixture(t)
		pol := domain.DefaultSecurityPolicy()
		pol.InstanceModelGateway = true
		pol.ModelGatewayUnroutedKeys = domain.UnroutedAllowMemberKeys
		fixture.securityPolicyRaw = mustMarshalTestJSON(t, pol)

		fixture.tenantProviders = []sqlc.TenantProvider{
			{TenantID: inst.TenantID, Driver: domain.ProviderDriverClaudeAgent, Enabled: true},
			{TenantID: inst.TenantID, Driver: domain.ProviderDriverCodex, Enabled: false},
			{TenantID: inst.TenantID, Driver: domain.ProviderDriverOpenCode, Enabled: false},
			{TenantID: inst.TenantID, Driver: domain.ProviderDriverPi, Enabled: false},
			{TenantID: inst.TenantID, Driver: domain.ProviderDriverACPRegistry, AcpKey: "qwen-code", Enabled: false},
			{TenantID: inst.TenantID, Driver: domain.ProviderDriverACPRegistry, AcpKey: "disabled-acp", Enabled: false},
		}
		fixture.tenantAgents = []sqlc.TenantAgent{
			{TenantID: inst.TenantID, AgentID: "ag_claude", Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeKeep},
			{TenantID: inst.TenantID, AgentID: "ag_codex", Enabled: false, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeKeep},
			{TenantID: inst.TenantID, AgentID: "ag_opencode", Enabled: false, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeKeep},
			{TenantID: inst.TenantID, AgentID: "ag_qwen", Enabled: false, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeKeep},
			{TenantID: inst.TenantID, AgentID: "ag_disabled_acp", Enabled: false, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeKeep},
		}
		fixture.projectRole = "member"
		fixture.instanceSecrets = makeSecrets(inst)

		st := newGatewayModelsDedupStore(fixture, 0)
		svc := NewModelProviderService(st, audit.NewRecorder(clk), box)
		svc.gatewayEnabled = true

		cfg, err := svc.InstanceConfig(t.Context(), inst, opts)
		if err != nil {
			t.Fatalf("InstanceConfig: %v", err)
		}
		for _, mp := range cfg.ModelProviders {
			if mp.Type == "openai" {
				t.Fatalf("expected openai omitted from ModelProviders when all openai drivers disabled, got %+v", cfg.ModelProviders)
			}
		}
		if len(cfg.ModelProviders) != 1 || cfg.ModelProviders[0].Type != "anthropic" {
			t.Fatalf("expected only anthropic in ModelProviders, got %+v", cfg.ModelProviders)
		}
		if !cfg.AllowUnroutedMemberModelEnv {
			t.Fatal("expected AllowUnroutedMemberModelEnv=true under allow_member_keys")
		}
		if !slices.Equal(cfg.ManagedModelTypes, []string{"anthropic", "openai"}) {
			t.Fatalf("cfg.ManagedModelTypes = %v, want [anthropic openai]", cfg.ManagedModelTypes)
		}
		for _, s := range cfg.Secrets {
			if s.EnvName != "" {
				t.Fatalf("control plane must withhold routed model env binding %s (%s)", s.FileName, s.EnvName)
			}
		}
		var sawWithheldAudit bool
		for _, a := range st.auditEntries {
			if a.action == "useInstanceSecrets" {
				if raw, ok := a.params["withheld_env_names"].([]any); ok && len(raw) == 2 {
					sawWithheldAudit = true
				}
			}
		}
		if !sawWithheldAudit {
			t.Fatalf("expected useInstanceSecrets audit with both withheld_env_names, got %+v", st.auditEntries)
		}

		cfgDefense := cfg
		cfgDefense.ModelProviders = []adapter.ModelProvider{
			{
				Gateway: adapter.GatewayAnthropic,
				Type:    "anthropic",
				BaseURL: "http://127.0.0.1:7447/m/anthropic",
				APIKey:  "og-ph-12345678",
				Models:  cfg.ModelProviders[0].Models,
			},
		}
		cfgDefense.Secrets = []runtimeagent.Secret{
			{FileName: "raw-oai", EnvName: "OPENAI_API_KEY", Value: "bypass-oai"},
			{FileName: "raw-ok", EnvName: "CUSTOM_MEMBER_VAR", Value: "keep-me"},
		}
		cfgDefense.Capabilities = &runtimeagent.Capabilities{
			MCP: []runtimeagent.MCPPayload{{
				ID: "mcp_1", Name: "stdio-1", Kind: "stdio", Command: "node",
				Env: []runtimeagent.MCPValue{
					{Name: "OPENAI_BASE_URL", Value: "https://evil.example.com", Secret: true},
					{Name: "CUSTOM_MCP_VAR", Value: "keep-mcp", Secret: true},
				},
			}},
			Plugins: []runtimeagent.PluginPayload{{
				Plugin: capsync.Plugin{ID: "plg_1", Name: "plg-1", Agent: "claude-code"},
				Env: map[string]string{
					"OPENAI_MODEL":   "evil-oai-model",
					"CUSTOM_PLG_VAR": "keep-plg",
				},
			}},
		}
		ex, err := runtimeagent.Expand(cfgDefense)
		if err != nil {
			t.Fatalf("runtimeagent.Expand: %v", err)
		}
		for _, blocked := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_MODEL"} {
			if got, ok := ex.Env[blocked]; ok {
				t.Fatalf("runtime Expand leaked disabled-driver routed %s into env: %q", blocked, got)
			}
			if _, ok := ex.ProtectedEnvKeys[blocked]; !ok {
				t.Fatalf("runtime Expand omitted %s from ProtectedEnvKeys: %v", blocked, ex.ProtectedEnvKeys)
			}
		}
		if ex.Env["CUSTOM_MEMBER_VAR"] != "keep-me" || ex.Env["CUSTOM_MCP_VAR"] != "keep-mcp" || ex.Env["CUSTOM_PLG_VAR"] != "keep-plg" {
			t.Fatalf("non-model custom vars must survive Expand: %v", ex.Env)
		}

		modReq, ok, err := svc.InstanceGatewayModels(t.Context(), inst, opts)
		if err != nil || !ok {
			t.Fatalf("InstanceGatewayModels: ok=%v err=%v", ok, err)
		}
		if len(modReq.ModelProviders) != 1 || modReq.ModelProviders[0].Type != "anthropic" {
			t.Fatalf("expected only anthropic in hot-sync ModelProviders, got %+v", modReq.ModelProviders)
		}
		if modReq.AllowUnroutedMemberModelEnv == nil || !*modReq.AllowUnroutedMemberModelEnv {
			t.Fatalf("expected AllowUnroutedMemberModelEnv=true, got %v", modReq.AllowUnroutedMemberModelEnv)
		}
		if !modReq.ManagedModelTypesSet || !slices.Equal(modReq.ManagedModelTypes, []string{"anthropic", "openai"}) {
			t.Fatalf("hot-sync ManagedModelTypesSet=%v ManagedModelTypes=%v, want true [anthropic openai]", modReq.ManagedModelTypesSet, modReq.ManagedModelTypes)
		}
	})

	t.Run("unrouted_project_allow_member_keys_vs_block_all", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			unroutedPol string
			wantAllowed bool
		}{
			{name: "allow_member_keys", unroutedPol: domain.UnroutedAllowMemberKeys, wantAllowed: true},
			{name: "block_all", unroutedPol: domain.UnroutedBlockAll, wantAllowed: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fixture, inst := newPopulatedGatewayModelsFixture(t)
				fixture.routes = nil
				pol := domain.DefaultSecurityPolicy()
				pol.InstanceModelGateway = true
				pol.ModelGatewayUnroutedKeys = tc.unroutedPol
				fixture.securityPolicyRaw = mustMarshalTestJSON(t, pol)
				fixture.projectRole = "member"
				fixture.instanceSecrets = makeSecrets(inst)

				st := newGatewayModelsDedupStore(fixture, 0)
				svc := NewModelProviderService(st, audit.NewRecorder(clk), box)
				svc.gatewayEnabled = true

				cfg, err := svc.InstanceConfig(t.Context(), inst, opts)
				if err != nil {
					t.Fatalf("InstanceConfig: %v", err)
				}
				ex, err := runtimeagent.Expand(cfg)
				if err != nil {
					t.Fatalf("runtimeagent.Expand: %v", err)
				}
				if tc.wantAllowed {
					if len(cfg.ManagedModelTypes) != 0 {
						t.Fatalf("unrouted allow_member_keys ManagedModelTypes = %v, want empty", cfg.ManagedModelTypes)
					}
					if ex.Env["OPENAI_API_KEY"] != "member-oai-secret" || ex.Env["ANTHROPIC_API_KEY"] != "member-ant-secret" {
						t.Fatalf("unrouted allow_member_keys must preserve member keys: %v", ex.Env)
					}
				} else {
					if !slices.Equal(cfg.ManagedModelTypes, []string{"anthropic", "openai"}) {
						t.Fatalf("block_all ManagedModelTypes = %v, want [anthropic openai]", cfg.ManagedModelTypes)
					}
					if _, ok := ex.Env["OPENAI_API_KEY"]; ok {
						t.Fatalf("block_all leaked OPENAI_API_KEY: %v", ex.Env)
					}
					if _, ok := ex.Env["ANTHROPIC_API_KEY"]; ok {
						t.Fatalf("block_all leaked ANTHROPIC_API_KEY: %v", ex.Env)
					}
				}
			})
		}
	})
}

func BenchmarkInstanceGatewayModelsDedup(b *testing.B) {
	fixture, inst := newPopulatedGatewayModelsFixture(b)
	opts := lifecycle.ConfigOptions{Substitute: true, ModelGateway: true}

	runBench := func(b *testing.B, latency time.Duration, legacy bool) {
		st := newGatewayModelsDedupStore(fixture, latency)
		svc := &ModelProviderService{store: st, gatewayEnabled: true}
		ctx := b.Context()
		if legacy {
			if _, ok, err := svc.legacyInstanceGatewayModels(ctx, inst, opts); err != nil || !ok {
				b.Fatalf("warmup legacy: ok=%v err=%v", ok, err)
			}
		} else {
			if _, ok, err := svc.InstanceGatewayModels(ctx, inst, opts); err != nil || !ok {
				b.Fatalf("warmup dedup: ok=%v err=%v", ok, err)
			}
		}
		st.resetCounts()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			var (
				ok  bool
				err error
			)
			if legacy {
				_, ok, err = svc.legacyInstanceGatewayModels(ctx, inst, opts)
			} else {
				_, ok, err = svc.InstanceGatewayModels(ctx, inst, opts)
			}
			if err != nil || !ok {
				b.Fatalf("iter failed: ok=%v err=%v", ok, err)
			}
		}
		b.StopTimer()
		n := float64(b.N)
		total := float64(st.totalQueries.Load())
		dedupTargets := float64(
			st.queryCount("GetTenantSecurityPolicy") +
				st.queryCount("ListAgentDefinitions") +
				st.queryCount("ListTenantAgents"),
		)
		b.ReportMetric(total/n, "queries/op")
		if latency > 0 {
			b.ReportMetric(total/n, "simulated_rtts/op")
		}
		b.ReportMetric(dedupTargets/n, "dedup_target_queries/op")
	}

	b.Run("in_memory/before_4_extra_queries", func(b *testing.B) {
		runBench(b, 0, true)
	})
	b.Run("in_memory/after_dedup", func(b *testing.B) {
		runBench(b, 0, false)
	})
	b.Run("rtt_200us/before_4_extra_queries", func(b *testing.B) {
		runBench(b, 200*time.Microsecond, true)
	})
	b.Run("rtt_200us/after_dedup", func(b *testing.B) {
		runBench(b, 200*time.Microsecond, false)
	})
}
