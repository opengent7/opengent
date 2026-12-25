package magpieplugin

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestBuildBwrapArgsIsolatesNamespacesAndPaths(t *testing.T) {
	t.Parallel()
	existing := map[string]bool{
		"/usr":                              true,
		"/lib":                              true,
		"/etc/ssl":                          true,
		"/opt/bun/bin":                      true,
		"/var/og/host":                      true,
		"/var/og/pkgs/slot1/node_modules":   true,
		"/var/og/pkgs/slot1/node_modules/p": true,
	}
	args := buildBwrapArgs(
		"/opt/bun/bin/bun",
		"/var/og/host/host.mjs",
		"/var/og/pkgs/slot1/node_modules/p",
		"/var/og/pkgs/slot1/node_modules",
		"/var/og/homes/tnt_1",
		"/tmp/ogp-123/p.sock",
		[]string{"HOME=/var/og/homes/tnt_1", "OPENGENT_IPC_FD=3", "OPENGENT_EGRESS_PROXY_UNIX=/tmp/ogp-123/p.sock"},
		func(p string) bool { return existing[p] },
	)

	if slices.Contains(args, "--share-net") {
		t.Fatalf("bwrap must NOT share host network (--share-net): %v", args)
	}
	for _, flag := range []string{"--unshare-all", "--die-with-parent", "--new-session", "--clearenv"} {
		if !slices.Contains(args, flag) {
			t.Fatalf("expected bwrap arg %q in %v", flag, args)
		}
	}
	foundModulesRO := false
	foundHomeRW := false
	foundSockBind := false
	for i := 0; i+2 < len(args); i++ {
		if args[i] == "--ro-bind" && args[i+1] == "/var/og/pkgs/slot1/node_modules" && args[i+2] == "/var/og/pkgs/slot1/node_modules" {
			foundModulesRO = true
		}
		if args[i] == "--bind" && args[i+1] == "/var/og/homes/tnt_1" && args[i+2] == "/var/og/homes/tnt_1" {
			foundHomeRW = true
		}
		if args[i] == "--bind" && args[i+1] == "/tmp/ogp-123/p.sock" && args[i+2] == "/tmp/ogp-123/p.sock" {
			foundSockBind = true
		}
		if args[i] == "--bind" && args[i+1] == "/var/og/pkgs/slot1/node_modules" {
			t.Fatalf("node_modules must be mounted read-only, not writable: %v", args)
		}
	}
	if !foundModulesRO || !foundHomeRW || !foundSockBind {
		t.Fatalf("expected ro-bind modules=%v, bind workHome=%v, bind sock=%v in %v", foundModulesRO, foundHomeRW, foundSockBind, args)
	}
	foundIPCEnv := false
	foundSockEnv := false
	for i := 0; i+2 < len(args); i++ {
		if args[i] == "--setenv" && args[i+1] == "OPENGENT_IPC_FD" && args[i+2] == "3" {
			foundIPCEnv = true
		}
		if args[i] == "--setenv" && args[i+1] == "OPENGENT_EGRESS_PROXY_UNIX" && args[i+2] == "/tmp/ogp-123/p.sock" {
			foundSockEnv = true
		}
	}
	if !foundIPCEnv || !foundSockEnv {
		t.Fatalf("expected OPENGENT_IPC_FD=3 (%v) and OPENGENT_EGRESS_PROXY_UNIX (%v) via --setenv in %v", foundIPCEnv, foundSockEnv, args)
	}
}

