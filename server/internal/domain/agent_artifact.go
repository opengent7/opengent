package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

const (
	ArtifactPending  = "pending"
	ArtifactFetching = "fetching"
	ArtifactReady    = "ready"
	ArtifactFailed   = "failed"

	ArtifactSourceFetch  = "fetch"
	ArtifactSourceUpload = "upload"
)

const ArtifactMaxAttempts = 3

type AgentSource struct {
	NPM string `json:"npm,omitempty"`
	URL string `json:"url,omitempty"`
	// 入口模板（替换 {platform}）；为空时取 npm 主包 bin 中与 executable 同名的命令。
	Entry string `json:"entry,omitempty"`
}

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

var (
	ErrArtifactsBuiltinOnly    = errors.New("artifacts are only for builtin agents; ACP agents pin their own packages")
	ErrArtifactNoNPMSource     = errors.New("this agent has no npm source; upload its package manually")
	ErrArtifactVersionBlocked  = errors.New("a blocked version cannot get new artifacts")
	ErrInvalidArtifactPlatform = errors.New("platform must be linux-x64 or linux-arm64")
)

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

func ArtifactFailureFinal(attempts int32) bool { return attempts >= ArtifactMaxAttempts }
