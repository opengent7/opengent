package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errEgressPresetsBatchQueued = errors.New("test: sqlc query queued into egress presets read batch")

type egressPresetsCapturedQuery struct {
	sql  string
	args []any
}

type egressPresetsCaptureDBTX struct {
	queries []egressPresetsCapturedQuery
}

func (c *egressPresetsCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, egressPresetsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errEgressPresetsBatchQueued
}

func (c *egressPresetsCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, egressPresetsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errEgressPresetsBatchQueued
}

func (c *egressPresetsCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, egressPresetsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return egressPresetsCaptureRow{}
}

type egressPresetsCaptureRow struct{}

func (egressPresetsCaptureRow) Scan(_ ...any) error { return errEgressPresetsBatchQueued }

type egressPresetsBytesRow struct {
	val []byte
	err error
}

func (r egressPresetsBytesRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("bytes row: got %d scan dests, want 1", len(dest))
	}
	*dest[0].(*[]byte) = append([]byte(nil), r.val...)
	return nil
}

func scanEgressPresetsStruct(src any, dest []any) error {
	v := reflect.ValueOf(src)
	if v.Kind() != reflect.Struct {
		return fmt.Errorf("scanEgressPresetsStruct: expected struct, got %T", src)
	}
	if len(dest) != v.NumField() {
		return fmt.Errorf("scanEgressPresetsStruct(%T): got %d scan dests, want %d", src, len(dest), v.NumField())
	}
	for i := range v.NumField() {
		dv := reflect.ValueOf(dest[i])
		if dv.Kind() != reflect.Pointer || dv.IsNil() {
			return fmt.Errorf("scanEgressPresetsStruct(%T): dest[%d] is not a non-nil pointer", src, i)
		}
		dv.Elem().Set(v.Field(i))
	}
	return nil
}

type egressPresetsSliceRows[T any] struct {
	rows    []T
	idx     int
	rowsErr error
}

func (*egressPresetsSliceRows[T]) Close()                                       {}
func (r *egressPresetsSliceRows[T]) Err() error                                 { return r.rowsErr }
func (*egressPresetsSliceRows[T]) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*egressPresetsSliceRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*egressPresetsSliceRows[T]) RawValues() [][]byte                          { return nil }
func (*egressPresetsSliceRows[T]) Conn() *pgx.Conn                              { return nil }
func (*egressPresetsSliceRows[T]) TypeMap() *pgtype.Map                         { return nil }
func (*egressPresetsSliceRows[T]) Values() ([]any, error)                       { return nil, nil }
func (r *egressPresetsSliceRows[T]) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *egressPresetsSliceRows[T]) Scan(dest ...any) error {
	return scanEgressPresetsStruct(r.rows[r.idx-1], dest)
}

type egressPresetsReplayDBTX struct {
	db       *egressPresetsFakeDB
	captured []egressPresetsCapturedQuery
	used     int
}

func (r *egressPresetsReplayDBTX) nextCaptured(sql string, args []any) (egressPresetsCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return egressPresetsCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	if q.sql != sql {
		return egressPresetsCapturedQuery{}, fmt.Errorf("replay SQL mismatch: got %q, captured %q", sql, q.sql)
	}
	if !reflect.DeepEqual(q.args, args) {
		return egressPresetsCapturedQuery{}, fmt.Errorf("replay args mismatch: got %#v, captured %#v", args, q.args)
	}
	return q, nil
}

func (r *egressPresetsReplayDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *egressPresetsReplayDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *egressPresetsReplayDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return egressPresetsBytesRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type egressPresetsFakeDB struct {
	mu          sync.Mutex
	queryCounts map[string]int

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
}

func (db *egressPresetsFakeDB) record(name string) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.queryCounts == nil {
		db.queryCounts = map[string]int{}
	}
	db.queryCounts[name]++
}

func (db *egressPresetsFakeDB) count(name string) int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.queryCounts[name]
}

