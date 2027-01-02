package agentartifact

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Masterminds/semver/v3"
	kgzip "github.com/klauspost/compress/gzip"
	"golang.org/x/sync/singleflight"
)

type NPMBuilder struct {
	Registry     string
	HTTP         *http.Client
	MaxPackages  int
	TarballHosts []string
}

var ErrTarballHostNotAllowed = errors.New("tarball host is not allowed by agents.npm_tarball_hosts")

func (b *NPMBuilder) tarballHostAllowed(u *url.URL) bool {
	if len(b.TarballHosts) == 0 {
		return true
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
	}
	match := func(entry string) bool {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if h, p, err := net.SplitHostPort(entry); err == nil {
			return h == host && p == port
		}
		return strings.Trim(entry, "[]") == host
	}
	if reg, err := url.Parse(b.Registry); err == nil && reg.Host != "" {
		regPort := reg.Port()
		if regPort == "" {
			regPort = map[string]string{"https": "443", "http": "80"}[reg.Scheme]
		}
		if strings.ToLower(reg.Hostname()) == host && regPort == port {
			return true
		}
	}
	for _, e := range b.TarballHosts {
		if match(e) {
			return true
		}
	}
	return false
}

func (b *NPMBuilder) tarballClient() *http.Client {
	c := b.client()
	if len(b.TarballHosts) == 0 {
		return c
	}
	cp := *c
	prev := c.CheckRedirect
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !b.tarballHostAllowed(req.URL) {
			return fmt.Errorf("%w: %s", ErrTarballHostNotAllowed, req.URL.Host)
		}
		if prev != nil {
			return prev(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return &cp
}

type BuildRequest struct {
	Agent         string
	Version       string
	Platform      string
	Package       string
	Executable    string
	EntryTemplate string
}

type BuildResult struct {
	SHA256   string
	Size     int64
	Manifest Manifest
}

type npmVersion struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	Bin                  json.RawMessage   `json:"bin"`
	Dependencies         map[string]string `json:"dependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	OS                   []string          `json:"os"`
	CPU                  []string          `json:"cpu"`
	Libc                 []string          `json:"libc"`
	Dist                 struct {
		Tarball   string `json:"tarball"`
		Integrity string `json:"integrity"`
	} `json:"dist"`
}

type npmPackument struct {
	DistTags       map[string]string     `json:"dist-tags"`
	Versions       map[string]npmVersion `json:"versions"`
	sortedOnce     sync.Once
	sortedVersions []*semver.Version
}

func (p *npmPackument) orderedVersions() []*semver.Version {
	p.sortedOnce.Do(func() {
		parsed := make([]*semver.Version, 0, len(p.Versions))
		for v := range p.Versions {
			sv, err := semver.NewVersion(v)
			if err != nil {
				continue
			}
			parsed = append(parsed, sv)
		}
		sort.Slice(parsed, func(i, j int) bool {
			if cmp := parsed[i].Compare(parsed[j]); cmp != 0 {
				return cmp > 0
			}
			return parsed[i].Original() > parsed[j].Original()
		})
		p.sortedVersions = parsed
	})
	return p.sortedVersions
}

type resolvedPackage struct {
	dir  string
	meta npmVersion
}

var fixedTime = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

const (
	maxMetadataBytes       = 64 << 20
	maxNPMBuildConcurrency = 16
	maxInMemTarballBytes   = 4 << 20
	parallelGzipBlockSize  = 1 << 20
	maxParallelGzipWorkers = 8
)

func (b *NPMBuilder) client() *http.Client {
	if b.HTTP != nil {
		return b.HTTP
	}
	return &http.Client{Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		MaxIdleConnsPerHost: maxNPMBuildConcurrency,
		TLSHandshakeTimeout: 30 * time.Second,
	}}
}

type npmResolveCache struct {
	packumentsMu sync.RWMutex
	packuments   map[string]*npmPackument
	packumentSF  singleflight.Group

	versionsMu sync.RWMutex
	versions   map[string]npmVersion
	versionSF  singleflight.Group
}

func newNPMResolveCache() *npmResolveCache {
	return &npmResolveCache{
		packuments: make(map[string]*npmPackument),
		versions:   make(map[string]npmVersion),
	}
}

func (c *npmResolveCache) getVersion(ctx context.Context, b *NPMBuilder, name, spec string) (npmVersion, error) {
	key := name + "\x00" + spec
	c.versionsMu.RLock()
	if v, ok := c.versions[key]; ok {
		c.versionsMu.RUnlock()
		return v, nil
	}
	c.versionsMu.RUnlock()

	ch := c.versionSF.DoChan(key, func() (any, error) {
		c.versionsMu.RLock()
		if v, ok := c.versions[key]; ok {
			c.versionsMu.RUnlock()
			return v, nil
		}
		c.versionsMu.RUnlock()

		u, err := b.registryURL(name, spec)
		if err != nil {
			return npmVersion{}, err
		}
		var meta npmVersion
		if err := b.getJSON(ctx, u, false, &meta); err != nil {
			return npmVersion{}, err
		}
		if meta.Name != name || meta.Version != spec {
			return npmVersion{}, fmt.Errorf("npm registry returned %s@%s for %s@%s", meta.Name, meta.Version, name, spec)
		}
		c.versionsMu.Lock()
		c.versions[key] = meta
		c.versionsMu.Unlock()
		return meta, nil
	})
	select {
	case <-ctx.Done():
		return npmVersion{}, fmt.Errorf("npm registry: %w", &npmRequestError{cause: ctx.Err()})
	case res := <-ch:
		if res.Err != nil {
			return npmVersion{}, res.Err
		}
		return res.Val.(npmVersion), nil
	}
}

func (c *npmResolveCache) getPackument(ctx context.Context, b *NPMBuilder, name string) (*npmPackument, error) {
	c.packumentsMu.RLock()
	if doc, ok := c.packuments[name]; ok {
		c.packumentsMu.RUnlock()
		return doc, nil
	}
	c.packumentsMu.RUnlock()

	ch := c.packumentSF.DoChan(name, func() (any, error) {
		c.packumentsMu.RLock()
		if doc, ok := c.packuments[name]; ok {
			c.packumentsMu.RUnlock()
			return doc, nil
		}
		c.packumentsMu.RUnlock()

		u, err := b.registryURL(name)
		if err != nil {
			return nil, err
		}
		var doc npmPackument
		if err := b.getJSON(ctx, u, true, &doc); err != nil {
			return nil, err
		}
		c.packumentsMu.Lock()
		c.packuments[name] = &doc
		c.packumentsMu.Unlock()
		return &doc, nil
	})
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("npm registry: %w", &npmRequestError{cause: ctx.Err()})
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*npmPackument), nil
	}
}

func (b *NPMBuilder) registryURL(name string, suffix ...string) (string, error) {
	base, err := url.Parse(b.Registry)
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" {
		return "", errors.New("invalid npm registry url")
	}
	p := strings.TrimSuffix(base.Path, "/") + "/" + strings.Replace(name, "/", "%2f", 1)
	for _, s := range suffix {
		p += "/" + url.PathEscape(s)
	}
	return base.Scheme + "://" + base.Host + p, nil
}

type npmRequestError struct{ cause error }

func (e *npmRequestError) Error() string { return "npm request failed" }

func (e *npmRequestError) Unwrap() error { return e.cause }

func (b *NPMBuilder) getJSON(ctx context.Context, rawURL string, abbreviated bool, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return fmt.Errorf("create metadata request: %w", &npmRequestError{cause: err})
	}
	if abbreviated {
		req.Header.Set("Accept", "application/vnd.npm.install-v1+json; q=1.0, application/json; q=0.8")
	}
	resp, err := b.client().Do(req)
	if err != nil {
		return fmt.Errorf("npm registry: %w", &npmRequestError{cause: err})
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("npm registry: HTTP %d for %s", resp.StatusCode, req.URL.Path)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMetadataBytes)).Decode(out); err != nil {
		return fmt.Errorf("npm registry: decode %s: %w", req.URL.Path, err)
	}
	return nil
}

func (b *NPMBuilder) resolveWithCache(ctx context.Context, cache *npmResolveCache, name, spec string) (npmVersion, error) {
	if alias, ok := strings.CutPrefix(spec, "npm:"); ok {
		at := strings.LastIndex(alias, "@")
		if at <= 0 {
			return npmVersion{}, fmt.Errorf("unsupported dependency spec for %s", name)
		}
		name, spec = alias[:at], alias[at+1:]
	}
	var meta npmVersion
	if _, err := semver.StrictNewVersion(spec); err == nil {
		if cache != nil {
			return cache.getVersion(ctx, b, name, spec)
		}
		u, err := b.registryURL(name, spec)
		if err != nil {
			return meta, err
		}
		if err := b.getJSON(ctx, u, false, &meta); err != nil {
			return meta, err
		}
		if meta.Name != name || meta.Version != spec {
			return meta, fmt.Errorf("npm registry returned %s@%s for %s@%s", meta.Name, meta.Version, name, spec)
		}
		return meta, nil
	}
	if strings.ContainsAny(spec, ":/") {
		return meta, fmt.Errorf("unsupported dependency spec for %s (only registry versions are supported)", name)
	}
	var doc *npmPackument
	if cache != nil {
		var err error
		doc, err = cache.getPackument(ctx, b, name)
		if err != nil {
			return meta, err
		}
	} else {
		u, err := b.registryURL(name)
		if err != nil {
			return meta, err
		}
		var fetched npmPackument
		if err := b.getJSON(ctx, u, true, &fetched); err != nil {
			return meta, err
		}
		doc = &fetched
	}
	version := doc.DistTags[spec]
	if version == "" {
		if spec == "" || spec == "*" {
			spec = ">=0.0.0"
		}
		c, err := semver.NewConstraint(spec)
		if err != nil {
			return meta, fmt.Errorf("unsupported version range %q for %s", spec, name)
		}
		var best *semver.Version
		if cache != nil {
			for _, sv := range doc.orderedVersions() {
				if c.Check(sv) {
					best = sv
					break
				}
			}
		} else {
			for v := range doc.Versions {
				sv, err := semver.NewVersion(v)
				if err != nil || !c.Check(sv) {
					continue
				}
				if best == nil || sv.GreaterThan(best) {
					best = sv
				}
			}
		}
		if best == nil {
			return meta, fmt.Errorf("no version of %s satisfies %q", name, spec)
		}
		version = best.Original()
	}
	meta, ok := doc.Versions[version]
	if !ok {
		return meta, fmt.Errorf("npm registry has no %s@%s", name, version)
	}
	if meta.Name == "" {
		meta.Name = name
	}
	if meta.Version == "" {
		meta.Version = version
	}
	if meta.Name != name || meta.Version != version {
		return meta, fmt.Errorf("npm registry returned %s@%s for %s@%s", meta.Name, meta.Version, name, version)
	}
	return meta, nil
}

func platformParts(platform string) (string, string) {
	osName, cpu, _ := strings.Cut(platform, "-")
	return osName, cpu
}

// external: npm package.json os/cpu/libc fields use "!x" exclusions; exclusion-only lists allow all other values.
func listAllows(list []string, want string) bool {
	if len(list) == 0 {
		return true
	}
	positive := false
	for _, v := range list {
		if neg, ok := strings.CutPrefix(v, "!"); ok {
			if neg == want {
				return false
			}
			continue
		}
		positive = true
		if v == want {
			return true
		}
	}
	return !positive
}

func matchesPlatform(m npmVersion, platform string) bool {
	osName, cpu := platformParts(platform)
	return listAllows(m.OS, osName) && listAllows(m.CPU, cpu) && listAllows(m.Libc, "glibc")
}

func (b *NPMBuilder) collect(ctx context.Context, cache *npmResolveCache, root npmVersion, platform string) ([]resolvedPackage, error) {
	limit := b.MaxPackages
	if limit <= 0 {
		limit = 200
	}
	out := []resolvedPackage{{dir: root.Name, meta: root}}
	seen := map[string]string{root.Name: root.Version}
	frontier := []npmVersion{root}

	type depEdge struct {
		name     string
		spec     string
		optional bool
	}
	type edgeResult struct {
		dep npmVersion
		err error
	}

	for len(frontier) > 0 {
		var edges []depEdge
		for _, m := range frontier {
			if len(m.Dependencies) == 0 && len(m.OptionalDependencies) == 0 {
				continue
			}
			deps := make([]string, 0, len(m.Dependencies)+len(m.OptionalDependencies))
			for name := range m.Dependencies {
				deps = append(deps, name)
			}
			for name := range m.OptionalDependencies {
				if _, dup := m.Dependencies[name]; !dup {
					deps = append(deps, name)
				}
			}
			sort.Strings(deps)
			for _, name := range deps {
				spec, optional := m.OptionalDependencies[name]
				if !optional {
					spec = m.Dependencies[name]
				}
				edges = append(edges, depEdge{name: name, spec: spec, optional: optional})
			}
		}
		if len(edges) == 0 {
			break
		}

		var nextFrontier []npmVersion
		for pos := 0; pos < len(edges); {
			remaining := (limit + 1) - len(out)
			chunkSize := min(max(remaining, 1), maxNPMBuildConcurrency)
			batchEnd := min(pos+chunkSize, len(edges))
			chunk := edges[pos:batchEnd]
			results := make([]edgeResult, len(chunk))
			var (
				fatalOnce sync.Once
				fatalErr  error
			)
			if len(chunk) == 1 {
				dep, err := b.resolveWithCache(ctx, cache, chunk[0].name, chunk[0].spec)
				results[0] = edgeResult{dep: dep, err: err}
			} else {
				waveCtx, waveCancel := context.WithCancel(ctx)
				workers := min(len(chunk), maxNPMBuildConcurrency)
				jobs := make(chan int, len(chunk))
				for idx := range chunk {
					jobs <- idx
				}
				close(jobs)

				var wg sync.WaitGroup
				wg.Add(workers)
				for range workers {
					go func() {
						defer wg.Done()
						for idx := range jobs {
							if waveCtx.Err() != nil {
								results[idx] = edgeResult{err: waveCtx.Err()}
								continue
							}
							edge := chunk[idx]
							dep, err := b.resolveWithCache(waveCtx, cache, edge.name, edge.spec)
							results[idx] = edgeResult{dep: dep, err: err}
							if err != nil && !edge.optional {
								fatalOnce.Do(func() {
									fatalErr = err
									waveCancel()
								})
							}
						}
					}()
				}
				wg.Wait()
				waveCancel()
			}

			for idx, edge := range chunk {
				res := results[idx]
				if res.err != nil {
					if edge.optional && ctx.Err() == nil {
						continue
					}
					if ctx.Err() == nil && errors.Is(res.err, context.Canceled) && fatalErr != nil {
						return nil, fatalErr
					}
					return nil, res.err
				}
				dep := res.dep
				if !matchesPlatform(dep, platform) {
					if edge.optional {
						continue
					}
					return nil, fmt.Errorf("dependency %s@%s does not support %s", edge.name, dep.Version, platform)
				}
				if v, ok := seen[edge.name]; ok {
					if v != dep.Version {
						return nil, fmt.Errorf("dependency %s is required in versions %s and %s; upload the package manually", edge.name, v, dep.Version)
					}
					continue
				}
				seen[edge.name] = dep.Version
				out = append(out, resolvedPackage{dir: edge.name, meta: dep})
				if len(out) > limit {
					return nil, fmt.Errorf("package has more than %d dependencies", limit)
				}
				nextFrontier = append(nextFrontier, dep)
			}
			pos = batchEnd
		}
		frontier = nextFrontier
	}
	sort.SliceStable(out[1:], func(i, j int) bool { return out[1+i].dir < out[1+j].dir })
	return out, nil
}

func binEntry(root npmVersion, executable string) (string, error) {
	var target string
	var single string
	if json.Unmarshal(root.Bin, &single) == nil && single != "" {
		target = single
	} else {
		var bins map[string]string
		if json.Unmarshal(root.Bin, &bins) != nil || len(bins) == 0 {
			return "", fmt.Errorf("package %s has no command", root.Name)
		}
		switch t, ok := bins[executable]; {
		case ok:
			target = t
		case len(bins) == 1:
			for _, t := range bins {
				target = t
			}
		default:
			return "", fmt.Errorf("package %s has no command %q", root.Name, executable)
		}
	}
	entry := path.Clean("node_modules/" + root.Name + "/" + strings.TrimPrefix(target, "./"))
	if !RelativeInside(entry) || !strings.HasPrefix(entry, "node_modules/"+root.Name+"/") {
		return "", fmt.Errorf("package %s has an invalid command path %q", root.Name, target)
	}
	return entry, nil
}

func integritySHA512(integrity string) ([]byte, error) {
	for _, part := range strings.Fields(integrity) {
		if b64, ok := strings.CutPrefix(part, "sha512-"); ok {
			if i := strings.IndexByte(b64, '?'); i >= 0 {
				b64 = b64[:i]
			}
			sum, err := base64.StdEncoding.DecodeString(b64)
			if err == nil && len(sum) == sha512.Size {
				return sum, nil
			}
		}
	}
	return nil, errors.New("package has no sha512 integrity")
}

func (b *NPMBuilder) Build(ctx context.Context, req BuildRequest, out io.Writer) (BuildResult, error) {
	if !ValidPlatform(req.Platform) {
		return BuildResult{}, fmt.Errorf("invalid platform %q", req.Platform)
	}
	if b.HTTP == nil {
		local := *b
		local.HTTP = b.client()
		defer local.HTTP.CloseIdleConnections()
		b = &local
	}
	cache := newNPMResolveCache()
	root, err := b.resolveWithCache(ctx, cache, req.Package, req.Version)
	if err != nil {
		return BuildResult{}, err
	}
	pkgs, err := b.collect(ctx, cache, root, req.Platform)
	if err != nil {
		return BuildResult{}, err
	}
	var entry string
	if req.EntryTemplate != "" {
		entry, err = EntryFromTemplate(req.EntryTemplate, req.Platform)
	} else {
		entry, err = binEntry(root, req.Executable)
	}
	if err != nil {
		return BuildResult{}, err
	}
	m := Manifest{Format: Format, Agent: req.Agent, Version: req.Version, Platform: req.Platform, Entry: entry}
	if err := m.Validate(); err != nil {
		return BuildResult{}, err
	}
	sum := sha256.New()
	counter := &countingWriter{}
	gz := newParallelGzipWriter(io.MultiWriter(out, sum, counter))
	defer gz.Abort()
	tw := tar.NewWriter(gz)
	w := &artifactWriter{tw: tw, files: map[string]bool{}, links: map[string]string{}, entry: entry, copyBuf: make([]byte, 128*1024)}
	if len(pkgs) == 1 {
		if err := b.addPackage(ctx, w, pkgs[0]); err != nil {
			return BuildResult{}, err
		}
	} else {
		if err := b.addPackagesConcurrent(ctx, w, pkgs); err != nil {
			return BuildResult{}, err
		}
	}
	for _, p := range pkgs {
		m.Sources = append(m.Sources, Source{Dir: p.dir, Name: p.meta.Name, Version: p.meta.Version, Integrity: p.meta.Dist.Integrity})
	}
	if !w.files[entry] {
		return BuildResult{}, fmt.Errorf("entry %s is not in the package", entry)
	}
	if err := checkTree(w.files, w.links); err != nil {
		return BuildResult{}, err
	}
	manifest, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return BuildResult{}, err
	}
	if err := w.file(ManifestName, 0o644, manifest); err != nil {
		return BuildResult{}, err
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: EntryLink, Linkname: entry, Mode: 0o777, ModTime: fixedTime, Format: tar.FormatPAX}); err != nil {
		return BuildResult{}, err
	}
	if err := tw.Close(); err != nil {
		return BuildResult{}, err
	}
	if err := gz.Close(); err != nil {
		return BuildResult{}, err
	}
	return BuildResult{SHA256: hex.EncodeToString(sum.Sum(nil)), Size: counter.n, Manifest: m}, nil
}

type countingWriter struct{ n int64 }

func (c *countingWriter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

type gzipBlockJob struct {
	data []byte
	done chan gzipBlockResult
}

type gzipBlockResult struct {
	compressed []byte
	err        error
}

type parallelGzipWriter struct {
	dst            io.Writer
	workers        int
	cur            []byte
	started        bool
	workersStopped bool
	closed         bool
	wroteAny       bool
	aborted        atomic.Bool
	asyncErr       atomic.Pointer[error]
	jobs           chan gzipBlockJob
	ordered        chan chan gzipBlockResult
	freeRaw        chan []byte
	freeOut        chan []byte
	writerErr      chan error
	wg             sync.WaitGroup
	syncGzip       *kgzip.Writer
	syncBuf        bytes.Buffer
}

func (w *parallelGzipWriter) setAsyncErr(err error) {
	if err == nil {
		return
	}
	cp := err
	w.asyncErr.CompareAndSwap(nil, &cp)
}

func (w *parallelGzipWriter) getAsyncErr() error {
	if p := w.asyncErr.Load(); p != nil {
		return *p
	}
	return nil
}

func (w *parallelGzipWriter) shutdownWorkers() error {
	if !w.started || w.workersStopped {
		return w.getAsyncErr()
	}
	w.workersStopped = true
	close(w.jobs)
	close(w.ordered)
	w.wg.Wait()
	writeErr := <-w.writerErr
	w.setAsyncErr(writeErr)
	return writeErr
}

func newParallelGzipWriter(dst io.Writer) *parallelGzipWriter {
	workers := min(max(runtime.GOMAXPROCS(0), 1), maxParallelGzipWorkers)
	return &parallelGzipWriter{
		dst:     dst,
		workers: workers,
	}
}

func compressGzipMember(zw **kgzip.Writer, buf *bytes.Buffer, raw []byte) error {
	buf.Reset()
	if *zw == nil {
		*zw = kgzip.NewWriter(buf)
	} else {
		(*zw).Reset(buf)
	}
	(*zw).ModTime = fixedTime
	if len(raw) > 0 {
		if _, err := (*zw).Write(raw); err != nil {
			return err
		}
	}
	return (*zw).Close()
}

func (w *parallelGzipWriter) getRawBuf() []byte {
	if w.freeRaw != nil {
		select {
		case b := <-w.freeRaw:
			return b[:0]
		default:
		}
	}
	return make([]byte, 0, parallelGzipBlockSize)
}

func (w *parallelGzipWriter) putRawBuf(b []byte) {
	if w.freeRaw == nil || cap(b) < parallelGzipBlockSize {
		return
	}
	select {
	case w.freeRaw <- b[:0]:
	default:
	}
}

func (w *parallelGzipWriter) getOutBuf() []byte {
	if w.freeOut != nil {
		select {
		case b := <-w.freeOut:
			return b[:0]
		default:
		}
	}
	return nil
}

func (w *parallelGzipWriter) putOutBuf(b []byte) {
	if w.freeOut == nil || cap(b) == 0 {
		return
	}
	select {
	case w.freeOut <- b[:0]:
	default:
	}
}

func (w *parallelGzipWriter) startWorkers() {
	w.started = true
	poolCap := w.workers * 3
	w.jobs = make(chan gzipBlockJob, w.workers)
	w.ordered = make(chan chan gzipBlockResult, w.workers)
	w.freeRaw = make(chan []byte, poolCap)
	w.freeOut = make(chan []byte, poolCap)
	w.writerErr = make(chan error, 1)

	w.wg.Add(w.workers)
	for range w.workers {
		go func() {
			defer w.wg.Done()
			var zw *kgzip.Writer
			for job := range w.jobs {
				if w.aborted.Load() || w.getAsyncErr() != nil {
					w.putRawBuf(job.data)
					job.done <- gzipBlockResult{}
					continue
				}
				buf := bytes.NewBuffer(w.getOutBuf())
				err := compressGzipMember(&zw, buf, job.data)
				w.putRawBuf(job.data)
				if err != nil {
					w.setAsyncErr(err)
					w.putOutBuf(buf.Bytes())
					job.done <- gzipBlockResult{err: err}
					continue
				}
				job.done <- gzipBlockResult{compressed: buf.Bytes()}
			}
		}()
	}

	go func() {
		var firstErr error
		for doneCh := range w.ordered {
			res := <-doneCh
			if firstErr != nil {
				w.putOutBuf(res.compressed)
				continue
			}
			if res.err != nil {
				firstErr = res.err
				w.setAsyncErr(firstErr)
				w.putOutBuf(res.compressed)
				continue
			}
			if len(res.compressed) > 0 {
				if _, err := w.dst.Write(res.compressed); err != nil {
					firstErr = err
					w.setAsyncErr(firstErr)
				}
			}
			w.putOutBuf(res.compressed)
		}
		w.writerErr <- firstErr
	}()
}

func (w *parallelGzipWriter) enqueueBlock(block []byte) error {
	if err := w.getAsyncErr(); err != nil {
		w.putRawBuf(block)
		return err
	}
	w.wroteAny = true
	if w.workers <= 1 {
		if err := compressGzipMember(&w.syncGzip, &w.syncBuf, block); err != nil {
			w.setAsyncErr(err)
			return err
		}
		if _, err := w.dst.Write(w.syncBuf.Bytes()); err != nil {
			w.setAsyncErr(err)
			return err
		}
		return nil
	}
	if !w.started {
		w.startWorkers()
	}
	if err := w.getAsyncErr(); err != nil {
		w.putRawBuf(block)
		return err
	}
	done := make(chan gzipBlockResult, 1)
	w.ordered <- done
	w.jobs <- gzipBlockJob{data: block, done: done}
	return nil
}

func (w *parallelGzipWriter) Write(p []byte) (int, error) {
	if err := w.getAsyncErr(); err != nil {
		return 0, err
	}
	if w.closed || w.aborted.Load() {
		return 0, errors.New("gzip writer closed")
	}
	written := 0
	for len(p) > 0 {
		if err := w.getAsyncErr(); err != nil {
			return written, err
		}
		if w.cur == nil {
			if w.started {
				w.cur = w.getRawBuf()
			} else if w.wroteAny {
				w.cur = make([]byte, 0, parallelGzipBlockSize)
			} else {
				capHint := min(max(len(p), 32*1024), parallelGzipBlockSize)
				w.cur = make([]byte, 0, capHint)
			}
		}
		rem := parallelGzipBlockSize - len(w.cur)
		take := min(len(p), rem)
		w.cur = append(w.cur, p[:take]...)
		p = p[take:]
		written += take
		if len(w.cur) == parallelGzipBlockSize {
			if w.workers <= 1 {
				if err := w.enqueueBlock(w.cur); err != nil {
					return written, err
				}
				w.cur = w.cur[:0]
			} else {
				block := w.cur
				w.cur = nil
				if err := w.enqueueBlock(block); err != nil {
					return written, err
				}
			}
		}
	}
	return written, nil
}

func (w *parallelGzipWriter) Close() error {
	if w.closed || w.aborted.Load() {
		return w.getAsyncErr()
	}
	w.closed = true
	if err := w.getAsyncErr(); err != nil {
		w.cur = nil
		_ = w.shutdownWorkers()
		return err
	}
	var flushErr error
	if len(w.cur) > 0 || !w.wroteAny {
		block := w.cur
		w.cur = nil
		if !w.started {
			if err := compressGzipMember(&w.syncGzip, &w.syncBuf, block); err != nil {
				w.setAsyncErr(err)
				return err
			}
			if _, err := w.dst.Write(w.syncBuf.Bytes()); err != nil {
				w.setAsyncErr(err)
				return err
			}
			return nil
		}
		flushErr = w.enqueueBlock(block)
	}
	writeErr := w.shutdownWorkers()
	if flushErr != nil {
		return flushErr
	}
	return writeErr
}

func (w *parallelGzipWriter) Abort() {
	if w.closed || w.aborted.Swap(true) {
		return
	}
	w.cur = nil
	_ = w.shutdownWorkers()
}

type artifactWriter struct {
	tw       *tar.Writer
	gzReader *kgzip.Reader
	files    map[string]bool
	links    map[string]string
	entries  int
	unpacked int64
	entry    string
	copyBuf  []byte
}

func (w *artifactWriter) header(name string, mode int64, size int64) *tar.Header {
	return &tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: mode, Size: size, ModTime: fixedTime, Format: tar.FormatPAX}
}

func (w *artifactWriter) file(name string, mode int64, content []byte) error {
	if err := w.tw.WriteHeader(w.header(name, mode, int64(len(content)))); err != nil {
		return err
	}
	_, err := w.tw.Write(content)
	return err
}

func (b *NPMBuilder) openTarball(ctx context.Context, p resolvedPackage) (*http.Response, []byte, error) {
	want, err := integritySHA512(p.meta.Dist.Integrity)
	if err != nil {
		return nil, nil, fmt.Errorf("%s@%s: %w", p.meta.Name, p.meta.Version, err)
	}
	u, err := url.Parse(p.meta.Dist.Tarball)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return nil, nil, fmt.Errorf("%s@%s: invalid tarball url", p.meta.Name, p.meta.Version)
	}
	if !b.tarballHostAllowed(u) {
		return nil, nil, fmt.Errorf("%s@%s: %w: %s", p.meta.Name, p.meta.Version, ErrTarballHostNotAllowed, u.Host)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, nil, fmt.Errorf("create package request: %w", &npmRequestError{cause: err})
	}
	resp, err := b.tarballClient().Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("download %s@%s: %w", p.meta.Name, p.meta.Version, &npmRequestError{cause: err})
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, nil, fmt.Errorf("download %s@%s: HTTP %d", p.meta.Name, p.meta.Version, resp.StatusCode)
	}
	return resp, want, nil
}

type fetchedTarball struct {
	data     []byte
	tempPath string
	err      error
}

func (f *fetchedTarball) cleanup() {
	if f.tempPath != "" {
		_ = os.Remove(f.tempPath)
		f.tempPath = ""
	}
}

func (b *NPMBuilder) fetchVerifiedTarball(ctx context.Context, p resolvedPackage) fetchedTarball {
	resp, want, err := b.openTarball(ctx, p)
	if err != nil {
		return fetchedTarball{err: err}
	}
	defer func() { _ = resp.Body.Close() }()

	h := sha512.New()
	var (
		memBuf   bytes.Buffer
		tmpFile  *os.File
		tmpPath  string
		total    int64
		buf      = make([]byte, 32*1024)
		limited  = io.LimitReader(resp.Body, MaxArchiveBytes+1)
		writeErr error
	)
	cleanupTmp := func() {
		if tmpFile != nil {
			_ = tmpFile.Close()
			tmpFile = nil
		}
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
			tmpPath = ""
		}
	}
	for {
		n, rerr := limited.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			total += int64(n)
			if total > MaxArchiveBytes {
				cleanupTmp()
				return fetchedTarball{err: fmt.Errorf("%s@%s: tarball is too large", p.meta.Name, p.meta.Version)}
			}
			_, _ = h.Write(chunk)
			if tmpFile == nil && int64(memBuf.Len()+n) <= maxInMemTarballBytes {
				_, _ = memBuf.Write(chunk)
			} else {
				if tmpFile == nil {
					f, cerr := os.CreateTemp("", "opengent-npm-tgz-*")
					if cerr != nil {
						return fetchedTarball{err: fmt.Errorf("download %s@%s: %w", p.meta.Name, p.meta.Version, cerr)}
					}
					tmpFile = f
					tmpPath = f.Name()
					if memBuf.Len() > 0 {
						if _, werr := tmpFile.Write(memBuf.Bytes()); werr != nil {
							cleanupTmp()
							return fetchedTarball{err: fmt.Errorf("download %s@%s: %w", p.meta.Name, p.meta.Version, werr)}
						}
						memBuf.Reset()
					}
				}
				if _, werr := tmpFile.Write(chunk); werr != nil {
					writeErr = werr
					break
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			cleanupTmp()
			return fetchedTarball{err: fmt.Errorf("download %s@%s: %w", p.meta.Name, p.meta.Version, rerr)}
		}
	}
	if writeErr != nil {
		cleanupTmp()
		return fetchedTarball{err: fmt.Errorf("download %s@%s: %w", p.meta.Name, p.meta.Version, writeErr)}
	}
	if tmpFile != nil {
		if err := tmpFile.Close(); err != nil {
			cleanupTmp()
			return fetchedTarball{err: fmt.Errorf("download %s@%s: %w", p.meta.Name, p.meta.Version, err)}
		}
		tmpFile = nil
	}
	if got := h.Sum(nil); !slices.Equal(got, want) {
		cleanupTmp()
		return fetchedTarball{err: fmt.Errorf("%s@%s: integrity mismatch", p.meta.Name, p.meta.Version)}
	}
	if tmpPath != "" {
		return fetchedTarball{tempPath: tmpPath}
	}
	return fetchedTarball{data: memBuf.Bytes()}
}

func (b *NPMBuilder) addPackagesConcurrent(ctx context.Context, w *artifactWriter, pkgs []resolvedPackage) error {
	dlCtx, dlCancel := context.WithCancel(ctx)
	defer dlCancel()

	workers := min(len(pkgs), maxNPMBuildConcurrency)
	prefetchSlots := make(chan struct{}, workers*2)
	slots := make([]chan fetchedTarball, len(pkgs))
	for i := range slots {
		slots[i] = make(chan fetchedTarball, 1)
	}

	var (
		firstErrOnce sync.Once
		firstErr     error
		wg           sync.WaitGroup
	)
	jobs := make(chan int)
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if dlCtx.Err() != nil {
					slots[idx] <- fetchedTarball{err: dlCtx.Err()}
					continue
				}
				res := b.fetchVerifiedTarball(dlCtx, pkgs[idx])
				if res.err != nil {
					firstErrOnce.Do(func() {
						firstErr = res.err
						dlCancel()
					})
				}
				slots[idx] <- res
			}
		}()
	}

	dispatchDone := make(chan struct{})
	go func() {
		defer close(dispatchDone)
		defer close(jobs)
		for idx := range pkgs {
			select {
			case prefetchSlots <- struct{}{}:
			case <-dlCtx.Done():
				for rem := idx; rem < len(pkgs); rem++ {
					slots[rem] <- fetchedTarball{err: dlCtx.Err()}
				}
				return
			}
			select {
			case jobs <- idx:
			case <-dlCtx.Done():
				<-prefetchSlots
				for rem := idx; rem < len(pkgs); rem++ {
					slots[rem] <- fetchedTarball{err: dlCtx.Err()}
				}
				return
			}
		}
	}()

	var writeErr error
	consumed := 0
	for idx, p := range pkgs {
		fetched := <-slots[idx]
		consumed = idx + 1
		select {
		case <-prefetchSlots:
		default:
		}
		if fetched.err != nil {
			fetched.cleanup()
			if ctx.Err() == nil && errors.Is(fetched.err, context.Canceled) && firstErr != nil {
				writeErr = firstErr
			} else {
				writeErr = fetched.err
			}
			dlCancel()
			break
		}
		var err error
		if fetched.tempPath != "" {
			f, oerr := os.Open(fetched.tempPath) //nolint:gosec // self-created temp file
			if oerr != nil {
				fetched.cleanup()
				writeErr = oerr
				dlCancel()
				break
			}
			err = writeTarballEntries(w, p, f)
			_ = f.Close()
			fetched.cleanup()
		} else {
			err = writeTarballEntries(w, p, bytes.NewReader(fetched.data))
		}
		if err != nil {
			writeErr = err
			dlCancel()
			break
		}
	}

	<-dispatchDone
	wg.Wait()
	for idx := consumed; idx < len(pkgs); idx++ {
		select {
		case leftover := <-slots[idx]:
			leftover.cleanup()
		default:
		}
	}
	return writeErr
}

func writeTarballEntries(w *artifactWriter, p resolvedPackage, r io.Reader) error {
	var err error
	if w.gzReader == nil {
		w.gzReader, err = kgzip.NewReader(r)
	} else {
		err = w.gzReader.Reset(r)
	}
	if err != nil {
		return fmt.Errorf("%s@%s: read gzip: %w", p.meta.Name, p.meta.Version, err)
	}
	gz := w.gzReader
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	prefix := "node_modules/" + p.dir + "/"
	copyBuf := w.copyBuf
	if len(copyBuf) == 0 {
		copyBuf = make([]byte, 32*1024)
	}
	for {
		hd, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%s@%s: read tar: %w", p.meta.Name, p.meta.Version, err)
		}
		// external: npm tarballs wrap contents in an arbitrary top-level directory (usually package/).
		_, rest, ok := strings.Cut(strings.TrimPrefix(hd.Name, "./"), "/")
		rest = strings.TrimSuffix(rest, "/")
		if !ok || rest == "" {
			continue
		}
		name := prefix + rest
		if !RelativeInside(rest) || !RelativeInside(name) {
			return fmt.Errorf("%s@%s: entry %q escapes the package directory", p.meta.Name, p.meta.Version, hd.Name)
		}
		if w.entries++; w.entries > MaxEntries {
			return errors.New("too many entries in the package")
		}
		switch hd.Typeflag {
		case tar.TypeReg:
			if _, dup := w.links[name]; w.files[name] || dup {
				continue
			}
			if hd.Size < 0 || hd.Size > MaxFileBytes {
				return fmt.Errorf("%s@%s: entry %q is too large", p.meta.Name, p.meta.Version, rest)
			}
			w.unpacked += hd.Size
			if w.unpacked > MaxUnpackedBytes {
				return errors.New("package is too large when unpacked")
			}
			mode := int64(0o644)
			if hd.Mode&0o111 != 0 || name == w.entry {
				mode = 0o755
			}
			if err := w.tw.WriteHeader(w.header(name, mode, hd.Size)); err != nil {
				return err
			}
			n, err := io.CopyBuffer(w.tw, io.LimitReader(tr, hd.Size), copyBuf)
			if err == nil && n != hd.Size {
				err = io.ErrUnexpectedEOF
			}
			if err != nil {
				return fmt.Errorf("%s@%s: copy %q: %w", p.meta.Name, p.meta.Version, rest, err)
			}
			w.files[name] = true
		case tar.TypeSymlink:
			target := path.Join(path.Dir(name), hd.Linkname) //nolint:gosec // 下一行校验链接目标不越出包目录
			if _, dup := w.links[name]; path.IsAbs(hd.Linkname) || !strings.HasPrefix(target, prefix) || !RelativeInside(target) || w.files[name] || dup {
				continue
			}
			if err := w.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: hd.Linkname, Mode: 0o777, ModTime: fixedTime, Format: tar.FormatPAX}); err != nil {
				return err
			}
			w.links[name] = hd.Linkname
		default:
		}
	}
	return nil
}

func (b *NPMBuilder) addPackage(ctx context.Context, w *artifactWriter, p resolvedPackage) error {
	resp, want, err := b.openTarball(ctx, p)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	h := sha512.New()
	read := &countingWriter{}
	body := io.TeeReader(io.LimitReader(resp.Body, MaxArchiveBytes+1), io.MultiWriter(h, read))
	if err := writeTarballEntries(w, p, body); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, body); err != nil {
		return fmt.Errorf("download %s@%s: %w", p.meta.Name, p.meta.Version, err)
	}
	if read.n > MaxArchiveBytes {
		return fmt.Errorf("%s@%s: tarball is too large", p.meta.Name, p.meta.Version)
	}
	if got := h.Sum(nil); !slices.Equal(got, want) {
		return fmt.Errorf("%s@%s: integrity mismatch", p.meta.Name, p.meta.Version)
	}
	return nil
}
