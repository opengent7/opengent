package agentartifact

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"
)

const maxDiscoverPerSync = 20

type PlatformNPM struct {
	NPM       string
	Integrity string
}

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
	for _, part := range strings.Fields(integrity) {
		if _, err := integritySHA512(part); err != nil {
			continue
		}
		if i := strings.IndexByte(part, '?'); i >= 0 {
			part = part[:i]
		}
		return part, true
	}
	return "", false
}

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
	// external: npmjs abbreviated metadata omits the publish time map, so cooldown checks require the full document.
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

	selected := make([]candidate, 0, min(len(matched), maxDiscoverPerSync))
	for _, c := range matched {
		if existing[c.ver] {
			skipped++
			continue
		}
		if len(selected) >= maxDiscoverPerSync {
			skipped++
			continue
		}
		selected = append(selected, c)
	}

	type optDepTask struct {
		verIdx int
		depIdx int
		name   string
		spec   string
	}
	type resolvedSlot struct {
		dep npmVersion
		ok  bool
	}

	perVersionDeps := make([][]resolvedSlot, len(selected))
	var tasks []optDepTask
	for verIdx, c := range selected {
		if len(c.meta.OptionalDependencies) == 0 {
			continue
		}
		names := make([]string, 0, len(c.meta.OptionalDependencies))
		for name := range c.meta.OptionalDependencies {
			names = append(names, name)
		}
		sort.Strings(names)
		perVersionDeps[verIdx] = make([]resolvedSlot, len(names))
		for depIdx, name := range names {
			tasks = append(tasks, optDepTask{
				verIdx: verIdx,
				depIdx: depIdx,
				name:   name,
				spec:   c.meta.OptionalDependencies[name],
			})
		}
	}

	if len(tasks) > 0 {
		cache := newNPMResolveCache()
		workers := min(len(tasks), maxNPMBuildConcurrency)
		if workers == 1 {
			t := tasks[0]
			if dep, err := b.resolveWithCache(ctx, ctx, cache, t.name, t.spec); err == nil {
				perVersionDeps[t.verIdx][t.depIdx] = resolvedSlot{dep: dep, ok: true}
			}
		} else {
			jobs := make(chan optDepTask, len(tasks))
			for _, t := range tasks {
				jobs <- t
			}
			close(jobs)
			var wg sync.WaitGroup
			wg.Add(workers)
			for range workers {
				go func() {
					defer wg.Done()
					for t := range jobs {
						if ctx.Err() != nil {
							continue
						}
						if dep, err := b.resolveWithCache(ctx, ctx, cache, t.name, t.spec); err == nil {
							perVersionDeps[t.verIdx][t.depIdx] = resolvedSlot{dep: dep, ok: true}
						}
					}
				}()
			}
			wg.Wait()
		}
	}

	out := make([]DiscoveredNPMVersion, len(selected))
	for verIdx, c := range selected {
		var publishedAt *time.Time
		if rawTime := strings.TrimSpace(doc.Time[c.ver]); rawTime != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, rawTime); err == nil {
				t := parsed.UTC()
				publishedAt = &t
			}
		}
		var resolved []npmVersion
		for _, slot := range perVersionDeps[verIdx] {
			if slot.ok {
				resolved = append(resolved, slot.dep)
			}
		}
		out[verIdx] = DiscoveredNPMVersion{
			Version:          c.ver,
			NPM:              pkg + "@" + c.ver,
			Integrity:        c.sha,
			PublishedAt:      publishedAt,
			PlatformPackages: platformPackagesFromResolved(resolved),
		}
	}
	return out, skipped, nil
}

func platformPackagesFromResolved(resolved []npmVersion) map[string][]PlatformNPM {
	if len(resolved) == 0 {
		return nil
	}
	out := map[string][]PlatformNPM{}
	for _, platform := range Platforms {
		for _, dep := range resolved {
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
