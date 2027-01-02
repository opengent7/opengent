package service

import (
	"context"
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
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type egressCapabilityFakeDB struct {
	mu          sync.Mutex
	skipCounts  bool
	queryCounts map[string]int
	totalQuery  atomic.Int64

	egressRules         []sqlc.EgressRule
	egressRulesErr      error
	presetSettings      []sqlc.EgressPresetSetting
	presetSettingsErr   error
	modelProviders      []sqlc.ListModelProviderEndpointsRow
	modelProvidersErr   error
	overrides           []sqlc.RuntimeCliOverride
	overridesErr        error
	agentPkgSettings    []byte
	agentPkgSettingsErr error
	tenantPkgPolicy     []byte
	tenantPkgPolicyErr  error
	agentDefinitions    []sqlc.AgentDefinition
	agentDefinitionsErr error
	tenantAgents        []sqlc.TenantAgent
	tenantAgentsErr     error
	agentVersions       []sqlc.AgentVersion
	agentVersionsErr    error
	tenantProviders     []sqlc.TenantProvider
	tenantProvidersErr  error
	packageRuntimes     []sqlc.ListEgressPackageRuntimesRow
	packageRuntimesErr  error
	packageTargets      []sqlc.ListEgressPackageTargetsRow
	packageTargetsErr   error
	pendingRequests     []sqlc.ListProjectPendingEgressRequestsRow
	pendingRequestsErr  error

	createdRules []sqlc.EgressRule
	auditInserts int
}

func (db *egressCapabilityFakeDB) record(name string) {
	db.totalQuery.Add(1)
	if db.skipCounts {
		return
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.queryCounts == nil {
		db.queryCounts = map[string]int{}
	}
	db.queryCounts[name]++
}

func (db *egressCapabilityFakeDB) count(name string) int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.queryCounts[name]
}

func (db *egressCapabilityFakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "InsertAuditLog") {
		db.record("InsertAuditLog")
		db.mu.Lock()
		db.auditInserts++
		db.mu.Unlock()
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", query)
}

func (db *egressCapabilityFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "-- name: ListEgressRules "):
		db.record("ListEgressRules")
		if db.egressRulesErr != nil {
			return nil, db.egressRulesErr
		}
		tenantID, _ := args[0].(string)
		projectID, _ := args[1].(pgtype.Text)
		includeProjects, _ := args[2].(bool)
		db.mu.Lock()
		all := append([]sqlc.EgressRule(nil), db.egressRules...)
		db.mu.Unlock()
		filtered := make([]sqlc.EgressRule, 0, len(all))
		for _, r := range all {
			if r.TenantID != tenantID {
				continue
			}
			if !r.ProjectID.Valid || (projectID.Valid && r.ProjectID.String == projectID.String) || includeProjects {
				filtered = append(filtered, r)
			}
		}
		return &egressPresetsSliceRows[sqlc.EgressRule]{rows: filtered}, nil
	case strings.Contains(query, "ListEgressPresetSettings"):
		db.record("ListEgressPresetSettings")
		if db.presetSettingsErr != nil {
			return nil, db.presetSettingsErr
		}
		return &egressPresetsSliceRows[sqlc.EgressPresetSetting]{rows: append([]sqlc.EgressPresetSetting(nil), db.presetSettings...)}, nil
	case strings.Contains(query, "ListModelProviderEndpoints"):
		db.record("ListModelProviderEndpoints")
		if db.modelProvidersErr != nil {
			return nil, db.modelProvidersErr
		}
		return &egressPresetsSliceRows[sqlc.ListModelProviderEndpointsRow]{rows: append([]sqlc.ListModelProviderEndpointsRow(nil), db.modelProviders...)}, nil
	case strings.Contains(query, "ListRuntimeCLIOverrides"):
		db.record("ListRuntimeCLIOverrides")
		if db.overridesErr != nil {
			return nil, db.overridesErr
		}
		return &egressPresetsSliceRows[sqlc.RuntimeCliOverride]{rows: append([]sqlc.RuntimeCliOverride(nil), db.overrides...)}, nil
	case strings.Contains(query, "ListAgentDefinitions"):
		db.record("ListAgentDefinitions")
		if db.agentDefinitionsErr != nil {
			return nil, db.agentDefinitionsErr
		}
		return &egressPresetsSliceRows[sqlc.AgentDefinition]{rows: append([]sqlc.AgentDefinition(nil), db.agentDefinitions...)}, nil
	case strings.Contains(query, "ListTenantAgents"):
		db.record("ListTenantAgents")
		if db.tenantAgentsErr != nil {
			return nil, db.tenantAgentsErr
		}
		return &egressPresetsSliceRows[sqlc.TenantAgent]{rows: append([]sqlc.TenantAgent(nil), db.tenantAgents...)}, nil
	case strings.Contains(query, "ListAllAgentVersions"):
		db.record("ListAllAgentVersions")
		if db.agentVersionsErr != nil {
			return nil, db.agentVersionsErr
		}
		return &egressPresetsSliceRows[sqlc.AgentVersion]{rows: append([]sqlc.AgentVersion(nil), db.agentVersions...)}, nil
	case strings.Contains(query, "ListTenantProviders"):
		db.record("ListTenantProviders")
		if db.tenantProvidersErr != nil {
			return nil, db.tenantProvidersErr
		}
		return &egressPresetsSliceRows[sqlc.TenantProvider]{rows: append([]sqlc.TenantProvider(nil), db.tenantProviders...)}, nil
	case strings.Contains(query, "ListEgressPackageRuntimes"):
		db.record("ListEgressPackageRuntimes")
		if db.packageRuntimesErr != nil {
			return nil, db.packageRuntimesErr
		}
		return &egressPresetsSliceRows[sqlc.ListEgressPackageRuntimesRow]{rows: append([]sqlc.ListEgressPackageRuntimesRow(nil), db.packageRuntimes...)}, nil
	case strings.Contains(query, "ListEgressPackageTargets"):
		db.record("ListEgressPackageTargets")
		if db.packageTargetsErr != nil {
			return nil, db.packageTargetsErr
		}
		return &egressPresetsSliceRows[sqlc.ListEgressPackageTargetsRow]{rows: append([]sqlc.ListEgressPackageTargetsRow(nil), db.packageTargets...)}, nil
	case strings.Contains(query, "ListProjectPendingEgressRequests"):
		db.record("ListProjectPendingEgressRequests")
		if db.pendingRequestsErr != nil {
			return nil, db.pendingRequestsErr
		}
		return &egressPresetsSliceRows[sqlc.ListProjectPendingEgressRequestsRow]{rows: append([]sqlc.ListProjectPendingEgressRequestsRow(nil), db.pendingRequests...)}, nil
	default:
		return nil, fmt.Errorf("unexpected Query: %s", query)
	}
}

