package oginit

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/replay"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestOgGateBStepScriptEndToEndAllEightSteps(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	scriptPath, err := filepath.Abs(filepath.Join("..", "..", "..", "runtime", "bin", "og-gate-b-step"))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(scriptPath)
	if err != nil {
		t.Fatalf("stat %s: %v", scriptPath, err)
	}
	if info.Mode()&0o111 == 0 {
		t.Fatalf("%s must be executable (0755), got mode %v", scriptPath, info.Mode())
	}

	// 1. Mock T3 loopback HTTP server serving /.well-known/t3/environment and /api/orchestration/shell.
	t3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/t3/environment":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"environmentId":"env_gateb_test_01"}`))
		case "/api/orchestration/shell":
			if r.Header.Get("Authorization") != "Bearer tok-gateb-123" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"threads":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer t3Srv.Close()

	// 2. Real replay.Plugin behind loopback model proxy validating Bearer placeholder token + exact canonical digest.
	fixture := replay.DefaultGateBFixtureForCLIs([]string{"t3"})
	fixtureDigest, err := fixture.Digest()
	if err != nil {
		t.Fatal(err)
	}
	sessions := replay.NewMemorySessionStore()
	key := replay.SessionKey{TenantID: "tnt_1", VerificationRunID: "ver_script_1", InstanceCertID: "cert_1"}
	if _, err := sessions.EnsureSession(context.Background(), key, fixtureDigest, len(fixture.Steps)); err != nil {
		t.Fatal(err)
	}
	rp := replay.New(replay.Options{Sessions: sessions, Fixtures: replay.DefaultGateBFixtures()})
	const placeholder = "og-ph-test-loopback-token-001"
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+placeholder {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/m/chat/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		rctx := replay.WithSessionContext(r.Context(), replay.SessionContext{
			Key:           key,
			FixtureDigest: fixtureDigest,
		})
		_, _ = rp.Call(rctx, modelgateway.CallRequest{
			Protocol: wire.Chat,
			Method:   r.Method,
			Path:     "v1/chat/completions",
			Body:     body,
		}, w)
	}))
	defer modelSrv.Close()

	// 3. Fake t3 and claude binaries on PATH so `t3 auth session issue` and `--cli claude-code`
	// binary mapping succeed, and a real supervised process respawns on SIGTERM.
	tmp := t.TempDir()
	fakeT3 := filepath.Join(tmp, "t3")
	if err := os.WriteFile(fakeT3, []byte("#!/bin/sh\necho tok-gateb-123\n"), 0o755); err != nil { //nolint:gosec // test helper script
		t.Fatal(err)
	}
	fakeClaude := filepath.Join(tmp, "claude")
	if err := os.WriteFile(fakeClaude, []byte("#!/bin/sh\necho '2.1.300 (Claude Code)'\n"), 0o755); err != nil { //nolint:gosec // test helper script
		t.Fatal(err)
	}
	pidFile := filepath.Join(tmp, "t3.pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		restarts atomic.Int32
		supWG    sync.WaitGroup
	)
	started := make(chan struct{}, 4)
	supWG.Add(1)
	go func() {
		defer supWG.Done()
		for ctx.Err() == nil {
			cmd := exec.CommandContext(ctx, "sleep", "30") //nolint:gosec // test supervisor child
			if err := cmd.Start(); err != nil {
				return
			}
			_ = os.WriteFile(pidFile, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
			select {
			case started <- struct{}{}:
			default:
			}
			_ = cmd.Wait()
			if ctx.Err() != nil {
				return
			}
			restarts.Add(1)
			time.Sleep(150 * time.Millisecond)
		}
	}()
	t.Cleanup(func() {
		cancel()
		supWG.Wait()
	})
	<-started

	// 4. Execute all 8 PRD §9.4 steps sequentially using the actual runtime/bin/og-gate-b-step script!
	steps := []string{
		"thread_create",
		"stream_output",
		"file_read_write",
		"permission_confirm",
		"permission_mode_switch",
		"turn_cancel",
		"restart_t3",
		"checkpoint_rollback",
	}
	stateDir := filepath.Join(tmp, "gate-b-state")
	for _, step := range steps {
		cmd := exec.Command(scriptPath, "--cli", "t3", "--step", step) //nolint:gosec // repo script path
		cmd.Env = append(os.Environ(),
			"HOME="+tmp,
			"OPENGENT_T3_BIN="+fakeT3,
			"OPENGENT_T3_ADDR="+strings.TrimPrefix(t3Srv.URL, "http://"),
			"OPENGENT_MODEL_GATEWAY_URL="+modelSrv.URL,
			"OPENGENT_MODEL_GATEWAY_TOKEN="+placeholder,
			"OPENGENT_GATE_B_STATE_DIR="+stateDir,
			"OPENGENT_GATE_B_T3_PID_FILE="+pidFile,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("step %s failed: %v\noutput:\n%s", step, err, out)
		}
		if strings.Contains(string(out), placeholder) || strings.Contains(string(out), "tok-gateb-123") {
			t.Fatalf("step %s leaked secret/token to stdout/stderr: %s", step, out)
		}
		if step == "restart_t3" {
			if _, err := sessions.RecordT3Restart(context.Background(), key); err != nil {
				t.Fatal(err)
			}
		}
	}

	if restarts.Load() < 1 {
		t.Fatalf("expected supervised T3 process to restart at least once, got %d", restarts.Load())
	}
	st, err := sessions.GetSession(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := replay.ValidateCompletion(st, fixture); err != nil {
		t.Fatalf("replay.ValidateCompletion failed after og-gate-b-step run: %v (state=%+v)", err, st)
	}

	// 5. Verify D-143 CLI key mapping (`claude-code` -> `claude` binary on PATH).
	ccCmd := exec.Command(scriptPath, "--cli", "claude-code", "--step", "thread_create") //nolint:gosec // repo script path
	ccCmd.Env = append(os.Environ(),
		"HOME="+tmp,
		"PATH="+tmp+string(os.PathListSeparator)+os.Getenv("PATH"),
		"OPENGENT_T3_BIN="+fakeT3,
		"OPENGENT_T3_ADDR="+strings.TrimPrefix(t3Srv.URL, "http://"),
		"OPENGENT_GATE_B_STATE_DIR="+stateDir,
	)
	if out, err := ccCmd.CombinedOutput(); err != nil {
		t.Fatalf("claude-code thread_create failed: %v\noutput:\n%s", err, out)
	}
}

func TestRunVerifyWithEnvAllowlist(t *testing.T) {
	home := t.TempDir()
	ae := &AgentExec{Home: home, T3Home: filepath.Join(home, ".t3")}
	res, err := ae.RunVerifyWithEnv(context.Background(), VerifyRequest{
		RecipeID: "gate-b-env-check",
		Command:  []string{"/bin/sh", "-c", `test "$OPENGENT_T3_ADDR" = "127.0.0.1:3773" && test -z "$DISALLOWED_SECRET"`},
	}, map[string]string{
		"OPENGENT_T3_ADDR":  "127.0.0.1:3773",
		"DISALLOWED_SECRET": "must-not-pass",
	})
	if err != nil {
		t.Fatalf("RunVerifyWithEnv: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0 (allowlisted env present, disallowed stripped), got exit=%d", res.ExitCode)
	}
}
