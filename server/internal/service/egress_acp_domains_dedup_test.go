package service

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func referenceDeliveryPackageDomainsFromData(
	registry string,
	rows []sqlc.RuntimeCliOverride,
	catalog agentDeliveryCatalog,
	managed bool,
	providers []sqlc.TenantProvider,
	runtimes []sqlc.ListEgressPackageRuntimesRow,
	targets []sqlc.ListEgressPackageTargetsRow,
) ([]string, error) {
	if len(runtimes) == 0 {
		runtimes = []sqlc.ListEgressPackageRuntimesRow{{}}
	}
	platforms := egressPackagePlatforms(targets)
	var domains []string
	for _, row := range runtimes {
		rt, err := deliveryRuntimeFromMetadata(sqlc.RuntimeVersion{Version: row.Version, AgentConstraints: row.AgentConstraints}, nil)
		if err != nil {
			return nil, err
		}
		var versions []json.RawMessage
		if len(row.Recorded) > 0 {
			if err := json.Unmarshal(row.Recorded, &versions); err != nil {
				return nil, err
			}
		}
		for _, raw := range append(versions, nil) {
			agents, err := catalog.resolveACPAgents(providers, rt.runtimeVersionContext, domain.ParseMemberAgentVersions(raw))
			if err != nil {
				return nil, err
			}
			for _, a := range agents {
				if a.enabled && a.version != "" {
					domains = addPackageHosts(domains, a.packages, platforms, registry)
				}
			}
		}
		for _, platform := range platforms {
			rt.platforms = []string{platform}
			for _, selected := range selectCLIOverrides(rows, rt, &catalog) {
				v := sqlc.AgentVersion{Packages: selected.Packages}
				domains, err = appendPackageDomains(domains, v, platform, registry)
				if err != nil {
					return nil, err
				}
			}
			if managed {
				domains, err = catalog.appendManagedDomains(domains, rt, platform, registry)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	return domains, nil
}

func mustMarshalJSON(tb testing.TB, v any) []byte {
	tb.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		tb.Fatalf("marshal json: %v", err)
	}
	return raw
}

func acpTestCatalogFixture(tb testing.TB, acpVersionCount int, builtinVersionCount int) (agentDeliveryCatalog, []sqlc.TenantProvider, []sqlc.ListEgressPackageTargetsRow) {
	tb.Helper()
	specQwen := mustMarshalJSON(tb, domain.ACPSpec{
		Args:              []string{"--acp"},
		ModelProviderType: "openai",
	})
	specKimi := mustMarshalJSON(tb, domain.ACPSpec{
		Args:              []string{"--acp"},
		ModelProviderType: "anthropic",
	})
	policy := mustMarshalJSON(tb, domain.AgentVersionPolicy{Range: ">=1.0.0"})

	agents := []sqlc.AgentDefinition{
		{ID: "agt_codex", Key: "codex", Kind: domain.AgentKindBuiltin, DisplayName: "Codex", VersionPolicy: []byte(`{}`)},
		{ID: "agt_claude", Key: "claude-code", Kind: domain.AgentKindBuiltin, DisplayName: "Claude Code", VersionPolicy: []byte(`{}`)},
		{ID: "agt_opencode", Key: "opencode", Kind: domain.AgentKindBuiltin, DisplayName: "OpenCode", VersionPolicy: []byte(`{}`)},
		{ID: "agt_pi", Key: "pi", Kind: domain.AgentKindBuiltin, DisplayName: "Pi", VersionPolicy: []byte(`{}`)},
		{ID: "agt_qwen", Key: domain.QwenCodeKey, Kind: domain.AgentKindACP, DisplayName: "Qwen Code", Acp: specQwen, VersionPolicy: policy},
		{ID: "agt_kimi", Key: "kimi-acp", Kind: domain.AgentKindACP, DisplayName: "Kimi ACP", Acp: specKimi, VersionPolicy: policy},
	}

	var versions []sqlc.AgentVersion
	for _, builtinID := range []string{"agt_codex", "agt_claude", "agt_opencode", "agt_pi"} {
		for i := 1; i <= builtinVersionCount; i++ {
			ver := fmt.Sprintf("1.%d.0", i)
			pkgs := mustMarshalJSON(tb, domain.AgentPackages{
				NPM: fmt.Sprintf("@pkg/%s@%s", builtinID, ver),
				Binary: map[string]domain.BinaryPackage{
					"linux-x64":   {URL: fmt.Sprintf("https://cdn-%s-x64.example.test/%s.tgz", builtinID, ver)},
					"linux-arm64": {URL: fmt.Sprintf("https://cdn-%s-arm64.example.test/%s.tgz", builtinID, ver)},
				},
			})
			versions = append(versions, sqlc.AgentVersion{
				ID:       fmt.Sprintf("ver_%s_%d", builtinID, i),
				AgentID:  builtinID,
				Version:  ver,
				Status:   domain.AgentVersionPublished,
				Channel:  pgtype.Text{String: "stable", Valid: true},
				Packages: pkgs,
			})
		}
	}

	for i := 1; i <= acpVersionCount; i++ {
		qVer := fmt.Sprintf("1.%d.0", i)
		qPkgs := mustMarshalJSON(tb, domain.AgentPackages{
			NPM: fmt.Sprintf("@qwen/code@%s", qVer),
			Binary: map[string]domain.BinaryPackage{
				"linux-x64":   {URL: fmt.Sprintf("https://qwen-%d-x64.acp.test/bin.tgz", i)},
				"linux-arm64": {URL: fmt.Sprintf("https://qwen-%d-arm64.acp.test/bin.tgz", i)},
			},
		})
		versions = append(versions, sqlc.AgentVersion{
			ID:       fmt.Sprintf("ver_qwen_%d", i),
			AgentID:  "agt_qwen",
			Version:  qVer,
			Status:   domain.AgentVersionPublished,
			Channel:  pgtype.Text{String: "stable", Valid: true},
			Packages: qPkgs,
		})

		kVer := fmt.Sprintf("2.%d.0", i)
		kPkgs := mustMarshalJSON(tb, domain.AgentPackages{
			Binary: map[string]domain.BinaryPackage{
				"linux-x64":   {URL: fmt.Sprintf("https://kimi-%d-x64.acp.test/bin.tgz", i)},
				"linux-arm64": {URL: fmt.Sprintf("https://kimi-%d-arm64.acp.test/bin.tgz", i)},
			},
		})
		versions = append(versions, sqlc.AgentVersion{
			ID:       fmt.Sprintf("ver_kimi_%d", i),
			AgentID:  "agt_kimi",
			Version:  kVer,
			Status:   domain.AgentVersionPublished,
			Channel:  pgtype.Text{String: "stable", Valid: true},
			Packages: kPkgs,
		})
	}

	tenantAgents := []sqlc.TenantAgent{
		{TenantID: "ten_1", AgentID: "agt_qwen", Enabled: true, UpgradePolicy: domain.TenantAgentUpgradeKeep},
		{TenantID: "ten_1", AgentID: "agt_kimi", Enabled: true, UpgradePolicy: domain.TenantAgentUpgradeKeep},
	}

	providers := []sqlc.TenantProvider{
		{TenantID: "ten_1", Driver: "builtin", Enabled: true},
		{TenantID: "ten_1", Driver: domain.ProviderDriverACPRegistry, AcpKey: domain.QwenCodeKey, Enabled: true},
		{TenantID: "ten_1", Driver: domain.ProviderDriverACPRegistry, AcpKey: "kimi-acp", Enabled: true},
	}
	targets := []sqlc.ListEgressPackageTargetsRow{
		{Arch: "amd64", TargetType: "node"},
	}

	catalog := buildAgentDeliveryCatalog(agents, tenantAgents, versions, nil)
	return catalog, providers, targets
}

func buildRecordedArrayJSON(tb testing.TB, entries []map[string]string) []byte {
	tb.Helper()
	return mustMarshalJSON(tb, entries)
}

func TestDeliveryPackageDomainsFromDataACPParity(t *testing.T) {
	t.Parallel()

	catalog, providers, targets := acpTestCatalogFixture(t, 12, 6)
	registry := "https://npm.registry.test/"

	builtinOnlyCatalog := buildAgentDeliveryCatalog(
		catalog.agents[:4],
		nil,
		catalog.versions[:24],
		nil,
	)

	badSpecCatalog := catalog
	badSpecCatalog.agents = slices.Clone(catalog.agents)
	badSpecCatalog.agents[4].Acp = []byte(`{invalid`)

	badPolicyCatalog := catalog
	badPolicyCatalog.agents = slices.Clone(catalog.agents)
	badPolicyCatalog.agents[4].VersionPolicy = []byte(`{invalid`)

	badPkgCatalog := catalog
	badPkgCatalog.versions = slices.Clone(catalog.versions)
	for i := range badPkgCatalog.versions {
		if badPkgCatalog.versions[i].AgentID == "agt_qwen" && badPkgCatalog.versions[i].Version == "1.3.0" {
			badPkgCatalog.versions[i].Packages = []byte(`{invalid`)
		}
	}

	disabledProviders := []sqlc.TenantProvider{
		{TenantID: "ten_1", Driver: domain.ProviderDriverACPRegistry, AcpKey: domain.QwenCodeKey, Enabled: false},
		{TenantID: "ten_1", Driver: domain.ProviderDriverACPRegistry, AcpKey: "kimi-acp", Enabled: true},
	}

	shared256 := make([]map[string]string, 256)
	for i := range shared256 {
		shared256[i] = map[string]string{
			"codex":            fmt.Sprintf("1.%d.0", i%6+1),
			"claude-code":      fmt.Sprintf("2.%d.0", i),
			"opencode":         fmt.Sprintf("0.%d.0", i),
			domain.QwenCodeKey: "1.4.0",
			"kimi-acp":         "2.2.0",
		}
	}

	cases := []struct {
		name      string
		catalog   agentDeliveryCatalog
		providers []sqlc.TenantProvider
		runtimes  []sqlc.ListEgressPackageRuntimesRow
		targets   []sqlc.ListEgressPackageTargetsRow
		managed   bool
		wantErr   bool
	}{
		{
			name:      "empty_runtimes",
			catalog:   catalog,
			providers: providers,
			runtimes:  nil,
			targets:   targets,
		},
		{
			name:      "empty_recorded_nil_empty_null",
			catalog:   catalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: nil},
				{Version: "1.1.0", Recorded: []byte(`[]`)},
				{Version: "1.2.0", Recorded: []byte(`null`)},
			},
			targets: targets,
		},
		{
			name:      "single_record_builtin_only",
			catalog:   catalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: buildRecordedArrayJSON(t, []map[string]string{{"codex": "1.2.0"}})},
			},
			targets: targets,
		},
		{
			name:      "single_record_with_acp",
			catalog:   catalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: buildRecordedArrayJSON(t, []map[string]string{{"codex": "1.2.0", domain.QwenCodeKey: "1.3.0"}})},
			},
			targets: targets,
		},
		{
			name:      "single_record_acp_present_empty_string",
			catalog:   catalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: buildRecordedArrayJSON(t, []map[string]string{{domain.QwenCodeKey: ""}})},
			},
			targets: targets,
		},
		{
			name:      "nil_null_invalid_element_json",
			catalog:   catalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: []byte(`[null, "not-an-object", {"qwen-code":123,"codex":"1.1.0"}, {}, {"codex":"1.2.0","qwen-code":"1.5.0"}, {"qwen-code":null}]`)},
			},
			targets: targets,
		},
		{
			name:      "key_absent_vs_empty_string",
			catalog:   catalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: buildRecordedArrayJSON(t, []map[string]string{
					{domain.QwenCodeKey: ""},
					{"codex": "1.1.0"},
					{domain.QwenCodeKey: "", "kimi-acp": "2.3.0"},
					{"kimi-acp": "2.3.0"},
					{"codex": "1.2.0", domain.QwenCodeKey: "1.2.0", "kimi-acp": ""},
				})},
			},
			targets: targets,
		},
		{
			name:      "special_chars_nul_newlines_colons",
			catalog:   catalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: buildRecordedArrayJSON(t, []map[string]string{
					{domain.QwenCodeKey: "1.2.0\x00", "kimi-acp": "2.3.0"},
					{domain.QwenCodeKey: "1.2.0", "kimi-acp": "\x002.3.0"},
					{domain.QwenCodeKey: "1.2.0\n", "kimi-acp": "2.4.0"},
					{domain.QwenCodeKey: "1.2.0", "kimi-acp": "\n2.4.0"},
					{domain.QwenCodeKey: "1:5:1.2.0", "kimi-acp": "2.5.0"},
					{domain.QwenCodeKey: "1.2.0", "kimi-acp": "2.5.0"},
					{domain.QwenCodeKey: "1.4.0", "kimi-acp": "2.1.0"},
				})},
			},
			targets: targets,
		},
		{
			name:      "multiple_acp_partial_overlap_first_seen_order",
			catalog:   catalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: buildRecordedArrayJSON(t, []map[string]string{
					{"codex": "1.1.0", domain.QwenCodeKey: "1.7.0", "kimi-acp": "2.2.0"},
					{"codex": "1.2.0", domain.QwenCodeKey: "1.7.0", "kimi-acp": "2.2.0"},
					{"codex": "1.3.0", domain.QwenCodeKey: "1.3.0", "kimi-acp": "2.2.0"},
					{"codex": "1.4.0", domain.QwenCodeKey: "1.7.0", "kimi-acp": "2.9.0"},
					{"codex": "1.5.0", domain.QwenCodeKey: "1.3.0", "kimi-acp": "2.2.0"},
					{"codex": "1.6.0", domain.QwenCodeKey: "1.1.0", "kimi-acp": "2.5.0"},
				})},
			},
			targets: targets,
		},
		{
			name:      "multiple_runtimes_different_constraints",
			catalog:   catalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{
					Version:          "1.0.0",
					AgentConstraints: []byte(`{"qwen-code":"<=1.5.0","kimi-acp":"<=2.4.0"}`),
					Recorded: buildRecordedArrayJSON(t, []map[string]string{
						{"codex": "1.1.0", domain.QwenCodeKey: "1.8.0", "kimi-acp": "2.8.0"},
						{"codex": "1.2.0", domain.QwenCodeKey: "1.8.0", "kimi-acp": "2.8.0"},
					}),
				},
				{
					Version:          "2.0.0",
					AgentConstraints: []byte(`{"qwen-code":">=1.6.0","kimi-acp":">=2.6.0"}`),
					Recorded: buildRecordedArrayJSON(t, []map[string]string{
						{"codex": "1.1.0", domain.QwenCodeKey: "1.8.0", "kimi-acp": "2.8.0"},
						{"codex": "1.2.0", domain.QwenCodeKey: "1.8.0", "kimi-acp": "2.8.0"},
					}),
				},
			},
			targets: targets,
		},
		{
			name:      "provider_disables_one_acp_agent",
			catalog:   catalog,
			providers: disabledProviders,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: buildRecordedArrayJSON(t, []map[string]string{
					{"codex": "1.1.0", domain.QwenCodeKey: "1.2.0", "kimi-acp": "2.4.0"},
					{"codex": "1.2.0", domain.QwenCodeKey: "1.3.0", "kimi-acp": "2.4.0"},
				})},
			},
			targets: targets,
		},
		{
			name:      "zero_acp_agents_in_catalog",
			catalog:   builtinOnlyCatalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: buildRecordedArrayJSON(t, shared256[:16])},
			},
			targets: targets,
			managed: true,
		},
		{
			name:      "shared_acp_256_records",
			catalog:   catalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: buildRecordedArrayJSON(t, shared256)},
			},
			targets: targets,
		},
		{
			name:      "invalid_recorded_json_with_acp",
			catalog:   catalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: []byte(`{not-an-array`)},
			},
			targets: targets,
			wantErr: true,
		},
		{
			name:      "invalid_recorded_json_without_acp",
			catalog:   builtinOnlyCatalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: []byte(`{not-an-array`)},
			},
			targets: targets,
			wantErr: true,
		},
		{
			name:      "invalid_acp_spec_error_propagates",
			catalog:   badSpecCatalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: buildRecordedArrayJSON(t, []map[string]string{{"codex": "1.1.0"}})},
			},
			targets: targets,
			wantErr: true,
		},
		{
			name:      "invalid_version_policy_error_propagates",
			catalog:   badPolicyCatalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: buildRecordedArrayJSON(t, []map[string]string{{"codex": "1.1.0"}, {"codex": "1.2.0"}})},
			},
			targets: targets,
			wantErr: true,
		},
		{
			name:      "invalid_packages_on_second_distinct_projection",
			catalog:   badPkgCatalog,
			providers: providers,
			runtimes: []sqlc.ListEgressPackageRuntimesRow{
				{Version: "1.0.0", Recorded: buildRecordedArrayJSON(t, []map[string]string{
					{"codex": "1.1.0", domain.QwenCodeKey: "1.2.0"},
					{"codex": "1.2.0", domain.QwenCodeKey: "1.2.0"},
					{"codex": "1.3.0", domain.QwenCodeKey: "1.3.0"},
				})},
			},
			targets: targets,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want, wantErr := referenceDeliveryPackageDomainsFromData(registry, nil, tc.catalog, tc.managed, tc.providers, tc.runtimes, tc.targets)
			got, gotErr := deliveryPackageDomainsFromData(registry, nil, tc.catalog, tc.managed, tc.providers, tc.runtimes, tc.targets)
			if tc.wantErr {
				if wantErr == nil || gotErr == nil {
					t.Fatalf("expected error: wantErr=%v gotErr=%v", wantErr, gotErr)
				}
				if gotErr.Error() != wantErr.Error() {
					t.Fatalf("error mismatch: got %q, want %q", gotErr.Error(), wantErr.Error())
				}
				return
			}
			if wantErr != nil {
				t.Fatalf("reference unexpected err: %v", wantErr)
			}
			if gotErr != nil {
				t.Fatalf("deliveryPackageDomainsFromData unexpected err: %v", gotErr)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("domains mismatch:\n got=%v\nwant=%v", got, want)
			}
		})
	}
}

