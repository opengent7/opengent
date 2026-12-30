package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var errEgressSyncBatchQueued = errors.New("test: sqlc query queued into egress sync read batch")

type egressSyncCapturedQuery struct {
	sql  string
	args []any
}

type egressSyncCaptureDBTX struct {
	queries []egressSyncCapturedQuery
}

func (c *egressSyncCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, egressSyncCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errEgressSyncBatchQueued
}

func (c *egressSyncCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, egressSyncCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errEgressSyncBatchQueued
}

func (c *egressSyncCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, egressSyncCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return egressSyncCaptureRow{}
}

type egressSyncCaptureRow struct{}

func (egressSyncCaptureRow) Scan(_ ...any) error { return errEgressSyncBatchQueued }

type egressSyncReplayDBTX struct {
	db       *egressSyncFakeDB
	captured []egressSyncCapturedQuery
	used     int
}

func (r *egressSyncReplayDBTX) nextCaptured(sql string, args []any) (egressSyncCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return egressSyncCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	if q.sql != sql {
		return egressSyncCapturedQuery{}, fmt.Errorf("replay SQL mismatch: got %q, captured %q", sql, q.sql)
	}
	if !reflect.DeepEqual(q.args, args) {
		return egressSyncCapturedQuery{}, fmt.Errorf("replay args mismatch: got %#v, captured %#v", args, q.args)
	}
	return q, nil
}

func (r *egressSyncReplayDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *egressSyncReplayDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *egressSyncReplayDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return egressPresetsBytesRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type egressSyncTenantFixture struct {
	rules              []sqlc.EgressRule
	rulesErr           error
	presetSettings     []sqlc.EgressPresetSetting
	presetSettingsErr  error
	modelProviders     []sqlc.ListModelProviderEndpointsRow
	modelProvidersErr  error
	tenantPkgPolicy    []byte
	tenantPkgPolicyErr error
	tenantAgents       []sqlc.TenantAgent
	tenantAgentsErr    error
	tenantProviders    []sqlc.TenantProvider
	tenantProvidersErr error
	packageRuntimes    []sqlc.ListEgressPackageRuntimesRow
	packageRuntimesErr error
	packageTargets     []sqlc.ListEgressPackageTargetsRow
	packageTargetsErr  error
}

type egressSyncFakeDB struct {
	mu           sync.Mutex
	queryCounts  map[string]int
	tenantCounts map[string]map[string]int
	hashes       map[string]string

	nodes     []sqlc.ListEgressNodesRow
	instances []fakeEgressInstance

	overrides           []sqlc.RuntimeCliOverride
	overridesErr        error
	agentPkgSettings    []byte
	agentPkgSettingsErr error
	agentDefinitions    []sqlc.AgentDefinition
	agentDefinitionsErr error
	agentVersions       []sqlc.AgentVersion
	agentVersionsErr    error

	tenants map[string]*egressSyncTenantFixture
}

func (db *egressSyncFakeDB) record(queryName, tenantID string) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.queryCounts == nil {
		db.queryCounts = map[string]int{}
	}
	db.queryCounts[queryName]++
	if tenantID != "" {
		if db.tenantCounts == nil {
			db.tenantCounts = map[string]map[string]int{}
		}
		if db.tenantCounts[tenantID] == nil {
			db.tenantCounts[tenantID] = map[string]int{}
		}
		db.tenantCounts[tenantID][queryName]++
	}
}

func (db *egressSyncFakeDB) count(queryName string) int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.queryCounts[queryName]
}

func (db *egressSyncFakeDB) tenantCount(tenantID, queryName string) int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.tenantCounts[tenantID][queryName]
}

func (db *egressSyncFakeDB) tenantFixture(tenantID string) *egressSyncTenantFixture {
	if db.tenants == nil {
		return &egressSyncTenantFixture{tenantPkgPolicy: []byte(`{}`)}
	}
	if tf, ok := db.tenants[tenantID]; ok && tf != nil {
		return tf
	}
	return &egressSyncTenantFixture{tenantPkgPolicy: []byte(`{}`)}
}

func (db *egressSyncFakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "SetNodeEgressPolicyHash") {
		db.mu.Lock()
		if db.hashes == nil {
			db.hashes = map[string]string{}
		}
		db.hashes[args[1].(string)] = args[2].(string)
		db.mu.Unlock()
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", query)
}

