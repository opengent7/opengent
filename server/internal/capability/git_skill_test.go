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

	files, commit, err := f.Fetch(context.Background(), GitSource{URL: repoDir, SkillID: "my-frontmatter-skill"}, "")
	if err != nil {
		t.Fatalf("fetch by frontmatter name failed: %v", err)
	}
	if commit == "" || !files.Has("SKILL.md") {
		t.Fatalf("expected SKILL.md and commit, got commit=%q files=%v", commit, files)
	}

	files, _, err = f.Fetch(context.Background(), GitSource{URL: repoDir, SkillID: "frontend-design"}, "")
	if err != nil || !files.Has("SKILL.md") || !files.Has("helper.txt") {
		t.Fatalf("fetch frontend-design = (%v, %v), want SKILL.md + helper.txt", files, err)
	}

	files, _, err = f.Fetch(context.Background(), GitSource{URL: repoDir, SkillID: "dir-only"}, "")
	if err != nil || !files.Has("SKILL.md") || !files.Has("ref.md") {
		t.Fatalf("fetch dir-only = (%v, %v), want SKILL.md + ref.md", files, err)
	}

	if _, _, err := f.Fetch(context.Background(), GitSource{URL: repoDir, SkillID: "ignored-skill"}, ""); err == nil {
		t.Fatal("expected node_modules skill to be ignored")
	}
	if _, _, err := f.Fetch(context.Background(), GitSource{URL: repoDir, SkillID: "too-deep"}, ""); err == nil {
		t.Fatal("expected skill deeper than depth 6 to be ignored")
	}

	if _, _, err := f.Fetch(context.Background(), GitSource{URL: repoDir, Path: "skills", SkillID: "frontend-design"}, ""); err == nil {
		t.Fatal("expected path + skill_id to be rejected")
	}
}

func TestFindSkillDirMatchesDiscoveryRules(t *testing.T) {
	dir := initSkillTestRepo(t, map[string]string{
		"z-real/SKILL.md":                     "---\nname: sym-skill\ndescription: Real\n---\n# Real",
		"z-real/ok.txt":                       "real",
		"__MACOSX/skills/dup/SKILL.md":        "---\nname: dup-skill\n---\n# Junk",
		"skills/dup/SKILL.md":                 "---\nname: dup-skill\n---\n# Real dup",
		"skills/dup/real.txt":                 "dup-ok",
		"__MACOSX/skills/only-mac/SKILL.md":   "---\nname: only-mac\n---\n# Only mac",
		"skills/alpha/SKILL.md":               "---\nname: alpha\n---\n# Alpha",
		"skills/alpha/examples/demo/SKILL.md": "---\nname: demo\n---\n# Nested lone",
	})

	repo, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	symPath := filepath.Join(dir, "a-sym", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(symPath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../z-real/SKILL.md", symPath); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("a-sym/SKILL.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("add symlink", &git.CommitOptions{
		Author: &object.Signature{Name: "test", Email: "test@example.com", When: time.Now().Add(time.Second)},
	}); err != nil {
		t.Fatal(err)
	}

	f := &Fetcher{allowLocal: true}

	files, _, err := f.Fetch(context.Background(), GitSource{URL: dir, SkillID: "sym-skill"}, "")
	if err != nil || !files.Has("ok.txt") {
		t.Fatalf("expected symlink a-sym to be skipped and z-real selected, got files=%v err=%v", files, err)
	}

	files, _, err = f.Fetch(context.Background(), GitSource{URL: dir, SkillID: "dup-skill"}, "")
	if err != nil || !files.Has("real.txt") {
		t.Fatalf("expected __MACOSX/skills/dup to be skipped and skills/dup selected, got files=%v err=%v", files, err)
	}

	if _, _, err := f.Fetch(context.Background(), GitSource{URL: dir, SkillID: "only-mac"}, ""); err == nil {
		t.Fatal("expected __MACOSX-only skill to be ignored")
	}

	if _, _, err := f.Fetch(context.Background(), GitSource{URL: dir, SkillID: "demo"}, ""); err == nil {
		t.Fatal("expected lone nested SKILL.md inside alpha to be excluded just like Probe")
	}
}
