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
	"strings"
	"time"
)

// ACP Agent 的安装（M6 A2，D-074，plan-m6-p2.md 第八节第 3 条）：og-init 以 agent 身份执行 install-acp 子命令，把固定
// 版本的制品安装到持久卷 ~/.opengent/acp/<key>/<version>/，并把 ~/.opengent/acp/<key>/current 指向它。包装脚本
// /opt/opengent/bin/<wrapper> 执行 current/opengent-entry。
//   - npm：先 npm pack 并自行计算 tarball 的 sha512 与 dist.integrity 比对，一致后才 npm install --ignore-scripts
//     （不执行包的安装脚本）；
//   - binary：经 https 下载并校验 sha256，再解压（拒绝越出目录的路径与链接）。
//
// 回执（receipt.json）与请求一致时跳过下载；保留当前与上一版本，其余清理。安装失败只体现在结果中，不阻止 T3 启动。

// ACPRoot 是 ACP Agent 安装目录相对 agent 家目录的路径。
const ACPRoot = ".opengent/acp"

// ACPInstallTimeout 是一次 install-acp 的上限（全部 Agent）；超时的 Agent 本次不出现在 T3 中，下次启动重试。
const ACPInstallTimeout = 5 * time.Minute

// acpEntry 是版本目录中指向可执行文件的符号链接名（包装脚本执行 current/opengent-entry）。
const acpEntry = "opengent-entry"

const acpReceipt = "receipt.json"

// maxACPDownload 是二进制制品与解压后单个文件的大小上限。
const maxACPDownload = 1 << 30

// ACPInstall 是一个 ACP Agent 的安装请求。NPM 与 Binary 二选一。
type ACPInstall struct {
	Key     string `json:"key"`
	Version string `json:"version"`
	// Bin 是 npm 包有多个命令时选用的命令名（通常与包装脚本同名）。
	Bin       string     `json:"bin,omitempty"`
	NPM       string     `json:"npm,omitempty"`
	Integrity string     `json:"integrity,omitempty"`
	Registry  string     `json:"registry,omitempty"`
	Binary    *ACPBinary `json:"binary,omitempty"`
}

// ACPBinary 是本机平台的二进制制品。
type ACPBinary struct {
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
	Command string `json:"command"`
}

// ACPInstallResult 是一个 ACP Agent 的安装结果。Error 只含简短原因（不含输出中的其他内容）。
type ACPInstallResult struct {
	Key     string `json:"key"`
	Version string `json:"version"`
	OK      bool   `json:"ok"`
	// Cached 表示回执一致，本次没有下载。
	Cached bool   `json:"cached,omitempty"`
	Error  string `json:"error,omitempty"`
}

