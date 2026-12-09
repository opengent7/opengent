package capability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/osfs"
	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/filesystem"

	"github.com/opengent7/opengent/server/internal/egress"
)

type GitSource struct {
	URL, Ref, Commit, Path, Plugin, SkillID string
	Token                                   string
}

var ErrFetch = errors.New("git fetch failed")

// 仅允许 HTTPS 并在建连时校验解析 IP（拒绝私网/回环/元数据），防 SSRF 与 DNS 重绑定。
type Fetcher struct {
	Timeout    time.Duration
	allowLocal bool
}

var installClient sync.Once

const maxGitCloneBytes = 4 * MaxUncompressedBytes

type quotaFilesystem struct {
	billy.Filesystem
	quota *filesystemQuota
}

type filesystemQuota struct {
	mu        sync.Mutex
	limit     int64
	remaining int64
}

func newQuotaFilesystem(fs billy.Filesystem, limit int64) *quotaFilesystem {
	return &quotaFilesystem{Filesystem: fs, quota: &filesystemQuota{limit: limit, remaining: limit}}
}

func (f *quotaFilesystem) Create(name string) (billy.File, error) {
	file, err := f.Filesystem.Create(name)
	return f.wrap(file, err)
}

func (f *quotaFilesystem) OpenFile(name string, flag int, perm os.FileMode) (billy.File, error) {
	file, err := f.Filesystem.OpenFile(name, flag, perm)
	return f.wrap(file, err)
}

func (f *quotaFilesystem) TempFile(dir, prefix string) (billy.File, error) {
	file, err := f.Filesystem.TempFile(dir, prefix)
	return f.wrap(file, err)
}

// 子目录与原文件系统共享配额，防止 Chroot 重置容量限制。
func (f *quotaFilesystem) Chroot(path string) (billy.Filesystem, error) {
	fs, err := f.Filesystem.Chroot(path)
	if err != nil {
		return nil, err
	}
	if fs == nil {
		return nil, fmt.Errorf("%w: filesystem returned a nil chroot", ErrFetch)
	}
	return &quotaFilesystem{Filesystem: fs, quota: f.quota}, nil
}

func (f *quotaFilesystem) wrap(file billy.File, err error) (billy.File, error) {
	if err != nil {
		if file != nil {
			_ = file.Close()
		}
		return nil, err
	}
	if file == nil {
		return nil, fmt.Errorf("%w: filesystem returned a nil file", ErrFetch)
	}
	return &quotaFile{File: file, quota: f.quota}, nil
}

type quotaFile struct {
	billy.File
	quota *filesystemQuota
}

func (f *quotaFile) Write(p []byte) (int, error) {
	f.quota.mu.Lock()
	defer f.quota.mu.Unlock()
	if int64(len(p)) > f.quota.remaining {
		return 0, fmt.Errorf("%w: repository exceeds %d bytes", ErrFetch, f.quota.limit)
	}
	n, err := f.File.Write(p)
	f.quota.remaining -= int64(n)
	return n, err
}

func publicDialer() func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 15 * time.Second}
	d.Control = func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return fmt.Errorf("%w: bad address %s", ErrFetch, address)
		}
		if a := ap.Addr().Unmap(); egress.IsMetadata(a) || egress.IsPrivate(a) || !a.IsGlobalUnicast() {
			return fmt.Errorf("%w: %s is not a public address", ErrFetch, a)
		}
		return nil
	}
	return d.DialContext
}

// NewPublicHTTPClient returns an HTTPS-only HTTP client bound to publicDialer
// with proxy disabled and cross-host redirects rejected (SSRF-safe for outbound registry/catalog calls).
func NewPublicHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = publicDialer()
	tr.Proxy = nil
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || len(via) > 3 {
				return fmt.Errorf("%w: redirect to %s is not allowed", ErrFetch, req.URL.Redacted())
			}
			if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
				return fmt.Errorf("%w: cross-host redirect to %s is not allowed", ErrFetch, req.URL.Host)
			}
			return nil
		},
	}
}

// 覆写 go-git 全局 https 传输（进程内仅本包使用 go-git）。
func installHTTPS() {
	installClient.Do(func() {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.DialContext = publicDialer()
		tr.Proxy = nil
		c := &http.Client{Transport: tr, Timeout: 2 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || len(via) > 5 {
				return fmt.Errorf("%w: redirect to %s is not allowed", ErrFetch, req.URL.Redacted())
			}
			if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
				req.Header.Del("Authorization")
			}
			return nil
		}}
		client.InstallProtocol("https", githttp.NewClient(c))
	})
}

func ValidateGitURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, invalid("git url must be an https URL without credentials, query or fragment")
	}
	if a, err := netip.ParseAddr(strings.Trim(u.Hostname(), "[]")); err == nil {
		if egress.IsMetadata(a) || egress.IsPrivate(a) || !a.IsGlobalUnicast() {
			return nil, invalid("git url must not point to a private address")
		}
	}
	return u, nil
}

func (f *Fetcher) Fetch(ctx context.Context, src GitSource, agent string) (Files, string, error) {
	return f.fetch(ctx, src, agent, 0)
}

// Probe clones the repository once (shallow when no fixed commit requires full history)
// and discovers all SKILL.md candidates under src.Path (or filtered by src.SkillID).
func (f *Fetcher) Probe(ctx context.Context, src GitSource) ([]SkillCandidate, string, bool, error) {
	if !f.allowLocal {
		if _, err := ValidateGitURL(src.URL); err != nil {
			return nil, "", false, err
		}
		installHTTPS()
	}
	if src.Commit != "" && !isHexSHA(src.Commit) {
		return nil, "", false, invalid("commit must be a 40-character hexadecimal SHA")
	}
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tree, commit, cleanup, err := f.clone(ctx, src)
	if err != nil {
		return nil, "", false, err
	}
	defer cleanup()
	baseDir := strings.Trim(strings.TrimPrefix(src.Path, "./"), "/")
	if baseDir != "" {
		if _, err := cleanPath(baseDir); err != nil {
			return nil, "", false, err
		}
	}
	candidates, truncated, err := discoverSkillsInTree(tree, baseDir, src.SkillID)
	if err != nil {
		return nil, "", false, err
	}
	return candidates, commit, truncated, nil
}

// FetchedPath holds either the extracted files for one requested path or a per-path extraction error.
type FetchedPath struct {
	Files Files
	Err   error
}

// FetchMulti clones the repository once at src (typically pinned to a commit from Probe)
// and extracts the file sets for each requested directory path. Per-path extraction failures
// are recorded in the returned map instead of aborting healthy sibling paths.
func (f *Fetcher) FetchMulti(ctx context.Context, src GitSource, paths []string) (map[string]FetchedPath, string, error) {
	if !f.allowLocal {
		if _, err := ValidateGitURL(src.URL); err != nil {
			return nil, "", err
		}
		installHTTPS()
	}
	if src.Commit != "" && !isHexSHA(src.Commit) {
		return nil, "", invalid("commit must be a 40-character hexadecimal SHA")
	}
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tree, commit, cleanup, err := f.clone(ctx, src)
	if err != nil {
		return nil, "", err
	}
	defer cleanup()
	out := make(map[string]FetchedPath, len(paths))
	for _, rawPath := range paths {
		dir := strings.Trim(strings.TrimPrefix(rawPath, "./"), "/")
		if _, seen := out[dir]; seen {
			continue
		}
		files, err := treeFiles(tree, dir)
		if err != nil {
			out[dir] = FetchedPath{Err: err}
			continue
		}
		out[dir] = FetchedPath{Files: files}
	}
	return out, commit, nil
}

func (f *Fetcher) fetch(ctx context.Context, src GitSource, agent string, hops int) (Files, string, error) {
	if !f.allowLocal {
		if _, err := ValidateGitURL(src.URL); err != nil {
			return nil, "", err
		}
		installHTTPS()
	}
	if src.Commit != "" && !isHexSHA(src.Commit) {
		return nil, "", invalid("commit must be a 40-character hexadecimal SHA")
	}
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tree, commit, cleanup, err := f.clone(ctx, src)
	if err != nil {
		return nil, "", err
	}
	defer cleanup()
	dir := strings.Trim(strings.TrimPrefix(src.Path, "./"), "/")
	if src.Plugin != "" {
		if src.Path != "" || src.SkillID != "" {
			return nil, "", invalid("path, plugin and skill are mutually exclusive")
		}
		next, sub, err := marketplaceEntry(tree, agent, src.Plugin)
		if err != nil {
			return nil, "", err
		}
		if next != nil {
			if hops > 0 {
				return nil, "", invalid("plugin %q points to another marketplace entry", src.Plugin)
			}
			next.Token = "" // 令牌只用于登记时指定的仓库
			return f.fetch(ctx, *next, agent, hops+1)
		}
		dir = sub
	} else if src.SkillID != "" {
		if src.Path != "" {
			return nil, "", invalid("path and skill are mutually exclusive")
		}
		foundDir, err := findSkillDir(tree, src.SkillID)
		if err != nil {
			return nil, "", err
		}
		dir = foundDir
	}
	files, err := treeFiles(tree, dir)
	return files, commit, err
}

