package oginit

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func authCommandFixture(t *testing.T, payload string) (*T3Runtime, ProcSpec) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "t3")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
if [ "$1" = "write-ephemeral-key" ]; then
    cat >/dev/null
    exit 0
fi
test "$1" = auth
test -z "${T3CODE_OPENGENT_SECRET_STORE_KEY_FILE-}"
test -z "${PERSONAL_MARKER-}"
test -z "${OPENGENT_EGRESS_PROXY-}"
test "$T3CODE_OPENGENT_PLATFORM" = 1
if [ -f "$HOME/transient" ]; then
    test "$T3CODE_OPENGENT_SESSION_KEY_STDIN" = helper
    test -z "${T3CODE_OPENGENT_AUTH_KEY_STDIN-}"
    test -z "${T3CODE_OPENGENT_EPHEMERAL_SECRETS_READY-}"
    test "$2 $3 $4" = "session issue --json"
    test "$(wc -c)" -eq 32
else
    test -z "${T3CODE_OPENGENT_SESSION_KEY_STDIN-}"
    test "$T3CODE_OPENGENT_EPHEMERAL_SECRETS_READY" = 1
    test "$T3CODE_OPENGENT_EPHEMERAL_SECRETS_DIR" = "$HOME"
    test "$T3CODE_OPENGENT_AUTH_KEY_STDIN" = 1
    test "$(cat)" = fixture-stdin-only
    case "$*" in *fixture-stdin-only*) exit 2;; esac
    if env | grep -q fixture-stdin-only; then exit 3; fi
fi
if [ -f "$HOME/hold" ]; then
    touch "$HOME/entered"
    exec sleep 30
fi
case "$2 $3" in
    "pairing create") echo '{"id":"pair","credential":"fixture"}';;
    "session issue") echo '{"sessionId":"test-id","token":"fixture","expiresAt":"%s"}';;
    "session list")
        if [ -f "$HOME/sessions" ]; then
            cat "$HOME/sessions"
        else
            echo '[{"sessionId":"member","client":{"label":"opengent"}}]'
        fi;;
    "session revoke") test "$4" = member;;
    *) exit 4;;