func (db *egressSyncFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "ListEgressNodes"):
		db.record("ListEgressNodes", "")
		return &egressPresetsSliceRows[sqlc.ListEgressNodesRow]{rows: append([]sqlc.ListEgressNodesRow(nil), db.nodes...)}, nil
	case strings.Contains(query, "ListNodesEgressInstances"):
		db.record("ListNodesEgressInstances", "")
		nodeIDs := args[0].([]string)
		states := args[1].([]string)
		var out []sqlc.ListNodesEgressInstancesRow
		for _, inst := range db.instances {
			if inst.nodeID != "" && slices.Contains(nodeIDs, inst.nodeID) && slices.Contains(states, inst.state) {
				out = append(out, sqlc.ListNodesEgressInstancesRow{
					NodeID: inst.nodeID, ID: inst.id, TenantID: inst.tenantID, ProjectID: inst.projectID,
				})
			}
		}
		return &egressPresetsSliceRows[sqlc.ListNodesEgressInstancesRow]{rows: out}, nil
	case strings.Contains(query, "ListTunnelEgressInstances"):
		db.record("ListTunnelEgressInstances", "")
		states := args[0].([]string)
		var out []sqlc.ListTunnelEgressInstancesRow
		for _, inst := range db.instances {
			if inst.nodeID == "" && slices.Contains(states, inst.state) {
				out = append(out, sqlc.ListTunnelEgressInstancesRow{
					ID: inst.id, TenantID: inst.tenantID, ProjectID: inst.projectID,
				})
			}
		}
		return &egressPresetsSliceRows[sqlc.ListTunnelEgressInstancesRow]{rows: out}, nil
	case strings.Contains(query, "ListRuntimeCLIOverrides"):
		db.record("ListRuntimeCLIOverrides", "")
		if db.overridesErr != nil {
			return nil, db.overridesErr
		}
		return &egressPresetsSliceRows[sqlc.RuntimeCliOverride]{rows: append([]sqlc.RuntimeCliOverride(nil), db.overrides...)}, nil
	case strings.Contains(query, "ListAgentDefinitions"):
		db.record("ListAgentDefinitions", "")
		if db.agentDefinitionsErr != nil {
			return nil, db.agentDefinitionsErr
		}
		return &egressPresetsSliceRows[sqlc.AgentDefinition]{rows: append([]sqlc.AgentDefinition(nil), db.agentDefinitions...)}, nil
	case strings.Contains(query, "ListAllAgentVersions"):
		db.record("ListAllAgentVersions", "")
		if db.agentVersionsErr != nil {
			return nil, db.agentVersionsErr
		}
		return &egressPresetsSliceRows[sqlc.AgentVersion]{rows: append([]sqlc.AgentVersion(nil), db.agentVersions...)}, nil
	case strings.Contains(query, "ListEgressRulesForProjects"):
		tenantID := args[0].(string)
		projectIDs := args[1].([]string)
		db.record("ListEgressRulesForProjects", tenantID)
		tf := db.tenantFixture(tenantID)
		if tf.rulesErr != nil {
			return nil, tf.rulesErr
		}
		var out []sqlc.EgressRule
		for _, r := range tf.rules {
			if !r.ProjectID.Valid || slices.Contains(projectIDs, r.ProjectID.String) {
				out = append(out, r)
			}
		}
		return &egressPresetsSliceRows[sqlc.EgressRule]{rows: out}, nil
	case strings.Contains(query, "ListEgressPresetSettings"):
		tenantID := args[0].(string)
		db.record("ListEgressPresetSettings", tenantID)
		tf := db.tenantFixture(tenantID)
		if tf.presetSettingsErr != nil {
			return nil, tf.presetSettingsErr
		}
		return &egressPresetsSliceRows[sqlc.EgressPresetSetting]{rows: append([]sqlc.EgressPresetSetting(nil), tf.presetSettings...)}, nil
	case strings.Contains(query, "ListModelProviderEndpoints"):
		tenantID := args[0].(string)
		db.record("ListModelProviderEndpoints", tenantID)
		tf := db.tenantFixture(tenantID)
		if tf.modelProvidersErr != nil {
			return nil, tf.modelProvidersErr
		}
		return &egressPresetsSliceRows[sqlc.ListModelProviderEndpointsRow]{rows: append([]sqlc.ListModelProviderEndpointsRow(nil), tf.modelProviders...)}, nil
	case strings.Contains(query, "ListTenantAgents"):
		tenantID := args[0].(string)
		db.record("ListTenantAgents", tenantID)
		tf := db.tenantFixture(tenantID)
		if tf.tenantAgentsErr != nil {
			return nil, tf.tenantAgentsErr
		}
		return &egressPresetsSliceRows[sqlc.TenantAgent]{rows: append([]sqlc.TenantAgent(nil), tf.tenantAgents...)}, nil
	case strings.Contains(query, "ListTenantProviders"):
		tenantID := args[0].(string)
		db.record("ListTenantProviders", tenantID)
		tf := db.tenantFixture(tenantID)
		if tf.tenantProvidersErr != nil {
			return nil, tf.tenantProvidersErr
		}
		return &egressPresetsSliceRows[sqlc.TenantProvider]{rows: append([]sqlc.TenantProvider(nil), tf.tenantProviders...)}, nil
	case strings.Contains(query, "ListEgressPackageRuntimes"):
		tenantID := args[0].(string)
		db.record("ListEgressPackageRuntimes", tenantID)
		tf := db.tenantFixture(tenantID)
		if tf.packageRuntimesErr != nil {
			return nil, tf.packageRuntimesErr
		}
		return &egressPresetsSliceRows[sqlc.ListEgressPackageRuntimesRow]{rows: append([]sqlc.ListEgressPackageRuntimesRow(nil), tf.packageRuntimes...)}, nil
	case strings.Contains(query, "ListEgressPackageTargets"):
		tenantID := args[0].(string)
		db.record("ListEgressPackageTargets", tenantID)
		tf := db.tenantFixture(tenantID)
		if tf.packageTargetsErr != nil {
			return nil, tf.packageTargetsErr
		}
		return &egressPresetsSliceRows[sqlc.ListEgressPackageTargetsRow]{rows: append([]sqlc.ListEgressPackageTargetsRow(nil), tf.packageTargets...)}, nil
	default:
		return nil, fmt.Errorf("unexpected Query: %s", query)
	}
}

func (db *egressSyncFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "GetAgentPackageSettings"):
		db.record("GetAgentPackageSettings", "")
		val := db.agentPkgSettings
		if val == nil && db.agentPkgSettingsErr == nil {
			val = []byte(`{}`)
		}
		return egressPresetsBytesRow{val: val, err: db.agentPkgSettingsErr}
	case strings.Contains(query, "GetTenantAgentPackagePolicy"):
		tenantID := args[0].(string)
		db.record("GetTenantAgentPackagePolicy", tenantID)
		tf := db.tenantFixture(tenantID)
		val := tf.tenantPkgPolicy
		if val == nil && tf.tenantPkgPolicyErr == nil {
			val = []byte(`{}`)
		}
		return egressPresetsBytesRow{val: val, err: tf.tenantPkgPolicyErr}
	default:
		return egressPresetsBytesRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type egressSyncRecordedBatch struct {
	scope      store.Scope
	stepCount  int
	queryCount int
}

type egressSyncFallbackStore struct {
	db             *egressSyncFakeDB
	mu             sync.Mutex
	withScopeCalls atomic.Int64
	scopes         []store.Scope
	commitErr      error
}

func (s *egressSyncFallbackStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *egressSyncFallbackStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *egressSyncFallbackStore) WithScope(_ context.Context, sc store.Scope, fn func(*sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.mu.Lock()
	s.scopes = append(s.scopes, sc)
	s.mu.Unlock()
	if err := fn(sqlc.New(s.db)); err != nil {
		return err
	}
	return s.commitErr
}

func (s *egressSyncFallbackStore) WithScopeTx(_ context.Context, sc store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.mu.Lock()
	s.scopes = append(s.scopes, sc)
	s.mu.Unlock()
	return fn(sqlc.New(s.db), nil)
}

type egressSyncBatchStore struct {
	egressSyncFallbackStore
	batchMu    sync.Mutex
	batchCalls atomic.Int64
	batches    []egressSyncRecordedBatch
}

func (s *egressSyncBatchStore) WithScopeReadBatch(_ context.Context, sc store.Scope, steps ...func(*sqlc.Queries) error) error {
	if !sc.ReadOnly {
		return errors.New("expected ReadOnly scope for WithScopeReadBatch")
	}
	if len(steps) == 0 {
		return nil
	}
	s.batchCalls.Add(1)
	capDB := &egressSyncCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errEgressSyncBatchQueued) {
			return err
		}
		after := len(capDB.queries)
		if after-before > 1 {
			return fmt.Errorf("step %d queued %d queries (max 1)", i, after-before)
		}
		capturedCounts[i] = after - before
	}
	s.batchMu.Lock()
	s.batches = append(s.batches, egressSyncRecordedBatch{
		scope:      sc,
		stepCount:  len(steps),
		queryCount: len(capDB.queries),
	})
	s.batchMu.Unlock()

	repDB := &egressSyncReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		if err := step(repQ); err != nil {
			return err
		}
		if repDB.used-usedBefore != capturedCounts[i] {
			return fmt.Errorf("step %d consumed %d queries on replay, want %d", i, repDB.used-usedBefore, capturedCounts[i])
		}
	}
	if repDB.used != len(capDB.queries) {
		return fmt.Errorf("consumed %d queries on replay, want %d", repDB.used, len(capDB.queries))
	}
	return s.commitErr
}

func (s *egressSyncBatchStore) snapshotBatches() []egressSyncRecordedBatch {
	s.batchMu.Lock()
	defer s.batchMu.Unlock()
	return append([]egressSyncRecordedBatch(nil), s.batches...)
}

