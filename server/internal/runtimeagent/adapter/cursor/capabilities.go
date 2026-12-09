package cursor

import (
	"context"
	"fmt"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const Agent = "cursor"

const (
	// Cursor 全局用户 Skill 目录。
	SkillsDir = ".cursor/skills"
	// SharedSkillsDir 为 Cursor 兼容扫描的通用用户 Skill 目录，仅托管模式下同步清理。
	SharedSkillsDir = ".agents/skills"
)

func ApplyCapabilities(_ context.Context, e capsync.Env, p capsync.Plan) error {
	if p.ManagedOnly {
		for _, root := range []string{SkillsDir, SharedSkillsDir} {
			if err := capsync.RemoveUnmanagedSkills(e, root, Agent); err != nil {
				return fmt.Errorf("cursor unmanaged skills: %w", err)
			}
		}
	}
	if err := capsync.SyncSkills(e, SkillsDir, capsync.For(p.Skills, Agent), p.Skills); err != nil {
		return fmt.Errorf("cursor skills: %w", err)
	}
	return nil
}
