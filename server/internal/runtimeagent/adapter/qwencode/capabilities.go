package qwencode

import (
	"context"
	"fmt"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const Agent = Key

const (
	// Qwen Code 全局用户 Skill 目录。
	SkillsDir = ".qwen/skills"
	// SharedSkillsDir 为通用用户 Skill 目录，仅托管模式下同步清理。
	SharedSkillsDir = ".agents/skills"
)

func ApplyCapabilities(_ context.Context, e capsync.Env, p capsync.Plan) error {
	if p.ManagedOnly {
		for _, root := range []string{SkillsDir, SharedSkillsDir} {
			if err := capsync.RemoveUnmanagedSkills(e, root, Agent); err != nil {
				return fmt.Errorf("qwen-code unmanaged skills: %w", err)
			}
		}
	}
	if err := capsync.SyncSkills(e, SkillsDir, capsync.For(p.Skills, Agent), p.Skills); err != nil {
		return fmt.Errorf("qwen-code skills: %w", err)
	}
	return nil
}
