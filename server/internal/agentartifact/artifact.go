package agentartifact

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/objectstore"
)

const (
	ManifestName = "opengent-package.json"
	EntryLink    = "opengent-entry"
	Format       = 1
)

const (
	MaxArchiveBytes  int64 = 1 << 30
	MaxUnpackedBytes int64 = 4 << 30
	MaxFileBytes     int64 = 2 << 30
	MaxEntries             = 200_000
	maxManifestBytes       = 1 << 20
)

var Platforms = []string{"linux-x64", "linux-arm64"}

func ValidPlatform(p string) bool { return slices.Contains(Platforms, p) }

type Manifest struct {
	Format   int      `json:"format"`
	Agent    string   `json:"agent"`
	Version  string   `json:"version"`
	Platform string   `json:"platform"`
	Entry    string   `json:"entry"`
	Sources  []Source `json:"sources,omitempty"`
}

type Source struct {
	Dir       string `json:"dir"`
	Name      string `json:"name"`
	Version   string `json:"version"`
	Integrity string `json:"integrity,omitempty"`
}

var (
	keyPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	versionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)
	sha256Pattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func ValidSHA256(s string) bool { return sha256Pattern.MatchString(s) }

func (m Manifest) Validate() error {
	switch {
	case m.Format != Format:
		return fmt.Errorf("unsupported manifest format %d", m.Format)
	case !keyPattern.MatchString(m.Agent):
		return fmt.Errorf("invalid agent %q", m.Agent)
	case !versionPattern.MatchString(m.Version):
		return fmt.Errorf("invalid version %q", m.Version)
	case !ValidPlatform(m.Platform):
		return fmt.Errorf("invalid platform %q", m.Platform)
	case !RelativeInside(m.Entry) || m.Entry == ManifestName || m.Entry == EntryLink:
		return fmt.Errorf("invalid entry %q", m.Entry)
	}
	return nil
}

func (m Manifest) Expect(agent, version, platform string) error {
	if m.Agent != agent || m.Version != version || m.Platform != platform {
		return fmt.Errorf("manifest is for %s %s %s, want %s %s %s", m.Agent, m.Version, m.Platform, agent, version, platform)
	}
	return nil
}

func ParseManifest(b []byte) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("decode %s: %w", ManifestName, err)
	}
	return m, m.Validate()
}

func RelativeInside(p string) bool {
	if p == "" || len(p) > 1024 || path.IsAbs(p) || strings.ContainsAny(p, "\\\x00") {
		return false
	}
	clean := path.Clean(p)
	return clean == p && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../")
}

func ObjectKey(sha256 string) (string, error) {
	if !ValidSHA256(sha256) {
		return "", errors.New("invalid sha256")
	}
	return objectstore.PlatformScope().Key("agent-artifacts", "sha256", sha256+".tar.gz")
}

func ObjectPrefix() string {
	p, _ := objectstore.PlatformScope().Key("agent-artifacts", "sha256")
	return p
}

func SHA256FromObjectKey(key string) (string, bool) {
	sha, ok := strings.CutPrefix(key, ObjectPrefix()+"/")
	if !ok {
		return "", false
	}
	sha, ok = strings.CutSuffix(sha, ".tar.gz")
	if !ok || !ValidSHA256(sha) {
		return "", false
	}
	return sha, true
}

func EntryFromTemplate(tmpl, platform string) (string, error) {
	entry := strings.ReplaceAll(tmpl, "{platform}", platform)
	if !RelativeInside(entry) || !strings.HasPrefix(entry, "node_modules/") {
		return "", fmt.Errorf("invalid entry template %q", tmpl)
	}
	return entry, nil
}
