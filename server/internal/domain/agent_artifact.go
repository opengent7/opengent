package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// Agent 制品（Agent Package，PRD §9.3，plan-execution-runtime.md 6.1）的状态与来源。
const (
	// ArtifactPending 表示制品等待获取。
	ArtifactPending = "pending"
	// ArtifactFetching 表示制品正在获取，尚不可用于安装。
	ArtifactFetching = "fetching"
	// ArtifactReady 表示制品已就绪，可用于安装。
	ArtifactReady = "ready"
	// ArtifactFailed 表示制品获取失败。
	ArtifactFailed = "failed"

	// ArtifactSourceFetch 表示制品来自平台拉取。
	ArtifactSourceFetch = "fetch"
	// ArtifactSourceUpload 表示制品来自管理员上传。
	ArtifactSourceUpload = "upload"
)

// ArtifactMaxAttempts 是一次拉取请求的最大尝试次数，用完后制品置为 failed。
const ArtifactMaxAttempts = 3

// AgentSource 是 Agent 定义的包来源（agent_definitions.source）：npm 包名、安装脚本地址与制品入口模板。
type AgentSource struct {
	NPM string `json:"npm,omitempty"`
	URL string `json:"url,omitempty"`
	// Entry 是制品入口模板（{platform} 替换为平台名），为空时取 npm 主包 bin 中与 executable 同名的命令。
	Entry string `json:"entry,omitempty"`
}

// ParseAgentSource 解析 agent_definitions.source。
func ParseAgentSource(raw []byte) (AgentSource, error) {
	var s AgentSource
	if len(raw) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("decode agent source: %w", err)
	}
	return s, nil
}

// 制品规则错误。
var (
	// ErrArtifactsBuiltinOnly 表示 ACP Agent 应固定自己的包，不能使用内置 Agent 制品流程。
	ErrArtifactsBuiltinOnly = errors.New("artifacts are only for builtin agents; ACP agents pin their own packages")
	// ErrArtifactNoNPMSource 表示 Agent 没有 npm 来源，需要手动上传制品。
	ErrArtifactNoNPMSource = errors.New("this agent has no npm source; upload its package manually")
	// ErrArtifactVersionBlocked 表示被拉黑的版本不能再获取新制品。
	ErrArtifactVersionBlocked = errors.New("a blocked version cannot get new artifacts")
	// ErrInvalidArtifactPlatform 表示制品平台不是受支持的 Linux 架构。
	ErrInvalidArtifactPlatform = errors.New("platform must be linux-x64 or linux-arm64")
)

// CheckArtifactTarget 校验 Agent 版本能否拉取或上传制品：只针对内置 Agent，拉黑的版本不行（待确认第 252 项）。
// fetch 为 true 时还要求 Agent 有 npm 来源（只能手动上传的 Agent，例如 Cursor，返回 ErrArtifactNoNPMSource）。
func CheckArtifactTarget(kind, versionStatus string, src AgentSource, fetch bool) error {
	switch {
	case kind != AgentKindBuiltin:
		return ErrArtifactsBuiltinOnly
	case versionStatus == AgentVersionBlocked:
		return ErrArtifactVersionBlocked
	case fetch && src.NPM == "":
		return ErrArtifactNoNPMSource
	}
	return nil
}

// NormalizeArtifactPlatforms 校验并去重平台；为空时返回全部平台。
func NormalizeArtifactPlatforms(in []string) ([]string, error) {
	if len(in) == 0 {
		return slices.Clone(BinaryPlatforms), nil
	}
	out := make([]string, 0, len(in))
	for _, p := range in {
		if !slices.Contains(BinaryPlatforms, p) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidArtifactPlatform, p)
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// ArtifactFailureFinal 报告第 attempts 次尝试失败后是否不再重试。
func ArtifactFailureFinal(attempts int32) bool { return attempts >= ArtifactMaxAttempts }