func (db *egressPresetsFakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", query)
}

func (db *egressPresetsFakeDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	switch {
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
	default:
		return nil, fmt.Errorf("unexpected Query: %s", query)
	}
}

func (db *egressPresetsFakeDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(query, "GetAgentPackageSettings"):
		db.record("GetAgentPackageSettings")
		return egressPresetsBytesRow{val: db.agentPkgSettings, err: db.agentPkgSettingsErr}
	case strings.Contains(query, "GetTenantAgentPackagePolicy"):
		db.record("GetTenantAgentPackagePolicy")
		return egressPresetsBytesRow{val: db.tenantPkgPolicy, err: db.tenantPkgPolicyErr}
	default:
		return egressPresetsBytesRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type egressPresetsFallbackStore struct {
	db             *egressPresetsFakeDB
	withScopeCalls atomic.Int64
	lastScope      store.Scope
}

func (s *egressPresetsFallbackStore) Queries() *sqlc.Queries {
	return sqlc.New(s.db)
}

func (s *egressPresetsFallbackStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *egressPresetsFallbackStore) WithScope(_ context.Context, sc store.Scope, fn func(*sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.lastScope = sc
	return fn(sqlc.New(s.db))
}

func (s *egressPresetsFallbackStore) WithScopeTx(_ context.Context, sc store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.lastScope = sc
	return fn(sqlc.New(s.db), nil)
}

type egressPresetsBatchStore struct {
	egressPresetsFallbackStore
	batchCalls    atomic.Int64
	queuedQueries atomic.Int64
	lastBatchSc   store.Scope
}

func (s *egressPresetsBatchStore) WithScopeReadBatch(_ context.Context, sc store.Scope, steps ...func(*sqlc.Queries) error) error {
	s.batchCalls.Add(1)
	s.lastBatchSc = sc
	capDB := &egressPresetsCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errEgressPresetsBatchQueued) {
			return err
		}
		after := len(capDB.queries)
		if after-before > 1 {
			return fmt.Errorf("step %d queued %d queries (max 1)", i, after-before)
		}
		capturedCounts[i] = after - before
	}
	s.queuedQueries.Add(int64(len(capDB.queries)))
	repDB := &egressPresetsReplayDBTX{db: s.db, captured: capDB.queries}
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
	return nil
}

func egressPresetsAuthCtx(tenantID, userID, role string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID})
	return tenant.With(ctx, tenant.Scope{TenantID: tenantID, Slug: "acme", Status: domain.TenantActive, Role: role})
}

func mustMarshalEgressJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	return b
}

