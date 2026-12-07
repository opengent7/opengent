package server_test

import (
	"context"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestRepoGoStructure enforces single-module Go layout (only server/go.mod and sdk/go/go.mod)
// and forbids generic catch-all package names (util, utils, common, helper, helpers).
func TestRepoGoStructure(t *testing.T) {
	repoRoot := filepath.Clean("..")
	mods := trackedGoMods(t, repoRoot)
	slices.Sort(mods)
	want := []string{"sdk/go/go.mod", "server/go.mod"}
	if !slices.Equal(mods, want) {
		t.Errorf("unexpected go.mod layout: got %v, want %v (add new Go binaries under server/cmd/<name>)", mods, want)
	}

	forbiddenPkgs := map[string]bool{
		"util": true, "utils": true, "common": true, "helper": true, "helpers": true,
	}
	err := filepath.WalkDir("internal", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if forbiddenPkgs[d.Name()] {
			t.Errorf("forbidden catch-all package directory %q; use a domain-specific package name", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal: %v", err)
	}
}

func trackedGoMods(t *testing.T, repoRoot string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", repoRoot, "ls-files", "*go.mod").Output()
	if err == nil {
		var mods []string
		for line := range strings.Lines(string(out)) {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "t3code/") {
				mods = append(mods, line)
			}
		}
		if len(mods) > 0 {
			return mods
		}
	}
	// Fallback when running outside a git worktree (e.g. tarball build).
	var mods []string
	walkErr := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if strings.HasPrefix(name, ".") || name == "node_modules" || name == "t3code" || name == "dist" {
				if path != repoRoot {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if d.Name() == "go.mod" {
			rel, relErr := filepath.Rel(repoRoot, path)
			if relErr != nil {
				return relErr
			}
			mods = append(mods, filepath.ToSlash(rel))
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk repo: %v", walkErr)
	}
	return mods
}