func TestBuildPluginCommandSandboxModes(t *testing.T) {
	t.Parallel()
	rt := Runtime{Kind: "node", Exec: "/usr/bin/node"}
	env := []string{"HOME=/tmp/h", "OPENGENT_IPC_FD=3"}
	noBwrap := func(string) (string, error) { return "", errors.New("not found") }
	hasBwrap := func(name string) (string, error) {
		if name == "bwrap" {
			return "/usr/bin/bwrap", nil
		}
		return "", errors.New("not found")
	}
	probeOK := func(string) error { return nil }
	probeFail := func(string) error { return errors.New("user namespaces disabled") }

	if _, err := buildPluginCommandWithLookup(rt, "/tmp/host.mjs", "/tmp/pkg", "/tmp/nm", "/tmp/h", "/tmp/p.sock", env, SandboxModeBwrap, false, "linux", noBwrap, func(string) bool { return true }, probeOK, nil); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatalf("expected ErrSandboxUnavailable in strict bwrap mode without binary, got %v", err)
	}
	if _, err := buildPluginCommandWithLookup(rt, "/tmp/host.mjs", "/tmp/pkg", "/tmp/nm", "/tmp/h", "/tmp/p.sock", env, SandboxModeBwrap, false, "darwin", hasBwrap, func(string) bool { return true }, probeOK, nil); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatalf("expected ErrSandboxUnavailable in strict bwrap mode on darwin, got %v", err)
	}
	if _, err := buildPluginCommandWithLookup(rt, "/tmp/host.mjs", "/tmp/pkg", "/tmp/nm", "/tmp/h", "/tmp/p.sock", env, SandboxModeBwrap, false, "linux", hasBwrap, func(string) bool { return true }, probeFail, nil); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatalf("expected ErrSandboxUnavailable when bwrap probe fails, got %v", err)
	}

	if _, err := buildPluginCommandWithLookup(rt, "/tmp/host.mjs", "/tmp/pkg", "/tmp/nm", "/tmp/h", "/tmp/p.sock", env, SandboxModeAuto, true, "linux", noBwrap, func(string) bool { return true }, probeOK, nil); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatalf("expected ErrSandboxUnavailable in production auto mode without bwrap, got %v", err)
	}
	if _, err := buildPluginCommandWithLookup(rt, "/tmp/host.mjs", "/tmp/pkg", "/tmp/nm", "/tmp/h", "/tmp/p.sock", env, SandboxModeAuto, true, "linux", hasBwrap, func(string) bool { return true }, probeFail, nil); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatalf("expected ErrSandboxUnavailable in production auto mode when bwrap probe fails, got %v", err)
	}

	cmdDev, err := buildPluginCommandWithLookup(rt, "/tmp/host.mjs", "/tmp/pkg", "/tmp/nm", "/tmp/h", "/tmp/p.sock", env, SandboxModeAuto, false, "linux", noBwrap, func(string) bool { return true }, probeOK, nil)
	if err != nil {
		t.Fatalf("dev auto fallback failed: %v", err)
	}
	if cmdDev.Path != "/usr/bin/node" || cmdDev.SysProcAttr == nil || !cmdDev.SysProcAttr.Setpgid {
		t.Fatalf("expected /usr/bin/node with Setpgid in dev fallback, got path=%q attr=%+v", cmdDev.Path, cmdDev.SysProcAttr)
	}

	cmd, err := buildPluginCommandWithLookup(rt, "/tmp/host.mjs", "/tmp/pkg", "/tmp/nm", "/tmp/h", "/tmp/p.sock", env, SandboxModeAuto, true, "linux", hasBwrap, func(string) bool { return true }, probeOK, nil)
	if err != nil {
		t.Fatalf("auto mode with working bwrap failed: %v", err)
	}
	if cmd.Path != "/usr/bin/bwrap" {
		t.Fatalf("expected /usr/bin/bwrap, got %q", cmd.Path)
	}
	if len(cmd.Env) != 0 {
		t.Fatalf("bwrap parent cmd.Env should be empty (injected via --setenv), got %v", cmd.Env)
	}

	cmdOff, err := buildPluginCommandWithLookup(rt, "/tmp/host.mjs", "/tmp/pkg", "/tmp/nm", "/tmp/h", "/tmp/p.sock", env, SandboxModeOff, true, "linux", hasBwrap, func(string) bool { return true }, probeOK, nil)
	if err != nil {
		t.Fatalf("off mode failed: %v", err)
	}
	if cmdOff.Path != "/usr/bin/node" {
		t.Fatalf("expected /usr/bin/node in off mode, got %q", cmdOff.Path)
	}
}

