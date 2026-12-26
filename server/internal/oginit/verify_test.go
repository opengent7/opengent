package oginit

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRunVerifyMetadataOnlyAndHermeticEgress(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	ae := &AgentExec{Home: home}

	res, err := ae.RunVerify(context.Background(), VerifyRequest{
		RecipeID:      "unit-json",
		Workdir:       ".",
		Command:       []string{"/bin/sh", "-c", `printf '{"Action":"pass","Test":"TestA"}\n{"Action":"skip","Test":"TestB"}\n{"Action":"pass","Test":"TestC"}\nSECRET_MARKER_MUST_STAY_LOCAL\n'; echo "PROXY=$HTTPS_PROXY"`},
		EgressProfile: EgressProfileHermetic,
	})
	if err != nil {
		t.Fatalf("RunVerify err = %v", err)
	}
	if res.ExitCode != 0 || res.PassedCount != 2 || res.FailedCount != 0 || res.SkippedCount != 1 {
		t.Fatalf("unexpected counts/exit: %+v", res)
	}
	if res.EgressProfile != EgressProfileHermetic {
		t.Fatalf("egress profile = %q, want hermetic", res.EgressProfile)
	}
	if !strings.HasPrefix(res.RecipeDigest, "sha256:") || len(res.RecipeDigest) != 71 {
		t.Fatalf("unexpected recipe digest: %q", res.RecipeDigest)
	}
	rawResp, _ := json.Marshal(res)
	if strings.Contains(string(rawResp), "SECRET_MARKER_MUST_STAY_LOCAL") {
		t.Fatalf("raw stdout leaked into VerifyResult JSON: %s", string(rawResp))
	}
	logBytes, err := os.ReadFile(res.LogPath)
	if err != nil {
		t.Fatalf("read local log %s: %v", res.LogPath, err)
	}
	if !strings.Contains(string(logBytes), "SECRET_MARKER_MUST_STAY_LOCAL") || !strings.Contains(string(logBytes), "PROXY=http://127.0.0.1:9") {
		t.Fatalf("unexpected local log content: %q", string(logBytes))
	}
}

func TestRunVerifyTimeoutAndValidation(t *testing.T) {
	t.Parallel()
	for _, bad := range []VerifyRequest{
		{RecipeID: "../evil", Command: []string{"true"}},
		{RecipeID: "ok", Command: nil},
		{RecipeID: "ok", Workdir: "../outside", Command: []string{"true"}},
		{RecipeID: "ok", Workdir: "/etc", Command: []string{"true"}},
		{RecipeID: "ok", Command: []string{"true"}, EgressProfile: "unrestricted"},
		{RecipeID: "ok", Command: []string{"true"}, TimeoutSeconds: 9999},
	} {
		if err := ValidateVerifyRequest(bad); err == nil {
			t.Errorf("ValidateVerifyRequest(%+v) succeeded, want error", bad)
		}
	}

	home := t.TempDir()
	ae := &AgentExec{Home: home}
	res, err := ae.RunVerify(context.Background(), VerifyRequest{
		RecipeID:       "timeout-check",
		Command:        []string{"/bin/sh", "-c", "sleep 5"},
		TimeoutSeconds: 1,
	})
	if err != nil {
		t.Fatalf("RunVerify timeout err = %v", err)
	}
	if !res.TimedOut || res.ExitCode == 0 {
		t.Fatalf("expected timeout result, got %+v", res)
	}
}

func TestRunVerifyMemoryLimit(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	ae := &AgentExec{Home: home}
	req := VerifyRequest{
		RecipeID:    "mem-limit",
		Command:     []string{"/bin/sh", "-c", "echo ok"},
		MaxMemoryMB: 128,
	}
	if runtime.GOOS != "linux" {
		if _, err := ae.RunVerify(context.Background(), req); err == nil {
			t.Fatal("expected fail-closed error when max_memory_mb enforcement is unavailable on non-Linux")
		}
		return
	}
	res, err := ae.RunVerify(context.Background(), req)
	if err != nil {
		t.Fatalf("RunVerify with max_memory_mb err = %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0 within memory limit, got %+v", res)
	}
	capReq := VerifyRequest{
		RecipeID:    "mem-exceed",
		Command:     []string{"/bin/sh", "-c", `ulimit -v`},
		MaxMemoryMB: 128,
	}
	capRes, err := ae.RunVerify(context.Background(), capReq)
	if err != nil {
		t.Fatalf("RunVerify ulimit -v check err = %v", err)
	}
	logBytes, err := os.ReadFile(capRes.LogPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if strings.TrimSpace(string(logBytes)) != "131072" {
		t.Fatalf("expected child ulimit -v = 131072 KiB, got %q", string(logBytes))
	}
}

func TestRunVerifyPrefersWorkspaceOverHome(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	ws := t.TempDir()
	repoDir := filepath.Join(ws, "repo")
	if err := os.MkdirAll(repoDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "marker.txt"), []byte("from-workspace\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ae := &AgentExec{Home: home, Workspace: ws}
	res, err := ae.RunVerify(context.Background(), VerifyRequest{
		RecipeID: "ws-check",
		Workdir:  "repo",
		Command:  []string{"/bin/sh", "-c", `grep -q from-workspace marker.txt && [ "$HOME" = "` + home + `" ]`},
	})
	if err != nil {
		t.Fatalf("RunVerify err = %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0 in workspace/repo, got %+v", res)
	}
	if !strings.HasPrefix(res.LogPath, filepath.Join(ws, ".opengent", "verify")) {
		t.Fatalf("log path %q not under workspace %q", res.LogPath, ws)
	}
}

func TestRunVerifyRejectsWorkdirSymlinkEscape(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	ws := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(ws, "escape-link")); err != nil {
		t.Fatal(err)
	}
	ae := &AgentExec{Home: home, Workspace: ws}
	if _, err := ae.RunVerify(context.Background(), VerifyRequest{
		RecipeID: "symlink-escape",
		Workdir:  "escape-link",
		Command:  []string{"/bin/sh", "-c", "pwd"},
	}); err == nil || !strings.Contains(err.Error(), "outside workspace") {
		t.Fatalf("expected symlink escape rejection, got err=%v", err)
	}
}
