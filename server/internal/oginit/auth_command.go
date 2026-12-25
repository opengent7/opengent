package oginit

import (
	"bytes"
	"context"
	"errors"
	"time"
)

const (
	envT3AuthKeyStdin    = "T3CODE_OPENGENT_AUTH_KEY_STDIN"
	envT3SessionKeyStdin = "T3CODE_OPENGENT_SESSION_KEY_STDIN"
	sessionKeySize       = 32
)

var errAuthBootChanged = errors.New("T3 authentication process changed")

type t3AuthBoot struct {
	proc            *Proc
	id              int64
	dir             string
	payload         string
	sessionKey      []byte
	done            chan struct{}
	projToken       []byte
	projTokenExpiry time.Time
}

func (a *AgentExec) replaceAuthBoot(boot *t3AuthBoot) {
	a.authMu.Lock()
	defer a.authMu.Unlock()
	if a.auth != nil {
		if a.auth.done != nil {
			close(a.auth.done)
		}
		clear(a.auth.sessionKey)
		clear(a.auth.projToken)
		a.auth.projToken = nil
		a.auth.projTokenExpiry = time.Time{}
	}
	a.auth = boot
}

func (a *AgentExec) authBoot() *t3AuthBoot {
	a.authMu.Lock()
	defer a.authMu.Unlock()
	return a.auth
}

func (b *t3AuthBoot) active() bool {
	if b == nil || b.proc == nil {
		return false
	}
	select {
	case <-b.done:
		return false
	default:
	}
	b.proc.mu.Lock()
	defer b.proc.mu.Unlock()
	return b.proc.running && b.proc.currentBootID == b.id
}

func (a *AgentExec) runT3Auth(ctx context.Context, boot *t3AuthBoot, args ...string) ([]byte, error) {
	if !boot.active() {
		return nil, errAuthBootChanged
	}
	env := []string{"T3CODE_OPENGENT_PLATFORM=1"}
	var input []byte
	if boot.payload != "" {
		if boot.dir == "" || len(boot.payload) > maxT3SecretStoreKeyBytes {
			return nil, errors.New("invalid T3 authentication key input")
		}
		env = append(env, EnvT3EphemeralSecretsDir+"="+boot.dir, EnvT3EphemeralSecretsReady+"=1", envT3AuthKeyStdin+"=1")
		input = []byte(boot.payload)
	} else {
		if len(args) < 2 || args[0] != "session" || args[1] != "issue" {
			return nil, errors.New("T3 access changes require the supervisor loopback endpoint")
		}
		a.authMu.Lock()
		if a.auth != boot || len(boot.sessionKey) != sessionKeySize {
			a.authMu.Unlock()
			return nil, errAuthBootChanged
		}
		input = bytes.Clone(boot.sessionKey)
		a.authMu.Unlock()
		env = append(env, envT3SessionKeyStdin+"=helper")
	}
	defer clear(input)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-boot.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	out, err := a.runEnv(ctx, 60*time.Second, env, input, a.T3Bin, append([]string{"auth"}, args...)...)
	if a.authBoot() != boot || !boot.active() {
		return nil, errAuthBootChanged
	}
	return out, err
}
