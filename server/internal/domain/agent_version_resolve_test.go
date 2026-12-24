package domain

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAgentVersionBlockedBuildIdentity(t *testing.T) {
	for _, tc := range []struct {
		blocked, alias, other string
	}{
		{"release_1", "release_1", "release_2"},
		{"v1.2.3", "v1.2.3", "1.2.3"},
		{"1.2+aaa", "1.2.0+aaa", "1.2.0+bbb"},
	} {
		versions := []AgentVersionCandidate{
			{Version: tc.blocked, Status: AgentVersionBlocked},
			{Version: tc.alias, IsImage: true},
		}
		blocks := BlockedAgentBuilds(versions)
		if !blocks.Contains(tc.alias) || blocks.Contains(tc.other) {
			t.Errorf("unexpected blocked builds for %+v: %v", tc, blocks)
		}
		if got := ResolveAgentVersion(AgentVersionResolveInput{Candidates: versions}); got.Source != VersionSourceNone {
			t.Errorf("blocked build %q returned as %q", tc.alias, got.Source)
		}
	}
}

func TestAgentVersionRuntimeOperandPrefix(t *testing.T) {
	for _, expr := range []string{">=1rt-0", "rt-rt-1", "rt-", "rt- 1", "1.rt-2.3", ">=rt-1 <rt-rt-2", "rt-<1", "rt-1 || rt-"} {
		if ValidateCompatibleRuntimeRange(expr) == nil {
			t.Errorf("accepted invalid range %q", expr)
		}
	}
	for _, tc := range []struct {
		expr, version string
		match         bool
	}{
		{"=1.2.3-rt-1", "1.2.3-rt-1", true},
		{"=1.2.3-rt-1", "1.2.3-1", false},
		{"!=rt-1.2.3-rt-1", "1.2.3-rt-1", false},
		{"=rt-1.2.3+rt-", "1.2.3", true},
		{">=rt-1.0.0, <rt-2", "1.1.0", true},
		{"rt-1.0.0 - rt-2.0.0", "2.0.0", true},
		{"<rt-1||rt-2.x", "2.3.0", true},
		{"~> rt-1.2.3 || ^rt-3.0.0", "2.1.0", false},
	} {
		if err := ValidateCompatibleRuntimeRange(tc.expr); err != nil {
			t.Errorf("range %q: %v", tc.expr, err)
		}
		got := ResolveAgentVersion(AgentVersionResolveInput{
			RuntimeConstraint: tc.expr,
			Candidates:        []AgentVersionCandidate{{Version: tc.version, Status: AgentVersionPublished}},
		})
		if (got.Source == VersionSourceVersion) != tc.match ||
			CLIOverrideSatisfiesRuntimeConstraint(tc.version, tc.expr) != tc.match ||
			AgentVersionCompatible(tc.version, "", "", tc.expr) != tc.match ||
			AgentVersionCompatible("1", tc.expr, "rt-"+tc.version, "") != tc.match {
			t.Errorf("range %q, version %q: expected match %t, resolved %q", tc.expr, tc.version, tc.match, got.Source)
		}
	}
}

