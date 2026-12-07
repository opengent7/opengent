package runtimeagent

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/domain"
)

const DefaultAgentPackagesRoot = "/opt/opengent/agents"

type AgentPackage struct {
	Key     string `json:"key"`
	Version string `json:"version"`
}

type AgentPackageSkip struct {
	Key     string
	Version string
	Reason  string
}

const (
	AgentPackageReady   = "ready"
	AgentPackageMissing = "missing"
)

type AgentPackageStatus struct {
	Key     string `json:"key"`
	Version string `json:"version"`
	State   string `json:"state"`
	Error   string `json:"error,omitempty"`
}

var (
	agentPackageKeyPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	agentPackageVersionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)
)

func checkAgentPackages(root, platform string, want []AgentPackage) (map[string]string, []AgentPackageStatus) {
	if len(want) == 0 {
		return nil, nil
	}
	env := map[string]string{}
	out := make([]AgentPackageStatus, 0, len(want))
	for _, p := range want {
		st := AgentPackageStatus{Key: p.Key, Version: p.Version, State: AgentPackageReady}
		dir, err := checkAgentPackage(root, platform, p)
		if err != nil {
			st.State, st.Error = AgentPackageMissing, err.Error()
		} else {
			env[domain.AgentPackageEnvName(p.Key)] = dir
		}
		out = append(out, st)
	}
	return env, out
}

func checkAgentPackage(root, platform string, p AgentPackage) (string, error) {
	if !agentPackageKeyPattern.MatchString(p.Key) || !agentPackageVersionPattern.MatchString(p.Version) {
		return "", fmt.Errorf("invalid agent package %q %q", p.Key, p.Version)
	}
	dir := filepath.Join(root, p.Key, p.Version)
	b, err := os.ReadFile(filepath.Join(dir, agentartifact.ManifestName)) //nolint:gosec // 键与版本已校验，路径在挂载根目录下
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("the package is not mounted")
		}
		return "", fmt.Errorf("read manifest: %w", err)
	}
	m, err := agentartifact.ParseManifest(b)
	if err == nil {
		err = m.Expect(p.Key, p.Version, platform)
	}
	if err != nil {
		return "", err
	}
	st, err := os.Stat(filepath.Join(dir, agentartifact.EntryLink))
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o001 == 0 {
		return "", fmt.Errorf("the package entry is not an executable file")
	}
	return dir, nil
}
