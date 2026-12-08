package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
)

const (
	ManagedPolicySchemaVersion       = 1
	DefaultManagedPolicyOrganization = "OpenGent"
	MaxManagedPolicyBytes            = 64 << 10
	// Linux 下 T3Code 固定读取的只读策略路径；镜像中将其符号链接至每实例独立 tmpfs，兼容只读根文件系统。
	ManagedPolicySystemPath  = "/etc/t3code/policy.json"
	ManagedPolicyRuntimePath = "/run/opengent/t3code-policy.json"
)

var (
	ErrInvalidManagedPolicy   = errors.New("invalid managed policy document")
	managedPolicyEnvNameRegex = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
)

// ManagedPolicyDocument 严格对齐 t3code/packages/contracts/src/managedPolicy.ts（onExcessProperty: "error"）。
// 严禁新增上游 schema 未声明的字段，否则 T3 启动将直接以 SERVER_EXIT_CODE_MANAGED_POLICY 退出。
type ManagedPolicyDocument struct {
	SchemaVersion int                  `json:"schemaVersion"`
	Organization  string               `json:"organization"`
	SupportURL    string               `json:"supportUrl,omitempty"`
	Limits        *ManagedPolicyLimits `json:"limits,omitempty"`
}

type ManagedPolicyLimits struct {
	MaxRuntimeMode         string                 `json:"maxRuntimeMode,omitempty"`
	Clients                []string               `json:"clients,omitempty"`
	Connect                *bool                  `json:"connect,omitempty"`
	WebhookTasks           *bool                  `json:"webhookTasks,omitempty"`
	Telemetry              *bool                  `json:"telemetry,omitempty"`
	BrowserCookieImport    *bool                  `json:"browserCookieImport,omitempty"`
	PreviewTunnel          *bool                  `json:"previewTunnel,omitempty"`
	WorktreeLayoutCommands *bool                  `json:"worktreeLayoutCommands,omitempty"`
	Providers              *ManagedProviderLimits `json:"providers,omitempty"`
	Updates                *ManagedUpdatesPolicy  `json:"updates,omitempty"`
}

type ManagedProviderLimits struct {
	// Schema 要求 NonEmptyArray：租户全禁用所有 Provider 时必须省略本字段（不得写空数组）。
	AllowedDrivers []string                           `json:"allowedDrivers,omitempty"`
	Instances      map[string]ManagedProviderInstance `json:"instances,omitempty"`
}

type ManagedProviderInstance struct {
	Locked      bool                    `json:"locked"`
	Environment []ManagedProviderEnvVar `json:"environment,omitempty"`
	BinaryPath  string                  `json:"binaryPath,omitempty"`
	LaunchArgs  string                  `json:"launchArgs,omitempty"`
}

type ManagedProviderEnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type ManagedUpdatesPolicy struct {
	Mode         string `json:"mode"`
	FeedURL      string `json:"feedUrl,omitempty"`
	AllowNightly *bool  `json:"allowNightly,omitempty"`
}

// ManagedPolicyInput 描述构造实例只读 ManagedPolicy 所需的非敏感输入。
// 严禁向 DriverEnv 传入任何密钥、API Key 或回环占位凭据（policy.json 权限为 0644）。
type ManagedPolicyInput struct {
	Organization   string
	EnabledDrivers []string
	HasACPAgents   bool
	DriverEnv      map[string][]ManagedProviderEnvVar
}

func driverSupportsManagedBinaryPath(driver string) bool {
	def, ok := LookupProviderDefinition(driver)
	if !ok {
		return false
	}
	return slices.Contains(def.LockFields, "config.binaryPath")
}

func driverSupportsManagedLaunchArgs(driver string) bool {
	def, ok := LookupProviderDefinition(driver)
	if !ok {
		return false
	}
	return slices.Contains(def.LockFields, "config.launchArgs")
}

// SafeManagedPolicyURL 仅允许不含凭据和查询串的 HTTP(S) URL 写入只读 policy.json。
func SafeManagedPolicyURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