var (
	acpKeyPattern       = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
	acpVersionPattern   = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)
	acpBinPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	acpNPMPattern       = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*@[0-9A-Za-z][0-9A-Za-z.+_-]*$`)
	acpIntegrityPattern = regexp.MustCompile(`^sha512-[A-Za-z0-9+/]{86}==$`)
	acpSHA256Pattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ValidateACPInstalls 校验安装请求：键、版本与路径不能越出安装目录，npm 规格必须精确且带 integrity，下载地址必须是 https。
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
			continue
		}
		if !httpsURL(a.Binary.URL) {
			return fmt.Errorf("acp agent %s: binary url must be an https URL", a.Key)
		}
		if !acpSHA256Pattern.MatchString(a.Binary.SHA256) {
			return fmt.Errorf("acp agent %s: sha256 must be 64 lowercase hex characters", a.Key)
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

// relativeInside 判断 p 是不含 .. 的相对路径。
func relativeInside(p string) bool {
	if p == "" || len(p) > 256 || path.IsAbs(p) || strings.ContainsAny(p, "\\\x00") {
		return false
	}
	clean := path.Clean(p)
	return clean == p && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../")
}

// acpRunner 执行外部命令（npm）；测试中替换为假实现。
type acpRunner func(ctx context.Context, dir string, name string, args ...string) error

// ACPInstaller 安装 ACP Agent（以 agent 身份运行）。
type ACPInstaller struct {
	// Root 是安装目录（~/.opengent/acp）。
	Root string
	// Run 执行 npm；为空时用 exec。
	Run acpRunner
	// HTTP 下载二进制制品；为空时使用读取代理环境变量的默认客户端。
	HTTP *http.Client
}

type acpReceiptFile struct {
	Version string `json:"version"`
	Source  string `json:"source"`
	Digest  string `json:"digest"`
	Entry   string `json:"entry"`
}

func receiptFor(in ACPInstall) acpReceiptFile {
	if in.Binary != nil {
		return acpReceiptFile{Version: in.Version, Source: in.Binary.URL, Digest: "sha256-" + in.Binary.SHA256}
	}
	return acpReceiptFile{Version: in.Version, Source: "npm:" + in.NPM, Digest: in.Integrity}
}

// InstallAll 依次安装；单个 Agent 失败不影响其他 Agent。
func (i *ACPInstaller) InstallAll(ctx context.Context, in []ACPInstall) []ACPInstallResult {
	out := make([]ACPInstallResult, 0, len(in))
	for _, a := range in {
		cached, err := i.Install(ctx, a)
		r := ACPInstallResult{Key: a.Key, Version: a.Version, OK: err == nil, Cached: cached}
		if err != nil {
			r.Error = shortError(err)
		}
		out = append(out, r)
	}
	return out
}

func shortError(err error) string {
	msg := strings.TrimSpace(err.Error())
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}

// Install 安装一个 Agent 并切换 current；回执一致时跳过下载（返回 cached=true）。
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

// installedMatches 判断版本目录已有一致的回执与可用的入口。
func installedMatches(verDir string, want acpReceiptFile) bool {
	b, err := os.ReadFile(filepath.Join(verDir, acpReceipt)) //nolint:gosec // 安装目录内的固定文件
	if err != nil {
		return false
	}
	var got acpReceiptFile
	if json.Unmarshal(b, &got) != nil || got.Version != want.Version || got.Source != want.Source || got.Digest != want.Digest {
		return false
	}
	st, err := os.Stat(filepath.Join(verDir, acpEntry))
	return err == nil && st.Mode().IsRegular()
}

// removeStaleInstalls 删除被中断的安装留下的临时目录。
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

// switchCurrent 原子地把 current 指向 version（原来的 current 记为 previous），然后只保留 current 与 previous。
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

// replaceLink 原子地把 dir/name 替换为指向 target 的符号链接。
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
	cmd.Env = append(os.Environ(), "npm_config_update_notifier=false", "npm_config_fund=false", "npm_config_audit=false")
	// npm 的错误输出可能包含代理认证信息或注册表令牌（例如带凭据的 registry 地址），不能作为安装结果返回；
	// 只从中取出 npm 自己的错误码（ETIMEDOUT、E404、EINTEGRITY 等），否则安装失败时只有 "exit status 1"，无法排障。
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

// npmStderrTail 是保留的 npm 错误输出末尾长度（字节）：错误码行在输出末尾附近，前面可能有大量重试日志。
const npmStderrTail = 16 << 10

// npmErrorCodeLine 匹配 npm 的错误码行：npm 10 起为 "npm error code X"，更早的版本为 "npm ERR! code X"。
var npmErrorCodeLine = regexp.MustCompile(`(?m)^npm (?:error|ERR!) code ([A-Z][A-Z0-9_]{1,39})\s*$`)

// npmErrorCode 返回 npm 错误输出中的错误码（最后一个）；没有时返回空。只取符合格式的错误码，不返回任何自由文本。
func npmErrorCode(stderr []byte) string {
	m := npmErrorCodeLine.FindAllSubmatch(stderr, -1)
	if len(m) == 0 {
		return ""
	}
	return string(m[len(m)-1][1])
}

// tailBuffer 只保留写入内容的最后 max 字节。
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

// installNPM 执行 npm pack、校验 integrity，再从校验过的 tarball 安装（--ignore-scripts）。返回入口相对 stage 的路径。
func (i *ACPInstaller) installNPM(ctx context.Context, tmp, stage string, in ACPInstall) (string, error) {
	pack, cache := filepath.Join(tmp, "pack"), filepath.Join(tmp, "cache")
	if err := os.Mkdir(pack, 0o700); err != nil {
		return "", err
	}
	if err := i.run(ctx, tmp, "npm", "pack", in.NPM, "--registry", in.Registry, "--pack-destination", pack,
		"--cache", cache, "--ignore-scripts", "--loglevel=error"); err != nil {
		return "", err
	}
	tarballs, err := filepath.Glob(filepath.Join(pack, "*.tgz"))
	if err != nil || len(tarballs) != 1 {
		return "", fmt.Errorf("npm pack produced %d tarballs", len(tarballs))
	}
	got, err := fileDigest(tarballs[0], sha512.New(), maxACPDownload)
	if err != nil {
		return "", err
	}
	if integrity := "sha512-" + base64.StdEncoding.EncodeToString(got); integrity != in.Integrity {
		return "", fmt.Errorf("integrity mismatch: the registry served %s", integrity)
	}
	if err := i.run(ctx, tmp, "npm", "install", "--prefix", stage, "--registry", in.Registry, "--cache", cache,
		"--ignore-scripts", "--no-audit", "--no-fund", "--no-save", "--omit=dev", "--loglevel=error", tarballs[0]); err != nil {
		return "", err
	}
	name := in.NPM[:strings.LastIndex(in.NPM, "@")]
	return npmEntry(stage, name, in.Bin)
}

// npmEntry 读取已安装包的 bin 字段，返回 node_modules/.bin 下的命令（相对 stage）。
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

func (i *ACPInstaller) client() *http.Client {
	if i.HTTP != nil {
		return i.HTTP
	}
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 30 * time.Second}}
}

// artifactDownloadError 保留网络错误链，但不把可能带签名或令牌的 URL 写入安装结果与日志。
type artifactDownloadError struct{ cause error }

// Error 返回不含下载地址的固定说明。
func (e *artifactDownloadError) Error() string { return "artifact download failed" }

// Unwrap 保留取消、超时等错误的可判定性。
func (e *artifactDownloadError) Unwrap() error { return e.cause }

// installBinary 下载并校验 sha256，再解压到 stage。返回入口相对 stage 的路径。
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
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxACPDownload+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("download: %w", err)
	}
	if n > maxACPDownload {
		return "", errors.New("download is too large")
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != b.SHA256 {
		return "", fmt.Errorf("sha256 mismatch: downloaded %s", got)
	}
	u, _ := url.Parse(b.URL) // 已校验
	name := strings.ToLower(u.Path)
	switch {
	case strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tgz"):
		err = untarGz(download, stage)
	case strings.HasSuffix(name, ".zip"):
		err = unzip(download, stage)
	default:
		// 单个可执行文件：直接放到命令路径。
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

// safeTarget 返回归档条目在 stage 中的路径；越出 stage 的条目返回错误。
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
			if err := writeEntry(root, dst, tr, h.FileInfo().Mode()); err != nil {
				return err
			}
		case tar.TypeSymlink:
			// 链接目标必须仍在 stage 内（相对链接）。
			rel := path.Join(path.Dir(strings.TrimPrefix(filepath.ToSlash(h.Name), "./")), h.Linkname) //nolint:gosec // 下一行校验链接目标不越出 stage
			if path.IsAbs(h.Linkname) || !relativeInside(rel) {
				return fmt.Errorf("archive link %q escapes the install directory", h.Name)
			}
			if err := root.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return err
			}
			if err := root.Symlink(h.Linkname, dst); err != nil {
				return err
			}
		default:
			// 其他类型（硬链接、设备文件等）不需要，跳过。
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
			err = writeEntry(root, dst, rc, mode)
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

// writeEntry 通过根目录句柄写入，链接链的实际目标也必须留在安装目录内。
func writeEntry(root *os.Root, dst string, r io.Reader, mode os.FileMode) error {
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
	n, err := io.Copy(f, io.LimitReader(r, maxACPDownload+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxACPDownload {
		err = errors.New("archive entry is too large")
	}
	return err
}

// InstallACPFromStdin 是 install-acp 子命令（以 agent 身份运行）：从标准输入读取安装请求，在标准输出打印结果（JSON 数组）。
// 代理等环境变量由 og-init 设置（AgentExec.InstallACP）。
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

// acpEnvAllowed 是传给 install-acp 的环境变量：只有代理设置（npm 与下载经实例的出站代理访问）。
var acpEnvAllowed = map[string]bool{
	"HTTPS_PROXY": true, "HTTP_PROXY": true, "NO_PROXY": true, "https_proxy": true, "http_proxy": true, "no_proxy": true,
}

// InstallACP 以 agent 身份执行 install-acp 子命令（最长 ACPInstallTimeout）。env 中只有代理变量会传给子命令；
// HTTPS_PROXY 同时设置为 npm 的 https-proxy。子命令整体失败（超时等）时每个 Agent 都返回失败结果。
func (a *AgentExec) InstallACP(ctx context.Context, in []ACPInstall, env map[string]string) []ACPInstallResult {
	if len(in) == 0 {
		return nil
	}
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
	fail := func(err error) []ACPInstallResult {
		out := make([]ACPInstallResult, 0, len(in))
		for _, x := range in {
			out = append(out, ACPInstallResult{Key: x.Key, Version: x.Version, Error: shortError(err)})
		}
		return out
	}
	b, err := json.Marshal(in)
	if err != nil {
		return fail(err)
	}
	out, err := a.runEnv(ctx, ACPInstallTimeout, extra, b, a.Self, "install-acp")
	if err != nil {
		return fail(err)
	}
	var res []ACPInstallResult
	if err := json.Unmarshal(lastJSON(out), &res); err != nil {
		return fail(fmt.Errorf("install-acp output: %w", err))
	}
	return res
}
