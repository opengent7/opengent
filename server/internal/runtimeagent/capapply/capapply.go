// Package capapply 在实例内以 agent 身份执行 Skill、MCP 与 Agent 插件的同步计划（og-init write-capabilities 子命令），
// 依次交给各 Agent 的适配器（Claude Code、Codex；需求文档 §9.8，D-034）。一个 Agent 失败不影响另一个。
package capapply

import (
	"context"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/claudecode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/codex"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

// Apply 执行计划，返回警告（冲突、跳过的条目、命令失败），不含密钥。
func Apply(ctx context.Context, home string, plan capsync.Plan, runner capsync.Runner) capsync.Report {
	rep := capsync.Report{}
	if runner == nil {
		runner = capsync.ExecRunner{Dir: home}
	}
	e := capsync.Env{Home: home, Runner: runner, Report: &rep}
	for _, apply := range []struct {
		agent string
		fn    func(context.Context, capsync.Env, capsync.Plan) error
	}{{claudecode.Agent, claudecode.ApplyCapabilities}, {codex.Agent, codex.ApplyCapabilities}} {
		if err := apply.fn(ctx, e, plan); err != nil {
			rep.Warn("%s: %v", apply.agent, err)
		}
	}
	return rep
}