func richEgressSyncTenantFixture(t *testing.T, tenantID, projectID string) *egressSyncTenantFixture {
	t.Helper()
	return &egressSyncTenantFixture{
		rules: []sqlc.EgressRule{
			{
				ID:       "egr_" + tenantID + "_pub",
				TenantID: tenantID,
				Domain:   "api." + tenantID + ".example.test",
				Ports:    []int32{443},
				Action:   "allow",
			},
			{
				ID:        "egr_" + tenantID + "_priv",
				TenantID:  tenantID,
				ProjectID: pgtype.Text{String: projectID, Valid: true},
				Cidr:      "10.42.0.0/16",
				Ports:     []int32{5432},
				Action:    "allow",
			},
		},
		modelProviders: []sqlc.ListModelProviderEndpointsRow{
			{Type: "openai", BaseUrl: "https://direct-" + tenantID + ".example.test/v1", CredentialMode: domain.CredentialDirect},
			{Type: "anthropic", BaseUrl: "https://sub-" + tenantID + ".example.test/v1", CredentialMode: domain.CredentialSubstitute},
			{Type: "openai", BaseUrl: "https://direct-" + tenantID + ".example.test/v2", CredentialMode: domain.CredentialDirect},
		},
		tenantPkgPolicy: []byte(`{"cli_source":"managed"}`),
		tenantAgents: []sqlc.TenantAgent{
			{TenantID: tenantID, AgentID: "agt_claude", Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeFollowLatest},
			{TenantID: tenantID, AgentID: "agt_qwen", Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeFollowLatest},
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

func richEgressSyncFakeDB(t *testing.T, tenantID, projectID string) *egressSyncFakeDB {
	t.Helper()
	sha := strings.Repeat("a", 64)
	acpSpec := mustMarshalEgressJSON(t, domain.ACPSpec{
		RegistryID: "qwen-code",
		Args:       []string{"--acp"},
	})
	acpPkgs := mustMarshalEgressJSON(t, domain.AgentPackages{
		Binary: map[string]domain.BinaryPackage{
			"linux-x64":   {URL: "https://acp-x64.example.test/qwen.tar.gz", SHA256: sha, Command: "bin/qwen"},
			"linux-arm64": {URL: "https://acp-arm64.example.test/qwen.tar.gz", SHA256: sha, Command: "bin/qwen"},
		},
	})
	builtinPkgs := mustMarshalEgressJSON(t, domain.AgentPackages{
		NPM: "@anthropic-ai/claude-code",
		Binary: map[string]domain.BinaryPackage{
			"linux-x64": {URL: "https://managed-claude.example.test/claude.tar.gz", SHA256: sha, Command: "bin/claude"},
		},
	})
	overridePkgs := mustMarshalEgressJSON(t, domain.AgentPackages{
		Binary: map[string]domain.BinaryPackage{
			"linux-x64": {URL: "https://override-codex.example.test/codex.tar.gz", SHA256: sha, Command: "bin/codex"},
		},
	})
	return &egressSyncFakeDB{
		overrides: []sqlc.RuntimeCliOverride{
			{
				ID:       "rco_1",
				Driver:   "codex",
				Version:  "1.2.0",
				Packages: overridePkgs,
				Status:   domain.AgentVersionPublished,
			},
		},
		agentPkgSettings: []byte(`{"cli_source":"image","allow_tenant_override":true}`),
		agentDefinitions: []sqlc.AgentDefinition{
			{ID: "agt_claude", Key: "claude", Kind: domain.AgentKindBuiltin, Executable: "claude", EnabledByDefault: true, VersionPolicy: []byte(`{}`)},
			{ID: "agt_codex", Key: "codex", Kind: domain.AgentKindBuiltin, Executable: "codex", EnabledByDefault: true, VersionPolicy: []byte(`{}`)},
			{ID: "agt_qwen", Key: "qwen-code", Kind: domain.AgentKindACP, Executable: "qwen", Acp: acpSpec, VersionPolicy: []byte(`{}`)},
		},
		agentVersions: []sqlc.AgentVersion{
			{ID: "agv_claude_1", AgentID: "agt_claude", Version: "2.0.0", Status: domain.AgentVersionPublished, Channel: pgtype.Text{String: "stable", Valid: true}, Packages: builtinPkgs},
			{ID: "agv_qwen_1", AgentID: "agt_qwen", Version: "3.1.0", Status: domain.AgentVersionPublished, Channel: pgtype.Text{String: "stable", Valid: true}, Packages: acpPkgs},
		},
		tenants: map[string]*egressSyncTenantFixture{
			tenantID: richEgressSyncTenantFixture(t, tenantID, projectID),
		},
	}
}

func disabledAllPresetSettings(tenantID string) []sqlc.EgressPresetSetting {
	out := make([]sqlc.EgressPresetSetting, 0, len(domain.EgressPresets))
	for _, p := range domain.EgressPresets {
		out = append(out, sqlc.EgressPresetSetting{TenantID: tenantID, Preset: p.Key, Enabled: false})
	}
	return out
}

func TestEgressSweepCachePreloadPlatformDualModeAndPrecedence(t *testing.T) {
	const tenantID = "tnt_plat"
	const projectID = "prj_plat"

	t.Run("success_single_platform_batch_and_idempotent", func(t *testing.T) {
		for _, mode := range []string{"batch", "fallback"} {
			t.Run(mode, func(t *testing.T) {
				db := richEgressSyncFakeDB(t, tenantID, projectID)
				var (
					st Store
					bs *egressSyncBatchStore
					fs *egressSyncFallbackStore
				)
				if mode == "batch" {
					bs = &egressSyncBatchStore{egressSyncFallbackStore: egressSyncFallbackStore{db: db}}
					st = bs
				} else {
					fs = &egressSyncFallbackStore{db: db}
					st = fs
				}
				svc := NewEgressService(st, nil, nil, nil, nil, nil, slog.New(slog.DiscardHandler))
				cache := newEgressSweepCache(svc, time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC))

				cache.preloadPlatform(t.Context())
				cache.preloadPlatform(t.Context())

				if cache.platformErr != nil {
					t.Fatalf("preloadPlatform err = %v, want nil", cache.platformErr)
				}
				if len(cache.platform.overrides) != 1 || len(cache.platform.agents) != 3 || len(cache.platform.versions) != 2 {
					t.Fatalf("unexpected platform snapshot: overrides=%d agents=%d versions=%d",
						len(cache.platform.overrides), len(cache.platform.agents), len(cache.platform.versions))
				}
				if !cache.platform.pkgSettings.AllowTenantOverride || cache.platform.pkgSettings.CLISource != domain.AgentCLISourceImage {
					t.Fatalf("unexpected pkgSettings: %+v", cache.platform.pkgSettings)
				}
				for _, qname := range []string{"ListRuntimeCLIOverrides", "GetAgentPackageSettings", "ListAgentDefinitions", "ListAllAgentVersions"} {
					if got := db.count(qname); got != 1 {
						t.Fatalf("%s count = %d, want 1", qname, got)
					}
				}
				wantScope := store.Scope{Platform: true, ReadOnly: true}
				if mode == "batch" {
					batches := bs.snapshotBatches()
					if len(batches) != 1 || bs.withScopeCalls.Load() != 0 {
						t.Fatalf("batches=%+v withScopeCalls=%d, want 1 batch / 0 fallback", batches, bs.withScopeCalls.Load())
					}
					if batches[0].scope != wantScope || batches[0].stepCount != 4 || batches[0].queryCount != 4 {
						t.Fatalf("batch[0] = %+v, want scope=%+v steps=4 queries=4", batches[0], wantScope)
					}
				} else {
					if fs.withScopeCalls.Load() != 1 || !reflect.DeepEqual(fs.scopes, []store.Scope{wantScope}) {
						t.Fatalf("fallback calls=%d scopes=%+v, want 1 / [%+v]", fs.withScopeCalls.Load(), fs.scopes, wantScope)
					}
				}
			})
		}
	})

	t.Run("error_precedence_and_corrupt_platform_policy", func(t *testing.T) {
		errOverrides := errors.New("boom: overrides")
		errPkgSettings := errors.New("boom: pkg settings")
		errAgents := errors.New("boom: agents")
		errVersions := errors.New("boom: versions")
		errCommit := errors.New("boom: platform commit")

		cases := []struct {
			name      string
			mutate    func(*egressSyncFakeDB)
			commitErr error
			wantErr   error
			wantSub   string
		}{
			{
				name: "step1_overrides_beats_later",
				mutate: func(db *egressSyncFakeDB) {
					db.overridesErr = errOverrides
					db.agentPkgSettingsErr = errPkgSettings
				},
				wantErr: errOverrides,
			},
			{
				name: "step2_pkg_settings_query_beats_later",
				mutate: func(db *egressSyncFakeDB) {
					db.agentPkgSettingsErr = errPkgSettings
					db.agentDefinitionsErr = errAgents
				},
				wantErr: errPkgSettings,
			},
			{
				name: "step2_corrupt_pkg_settings_json_beats_step3_db_err",
				mutate: func(db *egressSyncFakeDB) {
					db.agentPkgSettings = []byte(`{corrupt-json`)
					db.agentDefinitionsErr = errAgents
					db.agentVersionsErr = errVersions
				},
				wantSub: "decode agent package settings",
			},
			{
				name: "step2_invalid_cli_source_beats_step3_db_err",
				mutate: func(db *egressSyncFakeDB) {
					db.agentPkgSettings = []byte(`{"cli_source":"invalid"}`)
					db.agentDefinitionsErr = errAgents
				},
				wantSub: "cli_source",
			},
			{
				name: "step3_agents_beats_step4",
				mutate: func(db *egressSyncFakeDB) {
					db.agentDefinitionsErr = errAgents
					db.agentVersionsErr = errVersions
				},
				wantErr: errAgents,
			},
			{
				name: "step4_versions",
				mutate: func(db *egressSyncFakeDB) {
					db.agentVersionsErr = errVersions
				},
				wantErr: errVersions,
			},
			{
				name:      "commit_err_captured_in_platformErr_without_populating_snapshot",
				commitErr: errCommit,
				wantErr:   errCommit,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				errMsgs := map[string]string{}
				for _, mode := range []string{"batch", "fallback"} {
					t.Run(mode, func(t *testing.T) {
						db := richEgressSyncFakeDB(t, tenantID, projectID)
						if tc.mutate != nil {
							tc.mutate(db)
						}
						var st Store
						if mode == "batch" {
							st = &egressSyncBatchStore{egressSyncFallbackStore: egressSyncFallbackStore{db: db, commitErr: tc.commitErr}}
						} else {
							st = &egressSyncFallbackStore{db: db, commitErr: tc.commitErr}
						}
						svc := NewEgressService(st, nil, nil, nil, nil, nil, slog.New(slog.DiscardHandler))
						cache := newEgressSweepCache(svc, time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC))
						cache.preloadPlatform(t.Context())
						if cache.platformErr == nil {
							t.Fatalf("expected platformErr in %s mode", mode)
						}
						if tc.wantErr != nil && !errors.Is(cache.platformErr, tc.wantErr) {
							t.Fatalf("platformErr = %v, want errors.Is(_, %v)", cache.platformErr, tc.wantErr)
						}
						if tc.wantSub != "" && !strings.Contains(cache.platformErr.Error(), tc.wantSub) {
							t.Fatalf("platformErr = %q, want substring %q", cache.platformErr.Error(), tc.wantSub)
						}
						if len(cache.platform.agents) != 0 || len(cache.platform.versions) != 0 || len(cache.platform.overrides) != 0 {
							t.Fatalf("platform snapshot must remain zero on error, got %+v", cache.platform)
						}
						errMsgs[mode] = cache.platformErr.Error()
					})
				}
				if errMsgs["batch"] != errMsgs["fallback"] {
					t.Fatalf("batch vs fallback error mismatch: batch=%q fallback=%q", errMsgs["batch"], errMsgs["fallback"])
				}
			})
		}
	})
}

