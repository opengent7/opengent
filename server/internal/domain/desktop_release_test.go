package domain

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestDesktopReleaseValidation(t *testing.T) {
	valid := func() DesktopRelease {
		return DesktopRelease{
			Version: "1.2.3", Channel: "stable", Platform: "mac", Arch: "arm64", SHA256: strings.Repeat("a", 64), StagingPercentage: 100,
			Files: []DesktopReleaseFile{{Name: "OpenGent-1.2.3-arm64.dmg", Size: 1024, SHA512: base64.StdEncoding.EncodeToString(make([]byte, 64))}},
		}
	}
	for _, tc := range []struct {
		name string
		edit func(*DesktopRelease)
		ok   bool
	}{
		{"valid", func(*DesktopRelease) {}, true},
		{"prerelease and metadata", func(r *DesktopRelease) { r.Version = "1.2.3-beta.2+build.1"; r.Channel = "beta" }, true},
		{"windows", func(r *DesktopRelease) { r.Platform = "win"; r.Arch = "x64" }, true},
		{"linux zero rollout", func(r *DesktopRelease) { r.Platform = "linux"; r.StagingPercentage = 0 }, true},
		{"uppercase hex", func(r *DesktopRelease) { r.SHA256 = strings.Repeat("A", 64) }, true},
		{"missing patch", func(r *DesktopRelease) { r.Version = "1.2" }, false},
		{"v prefix", func(r *DesktopRelease) { r.Version = "v1.2.3" }, false},
		{"leading zero", func(r *DesktopRelease) { r.Version = "01.2.3" }, false},
		{"leading prerelease zero", func(r *DesktopRelease) { r.Version = "1.2.3-beta.01" }, false},
		{"invalid version", func(r *DesktopRelease) { r.Version = "banana" }, false},
		{"channel", func(r *DesktopRelease) { r.Channel = "nightly" }, false},
		{"platform", func(r *DesktopRelease) { r.Platform = "darwin" }, false},
		{"arch empty", func(r *DesktopRelease) { r.Arch = "" }, false},
		{"arch path", func(r *DesktopRelease) { r.Arch = "../arm64" }, false},
		{"negative percentage", func(r *DesktopRelease) { r.StagingPercentage = -1 }, false},
		{"percentage over 100", func(r *DesktopRelease) { r.StagingPercentage = 101 }, false},
		{"hex length", func(r *DesktopRelease) { r.SHA256 = "aa" }, false},
		{"hex content", func(r *DesktopRelease) { r.SHA256 = strings.Repeat("g", 64) }, false},
		{"empty files", func(r *DesktopRelease) { r.Files = nil }, false},
		{"traversal", func(r *DesktopRelease) { r.Files[0].Name = "../installer.dmg" }, false},
		{"nested file", func(r *DesktopRelease) { r.Files[0].Name = "arm64/installer.dmg" }, false},
		{"hidden file", func(r *DesktopRelease) { r.Files[0].Name = ".secret" }, false},
		{"duplicate file", func(r *DesktopRelease) { r.Files = append(r.Files, r.Files[0]) }, false},
		{"zero size", func(r *DesktopRelease) { r.Files[0].Size = 0 }, false},
		{"negative size", func(r *DesktopRelease) { r.Files[0].Size = -1 }, false},
		{"digest format", func(r *DesktopRelease) { r.Files[0].SHA512 = "not-base64" }, false},
		{"digest length", func(r *DesktopRelease) { r.Files[0].SHA512 = base64.StdEncoding.EncodeToString(make([]byte, 32)) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := valid()
			tc.edit(&r)
			if err := r.Validate(); (err == nil) != tc.ok {
				t.Fatalf("Validate() = %v, want valid=%v", err, tc.ok)
			}
		})
	}
}

func TestDesktopChannelPolicyValidation(t *testing.T) {
	for _, tc := range []struct {
		recommended, minimum string
		ok                   bool
	}{
		{"", "", true},
		{"1.2.3", "", true},
		{"", "1.0.0", true},
		{"1.2.3", "1.2.3", true},
		{"1.10.0", "1.9.0", true},
		{"1.2.3", "1.2.3-beta.1", true},
		{"1.2.3-beta.10", "1.2.3-beta.2", true},
		{"1.2.3+build.1", "1.2.3+build.2", true},
		{"1.2.3", "2.0.0", false},
		{"1.2.3-beta.1", "1.2.3", false},
		{"v1.2.3", "", false},
		{"", "1.2", false},
		{"bad", "1.0.0", false},
	} {
		t.Run(tc.recommended+"/"+tc.minimum, func(t *testing.T) {
			err := (DesktopChannelPolicy{RecommendedVersion: tc.recommended, MinimumVersion: tc.minimum}).Validate()
			if (err == nil) != tc.ok {
				t.Fatalf("Validate() = %v, want valid=%v", err, tc.ok)
			}
		})
	}
}
