package domain

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

// 密钥作用域与类型（需求文档 §6.5；M1b G4，D-032）。
const (
	// SecretScopeTenant 标记租户共享密钥。
	SecretScopeTenant = "tenant"
	// SecretScopeProject 标记项目作用域的密钥。
	SecretScopeProject = "project"
	// SecretScopeUser 标记成员私有密钥。
	SecretScopeUser = "user"

	// SecretTypeEnv 注入为环境变量（同时写入密钥文件）。
	SecretTypeEnv = "env"
	// SecretTypeFile 只写入实例内 tmpfs 的密钥文件。
	SecretTypeFile = "file"
	// SecretTypeAPIKey 是模型供应商引用的租户级密钥，不能绑定到实例。
	SecretTypeAPIKey = "api_key"

	// MaxSecretValueBytes 是密钥值的上限。
	MaxSecretValueBytes = 64 << 10
)

var (
	secretNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	envNamePattern    = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)
	// 平台与 T3 自身使用的环境变量，密钥不能覆盖（否则可以改变 Runtime 的行为或绕过平台设置）。
	reservedEnvNames    = []string{"PATH", "HOME", "USER", "SHELL", "PWD", "LANG", "TERM", "LD_PRELOAD", "LD_LIBRARY_PATH", "NODE_OPTIONS"}
	reservedEnvPrefixes = []string{"OPENGENT_", "T3CODE_", "OG_"}
	// modelEnvNames 是平台模型配置（凭据代换、模型网关）写入的 Agent 地址、认证与默认模型变量（plan-model-gateway-plugins
	// §3.2）。Qwen Code 的变量带 OPENGENT_ 前缀，已经保留。
	modelEnvNames = []string{
		"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_MODEL",
		"OPENAI_BASE_URL", "OPENAI_API_KEY",
	}
)

// ModelEnvNames 返回平台模型配置管理的环境变量名。
func ModelEnvNames() []string { return slices.Clone(modelEnvNames) }

// ModelEnvType 返回平台模型变量所属的供应商类型（anthropic 或 openai，与模型供应商的 type 一致）；不是模型变量时返回空。
func ModelEnvType(name string) string {
	if !slices.Contains(modelEnvNames, name) {
		return ""
	}
	if strings.HasPrefix(name, "ANTHROPIC_") {
		return "anthropic"
	}
	return "openai"
}

// ErrManagedModelEnv 表示 env 密钥的变量名由平台的模型配置管理，不能绑定到实例。
var ErrManagedModelEnv = errors.New("the environment variable is managed by the platform model configuration")

// ValidBindingEnvName 校验绑定到实例的 env 密钥（M6 L）：managedTypes 是实例所在项目由平台托管（凭据代换或模型网关，实例内
// 只有占位凭据）的供应商类型。成员与项目的密钥不能覆盖这些类型的模型地址、认证与默认模型变量，否则可以绕过网关的路由与计量、
// 或让 Agent 把自带的 Key 发给平台端点。直接注入（保留成员自带 Key 的语义）或项目没有该类型的平台模型时允许。
func ValidBindingEnvName(name string, managedTypes []string) error {
	if t := ModelEnvType(name); t != "" && slices.Contains(managedTypes, t) {
		return ErrManagedModelEnv
	}
	return nil
}

// ErrInvalidSecret 包装密钥字段的校验错误。
var ErrInvalidSecret = errors.New("invalid secret")

// SecretSpec 是密钥中与注入有关的字段。
type SecretSpec struct {
	Scope, Type, Name, EnvName, FileName string
}

// Normalize 校验并补全密钥：file_name 缺省为 name；api_key 只能是租户级，不需要注入字段。
func (s SecretSpec) Normalize() (SecretSpec, error) { return s.NormalizeAllowing(nil) }