func TestEgressSweepCacheLoadTenantStagedDualModeParity(t *testing.T) {
	const tenantID = "tnt_stage"
	const projectID = "prj_stage"
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	insts := []sqlc.ListNodeEgressInstancesRow{
		{ID: "ins_1", TenantID: tenantID, ProjectID: projectID},
	}

	agentPkgQueries := []string{
		"GetTenantAgentPackagePolicy",
		"ListTenantAgents",
		"ListTenantProviders",
		"ListEgressPackageRuntimes",
		"ListEgressPackageTargets",
	}

	scenarios := []struct {
		name               string
		substitution       bool
		npmRegistry        string
		mutate             func(*egressSyncFakeDB)
		wantStageBatches   []int
		wantModelProviderQ int
		wantAgentPkgQ      int
		wantErrSub         string
	}{
		{
			name:         "all_presets_disabled_runs_stage1_only",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].presetSettings = disabledAllPresetSettings(tenantID)
			},
			wantStageBatches:   []int{2},
			wantModelProviderQ: 0,
			wantAgentPkgQ:      0,
		},
		{
			name:         "static_presets_only_runs_stage1_only",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].presetSettings = []sqlc.EgressPresetSetting{
					{TenantID: tenantID, Preset: domain.PresetModelProviders, Enabled: false},
					{TenantID: tenantID, Preset: domain.PresetAgentPackages, Enabled: false},
					{TenantID: tenantID, Preset: "git_hosting", Enabled: true},
				}
			},
			wantStageBatches:   []int{2},
			wantModelProviderQ: 0,
			wantAgentPkgQ:      0,
		},
		{
			name:         "only_model_providers_enabled_skips_agent_package_queries",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].presetSettings = []sqlc.EgressPresetSetting{
					{TenantID: tenantID, Preset: domain.PresetModelProviders, Enabled: true},
					{TenantID: tenantID, Preset: domain.PresetAgentPackages, Enabled: false},
				}
			},
			wantStageBatches:   []int{2, 1},
			wantModelProviderQ: 1,
			wantAgentPkgQ:      0,
		},
		{
			name:         "only_agent_packages_enabled_skips_model_provider_query",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].presetSettings = []sqlc.EgressPresetSetting{
					{TenantID: tenantID, Preset: domain.PresetModelProviders, Enabled: false},
					{TenantID: tenantID, Preset: domain.PresetAgentPackages, Enabled: true},
				}
			},
			wantStageBatches:   []int{2, 5},
			wantModelProviderQ: 0,
			wantAgentPkgQ:      1,
		},
		{
			name:               "all_enabled_default_registry_substitution_on",
			substitution:       true,
			wantStageBatches:   []int{2, 6},
			wantModelProviderQ: 1,
			wantAgentPkgQ:      1,
		},
		{
			name:               "all_enabled_custom_registry_substitution_off",
			substitution:       false,
			npmRegistry:        "https://npm.internal.example.test",
			wantStageBatches:   []int{2, 6},
			wantModelProviderQ: 1,
			wantAgentPkgQ:      1,
		},
		{
			name:         "all_enabled_image_source_disallows_tenant_override",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.agentPkgSettings = []byte(`{"cli_source":"image","allow_tenant_override":false}`)
			},
			wantStageBatches:   []int{2, 6},
			wantModelProviderQ: 1,
			wantAgentPkgQ:      1,
		},
		{
			name:         "missing_egress_state_empty_tenant_defaults_all_enabled",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.overrides = nil
				db.agentDefinitions = nil
				db.agentVersions = nil
				db.tenants[tenantID] = &egressSyncTenantFixture{}
			},
			wantStageBatches:   []int{2, 6},
			wantModelProviderQ: 1,
			wantAgentPkgQ:      1,
		},
		{
			name:         "missing_egress_state_empty_tenant_all_presets_disabled",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID] = &egressSyncTenantFixture{
					presetSettings: disabledAllPresetSettings(tenantID),
				}
			},
			wantStageBatches:   []int{2},
			wantModelProviderQ: 0,
			wantAgentPkgQ:      0,
		},
		{
			name:         "platformErr_set_with_all_presets_disabled_succeeds_stage1_only",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.agentDefinitionsErr = errors.New("boom: platform defs down")
				db.tenants[tenantID].presetSettings = disabledAllPresetSettings(tenantID)
			},
			wantStageBatches:   []int{2},
			wantModelProviderQ: 0,
			wantAgentPkgQ:      0,
		},
		{
			name:         "platformErr_set_with_only_model_providers_enabled_succeeds",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.agentPkgSettings = []byte(`{corrupt-platform-policy`)
				db.tenants[tenantID].presetSettings = []sqlc.EgressPresetSetting{
					{TenantID: tenantID, Preset: domain.PresetModelProviders, Enabled: true},
					{TenantID: tenantID, Preset: domain.PresetAgentPackages, Enabled: false},
				}
			},
			wantStageBatches:   []int{2, 1},
			wantModelProviderQ: 1,
			wantAgentPkgQ:      0,
		},
		{
			name:         "platformErr_set_with_only_agent_packages_enabled_skips_stage2",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.agentVersionsErr = errors.New("boom: platform versions")
				db.tenants[tenantID].presetSettings = []sqlc.EgressPresetSetting{
					{TenantID: tenantID, Preset: domain.PresetModelProviders, Enabled: false},
					{TenantID: tenantID, Preset: domain.PresetAgentPackages, Enabled: true},
				}
			},
			wantStageBatches:   []int{2},
			wantModelProviderQ: 0,
			wantAgentPkgQ:      0,
			wantErrSub:         "boom: platform versions",
		},
		{
			name:         "platformErr_set_with_both_enabled_runs_only_model_providers_then_returns_platformErr",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.agentVersionsErr = errors.New("boom: platform versions")
			},
			wantStageBatches:   []int{2, 1},
			wantModelProviderQ: 1,
			wantAgentPkgQ:      0,
			wantErrSub:         "boom: platform versions",
		},
		{
			name:         "platformErr_set_with_both_enabled_and_model_provider_err_prefers_model_provider_err",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.agentVersionsErr = errors.New("boom: platform versions")
				db.tenants[tenantID].modelProvidersErr = errors.New("boom: model providers")
			},
			wantStageBatches:   []int{2, 1},
			wantModelProviderQ: 1,
			wantAgentPkgQ:      0,
			wantErrSub:         "boom: model providers",
		},
		{
			name:         "corrupt_tenant_policy_json_fails_when_agent_packages_enabled",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].tenantPkgPolicy = []byte(`{bad-json`)
				db.tenants[tenantID].tenantAgentsErr = errors.New("boom: should lose to policy parse error")
			},
			wantStageBatches:   []int{2, 6},
			wantModelProviderQ: 1,
			wantAgentPkgQ:      -1,
			wantErrSub:         "decode tenant agent package policy",
		},
		{
			name:         "corrupt_tenant_policy_invalid_cli_source_fails_when_agent_packages_enabled",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].tenantPkgPolicy = []byte(`{"cli_source":"bogus"}`)
				db.tenants[tenantID].tenantAgentsErr = errors.New("boom: should lose to cli_source error")
			},
			wantStageBatches:   []int{2, 6},
			wantModelProviderQ: 1,
			wantAgentPkgQ:      -1,
			wantErrSub:         "cli_source",
		},
		{
			name:         "corrupt_tenant_policy_ignored_when_agent_packages_disabled",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].tenantPkgPolicy = []byte(`{bad-json`)
				db.tenants[tenantID].presetSettings = []sqlc.EgressPresetSetting{
					{TenantID: tenantID, Preset: domain.PresetAgentPackages, Enabled: false},
				}
			},
			wantStageBatches:   []int{2, 1},
			wantModelProviderQ: 1,
			wantAgentPkgQ:      0,
		},
		{
			name:         "corrupt_recorded_runtime_json_fails_with_agent_packages_enabled",
			substitution: true,
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].packageRuntimes = []sqlc.ListEgressPackageRuntimesRow{
					{Version: "1.0.0", Recorded: []byte(`{}`)},
				}
			},
			wantStageBatches:   []int{2, 6},
			wantModelProviderQ: 1,
			wantAgentPkgQ:      1,
			wantErrSub:         "cannot unmarshal object",
		},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			refDB := richEgressSyncFakeDB(t, tenantID, projectID)
			if sc.mutate != nil {
				sc.mutate(refDB)
			}
			refSvc := NewEgressService(&egressSyncFallbackStore{db: refDB}, nil, nil, nil, nil, nil, slog.New(slog.DiscardHandler))
			refSvc.SetCredentialSubstitution(sc.substitution)
			refSvc.SetAgentPackageRegistry(sc.npmRegistry)
			refSvc.SetPlatformRules([]domain.EgressRule{{Domain: "platform.example.test", Ports: []int32{443}, Action: "allow", Platform: true}})

			wantStripped, wantStrippedErr := legacyBuildSweepNodePolicy(t.Context(), refSvc, refDB, insts, now, true)
			wantFull, wantFullErr := legacyBuildSweepNodePolicy(t.Context(), refSvc, refDB, insts, now, false)

			for _, mode := range []string{"batch", "fallback"} {
				t.Run(mode, func(t *testing.T) {
					db := richEgressSyncFakeDB(t, tenantID, projectID)
					if sc.mutate != nil {
						sc.mutate(db)
					}
					var (
						st Store
						bs *egressSyncBatchStore
						fs *egressSyncFallbackStore
					)
					if mode == "batch" {
						bs = &egressSyncBatchStore{egressSyncFallbackStore: egressSyncFallbackStore{db: db}}
						st = bs
					} else {
						fs = &egressSyncFallbackStore{db: db}
						st = fs
					}
					svc := NewEgressService(st, nil, nil, nil, nil, nil, slog.New(slog.DiscardHandler))
					svc.SetCredentialSubstitution(sc.substitution)
					svc.SetAgentPackageRegistry(sc.npmRegistry)
					svc.SetPlatformRules([]domain.EgressRule{{Domain: "platform.example.test", Ports: []int32{443}, Action: "allow", Platform: true}})

					cache := newEgressSweepCache(svc, now)
					cache.preloadTenants(t.Context(), map[string][]string{tenantID: {projectID}})

					gotStripped, gotStrippedErr := cache.buildNodePolicy(insts, true)
					gotFull, gotFullErr := cache.buildNodePolicy(insts, false)

					if sc.wantErrSub != "" {
						if wantStrippedErr == nil || wantFullErr == nil {
							t.Fatalf("legacy reference unexpectedly succeeded: stripped=%v full=%v", wantStrippedErr, wantFullErr)
						}
						if gotStrippedErr == nil || !strings.Contains(gotStrippedErr.Error(), sc.wantErrSub) {
							t.Fatalf("buildNodePolicy(stripped) err = %v, want substring %q", gotStrippedErr, sc.wantErrSub)
						}
						if gotFullErr == nil || !strings.Contains(gotFullErr.Error(), sc.wantErrSub) {
							t.Fatalf("buildNodePolicy(full) err = %v, want substring %q", gotFullErr, sc.wantErrSub)
						}
						if gotStrippedErr.Error() != wantStrippedErr.Error() || gotFullErr.Error() != wantFullErr.Error() {
							t.Fatalf("error parity mismatch:\ngot:  %q / %q\nwant: %q / %q",
								gotStrippedErr.Error(), gotFullErr.Error(), wantStrippedErr.Error(), wantFullErr.Error())
						}
						if sc.wantModelProviderQ >= 0 && db.tenantCount(tenantID, "ListModelProviderEndpoints") != sc.wantModelProviderQ {
							t.Fatalf("ListModelProviderEndpoints count = %d, want %d", db.tenantCount(tenantID, "ListModelProviderEndpoints"), sc.wantModelProviderQ)
						}
						if sc.wantAgentPkgQ >= 0 {
							for _, qname := range agentPkgQueries {
								if got := db.tenantCount(tenantID, qname); got != sc.wantAgentPkgQ {
									t.Fatalf("%s count = %d, want %d", qname, got, sc.wantAgentPkgQ)
								}
							}
						}
					} else {
						if wantStrippedErr != nil || wantFullErr != nil {
							t.Fatalf("legacy reference unexpected error: stripped=%v full=%v", wantStrippedErr, wantFullErr)
						}
						if gotStrippedErr != nil || gotFullErr != nil {
							t.Fatalf("buildNodePolicy unexpected error: stripped=%v full=%v", gotStrippedErr, gotFullErr)
						}
						if !egressPolicyEqual(gotStripped, wantStripped) {
							t.Fatalf("stripped policy mismatch:\ngot:  %s\nwant: %s", mustEgressSyncJSON(t, gotStripped), mustEgressSyncJSON(t, wantStripped))
						}
						if !egressPolicyEqual(gotFull, wantFull) {
							t.Fatalf("full policy mismatch:\ngot:  %s\nwant: %s", mustEgressSyncJSON(t, gotFull), mustEgressSyncJSON(t, wantFull))
						}
						if db.tenantCount(tenantID, "ListModelProviderEndpoints") != sc.wantModelProviderQ {
							t.Fatalf("ListModelProviderEndpoints count = %d, want %d", db.tenantCount(tenantID, "ListModelProviderEndpoints"), sc.wantModelProviderQ)
						}
						for _, qname := range agentPkgQueries {
							if got := db.tenantCount(tenantID, qname); got != sc.wantAgentPkgQ {
								t.Fatalf("%s count = %d, want %d", qname, got, sc.wantAgentPkgQ)
							}
						}
					}

					wantPlatformScope := store.Scope{Platform: true, ReadOnly: true}
					wantTenantScope := store.Scope{TenantID: tenantID, ReadOnly: true}
					if mode == "batch" {
						batches := bs.snapshotBatches()
						if len(batches) != 1+len(sc.wantStageBatches) {
							t.Fatalf("batch count = %d, want %d (batches=%+v)", len(batches), 1+len(sc.wantStageBatches), batches)
						}
						if batches[0].scope != wantPlatformScope || batches[0].queryCount != 4 {
							t.Fatalf("platform batch = %+v, want scope=%+v queries=4", batches[0], wantPlatformScope)
						}
						for i, wantQ := range sc.wantStageBatches {
							b := batches[1+i]
							if b.scope != wantTenantScope || b.scope.Platform {
								t.Fatalf("tenant stage %d scope = %+v, want %+v", i+1, b.scope, wantTenantScope)
							}
							if b.queryCount != wantQ {
								t.Fatalf("tenant stage %d queryCount = %d, want %d", i+1, b.queryCount, wantQ)
							}
						}
						if bs.withScopeCalls.Load() != 0 {
							t.Fatalf("withScopeCalls = %d, want 0 in batch mode", bs.withScopeCalls.Load())
						}
					} else {
						wantScopes := []store.Scope{wantPlatformScope}
						for range sc.wantStageBatches {
							wantScopes = append(wantScopes, wantTenantScope)
						}
						if !reflect.DeepEqual(fs.scopes, wantScopes) {
							t.Fatalf("fallback scopes = %+v, want %+v", fs.scopes, wantScopes)
						}
					}
				})
			}
		})
	}
}

