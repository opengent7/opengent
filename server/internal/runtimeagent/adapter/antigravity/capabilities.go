package antigravity

import (
	"context"
	"fmt"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const Agent = "antigravity"

const (
	// Antigravity (agy) 首选用户 Skill 目录，供 agy 与 T3 私有 GEMINI_HOME 软链读取。
	SkillsDir = ".gemini/config/skills"
	// CLISkillsDir 为 Antigravity CLI 额外扫描的用户 Skill 目录，仅托管模式下同步清理。
	CLISkillsDir = ".gemini/antigravity-cli/skills"
)

func ApplyCapabilities(_ context.Context, e capsync.Env, p capsync.Plan) error {
	if p.ManagedOnly {
		for _, root := range []string{SkillsDir, CLISkillsDir} {
			if err := capsync.RemoveUnmanagedSkills(e, root, Agent); err != nil {
				return fmt.Errorf("antigravity unmanaged skills: %w", err)
			}
		}
	}
	if err := capsync.SyncSkills(e, SkillsDir, capsync.For(p.Skills, Agent), p.Skills); err != nil {
		return fmt.Errorf("antigravity skills: %w", err)
	}
	return nil
}