func TestBuildInstallCommandWithLookupSandboxModes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := []string{"HOME=/tmp/h", "HTTPS_PROXY=http://127.0.0.1:8080"}
	noBwrap := func(string) (string, error) { return "", errors.New("not found") }
	hasBwrap := func(name string) (string, error) {
		if name == "bwrap" {
			return "/usr/bin/bwrap", nil
		}
		return "", errors.New("not found")
	}
	exists := func(p string) bool {
		return p == "/usr" || p == "/etc/resolv.conf" || p == "/etc/hosts" || p == "/usr/bin"
	}
	probeOK := func(string) error { return nil }
	probeFail := func(string) error { return errors.New("blocked") }

	if _, err := buildInstallCommandWithLookup(ctx, "/usr/bin/npm", []string{"install", "foo"}, "/tmp/pkg", "/tmp/h", env, SandboxModeBwrap, false, "linux", noBwrap, exists, probeOK, nil); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatalf("expected ErrSandboxUnavailable in strict install bwrap mode, got %v", err)
	}
	if _, err := buildInstallCommandWithLookup(ctx, "/usr/bin/npm", []string{"install", "foo"}, "/tmp/pkg", "/tmp/h", env, SandboxModeAuto, true, "linux", hasBwrap, exists, probeFail, nil); !errors.Is(err, ErrSandboxUnavailable) {
		t.Fatalf("expected ErrSandboxUnavailable in prod auto install mode when probe fails, got %v", err)
	}

	cmd, err := buildInstallCommandWithLookup(ctx, "/usr/bin/npm", []string{"install", "--ignore-scripts", "foo"}, "/tmp/pkg", "/tmp/h", env, SandboxModeAuto, true, "linux", hasBwrap, exists, probeOK, nil)
	if err != nil {
		t.Fatalf("install bwrap command failed: %v", err)
	}
	if cmd.Path != "/usr/bin/bwrap" || len(cmd.Env) != 0 {
		t.Fatalf("expected bwrap with empty parent env, got path=%q env=%v", cmd.Path, cmd.Env)
	}
	for _, flag := range []string{"--unshare-all", "--share-net", "--die-with-parent", "--new-session", "--clearenv"} {
		if !slices.Contains(cmd.Args, flag) {
			t.Fatalf("expected install bwrap flag %q in %v", flag, cmd.Args)
		}
	}
	hasPair := func(flag, val string) bool {
		for i := 0; i+2 < len(cmd.Args); i++ {
			if cmd.Args[i] == flag && cmd.Args[i+1] == val && cmd.Args[i+2] == val {
				return true
			}
		}
		return false
	}
	if !hasPair("--ro-bind", "/etc/resolv.conf") || !hasPair("--ro-bind", "/etc/hosts") {
		t.Fatalf("expected ro-bind for /etc/resolv.conf and /etc/hosts in %v", cmd.Args)
	}
	if !hasPair("--bind", "/tmp/pkg") || !hasPair("--bind", "/tmp/h") {
		t.Fatalf("expected writable --bind for pkgDir and workHome in %v", cmd.Args)
	}

	cmdFallback, err := buildInstallCommandWithLookup(ctx, "/usr/bin/npm", []string{"install", "foo"}, "/tmp/pkg", "/tmp/h", env, SandboxModeAuto, false, "linux", noBwrap, exists, probeOK, nil)
	if err != nil {
		t.Fatalf("dev install fallback failed: %v", err)
	}
	if cmdFallback.Path != "/usr/bin/npm" || len(cmdFallback.Env) != len(env) {
		t.Fatalf("expected unsandboxed npm fallback with env, got path=%q env=%v", cmdFallback.Path, cmdFallback.Env)
	}

	cmdOff, err := buildInstallCommandWithLookup(ctx, "/usr/bin/npm", []string{"install", "foo"}, "/tmp/pkg", "/tmp/h", env, SandboxModeOff, true, "linux", hasBwrap, exists, probeOK, nil)
	if err != nil {
		t.Fatalf("off install mode failed: %v", err)
	}
	if cmdOff.Path != "/usr/bin/npm" {
		t.Fatalf("expected /usr/bin/npm in off mode, got %q", cmdOff.Path)
	}
}

func TestPluginSlotDirFloatingGitHubIsolation(t *testing.T) {
	for _, spec := range []string{"github:acme/plugin", "github:acme/plugin#main", "github:acme/plugin#v1.2.3"} {
		dirA := pluginSlotDir("/var/og", "tnt_a", spec)
		dirB := pluginSlotDir("/var/og", "tnt_b", spec)
		if dirA == dirB {
			t.Fatalf("floating spec %q must not share slot between tenants: %s", spec, dirA)
		}
	}
	shaSpec := "github:acme/plugin#0123456789abcdef0123456789abcdef01234567"
	if pluginSlotDir("/var/og", "tnt_a", shaSpec) != pluginSlotDir("/var/og", "tnt_b", shaSpec) {
		t.Fatalf("immutable SHA github spec should share slot across tenants")
	}
	npmSpec := "@acme/plugin@1.2.3"
	if pluginSlotDir("/var/og", "tnt_a", npmSpec) != pluginSlotDir("/var/og", "tnt_b", npmSpec) {
		t.Fatalf("pinned npm spec should share slot across tenants")
	}
}
