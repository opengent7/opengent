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

func (r *T3Runtime) Start(env map[string]string, prelaunch []File) error {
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

func (r *T3Runtime) Stop() {
	r.keyMu.Lock()
	dir := r.ephemeralDir
	r.ephemeralKey = ""
	r.keyMu.Unlock()
	r.Proc.Stop(r.Grace)
	r.clearEphemeralKeyFile(dir)
}
