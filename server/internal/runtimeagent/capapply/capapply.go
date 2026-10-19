// Package capapply 在实例内以 agent 身份执行 Skill、MCP 与 Agent 插件的同步计划（og-init write-capabilities 子命令），
// 依次交给各 Agent 的适配器（Claude Code、Codex；需求文档 §9.8，D-034）。一个 Agent 失败不影响另一个。
package capapply

import (
	"context"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/claudecode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/codex"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

// applyTimeout 给前置文件/密钥写入以及 og-init 启动 Runtime、编码响应预留至少一分钟。
const applyTimeout = 5 * time.Minute

// Apply 执行计划，返回不含密钥的同步报告。
func Apply(ctx context.Context, home string, plan capsync.Plan, runner capsync.Runner) capsync.Report {
	rep := capsync.Report{}
	ctx, cancel := context.WithTimeout(ctx, applyTimeout)
	defer cancel()
	if runner == nil {
		runner = capsync.ExecRunner{Dir: home}
	}
	e := capsync.Env{Home: home, Runner: runner, Report: &rep}
	for _, apply := range []struct {
		agent string
		fn    func(context.Context, capsync.Env, capsync.Plan) error
	}{{claudecode.Agent, claudecode.ApplyCapabilities}, {codex.Agent, codex.ApplyCapabilities}} {
		if err := ctx.Err(); err != nil {
			rep.Fail("capability apply: %v", err)
			break
		}
		if err := apply.fn(ctx, e, plan); err != nil {
			rep.Fail("%s: %v", apply.agent, err)
		}
		if err := ctx.Err(); err != nil {
			rep.Fail("capability apply: %v", err)
			break
		}
	}
	// 同一插件可能在用户与项目配置中同时启用；审计只记录去重后的名称。
	slices.Sort(rep.Removed)
	rep.Removed = slices.Compact(rep.Removed)
	return rep
}
