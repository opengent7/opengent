package magpieplugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

var (
	ErrRuntimeUnavailable = errors.New("no bun or node runtime available for magpie provider plugins")
	ErrInstallFailed      = errors.New("failed to install magpie provider plugin")
	ErrDigestMismatch     = errors.New("magpie provider plugin integrity digest mismatch")
)

var installSlotLocks [64]sync.Mutex

func lockInstallSlot(pkgDir string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(pkgDir))
	mu := &installSlotLocks[h.Sum32()%uint32(len(installSlotLocks))]
	mu.Lock()
	return mu.Unlock
}

type InstallOptions struct {
	SandboxMode     string
	Production      bool
	Logger          *slog.Logger
	ExpectedDigests []string
}

type RuntimeKind string

const (
	RuntimeBun  RuntimeKind = "bun"
	RuntimeNode RuntimeKind = "node"
)

type Runtime struct {
	Kind    RuntimeKind
	Exec    string
	NPMExec string
}

func runtimeRunnable(execPath string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, execPath, "--version").Run() == nil
}

func ResolveRuntime(configured string) (Runtime, error) {
	if configured = strings.TrimSpace(configured); configured != "" {
		path, err := exec.LookPath(configured)
		if err != nil {
			return Runtime{}, fmt.Errorf("%w: %s", ErrRuntimeUnavailable, configured)
		}
		base := strings.ToLower(filepath.Base(path))
		if strings.Contains(base, "bun") {
			return Runtime{Kind: RuntimeBun, Exec: path}, nil
		}
		npmPath, _ := exec.LookPath("npm")
		return Runtime{Kind: RuntimeNode, Exec: path, NPMExec: npmPath}, nil
	}
	if bunPath, err := exec.LookPath("bun"); err == nil && runtimeRunnable(bunPath) {
		return Runtime{Kind: RuntimeBun, Exec: bunPath}, nil
	}
	if nodePath, err := exec.LookPath("node"); err == nil && runtimeRunnable(nodePath) {
		npmPath, _ := exec.LookPath("npm")
		return Runtime{Kind: RuntimeNode, Exec: nodePath, NPMExec: npmPath}, nil
	}
	return Runtime{}, ErrRuntimeUnavailable
}

type InstalledPackage struct {
	Spec            string
	TargetDir       string
	ModulesDir      string
	PackageName     string
	ResolvedVersion string
	PackageDigest   string
	IntegritySHA256 string
	IntegritySHA384 string
	IntegritySHA512 string
}

func (p InstalledPackage) MatchesDigest(expected string) bool {
	want := strings.TrimSpace(expected)
	if want == "" {
		return false
	}
	for _, cand := range []string{p.PackageDigest, p.IntegritySHA256, p.IntegritySHA384, p.IntegritySHA512} {
		if cand != "" && domain.EqualPluginIntegrityDigest(want, cand) {
			return true
		}
	}
	return false
}

func (p InstalledPackage) MatchAnyDigest(expected string, expectedList []string) (string, bool) {
	if e := strings.TrimSpace(expected); e != "" {
		if p.MatchesDigest(e) {
			return e, true
		}
	}
	for _, raw := range expectedList {
		if e := strings.TrimSpace(raw); e != "" && p.MatchesDigest(e) {
			return e, true
		}
	}
	return "", false
}

func hasAnyExpectedDigest(expected string, expectedList []string) bool {
	if strings.TrimSpace(expected) != "" {
		return true
	}
	for _, raw := range expectedList {
		if strings.TrimSpace(raw) != "" {
			return true
		}
	}
	return false
}

const installTimeout = 90 * time.Second

