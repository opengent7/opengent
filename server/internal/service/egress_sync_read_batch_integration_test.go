//go:build integration

package service

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type egressSyncWireTenant struct {
	id        string
	projectID string
	slug      string
	nodeID    string
	instID    string
	tunInstID string
}

func legacyPreloadPlatformSequential(ctx context.Context, db *store.Store) (egressPlatformSnapshot, error) {
	var snap egressPlatformSnapshot
	err := db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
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
		snap = egressPlatformSnapshot{
			overrides:      overrides,
			pkgSettings:    pkgSettings,
			agents:         agents,
			versions:       versions,
			overrideBlocks: applyOverrideBlocks(agents, versions, overrides),
		}
		return nil
	})
	return snap, err
}

func legacyLoadTenantSequential(ctx context.Context, svc *EgressService, db *store.Store, tenantID string, projects []string, plat egressPlatformSnapshot) (*egressTenantSnapshot, error) {
	snap := &egressTenantSnapshot{projectRules: map[string][]domain.EgressRule{}}
	err := db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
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
			v := EgressPresetView{Key: preset.Key, Enabled: true, Domains: append([]string(nil), preset.Domains...)}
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
				rawPolicy, err := q.GetTenantAgentPackagePolicy(ctx, tenantID)
				if err != nil {
					return err
				}
				tenantPolicy, err := domain.ParseTenantAgentPackagePolicy(rawPolicy)
				if err != nil {
					return err
				}
				managed := domain.EffectiveAgentCLISource(plat.pkgSettings, tenantPolicy) == domain.AgentCLISourceManaged
				tenantAgents, err := q.ListTenantAgents(ctx, tenantID)
				if err != nil {
					return err
				}
				byAgent := make(map[string]sqlc.TenantAgent, len(tenantAgents))
				for _, row := range tenantAgents {
					byAgent[row.AgentID] = row
				}
				catalog := agentDeliveryCatalog{
					agents:         plat.agents,
					versions:       plat.versions,
					byAgent:        byAgent,
					overrideBlocks: plat.overrideBlocks,
				}
				registry := svc.npmRegistry
				if registry == "" {
					registry = DefaultNPMRegistry
				}
				hosts, err := deliveryPackageDomainsWithCatalog(ctx, q, tenantID, registry, plat.overrides, catalog, managed)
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
	})
	return snap, err
}