func (db *egressCapabilityFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "GetAgentPackageSettings"):
		db.record("GetAgentPackageSettings")
		return egressPresetsBytesRow{val: db.agentPkgSettings, err: db.agentPkgSettingsErr}
	case strings.Contains(query, "GetTenantAgentPackagePolicy"):
		db.record("GetTenantAgentPackagePolicy")
		return egressPresetsBytesRow{val: db.tenantPkgPolicy, err: db.tenantPkgPolicyErr}
	case strings.Contains(query, "CreateEgressRule"):
		db.record("CreateEgressRule")
		row := sqlc.EgressRule{
			ID:          args[0].(string),
			TenantID:    args[1].(string),
			ProjectID:   args[2].(pgtype.Text),
			Domain:      args[3].(string),
			Cidr:        args[4].(string),
			Ports:       slices.Clone(args[5].([]int32)),
			Action:      args[6].(string),
			ExpiresAt:   args[7].(pgtype.Timestamptz),
			Description: args[8].(string),
			Source:      args[9].(string),
			CreatedBy:   args[10].(string),
		}
		db.mu.Lock()
		db.egressRules = append(db.egressRules, row)
		db.createdRules = append(db.createdRules, row)
		db.mu.Unlock()
		return funcRow{scan: func(dest ...any) error {
			return scanEgressPresetsStruct(row, dest)
		}}
	default:
		return egressPresetsBytesRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type egressCapabilityFallbackStore struct {
	db             *egressCapabilityFakeDB
	rttDelay       time.Duration
	withScopeCalls atomic.Int64
	withScopeTx    atomic.Int64
	rtts           atomic.Int64
	roRTTs         atomic.Int64
	rwRTTs         atomic.Int64
	roTxs          atomic.Int64
	rwTxs          atomic.Int64
	mu             sync.Mutex
	scopes         []store.Scope
}

func (s *egressCapabilityFallbackStore) recordRTT(readOnly bool) {
	if s.rttDelay > 0 {
		time.Sleep(s.rttDelay)
	}
	s.rtts.Add(1)
	if readOnly {
		s.roRTTs.Add(1)
	} else {
		s.rwRTTs.Add(1)
	}
}

func (s *egressCapabilityFallbackStore) Queries() *sqlc.Queries {
	return sqlc.New(s.db)
}

func (s *egressCapabilityFallbackStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *egressCapabilityFallbackStore) WithScope(_ context.Context, sc store.Scope, fn func(*sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if sc.ReadOnly {
		s.roTxs.Add(1)
	} else {
		s.rwTxs.Add(1)
	}
	s.mu.Lock()
	s.scopes = append(s.scopes, sc)
	s.mu.Unlock()

	s.recordRTT(sc.ReadOnly)
	counting := &storetest.CountingDBTX{
		DB: s.db,
		OnCall: func() {
			s.recordRTT(sc.ReadOnly)
		},
	}
	err := fn(sqlc.New(counting))
	if err == nil {
		s.recordRTT(sc.ReadOnly)
	}
	return err
}

func (s *egressCapabilityFallbackStore) WithScopeTx(_ context.Context, sc store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.withScopeTx.Add(1)
	if sc.ReadOnly {
		s.roTxs.Add(1)
	} else {
		s.rwTxs.Add(1)
	}
	s.mu.Lock()
	s.scopes = append(s.scopes, sc)
	s.mu.Unlock()

	s.recordRTT(sc.ReadOnly)
	counting := &storetest.CountingDBTX{
		DB: s.db,
		OnCall: func() {
			s.recordRTT(sc.ReadOnly)
		},
	}
	err := fn(sqlc.New(counting), nil)
	if err == nil {
		s.recordRTT(sc.ReadOnly)
	}
	return err
}

func (s *egressCapabilityFallbackStore) lastScope() (store.Scope, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.scopes) == 0 {
		return store.Scope{}, false
	}
	return s.scopes[len(s.scopes)-1], true
}

type egressCapabilityBatchStore struct {
	egressCapabilityFallbackStore
	batchCalls    atomic.Int64
	queuedQueries atomic.Int64
	batchMu       sync.Mutex
	batchScopes   []store.Scope
}

func (s *egressCapabilityBatchStore) WithScopeReadBatch(_ context.Context, sc store.Scope, steps ...func(*sqlc.Queries) error) error {
	sc.ReadOnly = true
	s.batchCalls.Add(1)
	s.roTxs.Add(1)
	s.batchMu.Lock()
	s.batchScopes = append(s.batchScopes, sc)
	s.batchMu.Unlock()

	return storetest.RunReadBatch(s.db, func(captured []storetest.CapturedQuery) error {
		s.queuedQueries.Add(int64(len(captured)))
		s.recordRTT(true)
		return nil
	}, steps...)
}

func (s *egressCapabilityBatchStore) lastBatchScope() (store.Scope, bool) {
	s.batchMu.Lock()
	defer s.batchMu.Unlock()
	if len(s.batchScopes) == 0 {
		return store.Scope{}, false
	}
	return s.batchScopes[len(s.batchScopes)-1], true
}

