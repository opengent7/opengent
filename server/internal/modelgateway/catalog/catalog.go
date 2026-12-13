package catalog

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/litellm"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/replay"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

//go:embed compatibility/*.json
var compatibilityFiles embed.FS

var ErrDigestMismatch = errors.New("model gateway plugin manifest digest mismatch")

var ErrInvalidCatalog = errors.New("invalid model gateway plugin catalog")

type Source struct {
	Upstream string `json:"upstream"`
	Fork     string `json:"fork,omitempty"`
	Commit   string `json:"commit,omitempty"`
	License  string `json:"license"`
}

type LockedVersion struct {
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
	Image   string `json:"image,omitempty"`
}

type KnownIssue struct {
	Code    string `json:"code"`
	Summary string `json:"summary"`
}

type Compatibility struct {
	PluginKey      string          `json:"plugin_key"`
	Source         Source          `json:"source"`
	LockedVersions []LockedVersion `json:"locked_versions"`
	// 有效能力 = manifest 声明 ∩ 本列表 ∩ 租户配置。
	VerifiedCapabilities []string     `json:"verified_capabilities"`
	KnownIssues          []KnownIssue `json:"known_issues"`
	VerifiedAt           string       `json:"verified_at"`
}

const (
	MismatchFail = "fail"
	// 仅停用摘要不一致插件，兼容性记录缺失或矛盾仍拒绝启动。
	MismatchDisablePlugin = "disable_plugin"
)

const (
	IntegrityVerified       = "verified"
	IntegrityDigestMismatch = "digest_mismatch"
)

type Entry struct {
	Manifest      modelgateway.Manifest
	Compatibility Compatibility
	Integrity     string
	BuiltDigest   string
}

func (e Entry) Verified() bool { return e.Integrity == IntegrityVerified }

func IntegrityFailures(es []Entry) []string {
	var out []string
	for _, e := range es {
		if !e.Verified() {
			out = append(out, e.Manifest.PluginKey)
		}
	}
	return out
}

func ValidMismatchPolicy(v string) bool { return v == MismatchFail || v == MismatchDisablePlugin }

