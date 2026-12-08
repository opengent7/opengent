package capability

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func initSkillTestRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	for rel, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(rel); err != nil {
			t.Fatal(err)
		}
	}
	_, err = wt.Commit("initial", &git.CommitOptions{
		Author: &object.Signature{Name: "test", Email: "test@example.com", When: time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestFetchSkillBySkillID(t *testing.T) {
	repoDir := initSkillTestRepo(t, map[string]string{
		"skills/ui/frontend-design/SKILL.md":   "---\nname: frontend-design\ndescription: UI\n---\n# Design",
		"skills/ui/frontend-design/helper.txt": "ok",
		"catalog/dir-only/SKILL.md":            "# No frontmatter",
		"catalog/dir-only/ref.md":              "ref",
		"node_modules/ignored-skill/SKILL.md":  "---\nname: ignored-skill\n---\n# Ignored",
		"a/b/c/d/e/f/g/too-deep/SKILL.md":      "---\nname: too-deep\n---\n# Too deep",
		"skills/custom-alias/SKILL.md":         "---\nname: \"my-frontmatter-skill\"\n---\n# Alias",
	})

	f := &Fetcher{allowLocal: true}

	// Match by frontmatter name (even when directory name differs).
	files, commit, err := f.Fetch(context.Background(), GitSource{URL: repoDir, SkillID: "my-frontmatter-skill"}, "")
	if err != nil {
		t.Fatalf("fetch by frontmatter name failed: %v", err)
	}
	if commit == "" || !files.Has("SKILL.md") {
		t.Fatalf("expected SKILL.md and commit, got commit=%q files=%v", commit, files)
	}

	// Match nested skill with extra files.
	files, _, err = f.Fetch(context.Background(), GitSource{URL: repoDir, SkillID: "frontend-design"}, "")
	if err != nil || !files.Has("SKILL.md") || !files.Has("helper.txt") {
		t.Fatalf("fetch frontend-design = (%v, %v), want SKILL.md + helper.txt", files, err)
	}

	// Match by directory name when frontmatter is absent.
	files, _, err = f.Fetch(context.Background(), GitSource{URL: repoDir, SkillID: "dir-only"}, "")
	if err != nil || !files.Has("SKILL.md") || !files.Has("ref.md") {
		t.Fatalf("fetch dir-only = (%v, %v), want SKILL.md + ref.md", files, err)
	}

	// node_modules and depth > 6 must be skipped.
	if _, _, err := f.Fetch(context.Background(), GitSource{URL: repoDir, SkillID: "ignored-skill"}, ""); err == nil {
		t.Fatal("expected node_modules skill to be ignored")
	}
	if _, _, err := f.Fetch(context.Background(), GitSource{URL: repoDir, SkillID: "too-deep"}, ""); err == nil {
		t.Fatal("expected skill deeper than depth 6 to be ignored")
	}

	// Path + SkillID mutually exclusive.
	if _, _, err := f.Fetch(context.Background(), GitSource{URL: repoDir, Path: "skills", SkillID: "frontend-design"}, ""); err == nil {
		t.Fatal("expected path + skill_id to be rejected")
	}
}
