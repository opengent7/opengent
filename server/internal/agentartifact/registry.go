package agentartifact

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
)

const maxDiscoverPerSync = 20

// PlatformNPM 记录某个可选原生依赖包及其经 npm registry 校验的 sha512 摘要。
type PlatformNPM struct {
	NPM       string
	Integrity string
}

// DiscoveredNPMVersion 表示从上游 npm registry 发现的单个合规版本。
type DiscoveredNPMVersion struct {
	Version          string
	NPM              string
	Integrity        string
	PublishedAt      *time.Time
	PlatformPackages map[string][]PlatformNPM
}

type npmDiscoveryVersion struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	Deprecated           json.RawMessage   `json:"deprecated"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	Dist                 struct {
		Integrity string `json:"integrity"`
	} `json:"dist"`
}

type npmDiscoveryPackument struct {
	DistTags map[string]string              `json:"dist-tags"`
	Time     map[string]string              `json:"time"`
	Versions map[string]npmDiscoveryVersion `json:"versions"`
}

func isNPMDeprecated(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" || s == "false" || s == `""` {
		return false
	}
	return true
}

func extractSHA512Token(integrity string) (string, bool) {
	if _, err := integritySHA512(integrity); err != nil {
		return "", false
	}
	for _, part := range strings.Fields(integrity) {
		if strings.HasPrefix(part, "sha512-") {
			if i := strings.IndexByte(part, '?'); i >= 0 {
				part = part[:i]
			}
			return part, true
		}
	}
	return "", false
}

// DiscoverVersions 从 npm registry 查询指定包的版本，按 platformRange 过滤非 deprecated、有 sha512 的合法 semver 版本；
// 跳过 existing 中的版本避免重复拉取子依赖；按 semver 倒序最多返回 maxDiscoverPerSync 个新版本，并解析 linux-x64 / linux-arm64
// 的 optionalDependencies 平台包 sha512 摘要（D-146 §6 / §7）。
func (b *NPMBuilder) DiscoverVersions(ctx context.Context, pkg, platformRange string, existing map[string]bool, needTimes bool) ([]DiscoveredNPMVersion, int, error) {
	pkg = strings.TrimSpace(pkg)
	if pkg == "" {
		return nil, 0, fmt.Errorf("npm package is empty")
	}
	var constraint *semver.Constraints
	platformRange = strings.TrimSpace(platformRange)
	if platformRange != "" {
		var err error
		if constraint, err = semver.NewConstraint(platformRange); err != nil {
			return nil, 0, fmt.Errorf("invalid platform range %q: %w", platformRange, err)
		}
	}
	if b.HTTP == nil {
		local := *b
		local.HTTP = b.client()
		defer local.HTTP.CloseIdleConnections()
		b = &local
	}
	u, err := b.registryURL(pkg)
	if err != nil {
		return nil, 0, err
	}
	var doc npmDiscoveryPackument
	// 需要上游发布时间计算冷却期时请求完整文档（npmjs 精简头不含 time 映射）；其余情况请求精简元数据。
	if err := b.getJSON(ctx, u, !needTimes, &doc); err != nil {
		return nil, 0, err
	}

	type candidate struct {
		ver  string
		sv   *semver.Version
		meta npmDiscoveryVersion
		sha  string
	}
	var matched []candidate
	skipped := 0
	for ver, meta := range doc.Versions {
		if len(ver) == 0 || ver[0] < '0' || ver[0] > '9' {
			skipped++
			continue
		}
		sv, err := semver.NewVersion(ver)
		if err != nil {
			skipped++
			continue
		}
		if isNPMDeprecated(meta.Deprecated) {
			skipped++
			continue
		}
		sha, ok := extractSHA512Token(meta.Dist.Integrity)
		if !ok {
			skipped++
			continue
		}
		if constraint != nil {
			if !constraint.Check(sv) {
				skipped++
				continue
			}
		} else if sv.Prerelease() != "" {
			skipped++
			continue
		}
		matched = append(matched, candidate{ver: ver, sv: sv, meta: meta, sha: sha})
	}

	slices.SortFunc(matched, func(a, b candidate) int {
		if c := b.sv.Compare(a.sv); c != 0 {
			return c
		}
		return strings.Compare(b.ver, a.ver)
	})

	out := make([]DiscoveredNPMVersion, 0, min(len(matched), maxDiscoverPerSync))
	for _, c := range matched {
		if existing[c.ver] {
			skipped++
			continue
		}
		if len(out) >= maxDiscoverPerSync {
			skipped++
			continue
		}
		var publishedAt *time.Time
		if rawTime := strings.TrimSpace(doc.Time[c.ver]); rawTime != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, rawTime); err == nil {
				t := parsed.UTC()
				publishedAt = &t
			}
		}
		platPkgs := b.resolvePlatformOptionalDeps(ctx, c.meta.OptionalDependencies)
		out = append(out, DiscoveredNPMVersion{
			Version:          c.ver,
			NPM:              pkg + "@" + c.ver,
			Integrity:        c.sha,
			PublishedAt:      publishedAt,
			PlatformPackages: platPkgs,
		})
	}
	return out, skipped, nil
}

func (b *NPMBuilder) resolvePlatformOptionalDeps(ctx context.Context, optDeps map[string]string) map[string][]PlatformNPM {
	if len(optDeps) == 0 {
		return nil
	}
	names := make([]string, 0, len(optDeps))
	for name := range optDeps {
		names = append(names, name)
	}
	sort.Strings(names)

	resolved := make([]npmVersion, 0, len(names))
	for _, name := range names {
		dep, err := b.resolve(ctx, name, optDeps[name])
		if err != nil {
			continue
		}
		resolved = append(resolved, dep)
	}
	if len(resolved) == 0 {
		return nil
	}

	out := map[string][]PlatformNPM{}
	for _, platform := range Platforms {
		for _, dep := range resolved {
			// 只记录显式声明了 os 或 cpu 的平台原生依赖，避免把跨平台可选 JS 包误绑到特定架构。
			if len(dep.OS) == 0 && len(dep.CPU) == 0 {
				continue
			}
			if !matchesPlatform(dep, platform) {
				continue
			}
			sha, ok := extractSHA512Token(dep.Dist.Integrity)
			if !ok {
				continue
			}
			out[platform] = append(out[platform], PlatformNPM{
				NPM:       dep.Name + "@" + dep.Version,
				Integrity: sha,
			})
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
