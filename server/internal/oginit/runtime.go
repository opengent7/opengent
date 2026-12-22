package oginit

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type T3Runtime struct {
	Proc  *Proc
	Agent *AgentExec
	Grace time.Duration

	keyMu        sync.Mutex
	ephemeralDir string
	ephemeralKey string
}

type EphemeralKeyRuntime interface {
	SetEphemeralKey(dir, payload string)
}

func (r *T3Runtime) SetEphemeralKey(dir, payload string) {
	r.keyMu.Lock()
	r.ephemeralDir = dir
	r.ephemeralKey = payload
	r.keyMu.Unlock()
}

func (r *T3Runtime) clearEphemeralKeyFile(dir string) {
	if dir == "" {
		return
	}
	_ = os.Remove(filepath.Join(dir, T3SecretStoreKeyFile))
}

func (r *T3Runtime) buildSpec(env map[string]string, prelaunch []File) ProcSpec {
	spec := r.Agent.RuntimeSpec(env)
	r.keyMu.Lock()
	ephemeralDir := r.ephemeralDir
	ephemeralKey := r.ephemeralKey
	r.keyMu.Unlock()

	if len(prelaunch) > 0 || ephemeralKey != "" {
		spec.BeforeStart = func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			if len(prelaunch) > 0 {
				if err := r.Agent.WriteFiles(ctx, prelaunch); err != nil {
					r.clearEphemeralKeyFile(ephemeralDir)
					return err
				}
			}
			if ephemeralKey != "" {
				if err := r.Agent.WriteT3EphemeralKey(ctx, ephemeralKey); err != nil {
					r.clearEphemeralKeyFile(ephemeralDir)
					return err
				}
			}
			return nil
		}
		if ephemeralKey != "" {
			spec.AfterAttempt = func() {
				r.clearEphemeralKeyFile(ephemeralDir)
			}
		}
	}
	return spec
}

func (r *T3Runtime) Start(env map[string]string, prelaunch []File) error {
	r.Proc.Run(r.buildSpec(env, prelaunch), r.Grace)
	return nil
}

func (r *T3Runtime) AcquireQuiescentColdStart(idleTimeout time.Duration) (string, bool) {
	return r.Proc.AcquireQuiescentColdStart(idleTimeout)
}

func (r *T3Runtime) EnterColdStartReservation(ctx context.Context, id string, idleTimeout time.Duration) (context.Context, func(), error) {
	return r.Proc.EnterColdStartReservation(ctx, id, idleTimeout)
}

func (r *T3Runtime) ReleaseColdStart(id string) bool {
	return r.Proc.ReleaseColdStart(id)
}

func (r *T3Runtime) BeginUnreservedMutation() (func(), error) {
	return r.Proc.BeginUnreservedMutation()
}

func (r *T3Runtime) StartFromQuiescentReservation(id string, env map[string]string, prelaunch []File) error {
	return r.Proc.StartFromQuiescentReservation(id, r.buildSpec(env, prelaunch))
}

func (r *T3Runtime) CurrentBootID() int64 {
	return r.Proc.CurrentBootID()
}

func (r *T3Runtime) QuiescentStoppedBootID() (int64, bool) {
	return r.Proc.QuiescentStoppedBootID()
}

func (r *T3Runtime) Status() Status {
	running, restarts, runRestarts, lastExitCode := r.Proc.RunState()
	return Status{
		RuntimeRunning:       running,
		Restarts:             restarts,
		RunRestarts:          runRestarts,
		LastExitCode:         lastExitCode,
		CurrentProcessBootID: r.Proc.CurrentBootID(),
	}
}

func (r *T3Runtime) Stop() {
	r.keyMu.Lock()
	dir := r.ephemeralDir
	r.ephemeralKey = ""
	r.keyMu.Unlock()
	r.Proc.Stop(r.Grace)
	r.clearEphemeralKeyFile(dir)
}
