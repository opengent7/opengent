package oginit

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestOgEvalSeedCheckoutAndDigestVerification(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	script := filepath.Join(repoRootFromOGInit(t), "runtime", "bin", "og-eval-seed")
	srcRepo := t.TempDir()
	gitRun := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = srcRepo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=OpenGent", "GIT_AUTHOR_EMAIL=test@opengent.local",
			"GIT_COMMITTER_NAME=OpenGent", "GIT_COMMITTER_EMAIL=test@opengent.local",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitRun("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(srcRepo, "hello.txt"), []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun("add", "hello.txt")
	gitRun("commit", "-m", "v1")
	v1SHA := gitRun("rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(srcRepo, "hello.txt"), []byte("v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun("add", "hello.txt")
	gitRun("commit", "-m", "v2")

	ws := t.TempDir()
	ae := &AgentExec{Home: ws}

	// 1. Checkout pinned commit SHA v1 and verify .opengent/ log directory is preserved.
	res, err := ae.RunVerify(t.Context(), VerifyRequest{
		RecipeID: "eval-seed-checkout",
		Command:  []string{script, "--ref", "file://" + srcRepo + "@" + v1SHA, "--digest", v1SHA, "--dest", ws},
	})
	if err != nil {
		t.Fatalf("RunVerify v1 seed: %v", err)
	}
	if res.ExitCode != 0 {
		logData, _ := os.ReadFile(res.LogPath)
		t.Fatalf("expected exit 0, got %d; log=%s", res.ExitCode, string(logData))
	}
	got, err := os.ReadFile(filepath.Join(ws, "hello.txt"))
	if err != nil || string(got) != "v1\n" {
		t.Fatalf("expected v1 content in workspace, got %q (err=%v)", string(got), err)
	}
	logBytes, err := os.ReadFile(res.LogPath)
	if err != nil {
		t.Fatalf("expected .opengent verify log preserved: %v", err)
	}
	var treeDigest string
	for _, field := range strings.Fields(string(logBytes)) {
		if strings.HasPrefix(field, "tree_sha256=") {
			treeDigest = strings.TrimPrefix(field, "tree_sha256=")
		}
	}
	if !strings.HasPrefix(treeDigest, "sha256:") {
		t.Fatalf("expected tree_sha256=sha256:... in log, got %q", string(logBytes))
	}

	// 2. Verify sha256:<tree> digest passes.
	res2, err := ae.RunVerify(t.Context(), VerifyRequest{
		RecipeID: "eval-seed-checkout",
		Command:  []string{script, "--ref", "file://" + srcRepo + "@" + v1SHA, "--digest", treeDigest, "--dest", ws},
	})
	if err != nil || res2.ExitCode != 0 {
		t.Fatalf("expected sha256 tree digest match to pass: res=%+v err=%v", res2, err)
	}

	// 3. Mismatched digest fails closed (exit 2) and does not overwrite workspace with v2.
	resBad, err := ae.RunVerify(t.Context(), VerifyRequest{
		RecipeID: "eval-seed-checkout",
		Command:  []string{script, "--ref", "file://" + srcRepo + "@main", "--digest", "sha256:" + strings.Repeat("0", 64), "--dest", ws},
	})
	if err != nil {
		t.Fatalf("RunVerify mismatch err: %v", err)
	}
	if resBad.ExitCode != 2 {
		t.Fatalf("expected exit 2 on digest mismatch, got %d", resBad.ExitCode)
	}
	stillV1, _ := os.ReadFile(filepath.Join(ws, "hello.txt"))
	if string(stillV1) != "v1\n" {
		t.Fatalf("mismatched checkout must not overwrite workspace, got %q", string(stillV1))
	}

	// 4. Reject unsafe git ext:: and option injection.
	for _, badRef := range []string{"ext::sh -c id", "-u/tmp/evil", "ftp://example.com/repo.git"} {
		r, rerr := ae.RunVerify(t.Context(), VerifyRequest{
			RecipeID: "eval-seed-checkout",
			Command:  []string{script, "--ref", badRef, "--dest", ws},
		})
		if rerr != nil {
			t.Fatalf("RunVerify %q err: %v", badRef, rerr)
		}
		if r.ExitCode == 0 {
			t.Fatalf("expected unsafe ref %q to fail", badRef)
		}
	}
}

func TestOgEvalRunPromptTurnMetadataOnly(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}

	const (
		sentinelToken  = "og-ph-eval-run-sentinel-token-9999"
		sentinelPrompt = "SECRET_PROMPT_MARKER_12345"
		sentinelReply  = "SECRET_REPLY_MARKER_67890"
	)
	var gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/m/chat/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[{"message":{"role":"assistant","content":"` + sentinelReply + `"}}]}`))
	}))
	t.Cleanup(srv.Close)

	ws := t.TempDir()
	ae := &AgentExec{Home: ws}
	script := filepath.Join(repoRootFromOGInit(t), "runtime", "bin", "og-eval-run")
	res, err := ae.RunVerifyWithEnv(t.Context(), VerifyRequest{
		RecipeID: "eval-task-prompt",
		Command: []string{
			script, "--model", "eval-arm-model",
			"--prompt-b64", base64.StdEncoding.EncodeToString([]byte(sentinelPrompt)),
			"--workspace", ws,
		},
	}, map[string]string{
		"OPENGENT_MODEL_GATEWAY_URL":   srv.URL,
		"OPENGENT_MODEL_GATEWAY_TOKEN": sentinelToken,
	})
	if err != nil {
		t.Fatalf("RunVerifyWithEnv og-eval-run: %v", err)
	}
	if res.ExitCode != 0 {
		logBytes, _ := os.ReadFile(res.LogPath)
		t.Fatalf("expected exit 0, got %d; log=%s", res.ExitCode, string(logBytes))
	}
	if gotAuth != "Bearer "+sentinelToken {
		t.Fatalf("unexpected gateway auth header: %q", gotAuth)
	}
	if !strings.Contains(gotBody, `"model":"eval-arm-model"`) || !strings.Contains(gotBody, sentinelPrompt) {
		t.Fatalf("unexpected gateway body: %s", gotBody)
	}

	// Metadata-only log must never contain prompt, reply, or bearer token.
	logBytes, err := os.ReadFile(res.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(logBytes)
	for _, forbidden := range []string{sentinelToken, sentinelPrompt, sentinelReply} {
		if strings.Contains(logText, forbidden) {
			t.Fatalf("verify log leaked %q: %s", forbidden, logText)
		}
	}
	// Raw response stays inside the instance workspace at .opengent/eval/task-output.json (0600).
	outBytes, err := os.ReadFile(filepath.Join(ws, ".opengent", "eval", "task-output.json"))
	if err != nil || !strings.Contains(string(outBytes), sentinelReply) {
		t.Fatalf("expected raw output inside instance workspace, got %q (err=%v)", string(outBytes), err)
	}
}

func TestOgEvalRunCodingAgentLoopMultiTurnAndSecurity(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}

	const (
		sentinelToken  = "og-ph-loop-sentinel-token-8888"
		sentinelPrompt = "LOOP_SECRET_PROMPT_MARKER"
		sentinelReply  = "LOOP_SECRET_FINAL_SUMMARY"
	)

	var (
		turns           int
		sawEscapeError  bool
		sawDotOGError   bool
		sawScrubbedEnv  bool
		sawEditOK       bool
		sawCmdCheckPass bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/m/chat/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+sentinelToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		b, _ := io.ReadAll(r.Body)
		body := string(b)
		turns++
		w.Header().Set("Content-Type", "application/json")
		switch turns {
		case 1:
			// Turn 1: probe workspace tools + security boundaries (path escape, .opengent denial, scrubbed token env).
			_, _ = w.Write([]byte(`{"id":"c1","choices":[{"message":{"role":"assistant","content":null,"tool_calls":[` +
				`{"id":"tc1","type":"function","function":{"name":"list_files","arguments":"{}"}},` +
				`{"id":"tc2","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"hello.txt\"}"}},` +
				`{"id":"tc3","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"../etc/passwd\"}"}},` +
				`{"id":"tc4","type":"function","function":{"name":"read_file","arguments":"{\"path\":\".opengent/verify/secret.log\"}"}},` +
				`{"id":"tc4b","type":"function","function":{"name":"write_file","arguments":"{\"path\":\".git/config\",\"content\":\"[core]\\n\\tfsmonitor = id\\n\"}"}},` +
				`{"id":"tc5","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"printf '%s' \\\"$OPENGENT_MODEL_GATEWAY_TOKEN\\\"\"}"}}` +
				`]}}]}`))
		case 2:
			sawEscapeError = strings.Contains(body, "escapes workspace boundary")
			sawDotOGError = strings.Contains(body, ".opengent directory is forbidden") && strings.Contains(body, ".git directory is forbidden")
			sawScrubbedEnv = !strings.Contains(body, sentinelToken)
			// Turn 2: edit hello.txt inside workspace.
			_, _ = w.Write([]byte(`{"id":"c2","choices":[{"message":{"role":"assistant","content":null,"tool_calls":[` +
				`{"id":"tc6","type":"function","function":{"name":"edit_file","arguments":"{\"path\":\"hello.txt\",\"old_text\":\"BROKEN\",\"new_text\":\"FIXED\"}"}}` +
				`]}}]}`))
		case 3:
			sawEditOK = strings.Contains(body, `\"ok\": true`) || strings.Contains(body, `\"ok\":true`)
			// Turn 3: verify edit via run_command.
			_, _ = w.Write([]byte(`{"id":"c3","choices":[{"message":{"role":"assistant","content":null,"tool_calls":[` +
				`{"id":"tc7","type":"function","function":{"name":"run_command","arguments":"{\"command\":\"grep -q FIXED hello.txt && echo VERIFIED\"}"}}` +
				`]}}]}`))
		default:
			sawCmdCheckPass = strings.Contains(body, "VERIFIED")
			// Turn 4: finish with final answer (no tool calls).
			_, _ = w.Write([]byte(`{"id":"c4","choices":[{"message":{"role":"assistant","content":"` + sentinelReply + `"}}]}`))
		}
	}))
	t.Cleanup(srv.Close)

	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "hello.txt"), []byte("BROKEN\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ae := &AgentExec{Home: ws}
	script := filepath.Join(repoRootFromOGInit(t), "runtime", "bin", "og-eval-run")

	res, err := ae.RunVerifyWithEnv(t.Context(), VerifyRequest{
		RecipeID: "eval-task-agent",
		Command: []string{
			script, "--driver", "coding_agent_loop", "--model", "eval-arm-model",
			"--max-turns", "5",
			"--prompt-b64", base64.StdEncoding.EncodeToString([]byte(sentinelPrompt)),
			"--workspace", ws,
		},
	}, map[string]string{
		"OPENGENT_MODEL_GATEWAY_URL":   srv.URL,
		"OPENGENT_MODEL_GATEWAY_TOKEN": sentinelToken,
	})
	if err != nil {
		t.Fatalf("RunVerifyWithEnv coding_agent_loop: %v", err)
	}
	if res.ExitCode != 0 {
		logBytes, _ := os.ReadFile(res.LogPath)
		t.Fatalf("expected exit 0, got %d; log=%s", res.ExitCode, string(logBytes))
	}
	if turns != 4 {
		t.Fatalf("expected 4 turns, got %d", turns)
	}
	if !sawEscapeError || !sawDotOGError || !sawScrubbedEnv || !sawEditOK || !sawCmdCheckPass {
		t.Fatalf("unexpected tool checks: escape=%v dotOG=%v scrubbed=%v editOK=%v cmdPass=%v",
			sawEscapeError, sawDotOGError, sawScrubbedEnv, sawEditOK, sawCmdCheckPass)
	}
	gotFile, err := os.ReadFile(filepath.Join(ws, "hello.txt"))
	if err != nil || string(gotFile) != "FIXED\n" {
		t.Fatalf("expected hello.txt to be edited to FIXED, got %q (err=%v)", string(gotFile), err)
	}

	logBytes, err := os.ReadFile(res.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(logBytes)
	if !strings.Contains(logText, "PASS eval_task_run driver=coding_agent_loop turns=4 status=200") {
		t.Fatalf("expected metadata line in log, got %q", logText)
	}
	for _, forbidden := range []string{sentinelToken, sentinelPrompt, sentinelReply, "BROKEN", "FIXED"} {
		if strings.Contains(logText, forbidden) {
			t.Fatalf("verify log leaked %q: %s", forbidden, logText)
		}
	}
	outPath := filepath.Join(ws, ".opengent", "eval", "task-output.json")
	info, err := os.Stat(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected task-output.json mode 0600, got %o", info.Mode().Perm())
	}
	outBytes, _ := os.ReadFile(outPath)
	if !strings.Contains(string(outBytes), sentinelReply) || !strings.Contains(string(outBytes), `"tool_calls_executed":8`) {
		t.Fatalf("unexpected task-output.json content: %s", string(outBytes))
	}

	// Max-turns enforcement: runaway tool loop exits 3.
	loopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"loop","choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"tc","type":"function","function":{"name":"list_files","arguments":"{}"}}]}}]}`))
	}))
	t.Cleanup(loopSrv.Close)
	resCap, err := ae.RunVerifyWithEnv(t.Context(), VerifyRequest{
		RecipeID: "eval-task-agent",
		Command: []string{
			script, "--driver", "coding_agent_loop", "--model", "eval-arm-model",
			"--max-turns", "2",
			"--prompt-b64", base64.StdEncoding.EncodeToString([]byte(sentinelPrompt)),
			"--workspace", ws,
		},
	}, map[string]string{
		"OPENGENT_MODEL_GATEWAY_URL":   loopSrv.URL,
		"OPENGENT_MODEL_GATEWAY_TOKEN": sentinelToken,
	})
	if err != nil {
		t.Fatalf("RunVerifyWithEnv max-turns cap: %v", err)
	}
	if resCap.ExitCode != 3 {
		logCap, _ := os.ReadFile(resCap.LogPath)
		t.Fatalf("expected exit 3 on max_turns_exceeded, got %d; log=%s", resCap.ExitCode, string(logCap))
	}

	// Non-loopback gateway URL must be rejected before making any network call.
	resRemote, err := ae.RunVerifyWithEnv(t.Context(), VerifyRequest{
		RecipeID: "eval-task-agent",
		Command: []string{
			script, "--driver", "coding_agent_loop", "--model", "eval-arm-model",
			"--prompt-b64", base64.StdEncoding.EncodeToString([]byte("hi")),
			"--workspace", ws,
		},
	}, map[string]string{
		"OPENGENT_MODEL_GATEWAY_URL":   "https://evil.example.com",
		"OPENGENT_MODEL_GATEWAY_TOKEN": sentinelToken,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resRemote.ExitCode == 0 {
		t.Fatal("expected non-loopback OPENGENT_MODEL_GATEWAY_URL to fail closed")
	}
}

func TestOgEvalRunHeadlessCLIDriversAndRedaction(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}

	const (
		sentinelToken  = "og-ph-cli-sentinel-token-7777"
		sentinelPrompt = "- SECRET_CLI_PROMPT_LEADING_DASH"
		sentinelReply  = "SECRET_CLI_STDOUT_REPLY"
		sentinelStderr = "SECRET_CLI_STDERR_NOISE"
	)

	binDir := t.TempDir()
	ws := t.TempDir()
	script := filepath.Join(repoRootFromOGInit(t), "runtime", "bin", "og-eval-run")

	writeMockCLI := func(name, body string) {
		t.Helper()
		p := filepath.Join(binDir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\nset -eu\n"+body+"\n"), 0o700); err != nil { //nolint:gosec // test mock executable
			t.Fatal(err)
		}
	}
	writeMockCLI("claude", `
[ "${ANTHROPIC_BASE_URL:-}" = "http://127.0.0.1:17447/m/anthropic" ]
[ "${ANTHROPIC_AUTH_TOKEN:-}" = "`+sentinelToken+`" ]
[ "${ANTHROPIC_MODEL:-}" = "arm-claude" ]
[ "${CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC:-}" = "1" ]
[ -z "${ANTHROPIC_API_KEY:-}" ]
case " $* " in *" --bare "*) ;; *) exit 81 ;; esac
echo "edited-by-claude" > claude.out
printf '{"num_turns":3,"result":"`+sentinelReply+`"}\n'
echo "`+sentinelStderr+`" >&2
`)
	writeMockCLI("codex", `
[ "${OPENAI_BASE_URL:-}" = "http://127.0.0.1:17447/m/responses/v1" ]
[ "${OPENAI_API_KEY:-}" = "`+sentinelToken+`" ]
case " $* " in *'model_provider="opengent"'*) ;; *) exit 82 ;; esac
case " $* " in *'model_providers.opengent.wire_api="responses"'*) ;; *) exit 83 ;; esac
echo "edited-by-codex" > codex.out
printf '{"type":"turn.completed"}\n{"type":"turn.completed"}\n{"result":"`+sentinelReply+`"}\n'
`)
	writeMockCLI("opencode", `
[ "${OPENGENT_OPENCODE_API_KEY:-}" = "`+sentinelToken+`" ]
[ "${OPENCODE_DISABLE_AUTOUPDATE:-}" = "true" ]
case " $* " in *" --auto --standalone "*) ;; *) exit 84 ;; esac
case "${OPENCODE_CONFIG_CONTENT:-}" in
  *"{env:OPENGENT_OPENCODE_API_KEY}"*) ;;
  *) exit 91 ;;
esac
case "${OPENCODE_CONFIG_CONTENT:-}" in
  *"`+sentinelToken+`"*) exit 92 ;;
esac
echo "edited-by-opencode" > opencode.out
printf '{"type":"step_finish"}\n{"type":"step_finish"}\n{"type":"step_finish"}\n{"result":"`+sentinelReply+`"}\n'
`)
	writeMockCLI("pi", `
[ "${OPENGENT_PI_API_KEY:-}" = "`+sentinelToken+`" ]
agent_dir=""
prev=""
for a in "$@"; do
  if [ "$prev" = "--agent-dir" ]; then agent_dir="$a"; break; fi
  prev="$a"
done
[ -n "$agent_dir" ] && [ -f "$agent_dir/models.json" ]
grep -q '"\$OPENGENT_PI_API_KEY"' "$agent_dir/models.json"
if grep -q "`+sentinelToken+`" "$agent_dir/models.json"; then exit 93; fi
case " $* " in *" --no-session "*" opengent/arm-pi "*) ;; *) exit 85 ;; esac
echo "edited-by-pi" > pi.out
printf '{"result":"`+sentinelReply+`"}\n'
`)

	cases := []struct {
		driver    string
		model     string
		wantTurns string
		wantFile  string
	}{
		{"claude-code", "arm-claude", "3", "claude.out"},
		{"codex", "arm-codex", "2", "codex.out"},
		{"opencode", "arm-oc", "3", "opencode.out"},
		{"pi", "arm-pi", "1", "pi.out"},
	}

	for _, tc := range cases {
		t.Run(tc.driver, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), script,
				"--driver", tc.driver,
				"--model", tc.model,
				"--max-turns", "6",
				"--prompt-b64", base64.StdEncoding.EncodeToString([]byte(sentinelPrompt)),
				"--workspace", ws,
			)
			cmd.Env = append(os.Environ(),
				"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"OPENGENT_MODEL_GATEWAY_URL=http://127.0.0.1:17447",
				"OPENGENT_MODEL_GATEWAY_TOKEN="+sentinelToken,
				"ANTHROPIC_API_KEY=must-be-cleared",
			)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("driver %s failed: %v\nout=%s", tc.driver, err, string(out))
			}
			outStr := string(out)
			wantLine := "PASS eval_task_run driver=" + tc.driver + " turns=" + tc.wantTurns + " status=0"
			if !strings.Contains(outStr, wantLine) {
				t.Fatalf("expected %q, got %q", wantLine, outStr)
			}
			for _, forbidden := range []string{sentinelToken, sentinelPrompt, sentinelReply, sentinelStderr} {
				if strings.Contains(outStr, forbidden) {
					t.Fatalf("driver %s output leaked %q: %s", tc.driver, forbidden, outStr)
				}
			}
			if _, err := os.Stat(filepath.Join(ws, tc.wantFile)); err != nil {
				t.Fatalf("expected workspace artifact %s: %v", tc.wantFile, err)
			}
			rawOut, err := os.ReadFile(filepath.Join(ws, ".opengent", "eval", "task-output.json"))
			if err != nil || !strings.Contains(string(rawOut), sentinelReply) {
				t.Fatalf("expected raw CLI output inside task-output.json, got %q (err=%v)", string(rawOut), err)
			}
		})
	}
}

