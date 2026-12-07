package capapply

import (
	"context"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/claudecode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/codex"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

// 小于外层 8m 超时，为文件/密钥写入与启动 T3 留出余量。
const applyTimeout = 5 * time.Minute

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
	slices.Sort(rep.Removed)
	rep.Removed = slices.Compact(rep.Removed)
	return rep
}