func richEgressCapabilityFixture(tb testing.TB, tenantID, projectID string, now time.Time) *egressCapabilityFakeDB {
	tb.Helper()
	presetDB := richEgressPresetsFixtureForTB(tb, tenantID)
	future := pgtype.Timestamptz{Time: now.Add(2 * time.Hour), Valid: true}
	past := pgtype.Timestamptz{Time: now.Add(-2 * time.Hour), Valid: true}

	return &egressCapabilityFakeDB{
		egressRules: []sqlc.EgressRule{
			{
				ID:        "egr_tenant_allow",
				TenantID:  tenantID,
				Domain:    "tenant-allowed.example.test",
				Ports:     []int32{443},
				Action:    "allow",
				ExpiresAt: future,
			},
			{
				ID:        "egr_tenant_wildcard",
				TenantID:  tenantID,
				Domain:    "*.corp.example.test",
				Ports:     []int32{80, 443},
				Action:    "allow",
				ExpiresAt: future,
			},
			{
				ID:        "egr_project_allow",
				TenantID:  tenantID,
				ProjectID: pgtype.Text{String: projectID, Valid: true},
				Domain:    "project-only.example.test",
				Ports:     []int32{8443},
				Action:    "allow",
				ExpiresAt: future,
			},
			{
				ID:        "egr_other_project_allow",
				TenantID:  tenantID,
				ProjectID: pgtype.Text{String: "prj_other", Valid: true},
				Domain:    "other-project.example.test",
				Ports:     []int32{443},
				Action:    "allow",
				ExpiresAt: future,
			},
			{
				ID:        "egr_expired_allow",
				TenantID:  tenantID,
				Domain:    "expired-allow.example.test",
				Ports:     []int32{443},
				Action:    "allow",
				ExpiresAt: past,
			},
			{
				ID:        "egr_denied_over_allow_and_pending",
				TenantID:  tenantID,
				Domain:    "blocked.corp.example.test",
				Ports:     []int32{443},
				Action:    "deny",
				ExpiresAt: future,
			},
			{
				ID:        "egr_denied_over_preset",
				TenantID:  tenantID,
				Domain:    "direct-llm.example.test",
				Ports:     []int32{80},
				Action:    "deny",
				ExpiresAt: future,
			},
			{
				ID:        "egr_expired_deny",
				TenantID:  tenantID,
				Domain:    "expired-deny.corp.example.test",
				Ports:     []int32{443},
				Action:    "deny",
				ExpiresAt: past,
			},
		},
		presetSettings:   presetDB.presetSettings,
		modelProviders:   presetDB.modelProviders,
		overrides:        presetDB.overrides,
		agentPkgSettings: presetDB.agentPkgSettings,
		tenantPkgPolicy:  presetDB.tenantPkgPolicy,
		agentDefinitions: presetDB.agentDefinitions,
		tenantAgents:     presetDB.tenantAgents,
		agentVersions:    presetDB.agentVersions,
		tenantProviders:  presetDB.tenantProviders,
		packageRuntimes:  presetDB.packageRuntimes,
		packageTargets:   presetDB.packageTargets,
		pendingRequests: []sqlc.ListProjectPendingEgressRequestsRow{
			{ID: "req_default_ports", Domain: "pending-default.example.test", Ports: nil},
			{ID: "req_custom_port", Domain: "pending-custom.example.test", Ports: []int32{8443}},
			{ID: "req_dup_first", Domain: "pending-dup.example.test", Ports: []int32{443}},
			{ID: "req_dup_second", Domain: "pending-dup.example.test", Ports: []int32{443}},
			{ID: "req_blocked", Domain: "blocked.corp.example.test", Ports: []int32{443}},
			{ID: "req_already_allowed", Domain: "tenant-allowed.example.test", Ports: []int32{443}},
			{ID: "req_expired_allow", Domain: "expired-allow.example.test", Ports: []int32{443}},
		},
	}
}

func richEgressPresetsFixtureForTB(tb testing.TB, tenantID string) *egressPresetsFakeDB {
	tb.Helper()
	sha := strings.Repeat("a", 64)
	sri := "sha512-" + strings.Repeat("A", 86) + "=="
	return &egressPresetsFakeDB{
		presetSettings: []sqlc.EgressPresetSetting{
			{TenantID: tenantID, Preset: "git_hosting", Enabled: false},
			{TenantID: tenantID, Preset: domain.PresetAgentPackages, Enabled: true},
		},
		modelProviders: []sqlc.ListModelProviderEndpointsRow{
			{Type: "openai", BaseUrl: "https://direct-llm.example.test/v1", CredentialMode: domain.CredentialDirect},
			{Type: "anthropic", BaseUrl: "https://sub-llm.example.test/v1", CredentialMode: domain.CredentialSubstitute},
			{Type: "openai", BaseUrl: "https://direct-llm.example.test/v2", CredentialMode: domain.CredentialDirect},
		},
		overrides: []sqlc.RuntimeCliOverride{
			{
				ID:       "rco_1",
				Driver:   "codex",
				Version:  "1.2.0",
				Packages: []byte(fmt.Sprintf(`{"binary":{"linux-x64":{"url":"https://override-codex.example.test/codex.tar.gz","sha256":%q,"command":"bin/codex"}}}`, sha)),
				Status:   domain.AgentVersionPublished,
			},
		},
		agentPkgSettings: []byte(`{"cli_source":"image","allow_tenant_override":true}`),
		tenantPkgPolicy:  []byte(`{"cli_source":"managed"}`),
		agentDefinitions: []sqlc.AgentDefinition{
			{ID: "agt_claude", Key: "claude-code", Kind: domain.AgentKindBuiltin, Executable: "claude", EnabledByDefault: true, VersionPolicy: []byte(`{}`)},
			{ID: "agt_codex", Key: "codex", Kind: domain.AgentKindBuiltin, Executable: "codex", EnabledByDefault: true, VersionPolicy: []byte(`{}`)},
			{ID: "agt_qwen", Key: "qwen-code", Kind: domain.AgentKindACP, Executable: "qwen", Acp: []byte(`{"registry_id":"qwen-code","args":["--acp"]}`), VersionPolicy: []byte(`{}`)},
		},
		tenantAgents: []sqlc.TenantAgent{
			{TenantID: tenantID, AgentID: "agt_claude", Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeFollowLatest},
			{TenantID: tenantID, AgentID: "agt_codex", Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeFollowLatest},
			{TenantID: tenantID, AgentID: "agt_qwen", Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeFollowLatest},
		},
		agentVersions: []sqlc.AgentVersion{
			{
				ID:       "agv_claude_1",
				AgentID:  "agt_claude",
				Version:  "2.0.0",
				Status:   domain.AgentVersionPublished,
				Channel:  pgtype.Text{String: "stable", Valid: true},
				Packages: []byte(fmt.Sprintf(`{"binary":{"linux-x64":{"url":"https://managed-claude.example.test/claude.tar.gz","sha256":%q,"command":"bin/claude"}}}`, sha)),
			},
			{
				ID:       "agv_codex_1",
				AgentID:  "agt_codex",
				Version:  "1.5.0",
				Status:   domain.AgentVersionPublished,
				Channel:  pgtype.Text{String: "stable", Valid: true},
				Packages: []byte(fmt.Sprintf(`{"npm":"@openai/codex@1.5.0","integrity":%q}`, sri)),
			},
			{
				ID:       "agv_qwen_1",
				AgentID:  "agt_qwen",
				Version:  "3.1.0",
				Status:   domain.AgentVersionPublished,
				Channel:  pgtype.Text{String: "stable", Valid: true},
				Packages: []byte(fmt.Sprintf(`{"binary":{"linux-x64":{"url":"https://acp-x64.example.test/qwen.tar.gz","sha256":%q,"command":"bin/qwen"},"linux-arm64":{"url":"https://acp-arm64.example.test/qwen.tar.gz","sha256":%q,"command":"bin/qwen"}}}`, sha, sha)),
			},
		},
		tenantProviders: []sqlc.TenantProvider{
			{TenantID: tenantID, Driver: domain.ProviderDriverACPRegistry, AcpKey: "qwen-code", Enabled: true},
		},
		packageRuntimes: []sqlc.ListEgressPackageRuntimesRow{
			{Version: "1.0.0", AgentConstraints: []byte(`{}`), Recorded: []byte(`[{"qwen-code":"3.1.0"}]`)},
		},
		packageTargets: []sqlc.ListEgressPackageTargetsRow{
			{TargetType: "sandbox", Arch: "amd64", Cluster: []byte(`{}`)},
		},
	}
}