func TestEgressSweepCacheLoadTenantErrorPrecedence(t *testing.T) {
	const tenantID = "tnt_err"
	const projectID = "prj_err"
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	errRules := errors.New("boom: rules")
	errPresets := errors.New("boom: preset settings")
	errModel := errors.New("boom: model providers")
	errTenantPolicy := errors.New("boom: tenant policy")
	errTenantAgents := errors.New("boom: tenant agents")
	errTenantProviders := errors.New("boom: tenant providers")
	errRuntimes := errors.New("boom: package runtimes")
	errTargets := errors.New("boom: package targets")

	cases := []struct {
		name    string
		mutate  func(*egressSyncFakeDB)
		wantErr error
		wantSub string
	}{
		{
			name: "stage1_step1_rules_beats_presets",
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].rulesErr = errRules
				db.tenants[tenantID].presetSettingsErr = errPresets
			},
			wantErr: errRules,
		},
		{
			name: "stage1_step2_presets_skips_stage2",
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].presetSettingsErr = errPresets
				db.tenants[tenantID].modelProvidersErr = errModel
			},
			wantErr: errPresets,
		},
		{
			name: "stage2_step1_model_providers_beats_agent_packages",
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].modelProvidersErr = errModel
				db.tenants[tenantID].tenantPkgPolicyErr = errTenantPolicy
			},
			wantErr: errModel,
		},
		{
			name: "stage2_step2_tenant_policy_beats_tenant_agents",
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].tenantPkgPolicyErr = errTenantPolicy
				db.tenants[tenantID].tenantAgentsErr = errTenantAgents
			},
			wantErr: errTenantPolicy,
		},
		{
			name: "stage2_step2_corrupt_tenant_policy_beats_tenant_agents",
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].tenantPkgPolicy = []byte(`{bad`)
				db.tenants[tenantID].tenantAgentsErr = errTenantAgents
			},
			wantSub: "decode tenant agent package policy",
		},
		{
			name: "stage2_step3_tenant_agents_beats_tenant_providers",
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].tenantAgentsErr = errTenantAgents
				db.tenants[tenantID].tenantProvidersErr = errTenantProviders
			},
			wantErr: errTenantAgents,
		},
		{
			name: "stage2_step4_tenant_providers_beats_runtimes",
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].tenantProvidersErr = errTenantProviders
				db.tenants[tenantID].packageRuntimesErr = errRuntimes
			},
			wantErr: errTenantProviders,
		},
		{
			name: "stage2_step5_runtimes_beats_targets",
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].packageRuntimesErr = errRuntimes
				db.tenants[tenantID].packageTargetsErr = errTargets
			},
			wantErr: errRuntimes,
		},
		{
			name: "stage2_step6_targets",
			mutate: func(db *egressSyncFakeDB) {
				db.tenants[tenantID].packageTargetsErr = errTargets
			},
			wantErr: errTargets,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotErrs := map[string]string{}
			for _, mode := range []string{"batch", "fallback"} {
				t.Run(mode, func(t *testing.T) {
					db := richEgressSyncFakeDB(t, tenantID, projectID)
					tc.mutate(db)
					var st Store
					if mode == "batch" {
						st = &egressSyncBatchStore{egressSyncFallbackStore: egressSyncFallbackStore{db: db}}
					} else {
						st = &egressSyncFallbackStore{db: db}
					}
					svc := NewEgressService(st, nil, nil, nil, nil, nil, slog.New(slog.DiscardHandler))
					cache := newEgressSweepCache(svc, now)
					cache.preloadPlatform(t.Context())
					snap := cache.loadTenant(t.Context(), tenantID, []string{projectID})
					if snap.err == nil {
						t.Fatalf("expected error in %s mode", mode)
					}
					if tc.wantErr != nil && !errors.Is(snap.err, tc.wantErr) {
						t.Fatalf("snap.err = %v, want errors.Is(_, %v)", snap.err, tc.wantErr)
					}
					if tc.wantSub != "" && !strings.Contains(snap.err.Error(), tc.wantSub) {
						t.Fatalf("snap.err = %q, want substring %q", snap.err.Error(), tc.wantSub)
					}
					if len(snap.domains) != 0 || len(snap.tenantRules) != 0 || len(snap.projectRules) != 0 {
						t.Fatalf("snap must remain empty on error, got domains=%v tenantRules=%v projectRules=%v",
							snap.domains, snap.tenantRules, snap.projectRules)
					}
					gotErrs[mode] = snap.err.Error()
				})
			}
			if gotErrs["batch"] != gotErrs["fallback"] {
				t.Fatalf("batch vs fallback mismatch: batch=%q fallback=%q", gotErrs["batch"], gotErrs["fallback"])
			}
		})
	}
}

