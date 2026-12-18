package oginit

import (
	"context"
	"time"
)

type T3Runtime struct {
	Proc  *Proc
	Agent *AgentExec
	Grace time.Duration
}

func (r *T3Runtime) Start(env map[string]string, prelaunch []File) error {
	spec := r.Agent.RuntimeSpec(env)
	if len(prelaunch) > 0 {
		spec.BeforeStart = func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			return r.Agent.WriteFiles(ctx, prelaunch)
		}
	}
	r.Proc.Run(spec, r.Grace)
	return nil
}

func (r *T3Runtime) Status() Status {
	running, restarts, runRestarts, lastExitCode := r.Proc.RunState()
	return Status{
		RuntimeRunning: running,
		Restarts:       restarts,
		RunRestarts:    runRestarts,
		LastExitCode:   lastExitCode,
	}
}

func (r *T3Runtime) Stop() { r.Proc.Stop(r.Grace) }