func legacyCapabilityEgress(ctx context.Context, svc *EgressService, projectID string, targets []domain.EgressTarget) ([]CapabilityEgress, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var out []CapabilityEgress
	err = svc.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		var err error
		out, err = svc.targetStatuses(ctx, q, sc.TenantID, projectID, targets)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("capability egress: %w", err)
	}
	return out, nil
}

func richCapabilityTargets() []domain.EgressTarget {
	return []domain.EgressTarget{
		{Domain: "tenant-allowed.example.test", Port: 443},
		{Domain: "api.corp.example.test", Port: 443},
		{Domain: "project-only.example.test", Port: 8443},
		{Domain: "other-project.example.test", Port: 443},
		{Domain: "direct-llm.example.test", Port: 443},
		{Domain: "direct-llm.example.test", Port: 80},
		{Domain: "sub-llm.example.test", Port: 443},
		{Domain: "managed-claude.example.test", Port: 443},
		{Domain: "npm.internal.example.test", Port: 443},
		{Domain: "acp-x64.example.test", Port: 443},
		{Domain: "override-codex.example.test", Port: 443},
		{Domain: "github.com", Port: 443},
		{Domain: "pypi.org", Port: 443},
		{Domain: "blocked.corp.example.test", Port: 443},
		{Domain: "expired-deny.corp.example.test", Port: 443},
		{Domain: "expired-allow.example.test", Port: 443},
		{Domain: "pending-default.example.test", Port: 80},
		{Domain: "pending-default.example.test", Port: 443},
		{Domain: "pending-default.example.test", Port: 8443},
		{Domain: "pending-custom.example.test", Port: 8443},
		{Domain: "pending-custom.example.test", Port: 443},
		{Domain: "pending-dup.example.test", Port: 443},
		{Domain: "unknown.example.test", Port: 443},
		{Domain: "tenant-allowed.example.test", Port: 443},
	}
}

func TestEgressServiceCapabilityEgressAuthBeforeDBAndFastPath(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	clk := clocktest.New(now)

	for _, tc := range []struct {
		name    string
		targets []domain.EgressTarget
	}{
		{name: "nil_targets", targets: nil},
		{name: "empty_targets", targets: []domain.EgressTarget{}},
		{name: "non_empty_targets", targets: []domain.EgressTarget{{Domain: "api.example.test", Port: 443}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &egressCapabilityFakeDB{}
			bs := &egressCapabilityBatchStore{egressCapabilityFallbackStore: egressCapabilityFallbackStore{db: db}}
			svc := &EgressService{store: bs, clock: clk}

			if _, err := svc.CapabilityEgress(context.Background(), "prj_1", tc.targets); err == nil {
				t.Fatal("expected error for missing tenant scope")
			}
			if bs.batchCalls.Load() != 0 || bs.withScopeCalls.Load() != 0 || bs.rtts.Load() != 0 || db.totalQuery.Load() != 0 {
				t.Fatalf("expected 0 DB work on auth failure, got batch=%d withScope=%d rtts=%d queries=%d",
					bs.batchCalls.Load(), bs.withScopeCalls.Load(), bs.rtts.Load(), db.totalQuery.Load())
			}
		})
	}
}

func TestEgressServiceCapabilityEgressEmptyTargetsZeroDBRTTs(t *testing.T) {
	const (
		tenantID  = "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
		userID    = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"
		projectID = "prj_01j9z3k6x8q2w5e7r9t1y3u5i7"
	)
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	clk := clocktest.New(now)
	ctx := egressPresetsAuthCtx(tenantID, userID, authz.Member)

	for _, proj := range []struct {
		name              string
		projectID         string
		wantLegacyQueries int64
		wantLegacyRTTs    int64
	}{
		{name: "tenant_scoped", projectID: "", wantLegacyQueries: 12, wantLegacyRTTs: 14},
		{name: "project_scoped", projectID: projectID, wantLegacyQueries: 13, wantLegacyRTTs: 15},
	} {
		t.Run(proj.name, func(t *testing.T) {
			for _, targets := range []struct {
				name string
				vals []domain.EgressTarget
			}{
				{name: "nil_slice", vals: nil},
				{name: "empty_slice", vals: []domain.EgressTarget{}},
			} {
				t.Run(targets.name, func(t *testing.T) {
					legacyDB := richEgressCapabilityFixture(t, tenantID, projectID, now)
					legacyStore := &egressCapabilityFallbackStore{db: legacyDB}
					legacySvc := &EgressService{store: legacyStore, clock: clk, substitution: true}
					want, err := legacyCapabilityEgress(ctx, legacySvc, proj.projectID, targets.vals)
					if err != nil {
						t.Fatalf("legacyCapabilityEgress: %v", err)
					}
					if legacyDB.totalQuery.Load() != proj.wantLegacyQueries || legacyStore.rwRTTs.Load() != proj.wantLegacyRTTs {
						t.Fatalf("legacy baseline mismatch: queries=%d (want %d), rwRTTs=%d (want %d)",
							legacyDB.totalQuery.Load(), proj.wantLegacyQueries, legacyStore.rwRTTs.Load(), proj.wantLegacyRTTs)
					}

					for _, mode := range []string{"batch", "fallback"} {
						t.Run(mode, func(t *testing.T) {
							db := richEgressCapabilityFixture(t, tenantID, projectID, now)
							var st Store
							var bs *egressCapabilityBatchStore
							var fs *egressCapabilityFallbackStore
							if mode == "batch" {
								bs = &egressCapabilityBatchStore{egressCapabilityFallbackStore: egressCapabilityFallbackStore{db: db}}
								st = bs
							} else {
								fs = &egressCapabilityFallbackStore{db: db}
								st = fs
							}
							svc := &EgressService{store: st, clock: clk, substitution: true}
							got, err := svc.CapabilityEgress(ctx, proj.projectID, targets.vals)
							if err != nil {
								t.Fatalf("CapabilityEgress(%s): %v", mode, err)
							}
							if got == nil {
								t.Fatalf("CapabilityEgress(%s) returned nil slice, want non-nil empty slice matching targetStatuses", mode)
							}
							if !reflect.DeepEqual(got, want) {
								t.Fatalf("CapabilityEgress(%s) mismatch: got=%#v want=%#v", mode, got, want)
							}
							if db.totalQuery.Load() != 0 {
								t.Fatalf("CapabilityEgress(%s) executed %d queries on empty targets, want 0", mode, db.totalQuery.Load())
							}
							if mode == "batch" {
								if bs.batchCalls.Load() != 0 || bs.withScopeCalls.Load() != 0 || bs.rtts.Load() != 0 {
									t.Fatalf("batch empty targets DB activity: batch=%d withScope=%d rtts=%d, want 0/0/0",
										bs.batchCalls.Load(), bs.withScopeCalls.Load(), bs.rtts.Load())
								}
							} else {
								if fs.withScopeCalls.Load() != 0 || fs.rtts.Load() != 0 {
									t.Fatalf("fallback empty targets DB activity: withScope=%d rtts=%d, want 0/0",
										fs.withScopeCalls.Load(), fs.rtts.Load())
								}
							}
						})
					}
				})
			}
		})
	}
}