func TestSyncEgressMixedPresetTenantsEndToEndDualModeParity(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	buildDB := func() *egressSyncFakeDB {
		db := richEgressSyncFakeDB(t, "tnt_all_enabled", "prj_all")
		tDisabled := richEgressSyncTenantFixture(t, "tnt_disabled", "prj_dis")
		tDisabled.presetSettings = disabledAllPresetSettings("tnt_disabled")
		tModel := richEgressSyncTenantFixture(t, "tnt_model_only", "prj_mod")
		tModel.presetSettings = []sqlc.EgressPresetSetting{
			{TenantID: "tnt_model_only", Preset: domain.PresetModelProviders, Enabled: true},
			{TenantID: "tnt_model_only", Preset: domain.PresetAgentPackages, Enabled: false},
		}
		tAgent := richEgressSyncTenantFixture(t, "tnt_agent_only", "prj_agt")
		tAgent.presetSettings = []sqlc.EgressPresetSetting{
			{TenantID: "tnt_agent_only", Preset: domain.PresetModelProviders, Enabled: false},
			{TenantID: "tnt_agent_only", Preset: domain.PresetAgentPackages, Enabled: true},
		}
		db.tenants["tnt_disabled"] = tDisabled
		db.tenants["tnt_model_only"] = tModel
		db.tenants["tnt_agent_only"] = tAgent

		db.nodes = []sqlc.ListEgressNodesRow{
			{ID: "nod_pool", TenantID: ids.PoolTenant},
			{ID: "nod_ded", TenantID: "tnt_all_enabled"},
		}
		db.instances = []fakeEgressInstance{
			{id: "ins_p_dis", tenantID: "tnt_disabled", projectID: "prj_dis", nodeID: "nod_pool", state: string(domain.StateRunning)},
			{id: "ins_p_mod", tenantID: "tnt_model_only", projectID: "prj_mod", nodeID: "nod_pool", state: string(domain.StateRunning)},
			{id: "ins_p_agt", tenantID: "tnt_agent_only", projectID: "prj_agt", nodeID: "nod_pool", state: string(domain.StateRunning)},
			{id: "ins_d_all", tenantID: "tnt_all_enabled", projectID: "prj_all", nodeID: "nod_ded", state: string(domain.StateRunning)},
			{id: "ins_t_all", tenantID: "tnt_all_enabled", projectID: "prj_all", nodeID: "", state: string(domain.StateRunning)},
		}
		return db
	}

	refDB := buildDB()
	refSvc := NewEgressService(&egressSyncFallbackStore{db: refDB}, nil, nil, nil, nil, nil, slog.New(slog.DiscardHandler))
	refSvc.SetCredentialSubstitution(true)
	refSvc.SetPlatformRules([]domain.EgressRule{{Domain: "platform.example.test", Ports: []int32{443}, Action: "allow", Platform: true}})

	wantPool, err := refSvc.nodePolicy(t.Context(), []sqlc.ListNodeEgressInstancesRow{
		{ID: "ins_p_dis", TenantID: "tnt_disabled", ProjectID: "prj_dis"},
		{ID: "ins_p_mod", TenantID: "tnt_model_only", ProjectID: "prj_mod"},
		{ID: "ins_p_agt", TenantID: "tnt_agent_only", ProjectID: "prj_agt"},
	}, now, true)
	if err != nil {
		t.Fatalf("ref nodePolicy(pool): %v", err)
	}
	wantDed, err := refSvc.nodePolicy(t.Context(), []sqlc.ListNodeEgressInstancesRow{
		{ID: "ins_d_all", TenantID: "tnt_all_enabled", ProjectID: "prj_all"},
	}, now, false)
	if err != nil {
		t.Fatalf("ref nodePolicy(ded): %v", err)
	}
	wantTun, err := refSvc.nodePolicy(t.Context(), []sqlc.ListNodeEgressInstancesRow{
		{ID: "ins_t_all", TenantID: "tnt_all_enabled", ProjectID: "prj_all"},
	}, now, true)
	if err != nil {
		t.Fatalf("ref nodePolicy(tun): %v", err)
	}

	for _, mode := range []string{"batch", "fallback"} {
		t.Run(mode, func(t *testing.T) {
			db := buildDB()
			var (
				st Store
				bs *egressSyncBatchStore
			)
			if mode == "batch" {
				bs = &egressSyncBatchStore{egressSyncFallbackStore: egressSyncFallbackStore{db: db}}
				st = bs
			} else {
				st = &egressSyncFallbackStore{db: db}
			}
			sender := &recordingEgressSender{}
			svc := NewEgressService(st, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))
			svc.SetCredentialSubstitution(true)
			svc.SetPlatformRules([]domain.EgressRule{{Domain: "platform.example.test", Ports: []int32{443}, Action: "allow", Platform: true}})

			if err := svc.SyncEgress(t.Context(), now); err != nil {
				t.Fatalf("SyncEgress(%s): %v", mode, err)
			}

			if !egressPolicyEqual(sender.sent["nod_pool"], wantPool) {
				t.Fatalf("nod_pool mismatch:\ngot:  %s\nwant: %s", mustEgressSyncJSON(t, sender.sent["nod_pool"]), mustEgressSyncJSON(t, wantPool))
			}
			if !egressPolicyEqual(sender.sent["nod_ded"], wantDed) {
				t.Fatalf("nod_ded mismatch:\ngot:  %s\nwant: %s", mustEgressSyncJSON(t, sender.sent["nod_ded"]), mustEgressSyncJSON(t, wantDed))
			}
			if !egressPolicyEqual(sender.sent["ins_t_all"], wantTun) {
				t.Fatalf("ins_t_all mismatch:\ngot:  %s\nwant: %s", mustEgressSyncJSON(t, sender.sent["ins_t_all"]), mustEgressSyncJSON(t, wantTun))
			}

			if db.tenantCount("tnt_disabled", "ListModelProviderEndpoints") != 0 || db.tenantCount("tnt_disabled", "GetTenantAgentPackagePolicy") != 0 {
				t.Fatalf("tnt_disabled executed disabled preset queries: %+v", db.tenantCounts["tnt_disabled"])
			}
			if db.tenantCount("tnt_model_only", "ListModelProviderEndpoints") != 1 || db.tenantCount("tnt_model_only", "GetTenantAgentPackagePolicy") != 0 {
				t.Fatalf("tnt_model_only unexpected queries: %+v", db.tenantCounts["tnt_model_only"])
			}
			if db.tenantCount("tnt_agent_only", "ListModelProviderEndpoints") != 0 || db.tenantCount("tnt_agent_only", "GetTenantAgentPackagePolicy") != 1 {
				t.Fatalf("tnt_agent_only unexpected queries: %+v", db.tenantCounts["tnt_agent_only"])
			}
			if db.tenantCount("tnt_all_enabled", "ListModelProviderEndpoints") != 1 || db.tenantCount("tnt_all_enabled", "GetTenantAgentPackagePolicy") != 1 {
				t.Fatalf("tnt_all_enabled unexpected queries: %+v", db.tenantCounts["tnt_all_enabled"])
			}

			if mode == "batch" {
				if got := bs.batchCalls.Load(); got != 10 {
					t.Fatalf("batchCalls = %d, want 10 (2 listing + 1 platform + 1 disabled + 2 model + 2 agent + 2 all)", got)
				}
				if got := bs.withScopeCalls.Load(); got != 2 {
					t.Fatalf("withScopeCalls = %d, want 2 (only node hash writes)", got)
				}
			}
		})
	}
}

