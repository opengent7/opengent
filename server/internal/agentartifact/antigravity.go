package agentartifact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
)

const (
	ManifestSourceAntigravity      = "antigravity"
	DefaultAntigravityManifestBase = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests"
	antigravityPublicURLPrefix     = "https://storage.googleapis.com/antigravity-public/antigravity-cli/"
	antigravityLinuxCommand        = "antigravity"
	maxAntigravityManifestBytes    = 1 << 20
)

// DiscoveredBinaryPackage 表示从官方二进制发布清单解析出的单平台下载包与摘要。
type DiscoveredBinaryPackage struct {
	URL     string
	SHA256  string
	SHA512  string
	Command string
}

// DiscoveredBinaryVersion 表示从官方二进制发布清单发现的单个合规版本。
type DiscoveredBinaryVersion struct {
	Version     string
	Binary      map[string]DiscoveredBinaryPackage
	PublishedAt *time.Time
}

// AntigravityManifestDiscoverer 从 Antigravity CLI 官方（或镜像）发布清单发现双架构版本与 sha512 摘要。
type AntigravityManifestDiscoverer struct {
	ManifestBase string
	HTTP         *http.Client
}

type antigravityPlatformSpec struct {
	platform     string
	manifestFile string
	folder       string
	file         string
}

var antigravityPlatforms = []antigravityPlatformSpec{
	{platform: "linux-x64", manifestFile: "linux_amd64.json", folder: "linux-x64", file: "cli_linux_x64.tar.gz"},
	{platform: "linux-arm64", manifestFile: "linux_arm64.json", folder: "linux-arm", file: "cli_linux_arm64.tar.gz"},
}

var (
	antigravityVersionRE   = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	antigravitySHA512RE    = regexp.MustCompile(`^[a-fA-F0-9]{128}$`)
	antigravityBuildRestRE = regexp.MustCompile(`^\d+/`)
)

type antigravityManifestDoc struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA512  string `json:"sha512"`
}

// 保留错误链但隐藏可能含签名或镜像地址细节的请求 URL。
type antigravityRequestError struct{ cause error }

func (e *antigravityRequestError) Error() string { return "antigravity manifest request failed" }

func (e *antigravityRequestError) Unwrap() error { return e.cause }

func (d *AntigravityManifestDiscoverer) client() *http.Client {
	if d.HTTP != nil {
		return d.HTTP
	}
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			TLSHandshakeTimeout: 15 * time.Second,
		},
	}
}

func (d *AntigravityManifestDiscoverer) baseURL() (base string, customHost string, err error) {
	raw := strings.TrimSpace(d.ManifestBase)
	custom := raw != ""
	if !custom {
		raw = DefaultAntigravityManifestBase
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return "", "", errors.New("invalid antigravity manifest base url")
	}
	cleaned := strings.TrimSuffix(u.String(), "/")
	if custom {
		customHost = u.Host
	}
	return cleaned, customHost, nil
}

