package domain

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"github.com/Masterminds/semver/v3"
)

var desktopFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

type DesktopReleaseFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA512 string `json:"sha512"`
}

type DesktopRelease struct {
	Version           string
	Channel           string
	Platform          string
	Arch              string
	Files             []DesktopReleaseFile
	SHA256            string
	StagingPercentage int
}

func ValidateDesktopChannel(channel string) error {
	if channel != "stable" && channel != "beta" {
		return fmt.Errorf("channel must be stable or beta")
	}
	return nil
}

func (r DesktopRelease) Validate() error {
	if _, err := semver.StrictNewVersion(r.Version); err != nil {
		return fmt.Errorf("version: %w", err)
	}
	if err := ValidateDesktopChannel(r.Channel); err != nil {
		return err
	}
	if r.Platform != "mac" && r.Platform != "win" && r.Platform != "linux" {
		return fmt.Errorf("platform must be mac, win or linux")
	}
	if !desktopFileName.MatchString(r.Arch) {
		return fmt.Errorf("arch is required and must be a single identifier")
	}
	if r.StagingPercentage < 0 || r.StagingPercentage > 100 {
		return fmt.Errorf("staging_percentage must be between 0 and 100")
	}
	digest, err := hex.DecodeString(r.SHA256)
	if err != nil || len(digest) != 32 {
		return fmt.Errorf("sha256 must be 64 hexadecimal characters")
	}
	if len(r.Files) == 0 {
		return fmt.Errorf("files must not be empty")
	}
	seen := make(map[string]bool, len(r.Files))
	for _, f := range r.Files {
		if !desktopFileName.MatchString(f.Name) || seen[f.Name] || f.Size <= 0 {
			return fmt.Errorf("files must have unique safe names and positive sizes")
		}
		seen[f.Name] = true
		digest, err := base64.StdEncoding.Strict().DecodeString(f.SHA512)
		if err != nil || len(digest) != 64 {
			return fmt.Errorf("file sha512 must be a Base64 encoded SHA-512 digest")
		}
	}
	return nil
}

type DesktopChannelPolicy struct {
	RecommendedVersion string
	MinimumVersion     string
}

func (p DesktopChannelPolicy) Validate() error {
	var recommended, minimum *semver.Version
	var err error
	if p.RecommendedVersion != "" {
		recommended, err = semver.StrictNewVersion(p.RecommendedVersion)
		if err != nil {
			return fmt.Errorf("recommended_version: %w", err)
		}
	}
	if p.MinimumVersion != "" {
		minimum, err = semver.StrictNewVersion(p.MinimumVersion)
		if err != nil {
			return fmt.Errorf("minimum_version: %w", err)
		}
	}
	if minimum != nil && recommended != nil && minimum.GreaterThan(recommended) {
		return fmt.Errorf("minimum_version must not exceed recommended_version")
	}
	return nil
}

func ClientVersionMeetsMinimum(clientVersion, minClientVersion string) (bool, error) {
	client := strings.TrimSpace(clientVersion)
	minimum := strings.TrimSpace(minClientVersion)
	if client == "" || minimum == "" {
		return true, nil
	}
	minSV, err := versionOf(minimum)
	if err != nil {
		return true, nil
	}
	clientSV, err := versionOf(client)
	if err != nil {
		return false, fmt.Errorf("%w: %q", ErrInvalidVersion, client)
	}
	return !clientSV.LessThan(minSV), nil
}
