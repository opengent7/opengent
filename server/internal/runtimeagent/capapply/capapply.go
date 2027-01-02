package capapply

import (
	"context"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/antigravity"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/claudecode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/codex"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/cursor"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/opencode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/pi"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/qwencode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const applyTimeout = 5 * time.Minute

type adapterSpec struct {
	agent string
	fn    func(context.Context, capsync.Env, capsync.Plan) error
}

var adapters = []adapterSpec{
	{claudecode.Agent, claudecode.ApplyCapabilities},
	{codex.Agent, codex.ApplyCapabilities},
	{opencode.Agent, opencode.ApplyCapabilities},
	{pi.Agent, pi.ApplyCapabilities},
	{antigravity.Agent, antigravity.ApplyCapabilities},
	{qwencode.Agent, qwencode.ApplyCapabilities},
	{cursor.Agent, cursor.ApplyCapabilities},
}

func Apply(ctx context.Context, home string, plan capsync.Plan, runner capsync.Runner) capsync.Report {
	rep := capsync.Report{}
	ctx, cancel := context.WithTimeout(ctx, applyTimeout)
	defer cancel()
	if runner == nil {
		runner = capsync.ExecRunner{Dir: home}
	}
	e := capsync.Env{
		Home:              home,
		Runner:            runner,
		Report:            &rep,
		PreVerifiedSkills: plan.PreVerifiedSkills,
		CleanedSkillRoots: map[string]bool{},
	}
	if ctx.Err() == nil {
		verified, err := capsync.SyncSkillDirs(e, capsync.SkillStore, plan.Skills)
		if verified != nil {
			e.PreSyncedSkills = verified
			if err != nil {
				rep.Fail("skills: %v", err)
			}
		}
	}
	for _, apply := range adapters {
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
	if ctx.Err() == nil {
		if err := syncManagedSkillLedger(home, plan.ManagedSkillStates); err != nil {
			rep.Fail("managed skills ledger: %v", err)
		}
	}
	slices.Sort(rep.Removed)
	rep.Removed = slices.Compact(rep.Removed)
	slices.Sort(rep.PreVerifiedSkillMisses)
	rep.PreVerifiedSkillMisses = slices.Compact(rep.PreVerifiedSkillMisses)
	return rep
}
