package capability

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func initMonorepoBenchTree(tb testing.TB, numSkills, numBlobs, blobSize int) (*object.Tree, []string, string) {
	tb.Helper()
	dir := tb.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		tb.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		tb.Fatal(err)
	}
	skillPaths := make([]string, 0, numSkills)
	for i := range numSkills {
		relDir := fmt.Sprintf("skills/skill-%03d", i)
		skillPaths = append(skillPaths, relDir)
		skillMD := fmt.Sprintf("---\nname: skill-%03d\ndescription: Skill %d\n---\n# Skill %d\n", i, i, i)
		fullMD := filepath.Join(dir, filepath.FromSlash(relDir), "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(fullMD), 0o750); err != nil {
			tb.Fatal(err)
		}
		if err := os.WriteFile(fullMD, []byte(skillMD), 0o600); err != nil {
			tb.Fatal(err)
		}
		helperPath := filepath.Join(dir, filepath.FromSlash(relDir), "helper.txt")
		if err := os.WriteFile(helperPath, []byte("helper content"), 0o600); err != nil {
			tb.Fatal(err)
		}
	}

	blobBody := bytes.Repeat([]byte{0x42, 0x7a, 0x13, 0x99}, blobSize/4)
	for i := range numBlobs {
		body := make([]byte, len(blobBody))
		copy(body, blobBody)
		body[0] = byte(i)
		body[1] = byte(i >> 8)
		rel := fmt.Sprintf("assets/bucket-%02d/blob-%04d.bin", i%10, i)
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			tb.Fatal(err)
		}
		if err := os.WriteFile(full, body, 0o600); err != nil {
			tb.Fatal(err)
		}
	}
	if _, err := wt.Add("."); err != nil {
		tb.Fatal(err)
	}

	h, err := wt.Commit("monorepo fixture", &git.CommitOptions{
		Author: &object.Signature{Name: "bench", Email: "bench@example.com", When: time.Unix(1700000000, 0)},
	})
	if err != nil {
		tb.Fatal(err)
	}
	c, err := repo.CommitObject(h)
	if err != nil {
		tb.Fatal(err)
	}
	tree, err := c.Tree()
	if err != nil {
		tb.Fatal(err)
	}
	return tree, skillPaths, dir
}

func BenchmarkGitFetchMulti50Skills1000Blobs(b *testing.B) {
	tree, skillPaths, _ := initMonorepoBenchTree(b, 50, 1000, 16*1024)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		for _, dir := range skillPaths {
			files, err := treeFiles(tree, dir)
			if err != nil || !files.Has("SKILL.md") {
				b.Fatalf("treeFiles(%q) = (%d files, %v)", dir, len(files), err)
			}
		}
	}
}

func BenchmarkGitProbe50Skills1000Blobs(b *testing.B) {
	tree, _, _ := initMonorepoBenchTree(b, 50, 1000, 16*1024)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		candidates, truncated, err := discoverSkillsInTree(tree, "", "")
		if err != nil || truncated || len(candidates) != 50 {
			b.Fatalf("discoverSkillsInTree = (%d, %v, %v)", len(candidates), truncated, err)
		}
	}
}