func TestAgentSemverAndRangeValidation(t *testing.T) {
	for _, good := range []string{"0.1.0", "2.1.300", "2.1.300-beta.1", "2026.10.20", "1.2"} {
		if err := ValidateAgentSemver(good); err != nil {
			t.Errorf("ValidateAgentSemver(%q) unexpected error: %v", good, err)
		}
		if !IsAgentSemver(good) {
			t.Errorf("IsAgentSemver(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"", "v2.1.300", "nightly", "latest", "rt-1.0.0", "1.2.3.4"} {
		if err := ValidateAgentSemver(bad); !errors.Is(err, ErrInvalidAgentSemver) {
			t.Errorf("ValidateAgentSemver(%q) = %v, want ErrInvalidAgentSemver", bad, err)
		}
	}

	for _, good := range []string{"", strings.Repeat(" ", 128), strings.Repeat(" ", 125) + ">=1", ">=2.1.300 <3.0.0", "~2.1", "^1.0.0", "=2.1.320", ">=2.1.0 !=2.1.337", ">=2.2.0-0"} {
		if err := ValidateVersionRange(good); err != nil {
			t.Errorf("ValidateVersionRange(%q) unexpected error: %v", good, err)
		}
	}
	for _, bad := range []string{"newest", ">=abc", strings.Repeat(">=1.0.0 ", 20), strings.Repeat(" ", 129), strings.Repeat(" ", 126) + ">=1", strings.Repeat("\u3000", 43)} {
		if err := ValidateVersionRange(bad); !errors.Is(err, ErrInvalidVersionRange) {
			t.Errorf("ValidateVersionRange(%q) = %v, want ErrInvalidVersionRange", bad, err)
		}
	}
}

func TestAgentVersionPolicyDefaultsAndValidation(t *testing.T) {
	p, err := ParseAgentVersionPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Range != "" || p.AutoDiscover || p.AutoPublish != AgentAutoPublishOff || p.CooldownHours != 48 {
		t.Fatalf("unexpected defaults: %+v", p)
	}
	p0, err := ParseAgentVersionPolicy([]byte(`{"range":">=2.0.0 <3.0.0","auto_discover":true,"auto_publish":"beta","cooldown_hours":0}`))
	if err != nil {
		t.Fatal(err)
	}
	if p0.CooldownHours != 0 || !p0.AutoDiscover || p0.AutoPublish != AgentAutoPublishBeta || p0.Range != ">=2.0.0 <3.0.0" {
		t.Fatalf("unexpected parsed policy: %+v", p0)
	}
	if _, err := ParseAgentVersionPolicy([]byte(`{"auto_publish":"nightly"}`)); !errors.Is(err, ErrInvalidAutoPublish) {
		t.Fatalf("bad auto_publish: %v", err)
	}
	if _, err := ParseAgentVersionPolicy([]byte(`{"cooldown_hours":721}`)); !errors.Is(err, ErrInvalidCooldownHours) {
		t.Fatalf("bad cooldown_hours: %v", err)
	}
	if _, err := ParseAgentVersionPolicy([]byte(`{"range":"bad range"}`)); !errors.Is(err, ErrInvalidVersionRange) {
		t.Fatalf("bad range: %v", err)
	}
}

func TestSortBySemverDescAndOrderIndependence(t *testing.T) {
	type row struct {
		ver string
		at  time.Time
	}
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	items := []row{
		{ver: "2.1.300", at: t0.Add(3 * time.Hour)},
		{ver: "nightly", at: t0.Add(4 * time.Hour)},
		{ver: "2.1.337", at: t0.Add(1 * time.Hour)},
		{ver: "2.1.338-beta.1", at: t0.Add(2 * time.Hour)},
		{ver: "2.1.40", at: t0},
	}
	SortBySemverDesc(items, func(r row) string { return r.ver }, func(r row) time.Time { return r.at })
	want := []string{"2.1.338-beta.1", "2.1.337", "2.1.300", "2.1.40", "nightly"}
	for i, w := range want {
		if items[i].ver != w {
			t.Fatalf("sorted[%d] = %q, want %q (all=%+v)", i, items[i].ver, w, items)
		}
	}
}

func TestResolveAgentVersionD146(t *testing.T) {
	baseCandidates := []AgentVersionCandidate{
		{ID: "v1", Version: "2.1.300", Status: AgentVersionPublished, Channel: "stable", HasPackages: true},
		{ID: "v2", Version: "2.1.337", Status: AgentVersionPublished, Channel: "stable", HasPackages: true},
		{ID: "v3", Version: "2.1.350", Status: AgentVersionPublished, Channel: "beta", HasPackages: true},
		{ID: "v4", Version: "2.2.0-beta.1", Status: AgentVersionPublished, Channel: "beta", HasPackages: true},
		{ID: "v5", Version: "3.0.0", Status: AgentVersionPublished, Channel: "stable", HasPackages: true},
		{ID: "vd", Version: "2.1.340", Status: AgentVersionDeprecated, Channel: "stable", HasPackages: true},
		{ID: "vb", Version: "2.1.345", Status: AgentVersionBlocked, Channel: "stable", HasPackages: true},
		{Version: "2.1.300", IsImage: true},
	}

	t.Run("picks highest semver inside platform range regardless of insertion order", func(t *testing.T) {
		res := ResolveAgentVersion(AgentVersionResolveInput{
			Candidates:    baseCandidates,
			PlatformRange: ">=2.1.300 <3.0.0",
			Channel:       "stable",
		})
		if res.Candidate.Version != "2.1.337" || res.Source != VersionSourceVersion {
			t.Fatalf("got %+v, want 2.1.337 (version)", res)
		}
	})

	t.Run("beta channel sees beta versions but prerelease still requires explicit range", func(t *testing.T) {
		res := ResolveAgentVersion(AgentVersionResolveInput{
			Candidates:    baseCandidates,
			PlatformRange: ">=2.1.300 <3.0.0",
			Channel:       "beta",
		})
		if res.Candidate.Version != "2.1.350" {
			t.Fatalf("got %+v, want 2.1.350 (excluding 2.2.0-beta.1)", res)
		}
		resPre := ResolveAgentVersion(AgentVersionResolveInput{
			Candidates:    baseCandidates,
			PlatformRange: ">=2.1.300-0 <3.0.0",
			Channel:       "beta",
		})
		if resPre.Candidate.Version != "2.2.0-beta.1" {
			t.Fatalf("got %+v, want 2.2.0-beta.1", resPre)
		}
	})

	t.Run("old instance keeps recorded version and surfaces upgrade available", func(t *testing.T) {
		res := ResolveAgentVersion(AgentVersionResolveInput{
			Candidates:      baseCandidates,
			PlatformRange:   ">=2.1.300 <3.0.0",
			Channel:         "stable",
			UpgradePolicy:   TenantAgentUpgradeKeep,
			RecordedVersion: "2.1.300",
		})
		if res.Candidate.Version != "2.1.300" || !res.KeptRecorded || !res.UpgradeAvailable || res.LatestVersion != "2.1.337" {
			t.Fatalf("got %+v", res)
		}
		if res.Source != VersionSourceImage {
			t.Fatalf("equal to image CLI must select image source (skip install), got %q", res.Source)
		}
	})

	for _, policy := range []string{TenantAgentUpgradeKeep, TenantAgentUpgradeFollowLatest} {
		for _, previous := range []string{"2.1.300", "2.1.340", "2.1.345"} {
			for _, constraint := range []string{">=2.1.320 <3.0.0", ">3.0.0"} {
				in := AgentVersionResolveInput{Candidates: baseCandidates, PlatformRange: constraint, Channel: "stable", UpgradePolicy: policy, RecordedVersion: previous}
				got := ResolveAgentVersion(in)
				wantWarning := VersionWarningRecordedInvalidated
				if constraint == ">3.0.0" {
					wantWarning = VersionWarningNoCompatible
				}
				if !got.RecordedInvalid || got.Warning != wantWarning {
					t.Errorf("policy=%s previous=%s constraint=%s: %+v", policy, previous, constraint, got)
				}
			}
		}
	}
	t.Run("follow_latest always upgrades to max semver", func(t *testing.T) {
		res := ResolveAgentVersion(AgentVersionResolveInput{
			Candidates:      baseCandidates,
			PlatformRange:   ">=2.1.300 <3.0.0",
			Channel:         "stable",
			UpgradePolicy:   TenantAgentUpgradeFollowLatest,
			RecordedVersion: "2.1.300",
		})
		if res.Candidate.Version != "2.1.337" || res.KeptRecorded || res.UpgradeAvailable || res.RecordedInvalid {
			t.Fatalf("got %+v", res)
		}
	})

	t.Run("raising lower bound (CVE) invalidates old recorded version and forces upgrade", func(t *testing.T) {
		res := ResolveAgentVersion(AgentVersionResolveInput{
			Candidates:      baseCandidates,
			PlatformRange:   ">=2.1.320 <3.0.0",
			Channel:         "stable",
			UpgradePolicy:   TenantAgentUpgradeKeep,
			RecordedVersion: "2.1.300",
		})
		if res.Candidate.Version != "2.1.337" || !res.RecordedInvalid || res.Warning != VersionWarningRecordedInvalidated {
			t.Fatalf("got %+v", res)
		}
	})

	t.Run("deprecated (offline) recorded version exits candidates and re-resolves", func(t *testing.T) {
		res := ResolveAgentVersion(AgentVersionResolveInput{
			Candidates:      baseCandidates,
			PlatformRange:   ">=2.1.300 <3.0.0",
			Channel:         "stable",
			UpgradePolicy:   TenantAgentUpgradeKeep,
			RecordedVersion: "2.1.340",
		})
		if res.Candidate.Version != "2.1.337" || !res.RecordedInvalid {
			t.Fatalf("got %+v", res)
		}
	})

	t.Run("tenant range narrows platform range and =x.y.z pins version", func(t *testing.T) {
		res := ResolveAgentVersion(AgentVersionResolveInput{
			Candidates:    baseCandidates,
			PlatformRange: ">=2.1.0 <3.0.0",
			TenantRange:   "=2.1.300",
			Channel:       "stable",
		})
		if res.Candidate.Version != "2.1.300" || res.Source != VersionSourceImage {
			t.Fatalf("got %+v", res)
		}
	})

	t.Run("empty intersection falls back to image CLI with warning", func(t *testing.T) {
		res := ResolveAgentVersion(AgentVersionResolveInput{
			Candidates:    baseCandidates,
			PlatformRange: ">=4.0.0",
			Channel:       "stable",
		})
		if res.Source != VersionSourceFallbackImage || res.Candidate.Version != "2.1.300" || res.Warning != VersionWarningNoCompatible {
			t.Fatalf("got %+v", res)
		}
	})

	t.Run("compatible_runtime and runtime agent_constraints filter candidates", func(t *testing.T) {
		cands := []AgentVersionCandidate{
			{ID: "v1", Version: "2.1.300", Status: AgentVersionPublished, Channel: "stable", CompatibleRuntime: ">=0.1.0"},
			{ID: "v2", Version: "2.1.350", Status: AgentVersionPublished, Channel: "stable", CompatibleRuntime: ">=0.2.0"},
		}
		res := ResolveAgentVersion(AgentVersionResolveInput{
			Candidates:        cands,
			RuntimeVersion:    "v0.1.16",
			RuntimeConstraint: "<2.1.340",
			Channel:           "stable",
		})
		if res.Candidate.Version != "2.1.300" {
			t.Fatalf("got %+v, want 2.1.300", res)
		}
	})
}

func TestNormalizePlatformPackages(t *testing.T) {
	integrity := "sha512-" + strings.Repeat("A", 86) + "=="
	out, err := NormalizeAgentPackagesForSource(AgentKindBuiltin, "@anthropic-ai/claude-code", "2.1.340", AgentPackages{
		NPM:       "@anthropic-ai/claude-code@2.1.340",
		Integrity: integrity,
		PlatformPackages: map[string][]PlatformNPMPackage{
			"linux-x64": {{NPM: "@anthropic-ai/claude-code-linux-x64@2.1.340", Integrity: integrity}},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(out.PlatformPackages["linux-x64"]) != 1 {
		t.Fatalf("expected platform package preserved: %+v", out)
	}
	if _, err := NormalizeAgentPackagesForSource(AgentKindBuiltin, "@anthropic-ai/claude-code", "2.1.340", AgentPackages{
		NPM:       "@anthropic-ai/claude-code@2.1.340",
		Integrity: integrity,
		PlatformPackages: map[string][]PlatformNPMPackage{
			"darwin-arm64": {{NPM: "@anthropic-ai/claude-code-darwin-arm64@2.1.340", Integrity: integrity}},
		},
	}); !errors.Is(err, ErrInvalidPlatformPackage) {
		t.Fatalf("expected ErrInvalidPlatformPackage, got %v", err)
	}
}

func TestResolveAgentBuildIdentity(t *testing.T) {
	chosen := AgentVersionCandidate{ID: "package", Version: "1.2.0+aaa", Status: AgentVersionPublished}
	for _, image := range []bool{false, true} {
		other := AgentVersionCandidate{ID: "other", Version: "1.2.0+bbb", Status: AgentVersionPublished, IsImage: image}
		for _, candidates := range [][]AgentVersionCandidate{{chosen, other}, {other, chosen}} {
			pinned := ResolveAgentVersion(AgentVersionResolveInput{Candidates: candidates, PinnedVersionID: chosen.ID})
			if pinned.Candidate.ID != chosen.ID {
				t.Errorf("pin changed build: %+v", pinned)
			}
			for _, version := range []string{chosen.Version, "1.2+aaa"} {
				in := AgentVersionResolveInput{Candidates: candidates, MemberVersion: version}
				if got := ResolveAgentVersion(in); got.Candidate.ID != chosen.ID {
					t.Errorf("member %s with image=%t chose %s", version, image, got.Candidate.Version)
				}
				in.MemberVersion, in.RecordedVersion, in.UpgradePolicy = "", version, TenantAgentUpgradeKeep
				if got := ResolveAgentVersion(in); !got.KeptRecorded || got.Candidate.ID != chosen.ID || got.UpgradeAvailable {
					t.Errorf("keep %s with image=%t: %+v", version, image, got)
				}
				in.RecordedVersion = "1.2.0+missing"
				if got := ResolveAgentVersion(in); !got.RecordedInvalid || got.KeptRecorded {
					t.Errorf("missing build treated as retained: %+v", got)
				}
			}
		}
	}
}

func TestResolveAgentVersionExactSpelling(t *testing.T) {
	short := AgentVersionCandidate{ID: "short", Version: "1.2", Status: AgentVersionPublished}
	full := AgentVersionCandidate{ID: "full", Version: "1.2.0", Status: AgentVersionPublished}
	for _, candidates := range [][]AgentVersionCandidate{{short, full}, {full, short}} {
		for _, c := range candidates {
			got := ResolveAgentVersion(AgentVersionResolveInput{Candidates: candidates, MemberVersion: c.Version})
			if got.Candidate.ID != c.ID {
				t.Errorf("selected %s, got %+v", c.Version, got)
			}
		}
	}
}

func TestResolveAgentVersionBlockedAlias(t *testing.T) {
	const version = "8.1.0+aaa"
	const alias = "8.1+aaa"
	const sibling = "8.1.0+bbb"
	candidates := []AgentVersionCandidate{
		{ID: "a", Version: version, Status: AgentVersionPublished},
		{ID: "b", Version: alias, Status: AgentVersionBlocked, Channel: "beta", CompatibleRuntime: ">=rt-9.0.0"},
		{Version: version, IsImage: true},
		{ID: "safe", Version: sibling, Status: AgentVersionPublished},
	}
	for range 2 {
		before := slices.Clone(candidates)
		for _, tc := range []struct{ name, member, pin, policy, platform, want string }{
			{"member", version, "", "", "", sibling},
			{"pin", "", "a", "", "", sibling},
			{"keep", "", "", TenantAgentUpgradeKeep, "", sibling},
			{"follow", "", "", TenantAgentUpgradeFollowLatest, "", sibling},
			{"empty intersection", "", "", "", "<1.0.0", ""},
			{"invalid range", "", "", "", "bad", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				res := ResolveAgentVersion(AgentVersionResolveInput{
					Candidates: candidates, MemberVersion: tc.member, PinnedVersionID: tc.pin,
					RecordedVersion: version, UpgradePolicy: tc.policy,
					PlatformRange: tc.platform, RuntimeVersion: "rt-1.0.0",
				})
				if res.Candidate.Version != tc.want || res.LatestVersion != tc.want || res.KeptRecorded || (tc.name == "keep" && !res.RecordedInvalid) {
					t.Fatalf("unexpected resolution %+v", res)
				}
			})
		}
		if !slices.Equal(before, candidates) {
			t.Fatal("mutated catalog")
		}
		slices.Reverse(candidates)
	}
}

func TestResolveAgentImageAlias(t *testing.T) {
	for _, tc := range []struct {
		name, version, image string
		same                 bool
	}{
		{"short_image", "8.1.0+aaa", "8.1+aaa", true},
		{"short_row", "8.1+aaa", "8.1.0+aaa", true},
		{"exact", "8.1.0+aaa", "8.1.0+aaa", true},
		{"plain", "8.1.0", "8.1", true},
		{"different_build", "8.1.0+aaa", "8.1+bbb", false},
		{"missing_build", "8.1.0+aaa", "8.1", false},
		{"case", "8.1.0+aaa", "8.1+AAA", false},
		{"patch", "8.1.0+aaa", "8.1.1+aaa", false},
		{"prerelease", "8.1.0+aaa", "8.1.0-rc.1+aaa", false},
		{"invalid", "8.1.0+aaa", "bad", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := AgentVersionCandidate{ID: "row", Version: tc.version, Status: AgentVersionPublished}
			image := AgentVersionCandidate{Version: tc.image, IsImage: true}
			high := AgentVersionCandidate{ID: "high", Version: "9.0.0", Status: AgentVersionPublished, HasPackages: true}
			for _, candidates := range [][]AgentVersionCandidate{{row, image, high}, {high, image, row}} {
				for _, in := range []AgentVersionResolveInput{
					{PinnedVersionID: row.ID}, {MemberVersion: row.Version}, {RecordedVersion: row.Version}, {PinnedVersionID: row.ID, MemberVersion: row.Version},
				} {
					in.Candidates = candidates
					got := ResolveAgentVersion(in)
					want, source := row, VersionSourceVersion
					if tc.same {
						want, source = image, VersionSourceImage
					}
					if got.Source != source || got.Candidate != want || got.KeptRecorded != (in.RecordedVersion != "") || got.UpgradeAvailable != (in.RecordedVersion != "") {
						t.Errorf("pin=%q member=%q recorded=%q got %+v, want %+v", in.PinnedVersionID, in.MemberVersion, in.RecordedVersion, got, want)
					}
				}
			}
		})
	}
}