func richEgressPresetsFixture(t *testing.T, tenantID string) *egressPresetsFakeDB {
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
				Packages: overridePkgs,
				Status:   domain.AgentVersionPublished,
			},
		},
		agentPkgSettings: []byte(`{"cli_source":"image","allow_tenant_override":true}`),
		tenantPkgPolicy:  []byte(`{"cli_source":"managed"}`),
		agentDefinitions: []sqlc.AgentDefinition{
			{ID: "agt_claude", Key: "claude", Kind: domain.AgentKindBuiltin, Executable: "claude", EnabledByDefault: true, VersionPolicy: []byte(`{}`)},
			{ID: "agt_codex", Key: "codex", Kind: domain.AgentKindBuiltin, Executable: "codex", EnabledByDefault: true, VersionPolicy: []byte(`{}`)},
			{ID: "agt_qwen", Key: "qwen-code", Kind: domain.AgentKindACP, Executable: "qwen", Acp: acpSpec, VersionPolicy: []byte(`{}`)},
		},
		tenantAgents: []sqlc.TenantAgent{
			{TenantID: tenantID, AgentID: "agt_claude", Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeFollowLatest},
			{TenantID: tenantID, AgentID: "agt_qwen", Enabled: true, Channel: "stable", UpgradePolicy: domain.TenantAgentUpgradeFollowLatest},
		},
		agentVersions: []sqlc.AgentVersion{
			{ID: "agv_claude_1", AgentID: "agt_claude", Version: "2.0.0", Status: domain.AgentVersionPublished, Channel: pgtype.Text{String: "stable", Valid: true}, Packages: builtinPkgs},
			{ID: "agv_qwen_1", AgentID: "agt_qwen", Version: "3.1.0", Status: domain.AgentVersionPublished, Channel: pgtype.Text{String: "stable", Valid: true}, Packages: acpPkgs},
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

func TestEgressServiceListPresetsAuthBeforeDB(t *testing.T) {
	db := &egressPresetsFakeDB{}
	bs := &egressPresetsBatchStore{egressPresetsFallbackStore: egressPresetsFallbackStore{db: db}}
	svc := &EgressService{store: bs}

	if _, err := svc.ListPresets(context.Background()); err == nil {
		t.Fatal("expected auth error for missing scope")
	}
	if bs.batchCalls.Load() != 0 || bs.withScopeCalls.Load() != 0 {
		t.Fatalf("expected 0 DB calls on auth failure, got batch=%d withScope=%d", bs.batchCalls.Load(), bs.withScopeCalls.Load())
	}
}

func TestEgressServiceListPresetsReadBatchDualModeParity(t *testing.T) {
	const tenantID = "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
	const userID = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"
	ctx := egressPresetsAuthCtx(tenantID, userID, authz.Member)

	scenarios := []struct {
		name         string
		substitution bool
		npmRegistry  string
		mutate       func(*egressPresetsFakeDB)
	}{
		{
			name:         "rich_default_registry_substitution_on",
			substitution: true,
			npmRegistry:  "",
		},
		{
			name:         "rich_custom_registry_substitution_off",
			substitution: false,
			npmRegistry:  "https://npm.internal.example.test",
		},
		{
			name:         "empty_overrides_and_empty_runtimes_and_targets",
			substitution: true,
			npmRegistry:  "",
			mutate: func(db *egressPresetsFakeDB) {
				db.overrides = nil
				db.packageRuntimes = nil
				db.packageTargets = nil
			},
		},
		{
			name:         "image_source_override_not_allowed",
			substitution: true,
			npmRegistry:  "",
			mutate: func(db *egressPresetsFakeDB) {
				db.agentPkgSettings = []byte(`{"cli_source":"image","allow_tenant_override":false}`)
			},
		},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			refDB := richEgressPresetsFixture(t, tenantID)
			if sc.mutate != nil {
				sc.mutate(refDB)
			}
			refSvc := &EgressService{substitution: sc.substitution, npmRegistry: sc.npmRegistry}
			want, err := refSvc.presetDomains(ctx, sqlc.New(refDB), tenantID)
			if err != nil {
				t.Fatalf("reference presetDomains: %v", err)
			}

			for _, mode := range []string{"batch", "fallback"} {
				t.Run(mode, func(t *testing.T) {
					db := richEgressPresetsFixture(t, tenantID)
					if sc.mutate != nil {
						sc.mutate(db)
					}
					var st Store
					var bs *egressPresetsBatchStore
					var fs *egressPresetsFallbackStore
					if mode == "batch" {
						bs = &egressPresetsBatchStore{egressPresetsFallbackStore: egressPresetsFallbackStore{db: db}}
						st = bs
					} else {
						fs = &egressPresetsFallbackStore{db: db}
						st = fs
					}
					svc := &EgressService{store: st, substitution: sc.substitution, npmRegistry: sc.npmRegistry}
					got, err := svc.ListPresets(ctx)
					if err != nil {
						t.Fatalf("ListPresets(%s): %v", mode, err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("ListPresets(%s) mismatch:\ngot:  %#v\nwant: %#v", mode, got, want)
					}
					if db.count("ListRuntimeCLIOverrides") != 1 {
						t.Fatalf("expected ListRuntimeCLIOverrides called exactly once, got %d", db.count("ListRuntimeCLIOverrides"))
					}
					if mode == "batch" {
						if bs.batchCalls.Load() != 1 || bs.withScopeCalls.Load() != 0 {
							t.Fatalf("batch mode calls: batch=%d withScope=%d, want 1/0", bs.batchCalls.Load(), bs.withScopeCalls.Load())
						}
						if bs.queuedQueries.Load() != 11 {
							t.Fatalf("batch queued queries = %d, want 11", bs.queuedQueries.Load())
						}
						wantScope := store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}
						if bs.lastBatchSc != wantScope {
							t.Fatalf("batch scope = %+v, want %+v", bs.lastBatchSc, wantScope)
						}
					} else {
						if fs.withScopeCalls.Load() != 1 {
							t.Fatalf("fallback withScopeCalls = %d, want 1", fs.withScopeCalls.Load())
						}
						wantScope := store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}
						if fs.lastScope != wantScope {
							t.Fatalf("fallback scope = %+v, want %+v", fs.lastScope, wantScope)
						}
					}
				})
			}
		})
	}
}

