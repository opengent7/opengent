package oginit

import (
	"encoding/base64"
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
