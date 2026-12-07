package domain

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

const (
	SecretScopeTenant  = "tenant"
	SecretScopeProject = "project"
	SecretScopeUser    = "user"

	SecretTypeEnv  = "env"
	SecretTypeFile = "file"
	// 仅租户级模型供应商引用，禁止绑定到实例。
	SecretTypeAPIKey = "api_key"

	MaxSecretValueBytes = 64 << 10
)

var (
	secretNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	envNamePattern    = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)
	// 禁止密钥覆盖平台/T3/链接加载变量，防篡改 Runtime 或绕过隔离。
	reservedEnvNames    = []string{"PATH", "HOME", "USER", "SHELL", "PWD", "LANG", "TERM", "LD_PRELOAD", "LD_LIBRARY_PATH", "NODE_OPTIONS"}
	reservedEnvPrefixes = []string{"OPENGENT_", "T3CODE_", "OG_"}
	// Qwen Code 变量带 OPENGENT_ 前缀，已由保留前缀阻断。
	modelEnvNames = []string{
		"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_MODEL",
		"OPENAI_BASE_URL", "OPENAI_API_KEY",
	}
)

func ModelEnvNames() []string { return slices.Clone(modelEnvNames) }

func ModelEnvType(name string) string {
	if !slices.Contains(modelEnvNames, name) {
		return ""
	}
	if strings.HasPrefix(name, "ANTHROPIC_") {
		return "anthropic"
	}
	return "openai"
}

var ErrManagedModelEnv = errors.New("the environment variable is managed by the platform model configuration")

// 禁止覆盖平台托管模型变量，防绕过网关计量或向平台端点发自带 Key。
func ValidBindingEnvName(name string, managedTypes []string) error {
	if t := ModelEnvType(name); t != "" && slices.Contains(managedTypes, t) {
		return ErrManagedModelEnv
	}
	return nil
}

var ErrInvalidSecret = errors.New("invalid secret")

type SecretSpec struct {
	Scope, Type, Name, EnvName, FileName string
}

func (s SecretSpec) Normalize() (SecretSpec, error) { return s.NormalizeAllowing(nil) }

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

func ValidEnvName(name string) error { return ValidEnvNameAllowing(name, nil) }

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

type SecretFieldError struct{ Field, Msg string }

func (e *SecretFieldError) Error() string { return e.Field + " " + e.Msg }

func (e *SecretFieldError) Unwrap() error { return ErrInvalidSecret }

type SecretUse struct {
	Scope, Type          string
	ProjectID, OwnerID   string
	AllowedProjectIDs    []string
	InstanceProject      string
	InstanceOwner        string
	OwnerIsProjectMember bool
}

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

func ProjectAllowed(allowed []string, projectID string) bool {
	return len(allowed) == 0 || slices.Contains(allowed, projectID)
}
