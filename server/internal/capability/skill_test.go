package capability

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func TestParseSkillInput(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		wantURL string
		wantRef string
		wantDir string
		wantID  string
		wantErr bool
	}{
		{
			name:    "github shorthand",
			in:      "anthropics/skills",
			wantURL: "https://github.com/anthropics/skills.git",
		},
		{
			name:    "github url without scheme",
			in:      "github.com/anthropics/skills",
			wantURL: "https://github.com/anthropics/skills.git",
		},
		{
			name:    "github tree url with ref and path",
			in:      "https://github.com/anthropics/skills/tree/main/skills/frontend-design",
			wantURL: "https://github.com/anthropics/skills.git",
			wantRef: "main",
			wantDir: "skills/frontend-design",
		},
		{
			name:    "github blob SKILL.md url",
			in:      "https://github.com/anthropics/skills/blob/v1.0/skills/review/SKILL.md",
			wantURL: "https://github.com/anthropics/skills.git",
			wantRef: "v1.0",
			wantDir: "skills/review",
		},
		{
			name:    "gitlab nested group tree url",
			in:      "https://gitlab.example.com/team/sub/skills/-/tree/develop/prompts/review",
			wantURL: "https://gitlab.example.com/team/sub/skills.git",
			wantRef: "develop",
			wantDir: "prompts/review",
		},
		{
			name:    "npx skills add command with --skill",
			in:      "npx -y skills add anthropics/skills --skill frontend-design",
			wantURL: "https://github.com/anthropics/skills.git",
			wantID:  "frontend-design",
		},
		{
			name:    "pnpm dlx skills add command with -s",
			in:      "pnpm dlx skills add https://github.com/acme/kit -s code-review",
			wantURL: "https://github.com/acme/kit.git",
			wantID:  "code-review",
		},
		{
			name:    "reject local path",
			in:      "/Users/me/skills",
			wantErr: true,
		},
		{
			name:    "reject tilde path",
			in:      "~/skills/my-skill",
			wantErr: true,
		},
		{
			name:    "reject direct zip url",
			in:      "https://example.com/my-skill.zip",
			wantErr: true,
		},
		{
			name:    "reject http url",
			in:      "http://github.com/acme/skills",
			wantErr: true,
		},
		{
			name:    "reject ssh url",
			in:      "git@github.com:acme/skills.git",
			wantErr: true,
		},
		{
			name:    "reject private ip",
			in:      "https://127.0.0.1/acme/skills.git",
			wantErr: true,
		},
		{
			name:    "reject path traversal",
			in:      "https://github.com/acme/skills/tree/main/../etc",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseSkillInput(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseSkillInput(%q) = %+v, want error", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseSkillInput(%q) unexpected error: %v", tc.in, err)
			}
			if got.URL != tc.wantURL || got.Ref != tc.wantRef || got.Path != tc.wantDir || got.SkillID != tc.wantID {
				t.Fatalf("ParseSkillInput(%q) = %+v, want url=%q ref=%q path=%q id=%q", tc.in, got, tc.wantURL, tc.wantRef, tc.wantDir, tc.wantID)
			}
		})
	}
}

