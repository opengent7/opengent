// Package catalog 是模型网关的平台插件目录（plan-model-gateway-plugins.md §6.1、§6.2、§8，D-127）：随 Gateway 编译注册的五个插件
// （自有内核 opengent 与外部 connector cliproxyapi / litellm / new-api / sub2api），每个插件的 manifest 与它引用的兼容性记录
// （compatibility/<plugin_key>.json：锁定的后端版本、已验证能力与已知情况）。
//
// 摘要：manifest（sha256 字段置空）与兼容性记录组成规范 JSON（对象键排序、无多余空白），其 SHA-256 在构建期由
// `go run ./internal/tools/mgdigest`（`make gen`）写入 digests_gen.go 并提交；Load / New 在进程启动时重新计算并比对，
// 默认在任一插件摘要不一致、缺少摘要或兼容性记录与 manifest 矛盾时返回错误，调用方拒绝启动（fail closed）。
// MismatchDisablePlugin 策略只停用摘要不一致的插件，结构性错误仍拒绝启动。CI 的 `make gen` 无差异检查保证提交的摘要与源码一致。
//
// 本包不加载任何外部代码：插件都是编译进 Gateway 的 Go 代码，目录只描述它们。平台允许 / 禁止与租户启用状态在数据库中
// （model_gateway_plugins、tenant_model_gateway_plugins），由 service 层与这里的目录合并。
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
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

//go:embed compatibility/*.json
var compatibilityFiles embed.FS

// ErrDigestMismatch 表示插件的 manifest 或兼容性记录与构建期记录的摘要不一致（或没有记录）。
var ErrDigestMismatch = errors.New("model gateway plugin manifest digest mismatch")

// ErrInvalidCatalog 表示兼容性记录缺失、无法解析或与 manifest 矛盾。
var ErrInvalidCatalog = errors.New("invalid model gateway plugin catalog")

// Source 是插件代码或外部后端的来源。
type Source struct {
	Upstream string `json:"upstream"`
	Fork     string `json:"fork,omitempty"`
	Commit   string `json:"commit,omitempty"`
	License  string `json:"license"`
}

// LockedVersion 是外部 connector 已验证的后端版本（tag、提交与镜像摘要）。
type LockedVersion struct {
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
	Image   string `json:"image,omitempty"`
}

// KnownIssue 是已知情况：稳定的 code（界面按 code 本地化）与英文摘要。
type KnownIssue struct {
	Code    string `json:"code"`
	Summary string `json:"summary"`
}

// Compatibility 是插件的兼容性记录（manifest 的 backend_compatibility_ref）。
type Compatibility struct {
	PluginKey      string          `json:"plugin_key"`
	Source         Source          `json:"source"`
	LockedVersions []LockedVersion `json:"locked_versions"`
	// VerifiedCapabilities 是在锁定版本（native 为派生版本）上验收过的能力；有效能力 = manifest 声明 ∩ 本列表 ∩ 租户。
	VerifiedCapabilities []string     `json:"verified_capabilities"`
	KnownIssues          []KnownIssue `json:"known_issues"`
	VerifiedAt           string       `json:"verified_at"`
}

// 摘要不一致时的处理（部署配置 model_gateway.plugin_digest_mismatch，控制面与 Gateway 读取同一个变量；D-084 第 92 项）。
const (
	// MismatchFail：任一插件摘要不一致即拒绝启动（默认，D-082）。
	MismatchFail = "fail"
	// MismatchDisablePlugin：进程照常启动，摘要不一致（或缺少摘要）的插件标为 digest_mismatch、对所有租户停用，不注册到 Gateway；
	// 兼容性记录缺失或与 manifest 矛盾仍拒绝启动。
	MismatchDisablePlugin = "disable_plugin"
)

const (
	// IntegrityVerified 表示插件摘要与构建期记录一致。
	IntegrityVerified = "verified"
	// IntegrityDigestMismatch 表示插件摘要不一致或缺失，调用方必须停用该插件。
	IntegrityDigestMismatch = "digest_mismatch"
)

// Entry 是目录中的一个插件：manifest（SHA256 为本进程计算的摘要）与兼容性记录。Integrity 为 verified 时摘要与构建期记录一致；
// 为 digest_mismatch 时（只在 MismatchDisablePlugin 下出现）BuiltDigest 是构建期记录的摘要（没有记录时为空）。
type Entry struct {
	Manifest      modelgateway.Manifest
	Compatibility Compatibility
	Integrity     string
	BuiltDigest   string
}