func TestACPVersionProjectionKeyCollisionFree(t *testing.T) {
	t.Parallel()

	keys := []string{"a", "b"}
	tuples := []struct {
		name string
		rec  map[string]string
	}{
		{name: "both_absent", rec: map[string]string{}},
		{name: "a_empty_b_absent", rec: map[string]string{"a": ""}},
		{name: "a_absent_b_empty", rec: map[string]string{"b": ""}},
		{name: "both_empty", rec: map[string]string{"a": "", "b": ""}},
		{name: "a_zero_b_absent", rec: map[string]string{"a": "0"}},
		{name: "a_absent_b_zero", rec: map[string]string{"b": "0"}},
		{name: "a_empty_b_zero", rec: map[string]string{"a": "", "b": "0"}},
		{name: "a_nul_split_left", rec: map[string]string{"a": "1.0\x00", "b": "2.0"}},
		{name: "a_nul_split_right", rec: map[string]string{"a": "1.0", "b": "\x002.0"}},
		{name: "a_newline_split_left", rec: map[string]string{"a": "1.0\n", "b": "2.0"}},
		{name: "a_newline_split_right", rec: map[string]string{"a": "1.0", "b": "\n2.0"}},
		{name: "a_colon_encoded_like_prefix", rec: map[string]string{"a": "1:0:", "b": ""}},
		{name: "a_absent_b_encoded_like_prefix", rec: map[string]string{"b": "1:0:"}},
		{name: "a_prefix_spoof", rec: map[string]string{"a": "x11:y"}},
		{name: "a_x_b_y", rec: map[string]string{"a": "x", "b": "y"}},
	}

	seen := make(map[string]string, len(tuples))
	var buf []byte
	for _, tc := range tuples {
		buf = appendACPVersionProjectionKey(buf[:0], keys, tc.rec)
		encoded := string(buf)
		if prev, dup := seen[encoded]; dup {
			t.Fatalf("projection key collision between %q and %q: %q", prev, tc.name, encoded)
		}
		seen[encoded] = tc.name
	}

	k1 := string(appendACPVersionProjectionKey(nil, keys, map[string]string{"codex": "1.0.0"}))
	k2 := string(appendACPVersionProjectionKey(nil, keys, map[string]string{"codex": "2.0.0"}))
	k3 := string(appendACPVersionProjectionKey(nil, keys, map[string]string{}))
	if k1 != k2 || k2 != k3 {
		t.Fatalf("non-ACP keys must not affect projection key: %q vs %q vs %q", k1, k2, k3)
	}
}