func TestBuildAndRewriteSkillMarkdown(t *testing.T) {
	// Description containing colons, quotes, newlines and --- must serialize safely via yaml.Marshal.
	desc := "Runs checks: \"strict\"\n--- not a separator"
	md, err := BuildSkillMarkdown("code-review", desc, "# Steps\n\n1. Read diff.")
	if err != nil {
		t.Fatalf("BuildSkillMarkdown failed: %v", err)
	}
	fm := ParseSkillFrontmatter(md)
	if fm.Error != "" {
		t.Fatalf("ParseSkillFrontmatter error: %s\nmd:\n%s", fm.Error, string(md))
	}
	if fm.Name != "code-review" {
		t.Fatalf("fm.Name = %q, want code-review", fm.Name)
	}
	if !strings.Contains(fm.Description, "strict") || !strings.Contains(fm.Description, "--- not a separator") {
		t.Fatalf("fm.Description lost content: %q", fm.Description)
	}

	// Rewrite existing name preserving other YAML fields and body.
	orig := []byte("---\nname: old-name\ndescription: Keep me\ndisable-model-invocation: true\n---\r\n\r\n# Body\r\nLine 2\r\n")
	rewritten, err := RewriteSkillFrontmatterName(orig, "new-name")
	if err != nil {
		t.Fatalf("RewriteSkillFrontmatterName failed: %v", err)
	}
	if !strings.Contains(string(rewritten), "disable-model-invocation: true") || !strings.Contains(string(rewritten), "# Body") {
		t.Fatalf("rewrite lost fields/body:\n%s", string(rewritten))
	}
	if fm2 := ParseSkillFrontmatter(rewritten); fm2.Name != "new-name" || fm2.Description != "Keep me" {
		t.Fatalf("rewritten frontmatter = %+v", fm2)
	}

	// Prepend minimal frontmatter when absent.
	bare := []byte("# Plain skill\n\nJust markdown.")
	withFM, err := RewriteSkillFrontmatterName(bare, "plain-skill")
	if err != nil {
		t.Fatalf("RewriteSkillFrontmatterName on bare markdown failed: %v", err)
	}
	if fm3 := ParseSkillFrontmatter(withFM); fm3.Name != "plain-skill" {
		t.Fatalf("bare rewrite frontmatter = %+v", fm3)
	}
	if !strings.Contains(string(withFM), "Just markdown.") {
		t.Fatalf("bare rewrite lost body:\n%s", string(withFM))
	}

	// Nested `metadata.name` must NEVER be overwritten; only top-level `name` is rewritten.
	nestedBoth := []byte("---\nmetadata:\n  name: inner-keep\nname: outer-old\ndescription: Nested test\n---\n# Body\n")
	rewrittenNested, err := RewriteSkillFrontmatterName(nestedBoth, "outer-new")
	if err != nil {
		t.Fatalf("RewriteSkillFrontmatterName nested failed: %v", err)
	}
	if fmNested := ParseSkillFrontmatter(rewrittenNested); fmNested.Error != "" || fmNested.Name != "outer-new" || fmNested.Description != "Nested test" {
		t.Fatalf("nested rewrite parsed = %+v\nraw:\n%s", fmNested, string(rewrittenNested))
	}
	if !strings.Contains(string(rewrittenNested), "  name: inner-keep") {
		t.Fatalf("nested metadata.name was corrupted:\n%s", string(rewrittenNested))
	}

	// Nested `metadata.name` without top-level `name` must insert top-level `name` and preserve nested `name`.
	nestedOnly := []byte("---\nmetadata:\n  name: inner-only\ndescription: No top name\n---\n# Body\n")
	rewrittenInsert, err := RewriteSkillFrontmatterName(nestedOnly, "inserted-top")
	if err != nil {
		t.Fatalf("RewriteSkillFrontmatterName insert top failed: %v", err)
	}
	if fmIns := ParseSkillFrontmatter(rewrittenInsert); fmIns.Error != "" || fmIns.Name != "inserted-top" || fmIns.Description != "No top name" {
		t.Fatalf("insert top rewrite parsed = %+v\nraw:\n%s", fmIns, string(rewrittenInsert))
	}
	if !strings.Contains(string(rewrittenInsert), "  name: inner-only") {
		t.Fatalf("nested metadata.name lost on insert:\n%s", string(rewrittenInsert))
	}

	// Multiline block scalar top-level `name` must be cleanly replaced without leaving orphan lines.
	blockScalar := []byte("---\nname: |\n  multi\n  line\ndescription: Still here\n---\n# Body\n")
	rewrittenBlock, err := RewriteSkillFrontmatterName(blockScalar, "clean-slug")
	if err != nil {
		t.Fatalf("RewriteSkillFrontmatterName block scalar failed: %v", err)
	}
	if fmBlk := ParseSkillFrontmatter(rewrittenBlock); fmBlk.Error != "" || fmBlk.Name != "clean-slug" || fmBlk.Description != "Still here" {
		t.Fatalf("block scalar rewrite parsed = %+v\nraw:\n%s", fmBlk, string(rewrittenBlock))
	}
}

