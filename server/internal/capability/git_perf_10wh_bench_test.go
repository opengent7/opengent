package capability

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/cgi" //nolint:gosec // test-only git-http-backend loopback harness
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type gitHTTPBenchServer struct {
	srv         *httptest.Server
	repoURL     string
	pinnedSHA   string
	tagSHA      string
	headSHA     string
	bytesSent   atomic.Int64
	httpReqs    atomic.Int64
	uploadPacks atomic.Int64
}

type countingResponseWriter struct {
	http.ResponseWriter
	counter *atomic.Int64
}

func (w *countingResponseWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.counter.Add(int64(n))
	return n, err
}

func fillPseudoRandomBlob(dst []byte, seed uint32) {
	var state [32]byte
	binary.LittleEndian.PutUint32(state[:4], seed)
	for off := 0; off < len(dst); off += len(state) {
		state = sha256.Sum256(state[:])
		copy(dst[off:], state[:])
	}
}

func setupGitHTTPBackendRepo(tb testing.TB, numCommits, blobSize, numTags int, allowReachableSHA1 bool) *gitHTTPBenchServer {
	tb.Helper()
	execPathOut, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		tb.Skipf("git not available: %v", err)
	}
	backendPath := filepath.Join(strings.TrimSpace(string(execPathOut)), "git-http-backend")
	if _, err := os.Stat(backendPath); err != nil {
		tb.Skipf("git-http-backend not found at %s: %v", backendPath, err)
	}

	root := tb.TempDir()
	repoPath := filepath.Join(root, "repo.git")
	runGit := func(dir string, stdin []byte, args ...string) string {
		cmd := exec.Command("git", args...)
		if dir != "" {
			cmd.Dir = dir
		}
		if stdin != nil {
			cmd.Stdin = bytes.NewReader(stdin)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			tb.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	runGit("", nil, "init", "--bare", "--initial-branch=main", repoPath)

	var fi bytes.Buffer
	blobBuf := make([]byte, blobSize)
	headAssetBuf := make([]byte, 32*1024)
	pinnedIndex := max(numCommits-400, 1)
	tagIndex := max(numCommits-50, 1)

	for i := 1; i <= numCommits; i++ {
		fillPseudoRandomBlob(blobBuf, uint32(i)) //nolint:gosec // small positive commit index in benchmark fixture
		fmt.Fprintf(&fi, "commit refs/heads/main\n")
		fmt.Fprintf(&fi, "mark :%d\n", i)
		fmt.Fprintf(&fi, "committer Bench <bench@example.com> %d +0000\n", 1700000000+i*60)
		msg := fmt.Sprintf("commit %d", i)
		fmt.Fprintf(&fi, "data %d\n%s\n", len(msg), msg)
		if i > 1 {
			fmt.Fprintf(&fi, "from :%d\n", i-1)
		}
		fmt.Fprintf(&fi, "M 100644 inline history/blob.bin\n")
		fmt.Fprintf(&fi, "data %d\n", len(blobBuf))
		fi.Write(blobBuf)
		fi.WriteByte('\n')

		if i == 1 || i == pinnedIndex || i == tagIndex || i == numCommits {
			skillBody := fmt.Sprintf("---\nname: demo\n---\n# Demo commit %d\n", i)
			fmt.Fprintf(&fi, "M 100644 inline skills/demo/SKILL.md\n")
			fmt.Fprintf(&fi, "data %d\n%s\n", len(skillBody), skillBody)
		}
		if i == numCommits {
			for a := range uint32(6) {
				fillPseudoRandomBlob(headAssetBuf, 100000+a)
				fmt.Fprintf(&fi, "M 100644 inline assets/file-%02d.bin\n", a)
				fmt.Fprintf(&fi, "data %d\n", len(headAssetBuf))
				fi.Write(headAssetBuf)
				fi.WriteByte('\n')
			}
		}
	}

	for t := 1; t < numTags; t++ {
		target := 1 + (t*(numCommits-1))/numTags
		fmt.Fprintf(&fi, "reset refs/tags/v0.%d.0\nfrom :%d\n\n", t, target)
	}
	fmt.Fprintf(&fi, "reset refs/tags/v1.0.0\nfrom :%d\n\n", tagIndex)
	fi.WriteString("done\n")

	runGit(repoPath, fi.Bytes(), "fast-import", "--quiet")
	runGit(repoPath, nil, "config", "http.uploadpack", "true")
	if allowReachableSHA1 {
		runGit(repoPath, nil, "config", "uploadpack.allowReachableSHA1InWant", "true")
	} else {
		runGit(repoPath, nil, "config", "uploadpack.allowReachableSHA1InWant", "false")
	}
	runGit(repoPath, nil, "repack", "-a", "-d", "-q")

	pinnedSHA := runGit(repoPath, nil, "rev-parse", fmt.Sprintf("refs/heads/main~%d", numCommits-pinnedIndex))
	tagSHA := runGit(repoPath, nil, "rev-parse", "refs/tags/v1.0.0")
	headSHA := runGit(repoPath, nil, "rev-parse", "refs/heads/main")

	gs := &gitHTTPBenchServer{
		pinnedSHA: pinnedSHA,
		tagSHA:    tagSHA,
		headSHA:   headSHA,
	}

	gs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gs.httpReqs.Add(1)
		if strings.HasSuffix(r.URL.Path, "/git-upload-pack") {
			gs.uploadPacks.Add(1)
		}
		cw := &countingResponseWriter{ResponseWriter: w, counter: &gs.bytesSent}
		h := &cgi.Handler{
			Path: backendPath,
			Env: []string{
				"GIT_PROJECT_ROOT=" + root,
				"GIT_HTTP_EXPORT_ALL=1",
				"PATH=" + os.Getenv("PATH"),
			},
		}
		h.ServeHTTP(cw, r)
	}))
	tb.Cleanup(gs.srv.Close)
	gs.repoURL = gs.srv.URL + "/repo.git"
	return gs
}