// DiscoverManifestVersions 查询指定官方二进制清单的最新双架构版本，并在满足 platformRange 且不在 existing 时返回待登记版本。
func (d *AntigravityManifestDiscoverer) DiscoverManifestVersions(
	ctx context.Context,
	manifestKey, platformRange string,
	existing map[string]bool,
) ([]DiscoveredBinaryVersion, int, error) {
	if strings.TrimSpace(manifestKey) != ManifestSourceAntigravity {
		return nil, 0, fmt.Errorf("unsupported binary manifest source %q", manifestKey)
	}
	var constraint *semver.Constraints
	platformRange = strings.TrimSpace(platformRange)
	if platformRange != "" {
		var err error
		if constraint, err = semver.NewConstraint(platformRange); err != nil {
			return nil, 0, fmt.Errorf("invalid platform range %q: %w", platformRange, err)
		}
	}
	base, customHost, err := d.baseURL()
	if err != nil {
		return nil, 0, err
	}
	if d.HTTP == nil {
		local := *d
		local.HTTP = d.client()
		defer local.HTTP.CloseIdleConnections()
		d = &local
	}

	version := ""
	binaryPkgs := make(map[string]DiscoveredBinaryPackage, len(antigravityPlatforms))
	for _, spec := range antigravityPlatforms {
		doc, err := d.fetchPlatformManifest(ctx, base+"/"+spec.manifestFile, spec, customHost)
		if err != nil {
			return nil, 0, err
		}
		if version == "" {
			version = doc.Version
		} else if version != doc.Version {
			// 双架构尚在滚动发布中版本不一致时跳过本轮，避免登记缺架构的不完整版本。
			return nil, 1, nil
		}
		binaryPkgs[spec.platform] = DiscoveredBinaryPackage{
			URL:     doc.URL,
			SHA512:  doc.SHA512,
			Command: antigravityLinuxCommand,
		}
	}

	sv, err := semver.NewVersion(version)
	if err != nil {
		return nil, 1, nil
	}
	if constraint != nil && !constraint.Check(sv) {
		return nil, 1, nil
	}
	if existing[version] {
		return nil, 1, nil
	}
	return []DiscoveredBinaryVersion{{
		Version: version,
		Binary:  binaryPkgs,
	}}, 0, nil
}

func (d *AntigravityManifestDiscoverer) fetchPlatformManifest(
	ctx context.Context,
	manifestURL string,
	spec antigravityPlatformSpec,
	customHost string,
) (antigravityManifestDoc, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return antigravityManifestDoc{}, fmt.Errorf("create manifest request: %w", &antigravityRequestError{cause: err})
	}
	resp, err := d.client().Do(req)
	if err != nil {
		return antigravityManifestDoc{}, fmt.Errorf("fetch %s: %w", spec.manifestFile, &antigravityRequestError{cause: err})
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return antigravityManifestDoc{}, fmt.Errorf("antigravity manifest %s: HTTP %d", spec.manifestFile, resp.StatusCode)
	}
	var doc antigravityManifestDoc
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAntigravityManifestBytes)).Decode(&doc); err != nil {
		return antigravityManifestDoc{}, fmt.Errorf("decode %s: %w", spec.manifestFile, err)
	}
	return validateAntigravityManifest(doc, spec, customHost)
}

func validateAntigravityManifest(doc antigravityManifestDoc, spec antigravityPlatformSpec, customHost string) (antigravityManifestDoc, error) {
	doc.Version = strings.TrimSpace(doc.Version)
	doc.URL = strings.TrimSpace(doc.URL)
	doc.SHA512 = strings.ToLower(strings.TrimSpace(doc.SHA512))
	if !antigravityVersionRE.MatchString(doc.Version) {
		return antigravityManifestDoc{}, fmt.Errorf("antigravity manifest %s: invalid version %q", spec.manifestFile, doc.Version)
	}
	if !antigravitySHA512RE.MatchString(doc.SHA512) {
		return antigravityManifestDoc{}, fmt.Errorf("antigravity manifest %s: invalid sha512", spec.manifestFile)
	}
	if !validAntigravityAssetURL(doc.URL, doc.Version, spec, customHost) {
		return antigravityManifestDoc{}, fmt.Errorf("antigravity manifest %s: unexpected download url", spec.manifestFile)
	}
	return doc, nil
}

func validAntigravityAssetURL(rawURL, version string, spec antigravityPlatformSpec, customHost string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return false
	}
	prefix := antigravityPublicURLPrefix + version + "-"
	if rest, ok := strings.CutPrefix(rawURL, prefix); ok {
		if !antigravityBuildRestRE.MatchString(rest) {
			return false
		}
		_, tail, hasSlash := strings.Cut(rest, "/")
		return hasSlash && tail == spec.folder+"/"+spec.file
	}
	if customHost != "" && strings.EqualFold(u.Host, customHost) {
		return strings.HasSuffix(u.Path, "/"+spec.file)
	}
	return false
}