func legacyBuildSweepNodePolicy(ctx context.Context, svc *EgressService, db *egressSyncFakeDB, insts []sqlc.ListNodeEgressInstancesRow, now time.Time, stripPrivateCIDRAllow bool) (*tunnelv1.EgressPolicy, error) {
	cache := newEgressSweepCache(svc, now)
	cache.platformLoaded = true
	q := sqlc.New(db)
	cache.platformErr = func() error {
		overrides, err := q.ListRuntimeCLIOverrides(ctx)
		if err != nil {
			return err
		}
		rawSettings, err := q.GetAgentPackageSettings(ctx)
		if err != nil {
			return err
		}
		pkgSettings, err := domain.ParseAgentPackageSettings(rawSettings)
		if err != nil {
			return err
		}
		agents, err := q.ListAgentDefinitions(ctx)
		if err != nil {
			return err
		}
		versions, err := q.ListAllAgentVersions(ctx)
		if err != nil {
			return err
		}
		cache.platform = egressPlatformSnapshot{
			overrides:      overrides,
			pkgSettings:    pkgSettings,
			agents:         agents,
			versions:       versions,
			overrideBlocks: applyOverrideBlocks(agents, versions, overrides),
		}
		return nil
	}()
	tenantProjects := map[string][]string{}
	for _, in := range insts {
		if !slices.Contains(tenantProjects[in.TenantID], in.ProjectID) {
			tenantProjects[in.TenantID] = append(tenantProjects[in.TenantID], in.ProjectID)
		}
	}
	for tenantID, projects := range tenantProjects {
		snap := &egressTenantSnapshot{projectRules: map[string][]domain.EgressRule{}}
		snap.err = func() error {
			rows, err := q.ListEgressRulesForProjects(ctx, sqlc.ListEgressRulesForProjectsParams{
				TenantID:   tenantID,
				ProjectIds: projects,
			})
			if err != nil {
				return err
			}
			settings, err := q.ListEgressPresetSettings(ctx, tenantID)
			if err != nil {
				return err
			}
			enabled := make(map[string]bool, len(settings))
			for _, st := range settings {
				enabled[st.Preset] = st.Enabled
			}
			var domains []string
			for _, preset := range domain.EgressPresets {
				isEnabled := true
				if e, ok := enabled[preset.Key]; ok {
					isEnabled = e
				}
				if !isEnabled {
					continue
				}
				v := EgressPresetView{Key: preset.Key, Enabled: true, Domains: slices.Clone(preset.Domains)}
				if preset.Key == domain.PresetModelProviders {
					providers, err := q.ListModelProviderEndpoints(ctx, tenantID)
					if err != nil {
						return err
					}
					for _, provider := range providers {
						if !domain.ModelProviderReachedDirectly(provider.CredentialMode, svc.substitution) {
							continue
						}
						if d := domain.ModelProviderDomain(provider.Type, provider.BaseUrl); d != "" && !slices.Contains(v.Domains, d) {
							v.Domains = append(v.Domains, d)
						}
					}
				}
				if preset.Key == domain.PresetAgentPackages {
					if cache.platformErr != nil {
						return cache.platformErr
					}
					registry := svc.npmRegistry
					if registry == "" {
						registry = DefaultNPMRegistry
					}
					rawPolicy, err := q.GetTenantAgentPackagePolicy(ctx, tenantID)
					if err != nil {
						return err
					}
					tenantPolicy, err := domain.ParseTenantAgentPackagePolicy(rawPolicy)
					if err != nil {
						return err
					}
					managed := domain.EffectiveAgentCLISource(cache.platform.pkgSettings, tenantPolicy) == domain.AgentCLISourceManaged
					tenantAgents, err := q.ListTenantAgents(ctx, tenantID)
					if err != nil {
						return err
					}
					byAgent := make(map[string]sqlc.TenantAgent, len(tenantAgents))
					for _, row := range tenantAgents {
						byAgent[row.AgentID] = row
					}
					catalog := agentDeliveryCatalog{
						agents:         cache.platform.agents,
						versions:       cache.platform.versions,
						byAgent:        byAgent,
						overrideBlocks: cache.platform.overrideBlocks,
					}
					hosts, err := deliveryPackageDomainsWithCatalog(ctx, q, tenantID, registry, cache.platform.overrides, catalog, managed)
					if err != nil {
						return err
					}
					for _, host := range hosts {
						if !slices.Contains(v.Domains, host) {
							v.Domains = append(v.Domains, host)
						}
					}
				}
				domains = append(domains, v.Domains...)
			}
			snap.domains = domains
			for _, r := range rows {
				rule := ruleFromRow(r)
				if !r.ProjectID.Valid {
					snap.tenantRules = append(snap.tenantRules, rule)
				} else {
					pid := r.ProjectID.String
					snap.projectRules[pid] = append(snap.projectRules[pid], rule)
				}
			}
			return nil
		}()
		cache.tenants[tenantID] = snap
	}
	return cache.buildNodePolicy(insts, stripPrivateCIDRAllow)
}

func egressPolicyEqual(a, b *tunnelv1.EgressPolicy) bool {
	if a == nil || b == nil {
		return a == b
	}
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(ab) == string(bb)
}

func mustEgressSyncJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	return string(b)
}
