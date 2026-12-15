package domain

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
)

const (
	AgentVersionDiscovered = "discovered"
	AgentVersionTesting    = "testing"
	AgentVersionVerified   = "verified"
	AgentVersionPublished  = "published"
	AgentVersionDeprecated = "deprecated"
	AgentVersionBlocked    = "blocked"
)

const (
	RuntimeTesting    = "testing"
	RuntimePublished  = "published"
	RuntimeDeprecated = "deprecated"
	RuntimeBlocked    = "blocked"
)

var (
	ErrInvalidVersion          = errors.New("version must be 1-64 characters of letters, digits and . _ + -")
	ErrInvalidImageRef         = errors.New("image must be pinned by digest, e.g. registry/opengent/runtime@sha256:<64 hex>")
	ErrInvalidChannel          = errors.New("channel must be stable or beta")
	ErrInvalidVersionOperation = errors.New("version status does not allow this operation")
	ErrDefaultRuntimeBlocked   = errors.New("the default runtime cannot be deprecated or blocked; set another default first")
	ErrBlockReasonRequired     = errors.New("a reason is required to block a version")
)

var (
	versionPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	imageRefPattern = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)
)

func ValidateVersion(v string) error {
	if !versionPattern.MatchString(v) {
		return ErrInvalidVersion
	}
	return nil
}

func ValidateImageRef(ref string) error {
	if !imageRefPattern.MatchString(ref) {
		return ErrInvalidImageRef
	}
	return nil
}

// 允许 published 再次 publish 以切换发布通道。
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

func ValidateChannel(ch string) error {
	if ch != "stable" && ch != "beta" {
		return ErrInvalidChannel
	}
	return nil
}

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

const RuntimeFeatureTrustedIssuer = "trusted_issuer"

const RuntimeFeatureMCPAssertion = "mcp_assertion"

const RuntimeFeatureIDECodeServer = "ide:code-server"

const RuntimeFeatureManagedPolicy = "managed_policy"

const RuntimeFeatureRunVerify = "run_verify"

const RuntimeFeatureHermeticEgress = "hermetic_egress"

const RuntimeFeaturePrePRGate = "pre_pr_gate"

const RuntimeFeatureProviderHotReload = "provider_hot_reload"

func RuntimeSupportsIDE(features []string) bool {
	return slices.Contains(features, RuntimeFeatureIDECodeServer)
}

func RuntimeSupportsManagedPolicy(features []string) bool {
	return slices.Contains(features, RuntimeFeatureManagedPolicy)
}

func RuntimeSupportsRunVerify(features []string) bool {
	return slices.Contains(features, RuntimeFeatureRunVerify)
}

func RuntimeSupportsHermeticEgress(features []string) bool {
	return slices.Contains(features, RuntimeFeatureHermeticEgress)
}

func RuntimeSupportsPrePRGate(features []string) bool {
	return slices.Contains(features, RuntimeFeaturePrePRGate)
}

func RuntimeSupportsProviderHotReload(features []string) bool {
	return slices.Contains(features, RuntimeFeatureProviderHotReload)
}

var ErrUnknownRuntimeFeature = errors.New("unknown runtime feature")

func NormalizeRuntimeFeatures(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	for _, f := range in {
		if f != RuntimeFeatureTrustedIssuer && f != RuntimeFeatureMCPAssertion && f != RuntimeFeatureIDECodeServer &&
			f != RuntimeFeatureAgentPackages && f != RuntimeFeatureManagedPolicy &&
			f != RuntimeFeatureRunVerify && f != RuntimeFeatureHermeticEgress && f != RuntimeFeaturePrePRGate &&
			f != RuntimeFeatureProviderHotReload &&
			!slices.Contains(ACPRuntimeFeatures, f) {
			return nil, fmt.Errorf("%w %q", ErrUnknownRuntimeFeature, f)
		}
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out, nil
}
