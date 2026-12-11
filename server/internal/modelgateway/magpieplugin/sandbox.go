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

// ErrSandboxUnavailable indicates OS-level bubblewrap isolation was requested (bwrap mode) but is unavailable.
var ErrSandboxUnavailable = errors.New("magpie plugin OS sandbox (bwrap) is unavailable")

// bwrapReadOnlyRoots are standard system directories mounted read-only when present on Linux.
// Note: no network config or /etc/resolv.conf is needed because --unshare-all gives an empty netns
// and all outbound HTTP flows exclusively through the bind-mounted Go egress proxy Unix socket.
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

var bwrapProbeCache sync.Map // bwrapPath -> error (or sentinel nil)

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

// buildBwrapArgs constructs bubblewrap arguments isolating PID, mount, UTS, IPC, cgroup, AND network
// namespaces (--unshare-all without --share-net) so plugin JS code cannot read /proc/<gateway-ppid>/environ,
// access host files, or open raw sockets/curl to host loopback, RFC1918, or cloud metadata addresses.
// Only the tenant's workHome and the single authenticated Go egress proxy Unix socket inode are bind-mounted.
func buildBwrapArgs(rtExec, scriptPath, pkgDir, modulesRoot, workHome, proxySockPath string, env []string, pathExists func(string) bool) []string {
	if pathExists == nil {
		pathExists = defaultPathExists
	}
	args := []string{
		"--unshare-all",
		"--die-with-parent",
		"--new-session",
		"--clearenv",
		"--proc", "/proc",
		"--dev", "/dev",
		"--tmpfs", "/tmp",
	}

	seenRO := map[string]bool{}
	addRO := func(p string) {
		p = filepath.Clean(p)
		if p == "" || p == "/" || p == "." || seenRO[p] {
			return
		}
		if !pathExists(p) {
			return
		}
		seenRO[p] = true
		args = append(args, "--ro-bind", p, p)
	}

	for _, root := range bwrapReadOnlyRoots {
		addRO(root)
	}

	// Ensure runtime executable (e.g. ~/.bun/bin/bun or /opt/node/bin/node), script directory,
	// hoisted <slot>/node_modules, and package directory are mounted read-only even outside /usr.
	if resolvedExec, err := filepath.EvalSymlinks(rtExec); err == nil && resolvedExec != "" {
		addRO(filepath.Dir(resolvedExec))
	}
	if rtDir := filepath.Dir(rtExec); rtDir != "" {
		addRO(rtDir)
	}
	if scriptDir := filepath.Dir(scriptPath); scriptDir != "" {
		addRO(scriptDir)
	}
	if modulesRoot != "" {
		addRO(modulesRoot)
	}
	if pkgDir != "" && !isWithinDir(pkgDir, modulesRoot) {
		addRO(pkgDir)
	}

	// Only this tenant's private workHome is mounted writable.
	if workHome != "" {
		cleanHome := filepath.Clean(workHome)
		args = append(args, "--bind", cleanHome, cleanHome)
	}

	// Expose ONLY the single Go egress proxy Unix domain socket into the empty network namespace.
	if proxySockPath != "" {
		cleanSock := filepath.Clean(proxySockPath)
		args = append(args, "--bind", cleanSock, cleanSock)
	}

	if pkgDir != "" {
		args = append(args, "--chdir", filepath.Clean(pkgDir))
	}

	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		args = append(args, "--setenv", k, v)
	}

	args = append(args, "--", rtExec, scriptPath)
	return args
}