func TestDiscoverSkillsInFilesCollectionAndNesting(t *testing.T) {
	files := Files{
		// Single skill with a lone nested example SKILL.md -> nested example is ignored.
		"skills/alpha/SKILL.md":              {Data: []byte("---\nname: Alpha Skill\ndescription: Main alpha\n---\n")},
		"skills/alpha/examples/sub/SKILL.md": {Data: []byte("---\nname: sub\n---\n")},
		// Collection with 2+ direct children -> children are kept.
		"pack/SKILL.md":     {Data: []byte("---\nname: pack\ndescription: Pack root\n---\n")},
		"pack/one/SKILL.md": {Data: []byte("---\nname: one\ndescription: First\n---\n")},
		"pack/two/SKILL.md": {Data: []byte("---\nname: 中文技能\ndescription: Fallback to folder\n---\n")},
		// Ignored directories.
		"node_modules/ignored/SKILL.md":  {Data: []byte("---\nname: ignored\n---\n")},
		"__MACOSX/skills/alpha/SKILL.md": {Data: []byte("---\nname: mac\n---\n")},
	}
	cands, truncated, err := DiscoverSkillsInFiles(files, "")
	if err != nil {
		t.Fatalf("DiscoverSkillsInFiles failed: %v", err)
	}
	if truncated {
		t.Fatal("unexpected truncated=true")
	}
	got := map[string]SkillCandidate{}
	for _, c := range cands {
		got[c.Path] = c
	}
	if _, nestedPresent := got["skills/alpha/examples/sub"]; nestedPresent {
		t.Fatal("expected lone nested SKILL.md inside alpha to be skipped")
	}
	if got["skills/alpha"].SuggestedName != "alpha-skill" {
		t.Fatalf("alpha suggested_name = %q, want alpha-skill", got["skills/alpha"].SuggestedName)
	}
	if got["pack/one"].SuggestedName != "one" {
		t.Fatalf("pack/one suggested_name = %q, want one", got["pack/one"].SuggestedName)
	}
	// Non-ASCII frontmatter name falls back to folder name ("two").
	if got["pack/two"].SuggestedName != "two" {
		t.Fatalf("pack/two suggested_name = %q, want two", got["pack/two"].SuggestedName)
	}
}

func TestProbeAndFetchMultiShallowHitAndFullFallback(t *testing.T) {
	dir := initSkillTestRepo(t, map[string]string{
		"skills/a/SKILL.md": "---\nname: alpha\ndescription: Alpha v1\n---\n# Alpha v1",
		"skills/b/SKILL.md": "---\nname: beta\ndescription: Beta v1\n---\n# Beta v1",
	})
	f := &Fetcher{allowLocal: true}

	// Probe discovers both skills and returns pinned HEAD commit.
	cands, commit1, truncated, err := f.Probe(context.Background(), GitSource{URL: dir})
	if err != nil {
		t.Fatalf("Probe failed: %v", err)
	}
	if truncated || len(cands) != 2 || commit1 == "" {
		t.Fatalf("Probe = (len=%d, commit=%q, truncated=%v)", len(cands), commit1, truncated)
	}

	// Case 1: FetchMulti at commit1 hits shallow HEAD directly and isolates bad sibling paths.
	multi1, gotCommit1, err := f.FetchMulti(context.Background(), GitSource{URL: dir, Commit: commit1}, []string{"skills/a", "skills/b", "../escape"})
	if err != nil {
		t.Fatalf("FetchMulti shallow hit failed: %v", err)
	}
	if gotCommit1 != commit1 || len(multi1) != 3 {
		t.Fatalf("FetchMulti shallow hit got commit=%q len=%d", gotCommit1, len(multi1))
	}
	if multi1["skills/a"].Err != nil || !strings.Contains(string(multi1["skills/a"].Files["SKILL.md"].Data), "Alpha v1") {
		t.Fatalf("unexpected alpha v1 result: %+v", multi1["skills/a"])
	}
	if multi1["../escape"].Err == nil {
		t.Fatal("expected per-path error for path traversal entry")
	}

	// Advance HEAD with a second commit, then request commit1 again -> must fall back to full clone and still return v1!
	repo, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skills/a/SKILL.md"), []byte("---\nname: alpha\ndescription: Alpha v2\n---\n# Alpha v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("skills/a/SKILL.md"); err != nil {
		t.Fatal(err)
	}
	commit2Hash, err := wt.Commit("update alpha", &git.CommitOptions{
		Author: &object.Signature{Name: "test", Email: "test@example.com", When: time.Now().Add(time.Second)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if commit2Hash.String() == commit1 {
		t.Fatal("expected commit2 to differ from commit1")
	}

	// Case 2: FetchMulti at older commit1 falls back to full clone and returns v1 (not v2).
	multiOld, gotCommitOld, err := f.FetchMulti(context.Background(), GitSource{URL: dir, Commit: commit1}, []string{"skills/a"})
	if err != nil {
		t.Fatalf("FetchMulti fallback failed: %v", err)
	}
	if gotCommitOld != commit1 {
		t.Fatalf("FetchMulti fallback commit = %q, want %q", gotCommitOld, commit1)
	}
	if multiOld["skills/a"].Err != nil || !strings.Contains(string(multiOld["skills/a"].Files["SKILL.md"].Data), "Alpha v1") {
		t.Fatalf("expected pinned Alpha v1 after HEAD moved, got: %+v", multiOld["skills/a"])
	}
}
