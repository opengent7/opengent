package oginit

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/egress"
	egresspolicy "github.com/opengent7/opengent/server/internal/egress/policy"
)

const ACPRoot = ".opengent/acp"

const CLIRoot = ".opengent/cli"

const ACPInstallTimeout = 5 * time.Minute

const acpEntry = "opengent-entry"

const acpReceipt = "receipt.json"

const maxACPDownload = 1 << 30

type ACPInstall struct {
	Key              string           `json:"key"`
	Version          string           `json:"version"`
	Bin              string           `json:"bin,omitempty"`
	NPM              string           `json:"npm,omitempty"`
	Integrity        string           `json:"integrity,omitempty"`
	PlatformPackages []ACPPlatformNPM `json:"platform_packages,omitempty"`
	Registry         string           `json:"registry,omitempty"`
	Binary           *ACPBinary       `json:"binary,omitempty"`
}

type ACPPlatformNPM struct {
	NPM       string `json:"npm"`
	Integrity string `json:"integrity"`
}

type ACPBinary struct {
	URL     string `json:"url"`
	SHA256  string `json:"sha256,omitempty"`
	SHA512  string `json:"sha512,omitempty"`
	Command string `json:"command"`
}

type ACPInstallResult struct {
	Key     string `json:"key"`
	Version string `json:"version"`
	OK      bool   `json:"ok"`
	Cached  bool   `json:"cached,omitempty"`
	Error   string `json:"error,omitempty"`
}