func TestEgressServiceCapabilityEgressReadBatchDualModeParity(t *testing.T) {
	const (
		tenantID  = "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
		userID    = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"
		projectID = "prj_01j9z3k6x8q2w5e7r9t1y3u5i7"
	)
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	clk := clocktest.New(now)
	ctx := egressPresetsAuthCtx(tenantID, userID, authz.Member)
	targets := richCapabilityTargets()

	scenarios := []struct {
		name         string
		projectID    string
		substitution bool
		npmRegistry  string
		mutate       func(*egressCapabilityFakeDB)
	}{
		{
			name:         "tenant_scoped_rich_substitution_on",
			projectID:    "",
			substitution: true,
		},
		{
			name:         "project_scoped_rich_substitution_on",
			projectID:    projectID,
			substitution: true,
		},
		{
			name:         "project_scoped_substitution_off_custom_registry",
			projectID:    projectID,
			substitution: false,
			npmRegistry:  "https://npm.internal.example.test",
		},
		{
			name:         "project_scoped_presets_disabled",
			projectID:    projectID,
			substitution: true,
			mutate: func(db *egressCapabilityFakeDB) {
				db.presetSettings = []sqlc.EgressPresetSetting{
					{TenantID: tenantID, Preset: domain.PresetModelProviders, Enabled: false},
					{TenantID: tenantID, Preset: domain.PresetAgentPackages, Enabled: false},
					{TenantID: tenantID, Preset: "package_managers", Enabled: false},
					{TenantID: tenantID, Preset: "git_hosting", Enabled: true},
				}
			},
		},
		{
			name:         "tenant_scoped_empty_overrides_runtimes_targets",
			projectID:    "",
			substitution: true,
			mutate: func(db *egressCapabilityFakeDB) {
				db.overrides = nil
				db.packageRuntimes = nil
				db.packageTargets = nil
			},
		},
		{
			name:         "project_scoped_image_source_override_disallowed",
			projectID:    projectID,
			substitution: true,
			mutate: func(db *egressCapabilityFakeDB) {
				db.agentPkgSettings = []byte(`{"cli_source":"image","allow_tenant_override":false}`)
			},
		},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			refDB := richEgressCapabilityFixture(t, tenantID, projectID, now)
			if sc.mutate != nil {
				sc.mutate(refDB)
			}
			refSvc := &EgressService{clock: clk, substitution: sc.substitution, npmRegistry: sc.npmRegistry}
			want, err := refSvc.targetStatuses(ctx, sqlc.New(refDB), tenantID, sc.projectID, targets)
			if err != nil {
				t.Fatalf("reference targetStatuses: %v", err)
			}

			if sc.name == "project_scoped_rich_substitution_on" {
				byTarget := make(map[domain.EgressTarget]CapabilityEgress, len(want))
				for _, item := range want {
					byTarget[item.EgressTarget] = item
				}
				assertStatus := func(dom string, port int32, wantStatus, wantReqID string) {
					t.Helper()
					got := byTarget[domain.EgressTarget{Domain: dom, Port: port}]
					if got.Status != wantStatus || got.RequestID != wantReqID {
						t.Fatalf("target %s:%d = {status:%q req:%q}, want {status:%q req:%q}",
							dom, port, got.Status, got.RequestID, wantStatus, wantReqID)
					}
				}
				assertStatus("tenant-allowed.example.test", 443, domain.EgressAllowed, "")
				assertStatus("api.corp.example.test", 443, domain.EgressAllowed, "")
				assertStatus("project-only.example.test", 8443, domain.EgressAllowed, "")
				assertStatus("other-project.example.test", 443, domain.EgressMissing, "")
				assertStatus("direct-llm.example.test", 443, domain.EgressAllowed, "")
				assertStatus("direct-llm.example.test", 80, domain.EgressDenied, "")
				assertStatus("sub-llm.example.test", 443, domain.EgressMissing, "")
				assertStatus("managed-claude.example.test", 443, domain.EgressAllowed, "")
				assertStatus("npm.internal.example.test", 443, domain.EgressMissing, "")
				assertStatus("acp-x64.example.test", 443, domain.EgressAllowed, "")
				assertStatus("override-codex.example.test", 443, domain.EgressAllowed, "")
				assertStatus("github.com", 443, domain.EgressMissing, "")
				assertStatus("pypi.org", 443, domain.EgressAllowed, "")
				assertStatus("blocked.corp.example.test", 443, domain.EgressDenied, "")
				assertStatus("expired-deny.corp.example.test", 443, domain.EgressAllowed, "")
				assertStatus("expired-allow.example.test", 443, domain.EgressPending, "req_expired_allow")
				assertStatus("pending-default.example.test", 80, domain.EgressPending, "req_default_ports")
				assertStatus("pending-default.example.test", 443, domain.EgressPending, "req_default_ports")
				assertStatus("pending-default.example.test", 8443, domain.EgressMissing, "")
				assertStatus("pending-custom.example.test", 8443, domain.EgressPending, "req_custom_port")
				assertStatus("pending-custom.example.test", 443, domain.EgressMissing, "")
				assertStatus("pending-dup.example.test", 443, domain.EgressPending, "req_dup_second")
				assertStatus("unknown.example.test", 443, domain.EgressMissing, "")
			}
			if sc.name == "project_scoped_substitution_off_custom_registry" {
				byTarget := make(map[domain.EgressTarget]CapabilityEgress, len(want))
				for _, item := range want {
					byTarget[item.EgressTarget] = item
				}
				if byTarget[domain.EgressTarget{Domain: "sub-llm.example.test", Port: 443}].Status != domain.EgressAllowed {
					t.Fatalf("expected sub-llm.example.test allowed when substitution=false")
				}
				if byTarget[domain.EgressTarget{Domain: "npm.internal.example.test", Port: 443}].Status != domain.EgressAllowed {
					t.Fatalf("expected npm.internal.example.test allowed for custom npmRegistry")
				}
			}
			if sc.name == "project_scoped_presets_disabled" {
				byTarget := make(map[domain.EgressTarget]CapabilityEgress, len(want))
				for _, item := range want {
					byTarget[item.EgressTarget] = item
				}
				for _, dom := range []string{"direct-llm.example.test", "managed-claude.example.test", "acp-x64.example.test", "pypi.org"} {
					if got := byTarget[domain.EgressTarget{Domain: dom, Port: 443}].Status; got != domain.EgressMissing {
						t.Fatalf("expected %s missing when preset disabled, got %q", dom, got)
					}
				}
				if got := byTarget[domain.EgressTarget{Domain: "github.com", Port: 443}].Status; got != domain.EgressAllowed {
					t.Fatalf("expected github.com allowed when git_hosting enabled, got %q", got)
				}
			}

			wantQueries := int64(12)
			wantPendingCalls := 0
			wantLegacyRTTs := int64(14)
			if sc.projectID != "" {
				wantQueries = 13
				wantPendingCalls = 1
				wantLegacyRTTs = 15
			}

			legacyDB := richEgressCapabilityFixture(t, tenantID, projectID, now)
			if sc.mutate != nil {
				sc.mutate(legacyDB)
			}
			legacyStore := &egressCapabilityFallbackStore{db: legacyDB}
			legacySvc := &EgressService{store: legacyStore, clock: clk, substitution: sc.substitution, npmRegistry: sc.npmRegistry}
			legacyGot, err := legacyCapabilityEgress(ctx, legacySvc, sc.projectID, targets)
			if err != nil {
				t.Fatalf("legacyCapabilityEgress: %v", err)
			}
			if !reflect.DeepEqual(legacyGot, want) {
				t.Fatalf("legacyCapabilityEgress mismatch:\ngot:  %#v\nwant: %#v", legacyGot, want)
			}
			if legacyDB.totalQuery.Load() != wantQueries || legacyStore.rwRTTs.Load() != wantLegacyRTTs || legacyStore.roRTTs.Load() != 0 {
				t.Fatalf("legacy baseline counts: queries=%d (want %d) rwRTTs=%d (want %d) roRTTs=%d (want 0)",
					legacyDB.totalQuery.Load(), wantQueries, legacyStore.rwRTTs.Load(), wantLegacyRTTs, legacyStore.roRTTs.Load())
			}

			wantScope := store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true, RepeatableRead: true}

			for _, mode := range []string{"batch", "fallback"} {
				t.Run(mode, func(t *testing.T) {
					db := richEgressCapabilityFixture(t, tenantID, projectID, now)
					if sc.mutate != nil {
						sc.mutate(db)
					}
					var st Store
					var bs *egressCapabilityBatchStore
					var fs *egressCapabilityFallbackStore
					if mode == "batch" {
						bs = &egressCapabilityBatchStore{egressCapabilityFallbackStore: egressCapabilityFallbackStore{db: db}}
						st = bs
					} else {
						fs = &egressCapabilityFallbackStore{db: db}
						st = fs
					}
					svc := &EgressService{store: st, clock: clk, substitution: sc.substitution, npmRegistry: sc.npmRegistry}
					got, err := svc.CapabilityEgress(ctx, sc.projectID, targets)
					if err != nil {
						t.Fatalf("CapabilityEgress(%s): %v", mode, err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("CapabilityEgress(%s) mismatch:\ngot:  %#v\nwant: %#v", mode, got, want)
					}
					if db.totalQuery.Load() != wantQueries {
						t.Fatalf("CapabilityEgress(%s) total queries = %d, want %d", mode, db.totalQuery.Load(), wantQueries)
					}
					if db.count("ListProjectPendingEgressRequests") != wantPendingCalls {
						t.Fatalf("CapabilityEgress(%s) pending request query count = %d, want %d",
							mode, db.count("ListProjectPendingEgressRequests"), wantPendingCalls)
					}
					if db.count("ListRuntimeCLIOverrides") != 1 {
						t.Fatalf("CapabilityEgress(%s) ListRuntimeCLIOverrides count = %d, want 1",
							mode, db.count("ListRuntimeCLIOverrides"))
					}

					if mode == "batch" {
						if bs.batchCalls.Load() != 1 || bs.withScopeCalls.Load() != 0 {
							t.Fatalf("batch calls=%d withScope=%d, want 1/0", bs.batchCalls.Load(), bs.withScopeCalls.Load())
						}
						if bs.rtts.Load() != 1 || bs.roRTTs.Load() != 1 || bs.rwRTTs.Load() != 0 {
							t.Fatalf("batch RTTs total=%d ro=%d rw=%d, want 1/1/0", bs.rtts.Load(), bs.roRTTs.Load(), bs.rwRTTs.Load())
						}
						if bs.queuedQueries.Load() != wantQueries {
							t.Fatalf("batch queuedQueries=%d, want %d", bs.queuedQueries.Load(), wantQueries)
						}
						gotScope, ok := bs.lastBatchScope()
						if !ok || gotScope != wantScope {
							t.Fatalf("batch scope = %+v (ok=%v), want %+v", gotScope, ok, wantScope)
						}
					} else {
						if fs.withScopeCalls.Load() != 1 || fs.roTxs.Load() != 1 || fs.rwTxs.Load() != 0 {
							t.Fatalf("fallback calls=%d roTxs=%d rwTxs=%d, want 1/1/0",
								fs.withScopeCalls.Load(), fs.roTxs.Load(), fs.rwTxs.Load())
						}
						gotScope, ok := fs.lastScope()
						if !ok || gotScope != wantScope {
							t.Fatalf("fallback scope = %+v (ok=%v), want %+v", gotScope, ok, wantScope)
						}
					}
				})
			}
		})
	}
}

