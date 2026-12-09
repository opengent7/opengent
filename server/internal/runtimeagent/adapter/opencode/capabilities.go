package opencode

import (
	"context"
	"fmt"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const Agent = "opencode"

const (
	// OpenCode 全局用户 Skill 默认目录（XDG_CONFIG_HOME 未覆写时为 ~/.config/opencode/skills）。
	SkillsDir = ".config/opencode/skills"
	// SharedSkillsDir 为 OpenCode 兼容扫描的通用用户 Skill 目录。
	SharedSkillsDir = ".agents/skills"
)

// legacySkillDirs 为 OpenCode 兼容或历史扫描的单数/家目录 Skill 路径，仅托管模式下同步清理。
var legacySkillDirs = []string{
	".config/opencode/skill",
	".opencode/skills",
	".opencode/skill",
}

func ApplyCapabilities(_ context.Context, e capsync.Env, p capsync.Plan) error {
	if p.ManagedOnly {
		roots := append([]string{SkillsDir, SharedSkillsDir}, legacySkillDirs...)
		for _, root := range roots {
			if err := capsync.RemoveUnmanagedSkills(e, root, Agent); err != nil {
				return fmt.Errorf("opencode unmanaged skills: %w", err)
			}
		}
	}
	if err := capsync.SyncSkills(e, SkillsDir, capsync.For(p.Skills, Agent), p.Skills); err != nil {
		return fmt.Errorf("opencode skills: %w", err)
	}
	return nil
}