var (
	acpKeyPattern       = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
	acpVersionPattern   = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)
	acpBinPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	acpNPMPattern       = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*@[0-9A-Za-z][0-9A-Za-z.+_-]*$`)
	acpIntegrityPattern = regexp.MustCompile(`^sha512-[A-Za-z0-9+/]{86}==$`)
	acpSHA256Pattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	acpSHA512Pattern    = regexp.MustCompile(`^[0-9a-f]{128}$`)
)

func ValidateACPInstalls(in []ACPInstall) error {
	if len(in) > 8 {
		return errors.New("too many acp agents")
	}
	seen := map[string]bool{}
	for _, a := range in {
		if !acpKeyPattern.MatchString(a.Key) || seen[a.Key] {
			return fmt.Errorf("invalid or duplicate acp agent key %q", a.Key)
		}
		seen[a.Key] = true
		if !acpVersionPattern.MatchString(a.Version) {
			return fmt.Errorf("acp agent %s: invalid version %q", a.Key, a.Version)
		}
		if a.Bin != "" && !acpBinPattern.MatchString(a.Bin) {
			return fmt.Errorf("acp agent %s: invalid bin %q", a.Key, a.Bin)
		}
		if (a.NPM != "") == (a.Binary != nil) {
			return fmt.Errorf("acp agent %s: exactly one of npm or binary is required", a.Key)
		}
		if a.NPM != "" {
			if !acpNPMPattern.MatchString(a.NPM) || !strings.HasSuffix(a.NPM, "@"+a.Version) {
				return fmt.Errorf("acp agent %s: npm must be <package>@%s", a.Key, a.Version)
			}
			if !acpIntegrityPattern.MatchString(a.Integrity) {
				return fmt.Errorf("acp agent %s: integrity must be sha512-<base64>", a.Key)
			}
			if !httpsURL(a.Registry) {
				return fmt.Errorf("acp agent %s: registry must be an https URL", a.Key)
			}
			if len(a.PlatformPackages) > 8 {
				return fmt.Errorf("acp agent %s: too many platform packages", a.Key)
			}
			for _, pp := range a.PlatformPackages {
				if !acpNPMPattern.MatchString(pp.NPM) {
					return fmt.Errorf("acp agent %s: invalid platform npm package %q", a.Key, pp.NPM)
				}
				if !acpIntegrityPattern.MatchString(pp.Integrity) {
					return fmt.Errorf("acp agent %s: platform package %s integrity must be sha512-<base64>", a.Key, pp.NPM)
				}
			}
			continue
		}
		if len(a.PlatformPackages) > 0 {
			return fmt.Errorf("acp agent %s: platform_packages is only allowed for npm packages", a.Key)
		}
		if !httpsURL(a.Binary.URL) {
			return fmt.Errorf("acp agent %s: binary url must be an https URL", a.Key)
		}
		if a.Binary.SHA256 == "" && a.Binary.SHA512 == "" {
			return fmt.Errorf("acp agent %s: sha256 or sha512 is required", a.Key)
		}
		if a.Binary.SHA256 != "" && !acpSHA256Pattern.MatchString(a.Binary.SHA256) {
			return fmt.Errorf("acp agent %s: sha256 must be 64 lowercase hex characters", a.Key)
		}
		if a.Binary.SHA512 != "" && !acpSHA512Pattern.MatchString(a.Binary.SHA512) {
			return fmt.Errorf("acp agent %s: sha512 must be 128 lowercase hex characters", a.Key)
		}
		if !relativeInside(a.Binary.Command) {
			return fmt.Errorf("acp agent %s: command must be a relative path", a.Key)
		}
	}
	return nil
}

func httpsURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

func relativeInside(p string) bool {
	if p == "" || len(p) > 256 || path.IsAbs(p) || strings.ContainsAny(p, "\\\x00") {
		return false
	}
	clean := path.Clean(p)
	return clean == p && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../")
}

type acpRunner func(ctx context.Context, dir string, name string, args ...string) error

type ACPInstaller struct {
	Root string
	Run  acpRunner
	HTTP *http.Client
}

type acpReceiptFile struct {
	Version         string   `json:"version"`
	Source          string   `json:"source"`
	Digest          string   `json:"digest"`
	PlatformDigests []string `json:"platform_digests,omitempty"`
	Entry           string   `json:"entry"`
}

func binaryReceiptDigest(b ACPBinary) string {
	switch {
	case b.SHA256 != "" && b.SHA512 != "":
		return "sha256-" + b.SHA256 + ";sha512-" + b.SHA512
	case b.SHA512 != "":
		return "sha512-" + b.SHA512
	default:
		return "sha256-" + b.SHA256
	}
}

func receiptFor(in ACPInstall) acpReceiptFile {
	if in.Binary != nil {
		return acpReceiptFile{Version: in.Version, Source: in.Binary.URL, Digest: binaryReceiptDigest(*in.Binary)}
	}
	r := acpReceiptFile{Version: in.Version, Source: "npm:" + in.NPM, Digest: in.Integrity}
	if len(in.PlatformPackages) > 0 {
		r.PlatformDigests = make([]string, 0, len(in.PlatformPackages))
		for _, pp := range in.PlatformPackages {
			r.PlatformDigests = append(r.PlatformDigests, pp.NPM+"="+pp.Integrity)
		}
		slices.Sort(r.PlatformDigests)
	}
	return r
}

const maxConcurrentACPInstalls = 4

func (i *ACPInstaller) InstallAll(ctx context.Context, in []ACPInstall) []ACPInstallResult {
	out := make([]ACPInstallResult, len(in))
	if len(in) <= 1 {
		for idx, a := range in {
			out[idx] = i.installOne(ctx, a)
		}
		return out
	}
	sem := make(chan struct{}, maxConcurrentACPInstalls)
	var wg sync.WaitGroup
	for idx, a := range in {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, a ACPInstall) {
			defer wg.Done()
			defer func() { <-sem }()
			out[idx] = i.installOne(ctx, a)
		}(idx, a)
	}
	wg.Wait()
	return out
}

func (i *ACPInstaller) installOne(ctx context.Context, a ACPInstall) ACPInstallResult {
	cached, err := i.Install(ctx, a)
	r := ACPInstallResult{Key: a.Key, Version: a.Version, OK: err == nil, Cached: cached}
	if err != nil {
		r.Error = shortError(err)
	}
	return r
}

func shortError(err error) string {
	msg := strings.TrimSpace(err.Error())
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}

func (i *ACPInstaller) Install(ctx context.Context, in ACPInstall) (bool, error) {
	if err := ValidateACPInstalls([]ACPInstall{in}); err != nil {
		return false, err
	}
	dir := filepath.Join(i.Root, in.Key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	removeStaleInstalls(dir)
	want := receiptFor(in)
	verDir := filepath.Join(dir, in.Version)
	if installedMatches(verDir, want) {
		return true, switchCurrent(dir, in.Version)
	}
	tmp, err := os.MkdirTemp(dir, ".install-")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	stage := filepath.Join(tmp, "stage")
	if err := os.Mkdir(stage, 0o700); err != nil {
		return false, err
	}
	var entry string
	if in.Binary != nil {
		entry, err = i.installBinary(ctx, tmp, stage, *in.Binary)
	} else {
		entry, err = i.installNPM(ctx, tmp, stage, in)
	}
	if err != nil {
		return false, err
	}
	if err := os.Symlink(entry, filepath.Join(stage, acpEntry)); err != nil {
		return false, err
	}
	want.Entry = entry
	b, err := json.Marshal(want)
	if err != nil {
		return false, err
	}
	if err := os.WriteFile(filepath.Join(stage, acpReceipt), b, 0o600); err != nil {
		return false, err
	}
	if err := os.RemoveAll(verDir); err != nil {
		return false, err
	}
	if err := os.Rename(stage, verDir); err != nil {
		return false, err
	}
	return false, switchCurrent(dir, in.Version)
}

func installedMatches(verDir string, want acpReceiptFile) bool {
	b, err := os.ReadFile(filepath.Join(verDir, acpReceipt)) //nolint:gosec // 安装目录内的固定文件
	if err != nil {
		return false
	}
	var got acpReceiptFile
	if json.Unmarshal(b, &got) != nil || got.Version != want.Version || got.Source != want.Source || got.Digest != want.Digest || !slices.Equal(got.PlatformDigests, want.PlatformDigests) {
		return false
	}
	st, err := os.Stat(filepath.Join(verDir, acpEntry))
	return err == nil && st.Mode().IsRegular()
}

func removeStaleInstalls(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".install-") || e.Name() == ".current-tmp" {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

func switchCurrent(dir, version string) error {
	link := filepath.Join(dir, "current")
	cur, _ := os.Readlink(link)
	if cur != version {
		if cur != "" {
			if err := replaceLink(dir, "previous", cur); err != nil {
				return err
			}
		}
		if err := replaceLink(dir, "current", version); err != nil {
			return err
		}
	}
	prev, _ := os.Readlink(filepath.Join(dir, "previous"))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if name == "current" || name == "previous" || name == version || name == prev || strings.HasPrefix(name, ".") {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

func replaceLink(dir, name, target string) error {
	tmp := filepath.Join(dir, ".current-tmp")
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, name))
}

func (i *ACPInstaller) run(ctx context.Context, dir, name string, args ...string) error {
	if i.Run != nil {
		return i.Run(ctx, dir, name, args...)
	}
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // 固定命令，参数已校验
	cmd.Dir = dir
	// external: Tightens npm retry/timeout defaults (10s+60s / 5m) so default-deny egress does not stall cold start by ~2m.
	cmd.Env = append(os.Environ(),
		"npm_config_update_notifier=false",
		"npm_config_fund=false",
		"npm_config_audit=false",
		"npm_config_progress=false",
		"npm_config_prefer_offline=true",
		"npm_config_fetch_retries=1",
		"npm_config_fetch_retry_mintimeout=1000",
		"npm_config_fetch_retry_maxtimeout=3000",
		"npm_config_fetch_timeout=20000",
	)
	stderr := &tailBuffer{max: npmStderrTail}
	cmd.Stderr = stderr
	cmd.Stdout = io.Discard
	if err := cmd.Run(); err != nil {
		err = commandError(name, args, err)
		if code := npmErrorCode(stderr.buf); code != "" {
			err = fmt.Errorf("%w (npm error code %s)", err, code)
		}
		return err
	}
	return nil
}

const npmStderrTail = 16 << 10

// external: npm 10+ prints "npm error code X", while older npm prints "npm ERR! code X".
var npmErrorCodeLine = regexp.MustCompile(`(?m)^npm (?:error|ERR!) code ([A-Z][A-Z0-9_]{1,39})\s*$`)

func npmErrorCode(stderr []byte) string {
	m := npmErrorCodeLine.FindAllSubmatch(stderr, -1)
	if len(m) == 0 {
		return ""
	}
	return string(m[len(m)-1][1])
}

type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

func (i *ACPInstaller) installNPM(ctx context.Context, tmp, stage string, in ACPInstall) (string, error) {
	pack, cache := filepath.Join(tmp, "pack"), filepath.Join(tmp, "cache")
	if err := os.Mkdir(pack, 0o700); err != nil {
		return "", err
	}
	packAndVerify := func(pctx context.Context, subDir, spec, wantIntegrity, label string) (string, error) {
		dest := pack
		if subDir != "" {
			dest = filepath.Join(pack, subDir)
			if err := os.Mkdir(dest, 0o700); err != nil {
				return "", err
			}
		}
		if err := i.run(pctx, tmp, "npm", "pack", spec, "--registry", in.Registry, "--pack-destination", dest,
			"--cache", cache, "--ignore-scripts", "--loglevel=error"); err != nil {
			return "", err
		}
		tarballs, err := filepath.Glob(filepath.Join(dest, "*.tgz"))
		if err != nil || len(tarballs) != 1 {
			return "", fmt.Errorf("npm pack %s produced %d tarballs", label, len(tarballs))
		}
		got, err := fileDigest(tarballs[0], sha512.New(), maxACPDownload)
		if err != nil {
			return "", err
		}
		if integrity := "sha512-" + base64.StdEncoding.EncodeToString(got); integrity != wantIntegrity {
			return "", fmt.Errorf("%s integrity mismatch: the registry served %s", label, integrity)
		}
		return tarballs[0], nil
	}

	installArgs := []string{
		"install", "--prefix", stage, "--registry", in.Registry, "--cache", cache,
		"--ignore-scripts", "--no-audit", "--no-fund", "--no-save", "--omit=dev", "--loglevel=error",
	}
	var installTarballs []string
	if len(in.PlatformPackages) == 0 {
		mainTarball, err := packAndVerify(ctx, "", in.NPM, in.Integrity, "package")
		if err != nil {
			return "", err
		}
		installTarballs = []string{mainTarball}
	} else {
		type packTask struct {
			subDir        string
			spec          string
			wantIntegrity string
			label         string
		}
		tasks := make([]packTask, 0, 1+len(in.PlatformPackages))
		tasks = append(tasks, packTask{subDir: "", spec: in.NPM, wantIntegrity: in.Integrity, label: "package"})
		for idx, pp := range in.PlatformPackages {
			tasks = append(tasks, packTask{
				subDir:        fmt.Sprintf("plat-%d", idx),
				spec:          pp.NPM,
				wantIntegrity: pp.Integrity,
				label:         "platform package " + pp.NPM,
			})
		}
		installTarballs = make([]string, len(tasks))
		errs := make([]error, len(tasks))
		packCtx, packCancel := context.WithCancel(ctx)
		defer packCancel()
		var (
			firstErrOnce     sync.Once
			firstErr         error
			internalCanceled atomic.Bool
		)
		sem := make(chan struct{}, min(len(tasks), maxConcurrentACPInstalls))
		var wg sync.WaitGroup
		for idx, task := range tasks {
			wg.Add(1)
			go func(idx int, task packTask) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-packCtx.Done():
					errs[idx] = packCtx.Err()
					return
				}
				tb, err := packAndVerify(packCtx, task.subDir, task.spec, task.wantIntegrity, task.label)
				installTarballs[idx] = tb
				errs[idx] = err
				if err != nil {
					firstErrOnce.Do(func() {
						firstErr = err
						internalCanceled.Store(true)
						packCancel()
					})
				}
			}(idx, task)
		}
		wg.Wait()
		if ctx.Err() == nil && internalCanceled.Load() && firstErr != nil {
			return "", firstErr
		}
		for _, err := range errs {
			if err != nil {
				return "", err
			}
		}
		installArgs = append(installArgs, "--omit=optional")
	}
	installArgs = append(installArgs, installTarballs...)
	if err := i.run(ctx, tmp, "npm", installArgs...); err != nil {
		return "", err
	}
	name := in.NPM[:strings.LastIndex(in.NPM, "@")]
	return npmEntry(stage, name, in.Bin)
}

func npmEntry(stage, pkg, prefer string) (string, error) {
	b, err := os.ReadFile(filepath.Join(stage, "node_modules", filepath.FromSlash(pkg), "package.json")) //nolint:gosec // 安装目录内
	if err != nil {
		return "", fmt.Errorf("installed package %s not found: %w", pkg, err)
	}
	var meta struct {
		Bin json.RawMessage `json:"bin"`
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		return "", fmt.Errorf("decode package.json of %s: %w", pkg, err)
	}
	var bin string
	var single string
	if json.Unmarshal(meta.Bin, &single) == nil && single != "" {
		bin = path.Base(pkg)
	} else {
		var bins map[string]string
		if json.Unmarshal(meta.Bin, &bins) != nil || len(bins) == 0 {
			return "", fmt.Errorf("package %s has no command", pkg)
		}
		switch _, ok := bins[prefer]; {
		case prefer != "" && ok:
			bin = prefer
		case len(bins) == 1:
			for k := range bins {
				bin = k
			}
		default:
			return "", fmt.Errorf("package %s has several commands and none is %q", pkg, prefer)
		}
	}
	if !acpBinPattern.MatchString(bin) {
		return "", fmt.Errorf("package %s has an invalid command name", pkg)
	}
	entry := "node_modules/.bin/" + bin
	if _, err := os.Stat(filepath.Join(stage, filepath.FromSlash(entry))); err != nil {
		return "", fmt.Errorf("command %s was not installed: %w", bin, err)
	}
	return entry, nil
}

func fileDigest(p string, h hash.Hash, limit int64) ([]byte, error) {
	f, err := os.Open(p) //nolint:gosec // 安装目录内的临时文件
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	n, err := io.Copy(h, io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if n > limit {
		return nil, errors.New("package is too large")
	}
	return h.Sum(nil), nil
}

type acpDownloadTransport struct {
	base          http.RoundTripper
	baseTransport *http.Transport
}

func (t acpDownloadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := validateACPDownloadURL(req.URL); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	return t.base.RoundTrip(req)
}

func validateACPDownloadURL(u *url.URL) error {
	if u == nil || !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("%w: download target must use https", egress.ErrForbiddenDestination)
	}
	if err := egress.CheckURL(u); err != nil {
		return err
	}
	if egresspolicy.IsLoopbackHost(u.Hostname()) {
		return fmt.Errorf("%w: download target loopback address is not allowed", egress.ErrForbiddenDestination)
	}
	return nil
}

func newDefaultACPHTTPClient() *http.Client {
	base := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConnsPerHost:   16,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
	}
	return &http.Client{
		Transport:     acpDownloadTransport{base: egress.GuardDNSNoLoopbackTransport(base, nil), baseTransport: base},
		CheckRedirect: checkACPDownloadRedirect,
	}
}

var defaultACPHTTPClient = newDefaultACPHTTPClient()

func checkACPDownloadRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return validateACPDownloadURL(req.URL)
}

func (i *ACPInstaller) client() *http.Client {
	if i.HTTP != nil {
		return i.HTTP
	}
	return defaultACPHTTPClient
}

type artifactDownloadError struct{ cause error }

func (e *artifactDownloadError) Error() string { return "artifact download failed" }

func (e *artifactDownloadError) Unwrap() error { return e.cause }

func (i *ACPInstaller) installBinary(ctx context.Context, tmp, stage string, b ACPBinary) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.URL, nil)
	if err != nil {
		return "", err
	}
	resp, err := i.client().Do(req)
	if err != nil {
		return "", fmt.Errorf("download: %w", &artifactDownloadError{cause: err})
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	download := filepath.Join(tmp, "download")
	f, err := os.OpenFile(download, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600) //nolint:gosec // 临时目录内
	if err != nil {
		return "", err
	}
	writers := []io.Writer{f}
	var h256, h512 hash.Hash
	if b.SHA256 != "" {
		h256 = sha256.New()
		writers = append(writers, h256)
	}
	if b.SHA512 != "" {
		h512 = sha512.New()
		writers = append(writers, h512)
	}
	n, err := io.Copy(io.MultiWriter(writers...), io.LimitReader(resp.Body, maxACPDownload+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("download: %w", err)
	}
	if n > maxACPDownload {
		return "", errors.New("download is too large")
	}
	if h256 != nil {
		if got := hex.EncodeToString(h256.Sum(nil)); got != b.SHA256 {
			return "", fmt.Errorf("sha256 mismatch: downloaded %s", got)
		}
	}
	if h512 != nil {
		if got := hex.EncodeToString(h512.Sum(nil)); got != b.SHA512 {
			return "", fmt.Errorf("sha512 mismatch: downloaded %s", got)
		}
	}
	u, _ := url.Parse(b.URL)
	name := strings.ToLower(u.Path)
	switch {
	case strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tgz"):
		err = untarGz(download, stage)
	case strings.HasSuffix(name, ".zip"):
		err = unzip(download, stage)
	default:
		dst := filepath.Join(stage, filepath.FromSlash(b.Command))
		if err = os.MkdirAll(filepath.Dir(dst), 0o700); err == nil {
			err = os.Rename(download, dst)
		}
	}
	if err != nil {
		return "", fmt.Errorf("unpack: %w", err)
	}
	root, err := os.OpenRoot(stage)
	if err != nil {
		return "", fmt.Errorf("open install directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	cmd := filepath.FromSlash(b.Command)
	st, err := root.Lstat(cmd)
	if err != nil || !st.Mode().IsRegular() {
		return "", fmt.Errorf("command %s is not a file in the package", b.Command)
	}
	f, err = root.Open(cmd)
	if err != nil {
		return "", fmt.Errorf("open installed command: %w", err)
	}
	if err := errors.Join(f.Chmod(0o700), f.Close()); err != nil {
		return "", err
	}
	return b.Command, nil
}

func safeTarget(stage, name string) (string, error) {
	name = strings.TrimPrefix(filepath.ToSlash(name), "./")
	if name == "" || name == "." {
		return "", nil
	}
	if !relativeInside(strings.TrimSuffix(name, "/")) {
		return "", fmt.Errorf("archive entry %q escapes the install directory", name)
	}
	return filepath.Join(stage, filepath.FromSlash(strings.TrimSuffix(name, "/"))), nil
}

func untarGz(src, stage string) error {
	root, err := os.OpenRoot(stage)
	if err != nil {
		return fmt.Errorf("open install directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	f, err := os.Open(src) //nolint:gosec // 临时目录内
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	copyBuf := make([]byte, 32*1024)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		dst, err := safeTarget(".", h.Name)
		if err != nil {
			return err
		}
		if dst == "" {
			continue
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(dst, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := writeEntry(root, dst, tr, h.FileInfo().Mode(), copyBuf); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if h.Linkname == "" || path.IsAbs(h.Linkname) || strings.ContainsAny(h.Linkname, "\\\x00") {
				return fmt.Errorf("archive link %q escapes the install directory", h.Name)
			}
			rel := path.Join(path.Dir(filepath.ToSlash(dst)), h.Linkname) //nolint:gosec // 下一行校验链接目标不越出 stage
			if !relativeInside(rel) {
				return fmt.Errorf("archive link %q escapes the install directory", h.Name)
			}
			if err := root.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return err
			}
			if err := root.Symlink(h.Linkname, dst); err != nil {
				return err
			}
		default:
		}
	}
}

func unzip(src, stage string) error {
	root, err := os.OpenRoot(stage)
	if err != nil {
		return fmt.Errorf("open install directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	zr, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()
	copyBuf := make([]byte, 32*1024)
	for _, zf := range zr.File {
		dst, err := safeTarget(".", zf.Name)
		if err != nil {
			return err
		}
		if dst == "" {
			continue
		}
		mode := zf.Mode()
		switch {
		case mode.IsDir():
			if err := root.MkdirAll(dst, 0o700); err != nil {
				return err
			}
		case mode.IsRegular():
			rc, err := zf.Open()
			if err != nil {
				return err
			}
			err = writeEntry(root, dst, rc, mode, copyBuf)
			_ = rc.Close()
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("archive entry %q is not a regular file", zf.Name)
		}
	}
	return nil
}

func writeEntry(root *os.Root, dst string, r io.Reader, mode os.FileMode, copyBuf []byte) error {
	if err := root.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	perm := os.FileMode(0o600)
	if mode&0o111 != 0 {
		perm = 0o700
	}
	f, err := root.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	n, err := io.CopyBuffer(f, io.LimitReader(r, maxACPDownload+1), copyBuf)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxACPDownload {
		err = errors.New("archive entry is too large")
	}
	return err
}

func InstallACPFromStdin(ctx context.Context, home string) error {
	var in []ACPInstall
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&in); err != nil {
		return fmt.Errorf("decode acp installs: %w", err)
	}
	if err := ValidateACPInstalls(in); err != nil {
		return err
	}
	i := &ACPInstaller{Root: filepath.Join(home, filepath.FromSlash(ACPRoot))}
	return json.NewEncoder(os.Stdout).Encode(i.InstallAll(ctx, in))
}

type cliInstallPayload struct {
	Installs []ACPInstall `json:"installs"`
	Sync     bool         `json:"sync,omitempty"`
}

func (i *ACPInstaller) SyncAll(ctx context.Context, in []ACPInstall, sync bool) []ACPInstallResult {
	if sync {
		desired := make(map[string]string, len(in))
		for _, a := range in {
			desired[a.Key] = a.Version
		}
		if entries, err := os.ReadDir(i.Root); err == nil {
			for _, e := range entries {
				if _, ok := desired[e.Name()]; !ok {
					_ = os.RemoveAll(filepath.Join(i.Root, e.Name()))
				}
			}
		}
	}
	return i.InstallAll(ctx, in)
}

func InstallCLIFromStdin(ctx context.Context, home string) error {
	var payload cliInstallPayload
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&payload); err != nil {
		return fmt.Errorf("decode cli installs: %w", err)
	}
	if err := ValidateACPInstalls(payload.Installs); err != nil {
		return err
	}
	i := &ACPInstaller{Root: filepath.Join(home, filepath.FromSlash(CLIRoot))}
	return json.NewEncoder(os.Stdout).Encode(i.SyncAll(ctx, payload.Installs, payload.Sync))
}

func acpProxyEnv(env map[string]string) []string {
	var extra []string
	for k, v := range env {
		if acpEnvAllowed[k] {
			extra = append(extra, k+"="+v)
		}
	}
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"} {
		if v := env[k]; v != "" && env[strings.ToLower(k)] == "" {
			extra = append(extra, strings.ToLower(k)+"="+v)
		}
	}
	if p := env["HTTPS_PROXY"]; p != "" {
		extra = append(extra, "npm_config_https_proxy="+p)
	}
	if p := env["HTTP_PROXY"]; p != "" {
		extra = append(extra, "npm_config_proxy="+p)
	}
	return extra
}

var acpEnvAllowed = map[string]bool{
	"HTTPS_PROXY": true, "HTTP_PROXY": true, "NO_PROXY": true, "https_proxy": true, "http_proxy": true, "no_proxy": true,
}

func (a *AgentExec) runInstallCommand(ctx context.Context, subcommand string, in []ACPInstall, payload any, env map[string]string) []ACPInstallResult {
	extra := acpProxyEnv(env)
	fail := func(err error) []ACPInstallResult {
		out := make([]ACPInstallResult, 0, len(in))
		for _, x := range in {
			out = append(out, ACPInstallResult{Key: x.Key, Version: x.Version, Error: shortError(err)})
		}
		return out
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return fail(err)
	}
	out, err := a.runEnv(ctx, ACPInstallTimeout, extra, b, a.Self, subcommand)
	if err != nil {
		return fail(err)
	}
	var res []ACPInstallResult
	if err := json.Unmarshal(lastJSON(out), &res); err != nil {
		return fail(fmt.Errorf("%s output: %w", subcommand, err))
	}
	return res
}

func (a *AgentExec) InstallACP(ctx context.Context, in []ACPInstall, env map[string]string) []ACPInstallResult {
	if len(in) == 0 {
		return nil
	}
	return a.runInstallCommand(ctx, "install-acp", in, in, env)
}

func (a *AgentExec) InstallCLI(ctx context.Context, in []ACPInstall, sync bool, env map[string]string) []ACPInstallResult {
	if len(in) == 0 && !sync {
		return nil
	}
	return a.runInstallCommand(ctx, "install-cli", in, cliInstallPayload{Installs: in, Sync: sync}, env)
}

func ListInstalledCLIOverrides(home string) []string {
	root := filepath.Join(home, filepath.FromSlash(CLIRoot))
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var keys []string
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		entry := filepath.Join(root, name, "current", acpEntry)
		if info, serr := os.Stat(entry); serr == nil && !info.IsDir() && info.Mode()&0o111 != 0 { //nolint:gosec // 仅探测固定通道 C 覆盖目录入口
			keys = append(keys, name)
		}
	}
	slices.Sort(keys)
	return keys
}

func ListCLIOverridesCommand(home string) error {
	keys := ListInstalledCLIOverrides(home)
	if keys == nil {
		keys = []string{}
	}
	return json.NewEncoder(os.Stdout).Encode(keys)
}

func (a *AgentExec) ListCLIOverrides(ctx context.Context) ([]string, error) {
	out, err := a.run(ctx, nil, a.Self, "list-cli-overrides")
	if err != nil {
		return nil, err
	}
	var keys []string
	if err := json.Unmarshal(lastJSON(out), &keys); err != nil {
		return nil, fmt.Errorf("list-cli-overrides output: %w", err)
	}
	return keys, nil
}

type verifyInstallsPayload struct {
	ACP     []ACPInstall `json:"acp,omitempty"`
	CLI     []ACPInstall `json:"cli,omitempty"`
	SyncCLI bool         `json:"sync_cli,omitempty"`
}

type verifyInstallsOutput struct {
	Matched bool `json:"matched"`
}

func verifyInstallEntry(root string, in ACPInstall) bool {
	dir := filepath.Join(root, in.Key)
	cur, err := os.Readlink(filepath.Join(dir, "current"))
	if err != nil || cur != in.Version {
		return false
	}
	verDir := filepath.Join(dir, in.Version)
	verInfo, err := os.Lstat(verDir)
	if err != nil || !verInfo.IsDir() || verInfo.Mode()&os.ModeSymlink != 0 {
		return false
	}
	if !installedMatches(verDir, receiptFor(in)) {
		return false
	}
	entryPath := filepath.Join(verDir, acpEntry)
	st, err := os.Stat(entryPath)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
		return false
	}
	curEntry, err := os.Stat(filepath.Join(dir, "current", acpEntry))
	return err == nil && curEntry.Mode().IsRegular() && curEntry.Mode().Perm()&0o111 != 0
}

func VerifyInstalls(home string, acp, cli []ACPInstall, syncCLI bool) bool {
	acpRoot := filepath.Join(home, filepath.FromSlash(ACPRoot))
	for _, a := range acp {
		if !verifyInstallEntry(acpRoot, a) {
			return false
		}
	}
	cliRoot := filepath.Join(home, filepath.FromSlash(CLIRoot))
	for _, c := range cli {
		if !verifyInstallEntry(cliRoot, c) {
			return false
		}
	}
	if syncCLI {
		desired := make(map[string]struct{}, len(cli))
		for _, c := range cli {
			desired[c.Key] = struct{}{}
		}
		entries, err := os.ReadDir(cliRoot)
		if errors.Is(err, os.ErrNotExist) {
			return len(desired) == 0
		}
		if err != nil {
			return false
		}
		for _, e := range entries {
			if _, ok := desired[e.Name()]; !ok {
				return false
			}
		}
	}
	return true
}

func VerifyInstallsFromStdin(home string) error {
	var payload verifyInstallsPayload
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&payload); err != nil {
		return fmt.Errorf("decode verify installs: %w", err)
	}
	if err := ValidateACPInstalls(payload.ACP); err != nil {
		return err
	}
	if err := ValidateACPInstalls(payload.CLI); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(verifyInstallsOutput{
		Matched: VerifyInstalls(home, payload.ACP, payload.CLI, payload.SyncCLI),
	})
}

func (a *AgentExec) VerifyInstalls(ctx context.Context, acp, cli []ACPInstall, syncCLI bool) (bool, error) {
	b, err := json.Marshal(verifyInstallsPayload{ACP: acp, CLI: cli, SyncCLI: syncCLI})
	if err != nil {
		return false, err
	}
	out, err := a.run(ctx, b, a.Self, "verify-installs")
	if err != nil {
		return false, err
	}
	var res verifyInstallsOutput
	if err := json.Unmarshal(lastJSON(out), &res); err != nil {
		return false, fmt.Errorf("verify-installs output: %w", err)
	}
	return res.Matched, nil
}
