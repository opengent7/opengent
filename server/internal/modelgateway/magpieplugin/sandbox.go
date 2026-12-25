package magpieplugin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	SandboxModeAuto  = "auto"
	SandboxModeBwrap = "bwrap"
	SandboxModeOff   = "off"
)

var ErrSandboxUnavailable = errors.New("magpie plugin OS sandbox (bwrap) is unavailable")

var bwrapReadOnlyRoots = []string{
	"/usr",
	"/bin",
	"/sbin",
	"/lib",
	"/lib64",
	"/etc/ld.so.cache",
	"/etc/ld.so.conf",
	"/etc/ld.so.conf.d",
	"/etc/ssl",
	"/etc/ca-certificates",
	"/etc/pki",
}

func normalizeSandboxMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case SandboxModeBwrap:
		return SandboxModeBwrap
	case SandboxModeOff:
		return SandboxModeOff
	default:
		return SandboxModeAuto
	}
}

func defaultPathExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func isWithinDir(child, parent string) bool {
	if child == "" || parent == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(child))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

var bwrapProbeCache sync.Map

type bwrapProbeResult struct{ err error }

func defaultProbeBwrap(bwrapPath string) error {
	if v, ok := bwrapProbeCache.Load(bwrapPath); ok {
		return v.(bwrapProbeResult).err
	}
	truePath, err := exec.LookPath("true")
	if err != nil {
		truePath = "/bin/true"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	//nolint:gosec // G204: bwrapPath and truePath are resolved from PATH to verify namespace creation works
	err = exec.CommandContext(ctx, bwrapPath, "--unshare-all", "--die-with-parent", "--ro-bind", "/", "/", "--", truePath).Run()
	bwrapProbeCache.Store(bwrapPath, bwrapProbeResult{err: err})
	return err
}

type bwrapSpec struct {
	shareNet   bool
	execPath   string
	execArgs   []string
	extraRO    []string
	rwBinds    []string
	chdir      string
	env        []string
	pathExists func(string) bool
}

func buildCommonBwrapArgs(spec bwrapSpec) []string {
	pathExists := spec.pathExists
	if pathExists == nil {
		pathExists = defaultPathExists
	}
	args := []string{"--unshare-all"}
	if spec.shareNet {
		args = append(args, "--share-net")
	}
	args = append(args,
		"--die-with-parent",
		"--new-session",
		"--clearenv",
		"--proc", "/proc",
		"--dev", "/dev",
		"--tmpfs", "/tmp",
	)

	seenRO := map[string]bool{}
	addRO := func(p string) {
		p = filepath.Clean(p)
		if p == "" || p == "/" || p == "." || seenRO[p] || !pathExists(p) {
			return
		}
		seenRO[p] = true
		args = append(args, "--ro-bind", p, p)
	}

	for _, root := range bwrapReadOnlyRoots {
		addRO(root)
	}
	if resolved, err := filepath.EvalSymlinks(spec.execPath); err == nil && resolved != "" {
		addRO(filepath.Dir(resolved))
	}
	if dir := filepath.Dir(spec.execPath); dir != "" {
		addRO(dir)
	}
	for _, p := range spec.extraRO {
		addRO(p)
	}
	for _, p := range spec.rwBinds {
		if p == "" {
			continue
		}
		clean := filepath.Clean(p)
		args = append(args, "--bind", clean, clean)
	}
	if spec.chdir != "" {
		args = append(args, "--chdir", filepath.Clean(spec.chdir))
	}
	for _, kv := range spec.env {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			args = append(args, "--setenv", k, v)
		}
	}
	args = append(args, "--", spec.execPath)
	return append(args, spec.execArgs...)
}

func resolveBwrap(
	mode string,
	production bool,
	goos string,
	lookPath func(string) (string, error),
	probeFn func(string) error,
	errHint, warnMsg string,
	logger *slog.Logger,
) (string, error) {
	normMode := normalizeSandboxMode(mode)
	if normMode == SandboxModeOff {
		return "", nil
	}
	var unavailReason string
	if goos != "linux" {
		unavailReason = "non-linux os=" + goos
	} else if p, err := lookPath("bwrap"); err != nil || p == "" {
		unavailReason = "bwrap binary not found in PATH"
	} else if probeFn != nil {
		if perr := probeFn(p); perr != nil {
			unavailReason = fmt.Sprintf("bwrap namespace probe failed: %v", perr)
		} else {
			return p, nil
		}
	} else {
		return p, nil
	}
	if normMode == SandboxModeBwrap || (normMode == SandboxModeAuto && production) {
		return "", fmt.Errorf("%w: %s (mode=%s, production=%v%s)", ErrSandboxUnavailable, unavailReason, normMode, production, errHint)
	}
	if logger != nil {
		logger.Warn(warnMsg, "reason", unavailReason)
	}
	return "", nil
}

