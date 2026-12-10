package domain

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	CapabilitySkill       = "skill"
	CapabilityMCP         = "mcp"
	CapabilityPlugin      = "plugin"
	CapabilityInstruction = "instruction"
	CapabilitySubagent    = "subagent"

	MaxInstructionContentBytes = 65536
	MaxSubagentPromptBytes     = 65536
	MaxSubagentTools           = 50

	ModeDefault  = "default"
	ModeOptional = "optional"
	// 仅限项目层，用于禁用租户公用条目。
	ModeDisabled = "disabled"
	// 取消项目层覆盖，不落库。
	ModeInherit = "inherit"

	CapabilityActive   = "active"
	CapabilityDisabled = "disabled"
	CapabilityBlocked  = "blocked"
)

var capabilityNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

var (
	SupportedAgents = []string{"claude-code", "codex", "opencode", "pi", "antigravity", "qwen-code", "cursor"}
	PluginAgents    = []string{"claude-code", "codex"}
)

var ErrInvalidCapability = errors.New("invalid capability")

// 约束名称可安全用作实例目录名与 MCP 配置键。
func ValidCapabilityName(name string) bool { return capabilityNamePattern.MatchString(name) }

func NormalizeAgents(agents []string) ([]string, error) {
	out := slices.Clone(agents)
	slices.Sort(out)
	out = slices.Compact(out)
	for _, a := range out {
		if !slices.Contains(SupportedAgents, a) {
			return nil, errors.New("unknown agent " + a)
		}
	}
	if out == nil {
		out = []string{}
	}
	return out, nil
}

type CapabilityEntry struct {
	Type      string
	Scope     string
	ProjectID string
	Status    string
	Published bool
}

type CapabilityModes struct {
	Tenant, Project string
}

func DefaultMode(capabilityType string) string {
	if capabilityType == CapabilityPlugin {
		return ModeOptional
	}
	return ModeDefault
}

// 不校验条目状态与发布状态（需另用 InstanceVisible）。
func EffectiveMode(e CapabilityEntry, projectID string, m CapabilityModes) string {
	if e.Scope == "project" {
		if e.ProjectID != projectID {
			return ModeDisabled
		}
		if m.Project == ModeDefault || m.Project == ModeOptional {
			return m.Project
		}
		return DefaultMode(e.Type)
	}
	switch m.Project {
	case ModeDefault, ModeOptional, ModeDisabled:
		return m.Project
	}
	if m.Tenant == ModeDefault || m.Tenant == ModeOptional {
		return m.Tenant
	}
	return DefaultMode(e.Type)
}

// 项目管理员可见已停用的租户条目以便恢复；状态与发布由调用方校验。
func MemberVisibleInProject(e CapabilityEntry, projectID string, m CapabilityModes, projectManager bool) bool {
	if e.Scope == "project" && e.ProjectID != projectID {
		return false
	}
	return projectManager || EffectiveMode(e, projectID, m) != ModeDisabled
}

func InstanceVisible(e CapabilityEntry, projectID string, m CapabilityModes) bool {
	return e.Status == CapabilityActive && e.Published && EffectiveMode(e, projectID, m) != ModeDisabled
}

// 成员设置优先（管理员不可强制覆盖），不可见条目一律不启用。
func InstanceEnabled(e CapabilityEntry, projectID string, m CapabilityModes, memberSetting *bool) bool {
	if !InstanceVisible(e, projectID, m) {
		return false
	}
	if memberSetting != nil {
		return *memberSetting
	}
	return EffectiveMode(e, projectID, m) == ModeDefault
}

func ValidAssignment(e CapabilityEntry, projectLevel bool, mode string) error {
	switch {
	case !projectLevel && e.Scope == "project":
		return errors.New("project capabilities have no tenant-level mode")
	case !projectLevel && (mode == ModeDefault || mode == ModeOptional):
		return nil
	case !projectLevel:
		return errors.New("tenant-level mode must be default or optional")
	case mode == ModeDefault || mode == ModeOptional || mode == ModeInherit:
		return nil
	case mode == ModeDisabled && e.Scope == "tenant":
		return nil
	}
	return errors.New("invalid mode for this capability")
}

func ValidCapabilityType(t string) bool {
	switch t {
	case CapabilitySkill, CapabilityMCP, CapabilityPlugin, CapabilityInstruction, CapabilitySubagent:
		return true
	}
	return false
}

var (
	subagentModelPattern = regexp.MustCompile(`^[A-Za-z0-9._:/@-]{1,128}$`)
	subagentToolPattern  = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,64}$`)
	SubagentEfforts      = []string{"low", "medium", "high", "xhigh", "max"}
)

func ValidateInstructionContent(content string) (string, error) {
	c := strings.TrimSpace(content)
	if c == "" || len(c) > MaxInstructionContentBytes || !utf8.ValidString(c) {
		return "", errors.New("content must be 1-65536 bytes of valid UTF-8 text")
	}
	if strings.Contains(c, "<!-- OPENGENT:MANAGED:START -->") || strings.Contains(c, "<!-- OPENGENT:MANAGED:END -->") {
		return "", errors.New("content must not contain reserved managed block markers")
	}
	return c, nil
}

func ValidateSubagentModel(model string) (string, error) {
	m := strings.TrimSpace(model)
	if m == "" {
		return "", nil
	}
	if !subagentModelPattern.MatchString(m) {
		return "", errors.New("model must be 1-128 characters matching [A-Za-z0-9._:/@-]")
	}
	return m, nil
}

func ValidateSubagentEffort(effort string) (string, error) {
	e := strings.ToLower(strings.TrimSpace(effort))
	if e == "" {
		return "", nil
	}
	if !slices.Contains(SubagentEfforts, e) {
		return "", errors.New("effort must be one of low, medium, high, xhigh, max")
	}
	return e, nil
}

func NormalizeSubagentTools(tools []string) ([]string, error) {
	if len(tools) > MaxSubagentTools {
		return nil, errors.New("at most 50 tools")
	}
	out := make([]string, 0, len(tools))
	for _, raw := range tools {
		t := strings.TrimSpace(raw)
		if !subagentToolPattern.MatchString(t) {
			return nil, errors.New("tool names must be 1-64 characters matching [A-Za-z0-9._:/-]")
		}
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out, nil
}
