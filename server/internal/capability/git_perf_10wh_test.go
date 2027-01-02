package capability

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGitShallowPinnedCommitAndLegacyFallbacks(t *testing.T) {
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	t.Run("smart-http allowReachableSHA1InWant=true fetches historical commit shallowly", func(t *testing.T) {
		gs := setupGitHTTPBackendRepo(t, 120, 16*1024, 10, true)
		f := &Fetcher{allowLocal: true}
		gs.bytesSent.Store(0)
		gs.httpReqs.Store(0)
		gs.uploadPacks.Store(0)

		files, commit, err := f.Fetch(context.Background(), GitSource{
			URL:    gs.repoURL,
			Commit: gs.pinnedSHA,
			Path:   "skills/demo",
		}, "")
		if err != nil {
			t.Fatalf("Fetch pinned commit: %v", err)
		}
		if commit != gs.pinnedSHA || !files.Has("SKILL.md") {
			t.Fatalf("unexpected commit=%s files=%v", commit, files)
		}
		if got := gs.httpReqs.Load(); got != 2 {
			t.Fatalf("httpReqs = %d, want 2 (1 info/refs + 1 upload-pack)", got)
		}
		if got := gs.uploadPacks.Load(); got != 1 {
			t.Fatalf("uploadPacks = %d, want 1", got)
		}
		if got := gs.bytesSent.Load(); got > 256*1024 {
			t.Fatalf("wire bytes = %d, want shallow single-commit transfer < 256 KiB", got)
		}

		gs.httpReqs.Store(0)
		gs.uploadPacks.Store(0)
		files, commit, err = f.Fetch(context.Background(), GitSource{
			URL:  gs.repoURL,
			Ref:  "v1.0.0",
			Path: "skills/demo",
		}, "")
		if err != nil || commit != gs.tagSHA || !files.Has("SKILL.md") {
			t.Fatalf("Fetch by tag ref: commit=%s want=%s err=%v", commit, gs.tagSHA, err)
		}
		if got := gs.uploadPacks.Load(); got != 1 {
			t.Fatalf("tag fetch uploadPacks = %d, want 1", got)
		}

		gs.httpReqs.Store(0)
		gs.uploadPacks.Store(0)
		files, commit, err = f.Fetch(context.Background(), GitSource{
			URL:  gs.repoURL,
			Ref:  "main",
			Path: "skills/demo",
		}, "")
		if err != nil || commit != gs.headSHA || !files.Has("SKILL.md") {
			t.Fatalf("Fetch by branch ref: commit=%s want=%s err=%v", commit, gs.headSHA, err)
		}
		if got := gs.uploadPacks.Load(); got != 1 {
			t.Fatalf("branch fetch uploadPacks = %d, want 1", got)
		}

		gs.httpReqs.Store(0)
		if _, _, err := f.Fetch(context.Background(), GitSource{
			URL:  gs.repoURL,
			Ref:  "does-not-exist",
			Path: "skills/demo",
		}, ""); !errors.Is(err, ErrInvalidPackage) {
			t.Fatalf("missing ref err = %v, want ErrInvalidPackage", err)
		}
		if got := gs.httpReqs.Load(); got != 1 {
			t.Fatalf("missing ref httpReqs = %d, want 1", got)
		}

		if _, _, err := f.Fetch(context.Background(), GitSource{
			URL:    gs.repoURL,
			Commit: strings.Repeat("a", 40),
			Path:   "skills/demo",
		}, ""); !errors.Is(err, ErrInvalidPackage) {
			t.Fatalf("missing commit err = %v, want ErrInvalidPackage", err)
		}
	})

	t.Run("smart-http allowReachableSHA1InWant=false uses ls-remote shallow for ref-matched commit and falls back to full clone for unreferenced commit", func(t *testing.T) {
		gs := setupGitHTTPBackendRepo(t, 120, 16*1024, 10, false)
		f := &Fetcher{allowLocal: true}

		gs.bytesSent.Store(0)
		gs.uploadPacks.Store(0)
		files, commit, err := f.Fetch(context.Background(), GitSource{
			URL:    gs.repoURL,
			Commit: gs.tagSHA,
			Path:   "skills/demo",
		}, "")
		if err != nil || commit != gs.tagSHA || !files.Has("SKILL.md") {
			t.Fatalf("legacy server ref-matched commit fetch: commit=%s err=%v", commit, err)
		}
		if got := gs.uploadPacks.Load(); got != 1 {
			t.Fatalf("ref-matched legacy fetch uploadPacks = %d, want 1", got)
		}
		if got := gs.bytesSent.Load(); got > 256*1024 {
			t.Fatalf("ref-matched legacy fetch wire bytes = %d, want shallow transfer < 256 KiB", got)
		}

		gs.bytesSent.Store(0)
		gs.uploadPacks.Store(0)
		files, commit, err = f.Fetch(context.Background(), GitSource{
			URL:    gs.repoURL,
			Commit: gs.pinnedSHA,
			Path:   "skills/demo",
		}, "")
		if err != nil || commit != gs.pinnedSHA || !files.Has("SKILL.md") {
			t.Fatalf("legacy server unreferenced historical commit fallback: commit=%s err=%v", commit, err)
		}
		if got := gs.uploadPacks.Load(); got != 1 {
			t.Fatalf("legacy fallback uploadPacks = %d, want 1", got)
		}
	})

	t.Run("annotated tag fetched by ref and by peeled commit sha", func(t *testing.T) {
		root := t.TempDir()
		repoPath := filepath.Join(root, "repo.git")
		cmdInit := exec.Command("git", "init", "--bare", "--initial-branch=main", repoPath)
		if out, err := cmdInit.CombinedOutput(); err != nil {
			t.Skipf("git init failed: %v\n%s", err, out)
		}

		var fi bytes.Buffer
		for i := 1; i <= 5; i++ {
			fmt.Fprintf(&fi, "commit refs/heads/main\nmark :%d\ncommitter Test <t@example.com> %d +0000\ndata 3\nc%02d\n", i, 1700000000+i*60, i)
			if i > 1 {
				fmt.Fprintf(&fi, "from :%d\n", i-1)
			}
			body := fmt.Sprintf("# v%d\n", i)
			fmt.Fprintf(&fi, "M 100644 inline skills/demo/SKILL.md\ndata %d\n%s\n", len(body), body)
		}
		fi.WriteString("tag v-ann\nfrom :2\ntagger Test <t@example.com> 1700001000 +0000\ndata 13\nannotated tag\n")
		fi.WriteString("done\n")
		cmdFI := exec.Command("git", "fast-import", "--quiet")
		cmdFI.Dir = repoPath
		cmdFI.Stdin = bytes.NewReader(fi.Bytes())
		if out, err := cmdFI.CombinedOutput(); err != nil {
			t.Fatalf("fast-import: %v\n%s", err, out)
		}
		wantSHA := runGit(repoPath, "rev-parse", "v-ann^{commit}")

		f := &Fetcher{allowLocal: true}
		files, commit, err := f.Fetch(context.Background(), GitSource{
			URL:  "file://" + repoPath,
			Ref:  "v-ann",
			Path: "skills/demo",
		}, "")
		if err != nil || commit != wantSHA || string(files["SKILL.md"].Data) != "# v2\n" {
			t.Fatalf("annotated tag by Ref: commit=%s want=%s content=%q err=%v", commit, wantSHA, string(files["SKILL.md"].Data), err)
		}

		files, commit, err = f.Fetch(context.Background(), GitSource{
			URL:    "file://" + repoPath,
			Commit: wantSHA,
			Path:   "skills/demo",
		}, "")
		if err != nil || commit != wantSHA || string(files["SKILL.md"].Data) != "# v2\n" {
			t.Fatalf("annotated tag by peeled Commit: commit=%s want=%s content=%q err=%v", commit, wantSHA, string(files["SKILL.md"].Data), err)
		}
	})

	t.Run("branch takes precedence over identically named lightweight and annotated tag", func(t *testing.T) {
		root := t.TempDir()
		repoPath := filepath.Join(root, "repo.git")
		cmdInit := exec.Command("git", "init", "--bare", "--initial-branch=main", repoPath)
		if out, err := cmdInit.CombinedOutput(); err != nil {
			t.Skipf("git init failed: %v\n%s", err, out)
		}

		var fi bytes.Buffer
		for i := 1; i <= 4; i++ {
			fmt.Fprintf(&fi, "commit refs/heads/main\nmark :%d\ncommitter Test <t@example.com> %d +0000\ndata 3\nc%02d\n", i, 1700000000+i*60, i)
			if i > 1 {
				fmt.Fprintf(&fi, "from :%d\n", i-1)
			}
			body := fmt.Sprintf("# commit %d\n", i)
			fmt.Fprintf(&fi, "M 100644 inline skills/demo/SKILL.md\ndata %d\n%s\n", len(body), body)
		}
		fi.WriteString("reset refs/heads/release\nfrom :4\n\n")
		fi.WriteString("reset refs/tags/release\nfrom :2\n\n")
		fi.WriteString("reset refs/heads/release-ann\nfrom :3\n\n")
		fi.WriteString("tag release-ann\nfrom :1\ntagger Test <t@example.com> 1700002000 +0000\ndata 13\nannotated tag\n")
		fi.WriteString("done\n")

		cmdFI := exec.Command("git", "fast-import", "--quiet")
		cmdFI.Dir = repoPath
		cmdFI.Stdin = bytes.NewReader(fi.Bytes())
		if out, err := cmdFI.CombinedOutput(); err != nil {
			t.Fatalf("fast-import: %v\n%s", err, out)
		}

		branchLightSHA := runGit(repoPath, "rev-parse", "refs/heads/release")
		tagLightSHA := runGit(repoPath, "rev-parse", "refs/tags/release")
		if branchLightSHA == tagLightSHA {
			t.Fatal("expected distinct branch and tag commits")
		}
		branchAnnSHA := runGit(repoPath, "rev-parse", "refs/heads/release-ann")

		f := &Fetcher{allowLocal: true}
		files, commit, err := f.Fetch(context.Background(), GitSource{
			URL:  "file://" + repoPath,
			Ref:  "release",
			Path: "skills/demo",
		}, "")
		if err != nil || commit != branchLightSHA || string(files["SKILL.md"].Data) != "# commit 4\n" {
			t.Fatalf("branch-vs-lightweight-tag collision: commit=%s want=%s content=%q err=%v", commit, branchLightSHA, string(files["SKILL.md"].Data), err)
		}

		files, commit, err = f.Fetch(context.Background(), GitSource{
			URL:  "file://" + repoPath,
			Ref:  "release-ann",
			Path: "skills/demo",
		}, "")
		if err != nil || commit != branchAnnSHA || string(files["SKILL.md"].Data) != "# commit 3\n" {
			t.Fatalf("branch-vs-annotated-tag collision: commit=%s want=%s content=%q err=%v", commit, branchAnnSHA, string(files["SKILL.md"].Data), err)
		}
	})

	t.Run("fatal auth, 404, and quota errors stop without fallback retries", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
		}{
			{name: "auth_401", status: http.StatusUnauthorized},
			{name: "not_found_404", status: http.StatusNotFound},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var hits atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					hits.Add(1)
					if tc.status == http.StatusUnauthorized {
						w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
					}
					w.WriteHeader(tc.status)
				}))
				defer srv.Close()

				f := &Fetcher{allowLocal: true}
				_, _, err := f.Fetch(context.Background(), GitSource{
					URL:    srv.URL + "/repo.git",
					Commit: strings.Repeat("b", 40),
					Path:   "skills/demo",
				}, "")
				if !errors.Is(err, ErrFetch) {
					t.Fatalf("%s: err = %v, want ErrFetch", tc.name, err)
				}
				if got := hits.Load(); got != 1 {
					t.Fatalf("%s: hits = %d, want 1 (no fallback retries)", tc.name, got)
				}
			})
		}

		t.Run("quota_exceeded", func(t *testing.T) {
			gs := setupGitHTTPBackendRepo(t, 20, 16*1024, 2, true)
			gs.httpReqs.Store(0)
			gs.uploadPacks.Store(0)
			f := &Fetcher{allowLocal: true, maxCloneBytes: 1024}
			_, _, err := f.Fetch(context.Background(), GitSource{
				URL:    gs.repoURL,
				Commit: gs.pinnedSHA,
				Path:   "skills/demo",
			}, "")
			if !errors.Is(err, ErrFetch) {
				t.Fatalf("quota exceeded err = %v, want ErrFetch", err)
			}
			if got := gs.uploadPacks.Load(); got != 1 {
				t.Fatalf("quota exceeded uploadPacks = %d, want 1 (no fallback clone)", got)
			}
			if got := gs.httpReqs.Load(); got != 2 {
				t.Fatalf("quota exceeded httpReqs = %d, want 2 (no ls-remote or full-clone retry)", got)
			}
		})
	})

	t.Run("cancelled context fails fast without fallback", func(t *testing.T) {
		gs := setupGitHTTPBackendRepo(t, 10, 1024, 2, true)
		f := &Fetcher{allowLocal: true}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		gs.httpReqs.Store(0)
		if _, _, err := f.Fetch(ctx, GitSource{URL: gs.repoURL, Commit: gs.pinnedSHA, Path: "skills/demo"}, ""); err == nil {
			t.Fatal("expected error for canceled context")
		}
		if got := gs.httpReqs.Load(); got != 0 {
			t.Fatalf("canceled context sent %d requests, want 0", got)
		}
	})
}
