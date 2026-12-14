package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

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

	for _, good := range []string{"", ">=2.1.300 <3.0.0", "~2.1", "^1.0.0", "=2.1.320", ">=2.1.0 !=2.1.337", ">=2.2.0-0"} {
		if err := ValidateVersionRange(good); err != nil {
			t.Errorf("ValidateVersionRange(%q) unexpected error: %v", good, err)
		}
	}
	for _, bad := range []string{"newest", ">=abc", strings.Repeat(">=1.0.0 ", 20)} {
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
	// Explicit cooldown_hours: 0 must be preserved (not overwritten with 48).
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
		{ver: "2.1.300", at: t0.Add(3 * time.Hour)}, // added AFTER 2.1.337!
		{ver: "nightly", at: t0.Add(4 * time.Hour)}, // legacy non-semver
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

	t.Run("follow_latest always upgrades to max semver", func(t *testing.T) {
		res := ResolveAgentVersion(AgentVersionResolveInput{
			Candidates:      baseCandidates,
			PlatformRange:   ">=2.1.300 <3.0.0",
			Channel:         "stable",
			UpgradePolicy:   TenantAgentUpgradeFollowLatest,
			RecordedVersion: "2.1.300",
		})
		if res.Candidate.Version != "2.1.337" || res.KeptRecorded || res.UpgradeAvailable {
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