func (f *Fetcher) clone(ctx context.Context, src GitSource) (*object.Tree, string, func(), error) {
	tmp, err := os.MkdirTemp("", "opengent-git-*")
	if err != nil {
		return nil, "", nil, fetchErr(err)
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	newStorage := func() *filesystem.Storage {
		repoDir := filepath.Join(tmp, "repo")
		_ = os.RemoveAll(repoDir)
		fs := newQuotaFilesystem(osfs.New(repoDir), maxGitCloneBytes)
		return filesystem.NewStorage(fs, cache.NewObjectLRUDefault())
	}
	opts := &git.CloneOptions{URL: src.URL, NoCheckout: true, Tags: git.NoTags}
	if src.Token != "" {
		opts.Auth = &githttp.BasicAuth{Username: "git", Password: src.Token}
	}
	cloneShallow := func(ref string) (*git.Repository, error) {
		shallow := &git.CloneOptions{
			URL:          src.URL,
			NoCheckout:   true,
			Tags:         git.NoTags,
			Depth:        1,
			SingleBranch: true,
			Auth:         opts.Auth,
		}
		if ref == "" {
			return git.CloneContext(ctx, newStorage(), nil, shallow)
		}
		var repo *git.Repository
		var err error
		for _, r := range []plumbing.ReferenceName{plumbing.NewBranchReferenceName(ref), plumbing.NewTagReferenceName(ref)} {
			shallow.ReferenceName = r
			repo, err = git.CloneContext(ctx, newStorage(), nil, shallow)
			if !errors.Is(err, plumbing.ErrReferenceNotFound) && !isNoMatchingRef(err) {
				break
			}
		}
		return repo, err
	}
	headCommitHash := func(r *git.Repository) (plumbing.Hash, error) {
		head, err := r.Head()
		if err != nil {
			return plumbing.ZeroHash, err
		}
		h := head.Hash()
		if obj, err := r.TagObject(h); err == nil {
			if c, err := obj.Commit(); err == nil {
				h = c.Hash
			}
		}
		return h, nil
	}

	var repo *git.Repository
	switch {
	case src.Commit != "":
		// 先尝试浅克隆（命中 probe 刚解析的 HEAD 时秒级完成且无需全历史）；若远端分支已前移再共享同一 ctx 回退全量拉取。
		if r, serr := cloneShallow(src.Ref); serr == nil {
			if h, herr := headCommitHash(r); herr == nil && h.String() == src.Commit {
				repo = r
			}
		}
		if repo == nil {
			// 远端不一定支持按 SHA 直接拉取，固定提交回退为拉取全部分支与标签。
			opts.Tags = git.AllTags
			repo, err = git.CloneContext(ctx, newStorage(), nil, opts)
		}
	case src.Ref != "":
		repo, err = cloneShallow(src.Ref)
	default:
		repo, err = cloneShallow("")
	}
	if err != nil {
		cleanup()
		return nil, "", nil, fetchErr(err)
	}
	var hash plumbing.Hash
	if src.Commit != "" {
		hash = plumbing.NewHash(src.Commit)
	} else {
		hash, err = headCommitHash(repo)
		if err != nil {
			cleanup()
			return nil, "", nil, fetchErr(err)
		}
	}
	c, err := repo.CommitObject(hash)
	if err != nil {
		cleanup()
		return nil, "", nil, invalid("commit %s was not found in the repository", hash)
	}
	tree, err := c.Tree()
	if err != nil {
		cleanup()
		return nil, "", nil, fetchErr(err)
	}
	return tree, hash.String(), cleanup, nil
}

func isNoMatchingRef(err error) bool {
	return err != nil && strings.Contains(err.Error(), "couldn't find remote ref")
}

func fetchErr(err error) error {
	switch {
	case errors.Is(err, transport.ErrAuthenticationRequired), errors.Is(err, transport.ErrAuthorizationFailed):
		return fmt.Errorf("%w: authentication failed", ErrFetch)
	case errors.Is(err, transport.ErrRepositoryNotFound):
		return fmt.Errorf("%w: repository not found", ErrFetch)
	case errors.Is(err, plumbing.ErrReferenceNotFound), isNoMatchingRef(err):
		return invalid("the branch or tag was not found")
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: timed out", ErrFetch)
	}
	return fmt.Errorf("%w: %v", ErrFetch, err)
}

func isHexSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func treeFiles(tree *object.Tree, dir string) (Files, error) {
	if dir != "" {
		if _, err := cleanPath(dir); err != nil {
			return nil, err
		}
	}
	out := Files{}
	var total int64
	err := tree.Files().ForEach(func(f *object.File) error {
		rel := f.Name
		if dir != "" {
			var ok bool
			if rel, ok = strings.CutPrefix(f.Name, dir+"/"); !ok {
				return nil
			}
		}
		switch f.Mode {
		case filemode.Regular, filemode.Executable, filemode.Deprecated:
		default:
			return invalid("%q is not a regular file (symbolic links and submodules are not allowed)", f.Name)
		}
		if len(out) >= MaxFiles {
			return invalid("more than %d files", MaxFiles)
		}
		total += f.Size
		if total > MaxUncompressedBytes {
			return invalid("package is larger than %d bytes uncompressed", MaxUncompressedBytes)
		}
		r, err := f.Reader()
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(r, f.Size+1))
		_ = r.Close()
		if err != nil {
			return err
		}
		out[rel] = File{Data: data, Exec: f.Mode == filemode.Executable}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, invalid("directory %q is empty or missing in the repository", dir)
	}
	return out, nil
}

// 指向外部仓库时最多跟随一次。
func marketplaceEntry(tree *object.Tree, agent, name string) (*GitSource, string, error) {
	candidates := []string{".claude-plugin/marketplace.json", ".agents/plugins/marketplace.json"}
	if agent == "codex" {
		candidates[0], candidates[1] = candidates[1], candidates[0]
	}
	for _, p := range candidates {
		f, err := tree.File(p)
		if err != nil {
			continue
		}
		content, err := f.Contents()
		if err != nil {
			return nil, "", err
		}
		var doc struct {
			Plugins []struct {
				Name   string          `json:"name"`
				Source json.RawMessage `json:"source"`
			} `json:"plugins"`
		}
		if json.Unmarshal([]byte(content), &doc) != nil {
			return nil, "", invalid("%s is not valid JSON", p)
		}
		for _, e := range doc.Plugins {
			if e.Name == name {
				return resolveSource(e.Source)
			}
		}
		return nil, "", invalid("plugin %q is not listed in %s", name, p)
	}
	return nil, "", invalid("the repository has no plugin marketplace (.claude-plugin/marketplace.json or .agents/plugins/marketplace.json)")
}

func resolveSource(raw json.RawMessage) (*GitSource, string, error) {
	var local string
	if json.Unmarshal(raw, &local) == nil {
		return nil, strings.Trim(strings.TrimPrefix(local, "./"), "/"), nil
	}
	var s struct {
		Source string `json:"source"`
		Path   string `json:"path"`
		URL    string `json:"url"`
		Repo   string `json:"repo"`
		Ref    string `json:"ref"`
		SHA    string `json:"sha"`
	}
	if json.Unmarshal(raw, &s) != nil {
		return nil, "", invalid("unsupported plugin source")
	}
	switch s.Source {
	case "local", "":
		return nil, strings.Trim(strings.TrimPrefix(s.Path, "./"), "/"), nil
	case "git-subdir", "url", "git":
		return &GitSource{URL: s.URL, Ref: s.Ref, Commit: s.SHA, Path: s.Path}, "", nil
	case "github":
		if s.Repo == "" || strings.Count(s.Repo, "/") != 1 {
			return nil, "", invalid("unsupported github plugin source")
		}
		return &GitSource{URL: "https://github.com/" + s.Repo + ".git", Ref: s.Ref, Commit: s.SHA, Path: path.Clean("/" + s.Path)[1:]}, "", nil
	}
	return nil, "", invalid("unsupported plugin source %q", s.Source)
}

const maxSkillDiscoveryDepth = 6

// discoverSkillsInTree lists SKILL.md candidates in a git tree, reading at most 64 KiB of each SKILL.md.
func discoverSkillsInTree(tree *object.Tree, baseDir, skillID string) ([]SkillCandidate, bool, error) {
	want := strings.TrimSpace(skillID)
	rawDirs := []string{}
	byDir := map[string][]byte{}
	err := tree.Files().ForEach(func(f *object.File) error {
		if path.Base(f.Name) != "SKILL.md" {
			return nil
		}
		switch f.Mode {
		case filemode.Regular, filemode.Executable, filemode.Deprecated:
		default:
			return nil
		}
		dir := path.Dir(f.Name)
		if dir == "." {
			dir = ""
		}
		rel := dir
		if baseDir != "" {
			if dir == baseDir {
				rel = ""
			} else if cut, ok := strings.CutPrefix(dir, baseDir+"/"); ok {
				rel = cut
			} else {
				return nil
			}
		}
		if skipSkillRelDir(rel) {
			return nil
		}
		r, rerr := f.Reader()
		if rerr != nil {
			return nil
		}
		data, rerr := io.ReadAll(io.LimitReader(r, maxFrontmatterReadBytes))
		_ = r.Close()
		if rerr != nil {
			return nil
		}
		rawDirs = append(rawDirs, dir)
		byDir[dir] = data
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	filtered := filterSkillDirs(rawDirs)
	if want != "" {
		var fmMatch, dirMatch []string
		for _, dir := range filtered {
			fm := ParseSkillFrontmatter(byDir[dir])
			if fm.Name != "" && strings.EqualFold(fm.Name, want) {
				fmMatch = append(fmMatch, dir)
			} else if dir != "" && strings.EqualFold(path.Base(dir), want) {
				dirMatch = append(dirMatch, dir)
			}
		}
		if len(fmMatch) > 0 {
			filtered = fmMatch
		} else {
			filtered = dirMatch
		}
	}
	truncated := len(filtered) > MaxDiscoveredSkills
	if truncated {
		filtered = filtered[:MaxDiscoveredSkills]
	}
	out := make([]SkillCandidate, 0, len(filtered))
	for _, dir := range filtered {
		out = append(out, buildSkillCandidate(dir, byDir[dir]))
	}
	return out, truncated, nil
}

// findSkillDir discovers a SKILL.md matching skillID up to depth 6 (skipping .git and node_modules),
// matching Magpie's skill discovery semantics: frontmatter name takes priority over parent directory name.
func findSkillDir(tree *object.Tree, skillID string) (string, error) {
	want := strings.TrimSpace(skillID)
	if want == "" {
		return "", invalid("skill identifier is required")
	}
	var frontmatterMatches []string
	var dirMatches []string
	err := tree.Files().ForEach(func(f *object.File) error {
		if path.Base(f.Name) != "SKILL.md" {
			return nil
		}
		depth := strings.Count(f.Name, "/")
		if depth > maxSkillDiscoveryDepth {
			return nil
		}
		for _, seg := range strings.Split(f.Name, "/") {
			if seg == ".git" || seg == "node_modules" {
				return nil
			}
		}
		dir := path.Dir(f.Name)
		if dir == "." {
			dir = ""
		}
		r, rerr := f.Reader()
		if rerr != nil {
			return nil
		}
		data, rerr := io.ReadAll(io.LimitReader(r, maxFrontmatterReadBytes))
		_ = r.Close()
		if rerr != nil {
			return nil
		}
		if fmName := ParseSkillFrontmatter(data).Name; fmName != "" && strings.EqualFold(fmName, want) {
			frontmatterMatches = append(frontmatterMatches, dir)
			return nil
		}
		if dir != "" && strings.EqualFold(path.Base(dir), want) {
			dirMatches = append(dirMatches, dir)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(frontmatterMatches) > 0 {
		slices.Sort(frontmatterMatches)
		return frontmatterMatches[0], nil
	}
	if len(dirMatches) > 0 {
		slices.Sort(dirMatches)
		return dirMatches[0], nil
	}
	return "", invalid("skill %q was not found in the repository", want)
}