// SafeManagedPolicyLoopbackURL 仅允许无凭据/查询串的回环 HTTP 网关 URL（如 http://127.0.0.1:7447/m/anthropic），
// 防止非网关直连上游 URL 路径中携带的令牌泄露到 0644 只读 policy.json。
func SafeManagedPolicyLoopbackURL(raw string) bool {
	if !SafeManagedPolicyURL(raw) {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "http" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}

// BuildManagedPolicyDocument 构造可被 T3Code 严格校验通过的只读 ManagedPolicyDocument。
// 注意：
//   - 全禁用所有驱动时不写空 allowedDrivers（避免违反 NonEmptyArray 导致 T3 崩溃）；
//   - 仅对实际启用且支持 binaryPath 的驱动写入 instances 锁定（避免 auto-materialize 已禁用驱动，也不对 acpRegistry 写 binaryPath）；
//   - 绝不写入任何密钥或占位凭据。
func BuildManagedPolicyDocument(in ManagedPolicyInput) ManagedPolicyDocument {
	org := strings.TrimSpace(in.Organization)
	if org == "" {
		org = DefaultManagedPolicyOrganization
	}
	falseVal := false
	doc := ManagedPolicyDocument{
		SchemaVersion: ManagedPolicySchemaVersion,
		Organization:  org,
		Limits: &ManagedPolicyLimits{
			Connect:             &falseVal,
			Telemetry:           &falseVal,
			BrowserCookieImport: &falseVal,
			Updates:             &ManagedUpdatesPolicy{Mode: "off"},
		},
	}

	driverSet := map[string]bool{}
	for _, d := range in.EnabledDrivers {
		if _, ok := LookupProviderDefinition(d); ok {
			driverSet[d] = true
		}
	}
	if in.HasACPAgents {
		driverSet[ProviderDriverACPRegistry] = true
	}
	if len(driverSet) == 0 {
		return doc
	}

	allowed := make([]string, 0, len(driverSet))
	for d := range driverSet {
		allowed = append(allowed, d)
	}
	sort.Strings(allowed)

	instances := map[string]ManagedProviderInstance{}
	for _, d := range allowed {
		def, ok := LookupProviderDefinition(d)
		if !ok || !driverSupportsManagedBinaryPath(d) || strings.TrimSpace(def.WrapperPath) == "" {
			continue
		}
		pin := ManagedProviderInstance{
			Locked:     true,
			BinaryPath: def.WrapperPath,
		}
		if rawEnv := in.DriverEnv[d]; len(rawEnv) > 0 {
			seen := map[string]bool{}
			envVars := make([]ManagedProviderEnvVar, 0, len(rawEnv))
			for _, kv := range rawEnv {
				name := strings.TrimSpace(kv.Name)
				if !managedPolicyEnvNameRegex.MatchString(name) || seen[name] {
					continue
				}
				seen[name] = true
				envVars = append(envVars, ManagedProviderEnvVar{Name: name, Value: kv.Value})
			}
			sort.Slice(envVars, func(i, j int) bool { return envVars[i].Name < envVars[j].Name })
			if len(envVars) > 0 {
				pin.Environment = envVars
			}
		}
		instances[d] = pin
	}

	providers := &ManagedProviderLimits{
		AllowedDrivers: allowed,
	}
	if len(instances) > 0 {
		providers.Instances = instances
	}
	doc.Limits.Providers = providers
	return doc
}

func ValidateManagedPolicyDocument(doc ManagedPolicyDocument) error {
	if doc.SchemaVersion != ManagedPolicySchemaVersion {
		return fmt.Errorf("%w: schemaVersion must be %d", ErrInvalidManagedPolicy, ManagedPolicySchemaVersion)
	}
	if strings.TrimSpace(doc.Organization) == "" {
		return fmt.Errorf("%w: organization must be non-empty", ErrInvalidManagedPolicy)
	}
	if doc.Limits == nil {
		return nil
	}
	if doc.Limits.MaxRuntimeMode != "" {
		switch doc.Limits.MaxRuntimeMode {
		case "approval-required", "auto-accept-edits", "auto", "full-access":
		default:
			return fmt.Errorf("%w: unsupported maxRuntimeMode %q", ErrInvalidManagedPolicy, doc.Limits.MaxRuntimeMode)
		}
	}
	if doc.Limits.Clients != nil {
		if len(doc.Limits.Clients) == 0 {
			return fmt.Errorf("%w: clients must be omitted or non-empty", ErrInvalidManagedPolicy)
		}
		for _, c := range doc.Limits.Clients {
			switch c {
			case "desktop", "local-browser", "remote":
			default:
				return fmt.Errorf("%w: unsupported client %q", ErrInvalidManagedPolicy, c)
			}
		}
	}
	if doc.Limits.Updates != nil {
		if doc.Limits.Updates.Mode != "auto" && doc.Limits.Updates.Mode != "off" {
			return fmt.Errorf("%w: unsupported updates.mode %q", ErrInvalidManagedPolicy, doc.Limits.Updates.Mode)
		}
		if doc.Limits.Updates.FeedURL != "" {
			u, err := url.Parse(strings.TrimSpace(doc.Limits.Updates.FeedURL))
			if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
				return fmt.Errorf("%w: updates.feedUrl must be an https URL", ErrInvalidManagedPolicy)
			}
		}
	}
	if doc.Limits.Providers == nil {
		return nil
	}
	p := doc.Limits.Providers
	if p.AllowedDrivers != nil {
		if len(p.AllowedDrivers) == 0 {
			return fmt.Errorf("%w: allowedDrivers must be omitted or non-empty", ErrInvalidManagedPolicy)
		}
		for _, d := range p.AllowedDrivers {
			if _, ok := LookupProviderDefinition(d); !ok {
				return fmt.Errorf("%w: unknown driver %q in allowedDrivers", ErrInvalidManagedPolicy, d)
			}
		}
	}
	for driver, inst := range p.Instances {
		if _, ok := LookupProviderDefinition(driver); !ok {
			return fmt.Errorf("%w: unknown driver %q in instances", ErrInvalidManagedPolicy, driver)
		}
		if inst.BinaryPath != "" {
			if strings.TrimSpace(inst.BinaryPath) == "" {
				return fmt.Errorf("%w: instances.%s.binaryPath must be non-empty", ErrInvalidManagedPolicy, driver)
			}
			if !driverSupportsManagedBinaryPath(driver) {
				return fmt.Errorf("%w: driver %q does not support binaryPath", ErrInvalidManagedPolicy, driver)
			}
		}
		if inst.LaunchArgs != "" {
			if strings.TrimSpace(inst.LaunchArgs) == "" {
				return fmt.Errorf("%w: instances.%s.launchArgs must be non-blank", ErrInvalidManagedPolicy, driver)
			}
			if !driverSupportsManagedLaunchArgs(driver) {
				return fmt.Errorf("%w: driver %q does not support launchArgs", ErrInvalidManagedPolicy, driver)
			}
		}
		seenEnv := map[string]bool{}
		for _, kv := range inst.Environment {
			if !managedPolicyEnvNameRegex.MatchString(kv.Name) {
				return fmt.Errorf("%w: invalid environment variable name %q on %s", ErrInvalidManagedPolicy, kv.Name, driver)
			}
			if seenEnv[kv.Name] {
				return fmt.Errorf("%w: duplicate environment variable %q on %s", ErrInvalidManagedPolicy, kv.Name, driver)
			}
			seenEnv[kv.Name] = true
		}
	}
	return nil
}

func MarshalManagedPolicy(doc ManagedPolicyDocument) ([]byte, error) {
	if err := ValidateManagedPolicyDocument(doc); err != nil {
		return nil, err
	}
	return json.Marshal(doc)
}

func ValidateManagedPolicyJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return fmt.Errorf("%w: empty document", ErrInvalidManagedPolicy)
	}
	if len(trimmed) > MaxManagedPolicyBytes {
		return fmt.Errorf("%w: exceeds %d bytes", ErrInvalidManagedPolicy, MaxManagedPolicyBytes)
	}
	// 先校验 allowedDrivers 是否被显式写成空数组（json.Unmarshal 会让 nil 与 [] 区分，提前保留语义）。
	var doc ManagedPolicyDocument
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidManagedPolicy, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("%w: trailing content after JSON document", ErrInvalidManagedPolicy)
	}
	return ValidateManagedPolicyDocument(doc)
}

func ManagedPolicyDigest(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	sum := sha256.Sum256(trimmed)
	return hex.EncodeToString(sum[:])
}
