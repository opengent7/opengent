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

// GitSource 是包的 Git 来源。Ref 为分支或标签，Commit 固定提交（40 位十六进制）；Path 为仓库内子目录；
// Plugin 从仓库的插件市场清单中按名称选择插件（与 Path 二选一）；Token 是私有仓库的访问令牌。
type GitSource struct {
	URL, Ref, Commit, Path, Plugin string
	Token                          string
}

// ErrFetch 表示拉取失败（网络、认证、引用不存在等；对外为 UNAVAILABLE 或 INVALID_ARGUMENT）。
var ErrFetch = errors.New("git fetch failed")

// Fetcher 从 Git 仓库拉取包内容。只允许 HTTPS，并且连接时校验解析出的地址：内网、回环、链路本地与云元数据地址一律拒绝
// （控制面代租户访问外部地址，防止 SSRF 与 DNS 重绑定）。
type Fetcher struct {
	// Timeout 是一次拉取的总时长，默认 2 分钟。
	Timeout time.Duration
	// allowLocal 只供测试使用：允许 file:// 与内网地址。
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

// Create 将新建文件的写入计入整个仓库共享的字节配额。
func (f *quotaFilesystem) Create(name string) (billy.File, error) {
	file, err := f.Filesystem.Create(name)
	return f.wrap(file, err)
}

// OpenFile 将打开文件的后续写入计入仓库配额，包含对已有文件的覆盖。
func (f *quotaFilesystem) OpenFile(name string, flag int, perm os.FileMode) (billy.File, error) {
	file, err := f.Filesystem.OpenFile(name, flag, perm)
	return f.wrap(file, err)
}

// TempFile 让 Git 的临时文件与持久对象共用仓库写入配额。
func (f *quotaFilesystem) TempFile(dir, prefix string) (billy.File, error) {
	file, err := f.Filesystem.TempFile(dir, prefix)
	return f.wrap(file, err)
}

// Chroot 保持子目录与原文件系统共享配额，防止通过切换根目录重置限制。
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

// Write 在写入前检查剩余配额，并按底层实际写入的字节扣减。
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

// publicDialer 只连接公网地址（在建立连接时检查，覆盖 DNS 重绑定）。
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

// installHTTPS 让 go-git 的 https 传输使用只连公网地址的 HTTP 客户端（进程内只有本包使用 go-git）。
func installHTTPS() {
	installClient.Do(func() {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.DialContext = publicDialer()
		tr.Proxy = nil
		c := &http.Client{Transport: tr, Timeout: 2 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || len(via) > 5 {
				return fmt.Errorf("%w: redirect to %s is not allowed", ErrFetch, req.URL.Redacted())
			}
			return nil
		}}
		client.InstallProtocol("https", githttp.NewClient(c))
	})
}

// ValidateGitURL 校验仓库地址：只允许 HTTPS，不能带凭据，主机不能是 IP 字面量的内网地址。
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

// Fetch 拉取仓库并返回选中目录的文件与实际的提交。agent 用于按插件市场清单选择插件（Plugin 非空时）。
func (f *Fetcher) Fetch(ctx context.Context, src GitSource, agent string) (Files, string, error) {
	return f.fetch(ctx, src, agent, 0)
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
		if src.Path != "" {
			return nil, "", invalid("path and plugin are mutually exclusive")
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
	var repo *git.Repository
	switch {
	case src.Commit != "":
		// 固定提交：拉取全部分支后读取该提交（远端不一定允许按 SHA 拉取）。
		opts.Tags = git.AllTags
		repo, err = git.CloneContext(ctx, newStorage(), nil, opts)
	case src.Ref != "":
		opts.Depth, opts.SingleBranch = 1, true
		for _, ref := range []plumbing.ReferenceName{plumbing.NewBranchReferenceName(src.Ref), plumbing.NewTagReferenceName(src.Ref)} {
			opts.ReferenceName = ref
			repo, err = git.CloneContext(ctx, newStorage(), nil, opts)
			if !errors.Is(err, plumbing.ErrReferenceNotFound) && !isNoMatchingRef(err) {
				break
			}
		}
	default:
		opts.Depth, opts.SingleBranch = 1, true
		repo, err = git.CloneContext(ctx, newStorage(), nil, opts)
	}
	if err != nil {
		cleanup()
		return nil, "", nil, fetchErr(err)
	}
	var hash plumbing.Hash
	if src.Commit != "" {
		hash = plumbing.NewHash(src.Commit)
	} else {
		head, err := repo.Head()
		if err != nil {
			cleanup()
			return nil, "", nil, fetchErr(err)
		}
		hash = head.Hash()
		if obj, err := repo.TagObject(hash); err == nil { // 带注释的标签
			if c, err := obj.Commit(); err == nil {
				hash = c.Hash
			}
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

// treeFiles 读取树中 dir 下的普通文件（受包大小上限约束）。目录内的符号链接与子模块拒绝。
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

// marketplaceEntry 在仓库的插件市场清单中查找插件：本仓库内的路径返回子目录；指向其他仓库（git-subdir / github / url）
// 时返回新的来源（只跟随一次）。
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
