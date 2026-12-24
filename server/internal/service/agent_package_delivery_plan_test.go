package service

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestAgentPackageChangeReason(t *testing.T) {
	const latest = domain.TenantAgentUpgradeFollowLatest
	for _, tc := range []struct {
		name, recorded, selected, want string
	}{
		{"image upgrade", "2.1.300", "", latest},
		{"image member choice", "2.1.300", "9.0.0", "member_version_choice"},
		{"catalog alias", "8.1+aaa", "", latest},
		{"missing artifact", "7.1", "", domain.AgentPackageNotFetched},
		{"different build", "8.1+bbb", "", ""},
		{"image outside range", "1.0.0", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := agentDeliveryPlan{
				input: domain.AgentVersionResolveInput{
					UpgradePolicy: latest, TenantRange: ">=2",
					Candidates: []domain.AgentVersionCandidate{
						{Version: "2.1.300", IsImage: true},
						{ID: "old", Version: "8.1.0+aaa", Status: domain.AgentVersionPublished},
						{ID: "missing", Version: "7.1.0", Status: domain.AgentVersionPublished},
						{ID: "new", Version: "9.0.0", Status: domain.AgentVersionPublished},
					},
				},
				eligible: map[string]bool{"old": true, "new": true, "missing": true},
				ready:    map[string]bool{"old": true, "new": true},
			}
			if tc.recorded == "1.0.0" {
				plan.input.Candidates[0].Version = tc.recorded
			}
			if got := plan.changeReason(tc.selected, tc.recorded, "9.0.0", ""); got != tc.want {
				t.Errorf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAgentPackagePlatforms(t *testing.T) {
	for _, tc := range []struct {
		arch string
		want []string
	}{
		{"amd64", []string{"linux-x64"}},
		{"arm64", []string{"linux-arm64"}},
		{"amd64,arm64", []string{"linux-x64", "linux-arm64"}},
		{"", nil},
		{"s390x", nil},
		{"amd64,s390x", nil},
	} {
		if got := packagePlatformsForArches(domain.SplitArches(tc.arch)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.arch, got, tc.want)
		}
	}
}

func TestAgentPackageManagedReadiness(t *testing.T) {
	const key = "codex"
	integrity := "sha512-" + strings.Repeat("A", 86) + "=="
	x64 := []string{"linux-x64"}
	arm := []string{"linux-arm64"}
	both := []string{"linux-x64", "linux-arm64"}
	npm := domain.AgentPackages{NPM: "@openai/codex@1.0.0", Integrity: integrity}
	native := npm
	native.PlatformPackages = map[string][]domain.PlatformNPMPackage{"linux-x64": {{NPM: "codex-x64@1.0.0", Integrity: integrity}}}
	binary := domain.AgentPackages{Binary: map[string]domain.BinaryPackage{"linux-arm64": {URL: "https://example.org/cli", SHA256: strings.Repeat("a", 64), Command: "bin/cli"}}}
	for _, tc := range []struct {
		name, key string
		pkgs      domain.AgentPackages
		platforms []string
		want      bool
	}{
		{"generic npm", key, npm, both, true},
		{"wrong agent", "claude-code", npm, x64, false},
		{"binary-only agent", "antigravity", npm, x64, false},
		{"missing", key, domain.AgentPackages{}, x64, false},
		{"no architecture", key, npm, nil, false},
		{"matching native", key, native, x64, true},
		{"wrong native", key, native, arm, false},
		{"partial native", key, native, both, false},
		{"matching binary", "antigravity", binary, arm, true},
		{"wrong binary", "antigravity", binary, x64, false},
		{"partial binary", "antigravity", binary, both, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.pkgs)
			if err != nil {
				t.Fatal(err)
			}
			if got := managedAgentReady(tc.key, sqlc.AgentVersion{Version: "1.0.0", Packages: raw}, tc.platforms); got != tc.want {
				t.Fatalf("ready=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestAgentPackageManagedImageRestrictions(t *testing.T) {
	const key = "codex"
	for _, tc := range []struct{ name, status, channel, image, compatible, constraint, tenantRange, pin, want string }{
		{name: "implicit", image: "1.0.0", want: "1.0.0"},
		{name: "published", image: "1.0.0", status: domain.AgentVersionPublished, want: "1.0.0"},
		{name: "blocked", image: "1.0.0", status: domain.AgentVersionBlocked},
		{name: "blocked alias", image: "1.0", status: domain.AgentVersionBlocked},
		{name: "deprecated", image: "1.0.0", status: domain.AgentVersionDeprecated},
		{name: "channel", image: "1.0.0", status: domain.AgentVersionPublished, channel: "beta"},
		{name: "compatibility", image: "1.0.0", status: domain.AgentVersionPublished, compatible: ">=rt-9.0.0"},
		{name: "runtime constraint", image: "1.0.0", constraint: ">=2.0.0"},
		{name: "tenant range", image: "1.0.0", tenantRange: ">=2.0.0"},
		{name: "pinned missing package", image: "2.0.0", status: domain.AgentVersionPublished, pin: "v"},
		{name: "pinned image", image: "1.0.0", status: domain.AgentVersionPublished, pin: "v", want: "1.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var versions []sqlc.AgentVersion
			if tc.status != "" {
				versions = []sqlc.AgentVersion{{ID: "v", Version: "1.0.0", Channel: optText(tc.channel), CompatibleRuntime: tc.compatible, Status: tc.status}}
			}
			rt := runtimeVersionContext{version: "rt-1.0.0", installedCLIs: map[string]string{key: tc.image}, constraints: map[string]string{key: tc.constraint}}
			row := sqlc.TenantAgent{VersionRange: tc.tenantRange, PinnedVersionID: optText(tc.pin)}
			plan, err := newAgentDeliveryPlan(sqlc.AgentDefinition{Key: key}, row, versions, rt, []string{"linux-arm64"}, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			res, reason := plan.resolve(tc.image, tc.image, true)
			if tc.want == "" {
				if reason == "" || res.Source != domain.VersionSourceNone {
					t.Fatalf("unexpected fallback: %+v", res)
				}
				return
			}
			if reason != "" || res.Source != domain.VersionSourceImage || res.Candidate.Version != tc.want {
				t.Fatalf("result=%+v reason=%s", res, reason)
			}
		})
	}
}

func TestAgentPackageVariantInventory(t *testing.T) {
	arm := sqlc.RuntimeVersionVariant{ImageRef: "img", Platform: domain.PlatformARM64, InstalledClis: []byte(`{"codex":"1.0.0"}`)}
	x64 := arm
	x64.Platform = domain.PlatformAMD64
	conflict := arm
	conflict.InstalledClis = []byte("{}")
	other := arm
	other.ImageRef = "other"
	for _, tc := range []struct {
		name      string
		platforms []string
		variants  []sqlc.RuntimeVersionVariant
		want      bool
	}{
		{"no platform", nil, []sqlc.RuntimeVersionVariant{arm}, false},
		{"image mismatch", []string{"linux-arm64"}, []sqlc.RuntimeVersionVariant{other}, false},
		{"wrong platform", []string{"linux-arm64"}, []sqlc.RuntimeVersionVariant{x64}, false},
		{"conflicting inventory", []string{"linux-arm64"}, []sqlc.RuntimeVersionVariant{arm, conflict}, false},
		{"partial", []string{"linux-x64", "linux-arm64"}, []sqlc.RuntimeVersionVariant{arm}, false},
		{"different inventories", []string{"linux-x64", "linux-arm64"}, []sqlc.RuntimeVersionVariant{conflict, x64}, false},
		{"consistent", []string{"linux-x64", "linux-arm64"}, []sqlc.RuntimeVersionVariant{arm, x64}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := matchingAgentVariant(tc.variants, "img", tc.platforms)
			if ok != tc.want {
				t.Fatalf("matched=%v want %v", ok, tc.want)
			}
		})
	}
}

func TestAgentPackageSelectedInvalidReason(t *testing.T) {
	versions := []sqlc.AgentVersion{
		{ID: "ready", Version: "1.0.0", Status: domain.AgentVersionPublished},
		{ID: "blocked", Version: "1.0.1", Status: domain.AgentVersionBlocked},
		{ID: "excluded", Version: "1.0.2", Status: domain.AgentVersionPublished},
		{ID: "missing", Version: "1.0.3", Status: domain.AgentVersionPublished},
	}
	plan := agentDeliveryPlan{eligible: map[string]bool{"ready": true, "missing": true}, ready: map[string]bool{"ready": true}}
	for selected, want := range map[string]string{
		"": "", "1.0.0": "", "1.0.1": "unavailable", "1.0.2": "policy", "1.0.3": "artifact", "1.0.4": "unavailable",
	} {
		if got := plan.selectedInvalidReason(selected, versions); got != want {
			t.Errorf("selected %q reason %q want %q", selected, got, want)
		}
	}
}

func TestAgentPackageManagedBuildIdentity(t *testing.T) {
	const version = "8.1.0+aaa"
	for _, tc := range []struct {
		name, other, status, compatible string
		allow                           bool
	}{
		{"pin", "8.1.0+bbb", domain.AgentVersionPublished, "", true},
		{"published alias", "8.1+aaa", domain.AgentVersionPublished, "", true},
		{"runtime alias", "8.1+aaa", domain.AgentVersionPublished, ">=rt-9.0.0", false},
		{"beta sibling", "8.1+bbb", domain.AgentVersionPublished, "", true},
		{"deprecated alias", "8.1+aaa", domain.AgentVersionDeprecated, "", false},
		{"blocked sibling", "8.1.0+bbb", domain.AgentVersionBlocked, "", true},
		{"deprecated sibling", "8.1+bbb", domain.AgentVersionDeprecated, "", true},
		{"runtime sibling", "8.1.0+bbb", domain.AgentVersionPublished, ">=rt-9.0.0", true},
		{"blocked alias", "8.1+aaa", domain.AgentVersionBlocked, "", false},
		{"blocked plain", "8.1.0", domain.AgentVersionBlocked, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := sqlc.AgentDefinition{ID: "agent", Key: "codex", Kind: domain.AgentKindBuiltin}
			versions := []sqlc.AgentVersion{
				{AgentID: agent.ID, ID: "a", Version: version, Status: domain.AgentVersionPublished},
				{AgentID: agent.ID, ID: "b", Version: tc.other, Status: tc.status, CompatibleRuntime: tc.compatible},
			}
			rt := runtimeVersionContext{version: "rt-1.0.0", installedCLIs: map[string]string{"codex": version}}
			if tc.name == "beta sibling" {
				versions[1].Channel = optText("beta")
			}
			catalog := agentDeliveryCatalog{agents: []sqlc.AgentDefinition{agent}, versions: versions}
			if catalog.allowsOverride("codex", version, rt.version) != tc.allow {
				t.Error("incorrect override eligibility")
			}
			for _, image := range []string{"", version} {
				preview := resolveCatalogVersion(agent.Kind, versions, domain.AgentVersionResolveInput{
					Candidates: buildAgentCandidates(versions, image), PinnedVersionID: "a", RuntimeVersion: rt.version,
				})
				if (preview.Source != domain.VersionSourceNone) != tc.allow {
					t.Errorf("catalog pin image=%q source=%q", image, preview.Source)
				}
			}
			pin := sqlc.TenantAgent{PinnedVersionID: optText("a")}
			for range 2 {
				unpinned, err := newAgentDeliveryPlan(agent, sqlc.TenantAgent{Channel: "stable"}, versions, rt, []string{"linux-arm64"}, nil, true)
				if err != nil || unpinned.ready["a"] != tc.allow {
					t.Fatalf("unpinned ready=%v err=%v", unpinned.ready, err)
				}
				plan, err := newAgentDeliveryPlan(agent, pin, versions, rt, []string{"linux-arm64"}, nil, true)
				if err != nil {
					t.Fatal(err)
				}
				res, reason := plan.resolve(version, version, true)
				if plan.ready["a"] != tc.allow || (res.Source == domain.VersionSourceImage) != tc.allow || tc.allow && (res.Candidate.Version != version || reason != "") {
					t.Errorf("ready=%v source=%q reason=%q", plan.ready, res.Source, reason)
				}
				slices.Reverse(versions)
			}
			pkg, err := json.Marshal(domain.AgentPackages{NPM: "@openai/codex@" + version, Integrity: "sha512-" + strings.Repeat("A", 86) + "=="})
			if err != nil {
				t.Fatal(err)
			}
			versions[0].Packages = pkg
			rt.installedCLIs = nil
			platforms := []string{"linux-arm64"}
			if !managedAgentReady(agent.Key, versions[0], platforms) {
				t.Fatal("invalid managed package")
			}
			for _, row := range []sqlc.TenantAgent{{Channel: "stable"}, pin} {
				for order := range 2 {
					artifacts := map[string][]sqlc.AgentArtifact{"a": {{Platform: platforms[0], Status: "ready"}}}
					artifactPlan, err := newAgentDeliveryPlan(agent, row, versions, rt, platforms, artifacts, false)
					if err != nil {
						t.Fatal(err)
					}
					if artifactPlan.eligible["a"] != tc.allow || artifactPlan.ready["a"] != tc.allow {
						t.Errorf("package pin=%t order=%d eligible=%v ready=%v", row.PinnedVersionID.Valid, order, artifactPlan.eligible, artifactPlan.ready)
					}
					for _, fallback := range []bool{false, true} {
						result, reason := artifactPlan.resolve(version, version, fallback)
						if tc.allow {
							if result.Source != domain.VersionSourceVersion || result.Candidate.ID != "a" || reason != "" {
								t.Errorf("package fallback=%t result=%+v reason=%q", fallback, result, reason)
							}
						} else if result.Source != domain.VersionSourceNone || reason == "" || artifactPlan.selectedInvalidReason(version, versions) != "policy" {
							t.Errorf("restricted package fallback=%t result=%+v reason=%q", fallback, result, reason)
						}
					}
					plan, err := newAgentDeliveryPlan(agent, row, versions, rt, platforms, nil, true)
					if err != nil {
						t.Fatal(err)
					}
					res, reason := plan.resolve(version, version, true)
					if plan.eligible["a"] != tc.allow || plan.ready["a"] != tc.allow {
						t.Errorf("pin=%t order=%d eligible=%v ready=%v", row.PinnedVersionID.Valid, order, plan.eligible, plan.ready)
					}
					if tc.allow {
						if res.Source != domain.VersionSourceVersion || res.Candidate.ID != "a" || reason != "" {
							t.Errorf("package source=%q id=%q reason=%q", res.Source, res.Candidate.ID, reason)
						}
					} else if res.Source != domain.VersionSourceNone || plan.selectedInvalidReason(version, versions) != "policy" {
						t.Errorf("rejected build source=%q reason=%q", res.Source, reason)
					}
					slices.Reverse(versions)
				}
			}
		})
	}
}

func TestAgentPackageBlockedAliasPlan(t *testing.T) {
	agent := sqlc.AgentDefinition{ID: "agent", Key: "codex", Kind: domain.AgentKindBuiltin}
	for _, pair := range [][2]string{{"8.1.0+aaa", "8.1+aaa"}, {"8.1+aaa", "8.1.0+aaa"}} {
		version, alias := pair[0], pair[1]
		pkg, err := json.Marshal(domain.AgentPackages{NPM: "@openai/codex@" + version, Integrity: "sha512-" + strings.Repeat("A", 86) + "=="})
		if err != nil {
			t.Fatal(err)
		}
		versions := []sqlc.AgentVersion{
			{ID: "a", AgentID: agent.ID, Version: version, Status: domain.AgentVersionPublished, Packages: pkg},
			{ID: "b", AgentID: agent.ID, Version: alias, Status: domain.AgentVersionBlocked, Channel: optText("beta"), CompatibleRuntime: ">=rt-9.0.0"},
		}
		platforms := []string{"linux-arm64"}
		if !managedAgentReady(agent.Key, versions[0], platforms) {
			t.Fatal("invalid managed fixture")
		}
		artifacts := map[string][]sqlc.AgentArtifact{"a": {{Platform: platforms[0], Status: "ready"}}}
		for _, mode := range []struct {
			name, image string
			managed     bool
		}{
			{"managed", "", true},
			{"managed-image", version, true},
			{"managed-alias", alias, true},
			{"package", "", false},
			{"package-image", version, false},
		} {
			for _, policy := range []struct{ name, pin, member, upgrade string }{
				{"pin", "a", "", ""},
				{"member", "", version, ""},
				{"keep", "", "", domain.TenantAgentUpgradeKeep},
				{"follow", "", "", domain.TenantAgentUpgradeFollowLatest},
			} {
				t.Run(version+"/"+mode.name+"/"+policy.name, func(t *testing.T) {
					row := sqlc.TenantAgent{PinnedVersionID: optText(policy.pin), UpgradePolicy: policy.upgrade}
					rt := runtimeVersionContext{version: "rt-1.0.0", installedCLIs: map[string]string{agent.Key: mode.image}}
					for range 2 {
						plan, err := newAgentDeliveryPlan(agent, row, versions, rt, platforms, artifacts, mode.managed)
						if err != nil {
							t.Fatal(err)
						}
						if plan.eligible["a"] || plan.ready["a"] || plan.selectedInvalidReason(version, versions) != "policy" {
							t.Fatalf("blocked alias eligible=%v ready=%v", plan.eligible, plan.ready)
						}
						for _, fallback := range []bool{false, true} {
							res, reason := plan.resolve(policy.member, version, fallback)
							if res.Source != domain.VersionSourceNone || res.Candidate.Version != "" || res.LatestVersion != "" || reason == "" {
								t.Fatalf("fallback=%v result=%+v reason=%q", fallback, res, reason)
							}
						}
						slices.Reverse(versions)
					}
				})
			}
		}
	}
}

func TestAgentPackageManagedAliasFallback(t *testing.T) {
	agent := sqlc.AgentDefinition{ID: "agent", Key: "codex", Kind: domain.AgentKindBuiltin}
	const version = "8.1.0+aaa"
	const fallback = "8.0.0"
	pkg, err := json.Marshal(domain.AgentPackages{NPM: "@openai/codex@" + version, Integrity: "sha512-" + strings.Repeat("A", 86) + "=="})
	if err != nil {
		t.Fatal(err)
	}
	rt := runtimeVersionContext{version: "rt-1.0.0", installedCLIs: map[string]string{"codex": fallback}}
	versions := []sqlc.AgentVersion{
		{ID: "published", Version: version, Status: domain.AgentVersionPublished, Packages: pkg},
		{ID: "alias", Version: "8.1+aaa", Status: domain.AgentVersionDeprecated},
	}
	for _, pin := range []string{"", "published"} {
		row := sqlc.TenantAgent{PinnedVersionID: optText(pin)}
		plan, err := newAgentDeliveryPlan(agent, row, versions, rt, []string{"linux-arm64"}, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		res, reason := plan.resolve(version, version, true)
		if pin == "" {
			if res.Source != domain.VersionSourceImage || res.Candidate.Version != fallback || reason != "" {
				t.Errorf("expected compatible fallback, got %+v reason=%q", res, reason)
			}
		} else if res.Source != domain.VersionSourceNone || reason == "" {
			t.Errorf("rejected pin escaped to %+v reason=%q", res, reason)
		}
	}
}