func TestEgressServiceCapabilityEgressErrorPrecedence(t *testing.T) {
	const (
		tenantID  = "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
		userID    = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"
		projectID = "prj_01j9z3k6x8q2w5e7r9t1y3u5i7"
	)
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	clk := clocktest.New(now)
	ctx := egressPresetsAuthCtx(tenantID, userID, authz.Member)
	targets := []domain.EgressTarget{{Domain: "api.example.test", Port: 443}}

	errRules := errors.New("boom: egress rules")
	errPresetSettings := errors.New("boom: preset settings")
	errModelProviders := errors.New("boom: model providers")
	errOverrides := errors.New("boom: overrides")
	errPkgSettings := errors.New("boom: pkg settings")
	errTenantPolicy := errors.New("boom: tenant policy")
	errAgentDefs := errors.New("boom: agent defs")
	errTenantAgents := errors.New("boom: tenant agents")
	errAgentVersions := errors.New("boom: agent versions")
	errTenantProviders := errors.New("boom: tenant providers")
	errPkgRuntimes := errors.New("boom: pkg runtimes")
	errPkgTargets := errors.New("boom: pkg targets")
	errPendingReqs := errors.New("boom: pending requests")

	cases := []struct {
		name      string
		projectID string
		mutate    func(*egressCapabilityFakeDB)
		wantErr   error
		wantSubs  string
	}{
		{
			name:      "step1_rules_beats_preset_settings",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.egressRulesErr = errRules
				db.presetSettingsErr = errPresetSettings
			},
			wantErr: errRules,
		},
		{
			name:      "step2_preset_settings_beats_model_providers",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.presetSettingsErr = errPresetSettings
				db.modelProvidersErr = errModelProviders
			},
			wantErr: errPresetSettings,
		},
		{
			name:      "step3_model_providers_beats_overrides",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.modelProvidersErr = errModelProviders
				db.overridesErr = errOverrides
			},
			wantErr: errModelProviders,
		},
		{
			name:      "step4_overrides_beats_pkg_settings",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.overridesErr = errOverrides
				db.agentPkgSettingsErr = errPkgSettings
			},
			wantErr: errOverrides,
		},
		{
			name:      "step5_pkg_settings_query_beats_tenant_policy",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.agentPkgSettingsErr = errPkgSettings
				db.tenantPkgPolicyErr = errTenantPolicy
			},
			wantErr: errPkgSettings,
		},
		{
			name:      "step5_invalid_pkg_settings_beats_step6_db_err",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.agentPkgSettings = []byte(`{"cli_source":"bogus"}`)
				db.tenantPkgPolicyErr = errTenantPolicy
				db.agentDefinitionsErr = errAgentDefs
			},
			wantSubs: "cli_source",
		},
		{
			name:      "step5_corrupt_pkg_settings_json_beats_step6_db_err",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.agentPkgSettings = []byte(`{not-json`)
				db.tenantPkgPolicyErr = errTenantPolicy
			},
			wantSubs: "decode agent package settings",
		},
		{
			name:      "step6_tenant_policy_query_beats_agent_defs",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.tenantPkgPolicyErr = errTenantPolicy
				db.agentDefinitionsErr = errAgentDefs
			},
			wantErr: errTenantPolicy,
		},
		{
			name:      "step6_corrupt_tenant_policy_json_beats_step7_db_err",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.tenantPkgPolicy = []byte(`{not-json`)
				db.agentDefinitionsErr = errAgentDefs
			},
			wantSubs: "decode tenant agent package policy",
		},
		{
			name:      "step7_agent_defs_beats_tenant_agents",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.agentDefinitionsErr = errAgentDefs
				db.tenantAgentsErr = errTenantAgents
			},
			wantErr: errAgentDefs,
		},
		{
			name:      "step8_tenant_agents_beats_agent_versions",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.tenantAgentsErr = errTenantAgents
				db.agentVersionsErr = errAgentVersions
			},
			wantErr: errTenantAgents,
		},
		{
			name:      "step9_agent_versions_beats_tenant_providers",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.agentVersionsErr = errAgentVersions
				db.tenantProvidersErr = errTenantProviders
			},
			wantErr: errAgentVersions,
		},
		{
			name:      "step10_tenant_providers_beats_pkg_runtimes",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.tenantProvidersErr = errTenantProviders
				db.packageRuntimesErr = errPkgRuntimes
			},
			wantErr: errTenantProviders,
		},
		{
			name:      "step11_pkg_runtimes_beats_pkg_targets",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.packageRuntimesErr = errPkgRuntimes
				db.packageTargetsErr = errPkgTargets
			},
			wantErr: errPkgRuntimes,
		},
		{
			name:      "step12_pkg_targets_beats_pending_requests",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.packageTargetsErr = errPkgTargets
				db.pendingRequestsErr = errPendingReqs
			},
			wantErr: errPkgTargets,
		},
		{
			name:      "step12_invalid_recorded_json_beats_step13_pending_requests",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.presetSettings = []sqlc.EgressPresetSetting{
					{TenantID: tenantID, Preset: domain.PresetAgentPackages, Enabled: false},
				}
				db.packageRuntimes = []sqlc.ListEgressPackageRuntimesRow{
					{Version: "1.0.0", Recorded: []byte(`{not-array`)},
				}
				db.pendingRequestsErr = errPendingReqs
			},
			wantSubs: "capability egress:",
		},
		{
			name:      "step13_pending_requests_project_scoped",
			projectID: projectID,
			mutate: func(db *egressCapabilityFakeDB) {
				db.pendingRequestsErr = errPendingReqs
			},
			wantErr: errPendingReqs,
		},
		{
			name:      "tenant_scoped_step12_pkg_targets",
			projectID: "",
			mutate: func(db *egressCapabilityFakeDB) {
				db.packageTargetsErr = errPkgTargets
			},
			wantErr: errPkgTargets,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			refDB := richEgressCapabilityFixture(t, tenantID, projectID, now)
			tc.mutate(refDB)
			refSvc := &EgressService{clock: clk}
			_, refErr := refSvc.targetStatuses(ctx, sqlc.New(refDB), tenantID, tc.projectID, targets)
			if refErr == nil {
				t.Fatal("expected reference targetStatuses error")
			}

			for _, mode := range []string{"batch", "fallback"} {
				t.Run(mode, func(t *testing.T) {
					db := richEgressCapabilityFixture(t, tenantID, projectID, now)
					tc.mutate(db)
					var st Store
					if mode == "batch" {
						st = &egressCapabilityBatchStore{egressCapabilityFallbackStore: egressCapabilityFallbackStore{db: db}}
					} else {
						st = &egressCapabilityFallbackStore{db: db}
					}
					svc := &EgressService{store: st, clock: clk}
					_, err := svc.CapabilityEgress(ctx, tc.projectID, targets)
					if err == nil {
						t.Fatalf("expected error in %s mode", mode)
					}
					if !strings.HasPrefix(err.Error(), "capability egress: ") {
						t.Fatalf("expected 'capability egress: ' prefix, got %q", err.Error())
					}
					if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
						t.Fatalf("got err=%v, want errors.Is(_, %v)", err, tc.wantErr)
					}
					if tc.wantSubs != "" && !strings.Contains(err.Error(), tc.wantSubs) {
						t.Fatalf("got err=%q, want substring %q", err.Error(), tc.wantSubs)
					}
					if err.Error() != "capability egress: "+refErr.Error() {
						t.Fatalf("error parity mismatch (%s):\ngot:  %q\nwant: %q", mode, err.Error(), "capability egress: "+refErr.Error())
					}
					if errs.From(err).Code != errs.From(refErr).Code {
						t.Fatalf("error code mismatch (%s): got %v, want %v", mode, errs.From(err).Code, errs.From(refErr).Code)
					}
				})
			}
		})
	}
}