func sanitizedEnv(workDir string, allowLoopback bool, proxyURL, proxyUnix, proxyToken string) []string {
	var pathVal string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "PATH=") {
			pathVal = kv
			break
		}
	}
	if pathVal == "" {
		pathVal = "PATH=/usr/local/bin:/usr/bin:/bin"
	}
	env := []string{
		pathVal,
		"HOME=" + workDir,
		"TMPDIR=" + workDir,
		"NODE_ENV=production",
		"NPM_CONFIG_UPDATE_NOTIFIER=false",
		"NPM_CONFIG_FUND=false",
		"NPM_CONFIG_AUDIT=false",
		"DO_NOT_TRACK=1",
	}
	if allowLoopback {
		env = append(env, "OPENGENT_PLUGIN_ALLOW_LOOPBACK=1")
	}
	if proxyUnix != "" && proxyToken != "" {
		env = append(env, "OPENGENT_EGRESS_PROXY_UNIX="+proxyUnix, "OPENGENT_EGRESS_PROXY_TOKEN="+proxyToken)
	} else if proxyURL != "" && proxyToken != "" {
		env = append(env, "OPENGENT_EGRESS_PROXY_URL="+proxyURL, "OPENGENT_EGRESS_PROXY_TOKEN="+proxyToken)
	}
	return env
}

func Install(ctx context.Context, storageDir, spec string, rt Runtime, allowLocal bool) (InstalledPackage, error) {
	return InstallPinned(ctx, storageDir, spec, "", "", rt, allowLocal)
}

func specHasExplicitVersion(spec string) bool {
	if strings.HasPrefix(spec, "github:") || strings.HasPrefix(spec, "file:") {
		return true
	}
	if strings.HasPrefix(spec, "@") {
		return strings.LastIndex(spec, "@") > 0
	}
	return strings.Index(spec, "@") > 0
}

