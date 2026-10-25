package runtimeagent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/opengent7/opengent/server/internal/agentartifact"
)

func writePackage(t *testing.T, root, key, version, manifestVersion string, mode os.FileMode) {
	t.Helper()
	dir := filepath.Join(root, key, version)
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil { //nolint:gosec // 与节点缓存的权限一致
		t.Fatal(err)
	}
	m, _ := json.Marshal(agentartifact.Manifest{Format: agentartifact.Format, Agent: key, Version: manifestVersion, Platform: binaryPlatform(), Entry: "bin/cli"})
	if err := os.WriteFile(filepath.Join(dir, agentartifact.ManifestName), m, 0o644); err != nil { //nolint:gosec // 与节点缓存的权限一致
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin/cli"), []byte("#!/bin/sh\n"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "bin/cli"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("bin/cli", filepath.Join(dir, agentartifact.EntryLink)); err != nil {
		t.Fatal(err)
	}
}

func TestCheckAgentPackages(t *testing.T) {
	root := t.TempDir()
	writePackage(t, root, "claude-code", "2.1.300", "2.1.300", 0o755)
	writePackage(t, root, "codex", "0.162.1", "0.162.0", 0o755)
	writePackage(t, root, "opencode", "1.0.0", "1.0.0", 0o644)
	env, st := checkAgentPackages(root, binaryPlatform(), []AgentPackage{
		{Key: "claude-code", Version: "2.1.300"},
		{Key: "codex", Version: "0.162.1"},
		{Key: "opencode", Version: "1.0.0"},
		{Key: "cursor", Version: "1.0.0"},
		{Key: "../etc", Version: "1"},
	})
	if len(env) != 1 || env["OPENGENT_AGENT_HOME_CLAUDE_CODE"] != filepath.Join(root, "claude-code", "2.1.300") {
		t.Fatalf("env: %v", env)
	}
	want := map[string]string{"claude-code": AgentPackageReady, "codex": AgentPackageMissing, "opencode": AgentPackageMissing, "cursor": AgentPackageMissing, "../etc": AgentPackageMissing}
	if len(st) != len(want) {
		t.Fatalf("statuses: %+v", st)
	}
	for _, s := range st {
		if want[s.Key] != s.State || (s.State == AgentPackageMissing && s.Error == "") {
			t.Errorf("%s: %+v", s.Key, s)
		}
	}
	if env, st := checkAgentPackages(root, binaryPlatform(), nil); env != nil || st != nil {
		t.Fatalf("no packages: %v %v", env, st)
	}
}
