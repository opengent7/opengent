package capability

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
		"skills/alpha/SKILL.md":              {Data: []byte("---\nname: Alpha Skill\ndescription: Main alpha\n---\n")},
		"skills/alpha/examples/sub/SKILL.md": {Data: []byte("---\nname: sub\n---\n")},
		"pack/SKILL.md":                      {Data: []byte("---\nname: pack\ndescription: Pack root\n---\n")},
		"pack/one/SKILL.md":                  {Data: []byte("---\nname: one\ndescription: First\n---\n")},
		"pack/two/SKILL.md":                  {Data: []byte("---\nname: 中文技能\ndescription: Fallback to folder\n---\n")},
		"node_modules/ignored/SKILL.md":      {Data: []byte("---\nname: ignored\n---\n")},
		"__MACOSX/skills/alpha/SKILL.md":     {Data: []byte("---\nname: mac\n---\n")},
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

	cands, commit1, truncated, err := f.Probe(context.Background(), GitSource{URL: dir})
	if err != nil {
		t.Fatalf("Probe failed: %v", err)
	}
	if truncated || len(cands) != 2 || commit1 == "" {
		t.Fatalf("Probe = (len=%d, commit=%q, truncated=%v)", len(cands), commit1, truncated)
	}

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

func filterSkillDirsReference(dirs []string) []string {
	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	isCollection := func(outer string) bool {
		n := 0
		for _, d := range dirs {
			var below string
			if outer == "" {
				below = d
			} else if rest, ok := strings.CutPrefix(d, outer+"/"); ok {
				below = rest
			}
			if below == "" || strings.Contains(below, "/") {
				continue
			}
			n++
			if n > 1 {
				return true
			}
		}
		return false
	}
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		nested := slices.ContainsFunc(out, func(o string) bool {
			return (o == "" && d != "" || (o != "" && strings.HasPrefix(d, o+"/"))) && !isCollection(o)
		})
		if !nested {
			out = append(out, d)
		}
	}
	return out
}

func TestFilterSkillDirsEdgeCases(t *testing.T) {
	tests := []struct {
		name string
		dirs []string
		want []string
	}{
		{
			name: "nil slice",
			dirs: nil,
			want: []string{},
		},
		{
			name: "empty slice",
			dirs: []string{},
			want: []string{},
		},
		{
			name: "root only",
			dirs: []string{""},
			want: []string{""},
		},
		{
			name: "single dir",
			dirs: []string{"skills/alpha"},
			want: []string{"skills/alpha"},
		},
		{
			name: "duplicates",
			dirs: []string{"a/b", "a", "a", "a/b", "b"},
			want: []string{"a", "b"},
		},
		{
			name: "root non-collection with single direct child",
			dirs: []string{"", "a", "a/b", "a/c"},
			want: []string{""},
		},
		{
			name: "root non-collection with only grandchildren",
			dirs: []string{"", "a/b", "a/c"},
			want: []string{""},
		},
		{
			name: "root collection with two direct children",
			dirs: []string{"", "a", "b", "a/sub", "b/x", "b/y", "b/x/deep"},
			want: []string{"", "a", "b", "b/x", "b/y"},
		},
		{
			name: "ascii order hyphen and dot before slash",
			dirs: []string{"code", "code-review", "code-review/sub", "code.v2", "code.v2/sub", "code/sub"},
			want: []string{"code", "code-review", "code.v2"},
		},
		{
			name: "deep sibling collections vs single-child chains",
			dirs: []string{
				"p",
				"p/c1", "p/c2",
				"p/c1/s1", "p/c1/s2",
				"p/c1/s1/deep",
				"p/c2/only", "p/c2/only/deep", "p/c2/only/deep/deeper",
			},
			want: []string{"p", "p/c1", "p/c1/s1", "p/c1/s2", "p/c2"},
		},
		{
			name: "non-collection with zero direct children but multiple grandchildren",
			dirs: []string{"skills/alpha", "skills/alpha/examples/sub1", "skills/alpha/examples/sub2"},
			want: []string{"skills/alpha"},
		},
		{
			name: "leading trailing and double slashes",
			dirs: []string{"/", "//", "/a", "/a/b", "/a/c", "x", "x/", "x//y", "x/z/"},
			want: []string{"/", "/a", "/a/b", "/a/c", "x"},
		},
		{
			name: "root with leading-slash entries",
			dirs: []string{"", "/a", "/b"},
			want: []string{""},
		},
		{
			name: "trailing-slash collection with double-slash children",
			dirs: []string{"a/", "a//b", "a//c", "a//b/sub"},
			want: []string{"a/", "a//b", "a//c"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			inFast := slices.Clone(tc.dirs)
			inRef := slices.Clone(tc.dirs)
			got := filterSkillDirs(inFast)
			ref := filterSkillDirsReference(inRef)
			if !reflect.DeepEqual(got, ref) {
				t.Fatalf("parity mismatch:\ngot: %#v\nref: %#v", got, ref)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("unexpected result:\ngot:  %#v\nwant: %#v", got, tc.want)
			}
		})
	}
}

func TestFilterSkillDirsRandomizedDifferentialParity(t *testing.T) {
	state := 421337
	nextInt := func(n int) int {
		state = (state*1103515245 + 12345) & 0x7fffffff
		return (state >> 16) % n
	}
	tokens := []string{"a", "a-1", "a-1-2", "a.2", "a 3", "b", "c", "pack", "sub", "examples", ""}

	for trial := range 1000 {
		n := nextInt(80)
		dirs := make([]string, 0, n)
		pool := []string{"", "a", "a-1", "a-1-2", "a.2", "a 3", "pack", "b"}
		for range n {
			var d string
			switch nextInt(10) {
			case 0:
				d = ""
			case 1:
				d = "/" + tokens[nextInt(len(tokens))]
				if nextInt(2) == 0 {
					d += "/" + tokens[nextInt(len(tokens))]
				}
			case 2:
				if len(dirs) > 0 {
					d = dirs[nextInt(len(dirs))]
				}
			default:
				parent := pool[nextInt(len(pool))]
				seg := tokens[nextInt(len(tokens)-1)]
				if parent == "" {
					d = seg
				} else {
					d = parent + "/" + seg
				}
				if len(pool) < 64 {
					pool = append(pool, d)
				}
			}
			dirs = append(dirs, d)
		}

		inFast := slices.Clone(dirs)
		inRef := slices.Clone(dirs)
		got := filterSkillDirs(inFast)
		ref := filterSkillDirsReference(inRef)
		if !reflect.DeepEqual(got, ref) {
			t.Fatalf("trial %d mismatch on input %#v:\ngot: %#v\nref: %#v", trial, dirs, got, ref)
		}
	}
}
