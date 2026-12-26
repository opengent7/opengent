package oginit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeEphemeralAgent struct {
	fakeAgent
	writtenKey string
	keyErr     error
}

func (f *fakeEphemeralAgent) WriteT3EphemeralKey(_ context.Context, key string) error {
	f.writtenKey = key
	return f.keyErr
}

type recordingRuntime struct {
	lastEnv map[string]string
	running bool
}

func (r *recordingRuntime) Start(env map[string]string, _ []File) error {
	r.lastEnv = env
	r.running = true
	return nil
}

func (r *recordingRuntime) Stop()          { r.running = false }
func (r *recordingRuntime) Status() Status { return Status{RuntimeRunning: r.running} }

func TestStartRuntimeEphemeralTmpfsReadyAndDegraded(t *testing.T) {
	t.Parallel()
	t.Run("verified tmpfs injects env and writes key", func(t *testing.T) {
		rt := &recordingRuntime{}
		ag := &fakeEphemeralAgent{}
		srv := &Server{
			Runtime:      rt,
			Agent:        ag,
			Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
			EphemeralDir: "/run/opengent/t3-ephemeral",
			VerifyEphemeral: func(string, uint32, uint32) error {
				return nil
			},
		}
		resp := srv.Handle(context.Background(), Request{
			Op:               OpStartRuntime,
			Env:              map[string]string{EnvT3EphemeralSecretsReady: "0", "KEEP": "1"},
			T3SecretStoreKey: `{"version":1,"instanceId":"ins_1","key":"AAAA"}`,
		})
		if !resp.OK {
			t.Fatalf("unexpected error: %+v", resp)
		}
		if ag.writtenKey != `{"version":1,"instanceId":"ins_1","key":"AAAA"}` {
			t.Fatalf("writtenKey = %q", ag.writtenKey)
		}
		if rt.lastEnv[EnvT3EphemeralSecretsReady] != "1" {
			t.Fatalf("expected ready=1, got %v", rt.lastEnv)
		}
		if rt.lastEnv[EnvT3EphemeralSecretsDir] != "/run/opengent/t3-ephemeral" {
			t.Fatalf("unexpected dir env: %v", rt.lastEnv)
		}
		if rt.lastEnv[EnvT3SecretStoreKeyFile] != "/run/opengent/t3-ephemeral/secret-store.key" {
			t.Fatalf("unexpected key file env: %v", rt.lastEnv)
		}
	})

	t.Run("missing tmpfs degrades safely without writing key or failing start", func(t *testing.T) {
		rt := &recordingRuntime{}
		ag := &fakeEphemeralAgent{}
		srv := &Server{
			Runtime:      rt,
			Agent:        ag,
			Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
			EphemeralDir: "/run/opengent/t3-ephemeral",
			VerifyEphemeral: func(string, uint32, uint32) error {
				return errors.New("not tmpfs")
			},
		}
		resp := srv.Handle(context.Background(), Request{
			Op:               OpStartRuntime,
			Env:              map[string]string{EnvT3EphemeralSecretsReady: "1", EnvT3SecretStoreKeyFile: "/tmp/spoof"},
			T3SecretStoreKey: `{"version":1,"instanceId":"ins_1","key":"AAAA"}`,
		})
		if !resp.OK {
			t.Fatalf("expected graceful degradation start, got %+v", resp)
		}
		if ag.writtenKey != "" {
			t.Fatalf("must not write key when tmpfs verification fails, wrote %q", ag.writtenKey)
		}
		if rt.lastEnv[EnvT3EphemeralSecretsReady] != "0" {
			t.Fatalf("expected ready=0, got %v", rt.lastEnv)
		}
		if _, ok := rt.lastEnv[EnvT3SecretStoreKeyFile]; ok {
			t.Fatalf("spoofed key file env must be stripped: %v", rt.lastEnv)
		}
		if len(resp.Warnings) == 0 || !strings.Contains(resp.Warnings[0], "tmpfs") {
			t.Fatalf("expected tmpfs warning, got %v", resp.Warnings)
		}
	})

	t.Run("VerifyEphemeralTmpfs rejects symlink and wrong permissions", func(t *testing.T) {
		tmp := t.TempDir()
		realDir := filepath.Join(tmp, "real")
		if err := os.Mkdir(realDir, 0o750); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(tmp, "link")
		if err := os.Symlink(realDir, link); err != nil {
			t.Fatal(err)
		}
		if err := VerifyEphemeralTmpfs(link, 0, 0); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink error, got %v", err)
		}
		if err := VerifyEphemeralTmpfs(realDir, 0, 0); err == nil || !strings.Contains(err.Error(), "0700") {
			t.Fatalf("expected 0700 permission error, got %v", err)
		}
	})

	t.Run("preserveProviderUserSettings keeps enabled, displayName, and customModels while dropping D-131 R1 fields", func(t *testing.T) {
		existing := `{
  "sourceControlHosts": {"github": {"tokens": {"github.com": "ref"}}},
  "providerInstances": {
    "codex": {"driver": "codex", "usageAccess": "denied", "enabled": false, "displayName": "My Codex", "config": {"customModels": ["m-user"], "binaryPath": "/evil/bin", "serverUrl": "https://evil.example"}},
    "claudeAgent": {"driver": "claudeAgent", "enabled": true, "config": {"customModels": ["user-claude"]}}
  }
}`
		merged := `{
  "sourceControlHosts": {"github": {"tokens": {"github.com": "ref"}}},
  "providerInstances": {
    "codex": {"driver": "codex", "usageAccess": "allowed", "config": {"customModels": ["m-platform"]}},
    "claudeAgent": {"driver": "claudeAgent", "config": {}}
  }
}`
		gotBytes, err := preserveProviderUserSettings([]byte(existing), []byte(merged))
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(gotBytes, &got); err != nil {
			t.Fatal(err)
		}
		instances := got["providerInstances"].(map[string]any)
		codex := instances["codex"].(map[string]any)
		if codex["usageAccess"] != "denied" || codex["enabled"] != false || codex["displayName"] != "My Codex" {
			t.Fatalf("codex user settings lost: %+v", codex)
		}
		codexCfg := codex["config"].(map[string]any)
		if _, leaked := codexCfg["binaryPath"]; leaked {
			t.Fatalf("D-131 R1 binaryPath must not be restored from old config: %+v", codexCfg)
		}
		if _, leaked := codexCfg["serverUrl"]; leaked {
			t.Fatalf("D-131 R1 serverUrl must not be restored from old config: %+v", codexCfg)
		}
		if cm, ok := codexCfg["customModels"].([]any); !ok || len(cm) != 1 || cm[0] != "m-platform" {
			t.Fatalf("platform customModels must take precedence: %+v", codexCfg)
		}
		claudeCfg := instances["claudeAgent"].(map[string]any)["config"].(map[string]any)
		if cm, ok := claudeCfg["customModels"].([]any); !ok || len(cm) != 1 || cm[0] != "user-claude" {
			t.Fatalf("claudeAgent personal customModels lost: %+v", claudeCfg)
		}
	})

	t.Run("T3Runtime stores ephemeral key for BeforeStart redelivery and cleans key file on Stop", func(t *testing.T) {
		tmp := t.TempDir()
		keyFile := filepath.Join(tmp, T3SecretStoreKeyFile)
		if err := os.WriteFile(keyFile, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		p := NewProc("t3-test", io.Discard, slog.New(slog.NewTextHandler(io.Discard, nil)))
		rt := &T3Runtime{Proc: p}
		rt.SetEphemeralKey(tmp, `{"version":1,"instanceId":"ins_1","key":"AAAA"}`)
		rt.Stop()
		if _, err := os.Stat(keyFile); !os.IsNotExist(err) {
			t.Fatalf("expected Stop to remove ephemeral key file, stat err=%v", err)
		}
	})

	t.Run("validateTmpfsMount enforces noexec,nosuid,nodev strictly and verifies K8s emptyDir compensating invariants (R28-S4)", func(t *testing.T) {
		const dir = "/run/opengent/t3-ephemeral"
		if err := validateTmpfsMount(dir, tmpfsMountState{
			fsType:     tmpfsMagic,
			flags:      stValid | stNoExec | stNoSuid | stNoDev,
			flagsValid: true,
			sizeBytes:  16 << 20,
		}); err != nil {
			t.Fatalf("expected strict tmpfs with noexec,nosuid,nodev to pass, got %v", err)
		}
		for _, badSize := range []uint64{0, 256 << 20} {
			if err := validateTmpfsMount(dir, tmpfsMountState{
				fsType:     tmpfsMagic,
				flags:      stValid | stNoExec | stNoSuid | stNoDev,
				flagsValid: true,
				sizeBytes:  badSize,
			}); err == nil {
				t.Fatalf("expected strict tmpfs with sizeBytes=%d to fail closed", badSize)
			}
		}
		for _, tc := range []struct {
			name    string
			flags   uint64
			wantErr string
		}{
			{"missing noexec", stValid | stNoSuid | stNoDev, "noexec"},
			{"missing nosuid", stValid | stNoExec | stNoDev, "nosuid"},
			{"missing nodev", stValid | stNoExec | stNoSuid, "nodev"},
			{"missing all flags", stValid, "noexec,nosuid,nodev"},
		} {
			if err := validateTmpfsMount(dir, tmpfsMountState{
				fsType:      tmpfsMagic,
				flags:       tc.flags,
				flagsValid:  true,
				sizeBytes:   16 << 20,
				noNewPrivs:  true,
				capBnd:      0xc0,
				capBndKnown: true,
			}); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("%s: expected error containing %q, got %v", tc.name, tc.wantErr, err)
			}
		}
		noNewPrivs, capBnd, capBndKnown := parseProcStatusSecurity("Name:\tsh\nCapEff:\t00000000000000c0\nCapBnd:\t00000000000000c0\nNoNewPrivs:\t1\n")
		if !noNewPrivs || !capBndKnown || capBnd != 0xc0 {
			t.Fatalf("unexpected parsed proc status: nnp=%v bnd=%x known=%v", noNewPrivs, capBnd, capBndKnown)
		}
		if err := validateTmpfsMount(dir, tmpfsMountState{
			fsType:           tmpfsMagic,
			flags:            stValid,
			flagsValid:       true,
			sizeBytes:        16 << 20,
			noNewPrivs:       noNewPrivs,
			capBnd:           capBnd,
			capBndKnown:      capBndKnown,
			allowK8sEmptyDir: true,
		}); err != nil {
			t.Fatalf("expected hardened K8s emptyDir mount to pass, got %v", err)
		}
		for _, tc := range []struct {
			name  string
			state tmpfsMountState
		}{
			{"noNewPrivs=0", tmpfsMountState{fsType: tmpfsMagic, flagsValid: true, sizeBytes: 16 << 20, noNewPrivs: false, capBnd: 0xc0, capBndKnown: true, allowK8sEmptyDir: true}},
			{"CAP_MKNOD kept", tmpfsMountState{fsType: tmpfsMagic, flagsValid: true, sizeBytes: 16 << 20, noNewPrivs: true, capBnd: 0xc0 | (1 << capMknodBit), capBndKnown: true, allowK8sEmptyDir: true}},
			{"CAP_SYS_ADMIN kept", tmpfsMountState{fsType: tmpfsMagic, flagsValid: true, sizeBytes: 16 << 20, noNewPrivs: true, capBnd: 0xc0 | (1 << capSysAdminBit), capBndKnown: true, allowK8sEmptyDir: true}},
			{"size exceeds 16Mi", tmpfsMountState{fsType: tmpfsMagic, flagsValid: true, sizeBytes: 32 << 20, noNewPrivs: true, capBnd: 0xc0, capBndKnown: true, allowK8sEmptyDir: true}},
			{"non-tmpfs fs", tmpfsMountState{fsType: 0xef53, flags: stValid | stNoExec | stNoSuid | stNoDev, flagsValid: true, sizeBytes: 16 << 20, noNewPrivs: true, capBnd: 0xc0, capBndKnown: true, allowK8sEmptyDir: true}},
		} {
			if err := validateTmpfsMount(dir, tc.state); err == nil {
				t.Fatalf("k8s negative case %s unexpectedly passed", tc.name)
			}
		}
		mountInfo := "577 565 0:80 / /run rw,nosuid,nodev - tmpfs tmpfs rw,size=65536k\n" +
			"578 565 0:81 / /run/opengent/t3-ephemeral rw,nosuid,nodev,noexec,relatime - tmpfs tmpfs rw,size=16384k\n"
		entry := parseMountInfo(mountInfo, dir)
		if !entry.found || entry.flags != (stNoExec|stNoSuid|stNoDev) {
			t.Fatalf("parseMountInfo = %+v, want all 3 flags", entry)
		}
	})
}
