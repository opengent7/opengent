package pi

import (
	"context"
	"fmt"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const Agent = "pi"

const (
	// Pi 全局用户 Skill 目录（与 .pi/agent/models.json 同属 ~/.pi/agent）。
	SkillsDir = ".pi/agent/skills"
	// SharedSkillsDir 为 Pi 兼容扫描的通用用户 Skill 目录。
	SharedSkillsDir = ".agents/skills"
)

func ApplyCapabilities(_ context.Context, e capsync.Env, p capsync.Plan) error {
	if p.ManagedOnly {
		for _, root := range []string{SkillsDir, SharedSkillsDir} {
			if err := capsync.RemoveUnmanagedSkills(e, root, Agent); err != nil {
				return fmt.Errorf("pi unmanaged skills: %w", err)
			}
		}
	}
	if err := capsync.SyncSkills(e, SkillsDir, capsync.For(p.Skills, Agent), p.Skills); err != nil {
		return fmt.Errorf("pi skills: %w", err)
	}
	return nil
}