func BenchmarkPerf10WHGitFetchPinnedCommit(b *testing.B) {
	gs := setupGitHTTPBackendRepo(b, 500, 32*1024, 50, true)
	f := &Fetcher{allowLocal: true}
	src := GitSource{URL: gs.repoURL, Commit: gs.pinnedSHA, Path: "skills/demo"}
	ctx := context.Background()

	b.ReportAllocs()
	gs.bytesSent.Store(0)
	gs.httpReqs.Store(0)
	gs.uploadPacks.Store(0)
	b.ResetTimer()
	for b.Loop() {
		files, commit, err := f.Fetch(ctx, src, "")
		if err != nil {
			b.Fatal(err)
		}
		if commit != gs.pinnedSHA || !files.Has("SKILL.md") {
			b.Fatalf("unexpected result: commit=%s files=%v", commit, files)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(gs.bytesSent.Load())/float64(b.N), "wire-B/op")
	b.ReportMetric(float64(gs.httpReqs.Load())/float64(b.N), "http-reqs/op")
	b.ReportMetric(float64(gs.uploadPacks.Load())/float64(b.N), "upload-packs/op")
}

func BenchmarkPerf10WHGitFetchByTagRef(b *testing.B) {
	gs := setupGitHTTPBackendRepo(b, 500, 32*1024, 50, true)
	f := &Fetcher{allowLocal: true}
	src := GitSource{URL: gs.repoURL, Ref: "v1.0.0", Path: "skills/demo"}
	ctx := context.Background()

	b.ReportAllocs()
	gs.bytesSent.Store(0)
	gs.httpReqs.Store(0)
	gs.uploadPacks.Store(0)
	b.ResetTimer()
	for b.Loop() {
		files, commit, err := f.Fetch(ctx, src, "")
		if err != nil {
			b.Fatal(err)
		}
		if commit != gs.tagSHA || !files.Has("SKILL.md") {
			b.Fatalf("unexpected result: commit=%s want=%s", commit, gs.tagSHA)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(gs.bytesSent.Load())/float64(b.N), "wire-B/op")
	b.ReportMetric(float64(gs.httpReqs.Load())/float64(b.N), "http-reqs/op")
	b.ReportMetric(float64(gs.uploadPacks.Load())/float64(b.N), "upload-packs/op")
}