func buildBwrapArgs(rtExec, scriptPath, pkgDir, modulesRoot, workHome, proxySockPath string, env []string, pathExists func(string) bool) []string {
	extraRO := make([]string, 0, 3)
	if scriptDir := filepath.Dir(scriptPath); scriptDir != "" {
		extraRO = append(extraRO, scriptDir)
	}
	if modulesRoot != "" {
		extraRO = append(extraRO, modulesRoot)
	}
	if pkgDir != "" && !isWithinDir(pkgDir, modulesRoot) {
		extraRO = append(extraRO, pkgDir)
	}
	return buildCommonBwrapArgs(bwrapSpec{
		execPath:   rtExec,
		execArgs:   []string{scriptPath},
		extraRO:    extraRO,
		rwBinds:    []string{workHome, proxySockPath},
		chdir:      pkgDir,
		env:        env,
		pathExists: pathExists,
	})
}

func buildPluginCommand(
	rt Runtime,
	scriptPath, pkgDir, modulesRoot, workHome, proxySockPath string,
	env []string,
	mode string,
	production bool,
	logger *slog.Logger,
) (*exec.Cmd, error) {
	return buildPluginCommandWithLookup(rt, scriptPath, pkgDir, modulesRoot, workHome, proxySockPath, env, mode, production, runtime.GOOS, exec.LookPath, defaultPathExists, defaultProbeBwrap, logger)
}

func buildPluginCommandWithLookup(
	rt Runtime,
	scriptPath, pkgDir, modulesRoot, workHome, proxySockPath string,
	env []string,
	mode string,
	production bool,
	goos string,
	lookPath func(string) (string, error),
	pathExists func(string) bool,
	probeFn func(string) error,
	logger *slog.Logger,
) (*exec.Cmd, error) {
	bwrapPath, err := resolveBwrap(
		mode,
		production,
		goos,
		lookPath,
		probeFn,
		"; install working bwrap on Linux or explicitly set model_gateway.plugin_sandbox_mode=off",
		"magpie plugin OS sandbox (bwrap) unavailable in non-production mode; falling back to unsandboxed per-tenant subprocess",
		logger,
	)
	if err != nil {
		return nil, err
	}
	if bwrapPath != "" {
		bwrapArgs := buildBwrapArgs(rt.Exec, scriptPath, pkgDir, modulesRoot, workHome, proxySockPath, env, pathExists)
		//nolint:gosec // G204: bwrapPath is resolved from PATH and arguments strictly isolate the plugin host subprocess
		cmd := exec.Command(bwrapPath, bwrapArgs...)
		cmd.Dir = pkgDir
		cmd.Env = []string{}
		return cmd, nil
	}

	//nolint:gosec // G204: rt.Exec is resolved bun/node runtime and scriptPath is the embedded host.mjs path
	cmd := exec.Command(rt.Exec, scriptPath)
	cmd.Dir = pkgDir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd, nil
}

func buildInstallCommand(
	ctx context.Context,
	execPath string,
	execArgs []string,
	pkgDir, workHome string,
	env []string,
	mode string,
	production bool,
	logger *slog.Logger,
) (*exec.Cmd, error) {
	return buildInstallCommandWithLookup(ctx, execPath, execArgs, pkgDir, workHome, env, mode, production, runtime.GOOS, exec.LookPath, defaultPathExists, defaultProbeBwrap, logger)
}

func buildInstallCommandWithLookup(
	ctx context.Context,
	execPath string,
	execArgs []string,
	pkgDir, workHome string,
	env []string,
	mode string,
	production bool,
	goos string,
	lookPath func(string) (string, error),
	pathExists func(string) bool,
	probeFn func(string) error,
	logger *slog.Logger,
) (*exec.Cmd, error) {
	bwrapPath, err := resolveBwrap(
		mode,
		production,
		goos,
		lookPath,
		probeFn,
		"",
		"magpie plugin install bwrap unavailable in non-production mode; continuing with HTTP egress proxy only",
		logger,
	)
	if err != nil {
		return nil, err
	}
	if bwrapPath != "" {
		args := buildCommonBwrapArgs(bwrapSpec{
			shareNet:   true,
			execPath:   execPath,
			execArgs:   execArgs,
			extraRO:    []string{"/etc/resolv.conf", "/etc/hosts"},
			rwBinds:    []string{pkgDir, workHome},
			chdir:      pkgDir,
			env:        env,
			pathExists: pathExists,
		})
		//nolint:gosec // G204: bwrapPath is resolved from PATH and isolates plugin package installation
		cmd := exec.CommandContext(ctx, bwrapPath, args...)
		cmd.Dir = pkgDir
		cmd.Env = []string{}
		return cmd, nil
	}
	//nolint:gosec // G204: execPath is resolved bun/npm runtime and installSpec is strictly allowlisted
	cmd := exec.CommandContext(ctx, execPath, execArgs...)
	cmd.Dir = pkgDir
	cmd.Env = env
	return cmd, nil
}