func isImmutableGitHubRef(spec string) bool {
	if !strings.HasPrefix(spec, "github:") {
		return false
	}
	_, ref, ok := strings.Cut(spec, "#")
	if !ok || len(ref) != 40 {
		return false
	}
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func isFloatingGitHubSpec(spec string) bool {
	return strings.HasPrefix(spec, "github:") && !isImmutableGitHubRef(spec)
}

func pluginSlotDir(storageDir, tenantID, installSpec string) string {
	if isFloatingGitHubSpec(installSpec) {
		tid := strings.TrimSpace(tenantID)
		if tid == "" {
			tid = "global"
		}
		sum := sha256.Sum256([]byte(tid + "\x00" + installSpec))
		return filepath.Join(storageDir, "pkgs", "t_"+hex.EncodeToString(sum[:12]))
	}
	sum := sha256.Sum256([]byte(installSpec))
	return filepath.Join(storageDir, "pkgs", hex.EncodeToString(sum[:12]))
}

func RemoveTenantSlot(storageDir, tenantID, spec string) error {
	if strings.TrimSpace(storageDir) == "" || strings.TrimSpace(tenantID) == "" || strings.TrimSpace(spec) == "" {
		return nil
	}
	validSpec, err := domain.ValidateMagpiePluginSpec(spec)
	if err != nil || !isFloatingGitHubSpec(validSpec) {
		return nil
	}
	pkgDir := pluginSlotDir(storageDir, tenantID, validSpec)
	unlock := lockInstallSlot(pkgDir)
	defer unlock()
	return os.RemoveAll(pkgDir)
}

func InstallPinned(ctx context.Context, storageDir, spec, pinnedVersion, expectedDigest string, rt Runtime, allowLocal bool) (InstalledPackage, error) {
	return InstallPinnedForTenant(ctx, storageDir, "", spec, pinnedVersion, expectedDigest, rt, allowLocal)
}

func InstallPinnedForTenant(ctx context.Context, storageDir, tenantID, spec, pinnedVersion, expectedDigest string, rt Runtime, allowLocal bool) (InstalledPackage, error) {
	return InstallPinnedForTenantWithOptions(ctx, storageDir, tenantID, spec, pinnedVersion, expectedDigest, rt, allowLocal, InstallOptions{SandboxMode: SandboxModeOff})
}

func InstallPinnedForTenantWithOptions(ctx context.Context, storageDir, tenantID, spec, pinnedVersion, expectedDigest string, rt Runtime, allowLocal bool, opts InstallOptions) (InstalledPackage, error) {
	hasDigestExpectation := hasAnyExpectedDigest(expectedDigest, opts.ExpectedDigests)
	if allowLocal && strings.HasPrefix(spec, "file:") {
		dir := strings.TrimPrefix(spec, "file:")
		pkg, err := inspectInstalledDir(spec, dir)
		if err != nil {
			return InstalledPackage{}, err
		}
		if hasDigestExpectation {
			if _, ok := pkg.MatchAnyDigest(expectedDigest, opts.ExpectedDigests); !ok {
				return InstalledPackage{}, fmt.Errorf("%w: expected %s, got %s", ErrDigestMismatch, expectedDigest, pkg.PackageDigest)
			}
		}
		if pv := strings.TrimSpace(pinnedVersion); pv != "" && pkg.ResolvedVersion != pv {
			return InstalledPackage{}, fmt.Errorf("%w: expected version %s, got %s", ErrInstallFailed, pv, pkg.ResolvedVersion)
		}
		return pkg, nil
	}
	validSpec, err := domain.ValidateMagpiePluginSpec(spec)
	if err != nil {
		return InstalledPackage{}, err
	}
	installSpec := validSpec
	if pv := strings.TrimSpace(pinnedVersion); pv != "" && !specHasExplicitVersion(validSpec) {
		installSpec = stripVersionSuffix(validSpec) + "@" + pv
	}
	if storageDir == "" {
		return InstalledPackage{}, fmt.Errorf("%w: storage directory is required", ErrInstallFailed)
	}
	floating := isFloatingGitHubSpec(installSpec)
	pkgDir := pluginSlotDir(storageDir, tenantID, installSpec)
	unlock := lockInstallSlot(pkgDir)
	defer unlock()

	if !floating || hasDigestExpectation {
		if targetDir, lerr := locateInstalledModule(pkgDir, validSpec); lerr == nil {
			if existing, ierr := inspectInstalledDir(validSpec, targetDir); ierr == nil {
				if hasDigestExpectation {
					if _, ok := existing.MatchAnyDigest(expectedDigest, opts.ExpectedDigests); ok {
						if pv := strings.TrimSpace(pinnedVersion); pv != "" && existing.ResolvedVersion != pv {
							return InstalledPackage{}, fmt.Errorf("%w: expected version %s, got %s", ErrInstallFailed, pv, existing.ResolvedVersion)
						}
						return existing, nil
					}
					return InstalledPackage{}, fmt.Errorf("%w: expected %s, got %s", ErrDigestMismatch, expectedDigest, existing.PackageDigest)
				} else if pinnedVersion != "" && existing.ResolvedVersion == strings.TrimSpace(pinnedVersion) {
					return existing, nil
				}
			}
		}
	} else {
		_ = os.RemoveAll(filepath.Join(pkgDir, "node_modules"))
	}

	if err := os.MkdirAll(pkgDir, 0o700); err != nil {
		return InstalledPackage{}, fmt.Errorf("%w: mkdir: %w", ErrInstallFailed, err)
	}
	workHome := filepath.Join(pkgDir, ".home")
	if err := os.MkdirAll(workHome, 0o700); err != nil {
		return InstalledPackage{}, fmt.Errorf("%w: home: %w", ErrInstallFailed, err)
	}
	manifestPath := filepath.Join(pkgDir, "package.json")
	if _, err := os.Stat(manifestPath); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(manifestPath, []byte(`{"name":"opengent-plugin-slot","private":true}`+"\n"), 0o600); err != nil {
			return InstalledPackage{}, fmt.Errorf("%w: init package.json: %w", ErrInstallFailed, err)
		}
	}

	installCtx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()

	px, err := startInstallProxy()
	if err != nil {
		return InstalledPackage{}, fmt.Errorf("%w: %w", ErrInstallFailed, err)
	}
	defer px.close()

	var execPath string
	var execArgs []string
	switch rt.Kind {
	case RuntimeBun:
		execPath = rt.Exec
		execArgs = []string{"add", "--ignore-scripts", "--no-save", installSpec}
	case RuntimeNode:
		if rt.NPMExec == "" {
			return InstalledPackage{}, fmt.Errorf("%w: npm executable not found alongside node", ErrRuntimeUnavailable)
		}
		execPath = rt.NPMExec
		execArgs = []string{"install", "--ignore-scripts", "--no-audit", "--no-fund", installSpec}
	default:
		return InstalledPackage{}, ErrRuntimeUnavailable
	}
	env := sanitizedEnv(workHome, false, "", "", "")
	env = append(env,
		"HTTP_PROXY="+px.url,
		"HTTPS_PROXY="+px.url,
		"http_proxy="+px.url,
		"https_proxy="+px.url,
		"NPM_CONFIG_PROXY="+px.url,
		"NPM_CONFIG_HTTPS_PROXY="+px.url,
		"NO_PROXY=",
		"no_proxy=",
	)
	cmd, err := buildInstallCommand(installCtx, execPath, execArgs, pkgDir, workHome, env, opts.SandboxMode, opts.Production, opts.Logger)
	if err != nil {
		return InstalledPackage{}, fmt.Errorf("%w: %w", ErrInstallFailed, err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return InstalledPackage{}, fmt.Errorf("%w: %s", ErrInstallFailed, msg)
	}
	targetDir, err := locateInstalledModule(pkgDir, validSpec)
	if err != nil {
		return InstalledPackage{}, err
	}
	pkg, err := inspectInstalledDir(validSpec, targetDir)
	if err != nil {
		return InstalledPackage{}, err
	}
	if hasDigestExpectation {
		if _, ok := pkg.MatchAnyDigest(expectedDigest, opts.ExpectedDigests); !ok {
			return InstalledPackage{}, fmt.Errorf("%w: expected %s, got %s", ErrDigestMismatch, expectedDigest, pkg.PackageDigest)
		}
	}
	if pv := strings.TrimSpace(pinnedVersion); pv != "" && pkg.ResolvedVersion != pv {
		return InstalledPackage{}, fmt.Errorf("%w: expected version %s, got %s", ErrInstallFailed, pv, pkg.ResolvedVersion)
	}
	return pkg, nil
}

func locateInstalledModule(slotDir, spec string) (string, error) {
	nm := filepath.Join(slotDir, "node_modules")
	if !strings.HasPrefix(spec, "github:") {
		pkgName := stripVersionSuffix(spec)
		cand := filepath.Join(nm, filepath.FromSlash(pkgName))
		if _, err := os.Stat(filepath.Join(cand, "package.json")); err == nil {
			return cand, nil
		}
	}
	entries, err := os.ReadDir(nm)
	if err != nil {
		return "", fmt.Errorf("%w: read node_modules: %w", ErrInstallFailed, err)
	}
	var fallback string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if strings.HasPrefix(name, "@") && e.IsDir() {
			scoped, _ := os.ReadDir(filepath.Join(nm, name))
			for _, se := range scoped {
				dir := filepath.Join(nm, name, se.Name())
				if hasOpenCodeHint(dir) {
					return dir, nil
				}
				if fallback == "" {
					fallback = dir
				}
			}
			continue
		}
		dir := filepath.Join(nm, name)
		if hasOpenCodeHint(dir) {
			return dir, nil
		}
		if fallback == "" {
			fallback = dir
		}
	}
	if fallback != "" {
		return fallback, nil
	}
	return "", fmt.Errorf("%w: installed module directory not found for %s", ErrInstallFailed, spec)
}