// buildPluginCommand wraps the JS host in bubblewrap when configured/available on Linux.
// In production, both "bwrap" and "auto" modes fail closed unless working bwrap isolation is verified;
// operators must explicitly set plugin_sandbox_mode=off to accept running unsandboxed in production.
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
	normMode := normalizeSandboxMode(mode)
	useBwrap := false
	var bwrapPath string
	var unavailReason string

	if normMode != SandboxModeOff {
		if goos != "linux" {
			unavailReason = "non-linux os=" + goos
		} else if p, err := lookPath("bwrap"); err != nil || p == "" {
			unavailReason = "bwrap binary not found in PATH"
		} else if probeFn != nil {
			if perr := probeFn(p); perr != nil {
				unavailReason = fmt.Sprintf("bwrap namespace probe failed: %v", perr)
			} else {
				bwrapPath = p
				useBwrap = true
			}
		} else {
			bwrapPath = p
			useBwrap = true
		}

		if !useBwrap {
			if normMode == SandboxModeBwrap || (normMode == SandboxModeAuto && production) {
				return nil, fmt.Errorf("%w: %s (mode=%s, production=%v; install working bwrap on Linux or explicitly set model_gateway.plugin_sandbox_mode=off)", ErrSandboxUnavailable, unavailReason, normMode, production)
			}
			if logger != nil {
				logger.Warn("magpie plugin OS sandbox (bwrap) unavailable in non-production mode; falling back to unsandboxed per-tenant subprocess", "reason", unavailReason)
			}
		}
	}

	if useBwrap {
		bwrapArgs := buildBwrapArgs(rt.Exec, scriptPath, pkgDir, modulesRoot, workHome, proxySockPath, env, pathExists)
		//nolint:gosec // G204: bwrapPath is resolved from PATH and arguments strictly isolate the plugin host subprocess
		cmd := exec.Command(bwrapPath, bwrapArgs...)
		cmd.Dir = pkgDir
		cmd.Env = []string{} // All child env vars are explicitly injected via bwrap --clearenv + --setenv.
		return cmd, nil
	}

	//nolint:gosec // G204: rt.Exec is resolved bun/node runtime and scriptPath is the embedded host.mjs path
	cmd := exec.Command(rt.Exec, scriptPath)
	cmd.Dir = pkgDir
	cmd.Env = env
	// Isolate process group so stopping the plugin kills any spawned grandchildren as well.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd, nil
}

// buildInstallCommand wraps bun add / npm install in bwrap (PID/IPC/UTS/mount isolation) on Linux when configured,
// while sharing the loopback namespace strictly so the installer can reach the authenticated Go installProxy.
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
	normMode := normalizeSandboxMode(mode)
	useBwrap := false
	var bwrapPath string
	var unavailReason string
	if normMode != SandboxModeOff {
		if runtime.GOOS != "linux" {
			unavailReason = "non-linux os=" + runtime.GOOS
		} else if p, err := exec.LookPath("bwrap"); err != nil || p == "" {
			unavailReason = "bwrap binary not found in PATH"
		} else if perr := defaultProbeBwrap(p); perr != nil {
			unavailReason = fmt.Sprintf("bwrap namespace probe failed: %v", perr)
		} else {
			bwrapPath = p
			useBwrap = true
		}
		if !useBwrap {
			if normMode == SandboxModeBwrap || (normMode == SandboxModeAuto && production) {
				return nil, fmt.Errorf("%w: %s (mode=%s, production=%v)", ErrSandboxUnavailable, unavailReason, normMode, production)
			}
			if logger != nil {
				logger.Warn("magpie plugin install bwrap unavailable in non-production mode; continuing with HTTP egress proxy only", "reason", unavailReason)
			}
		}
	}
	if useBwrap {
		args := []string{
			"--unshare-all",
			"--share-net",
			"--die-with-parent",
			"--new-session",
			"--clearenv",
			"--proc", "/proc",
			"--dev", "/dev",
			"--tmpfs", "/tmp",
		}
		seenRO := map[string]bool{}
		addRO := func(p string) {
			p = filepath.Clean(p)
			if p == "" || p == "/" || p == "." || seenRO[p] || !defaultPathExists(p) {
				return
			}
			seenRO[p] = true
			args = append(args, "--ro-bind", p, p)
		}
		for _, root := range bwrapReadOnlyRoots {
			addRO(root)
		}
		addRO("/etc/resolv.conf")
		addRO("/etc/hosts")
		if resolved, err := filepath.EvalSymlinks(execPath); err == nil && resolved != "" {
			addRO(filepath.Dir(resolved))
		}
		if dir := filepath.Dir(execPath); dir != "" {
			addRO(dir)
		}
		args = append(args,
			"--bind", filepath.Clean(pkgDir), filepath.Clean(pkgDir),
			"--bind", filepath.Clean(workHome), filepath.Clean(workHome),
			"--chdir", filepath.Clean(pkgDir),
		)
		for _, kv := range env {
			if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
				args = append(args, "--setenv", k, v)
			}
		}
		args = append(args, "--", execPath)
		args = append(args, execArgs...)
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
