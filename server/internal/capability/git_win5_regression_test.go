package capability

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func TestGitMonorepo50Skills1000BlobsBadConditions(t *testing.T) {
	_, skillPaths, repoDir := initMonorepoBenchTree(t, 50, 1000, 8*1024)

	repo, err := git.PlainOpen(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	addFile := func(rel, content string) {
		full := filepath.Join(repoDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(rel); err != nil {
			t.Fatal(err)
		}
	}
	addFile("skills/skill-000/examples/nested/SKILL.md", "---\nname: nested-lone\n---\n# Nested")
	addFile("a/b/c/d/e/f/g/too-deep/SKILL.md", "---\nname: too-deep\n---\n# Deep")
	addFile("node_modules/bad/SKILL.md", "---\nname: nm-bad\n---\n# NM")
	addFile("__MACOSX/skills/bad/SKILL.md", "---\nname: mac-bad\n---\n# Mac")
	addFile("no-skill-dir/README.md", "just docs")

	addFile("bad-sym-skill/SKILL.md", "---\nname: bad-sym\n---\n# Sym")
	symTarget := filepath.Join(repoDir, "bad-sym-skill", "evil-link")
	if err := os.Symlink("../skills/skill-000/SKILL.md", symTarget); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("bad-sym-skill/evil-link"); err != nil {
		t.Fatal(err)
	}

	h, err := wt.Commit("add bad condition fixtures", &git.CommitOptions{
		Author: &object.Signature{Name: "test", Email: "test@example.com", When: time.Unix(1700000100, 0)},
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := repo.CommitObject(h)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := c.Tree()
	if err != nil {
		t.Fatal(err)
	}

	candidates, truncated, err := discoverSkillsInTree(tree, "", "")
	if err != nil || truncated {
		t.Fatalf("discoverSkillsInTree = (%d, %v, %v)", len(candidates), truncated, err)
	}
	if len(candidates) != 51 {
		t.Fatalf("expected 51 discovered skills, got %d", len(candidates))
	}
	for _, cand := range candidates {
		switch cand.Name {
		case "nested-lone", "too-deep", "nm-bad", "mac-bad":
			t.Fatalf("unexpected excluded skill discovered: %+v", cand)
		}
	}

	emptyCands, _, err := discoverSkillsInTree(tree, "does-not-exist", "")
	if err != nil || len(emptyCands) != 0 {
		t.Fatalf("discoverSkillsInTree missing baseDir = (%d, %v), want (0, nil)", len(emptyCands), err)
	}

	f := &Fetcher{allowLocal: true}
	reqPaths := append([]string{}, skillPaths...)
	reqPaths = append(reqPaths,
		"missing/dir",
		"bad-sym-skill",
		"../etc/passwd",
		"skills/../../secret",
		"/abs/path",
		`skills\skill-000`,
	)
	got, commit, err := f.FetchMulti(context.Background(), GitSource{URL: repoDir}, reqPaths)
	if err != nil || commit != h.String() {
		t.Fatalf("FetchMulti = (commit=%q, err=%v)", commit, err)
	}
	for _, p := range skillPaths {
		res, ok := got[p]
		if !ok || res.Err != nil || !res.Files.Has("SKILL.md") || !res.Files.Has("helper.txt") {
			t.Fatalf("FetchMulti[%q] = (%+v, ok=%v)", p, res, ok)
		}
	}
	for _, badPath := range []string{"missing/dir", "bad-sym-skill", "../etc/passwd", "skills/../../secret", "/abs/path", `skills\skill-000`} {
		key := badPath
		if badPath == "/abs/path" {
			key = "abs/path"
		}
		res, ok := got[key]
		if !ok || !errors.Is(res.Err, ErrInvalidPackage) {
			t.Fatalf("FetchMulti[%q] = (%+v, ok=%v), want ErrInvalidPackage", badPath, res, ok)
		}
	}

	if _, _, _, err := f.Probe(context.Background(), GitSource{URL: repoDir, Path: "../escape"}); !errors.Is(err, ErrInvalidPackage) {
		t.Fatalf("Probe with traversal path = %v, want ErrInvalidPackage", err)
	}
}
