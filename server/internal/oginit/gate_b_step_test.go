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
	t.Parallel()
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

	t3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/t3/environment":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"environmentId":"env_gateb_test_01","orchestrationProtocolVersion":2}`))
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
			t.Fatalf("step %s failed: %v", step, err)
		}
		if strings.Contains(string(out), placeholder) || strings.Contains(string(out), "tok-gateb-123") {
			t.Fatalf("step %s leaked private output", step)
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

	ccCmd := exec.Command(scriptPath, "--cli", "claude-code", "--step", "thread_create") //nolint:gosec // repo script path
	ccCmd.Env = append(os.Environ(),
		"HOME="+tmp,
		"PATH="+tmp+string(os.PathListSeparator)+os.Getenv("PATH"),
		"OPENGENT_T3_BIN="+fakeT3,
		"OPENGENT_T3_ADDR="+strings.TrimPrefix(t3Srv.URL, "http://"),
		"OPENGENT_GATE_B_STATE_DIR="+stateDir,
	)
	if err := ccCmd.Run(); err != nil {
		t.Fatalf("claude-code thread_create failed: %v", err)
	}
}

func TestGateBThreadCreateProbe(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	const (
		platform = `{"environmentId":"env_test","orchestrationProtocolVersion":2,"capabilities":{"opengentPlatform":true}}`
		legacy   = `{"environmentId":"env_test","orchestrationProtocolVersion":2}`
		denied   = `{"code":"auth_invalid","reason":"missing_credential","traceId":"test"}`
		threads  = `{"threads":[]}`
	)
	for _, tc := range []struct {
		name, descriptor, issue string
		status                  int
		reply                   string
		wantExit                int
	}{
		{"managed requires rejection", platform, "", 401, denied, 0},
		{"managed anonymous success", platform, "", 200, threads, 33},
		{"unrelated forbidden", platform, "", 403, denied, 34},
		{"empty rejection", platform, "", 401, "", 34},
		{"wrong reason", platform, "", 401, `{"code":"auth_invalid","reason":"invalid_credential"}`, 34},
		{"conflicting reason", platform, "", 401, `{"code":"auth_invalid","reason":"invalid_credential","reason":"missing_credential"}`, 34},
		{"missing denial code", platform, "", 401, `{"reason":"missing_credential"}`, 34},
		{"anonymous server error", platform, "", 500, denied, 34},
		{"wrong protocol", `{"environmentId":"env","orchestrationProtocolVersion":1,"capabilities":{"opengentPlatform":true}}`, "", 0, "", 24},
		{"wrong protocol type", `{"environmentId":"env","orchestrationProtocolVersion":"2"}`, "", 0, "", 24},
		{"ambiguous environment", `{"environmentId":"env","environment_id":"env2","orchestrationProtocolVersion":2}`, "", 0, "", 22},
		{"missing protocol", `{"environmentId":"env"}`, "", 0, "", 24},
		{"empty id", `{"environmentId":" ","orchestrationProtocolVersion":2}`, "", 0, "", 22},
		{"bad capability", `{"environmentId":"env","orchestrationProtocolVersion":2,"capabilities":{"opengentPlatform":"true"}}`, "", 0, "", 22},
		{"compat authenticated", legacy, "ok", 200, threads, 0},
		{"compat legacy identifier", `{"environment_id":"env","orchestrationProtocolVersion":2,"capabilities":{"opengentPlatform":false}}`, "ok", 200, threads, 0},
		{"compat requires session", legacy, "fail", 0, "", 25},
		{"compat empty session", legacy, "empty", 0, "", 27},
		{"compat noisy session", legacy, "noise", 0, "", 27},
		{"compat shell unauthorized", legacy, "ok", 401, denied, 30},
		{"compat shell forbidden", legacy, "ok", 403, denied, 31},
		{"compat invalid shell", legacy, "ok", 200, `{"threads":null}`, 32},
		{"compat empty shell", legacy, "ok", 200, "", 32},
		{"compat redirect", legacy, "ok", 302, "", 28},
		{"compat shell unavailable", legacy, "ok", 503, "", 28},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			fake := filepath.Join(tmp, "t3")
			const stub = `#!/bin/sh
touch "$HOME/issued"
echo private-sentinel >&2
test "$*" = "auth session issue --token-only --ttl 5m --label opengent-gate-b --scope orchestration:read" || exit 12
case "$RESPONSE" in
  ok) echo private-sentinel ;;
  noise) echo "noise private-sentinel" ;;
  empty) exit 0 ;;
  *) exit 1 ;;
esac
`
			if err := os.WriteFile(fake, []byte(stub), 0o700); err != nil { //nolint:gosec // executable in t.TempDir
				t.Fatal(err)
			}
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/.well-known/t3/environment":
					_, _ = io.WriteString(w, tc.descriptor)
				case "/api/orchestration/shell":
					calls.Add(1)
					if r.Header.Get("X-T3-Orchestration-Protocol") != "2" {
						t.Error("missing protocol header")
					}
					wantAuth := ""
					if tc.issue == "ok" {
						wantAuth = "Bearer private-sentinel"
					}
					if r.Header.Get("Authorization") != wantAuth {
						t.Error("unexpected auth mode")
					}
					if tc.status == 0 {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if tc.status == 302 {
						w.Header().Set("Location", "/forbidden-redirect")
					}
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.reply)
				default:
					t.Error("unexpected request")
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			cmd := exec.Command("../../../runtime/bin/og-gate-b-step", "--cli", "t3", "--step", "thread_create")
			cmd.Env = []string{
				"PATH=" + os.Getenv("PATH"), "HOME=" + tmp, "OPENGENT_T3_BIN=" + fake,
				"OPENGENT_T3_ADDR=" + srv.URL, "OPENGENT_GATE_B_ALLOW_UNAUTH_T3=1", "RESPONSE=" + tc.issue,
			}
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil {
				t.Fatal(err)
			}
			if strings.Contains(string(out), "private-sentinel") || strings.Contains(string(out), "Traceback") {
				t.Fatal("probe leaked private output")
			}
			if code := cmd.ProcessState.ExitCode(); code != tc.wantExit {
				t.Errorf("exit %d, want %d", code, tc.wantExit)
			}
			_, issuedErr := os.Stat(filepath.Join(tmp, "issued"))
			if (issuedErr == nil) != (tc.issue != "") {
				t.Error("unexpected session issuance")
			}
			if n := calls.Load(); (tc.status == 0 && n != 0) || (tc.status != 0 && n != 1) {
				t.Errorf("shell calls %d", n)
			}
			_, stateErr := os.Stat(filepath.Join(tmp, ".opengent", "gate-b", "t3", "state.json"))
			if (stateErr == nil) != (tc.wantExit == 0) {
				t.Error("unexpected thread state")
			}
		})
	}
}