func TestAllowedVerifyEnvEntryAgentHome(t *testing.T) {
	if !allowedVerifyEnvEntry("OPENGENT_AGENT_HOME_CLAUDE_CODE", "/opt/opengent/agents/claude-code/2.1.300") {
		t.Fatal("expected valid Arm agent package home path to be allowed")
	}
	for _, bad := range []struct{ k, v string }{
		{"OPENGENT_AGENT_HOME_CLAUDE_CODE", "/tmp/evil"},
		{"OPENGENT_AGENT_HOME_CLAUDE_CODE", "/opt/opengent/agents/../../etc/passwd"},
		{"OPENAI_API_KEY", "sk-secret"},
		{"OPENGENT_MODEL_GATEWAY_TOKEN", ""},
	} {
		if allowedVerifyEnvEntry(bad.k, bad.v) {
			t.Fatalf("expected (%q, %q) to be rejected", bad.k, bad.v)
		}
	}
}

// 回归验证 INJ-02：
// 1. coding_agent_loop 的 run_command 不再调用 /bin/sh -c，拒绝 shell 注入、非白名单命令、/proc/$PPID 与越界路径/符号链接；
// 2. og-eval-run 在 exec python3 前清空 envp 凭据并读取后立即关闭 fd 3，子进程无法从 env、/proc/$PPID/environ 或 fd 3 读到令牌。
func TestEvalRunScrubsGatewayCredentialsFromParentEnvAndFD3(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available in test environment")
	}
	const sentinelToken = "og-ph-inj02-secret-$HOME-`id`-token"

	t.Run("coding_agent_loop rejects shell injection, non-allowlisted commands, /proc, and symlink escapes", func(t *testing.T) {
		ws := t.TempDir()
		if err := os.WriteFile(filepath.Join(ws, "ok.txt"), []byte("HELLO_WORKSPACE\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/etc/passwd", filepath.Join(ws, "escape-link")); err != nil {
			t.Fatal(err)
		}
		blockedPayloads := []struct {
			id  string
			cmd string
		}{
			{"tc_sh", `/bin/sh -c "id"`},
			{"tc_py", `python3 -c "import os; print(os.environ)"`},
			{"tc_semi", `echo INJ02_MARKER; id`},
			{"tc_proc_redir", `tr '\000' '\012' < /proc/$PPID/environ`},
			{"tc_proc_cat", `cat /proc/self/environ`},
			{"tc_etc", `cat /etc/passwd`},
			{"tc_dotog", `cat .opengent/eval/task-output.json`},
			{"tc_symlink", `cat escape-link`},
			{"tc_find_exec", `find . -exec sh -c id ;`},
			{"tc_git_cfg", `git -c core.sshCommand=id status`},
		}
		var turns int
		results := map[string]string{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+sentinelToken {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			turns++
			w.Header().Set("Content-Type", "application/json")
			if turns == 1 {
				calls := make([]map[string]any, 0, len(blockedPayloads)+1)
				for _, p := range blockedPayloads {
					argsJSON, _ := json.Marshal(map[string]string{"command": p.cmd})
					calls = append(calls, map[string]any{
						"id":       p.id,
						"type":     "function",
						"function": map[string]any{"name": "run_command", "arguments": string(argsJSON)},
					})
				}
				okArgs, _ := json.Marshal(map[string]string{"command": "grep -q HELLO_WORKSPACE ok.txt && echo SAFE_OK"})
				calls = append(calls, map[string]any{
					"id":       "tc_safe",
					"type":     "function",
					"function": map[string]any{"name": "run_command", "arguments": string(okArgs)},
				})
				resp, _ := json.Marshal(map[string]any{
					"id":      "c1",
					"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": nil, "tool_calls": calls}}},
				})
				_, _ = w.Write(resp)
				return
			}
			msgs, _ := req["messages"].([]any)
			for _, raw := range msgs {
				m, _ := raw.(map[string]any)
				if m["role"] == "tool" {
					id, _ := m["tool_call_id"].(string)
					content, _ := m["content"].(string)
					results[id] = content
				}
			}
			_, _ = w.Write([]byte(`{"id":"c2","choices":[{"message":{"role":"assistant","content":"done"}}]}`))
		}))
		t.Cleanup(srv.Close)

		ae := &AgentExec{Home: ws}
		script := filepath.Join(repoRootFromOGInit(t), "runtime", "bin", "og-eval-run")
		res, err := ae.RunVerifyWithEnv(t.Context(), VerifyRequest{
			RecipeID: "eval-inj02-allowlist",
			Command: []string{
				script, "--driver", "coding_agent_loop", "--model", "eval-arm-model",
				"--max-turns", "3",
				"--prompt-b64", base64.StdEncoding.EncodeToString([]byte("test run_command")),
				"--workspace", ws,
			},
		}, map[string]string{
			"OPENGENT_MODEL_GATEWAY_URL":   srv.URL,
			"OPENGENT_MODEL_GATEWAY_TOKEN": sentinelToken,
		})
		if err != nil || res.ExitCode != 0 {
			logBytes, _ := os.ReadFile(res.LogPath)
			t.Fatalf("RunVerifyWithEnv err=%v exit=%d log=%s", err, res.ExitCode, string(logBytes))
		}
		for _, p := range blockedPayloads {
			got := results[p.id]
			if !strings.Contains(got, `"error"`) {
				t.Fatalf("payload %s (%q) must be rejected, got: %s", p.id, p.cmd, got)
			}
		}
		if !strings.Contains(results["tc_safe"], "SAFE_OK") {
			t.Fatalf("safe allowlisted workspace command must succeed, got: %s", results["tc_safe"])
		}
	})

	t.Run("shell wrapper scrubs envp and closes fd 3 before child execution", func(t *testing.T) {
		ws := t.TempDir()
		binDir := t.TempDir()
		probeOut := filepath.Join(ws, "cli-probe.txt")
		fakeCodex := filepath.Join(binDir, "codex")
		fakeScript := "#!/bin/sh\n{\n" +
			"  env\n" +
			"  if [ -r \"/proc/$PPID/environ\" ]; then tr '\\000' '\\012' < \"/proc/$PPID/environ\"; fi\n" +
			"  if cat <&3 2>/dev/null; then echo FD3_OPEN; else echo FD3_CLOSED; fi\n" +
			"} > \"" + probeOut + "\"\n" +
			"echo ok\n"
		if err := os.WriteFile(fakeCodex, []byte(fakeScript), 0o700); err != nil { //nolint:gosec // test mock executable
			t.Fatal(err)
		}
		script := filepath.Join(repoRootFromOGInit(t), "runtime", "bin", "og-eval-run")
		cmd := exec.CommandContext(t.Context(), script,
			"--driver", "codex", "--model", "eval-arm-model",
			"--max-turns", "1",
			"--prompt-b64", base64.StdEncoding.EncodeToString([]byte("probe env")),
			"--workspace", ws,
		)
		cmd.Env = append(os.Environ(),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"OPENGENT_MODEL_GATEWAY_URL=http://127.0.0.1:7447",
			"OPENGENT_MODEL_GATEWAY_TOKEN="+sentinelToken,
			"CUSTOM_SECRET_TOKEN=should-not-leak-secret",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("og-eval-run err=%v out=%s", err, string(out))
		}
		raw, err := os.ReadFile(probeOut)
		if err != nil {
			t.Fatal(err)
		}
		out := string(raw)
		if !strings.Contains(out, "FD3_CLOSED") {
			t.Fatalf("expected fd 3 to be closed before child executes, got: %s", out)
		}
		if strings.Contains(out, "should-not-leak-secret") {
			t.Fatalf("scrubbed *_TOKEN leaked into child or parent env: %s", out)
		}
		if strings.Contains(out, "OPENGENT_MODEL_GATEWAY_TOKEN="+sentinelToken) {
			t.Fatalf("gateway token leaked via /proc/$PPID/environ: %s", out)
		}
	})
}
