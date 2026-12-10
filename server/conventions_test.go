package server_test

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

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

var bootstrapDigestRe = regexp.MustCompile(`[^\s"'=]+@(sha256:[0-9a-f]{64})`)

// TestRuntimeBootstrapDigestParity prevents deploy/helm/opengent/values.yaml and
// deploy/compose/.env.example from drifting when updating the pinned Runtime bootstrap image (D-131).
func TestRuntimeBootstrapDigestParity(t *testing.T) {
	helmValuesPath := filepath.Join("..", "deploy", "helm", "opengent", "values.yaml")
	composeEnvPath := filepath.Join("..", "deploy", "compose", ".env.example")

	helmRaw, err := os.ReadFile(helmValuesPath)
	if err != nil {
		t.Fatalf("read %s: %v", helmValuesPath, err)
	}
	composeRaw, err := os.ReadFile(composeEnvPath)
	if err != nil {
		t.Fatalf("read %s: %v", composeEnvPath, err)
	}

	var helmRef string
	for line := range strings.Lines(string(helmRaw)) {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "bootstrapImageRef:") {
			if m := bootstrapDigestRe.FindString(trimmed); m != "" {
				helmRef = m
			}
			break
		}
	}
	if helmRef == "" {
		t.Fatalf("missing pinned runtime.bootstrapImageRef digest in %s", helmValuesPath)
	}

	var composeRef string
	for line := range strings.Lines(string(composeRaw)) {
		trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "#"))
		if strings.HasPrefix(trimmed, "OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF=") {
			if m := bootstrapDigestRe.FindString(trimmed); m != "" {
				composeRef = m
			}
			break
		}
	}
	if composeRef == "" {
		t.Fatalf("missing pinned OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF digest in %s", composeEnvPath)
	}

	if helmRef != composeRef {
		t.Fatalf("Runtime bootstrap image ref mismatch:\n  Helm values.yaml:     %s\n  Compose .env.example: %s\nRun build-runtime-multiarch.sh --update-bootstrap to keep them aligned.", helmRef, composeRef)
	}
}
