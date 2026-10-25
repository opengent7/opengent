package domain

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
)

// Agent 版本状态（需求文档 §9.1）。
const (
	// AgentVersionDiscovered 表示已发现但尚未测试的 Agent 版本。
	AgentVersionDiscovered = "discovered"
	// AgentVersionTesting 表示 Agent 版本正在测试。
	AgentVersionTesting = "testing"
	// AgentVersionVerified 表示 Agent 版本已通过验证、尚未发布。
	AgentVersionVerified = "verified"
	// AgentVersionPublished 表示 Agent 版本已发布，可供选用。
	AgentVersionPublished = "published"
	// AgentVersionDeprecated 表示 Agent 版本已废弃。
	AgentVersionDeprecated = "deprecated"
	// AgentVersionBlocked 表示 Agent 版本已拉黑，不再允许使用。
	AgentVersionBlocked = "blocked"
)

// Runtime 版本状态（需求文档 §9.1）。
const (
	// RuntimeTesting 表示 Runtime 版本正在测试。
	RuntimeTesting = "testing"
	// RuntimePublished 表示 Runtime 版本已发布，可供选用。
	RuntimePublished = "published"
	// RuntimeDeprecated 表示 Runtime 版本已废弃。
	RuntimeDeprecated = "deprecated"
	// RuntimeBlocked 表示 Runtime 版本已拉黑。
	RuntimeBlocked = "blocked"
)

// 目录规则错误。
var (
	// ErrInvalidVersion 表示版本字符串的长度或字符集不合法。
	ErrInvalidVersion = errors.New("version must be 1-64 characters of letters, digits and . _ + -")
	// ErrInvalidImageRef 表示镜像引用未使用有效的 SHA-256 digest 固定版本。
	ErrInvalidImageRef = errors.New("image must be pinned by digest, e.g. registry/opengent/runtime@sha256:<64 hex>")
	// ErrInvalidChannel 表示版本渠道不是 stable 或 beta。
	ErrInvalidChannel = errors.New("channel must be stable or beta")
	// ErrInvalidVersionOperation 表示当前版本状态不允许请求的操作。
	ErrInvalidVersionOperation = errors.New("version status does not allow this operation")
	// ErrDefaultRuntimeBlocked 表示必须先更换默认 Runtime，才能废弃或拉黑原默认版本。
	ErrDefaultRuntimeBlocked = errors.New("the default runtime cannot be deprecated or blocked; set another default first")
	// ErrBlockReasonRequired 表示拉黑版本时未提供理由。
	ErrBlockReasonRequired = errors.New("a reason is required to block a version")
)

var (
	versionPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	imageRefPattern = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)
)

// ValidateVersion 校验版本号文本。
func ValidateVersion(v string) error {
	if !versionPattern.MatchString(v) {
		return ErrInvalidVersion
	}
	return nil
}

// ValidateImageRef 校验镜像引用固定了 digest（需求文档 §9.6"镜像必须固定 digest"）。
func ValidateImageRef(ref string) error {
	if !imageRefPattern.MatchString(ref) {
		return ErrInvalidImageRef
	}
	return nil
}

// NextAgentVersionStatus 返回 Agent 版本执行操作后的状态。
//   - verify：discovered / testing → verified（P0 由超级管理员手动标记，需求文档 §9.4）
//   - publish：verified / deprecated / published → published（已发布版本可切换通道）
//   - deprecate：published → deprecated
//   - block：除 blocked 外任意状态 → blocked（拉黑对所有租户强制生效，§9.5）
func NextAgentVersionStatus(current, op string) (string, error) {
	switch op {
	case "verify":
		if current == AgentVersionDiscovered || current == AgentVersionTesting {
			return AgentVersionVerified, nil
		}
	case "publish":
		if current == AgentVersionVerified || current == AgentVersionDeprecated || current == AgentVersionPublished {
			return AgentVersionPublished, nil
		}
	case "deprecate":
		if current == AgentVersionPublished {
			return AgentVersionDeprecated, nil
		}
	case "block":
		if current != AgentVersionBlocked {
			return AgentVersionBlocked, nil
		}
	}
	return "", ErrInvalidVersionOperation
}

// ValidateChannel 校验发布通道。
func ValidateChannel(ch string) error {
	if ch != "stable" && ch != "beta" {
		return ErrInvalidChannel
	}
	return nil
}

// NextRuntimeStatus 返回 Runtime 版本执行操作后的状态；默认版本不能被弃用或拉黑，避免新实例无版本可用。
func NextRuntimeStatus(current, op string, isDefault bool) (string, error) {
	switch op {
	case "publish":
		if current == RuntimeTesting || current == RuntimeDeprecated {
			return RuntimePublished, nil
		}
	case "deprecate", "block":
		if isDefault {
			return "", ErrDefaultRuntimeBlocked
		}
		if op == "deprecate" && current == RuntimePublished {
			return RuntimeDeprecated, nil
		}
		if op == "block" && current != RuntimeBlocked {
			return RuntimeBlocked, nil
		}
	}
	return "", ErrInvalidVersionOperation
}

// RuntimeFeatureTrustedIssuer 表示 Runtime 镜像中的 T3 接受平台签发的连接断言（需求文档 §7.3 受信签发方，R9）。
const RuntimeFeatureTrustedIssuer = "trusted_issuer"

// RuntimeFeatureMCPAssertion 表示 Runtime 镜像中的 T3 能把平台签发的 MCP 连接断言兑换为 mcp-client 会话（M6 M，D-073）。
const RuntimeFeatureMCPAssertion = "mcp_assertion"

// RuntimeFeatureIDECodeServer 表示 Runtime 镜像带有固定版本的 code-server，所有者可以在浏览器中打开 IDE（M6 C17）。
const RuntimeFeatureIDECodeServer = "ide:code-server"

// RuntimeSupportsIDE 判断 Runtime 版本是否声明了 code-server（未声明时 :open-ide 返回 INVALID_STATE / runtime_unsupported）。
func RuntimeSupportsIDE(features []string) bool {
	return slices.Contains(features, RuntimeFeatureIDECodeServer)
}

// ErrUnknownRuntimeFeature 表示未知的 Runtime 能力。
var ErrUnknownRuntimeFeature = errors.New("unknown runtime feature")

// NormalizeRuntimeFeatures 去重并校验 Runtime 能力；返回值不为 nil。
func NormalizeRuntimeFeatures(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	for _, f := range in {
		if f != RuntimeFeatureTrustedIssuer && f != RuntimeFeatureMCPAssertion && f != RuntimeFeatureIDECodeServer && f != RuntimeFeatureAgentPackages &&
			!slices.Contains(ACPRuntimeFeatures, f) {
			return nil, fmt.Errorf("%w %q", ErrUnknownRuntimeFeature, f)
		}
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out, nil
}