func BenchmarkDeliveryPackageDomainsFromDataACP(b *testing.B) {
	catalog, providers, targets := acpTestCatalogFixture(b, 256, 20)
	registry := DefaultNPMRegistry

	makeSharedRuntimes := func(n int) []sqlc.ListEgressPackageRuntimesRow {
		entries := make([]map[string]string, n)
		for i := range entries {
			entries[i] = map[string]string{
				"codex":            fmt.Sprintf("1.%d.0", i%20+1),
				"claude-code":      fmt.Sprintf("2.%d.0", i+1),
				"opencode":         fmt.Sprintf("0.%d.1", i+1),
				"pi":               fmt.Sprintf("3.%d.0", i%10+1),
				domain.QwenCodeKey: "1.12.0",
				"kimi-acp":         "2.8.0",
			}
		}
		return []sqlc.ListEgressPackageRuntimesRow{{
			Version:  "1.0.0",
			Recorded: buildRecordedArrayJSON(b, entries),
		}}
	}

	makeBuiltinOnlyN1 := func() []sqlc.ListEgressPackageRuntimesRow {
		entries := []map[string]string{{
			"codex":       "1.1.0",
			"claude-code": "2.1.0",
		}}
		return []sqlc.ListEgressPackageRuntimesRow{{
			Version:  "1.0.0",
			Recorded: buildRecordedArrayJSON(b, entries),
		}}
	}

	makeDistinctACPRuntimes := func(n int) []sqlc.ListEgressPackageRuntimesRow {
		entries := make([]map[string]string, n)
		for i := range entries {
			entries[i] = map[string]string{
				"codex":            fmt.Sprintf("1.%d.0", i%20+1),
				"claude-code":      fmt.Sprintf("2.%d.0", i+1),
				domain.QwenCodeKey: fmt.Sprintf("1.%d.0", i+1),
				"kimi-acp":         fmt.Sprintf("2.%d.0", i+1),
			}
		}
		return []sqlc.ListEgressPackageRuntimesRow{{
			Version:  "1.0.0",
			Recorded: buildRecordedArrayJSON(b, entries),
		}}
	}

	benches := []struct {
		name     string
		runtimes []sqlc.ListEgressPackageRuntimesRow
	}{
		{name: "n1_shared", runtimes: makeSharedRuntimes(1)},
		{name: "n1_builtin_only", runtimes: makeBuiltinOnlyN1()},
		{name: "n64_shared_acp", runtimes: makeSharedRuntimes(64)},
		{name: "n256_shared_acp", runtimes: makeSharedRuntimes(256)},
		{name: "n64_all_distinct_acp", runtimes: makeDistinctACPRuntimes(64)},
		{name: "n256_all_distinct_acp", runtimes: makeDistinctACPRuntimes(256)},
	}

	for _, tc := range benches {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			var count int
			for range b.N {
				domains, err := deliveryPackageDomainsFromData(registry, nil, catalog, false, providers, tc.runtimes, targets)
				if err != nil {
					b.Fatalf("deliveryPackageDomainsFromData: %v", err)
				}
				count += len(domains)
			}
			if count == 0 {
				b.Fatalf("expected non-empty domains")
			}
		})
	}
}
