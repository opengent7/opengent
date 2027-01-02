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
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"github.com/go-git/go-git/v5/storage/memory"

	"github.com/opengent7/opengent/server/internal/egress"
)

type GitSource struct {
	URL, Ref, Commit, Path, Plugin, SkillID string
	Token                                   string
}

var ErrFetch = errors.New("git fetch failed")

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

func (f *Fetcher) prepareClone(ctx context.Context, src GitSource) (context.Context, *object.Tree, string, func(), error) {
	if !f.allowLocal {
		if _, err := ValidateGitURL(src.URL); err != nil {
			return ctx, nil, "", nil, err
		}
		installHTTPS()
	}
	if src.Commit != "" && !isHexSHA(src.Commit) {
		return ctx, nil, "", nil, invalid("commit must be a 40-character hexadecimal SHA")
	}
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	tree, commit, cleanup, err := f.clone(ctx, src)
	if err != nil {
		cancel()
		return ctx, nil, "", nil, err
	}
	return ctx, tree, commit, func() {
		cleanup()
		cancel()
	}, nil
}

func (f *Fetcher) Probe(ctx context.Context, src GitSource) ([]SkillCandidate, string, bool, error) {
	_, tree, commit, cleanup, err := f.prepareClone(ctx, src)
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

type FetchedPath struct {
	Files Files
	Err   error
}

func (f *Fetcher) FetchMulti(ctx context.Context, src GitSource, paths []string) (map[string]FetchedPath, string, error) {
	_, tree, commit, cleanup, err := f.prepareClone(ctx, src)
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
	ctx, tree, commit, cleanup, err := f.prepareClone(ctx, src)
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
			next.Token = ""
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

const ogFetchedRef = plumbing.ReferenceName("refs/heads/og-fetch")

func isSafeShortRef(ref string) bool {
	if ref == "" || ref == "HEAD" || plumbing.IsHash(ref) {
		return false
	}
	if strings.HasPrefix(ref, "+") ||
		strings.HasPrefix(ref, "refs/") ||
		strings.HasPrefix(ref, "heads/") ||
		strings.HasPrefix(ref, "tags/") ||
		strings.HasPrefix(ref, "remotes/") {
		return false
	}
	return !strings.ContainsAny(ref, ":* \t\r\n")
}

func isFatalGitFetchErr(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	return ctx.Err() != nil ||
		errors.Is(err, ErrFetch) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, transport.ErrAuthenticationRequired) ||
		errors.Is(err, transport.ErrAuthorizationFailed) ||
		errors.Is(err, transport.ErrRepositoryNotFound)
}

func findRemoteRefForCommit(refs []*plumbing.Reference, wantCommit, preferRef string) (plumbing.ReferenceName, bool) {
	refByName := make(map[plumbing.ReferenceName]plumbing.Hash, len(refs))
	peeledTagByCommit := make(map[string]plumbing.ReferenceName)
	for _, r := range refs {
		if r.Type() != plumbing.HashReference {
			continue
		}
		name := r.Name()
		nameStr := name.String()
		if base, peeled := strings.CutSuffix(nameStr, "^{}"); peeled {
			if _, exists := peeledTagByCommit[r.Hash().String()]; !exists {
				peeledTagByCommit[r.Hash().String()] = plumbing.ReferenceName(base)
			}
			continue
		}
		refByName[name] = r.Hash()
	}

	if preferRef != "" {
		for _, cand := range []plumbing.ReferenceName{
			plumbing.NewBranchReferenceName(preferRef),
			plumbing.NewTagReferenceName(preferRef),
		} {
			if h, ok := refByName[cand]; ok && h.String() == wantCommit {
				return cand, true
			}
		}
		tagPeeled := plumbing.ReferenceName(plumbing.NewTagReferenceName(preferRef).String() + "^{}")
		for _, r := range refs {
			if r.Name() == tagPeeled && r.Hash().String() == wantCommit {
				return plumbing.NewTagReferenceName(preferRef), true
			}
		}
	}

	if h, ok := refByName[plumbing.HEAD]; ok && h.String() == wantCommit {
		return plumbing.HEAD, true
	}
	for _, r := range refs {
		if r.Type() != plumbing.HashReference {
			continue
		}
		name := r.Name()
		if (name.IsBranch() || name.IsTag()) && !strings.HasSuffix(name.String(), "^{}") && r.Hash().String() == wantCommit {
			return name, true
		}
	}
	if tagRef, ok := peeledTagByCommit[wantCommit]; ok {
		return tagRef, true
	}
	return "", false
}

func resolveRemoteBranchOrTag(refs []*plumbing.Reference, ref string) (plumbing.ReferenceName, bool) {
	branch := plumbing.NewBranchReferenceName(ref)
	tag := plumbing.NewTagReferenceName(ref)
	var hasTag bool
	for _, r := range refs {
		if r.Type() != plumbing.HashReference {
			continue
		}
		switch r.Name() {
		case branch:
			return branch, true
		case tag:
			hasTag = true
		}
	}
	if hasTag {
		return tag, true
	}
	return "", false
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
	listRemoteRefs := func() ([]*plumbing.Reference, error) {
		rem := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{
			Name: "origin",
			URLs: []string{src.URL},
		})
		return rem.ListContext(ctx, &git.ListOptions{
			Auth:          opts.Auth,
			PeelingOption: git.AppendPeeled,
		})
	}
	fetchShallowSpec := func(spec config.RefSpec) (*git.Repository, error) {
		r, ierr := git.Init(newStorage(), nil)
		if ierr != nil {
			return nil, ierr
		}
		rem, rerr := r.CreateRemote(&config.RemoteConfig{
			Name: "origin",
			URLs: []string{src.URL},
		})
		if rerr != nil {
			return nil, rerr
		}
		ferr := rem.FetchContext(ctx, &git.FetchOptions{
			RemoteName: "origin",
			RefSpecs:   []config.RefSpec{spec},
			Depth:      1,
			Tags:       git.NoTags,
			Auth:       opts.Auth,
		})
		if ferr != nil && !errors.Is(ferr, git.NoErrAlreadyUpToDate) {
			return nil, ferr
		}
		return r, nil
	}
	resolveCommitHash := func(r *git.Repository, h plumbing.Hash) plumbing.Hash {
		for range 8 {
			obj, terr := r.TagObject(h)
			if terr != nil {
				break
			}
			if c, cerr := obj.Commit(); cerr == nil {
				return c.Hash
			}
			h = obj.Target
		}
		return h
	}
	headCommitHash := func(r *git.Repository) (plumbing.Hash, error) {
		head, herr := r.Head()
		if herr != nil {
			return plumbing.ZeroHash, herr
		}
		return resolveCommitHash(r, head.Hash()), nil
	}

	var (
		repo        *git.Repository
		fetchedHash plumbing.Hash
	)
	switch {
	case src.Commit != "":
		wantHash := plumbing.NewHash(src.Commit)
		if r, serr := fetchShallowSpec(config.RefSpec(src.Commit + ":" + string(ogFetchedRef))); serr == nil {
			if _, cerr := r.CommitObject(wantHash); cerr == nil {
				repo = r
			}
		} else if isFatalGitFetchErr(ctx, serr) {
			err = serr
		}
		if repo == nil && err == nil {
			refs, lerr := listRemoteRefs()
			if lerr != nil {
				if isFatalGitFetchErr(ctx, lerr) {
					err = lerr
				}
			} else if matchedRef, ok := findRemoteRefForCommit(refs, src.Commit, src.Ref); ok {
				if r, serr := fetchShallowSpec(config.RefSpec(string(matchedRef) + ":" + string(ogFetchedRef))); serr == nil {
					if _, cerr := r.CommitObject(wantHash); cerr == nil {
						repo = r
					}
				} else if isFatalGitFetchErr(ctx, serr) {
					err = serr
				}
			}
		}
		if repo == nil && err == nil {
			opts.Tags = git.AllTags
			repo, err = git.CloneContext(ctx, newStorage(), nil, opts)
		}
	case src.Ref != "":
		if isSafeShortRef(src.Ref) {
			repo, err = fetchShallowSpec(config.RefSpec(src.Ref + ":" + string(ogFetchedRef)))
			if err == nil {
				refObj, rerr := repo.Reference(ogFetchedRef, true)
				if rerr != nil {
					err = rerr
				} else {
					fetchedHash = resolveCommitHash(repo, refObj.Hash())
				}
			}
		} else {
			refs, lerr := listRemoteRefs()
			if lerr != nil {
				err = lerr
			} else if matchedRef, ok := resolveRemoteBranchOrTag(refs, src.Ref); !ok {
				err = plumbing.ErrReferenceNotFound
			} else {
				repo, err = fetchShallowSpec(config.RefSpec(string(matchedRef) + ":" + string(ogFetchedRef)))
				if err == nil {
					refObj, rerr := repo.Reference(ogFetchedRef, true)
					if rerr != nil {
						err = rerr
					} else {
						fetchedHash = resolveCommitHash(repo, refObj.Hash())
					}
				}
			}
		}
	default:
		shallow := &git.CloneOptions{
			URL:          src.URL,
			NoCheckout:   true,
			Tags:         git.NoTags,
			Depth:        1,
			SingleBranch: true,
			Auth:         opts.Auth,
		}
		repo, err = git.CloneContext(ctx, newStorage(), nil, shallow)
	}
	if err != nil {
		cleanup()
		return nil, "", nil, fetchErr(err)
	}
	var hash plumbing.Hash
	switch {
	case src.Commit != "":
		hash = plumbing.NewHash(src.Commit)
	case !fetchedHash.IsZero():
		hash = fetchedHash
	default:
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

const maxTreeDepth = 1024

func treeFiles(tree *object.Tree, dir string) (Files, error) {
	if dir != "" {
		if _, err := cleanPath(dir); err != nil {
			return nil, err
		}
	}
	target := tree
	startDepth := 0
	if dir != "" {
		sub, err := tree.Tree(dir)
		if err != nil {
			if errors.Is(err, object.ErrDirectoryNotFound) || errors.Is(err, object.ErrEntryNotFound) {
				return nil, invalid("directory %q is empty or missing in the repository", dir)
			}
			return nil, err
		}
		target = sub
		startDepth = strings.Count(dir, "/") + 1
	}
	out := Files{}
	var total int64
	var walk func(cur *object.Tree, relPrefix string, depth int) error
	walk = func(cur *object.Tree, relPrefix string, depth int) error {
		if depth > maxTreeDepth {
			return invalid("directory nesting exceeds %d levels", maxTreeDepth)
		}
		for i := range cur.Entries {
			entry := cur.Entries[i]
			if entry.Mode == filemode.Submodule {
				continue
			}
			rel := entry.Name
			if relPrefix != "" {
				rel = relPrefix + "/" + entry.Name
			}
			if _, err := cleanPath(rel); err != nil {
				return err
			}
			if entry.Mode == filemode.Dir {
				sub, err := cur.Tree(entry.Name)
				if err != nil {
					return err
				}
				if err := walk(sub, rel, depth+1); err != nil {
					return err
				}
				continue
			}
			fullName := rel
			if dir != "" {
				fullName = dir + "/" + rel
			}
			switch entry.Mode {
			case filemode.Regular, filemode.Executable, filemode.Deprecated:
			default:
				return invalid("%q is not a regular file (symbolic links and submodules are not allowed)", fullName)
			}
			if len(out) >= MaxFiles {
				return invalid("more than %d files", MaxFiles)
			}
			f, err := cur.TreeEntryFile(&entry)
			if err != nil {
				return err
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
			out[rel] = File{Data: data, Exec: entry.Mode == filemode.Executable}
		}
		return nil
	}
	if err := walk(target, "", startDepth); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, invalid("directory %q is empty or missing in the repository", dir)
	}
	return out, nil
}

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

func collectSkillDirsInTree(tree *object.Tree, baseDir string) ([]string, map[string][]byte, error) {
	startTree := tree
	if baseDir != "" {
		sub, err := tree.Tree(baseDir)
		if err != nil {
			if errors.Is(err, object.ErrDirectoryNotFound) || errors.Is(err, object.ErrEntryNotFound) {
				return nil, map[string][]byte{}, nil
			}
			return nil, nil, err
		}
		startTree = sub
	}
	rawDirs := []string{}
	byDir := map[string][]byte{}
	var walk func(cur *object.Tree, relDir string, depth int) error
	walk = func(cur *object.Tree, relDir string, depth int) error {
		for i := range cur.Entries {
			entry := cur.Entries[i]
			if entry.Mode == filemode.Dir {
				if depth >= maxSkillDiscoveryDepth {
					continue
				}
				if entry.Name == ".git" || entry.Name == "node_modules" || entry.Name == "__MACOSX" {
					continue
				}
				sub, err := cur.Tree(entry.Name)
				if err != nil {
					return err
				}
				nextRel := entry.Name
				if relDir != "" {
					nextRel = relDir + "/" + entry.Name
				}
				if err := walk(sub, nextRel, depth+1); err != nil {
					return err
				}
				continue
			}
			if entry.Name != "SKILL.md" {
				continue
			}
			switch entry.Mode {
			case filemode.Regular, filemode.Executable, filemode.Deprecated:
			default:
				continue
			}
			f, rerr := cur.TreeEntryFile(&entry)
			if rerr != nil {
				continue
			}
			r, rerr := f.Reader()
			if rerr != nil {
				continue
			}
			data, rerr := io.ReadAll(io.LimitReader(r, maxFrontmatterReadBytes))
			_ = r.Close()
			if rerr != nil {
				continue
			}
			dir := relDir
			if baseDir != "" {
				if relDir == "" {
					dir = baseDir
				} else {
					dir = baseDir + "/" + relDir
				}
			}
			rawDirs = append(rawDirs, dir)
			byDir[dir] = data
		}
		return nil
	}
	if err := walk(startTree, "", 0); err != nil {
		return nil, nil, err
	}
	return rawDirs, byDir, nil
}

func discoverSkillsInTree(tree *object.Tree, baseDir, skillID string) ([]SkillCandidate, bool, error) {
	rawDirs, byDir, err := collectSkillDirsInTree(tree, baseDir)
	if err != nil {
		return nil, false, err
	}
	out, truncated := buildSkillCandidates(rawDirs, byDir, skillID)
	return out, truncated, nil
}

func findSkillDir(tree *object.Tree, skillID string) (string, error) {
	want := strings.TrimSpace(skillID)
	if want == "" {
		return "", invalid("skill identifier is required")
	}
	rawDirs, byDir, err := collectSkillDirsInTree(tree, "")
	if err != nil {
		return "", err
	}
	matches := matchSkillDirs(filterSkillDirs(rawDirs), byDir, want)
	if len(matches) == 0 {
		return "", invalid("skill %q was not found in the repository", want)
	}
	return matches[0], nil
}