func stripVersionSuffix(spec string) string {
	if strings.HasPrefix(spec, "@") {
		if idx := strings.LastIndex(spec, "@"); idx > 0 {
			return spec[:idx]
		}
		return spec
	}
	if idx := strings.Index(spec, "@"); idx > 0 {
		return spec[:idx]
	}
	return spec
}

func hasOpenCodeHint(dir string) bool {
	//nolint:gosec // G304: 受控 node_modules 子目录
	raw, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return false
	}
	var pkg struct {
		Name     string   `json:"name"`
		Keywords []string `json:"keywords"`
	}
	if json.Unmarshal(raw, &pkg) != nil {
		return false
	}
	lower := strings.ToLower(pkg.Name)
	if strings.Contains(lower, "opencode") || strings.Contains(lower, "magpie") {
		return true
	}
	for _, kw := range pkg.Keywords {
		lkw := strings.ToLower(kw)
		if strings.Contains(lkw, "opencode") || strings.Contains(lkw, "magpie") {
			return true
		}
	}
	return false
}

const (
	maxDigestFiles = 10000
	maxDigestBytes = 128 << 20
)

type dirTreeDigests struct {
	sha256Hex string
	sri256    string
	sri384    string
	sri512    string
}

func computeDirTreeDigests(root string) (dirTreeDigests, error) {
	var rels []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == ".home" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		rels = append(rels, filepath.ToSlash(rel))
		if len(rels) > maxDigestFiles {
			return fmt.Errorf("%w: plugin package exceeds file limit", ErrInstallFailed)
		}
		return nil
	})
	if err != nil {
		return dirTreeDigests{}, err
	}
	sort.Strings(rels)

	h256 := sha256.New()
	h384 := sha512.New384()
	h512 := sha512.New()
	mw := io.MultiWriter(h256, h384, h512)
	var totalBytes int64
	for _, rel := range rels {
		full := filepath.Join(root, filepath.FromSlash(rel))
		info, lerr := os.Lstat(full)
		if lerr != nil {
			return dirTreeDigests{}, lerr
		}
		_, _ = mw.Write([]byte(rel))
		_, _ = mw.Write([]byte{0})
		if info.Mode()&os.ModeSymlink != 0 {
			link, rerr := os.Readlink(full)
			if rerr != nil {
				return dirTreeDigests{}, rerr
			}
			_, _ = mw.Write([]byte("symlink:" + link))
			_, _ = mw.Write([]byte{0})
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		//nolint:gosec // G304: 受控已安装插件目录内常规文件
		f, oerr := os.Open(full)
		if oerr != nil {
			return dirTreeDigests{}, oerr
		}
		n, cerr := io.Copy(mw, io.LimitReader(f, maxDigestBytes-totalBytes+1))
		_ = f.Close()
		if cerr != nil {
			return dirTreeDigests{}, cerr
		}
		totalBytes += n
		if totalBytes > maxDigestBytes {
			return dirTreeDigests{}, fmt.Errorf("%w: plugin package exceeds size limit", ErrInstallFailed)
		}
		_, _ = mw.Write([]byte{0})
	}
	sum256 := h256.Sum(nil)
	sum384 := h384.Sum(nil)
	sum512 := h512.Sum(nil)
	return dirTreeDigests{
		sha256Hex: "sha256:" + hex.EncodeToString(sum256),
		sri256:    "sha256-" + base64.StdEncoding.EncodeToString(sum256),
		sri384:    "sha384-" + base64.StdEncoding.EncodeToString(sum384),
		sri512:    "sha512-" + base64.StdEncoding.EncodeToString(sum512),
	}, nil
}