func TestEgressServiceAllowCapabilityEgressTxPreserved(t *testing.T) {
	const (
		tenantID  = "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
		userID    = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"
		projectID = "prj_01j9z3k6x8q2w5e7r9t1y3u5i7"
	)
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	clk := clocktest.New(now)
	ctx := egressPresetsAuthCtx(tenantID, userID, authz.TenantAdmin)

	targets := []domain.EgressTarget{
		{Domain: "tenant-allowed.example.test", Port: 443},
		{Domain: "blocked.corp.example.test", Port: 443},
		{Domain: "pending-default.example.test", Port: 443},
		{Domain: "new-missing.example.test", Port: 443},
	}

	t.Run("AllowCapabilityEgressTx_uses_caller_tx_targetStatuses", func(t *testing.T) {
		db := richEgressCapabilityFixture(t, tenantID, projectID, now)
		bs := &egressCapabilityBatchStore{egressCapabilityFallbackStore: egressCapabilityFallbackStore{db: db}}
		svc := &EgressService{store: bs, audit: audit.NewRecorder(clk), clock: clk, substitution: true}

		err := svc.AllowCapabilityEgressTx(ctx, sqlc.New(db), nil, tenantID, userID, AllowEgressInput{
			ProjectID:    projectID,
			Targets:      targets,
			Description:  "plugin allow",
			Action:       "allowAgentPluginEgress",
			ResourceType: "agent_plugin",
			ResourceID:   "plg_1",
		})
		if err != nil {
			t.Fatalf("AllowCapabilityEgressTx: %v", err)
		}
		if bs.batchCalls.Load() != 0 {
			t.Fatalf("AllowCapabilityEgressTx must stay on caller tx, got batchCalls=%d", bs.batchCalls.Load())
		}
		if len(db.createdRules) != 1 || db.createdRules[0].Domain != "new-missing.example.test" {
			t.Fatalf("createdRules = %+v, want only new-missing.example.test", db.createdRules)
		}
		if db.auditInserts != 1 {
			t.Fatalf("auditInserts = %d, want 1", db.auditInserts)
		}
	})

	t.Run("AllowCapabilityEgress_write_tx_then_batched_RO_read", func(t *testing.T) {
		db := richEgressCapabilityFixture(t, tenantID, projectID, now)
		bs := &egressCapabilityBatchStore{egressCapabilityFallbackStore: egressCapabilityFallbackStore{db: db}}
		svc := &EgressService{store: bs, audit: audit.NewRecorder(clk), clock: clk, substitution: true}

		got, err := svc.AllowCapabilityEgress(ctx, AllowEgressInput{
			ProjectID:    projectID,
			Targets:      targets,
			Description:  "mcp allow",
			Action:       "allowMcpServerEgress",
			ResourceType: "mcp_server",
			ResourceID:   "mcp_1",
		})
		if err != nil {
			t.Fatalf("AllowCapabilityEgress: %v", err)
		}
		if bs.withScopeTx.Load() != 1 || bs.batchCalls.Load() != 1 {
			t.Fatalf("AllowCapabilityEgress calls: withScopeTx=%d batchCalls=%d, want 1/1",
				bs.withScopeTx.Load(), bs.batchCalls.Load())
		}
		if len(got) != len(targets) {
			t.Fatalf("len(got) = %d, want %d", len(got), len(targets))
		}
		if got[3].Domain != "new-missing.example.test" || got[3].Status != domain.EgressAllowed {
			t.Fatalf("newly allowed target status = %+v, want allowed", got[3])
		}
	})
}