esac
`, time.Now().Add(5*time.Minute).UTC().Format(time.RFC3339))
	require.NoError(t, os.WriteFile(bin, []byte(script), 0o700)) //nolint:gosec // Test-only CLI executable.
	if payload == "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "transient"), nil, 0o600))
	}
	a := &AgentExec{Home: dir, T3Bin: bin, Self: bin, skipCredentials: true}
	rt := &T3Runtime{Agent: a, Proc: NewProc("auth", io.Discard, slog.Default())}
	rt.SetEphemeralKey(dir, payload)
	spec := rt.buildSpec(map[string]string{"PERSONAL_MARKER": "member", envT3SessionKeyStdin: "spoof", "T3CODE_BOOTSTRAP_FD": "0"}, nil)
	a.helperPath = filepath.Join(dir, "registry.json")
	input, err := spec.BeforeStart(t.Context())
	require.NoError(t, err)
	if payload == "" {
		require.Len(t, input, sessionKeySize)
		require.True(t, bytes.Equal(input, a.authBoot().sessionKey))
		require.Contains(t, spec.Env, envT3SessionKeyStdin+"=serve")
		clear(input)
	} else {
		require.Empty(t, input)
		require.NotContains(t, spec.Env, envT3SessionKeyStdin+"=serve")
	}
	require.NotContains(t, spec.Env, envT3SessionKeyStdin+"=spoof")
	require.NotContains(t, spec.Env, "T3CODE_BOOTSTRAP_FD=0")
	rt.Proc.currentBootID = 1
	rt.Proc.running = true
	t.Cleanup(rt.Stop)
	return rt, spec
}

func TestT3AuthRevokeList(t *testing.T) {
	t.Parallel()
	rt, _ := authCommandFixture(t, "fixture-stdin-only")
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{"[]", true},
		{"null", false},
		{"[null]", false},
		{"[{}]", false},
		{`[{"sessionId":" "}]`, false},
		{`[{"sessionId":"member"},{}]`, false},
	} {
		require.NoError(t, os.WriteFile(filepath.Join(rt.Agent.Home, "sessions"), []byte(tc.body), 0o600))
		count, err := rt.Agent.RevokeSessions(t.Context(), "")
		require.Equal(t, tc.ok, err == nil, tc.body)
		require.Zero(t, count)
	}
}

func TestT3AuthCommandIsolatedInput(t *testing.T) {
	for _, tc := range []struct{ name, payload string }{
		{"managed", "fixture-stdin-only"},
		{"transient", ""},
		{"wrong", "invalid-fixture"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("T3CODE_OPENGENT_AUTH_KEY_STDIN", "spoof")
			rt, spec := authCommandFixture(t, tc.payload)
			for _, v := range spec.Env {
				require.False(t, strings.HasPrefix(v, "T3CODE_OPENGENT_AUTH_KEY_STDIN="))
			}
			a := rt.Agent
			_, err := a.IssueSession(t.Context(), DrainScopes, "10m", "opengent-drain")
			if tc.name == "wrong" {
				require.Error(t, err)
				require.NotContains(t, err.Error(), tc.payload)
				require.NoFileExists(t, a.helperPath)
				return
			}
			require.NoError(t, err)
			require.True(t, a.isIssuedHelper("test-id", "opengent-drain", DrainScopes))
			_, err = a.IssuePairing(t.Context(), MemberScopes, "opengent")
			if tc.payload == "" {
				require.ErrorContains(t, err, "loopback")
				_, err = a.RevokeSessions(t.Context(), "")
				require.ErrorContains(t, err, "loopback")
				return
			}
			require.NoError(t, err)
			count, err := a.RevokeSessions(t.Context(), "")
			require.NoError(t, err)
			require.Equal(t, 1, count)
		})
	}
}

func TestT3AuthSessionKeyPerAttempt(t *testing.T) {
	t.Parallel()
	rt, spec := authCommandFixture(t, "")
	a := rt.Agent
	old := a.authBoot()
	saved := bytes.Clone(old.sessionKey)
	defer clear(saved)
	spec.AfterAttempt()
	require.True(t, bytes.Equal(old.sessionKey, make([]byte, sessionKeySize)))
	_, err := a.IssueSession(t.Context(), AdminScopes, "10m", "opengent-admin")
	require.ErrorIs(t, err, errAuthBootChanged)
	input, err := spec.BeforeStart(t.Context())
	require.NoError(t, err)
	defer clear(input)
	require.False(t, bytes.Equal(input, saved))
	require.True(t, bytes.Equal(input, a.authBoot().sessionKey))
	require.False(t, a.authBoot().active())
	rt.Proc.currentBootID++
	_, err = a.IssueSession(t.Context(), AdminScopes, "10m", "opengent-admin")
	require.NoError(t, err)
	key := a.authBoot().sessionKey
	rt.Stop()
	require.True(t, bytes.Equal(key, make([]byte, sessionKeySize)))
}

func TestT3AuthRequiresActiveBootAndRegistry(t *testing.T) {
	t.Parallel()
	a := &AgentExec{helperPath: filepath.Join(t.TempDir(), "registry.json")}
	_, err := a.IssueSession(t.Context(), AdminScopes, "10m", "opengent-admin")
	require.ErrorIs(t, err, errAuthBootChanged)
	require.NoFileExists(t, a.helperPath)
	rt, _ := authCommandFixture(t, "")
	rt.Agent.helperPath = ""
	_, err = rt.Agent.IssueSession(t.Context(), AdminScopes, "10m", "opengent-admin")
	require.ErrorContains(t, err, "registry")
}

func TestT3AuthCommandInvalidation(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"stop", "reconfigure", "exit", "deadline"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			rt, spec := authCommandFixture(t, "fixture-stdin-only")
			a := rt.Agent
			require.NoError(t, os.WriteFile(filepath.Join(a.Home, "hold"), nil, 0o600))
			timeout := 5 * time.Second
			if action == "deadline" {
				timeout = 800 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := a.IssueSession(ctx, DrainScopes, "10m", "opengent-drain")
				done <- err
			}()
			require.Eventually(t, func() bool {
				_, err := os.Stat(filepath.Join(a.Home, "entered"))
				return err == nil
			}, 2*time.Second, 10*time.Millisecond)
			switch action {
			case "stop":
				rt.Stop()
			case "reconfigure":
				rt.SetEphemeralKey(a.Home, "new")
			case "exit":
				spec.AfterAttempt()
			}
			select {
			case err := <-done:
				require.Error(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("auth was not cancelled")
			}
			require.NoFileExists(t, a.helperPath)
			if action != "deadline" {
				require.NoError(t, os.Remove(filepath.Join(a.Home, "hold")))
				_, err := a.IssuePairing(t.Context(), MemberScopes, "opengent")
				require.Error(t, err)
			}
		})
	}
}

func TestT3AuthBootRetry(t *testing.T) {
	t.Parallel()
	rt, first := authCommandFixture(t, "fixture-stdin-only")
	dir := rt.Agent.Home
	rt.SetEphemeralKey(dir, "fixture-stdin-only")
	_, err := first.BeforeStart(t.Context())
	require.ErrorIs(t, err, errAuthBootChanged)
	spec := rt.buildSpec(nil, nil)
	rt.Proc.running = false
	self := rt.Agent.Self
	rt.Agent.Self = filepath.Join(dir, "unavailable")
	_, err = spec.BeforeStart(t.Context())
	require.Error(t, err)
	spec.AfterAttempt()
	require.False(t, rt.Agent.authBoot().active())
	require.NoFileExists(t, filepath.Join(dir, T3SecretStoreKeyFile))
	rt.Agent.Self = self
	_, err = spec.BeforeStart(t.Context())
	require.NoError(t, err)
	require.False(t, rt.Agent.authBoot().active())
	rt.Proc.currentBootID++
	rt.Proc.running = true
	first.AfterAttempt()
	_, err = rt.Agent.IssuePairing(t.Context(), MemberScopes, "opengent")
	require.NoError(t, err)
	spec.AfterAttempt()
	require.False(t, rt.Agent.authBoot().active())
	rt.Stop()
	_, err = spec.BeforeStart(t.Context())
	require.ErrorIs(t, err, errAuthBootChanged)
}
