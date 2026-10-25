package domain

import (
	"errors"
	"regexp"
	"slices"
)

// Skill、MCP 与 Agent 插件（需求文档 §9.8；M1b S1，D-033）。
const (
	// CapabilitySkill 标记下发到实例的 Skill 条目。
	CapabilitySkill = "skill"
	// CapabilityMCP 标记 MCP Server 条目。
	CapabilityMCP = "mcp"
	// CapabilityPlugin 标记 Agent 插件条目。
	CapabilityPlugin = "plugin"

	// ModeDefault 表示默认启用条目。ModeDisabled 只能在项目层对租户公用条目设置；ModeInherit 表示取消项目层覆盖（不保存）。
	ModeDefault = "default"
	// ModeOptional 表示条目由实例所有者选择启用。
	ModeOptional = "optional"
	// ModeDisabled 表示该层级禁用条目。
	ModeDisabled = "disabled"
	// ModeInherit 表示沿用上级条目的下发模式。
	ModeInherit = "inherit"

	// CapabilityActive 表示条目已启用，可按下发模式使用。
	CapabilityActive = "active"
	// CapabilityDisabled 表示条目当前被停用。
	CapabilityDisabled = "disabled"
	// CapabilityBlocked 表示条目被拉黑，不可下发。
	CapabilityBlocked = "blocked"
)

var capabilityNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// SupportedAgents 是可以声明为条目适用对象的 Agent；PluginAgents 是首批支持插件的 Agent（18.2 第 23 项）。
var (
	// SupportedAgents 列出支持能力条目下发的 Agent 标识。
	SupportedAgents = []string{"claude-code", "codex", "opencode", "cursor"}
	// PluginAgents 列出支持 Agent 插件下发的 Agent 标识。
	PluginAgents = []string{"claude-code", "codex"}
)

// ErrInvalidCapability 包装条目字段的校验错误。
var ErrInvalidCapability = errors.New("invalid capability")

// ValidCapabilityName 校验条目名：小写字母、数字与连字符（会成为实例内的目录名与 MCP 配置键）。
func ValidCapabilityName(name string) bool { return capabilityNamePattern.MatchString(name) }

// NormalizeAgents 校验并去重适用的 Agent；空列表表示全部支持该能力的 Agent。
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

// CapabilityEntry 是计算下发方式所需的条目信息。
type CapabilityEntry struct {
	Type      string
	Scope     string // tenant / project
	ProjectID string
	Status    string
	// Published 表示有可以下发的版本：Skill 有当前版本、插件有已确认的版本；MCP 总是 true。
	Published bool
}

// CapabilityModes 是条目在租户层与某个项目层的下发方式（空字符串表示没有设置）。
type CapabilityModes struct {
	Tenant, Project string
}

// DefaultMode 是新条目缺省的下发方式：Agent 插件为"可选"（成员主动选择），其他为"默认启用"。
func DefaultMode(capabilityType string) string {
	if capabilityType == CapabilityPlugin {
		return ModeOptional
	}
	return ModeDefault
}

// EffectiveMode 计算条目在项目中生效的下发方式（需求文档 §9.8）：项目层覆盖租户层；租户公用条目可以被项目停用；
// 项目自用条目只对本项目可见。返回 ModeDisabled 表示该项目中不可见。不考虑条目状态与是否发布（见 InstanceVisible）。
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

// MemberVisibleInProject 判定成员是否能在项目中看到条目元数据。项目管理员需要在管理视图中看到已停用的
// 租户公用条目，以便恢复下发；普通成员只能看到在该项目中实际可用的条目。条目状态与发布状态由调用方按
// 对应列表的既有规则另行判断。
func MemberVisibleInProject(e CapabilityEntry, projectID string, m CapabilityModes, projectManager bool) bool {
	if e.Scope == "project" && e.ProjectID != projectID {
		return false
	}
	return projectManager || EffectiveMode(e, projectID, m) != ModeDisabled
}

// InstanceVisible 判定条目能否出现在项目中的实例上：状态为启用、有可下发的版本、且项目中的下发方式不是停用。
func InstanceVisible(e CapabilityEntry, projectID string, m CapabilityModes) bool {
	return e.Status == CapabilityActive && e.Published && EffectiveMode(e, projectID, m) != ModeDisabled
}

// InstanceEnabled 计算条目在实例上是否启用：成员设置过的以成员为准（管理员不能强制），否则"默认启用"启用、"可选"不启用。
// 不可见的条目一律不启用。
func InstanceEnabled(e CapabilityEntry, projectID string, m CapabilityModes, memberSetting *bool) bool {
	if !InstanceVisible(e, projectID, m) {
		return false
	}
	if memberSetting != nil {
		return *memberSetting
	}
	return EffectiveMode(e, projectID, m) == ModeDefault
}

// ValidAssignment 校验在某一层设置的下发方式：租户层只能是默认启用 / 可选；项目层对租户公用条目还可以停用或继承；
// 项目自用条目在本项目可以设为默认启用 / 可选（继承表示恢复缺省值）。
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
