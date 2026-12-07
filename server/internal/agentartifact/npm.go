package agentartifact

import (
	"archive/tar"
	"compress/gzip"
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
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
)

type NPMBuilder struct {
	Registry    string
	HTTP        *http.Client
	MaxPackages int
	// 非空时限制 tarball（含重定向）仅允许所列主机或 Registry 主机（带端口时精确匹配）。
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
	DistTags map[string]string     `json:"dist-tags"`
	Versions map[string]npmVersion `json:"versions"`
}

type resolvedPackage struct {
	dir  string
	meta npmVersion
}

// 固定 mtime 以保证确定性打包（同输入得同 SHA-256）。
var fixedTime = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

const maxMetadataBytes = 64 << 20

func (b *NPMBuilder) client() *http.Client {
	if b.HTTP != nil {
		return b.HTTP
	}
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 30 * time.Second}}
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

// 保留错误链但隐藏可能含签名参数的下载 URL。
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

func (b *NPMBuilder) resolve(ctx context.Context, name, spec string) (npmVersion, error) {
	if alias, ok := strings.CutPrefix(spec, "npm:"); ok {
		at := strings.LastIndex(alias, "@")
		if at <= 0 {
			return npmVersion{}, fmt.Errorf("unsupported dependency spec for %s", name)
		}
		name, spec = alias[:at], alias[at+1:]
	}
	var meta npmVersion
	if _, err := semver.StrictNewVersion(spec); err == nil {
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
		// 不支持的 git/HTTP 依赖可能内嵌认证信息，不能回显原始 spec。
		return meta, fmt.Errorf("unsupported dependency spec for %s (only registry versions are supported)", name)
	}
	u, err := b.registryURL(name)
	if err != nil {
		return meta, err
	}
	var doc npmPackument
	if err := b.getJSON(ctx, u, true, &doc); err != nil {
		return meta, err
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
		for v := range doc.Versions {
			sv, err := semver.NewVersion(v)
			if err != nil || !c.Check(sv) {
				continue
			}
			if best == nil || sv.GreaterThan(best) {
				best = sv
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
	return meta, nil
}

func platformParts(platform string) (string, string) {
	osName, cpu, _ := strings.Cut(platform, "-")
	return osName, cpu
}

// 按 npm os/cpu/libc 规则匹配："!x" 为排除，仅含排除项时其余皆允许。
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

// Runtime 镜像为 glibc Debian。
func matchesPlatform(m npmVersion, platform string) bool {
	osName, cpu := platformParts(platform)
	return listAllows(m.OS, osName) && listAllows(m.CPU, cpu) && listAllows(m.Libc, "glibc")
}

func (b *NPMBuilder) collect(ctx context.Context, root npmVersion, platform string) ([]resolvedPackage, error) {
	limit := b.MaxPackages
	if limit <= 0 {
		limit = 200
	}
	out := []resolvedPackage{{dir: root.Name, meta: root}}
	seen := map[string]string{root.Name: root.Version}
	for i := 0; i < len(out); i++ {
		m := out[i].meta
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
			dep, err := b.resolve(ctx, name, spec)
			if err != nil {
				if optional && ctx.Err() == nil {
					continue
				}
				return nil, err
			}
			if !matchesPlatform(dep, platform) {
				if optional {
					continue
				}
				return nil, fmt.Errorf("dependency %s@%s does not support %s", name, dep.Version, platform)
			}
			if v, ok := seen[name]; ok {
				if v != dep.Version {
					return nil, fmt.Errorf("dependency %s is required in versions %s and %s; upload the package manually", name, v, dep.Version)
				}
				continue
			}
			seen[name] = dep.Version
			out = append(out, resolvedPackage{dir: name, meta: dep})
			if len(out) > limit {
				return nil, fmt.Errorf("package has more than %d dependencies", limit)
			}
		}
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
		// 独占本次构建的默认传输，避免修改共享 builder 并在结束时释放空闲连接。
		local := *b
		local.HTTP = b.client()
		defer local.HTTP.CloseIdleConnections()
		b = &local
	}
	root, err := b.resolve(ctx, req.Package, req.Version)
	if err != nil {
		return BuildResult{}, err
	}
	pkgs, err := b.collect(ctx, root, req.Platform)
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
	gz := gzip.NewWriter(io.MultiWriter(out, sum, counter))
	tw := tar.NewWriter(gz)
	w := &artifactWriter{tw: tw, files: map[string]bool{}, links: map[string]string{}, entry: entry}
	for _, p := range pkgs {
		if err := b.addPackage(ctx, w, p); err != nil {
			return BuildResult{}, err
		}
		m.Sources = append(m.Sources, Source{Dir: p.dir, Name: p.meta.Name, Version: p.meta.Version, Integrity: p.meta.Dist.Integrity})
	}
	if !w.files[entry] {
		return BuildResult{}, fmt.Errorf("entry %s is not in the package", entry)
	}
	// 单包仅做字面边界检查，跨链接组合逃逸须在全部条目写入后统一校验。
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

type artifactWriter struct {
	tw       *tar.Writer
	files    map[string]bool
	links    map[string]string
	entries  int
	unpacked int64
	entry    string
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

func (b *NPMBuilder) addPackage(ctx context.Context, w *artifactWriter, p resolvedPackage) error {
	want, err := integritySHA512(p.meta.Dist.Integrity)
	if err != nil {
		return fmt.Errorf("%s@%s: %w", p.meta.Name, p.meta.Version, err)
	}
	u, err := url.Parse(p.meta.Dist.Tarball)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return fmt.Errorf("%s@%s: invalid tarball url", p.meta.Name, p.meta.Version)
	}
	if !b.tarballHostAllowed(u) {
		return fmt.Errorf("%s@%s: %w: %s", p.meta.Name, p.meta.Version, ErrTarballHostNotAllowed, u.Host)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fmt.Errorf("create package request: %w", &npmRequestError{cause: err})
	}
	resp, err := b.tarballClient().Do(req)
	if err != nil {
		return fmt.Errorf("download %s@%s: %w", p.meta.Name, p.meta.Version, &npmRequestError{cause: err})
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s@%s: HTTP %d", p.meta.Name, p.meta.Version, resp.StatusCode)
	}
	h := sha512.New()
	read := &countingWriter{}
	body := io.TeeReader(io.LimitReader(resp.Body, MaxArchiveBytes+1), io.MultiWriter(h, read))
	gz, err := gzip.NewReader(body)
	if err != nil {
		return fmt.Errorf("%s@%s: read gzip: %w", p.meta.Name, p.meta.Version, err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	prefix := "node_modules/" + p.dir + "/"
	for {
		hd, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%s@%s: read tar: %w", p.meta.Name, p.meta.Version, err)
		}
		// npm tarball 顶层目录名任意（常为 package/），剥离后写入安装目录。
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
				continue // 保留首份以防重复条目（与 npm 后覆盖先不同）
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
			if _, err := io.CopyN(w.tw, tr, hd.Size); err != nil {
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
	// 读完剩余数据，才能得到整个 tarball 的摘要。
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
