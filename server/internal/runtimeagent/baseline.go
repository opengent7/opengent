package runtimeagent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

type capabilityBaseline struct {
	Nonce                 string                 `json:"nonce"`
	RunEnvHash            map[string]string      `json:"run_env_hash"`
	BaseEnvHash           map[string]string      `json:"base_env_hash,omitempty"`
	RunHasLoopbackNoProxy bool                   `json:"run_has_loopback_no_proxy,omitempty"`
	PkgEnv                map[string]string      `json:"pkg_env,omitempty"`
	ModelSubstituted      bool                   `json:"model_substituted,omitempty"`
	CapEnvKeys            []string               `json:"cap_env_keys,omitempty"`
	ProtectedEnvKeys      []string               `json:"protected_env_keys,omitempty"`
	CodexProvider         *capsync.CodexProvider `json:"codex_provider,omitempty"`
	ApplyFinalize         bool                   `json:"apply_finalize,omitempty"`
}

var baselineRandReader = rand.Reader

func newBaselineNonce() (string, error) {
	var b [32]byte
	if _, err := io.ReadFull(baselineRandReader, b[:]); err != nil {
		return "", fmt.Errorf("generate capability baseline nonce: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func hashBaselineValue(nonce, key, value string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(nonce))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(key))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(value))
	return hex.EncodeToString(h.Sum(nil))
}

func buildCapabilityBaseline(
	runEnv, baseEnv, pkgEnv map[string]string,
	modelSubstituted bool,
	capEnvKeys map[string]struct{},
	protectedEnvKeys map[string]struct{},
	provider *capsync.CodexProvider,
	applyFinalize bool,
) (capabilityBaseline, error) {
	nonce, err := newBaselineNonce()
	if err != nil {
		return capabilityBaseline{}, err
	}
	return buildCapabilityBaselineWithNonce(nonce, runEnv, baseEnv, pkgEnv, modelSubstituted, capEnvKeys, protectedEnvKeys, provider, applyFinalize), nil
}

func sortedEnvKeys(keys map[string]struct{}) []string {
	if len(keys) == 0 {
		return nil
	}
	out := make([]string, 0, len(keys))
	for k := range keys {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func buildCapabilityBaselineWithNonce(
	nonce string,
	runEnv, baseEnv, pkgEnv map[string]string,
	modelSubstituted bool,
	capEnvKeys map[string]struct{},
	protectedEnvKeys map[string]struct{},
	provider *capsync.CodexProvider,
	applyFinalize bool,
) capabilityBaseline {
	b := capabilityBaseline{
		Nonce:                 nonce,
		RunEnvHash:            make(map[string]string, len(runEnv)),
		RunHasLoopbackNoProxy: hasNoProxyEntry(runEnv["NO_PROXY"], "127.0.0.1") && hasNoProxyEntry(runEnv["NO_PROXY"], "localhost"),
		ModelSubstituted:      modelSubstituted,
		CapEnvKeys:            sortedEnvKeys(capEnvKeys),
		ProtectedEnvKeys:      sortedEnvKeys(protectedEnvKeys),
		ApplyFinalize:         applyFinalize,
	}
	for k, v := range runEnv {
		b.RunEnvHash[k] = hashBaselineValue(nonce, k, v)
	}
	if len(baseEnv) > 0 {
		b.BaseEnvHash = make(map[string]string, len(baseEnv))
		for k, v := range baseEnv {
			b.BaseEnvHash[k] = hashBaselineValue(nonce, k, v)
		}
	}
	if len(pkgEnv) > 0 {
		b.PkgEnv = maps.Clone(pkgEnv)
	}
	if provider != nil {
		cp := *provider
		b.CodexProvider = &cp
	}
	return b
}

func (b capabilityBaseline) withModelSync(provider *capsync.CodexProvider, protectedEnvKeys map[string]struct{}) capabilityBaseline {
	out := b
	if provider != nil {
		cp := *provider
		out.CodexProvider = &cp
	} else {
		out.CodexProvider = nil
	}
	out.ProtectedEnvKeys = sortedEnvKeys(protectedEnvKeys)
	return out
}

func capabilityPlanAgainstBaseline(
	c *Capabilities,
	b *capabilityBaseline,
	mcpProxied bool,
	warn func(format string, args ...any),
) (capsync.Plan, map[string]string, map[string]struct{}) {
	need := map[string]string{}
	managed := map[string]struct{}{}
	set := func(name, value, owner string) bool {
		if !mcpProxied || name != MCPGatewayAuthEnv {
			if baseHash, inBase := b.BaseEnvHash[name]; inBase {
				if hashBaselineValue(b.Nonce, name, value) != baseHash {
					warn("%s: environment variable %s is already set to a different value; skipped", owner, name)
					return false
				}
				return true
			}
		}
		if cur, ok := need[name]; ok {
			if cur != value {
				warn("%s: environment variable %s is already set to a different value; skipped", owner, name)
				return false
			}
			return true
		}
		need[name] = value
		managed[name] = struct{}{}
		return true
	}
	protected := make(map[string]bool, len(b.ProtectedEnvKeys))
	for _, k := range b.ProtectedEnvKeys {
		protected[k] = true
	}
	plan := buildCapabilityPlan(c, set, protected, warn)
	if b.CodexProvider != nil {
		cp := *b.CodexProvider
		plan.CodexProvider = &cp
	}
	return plan, need, managed
}

func baselineNeedsRestart(b *capabilityBaseline, need map[string]string, newCapKeys map[string]struct{}, mcpProxied bool) bool {
	for k := range newCapKeys {
		curHash, ok := b.RunEnvHash[k]
		if !ok || curHash != hashBaselineValue(b.Nonce, k, need[k]) {
			return true
		}
	}
	capKeys := make(map[string]struct{}, len(b.CapEnvKeys))
	for _, k := range b.CapEnvKeys {
		capKeys[k] = struct{}{}
	}
	for k := range b.RunEnvHash {
		_, managed := capKeys[k]
		if _, inBase := b.BaseEnvHash[k]; inBase && !managed {
			continue
		}
		if !managed && !strings.HasPrefix(k, mcpHeaderEnvPrefix) && k != MCPGatewayAuthEnv {
			continue
		}
		if _, stillNeeded := newCapKeys[k]; !stillNeeded {
			return true
		}
	}
	if mcpProxied && !b.RunHasLoopbackNoProxy {
		return true
	}
	return false
}