func TestEgressServiceListPresetsErrorPrecedence(t *testing.T) {
	const tenantID = "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
	const userID = "usr_01j9z3k6x8q2w5e7r9t1y3u5i7"
	ctx := egressPresetsAuthCtx(tenantID, userID, authz.Member)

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

	cases := []struct {
		name     string
		mutate   func(*egressPresetsFakeDB)
		wantErr  error
		wantSubs string
	}{
		{
			name: "step1_preset_settings_beats_later",
			mutate: func(db *egressPresetsFakeDB) {
				db.presetSettingsErr = errPresetSettings
				db.modelProvidersErr = errModelProviders
			},
			wantErr: errPresetSettings,
		},
		{
			name: "step2_model_providers_beats_later",
			mutate: func(db *egressPresetsFakeDB) {
				db.modelProvidersErr = errModelProviders
				db.overridesErr = errOverrides
			},
			wantErr: errModelProviders,
		},
		{
			name: "step3_overrides_beats_later",
			mutate: func(db *egressPresetsFakeDB) {
				db.overridesErr = errOverrides
				db.agentPkgSettingsErr = errPkgSettings
			},
			wantErr: errOverrides,
		},
		{
			name: "step4_platform_policy_query_err_beats_later",
			mutate: func(db *egressPresetsFakeDB) {
				db.agentPkgSettingsErr = errPkgSettings
				db.tenantPkgPolicyErr = errTenantPolicy
			},
			wantErr: errPkgSettings,
		},
		{
			name: "step4_invalid_platform_policy_beats_step5_db_err",
			mutate: func(db *egressPresetsFakeDB) {
				db.agentPkgSettings = []byte(`{"cli_source":"bogus"}`)
				db.tenantPkgPolicyErr = errTenantPolicy
				db.agentDefinitionsErr = errAgentDefs
			},
			wantSubs: "cli_source",
		},
		{
			name: "step4_corrupt_platform_policy_json_beats_step5_db_err",
			mutate: func(db *egressPresetsFakeDB) {
				db.agentPkgSettings = []byte(`{not-json`)
				db.tenantPkgPolicyErr = errTenantPolicy
			},
			wantSubs: "decode agent package settings",
		},
		{
			name: "step5_tenant_policy_query_err_beats_later",
			mutate: func(db *egressPresetsFakeDB) {
				db.tenantPkgPolicyErr = errTenantPolicy
				db.agentDefinitionsErr = errAgentDefs
			},
			wantErr: errTenantPolicy,
		},
		{
			name: "step5_invalid_tenant_policy_beats_step6_db_err",
			mutate: func(db *egressPresetsFakeDB) {
				db.tenantPkgPolicy = []byte(`{not-json`)
				db.agentDefinitionsErr = errAgentDefs
			},
			wantSubs: "decode tenant agent package policy",
		},
		{
			name: "step6_agent_defs_beats_later",
			mutate: func(db *egressPresetsFakeDB) {
				db.agentDefinitionsErr = errAgentDefs
				db.tenantAgentsErr = errTenantAgents
			},
			wantErr: errAgentDefs,
		},
		{
			name: "step7_tenant_agents_beats_later",
			mutate: func(db *egressPresetsFakeDB) {
				db.tenantAgentsErr = errTenantAgents
				db.agentVersionsErr = errAgentVersions
			},
			wantErr: errTenantAgents,
		},
		{
			name: "step8_agent_versions_beats_later",
			mutate: func(db *egressPresetsFakeDB) {
				db.agentVersionsErr = errAgentVersions
				db.tenantProvidersErr = errTenantProviders
			},
			wantErr: errAgentVersions,
		},
		{
			name: "step9_tenant_providers_beats_later",
			mutate: func(db *egressPresetsFakeDB) {
				db.tenantProvidersErr = errTenantProviders
				db.packageRuntimesErr = errPkgRuntimes
			},
			wantErr: errTenantProviders,
		},
		{
			name: "step10_package_runtimes_beats_later",
			mutate: func(db *egressPresetsFakeDB) {
				db.packageRuntimesErr = errPkgRuntimes
				db.packageTargetsErr = errPkgTargets
			},
			wantErr: errPkgRuntimes,
		},
		{
			name: "step11_package_targets",
			mutate: func(db *egressPresetsFakeDB) {
				db.packageTargetsErr = errPkgTargets
			},
			wantErr: errPkgTargets,
		},
		{
			name: "post_batch_invalid_recorded_json",
			mutate: func(db *egressPresetsFakeDB) {
				db.packageRuntimes = []sqlc.ListEgressPackageRuntimesRow{
					{Version: "1.0.0", Recorded: []byte(`{not-array`)},
				}
			},
			wantSubs: "list egress presets:",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			refDB := richEgressPresetsFixture(t, tenantID)
			tc.mutate(refDB)
			refSvc := &EgressService{}
			_, refErr := refSvc.presetDomains(ctx, sqlc.New(refDB), tenantID)
			if refErr == nil {
				t.Fatal("expected reference presetDomains error")
			}

			for _, mode := range []string{"batch", "fallback"} {
				t.Run(mode, func(t *testing.T) {
					db := richEgressPresetsFixture(t, tenantID)
					tc.mutate(db)
					var st Store
					if mode == "batch" {
						st = &egressPresetsBatchStore{egressPresetsFallbackStore: egressPresetsFallbackStore{db: db}}
					} else {
						st = &egressPresetsFallbackStore{db: db}
					}
					svc := &EgressService{store: st}
					_, err := svc.ListPresets(ctx)
					if err == nil {
						t.Fatalf("expected error in %s mode", mode)
					}
					if !strings.HasPrefix(err.Error(), "list egress presets: ") {
						t.Fatalf("expected 'list egress presets: ' prefix, got %q", err.Error())
					}
					if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
						t.Fatalf("got err=%v, want errors.Is(_, %v)", err, tc.wantErr)
					}
					if tc.wantSubs != "" && !strings.Contains(err.Error(), tc.wantSubs) {
						t.Fatalf("got err=%q, want substring %q", err.Error(), tc.wantSubs)
					}
					if err.Error() != "list egress presets: "+refErr.Error() {
						t.Fatalf("error parity mismatch (%s):\ngot:  %q\nwant: %q", mode, err.Error(), "list egress presets: "+refErr.Error())
					}
					if errs.From(err).Code != errs.From(refErr).Code {
						t.Fatalf("error code mismatch (%s): got %v, want %v", mode, errs.From(err).Code, errs.From(refErr).Code)
					}
				})
			}
		})
	}
}
