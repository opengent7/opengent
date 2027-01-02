package oginit

import (
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

type T3Runtime struct {
	Proc  *Proc
	Agent *AgentExec
	Grace time.Duration

	keyMu         sync.Mutex
	ephemeralDir  string
	ephemeralKey  string
	keyGeneration uint64
}

type EphemeralKeyRuntime interface {
	SetEphemeralKey(dir, payload string)
}

func (r *T3Runtime) SetEphemeralKey(dir, payload string) {
	r.keyMu.Lock()
	r.invalidateAuth()
	r.ephemeralDir = dir
	r.ephemeralKey = payload
	r.keyMu.Unlock()
}

func (r *T3Runtime) invalidateAuth() {
	r.keyGeneration++
	if r.Agent != nil {
		r.Agent.replaceAuthBoot(&t3AuthBoot{})
	}
}

func (r *T3Runtime) clearEphemeralKeyFile(dir string) {
	if dir == "" {
		return
	}
	_ = os.Remove(filepath.Join(dir, T3SecretStoreKeyFile))
}

func (r *T3Runtime) buildSpec(env map[string]string, prelaunch []File) ProcSpec {
	return r.buildSpecWithOptions(env, prelaunch, false)
}

func (r *T3Runtime) buildSpecWithOptions(env map[string]string, prelaunch []File, skipInitialPrelaunchWrite bool) ProcSpec {
	spec := r.Agent.RuntimeSpec(env)
	r.keyMu.Lock()
	generation, dir := r.keyGeneration, r.ephemeralDir
	if r.ephemeralKey == "" {
		spec.Env = append(spec.Env, envT3SessionKeyStdin+"=serve")
	}
	r.keyMu.Unlock()
	var skippedInitialPrelaunch atomic.Bool
	spec.BeforeStart = func(ctx context.Context) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		r.keyMu.Lock()
		if r.keyGeneration != generation {
			r.keyMu.Unlock()
			return nil, errAuthBootChanged
		}
		payload := r.ephemeralKey
		r.keyMu.Unlock()
		if len(prelaunch) > 0 && (!skipInitialPrelaunchWrite || !skippedInitialPrelaunch.CompareAndSwap(false, true)) {
			if err := r.Agent.WriteFiles(ctx, prelaunch); err != nil {
				return nil, err
			}
		}
		if payload != "" {
			if err := r.Agent.WriteT3EphemeralKey(ctx, payload); err != nil {
				r.clearEphemeralKeyFile(dir)
				return nil, err
			}
		}
		r.keyMu.Lock()
		defer r.keyMu.Unlock()
		if r.keyGeneration != generation || ctx.Err() != nil {
			r.clearEphemeralKeyFile(dir)
			return nil, errAuthBootChanged
		}
		boot := &t3AuthBoot{
			proc: r.Proc, id: r.Proc.CurrentBootID() + 1, dir: dir, payload: payload, done: make(chan struct{}),
		}
		if payload == "" {
			boot.sessionKey = make([]byte, sessionKeySize)
			rand.Read(boot.sessionKey)
		}
		input := bytes.Clone(boot.sessionKey)
		r.Agent.replaceAuthBoot(boot)
		return input, nil
	}
	spec.AfterAttempt = func() {
		r.keyMu.Lock()
		defer r.keyMu.Unlock()
		if r.keyGeneration == generation {
			r.Agent.replaceAuthBoot(&t3AuthBoot{})
			r.clearEphemeralKeyFile(dir)
		}
	}
	return spec
}

func (r *T3Runtime) Start(env map[string]string, prelaunch []File) error {
	r.Proc.Run(r.buildSpec(env, prelaunch), r.Grace)
	return nil
}

func (r *T3Runtime) StartWithPrewrittenPrelaunch(env map[string]string, prelaunch []File) error {
	r.Proc.Run(r.buildSpecWithOptions(env, prelaunch, true), r.Grace)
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

func (r *T3Runtime) StartFromQuiescentReservationWithPrewrittenPrelaunch(id string, env map[string]string, prelaunch []File) error {
	return r.Proc.StartFromQuiescentReservation(id, r.buildSpecWithOptions(env, prelaunch, true))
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
	r.invalidateAuth()
	r.ephemeralKey = ""
	r.keyMu.Unlock()
	r.Proc.Stop(r.Grace)
	r.clearEphemeralKeyFile(dir)
}
