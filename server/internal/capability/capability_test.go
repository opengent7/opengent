package capability

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-billy/v5/osfs"
	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

type entry struct {
	name    string
	data    string
	symlink bool
}

func makeZip(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.symlink {
			h.SetMode(os.ModeSymlink | 0o777)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(e.data))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFromZipRejectsUnsafePackages(t *testing.T) {
	cases := map[string][]byte{
		"traversal": makeZip(t, entry{name: "../evil", data: "x"}),
		"absolute":  makeZip(t, entry{name: "/etc/passwd", data: "x"}),
		"backslash": makeZip(t, entry{name: `a\..\..\x`, data: "x"}),
		"symlink":   makeZip(t, entry{name: "link", data: "/etc/passwd", symlink: true}),
		"empty":     makeZip(t),
		"not a zip": []byte("hello"),
		"zip bomb":  makeZip(t, entry{name: "big", data: strings.Repeat("0", MaxUncompressedBytes+1)}),
		"too large": bytes.Repeat([]byte{1}, MaxPackageBytes+1),
		"duplicate": makeZip(t, entry{name: "a", data: "1"}, entry{name: "./a", data: "2"}),
	}
	for name, b := range cases {
		if _, err := FromZip(b); !errors.Is(err, ErrInvalidPackage) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestFilesZipIsDeterministic(t *testing.T) {
	a, err := FromZip(makeZip(t, entry{name: "skill/SKILL.md", data: "# s"}, entry{name: "skill/run.sh", data: "echo"}))
	if err != nil {
		t.Fatal(err)
	}
	a = a.StripWrapper("SKILL.md")
	if !a.Has("SKILL.md") || !a.Has("run.sh") {
		t.Fatalf("wrapper directory must be stripped: %v", a)
	}
	b, err := FromZip(makeZip(t, entry{name: "run.sh", data: "echo"}, entry{name: "SKILL.md", data: "# s"}))
	if err != nil {
		t.Fatal(err)
	}
	za, sa, err := a.Zip()
	if err != nil {
		t.Fatal(err)
	}
	_, sb, _ := b.Zip()
	if sa != sb || len(sa) != 64 {
		t.Fatalf("same content must have the same sha: %s vs %s", sa, sb)
	}
	round, err := FromZip(za)
	if err != nil || string(round["SKILL.md"].Data) != "# s" {
		t.Fatalf("round trip: %v", err)
	}
	if _, err := a.Sub("../x"); err == nil {
		t.Fatal("sub must reject traversal")
	}
}

func claudePlugin() Files {
	return Files{
		".claude-plugin/plugin.json": {Data: []byte(`{"name":"sec","version":"1.0.0","description":"d",
			"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"sh ${CLAUDE_PLUGIN_ROOT}/check.sh $AUDIT_TOKEN"}]}]}}`)},
		"commands/review.md":     {Data: []byte("x")},
		"commands/git/commit.md": {Data: []byte("x")},
		"agents/auditor.md":      {Data: []byte("x")},
		"skills/threat/SKILL.md": {Data: []byte("x")},
		"skills/README.md":       {Data: []byte("x")},
		".mcp.json": {Data: []byte(`{"mcpServers":{
			"scanner":{"type":"http","url":"https://Scanner.Example.com/mcp","headers":{"Authorization":"Bearer ${SCANNER_TOKEN}"}},
			"local":{"command":"npx","args":["-y","@acme/mcp@1.2.3"],"env":{"ACME_KEY":"${ACME_KEY}","EMPTY":""}}}}`)},
	}
}

func TestParseClaudePlugin(t *testing.T) {
	m, err := ParsePlugin(claudePlugin(), "claude-code")
	if err != nil {
		t.Fatal(err)
	}
	want := Manifest{Name: "sec", Version: "1.0.0", Description: "d"}
	if m.Name != want.Name || m.Version != want.Version ||
		!slices.Equal(m.Commands, []string{"git/commit", "review"}) || !slices.Equal(m.Agents, []string{"auditor"}) ||
		!slices.Equal(m.Skills, []string{"threat"}) || len(m.Hooks) != 1 || m.Hooks[0].Event != "PreToolUse" ||
		len(m.MCPServers) != 2 || m.MCPServers[0].Name != "local" || m.MCPServers[0].Command != "npx -y @acme/mcp@1.2.3" ||
		m.MCPServers[1].Type != "http" {
		t.Fatalf("manifest: %+v", m)
	}
	if !slices.Equal(m.Env, []string{"ACME_KEY", "AUDIT_TOKEN", "EMPTY", "SCANNER_TOKEN"}) || !slices.Equal(m.Domains, []string{"scanner.example.com"}) {
		t.Fatalf("env %v domains %v", m.Env, m.Domains)
	}
	if _, err := ParsePlugin(claudePlugin(), "codex"); !errors.Is(err, ErrInvalidPackage) {
		t.Fatalf("a Claude plugin is not a Codex plugin: %v", err)
	}
}

func TestParseCodexPluginWithManifestPaths(t *testing.T) {
	fs := Files{
		".codex-plugin/plugin.json":  {Data: []byte(`{"name":"cf","version":"0.1.2","skills":"./my-skills/","mcpServers":"./servers.json","apps":"./.app.json"}`)},
		"my-skills/workers/SKILL.md": {Data: []byte("x")},
		"skills/ignored/SKILL.md":    {Data: []byte("x")},
		"servers.json":               {Data: []byte(`{"mcpServers":{"api":{"type":"http","url":"https://mcp.cloudflare.com/mcp"}}}`)},
		".app.json":                  {Data: []byte(`{"apps":{"slack":{"id":"x"}}}`)},
		"hooks/hooks.json":           {Data: []byte(`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"./start.sh"}]}]}}`)},
	}
	m, err := ParsePlugin(fs, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.Skills, []string{"workers"}) || len(m.MCPServers) != 1 || !slices.Equal(m.Apps, []string{"slack"}) ||
		len(m.Hooks) != 1 || !slices.Equal(m.Domains, []string{"mcp.cloudflare.com"}) {
		t.Fatalf("manifest: %+v", m)
	}
	if _, err := ParsePlugin(Files{".codex-plugin/plugin.json": {Data: []byte(`{}`)}}, "codex"); err == nil {
		t.Fatal("a manifest without name must be rejected")
	}
}

// testRepo 在临时目录中创建 Git 仓库：main 分支两个提交，标签 v1 指向第一个提交，带插件市场清单。
func testRepo(t *testing.T) (dir, first, second string) {
	t.Helper()
	dir = t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, _ := repo.Worktree()
	write := func(name, data string) {
		p := filepath.Join(dir, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o750)
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(name); err != nil {
			t.Fatal(err)
		}
	}
	sig := &object.Signature{Name: "t", Email: "t@example.com", When: time.Unix(1700000000, 0)}
	write("skills/review/SKILL.md", "v1")
	write(".claude-plugin/marketplace.json", `{"name":"m","plugins":[{"name":"sec","source":"./plugins/sec"},{"name":"far","source":{"source":"github","repo":"o/r"}}]}`)
	write("plugins/sec/.claude-plugin/plugin.json", `{"name":"sec"}`)
	h1, err := wt.Commit("one", &git.CommitOptions{Author: sig})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateTag("v1", h1, nil); err != nil {
		t.Fatal(err)
	}
	write("skills/review/SKILL.md", "v2")
	h2, err := wt.Commit("two", &git.CommitOptions{Author: sig})
	if err != nil {
		t.Fatal(err)
	}
	return dir, h1.String(), h2.String()
}

func TestFetchFromGit(t *testing.T) {
	dir, first, second := testRepo(t)
	f := &Fetcher{allowLocal: true}
	ctx := context.Background()
	url := "file://" + dir
	check := func(src GitSource, wantCommit, wantContent string) {
		t.Helper()
		fs, commit, err := f.Fetch(ctx, src, "claude-code")
		if err != nil {
			t.Fatalf("%+v: %v", src, err)
		}
		if commit != wantCommit || string(fs["SKILL.md"].Data) != wantContent {
			t.Fatalf("%+v: commit %s content %q", src, commit, fs["SKILL.md"].Data)
		}
	}
	check(GitSource{URL: url, Path: "skills/review"}, second, "v2")
	check(GitSource{URL: url, Ref: "v1", Path: "skills/review"}, first, "v1")
	check(GitSource{URL: url, Ref: "master", Path: "skills/review"}, second, "v2")
	check(GitSource{URL: url, Commit: first, Path: "skills/review"}, first, "v1")

	fs, _, err := f.Fetch(ctx, GitSource{URL: url, Plugin: "sec"}, "claude-code")
	if err != nil || !fs.Has(".claude-plugin/plugin.json") {
		t.Fatalf("marketplace plugin: %v %v", fs, err)
	}
	if _, _, err := f.Fetch(ctx, GitSource{URL: url, Plugin: "missing"}, "claude-code"); !errors.Is(err, ErrInvalidPackage) {
		t.Fatalf("missing plugin: %v", err)
	}
	if _, _, err := f.Fetch(ctx, GitSource{URL: url, Ref: "no-such-branch"}, "claude-code"); !errors.Is(err, ErrInvalidPackage) {
		t.Fatalf("missing ref: %v", err)
	}
	if _, _, err := f.Fetch(ctx, GitSource{URL: url, Path: "nope"}, "claude-code"); !errors.Is(err, ErrInvalidPackage) {
		t.Fatalf("missing path: %v", err)
	}
	if _, _, err := f.Fetch(ctx, GitSource{URL: url, Commit: "abc"}, "claude-code"); !errors.Is(err, ErrInvalidPackage) {
		t.Fatalf("bad commit: %v", err)
	}
}

func TestGitURLAndAddressChecks(t *testing.T) {
	for _, u := range []string{
		"http://example.com/r.git", "https://user:pw@example.com/r.git", "file:///tmp/r",
		"https://127.0.0.1/r.git", "https://169.254.169.254/r.git", "https://[::1]/r.git", "https://10.0.0.1/r.git", "ssh://git@example.com/r",
	} {
		if _, err := ValidateGitURL(u); err == nil {
			t.Errorf("%s must be rejected", u)
		}
	}
	if _, err := ValidateGitURL("https://github.com/o/r.git"); err != nil {
		t.Fatal(err)
	}
	// 连接时的地址检查（覆盖 DNS 解析到内网的情况）。
	dial := publicDialer()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, addr := range []string{"127.0.0.1:443", "10.1.2.3:443", "169.254.169.254:80", "[::1]:443"} {
		if _, err := dial(ctx, "tcp", addr); err == nil || !errors.Is(err, ErrFetch) {
			t.Errorf("%s must be refused before connecting: %v", addr, err)
		}
	}
}

func TestGitCloneFilesystemQuota(t *testing.T) {
	fs := newQuotaFilesystem(osfs.New(t.TempDir()), 3)
	storage := filesystem.NewStorage(fs, cache.NewObjectLRUDefault())
	writer, err := storage.PackfileWriter()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("PACK")); !errors.Is(err, ErrFetch) {
		t.Fatalf("packfile write beyond clone quota: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close rejected packfile: %v", err)
	}
}

func TestGitCloneFilesystemQuotaIsSharedWithChroot(t *testing.T) {
	fs := newQuotaFilesystem(osfs.New(t.TempDir()), 3)
	if err := fs.MkdirAll("nested", 0o755); err != nil {
		t.Fatal(err)
	}
	rootFile, err := fs.Create("root")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rootFile.Write([]byte("12")); err != nil {
		t.Fatal(err)
	}
	if err := rootFile.Close(); err != nil {
		t.Fatal(err)
	}
	child, err := fs.Chroot("nested")
	if err != nil {
		t.Fatal(err)
	}
	childFile, err := child.TempFile("", "pack-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = childFile.Close() }()
	if _, err := childFile.Write([]byte("34")); !errors.Is(err, ErrFetch) {
		t.Fatalf("chroot write bypassed shared clone quota: %v", err)
	}
}