func BenchmarkEgressServiceCapabilityEgressReadBatch(b *testing.B) {
	const (
		tenantID  = "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
		userID    = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"
		projectID = "prj_01j9z3k6x8q2w5e7r9t1y3u5i7"
	)
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	clk := clocktest.New(now)
	ctx := egressPresetsAuthCtx(tenantID, userID, authz.Member)
	targets := richCapabilityTargets()

	cases := []struct {
		name      string
		projectID string
		targets   []domain.EgressTarget
	}{
		{name: "EmptyTargets_ProjectScoped", projectID: projectID, targets: nil},
		{name: "TenantScoped", projectID: "", targets: targets},
		{name: "ProjectScoped", projectID: projectID, targets: targets},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			for _, rtt := range []struct {
				name  string
				delay time.Duration
			}{
				{name: "0msRTT", delay: 0},
				{name: "1msRTT", delay: time.Millisecond},
			} {
				b.Run(rtt.name, func(b *testing.B) {
					b.Run("Before_RW_WithScope", func(b *testing.B) {
						db := richEgressCapabilityFixture(b, tenantID, projectID, now)
						db.skipCounts = true
						st := &egressCapabilityFallbackStore{db: db, rttDelay: rtt.delay}
						svc := &EgressService{store: st, clock: clk, substitution: true}
						b.ResetTimer()
						for b.Loop() {
							if _, err := legacyCapabilityEgress(ctx, svc, tc.projectID, tc.targets); err != nil {
								b.Fatal(err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
						b.ReportMetric(float64(st.roRTTs.Load())/float64(b.N), "ro_rtts/op")
						b.ReportMetric(float64(st.rwRTTs.Load())/float64(b.N), "rw_rtts/op")
						b.ReportMetric(float64(db.totalQuery.Load())/float64(b.N), "queries/op")
					})

					b.Run("After_RO_WithScopeReadBatch", func(b *testing.B) {
						db := richEgressCapabilityFixture(b, tenantID, projectID, now)
						db.skipCounts = true
						st := &egressCapabilityBatchStore{
							egressCapabilityFallbackStore: egressCapabilityFallbackStore{db: db, rttDelay: rtt.delay},
						}
						svc := &EgressService{store: st, clock: clk, substitution: true}
						b.ResetTimer()
						for b.Loop() {
							if _, err := svc.CapabilityEgress(ctx, tc.projectID, tc.targets); err != nil {
								b.Fatal(err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
						b.ReportMetric(float64(st.roRTTs.Load())/float64(b.N), "ro_rtts/op")
						b.ReportMetric(float64(st.rwRTTs.Load())/float64(b.N), "rw_rtts/op")
						b.ReportMetric(float64(db.totalQuery.Load())/float64(b.N), "queries/op")
					})
				})
			}
		})
	}
}