func TestEgressServiceSyncReadBatchWireRTTCapAndParity(t *testing.T) {
	ctx := context.Background()
	_, rawURL := openIntegrationDB(t)
	proxiedURL, proxy := startServiceTCPDelayProxy(t, rawURL, 0)

	db, err := store.Open(ctx, proxiedURL, 1, "opengent_app")
	if err != nil {
		t.Fatalf("open via delay proxy: %v", err)
	}
	t.Cleanup(db.Close)

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	adminID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)

	tDisabled := egressSyncWireTenant{id: ids.New(ids.Tenant), projectID: ids.New(ids.Project), slug: "sync-rtt-disabled", nodeID: ids.New(ids.Node), instID: ids.New(ids.Instance), tunInstID: ids.New(ids.Instance)}
	tModelOnly := egressSyncWireTenant{id: ids.New(ids.Tenant), projectID: ids.New(ids.Project), slug: "sync-rtt-model", nodeID: ids.New(ids.Node), instID: ids.New(ids.Instance), tunInstID: ids.New(ids.Instance)}
	tAgentOnly := egressSyncWireTenant{id: ids.New(ids.Tenant), projectID: ids.New(ids.Project), slug: "sync-rtt-agent", nodeID: ids.New(ids.Node), instID: ids.New(ids.Instance), tunInstID: ids.New(ids.Instance)}
	tAllEnabled := egressSyncWireTenant{id: ids.New(ids.Tenant), projectID: ids.New(ids.Project), slug: "sync-rtt-all", nodeID: ids.New(ids.Node), instID: ids.New(ids.Instance), tunInstID: ids.New(ids.Instance)}
	allTenants := []egressSyncWireTenant{tDisabled, tModelOnly, tAgentOnly, tAllEnabled}

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: adminID, Email: "egress-sync-wire@example.com", Name: "Egress Sync Wire"}); err != nil {
			return err
		}
		if _, err := q.UpdateAgentPackageSettings(ctx, []byte(`{"cli_source":"managed"}`)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE runtime_versions SET is_default = false WHERE is_default`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default)
			VALUES ($1, '0.1.0-egress-sync-wire', 'example.com/rt@sha256:' || repeat('e', 64), '0.1.0', 'published', true)`, rtID); err != nil {
			return err
		}
		acp, err := q.GetAgentDefinition(ctx, "qwen-code")
		if err != nil {
			return err
		}
		pkgs, err := json.Marshal(domain.AgentPackages{
			Binary: map[string]domain.BinaryPackage{
				"linux-x64": {
					URL:     "https://acp-sync-wire.example.test/qwen.tar.gz",
					SHA256:  strings.Repeat("c", 64),
					Command: "bin/qwen",
				},
			},
		})
		if err != nil {
			return err
		}
		ver, err := q.CreateAgentVersion(ctx, sqlc.CreateAgentVersionParams{
			ID:       ids.New(ids.AgentVersion),
			AgentID:  acp.ID,
			Version:  "92.0.0",
			Packages: pkgs,
		})
		if err != nil {
			return err
		}
		if _, err := q.UpdateAgentVersionStatus(ctx, sqlc.UpdateAgentVersionStatusParams{
			ID:      ver.ID,
			Status:  domain.AgentVersionPublished,
			Channel: optText("stable"),
		}); err != nil {
			return err
		}
		for _, tn := range allTenants {
			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
				VALUES ($1, $2, $2, 'pln_default', 'en-US', 'UTC')`, tn.id, tn.slug); err != nil {
				return err
			}
			if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{
				TenantID: tn.id, UserID: adminID, Role: authz.TenantAdmin,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed platform fixture: %v", err)
	}

	seedTenant := func(tn egressSyncWireTenant, presetToggles map[string]bool) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: tn.id, UserID: adminID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{
				ID: tn.projectID, TenantID: tn.id, Name: tn.slug, Slug: tn.slug, CreatedBy: optText(adminID),
			}); err != nil {
				return err
			}
			if _, err := q.CreateEgressRule(ctx, sqlc.CreateEgressRuleParams{
				ID: ids.New(ids.EgressRule), TenantID: tn.id, Domain: "api." + tn.slug + ".example.test",
				Ports: []int32{443}, Action: "allow", Description: "tenant domain", Source: "manual", CreatedBy: adminID,
			}); err != nil {
				return err
			}
			if _, err := q.CreateEgressRule(ctx, sqlc.CreateEgressRuleParams{
				ID: ids.New(ids.EgressRule), TenantID: tn.id, ProjectID: optText(tn.projectID), Cidr: "10.77.0.0/16",
				Ports: []int32{5432}, Action: "allow", Description: "project private", Source: "manual", CreatedBy: adminID,
			}); err != nil {
				return err
			}
			for key, enabled := range presetToggles {
				if err := q.SetEgressPresetSetting(ctx, sqlc.SetEgressPresetSettingParams{
					TenantID: tn.id, Preset: key, Enabled: enabled, UpdatedBy: adminID,
				}); err != nil {
					return err
				}
			}
			if _, err := q.CreateModelProvider(ctx, sqlc.CreateModelProviderParams{
				ID: ids.New(ids.ModelProvider), TenantID: tn.id, Type: "openai", Name: "direct-" + tn.slug,
				BaseUrl: "https://llm-" + tn.slug + ".example.test/v1", AllowedProjectIds: []string{},
				Models: []byte(`[]`), ApiKeyEnc: []byte{1}, ApiKeyLast4: "1234",
				CreatedBy: optText(adminID), CredentialMode: domain.CredentialDirect,
			}); err != nil {
				return err
			}
			acp, err := q.GetAgentDefinition(ctx, "qwen-code")
			if err != nil {
				return err
			}
			if _, err := q.UpsertTenantAgent(ctx, sqlc.UpsertTenantAgentParams{
				TenantID: tn.id, AgentID: acp.ID, Enabled: true, Channel: "stable",
				UpgradePolicy: domain.TenantAgentUpgradeFollowLatest,
			}); err != nil {
				return err
			}
			targetID := ids.New(ids.Target)
			if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, $3, 'sandbox')`,
				targetID, tn.id, "tgt-"+tn.slug); err != nil {
				return err
			}
			if err := q.CreateTargetNode(ctx, sqlc.CreateTargetNodeParams{
				ID: tn.nodeID, TenantID: tn.id, TargetID: targetID, Hostname: "host-" + tn.slug, AgentVersion: "1.0.0", Arch: "amd64",
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE target_nodes SET connected_at = $2, last_heartbeat_at = $2 WHERE id = $1`, tn.nodeID, now); err != nil {
				return err
			}
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: tn.instID, TenantID: tn.id, ProjectID: tn.projectID, OwnerID: adminID, TargetID: optText(targetID),
				Name: "node-inst-" + tn.slug, InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
				RuntimeVersionID: rtID, Image: "example.com/rt@sha256:" + strings.Repeat("e", 64), SandboxLevel: "standard",
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE agent_instances SET node_id = $2, state = 'running' WHERE id = $1`, tn.instID, tn.nodeID); err != nil {
				return err
			}
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: tn.tunInstID, TenantID: tn.id, ProjectID: tn.projectID, OwnerID: adminID, TargetID: optText(targetID),
				Name: "tun-inst-" + tn.slug, InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
				RuntimeVersionID: rtID, Image: "example.com/rt@sha256:" + strings.Repeat("e", 64), SandboxLevel: "standard",
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE agent_instances SET node_id = NULL, tunnel_cert_serial = $2, state = 'running' WHERE id = $1`,
				tn.tunInstID, "serial-"+tn.slug); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatalf("seed tenant %s: %v", tn.slug, err)
		}
	}

	allDisabledMap := map[string]bool{}
	for _, p := range domain.EgressPresets {
		allDisabledMap[p.Key] = false
	}
	seedTenant(tDisabled, allDisabledMap)
	seedTenant(tModelOnly, map[string]bool{domain.PresetModelProviders: true, domain.PresetAgentPackages: false})
	seedTenant(tAgentOnly, map[string]bool{domain.PresetModelProviders: false, domain.PresetAgentPackages: true})
	seedTenant(tAllEnabled, map[string]bool{domain.PresetModelProviders: true, domain.PresetAgentPackages: true})

	sender := &recordingEgressSender{}
	svc := NewEgressService(db, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))
	svc.SetCredentialSubstitution(true)
	svc.SetPlatformRules([]domain.EgressRule{{Domain: "platform-wire.example.test", Ports: []int32{443}, Action: "allow", Platform: true}})

	warmPlat, err := legacyPreloadPlatformSequential(ctx, db)
	if err != nil {
		t.Fatalf("warmup legacyPreloadPlatformSequential: %v", err)
	}
	legacyRefCache := newEgressSweepCache(svc, now)
	legacyRefCache.platformLoaded = true
	legacyRefCache.platform = warmPlat
	for _, tn := range allTenants {
		snap, err := legacyLoadTenantSequential(ctx, svc, db, tn.id, []string{tn.projectID}, warmPlat)
		if err != nil {
			t.Fatalf("warmup legacyLoadTenantSequential(%s): %v", tn.slug, err)
		}
		legacyRefCache.tenants[tn.id] = snap
	}

	wantByTenant := make(map[string]struct {
		stripped *tunnelv1.EgressPolicy
		full     *tunnelv1.EgressPolicy
	}, len(allTenants))
	for _, tn := range allTenants {
		insts := []sqlc.ListNodeEgressInstancesRow{{ID: tn.instID, TenantID: tn.id, ProjectID: tn.projectID}}
		sPol, err := legacyRefCache.buildNodePolicy(insts, true)
		if err != nil {
			t.Fatalf("legacy buildNodePolicy(%s, stripped): %v", tn.slug, err)
		}
		fPol, err := legacyRefCache.buildNodePolicy(insts, false)
		if err != nil {
			t.Fatalf("legacy buildNodePolicy(%s, full): %v", tn.slug, err)
		}
		wantByTenant[tn.id] = struct {
			stripped *tunnelv1.EgressPolicy
			full     *tunnelv1.EgressPolicy
		}{stripped: sPol, full: fPol}
	}

	warmCache := newEgressSweepCache(svc, now)
	warmCache.preloadPlatform(ctx)
	if warmCache.platformErr != nil {
		t.Fatalf("warmup preloadPlatform: %v", warmCache.platformErr)
	}
	for _, tn := range allTenants {
		snap := warmCache.loadTenant(ctx, tn.id, []string{tn.projectID})
		if snap.err != nil {
			t.Fatalf("warmup loadTenant(%s): %v", tn.slug, snap.err)
		}
	}

	const iters = 3

	proxy.turns.Store(0)
	for range iters {
		if _, err := legacyPreloadPlatformSequential(ctx, db); err != nil {
			t.Fatalf("legacyPreloadPlatformSequential: %v", err)
		}
	}
	beforePlatRTT := float64(proxy.turns.Load()) / float64(iters)

	proxy.turns.Store(0)
	var afterCache *egressSweepCache
	for range iters {
		c := newEgressSweepCache(svc, now)
		c.preloadPlatform(ctx)
		if c.platformErr != nil {
			t.Fatalf("preloadPlatform: %v", c.platformErr)
		}
		afterCache = c
	}
	afterPlatRTT := float64(proxy.turns.Load()) / float64(iters)
	t.Logf("PostgreSQL wire RTT preloadPlatform: before=%.2f RTTs -> after=%.2f RTTs", beforePlatRTT, afterPlatRTT)
	if afterPlatRTT <= 0 || afterPlatRTT > 1.1 {
		t.Fatalf("expected preloadPlatform 0 < avgRTT <= 1.1, got %.2f (before=%.2f)", afterPlatRTT, beforePlatRTT)
	}
	if beforePlatRTT <= afterPlatRTT {
		t.Fatalf("expected preloadPlatform RTT reduction, got before=%.2f after=%.2f", beforePlatRTT, afterPlatRTT)
	}

	tenantRTTCases := []struct {
		name          string
		tn            egressSyncWireTenant
		minRTT        float64
		maxRTT        float64
		wantModelHost bool
		wantAgentHost bool
	}{
		{name: "all_presets_disabled_stage1_only", tn: tDisabled, minRTT: 0.5, maxRTT: 1.1, wantModelHost: false, wantAgentHost: false},
		{name: "model_providers_only_staged_2rtt", tn: tModelOnly, minRTT: 1.5, maxRTT: 2.1, wantModelHost: true, wantAgentHost: false},
		{name: "agent_packages_only_staged_2rtt", tn: tAgentOnly, minRTT: 1.5, maxRTT: 2.1, wantModelHost: false, wantAgentHost: true},
		{name: "all_presets_enabled_staged_2rtt", tn: tAllEnabled, minRTT: 1.5, maxRTT: 2.1, wantModelHost: true, wantAgentHost: true},
	}

	for _, tc := range tenantRTTCases {
		t.Run(tc.name, func(t *testing.T) {
			proxy.turns.Store(0)
			for range iters {
				if _, err := legacyLoadTenantSequential(ctx, svc, db, tc.tn.id, []string{tc.tn.projectID}, warmPlat); err != nil {
					t.Fatalf("legacyLoadTenantSequential(%s): %v", tc.name, err)
				}
			}
			beforeRTT := float64(proxy.turns.Load()) / float64(iters)

			proxy.turns.Store(0)
			var snap *egressTenantSnapshot
			for range iters {
				snap = afterCache.loadTenant(ctx, tc.tn.id, []string{tc.tn.projectID})
				if snap.err != nil {
					t.Fatalf("loadTenant(%s): %v", tc.name, snap.err)
				}
			}
			afterRTT := float64(proxy.turns.Load()) / float64(iters)
			t.Logf("PostgreSQL wire RTT loadTenant(%s): before=%.2f RTTs -> after=%.2f RTTs", tc.name, beforeRTT, afterRTT)
			if afterRTT < tc.minRTT || afterRTT > tc.maxRTT {
				t.Fatalf("loadTenant(%s) avgRTT = %.2f, want [%.1f, %.1f] (before=%.2f)", tc.name, afterRTT, tc.minRTT, tc.maxRTT, beforeRTT)
			}
			if beforeRTT <= afterRTT {
				t.Fatalf("expected loadTenant(%s) RTT reduction, got before=%.2f after=%.2f", tc.name, beforeRTT, afterRTT)
			}

			afterCache.tenants[tc.tn.id] = snap
			insts := []sqlc.ListNodeEgressInstancesRow{{ID: tc.tn.instID, TenantID: tc.tn.id, ProjectID: tc.tn.projectID}}
			gotStripped, err := afterCache.buildNodePolicy(insts, true)
			if err != nil {
				t.Fatalf("buildNodePolicy(%s, stripped): %v", tc.name, err)
			}
			gotFull, err := afterCache.buildNodePolicy(insts, false)
			if err != nil {
				t.Fatalf("buildNodePolicy(%s, full): %v", tc.name, err)
			}
			want := wantByTenant[tc.tn.id]
			if !egressPolicyEqual(gotStripped, want.stripped) {
				t.Fatalf("PostgreSQL ACL parity mismatch (%s, stripped):\ngot:  %s\nwant: %s", tc.name, mustEgressSyncJSON(t, gotStripped), mustEgressSyncJSON(t, want.stripped))
			}
			if !egressPolicyEqual(gotFull, want.full) {
				t.Fatalf("PostgreSQL ACL parity mismatch (%s, full):\ngot:  %s\nwant: %s", tc.name, mustEgressSyncJSON(t, gotFull), mustEgressSyncJSON(t, want.full))
			}

			modelHost := "llm-" + tc.tn.slug + ".example.test"
			hasModelHost := false
			hasAgentHost := false
			for _, r := range gotFull.GetPolicies()[tc.tn.id+"/"+tc.tn.projectID].GetRules() {
				if r.GetDomain() == modelHost {
					hasModelHost = true
				}
				if r.GetDomain() == "acp-sync-wire.example.test" {
					hasAgentHost = true
				}
			}
			if hasModelHost != tc.wantModelHost {
				t.Fatalf("%s modelHost(%s) present=%v, want %v", tc.name, modelHost, hasModelHost, tc.wantModelHost)
			}
			if hasAgentHost != tc.wantAgentHost {
				t.Fatalf("%s agentHost present=%v, want %v", tc.name, hasAgentHost, tc.wantAgentHost)
			}

			for _, other := range allTenants {
				if other.id == tc.tn.id {
					continue
				}
				otherDomain := "api." + other.slug + ".example.test"
				for _, r := range gotFull.GetPolicies()[tc.tn.id+"/"+tc.tn.projectID].GetRules() {
					if r.GetDomain() == otherDomain {
						t.Fatalf("RLS leak: %s policy contained other tenant domain %q", tc.tn.slug, otherDomain)
					}
				}
			}
		})
	}

	allTunInsts := make([]sqlc.ListNodeEgressInstancesRow, 0, len(allTenants))
	for _, tn := range allTenants {
		allTunInsts = append(allTunInsts, sqlc.ListNodeEgressInstancesRow{ID: tn.tunInstID, TenantID: tn.id, ProjectID: tn.projectID})
	}
	wantAllTun, err := legacyRefCache.buildNodePolicy(allTunInsts, true)
	if err != nil {
		t.Fatalf("legacy buildNodePolicy(all tunnel): %v", err)
	}
	if err := svc.SyncEgress(ctx, now); err != nil {
		t.Fatalf("SyncEgress end-to-end on PostgreSQL: %v", err)
	}
	for _, tn := range allTenants {
		want := wantByTenant[tn.id]
		if !egressPolicyEqual(sender.sent[tn.nodeID], want.full) {
			t.Fatalf("SyncEgress node %s (%s) policy mismatch:\ngot:  %s\nwant: %s",
				tn.nodeID, tn.slug, mustEgressSyncJSON(t, sender.sent[tn.nodeID]), mustEgressSyncJSON(t, want.full))
		}
		key := tn.id + "/" + tn.projectID
		wantTun := &tunnelv1.EgressPolicy{
			Version:   wantAllTun.GetVersion(),
			Instances: []*tunnelv1.EgressInstance{{InstanceId: tn.tunInstID, TenantId: tn.id, ProjectId: tn.projectID, Policy: key}},
			Policies:  map[string]*tunnelv1.EgressRules{key: wantAllTun.GetPolicies()[key]},
		}
		if !egressPolicyEqual(sender.sent[tn.tunInstID], wantTun) {
			t.Fatalf("SyncEgress tunnel %s (%s) policy mismatch:\ngot:  %s\nwant: %s",
				tn.tunInstID, tn.slug, mustEgressSyncJSON(t, sender.sent[tn.tunInstID]), mustEgressSyncJSON(t, wantTun))
		}
	}
}