// Verified 报告插件的摘要校验是否通过。
func (e Entry) Verified() bool { return e.Integrity == IntegrityVerified }

// IntegrityFailures 返回摘要不一致的插件（plugin_key，按目录顺序）。
func IntegrityFailures(es []Entry) []string {
	var out []string
	for _, e := range es {
		if !e.Verified() {
			out = append(out, e.Manifest.PluginKey)
		}
	}
	return out
}

// ValidMismatchPolicy 判定 model_gateway.plugin_digest_mismatch 的取值。
func ValidMismatchPolicy(v string) bool { return v == MismatchFail || v == MismatchDisablePlugin }

// Declared 是 manifest 声明的全部能力（capabilities 在前，optional_capabilities 在后，去重）。
func (e Entry) Declared() []string {
	out := slices.Clone(e.Manifest.Capabilities)
	for _, c := range e.Manifest.OptionalCapabilities {
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// Options 配置插件实例（只有 New 使用）。
type Options struct {
	Clock  clock.Clock
	Logger *slog.Logger
	// DigestMismatch 是摘要不一致时的处理（MismatchFail / MismatchDisablePlugin），空为 MismatchFail。
	DigestMismatch string
	// Client 是全部插件访问上游与外部后端的 HTTP 客户端（Gateway 注入只连接非红线地址、不跟随重定向的客户端，见
	// egress.NewGuardedClient）；nil 时各插件使用不跟随重定向的默认客户端。
	Client *http.Client
	// ManagementLockoutCooldown 是外部后端管理请求被连续拒绝而暂停后的自动解除时间（model_gateway.management_lockout_recovery，
	// 第 172 项）；0 为直到 Gateway 重启（默认）。不进入 manifest 与摘要。
	ManagementLockoutCooldown time.Duration
}

// plugins 创建全部已注册的插件，按 plugin_key 排序。没有 Client 时各插件使用不跟随重定向的默认客户端。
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
		native.New(native.Options{Client: opt.Client, Clock: opt.Clock, Logger: log(native.PluginKey)}),
		sub2api.New(conn(sub2api.PluginKey)),
	}
}

// New 创建 Gateway 使用的插件（plugin_key → 插件），并按构建期摘要校验每个插件的 manifest；校验失败时返回错误，
// 调用方不得启动模型网关。opt.DigestMismatch 为 MismatchDisablePlugin 时摘要不一致的插件不注册（其余照常），结构性错误仍返回错误。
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

// Load 返回已校验的插件目录（按 plugin_key 排序，manifest 的 SHA256 为摘要）；校验失败时返回错误，控制面拒绝启动。
func Load() ([]Entry, error) {
	return LoadWithPolicy(MismatchFail)
}

// LoadWithPolicy 与 Load 相同，policy 为 MismatchDisablePlugin 时摘要不一致的插件以 Integrity=digest_mismatch 留在目录中
// （调用方据此把它对所有租户停用，并在目录中显示），不返回错误。
func LoadWithPolicy(policy string) ([]Entry, error) {
	return verify(plugins(Options{}), builtDigests, policy)
}

// Unverified 返回尚未与构建期摘要比对的目录与各插件的摘要（只供 mgdigest 生成 digests_gen.go）。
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
	// a digest for a plugin that is not registered can't be attributed to one: fatal unless plugins are
	// disabled one by one (then the extra digest has nothing to disable)
	if len(digests) != len(es) && !disable {
		return nil, fmt.Errorf("%w: %d digests for %d plugins; run make gen", ErrDigestMismatch, len(digests), len(es))
	}
	return es, nil
}

// entries reads each plugin's compatibility record, checks it against the manifest and computes the digest.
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

// consistent checks the compatibility record names the plugin, locks exactly the manifest's backend versions
// and only verifies declared capabilities.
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

// Digest 是 manifest（sha256 字段置空）与兼容性记录原文组成的规范 JSON 的 SHA-256，形如 "sha256:<64 位十六进制>"。
// 规范形式：{"compatibility": …, "manifest": …}，对象键按字典序、数组保持顺序、无多余空白，与源码格式无关。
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

// canonicalJSON re-encodes JSON with sorted object keys (encoding/json sorts map keys) and numbers kept verbatim.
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