// NormalizeAllowing 与 Normalize 相同，另外允许 env 变量名使用平台放行的 T3CODE_ 名字（SecretEnvSettings，待确认第 46 项）。
func (s SecretSpec) NormalizeAllowing(allowedT3 []string) (SecretSpec, error) {
	switch s.Scope {
	case SecretScopeTenant, SecretScopeProject, SecretScopeUser:
	default:
		return s, fieldErr("scope", "must be tenant, project or user")
	}
	if !secretNamePattern.MatchString(s.Name) {
		return s, fieldErr("name", "must be 1-64 letters, digits, '.', '_' or '-' and start with a letter or digit")
	}
	switch s.Type {
	case SecretTypeAPIKey:
		if s.Scope != SecretScopeTenant {
			return s, fieldErr("type", "api_key secrets must be tenant scoped")
		}
		s.EnvName, s.FileName = "", ""
		return s, nil
	case SecretTypeEnv:
		if err := ValidEnvNameAllowing(s.EnvName, allowedT3); err != nil {
			return s, err
		}
	case SecretTypeFile:
		s.EnvName = ""
	default:
		return s, fieldErr("type", "must be env, file or api_key")
	}
	if s.FileName == "" {
		s.FileName = s.Name
	}
	if !secretNamePattern.MatchString(s.FileName) {
		return s, fieldErr("file_name", "must be 1-64 letters, digits, '.', '_' or '-' and start with a letter or digit")
	}
	return s, nil
}

// ValidEnvName 校验密钥注入的环境变量名。
func ValidEnvName(name string) error { return ValidEnvNameAllowing(name, nil) }

// ValidEnvNameAllowing 与 ValidEnvName 相同，另外允许平台放行的 T3CODE_ 名字（只能是 BindableT3EnvCandidates 中的名字）。
func ValidEnvNameAllowing(name string, allowedT3 []string) error {
	if strings.HasPrefix(name, "T3CODE_") && envNamePattern.MatchString(name) && !ReservedT3EnvName(name, allowedT3) {
		return nil
	}
	if !envNamePattern.MatchString(name) {
		return fieldErr("env_name", "must be an upper-case environment variable name such as GH_TOKEN")
	}
	if slices.Contains(reservedEnvNames, name) {
		return fieldErr("env_name", "is reserved")
	}
	for _, p := range reservedEnvPrefixes {
		if strings.HasPrefix(name, p) {
			return fieldErr("env_name", "uses a reserved prefix")
		}
	}
	return nil
}

func fieldErr(field, msg string) error {
	return &SecretFieldError{Field: field, Msg: msg}
}

// SecretFieldError 是某个字段的校验错误。
type SecretFieldError struct{ Field, Msg string }

// Error 描述不合法的密钥配置字段，不包含密钥值。
func (e *SecretFieldError) Error() string { return e.Field + " " + e.Msg }

// Unwrap 使 errors.Is(err, ErrInvalidSecret) 成立。
func (e *SecretFieldError) Unwrap() error { return ErrInvalidSecret }

// SecretUse 描述密钥与一个实例的关系。
type SecretUse struct {
	Scope, Type          string
	ProjectID, OwnerID   string
	AllowedProjectIDs    []string
	InstanceProject      string
	InstanceOwner        string
	OwnerIsProjectMember bool
}

// SecretUsable 判定密钥能否注入实例（需求文档 §6.5"项目级与成员级密钥只注入有权的实例"）：
// 租户级密钥对实例所在项目开放；项目级密钥属于实例所在项目；成员级密钥属于实例所有者。
// 所有者必须仍是项目成员；api_key 类型只经模型供应商使用，不能直接绑定。
func SecretUsable(u SecretUse) bool {
	if u.Type == SecretTypeAPIKey || !u.OwnerIsProjectMember {
		return false
	}
	switch u.Scope {
	case SecretScopeTenant:
		return len(u.AllowedProjectIDs) == 0 || slices.Contains(u.AllowedProjectIDs, u.InstanceProject)
	case SecretScopeProject:
		return u.ProjectID == u.InstanceProject
	case SecretScopeUser:
		return u.OwnerID == u.InstanceOwner
	}
	return false
}

// ProjectAllowed 判定按项目限定的资源（租户级密钥、模型供应商）对某个项目是否可用：空列表表示全部项目。
func ProjectAllowed(allowed []string, projectID string) bool {
	return len(allowed) == 0 || slices.Contains(allowed, projectID)
}
