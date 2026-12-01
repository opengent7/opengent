package oginit

import (
	"context"
	"time"
)

// T3Runtime 用 Proc 以 agent 身份运行 T3 Runtime（实现 Runtime 接口）。
type T3Runtime struct {
	Proc  *Proc
	Agent *AgentExec
	// Grace 是重启或停止时等待 T3 优雅退出的时间。
	Grace time.Duration
}

// Start 以给定环境变量（重新）启动 T3 Runtime。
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

// Status 返回 T3 Runtime 的运行状态。
func (r *T3Runtime) Status() Status {
	running, restarts := r.Proc.State()
	return Status{RuntimeRunning: running, Restarts: restarts}
}

// Stop 停止 T3 Runtime（不再重启，直到下一次 Start）。
func (r *T3Runtime) Stop() { r.Proc.Stop(r.Grace) }