func inspectInstalledDir(spec, targetDir string) (InstalledPackage, error) {
	abs, err := filepath.Abs(targetDir)
	if err != nil {
		return InstalledPackage{}, err
	}
	pkgJSONPath := filepath.Join(abs, "package.json")
	//nolint:gosec // G304: 已验证的插件包目录
	raw, err := os.ReadFile(pkgJSONPath)
	if err != nil {
		return InstalledPackage{}, fmt.Errorf("%w: read package.json: %w", ErrInstallFailed, err)
	}
	var pkg struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return InstalledPackage{}, fmt.Errorf("%w: parse package.json: %w", ErrInstallFailed, err)
	}
	digestRoot := abs
	if parent := filepath.Dir(abs); filepath.Base(parent) == "node_modules" {
		digestRoot = parent
	} else if grand := filepath.Dir(parent); filepath.Base(grand) == "node_modules" {
		digestRoot = grand
	}
	digests, err := computeDirTreeDigests(digestRoot)
	if err != nil {
		return InstalledPackage{}, err
	}
	return InstalledPackage{
		Spec:            spec,
		TargetDir:       abs,
		ModulesDir:      digestRoot,
		PackageName:     pkg.Name,
		ResolvedVersion: pkg.Version,
		PackageDigest:   digests.sha256Hex,
		IntegritySHA256: digests.sri256,
		IntegritySHA384: digests.sri384,
		IntegritySHA512: digests.sri512,
	}, nil
}