func TestGateBFailureOutput(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	tmp := t.TempDir()
	for _, name := range []string{"git", "pi", "t3"} {
		if err := os.WriteFile(filepath.Join(tmp, name), []byte("#!/bin/sh\necho private-sentinel >&2\nexit 1\n"), 0o700); err != nil { //nolint:gosec // executable test doubles
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/t3/environment":
			_, _ = io.WriteString(w, `{"environmentId":"env","orchestrationProtocolVersion":2,"capabilities":{"opengentPlatform":true}}`)
		case "/api/orchestration/shell":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"auth_invalid","reason":"missing_credential"}`)
		case "/m/chat/v1/chat/completions":
			http.Error(w, "private-sentinel", http.StatusBadGateway)
		default:
			t.Error("unexpected request")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		cli, step, stage string
		exit             int
	}{
		{"pi", "thread_create", "cli_version", 20},
		{"t3", "thread_create", "git_init", 35},
		{"t3", "stream_output", "replay_502", 43},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			t.Parallel()
			subHome := t.TempDir()
			cmd := exec.Command("../../../runtime/bin/og-gate-b-step", "--cli", tc.cli, "--step", tc.step)
			cmd.Env = []string{
				"PATH=" + tmp + string(os.PathListSeparator) + os.Getenv("PATH"),
				"HOME=" + subHome, "OPENGENT_T3_BIN=" + filepath.Join(tmp, "t3"),
				"OPENGENT_T3_ADDR=" + srv.URL, "OPENGENT_MODEL_GATEWAY_URL=" + srv.URL,
				"OPENGENT_MODEL_GATEWAY_TOKEN=private-sentinel",
			}
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil {
				t.Fatal(err)
			}
			if cmd.ProcessState.ExitCode() != tc.exit || string(out) != "og-gate-b-step: "+tc.stage+"\n" {
				t.Errorf("%s: wrong exit code or unsafe output", tc.stage)
			}
		})
	}
}

func TestRunVerifyWithEnvAllowlist(t *testing.T) {
	t.Parallel()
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