func (e Entry) Declared() []string {
	out := slices.Clone(e.Manifest.Capabilities)
	for _, c := range e.Manifest.OptionalCapabilities {
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

type Options struct {
	Clock          clock.Clock
	Logger         *slog.Logger
	DigestMismatch string
	// 须由 Gateway 注入 egress.NewGuardedClient；nil 时退回不跟随重定向的默认客户端。
	Client *http.Client
	// 0 表示锁定至重启，且不计入 manifest 摘要。
	ManagementLockoutCooldown time.Duration
	// 可选：Magpie / OpenCode v1 供应商插件运行时，注入到 native 插件。
	MagpieHost native.MagpiePluginRunner
	// 可选：D-144 Gate B 确定性 Replay 插件会话存储与合成夹具。
	ReplaySessions replay.SessionStore
	ReplayFixtures []replay.Fixture
}

func plugins(opt Options) []modelgateway.Plugin {
	logger := opt.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	log := func(key string) *slog.Logger { return logger.With("component", "model-gateway", "plugin", key) }
	conn := func(key string) connector.Options {
		return connector.Options{Client: opt.Client, Clock: opt.Clock, Logger: log(key), AuthFailureCooldown: opt.ManagementLockoutCooldown}
	}
	return []modelgateway.Plugin{
		cliproxyapi.New(conn(cliproxyapi.PluginKey)),
		litellm.New(conn(litellm.PluginKey)),
		newapi.New(conn(newapi.PluginKey)),
		native.New(native.Options{Client: opt.Client, Clock: opt.Clock, Logger: log(native.PluginKey), MagpieHost: opt.MagpieHost}),
		replay.New(replay.Options{Clock: opt.Clock, Sessions: opt.ReplaySessions, Fixtures: opt.ReplayFixtures}),
		sub2api.New(conn(sub2api.PluginKey)),
	}
}

func New(opt Options) (map[string]modelgateway.Plugin, error) {
	return register(plugins(opt), builtDigests, opt.DigestMismatch)
}

func register(ps []modelgateway.Plugin, digests map[string]string, policy string) (map[string]modelgateway.Plugin, error) {
	es, err := verify(ps, digests, policy)
	if err != nil {
		return nil, err
	}
	failed := IntegrityFailures(es)
	out := make(map[string]modelgateway.Plugin, len(ps))
	for _, p := range ps {
		if key := p.Manifest().PluginKey; !slices.Contains(failed, key) {
			out[key] = p
		}
	}
	return out, nil
}

func Load() ([]Entry, error) {
	return LoadWithPolicy(MismatchFail)
}

func LoadWithPolicy(policy string) ([]Entry, error) {
	return verify(plugins(Options{}), builtDigests, policy)
}

// 跳过构建期摘要校验，仅供 mgdigest 生成 digests_gen.go。
func Unverified() ([]Entry, error) {
	return entries(plugins(Options{}))
}

func verify(ps []modelgateway.Plugin, digests map[string]string, policy string) ([]Entry, error) {
	es, err := entries(ps)
	if err != nil {
		return nil, err
	}
	disable := policy == MismatchDisablePlugin
	for i, e := range es {
		want, ok := digests[e.Manifest.PluginKey]
		if !ok || want != e.Manifest.SHA256 {
			if !disable {
				return nil, fmt.Errorf("%w: %s has %s, built with %q; run make gen", ErrDigestMismatch, e.Manifest.PluginKey, e.Manifest.SHA256, want)
			}
			es[i].Integrity, es[i].BuiltDigest = IntegrityDigestMismatch, want
		}
	}
	// Unregistered digest entry is fatal unless disabling per-plugin.
	if len(digests) != len(es) && !disable {
		return nil, fmt.Errorf("%w: %d digests for %d plugins; run make gen", ErrDigestMismatch, len(digests), len(es))
	}
	return es, nil
}

func entries(ps []modelgateway.Plugin) ([]Entry, error) {
	out := make([]Entry, 0, len(ps))
	for _, p := range ps {
		m := p.Manifest()
		if m.ContractVersion != modelgateway.ContractVersion {
			return nil, fmt.Errorf("%w: %s declares contract %q", ErrInvalidCatalog, m.PluginKey, m.ContractVersion)
		}
		if m.BackendCompatibilityRef == "" || path.Dir(m.BackendCompatibilityRef) != "compatibility" {
			return nil, fmt.Errorf("%w: %s has no compatibility record", ErrInvalidCatalog, m.PluginKey)
		}
		raw, err := compatibilityFiles.ReadFile(m.BackendCompatibilityRef)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrInvalidCatalog, m.PluginKey, err)
		}
		var c Compatibility
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			return nil, fmt.Errorf("%w: %s: decode %s: %w", ErrInvalidCatalog, m.PluginKey, m.BackendCompatibilityRef, err)
		}
		e := Entry{Manifest: m, Compatibility: c, Integrity: IntegrityVerified}
		if err := consistent(e); err != nil {
			return nil, err
		}
		if e.Manifest.SHA256, err = Digest(m, raw); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b Entry) int {
		switch {
		case a.Manifest.PluginKey < b.Manifest.PluginKey:
			return -1
		case a.Manifest.PluginKey > b.Manifest.PluginKey:
			return 1
		}
		return 0
	})
	for i := 1; i < len(out); i++ {
		if out[i].Manifest.PluginKey == out[i-1].Manifest.PluginKey {
			return nil, fmt.Errorf("%w: duplicate plugin %s", ErrInvalidCatalog, out[i].Manifest.PluginKey)
		}
	}
	return out, nil
}

func consistent(e Entry) error {
	m, c := e.Manifest, e.Compatibility
	if c.PluginKey != m.PluginKey {
		return fmt.Errorf("%w: compatibility record %s names %q", ErrInvalidCatalog, m.BackendCompatibilityRef, c.PluginKey)
	}
	locked := make([]string, 0, len(c.LockedVersions))
	for _, v := range c.LockedVersions {
		locked = append(locked, v.Version)
	}
	if !slices.Equal(locked, m.BackendVersions) {
		return fmt.Errorf("%w: %s locks %v, manifest declares %v", ErrInvalidCatalog, m.PluginKey, locked, m.BackendVersions)
	}
	declared := e.Declared()
	for _, v := range c.VerifiedCapabilities {
		if !slices.Contains(declared, v) {
			return fmt.Errorf("%w: %s verifies undeclared capability %q", ErrInvalidCatalog, m.PluginKey, v)
		}
	}
	for _, k := range c.KnownIssues {
		if k.Code == "" {
			return fmt.Errorf("%w: %s has a known issue without code", ErrInvalidCatalog, m.PluginKey)
		}
	}
	return nil
}

func Digest(m modelgateway.Manifest, compatibility []byte) (string, error) {
	m.SHA256 = ""
	raw, err := json.Marshal(struct {
		Manifest      modelgateway.Manifest `json:"manifest"`
		Compatibility json.RawMessage       `json:"compatibility"`
	}{Manifest: m, Compatibility: compatibility})
	if err != nil {
		return "", fmt.Errorf("%w: encode %s: %w", ErrInvalidCatalog, m.PluginKey, err)
	}
	canonical, err := canonicalJSON(raw)
	if err != nil {
		return "", fmt.Errorf("%w: canonicalize %s: %w", ErrInvalidCatalog, m.PluginKey, err)
	}
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func canonicalJSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
