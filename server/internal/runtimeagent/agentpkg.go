package runtimeagent

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/domain"
)

// Agent 制品（PRD §9.7，plan-execution-runtime.md 6.1）：节点把制品只读挂载到 /opt/opengent/agents/{agent}/{version}，
// Runtime Agent 只负责核对清单与入口，并告诉包装脚本使用哪个目录（OPENGENT_AGENT_HOME_<KEY>）。核对失败或缺失时不设置
// 变量，包装脚本使用镜像中的 CLI，实例照常启动。

// DefaultAgentPackagesRoot 是制品的挂载根目录。
const DefaultAgentPackagesRoot = "/opt/opengent/agents"

// AgentPackage 是期望的一个 Agent 制品（ConfigRequest.agent_packages）。
type AgentPackage struct {
	Key     string `json:"key"`
	Version string `json:"version"`
}

// AgentPackageSkip 是没有改用制品的 Agent 与原因（domain.AgentPackage*，只在控制面内使用）。
type AgentPackageSkip struct {
	Key     string
	Version string
	Reason  string
}

// Agent 制品在实例内的状态。
const (
	// AgentPackageReady：制品已挂载且清单与入口核对通过，包装脚本使用它。
	AgentPackageReady = "ready"
	// AgentPackageMissing：制品没有挂载或核对失败，包装脚本使用镜像中的 CLI。
	AgentPackageMissing = "missing"
)

// AgentPackageStatus 是一个期望的制品的核对结果。Error 只含简短原因。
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

// checkAgentPackages 核对期望的制品，返回要加入 T3 进程环境的变量与每个制品的状态。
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
