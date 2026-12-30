package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/pkg/memlimit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capapply"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
	"github.com/opengent7/opengent/server/internal/snapshot"
	"github.com/opengent7/opengent/server/internal/version"
)

const (
	agentHome    = "/home/agent"
	workspaceDir = "/workspace"
	t3Home       = "/home/agent/.t3"
	runDir       = "/run/opengent"
	socketPath   = runDir + "/init.sock"
)

func main() {
	if len(os.Args) > 0 && filepath.Base(os.Args[0]) == "og-identity" {
		if err := oginit.RunDockerIdentity(os.Args[1:], os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 0 && filepath.Base(os.Args[0]) == "og-tokendrop-client" {
		runTokenDropClientMain(os.Args[1:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "tokendrop-client" {
		runTokenDropClientMain(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "tokendrop-serve" {
		runTokenDropServeMain(os.Args[2:])
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "selfcheck" {
		home, err := os.UserHomeDir()
		if err != nil {
			os.Exit(1)
		}
		_ = json.NewEncoder(os.Stdout).Encode(oginit.RunSelfCheck(context.Background(), home, os.Args[2]))
		return
	}
	if len(os.Args) == 4 && os.Args[1] == "signal" {
		pgid, err1 := strconv.Atoi(os.Args[2])
		sig, err2 := strconv.Atoi(os.Args[3])
		if err1 != nil || err2 != nil || pgid <= 1 {
			os.Exit(2)
		}
		if err := syscall.Kill(-pgid, syscall.Signal(sig)); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				os.Exit(oginit.SignalExitNoProcess)
			}
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "write-capabilities" {
		var plan capsync.Plan
		if err := json.NewDecoder(io.LimitReader(os.Stdin, oginit.MaxRequestBytes)).Decode(&plan); err != nil {
			_, _ = os.Stderr.WriteString("decode plan: " + err.Error() + "\n")
			os.Exit(1)
		}
		rep := capapply.Apply(context.Background(), agentHome, plan, nil)
		_ = json.NewEncoder(os.Stdout).Encode(rep)
		return
	}
	if len(os.Args) > 1 && (os.Args[1] == "snapshot-pack" || os.Args[1] == "snapshot-unpack") {
		roots := snapshot.Roots{"home": agentHome, "workspace": workspaceDir}
		var err error
		raw := slices.Contains(os.Args[2:], "--raw")
		switch os.Args[1] {
		case "snapshot-pack":
			bw := bufio.NewWriterSize(os.Stdout, oginit.StreamBufferSize)
			if raw {
				err = snapshot.PackTar(bw, roots)
			} else {
				err = snapshot.Pack(bw, roots)
			}
			if ferr := bw.Flush(); err == nil {
				err = ferr
			}
		default:
			var input io.Reader
			if slices.Contains(os.Args[2:], "--framed") {
				input = oginit.NewFrameReader(os.Stdin)
			} else {
				input = bufio.NewReaderSize(os.Stdin, oginit.StreamBufferSize)
			}
			if raw {
				err = snapshot.UnpackTar(input, roots)
			} else {
				err = snapshot.Unpack(input, roots)
			}
		}
		if err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "write-secrets" {
		if err := oginit.WriteSecretsFromStdin(oginit.SecretsDir); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "write-ephemeral-key" {
		if err := oginit.WriteT3EphemeralKeyFromStdin(oginit.T3EphemeralDir); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "sanitize-cross-instance-secrets" {
		home := os.Getenv("HOME") //nolint:forbidigo // og-init helper subcommand inherits agent HOME (not server config)
		if home == "" {
			home = agentHome
		}
		if err := oginit.SanitizeCrossInstanceT3Secrets(home); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "scrub-subscriptions" {
		dryRun := false
		var allowDrivers []string
		for _, arg := range os.Args[2:] {
			switch {
			case arg == oginit.ScrubDryRunFlag:
				dryRun = true
			case strings.HasPrefix(arg, oginit.ScrubAllowDriversFlag):
				allowDrivers = strings.Split(strings.TrimPrefix(arg, oginit.ScrubAllowDriversFlag), ",")
			}
		}
		if err := oginit.ScrubSubscriptionsCommand(agentHome, dryRun, allowDrivers); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "install-acp" {
		if err := oginit.InstallACPFromStdin(context.Background(), agentHome); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "install-cli" {
		if err := oginit.InstallCLIFromStdin(context.Background(), agentHome); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "list-cli-overrides" {
		if err := oginit.ListCLIOverridesCommand(agentHome); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "write-files" {
		if err := oginit.WriteFilesFromStdin(agentHome, t3Home); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "run-verify" {
		if err := oginit.RunVerifyFromStdin(context.Background(), workspaceDir); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "verify-installs" {
		if err := oginit.VerifyInstallsFromStdin(agentHome); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "prepare-runtime-identity" {
		dir := runtimeStateDir
		if len(os.Args) > 2 && os.Args[2] != "" {
			dir = os.Args[2]
		}
		if err := oginit.PrepareRuntimeIdentityDir(dir); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "disk-usage" {
		ws, home := workspaceDir, agentHome
		if len(os.Args) > 3 {
			ws, home = os.Args[2], os.Args[3]
		}
		if err := oginit.DiskUsageCommand(ws, home); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "read-t3-migrations" {
		home := t3Home
		if len(os.Args) > 2 && os.Args[2] != "" {
			home = os.Args[2]
		}
		if err := oginit.ReadT3MigrationsCommand(context.Background(), home); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	cfg, cfgErr := config.LoadOGInitEnv()
	logs := oginit.NewLogRing(oginit.LogRingLines, oginit.LogLineMax)
	out := oginit.Tee(oginit.Stdout, logs)
	logger := logx.New(out, "json", cfg.LogLevel).With("component", "og-init")
	if cfgErr != nil {
		logger.Error("invalid configuration", "error", cfgErr)
		os.Exit(2)
	}
	memlimit.Apply(logger, config.HasExplicitGOMEMLIMIT())
	logger.Info("starting", "version", version.Version)
	if err := run(logger, cfg, out, logs); err != nil {
		logger.Error("og-init exited", "error", err)
		os.Exit(1)
	}
}

func runTokenDropClientMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	err := oginit.RunTokenDropClientCLI(ctx, args, os.Stdin, os.Stdout)
	stop()
	if err != nil {
		os.Exit(1)
	}
}

func runTokenDropServeMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	logger := logx.New(os.Stderr, "json", "info").With("component", "og-init-tokendrop")
	err := oginit.RunTokenDropServeCLI(ctx, args, logger)
	stop()
	if err != nil {
		_, _ = os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
}

func run(logger *slog.Logger, cfg config.OGInitEntrypoint, out io.Writer, logs *oginit.LogRing) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	agent := &oginit.AgentExec{
		UID: uint32(cfg.AgentUID), GID: uint32(cfg.AgentGID), Home: agentHome, Workspace: workspaceDir, T3Home: t3Home, //nolint:gosec // 已校验范围
		T3Bin: cfg.T3Bin, Self: self, Port: cfg.T3Port,
	}
	t3 := oginit.NewProc("t3", out, logger)
	t3.Signal = oginit.SignalAs(self)
	runtime := &oginit.T3Runtime{Proc: t3, Agent: agent, Grace: 10 * time.Second}
	runtime.SetEphemeralKey(oginit.T3EphemeralDir, "")

	prepareRuntimeState(logger, cfg.RuntimeUID, cfg.RuntimeGID)
	prepareRuntimeIdentityAsUser(logger, self, runtimeStateDir, cfg.RuntimeUID, cfg.RuntimeGID)
	// external: /run is root-owned tmpfs without CAP_CHOWN; peer auth relies on kernel SO_PEERCRED uid.
	if err := os.MkdirAll(runDir, 0o755); err != nil { //nolint:gosec // 目录本身不含敏感内容
		return err
	}
	_ = os.Remove(socketPath)
	lis, err := net.Listen("unix", socketPath)
	if err != nil {
		return err
	}
	defer func() { _ = lis.Close() }()
	if err := os.Chmod(socketPath, 0o666); err != nil { //nolint:gosec // 见上：按对端 uid 授权
		return err
	}
	ideProc := oginit.NewProc("code-server", oginit.Stdout, logger)
	ideProc.Signal = oginit.SignalAs(self)
	ide := &oginit.CodeServer{
		Proc: ideProc, Agent: agent, Bin: cfg.CodeServerBin, Workspace: workspaceDir, Port: cfg.IDEPort,
		Clock: clock.Real{}, Logger: logger.With("process", "code-server"),
	}
	srv := &oginit.Server{
		Runtime: runtime, Agent: agent, IDE: ide, Logs: logs, PeerUID: oginit.UnixPeerUID, AllowedUID: uint32(cfg.RuntimeUID), Logger: logger, //nolint:gosec // 已校验范围
		ManagedPolicyPath: oginit.DefaultManagedPolicyPath, ManagedPolicyLinkPath: oginit.DefaultManagedPolicyLinkPath,
		RuntimeStateDir: oginit.RuntimeStateDir, RuntimeUID: uint32(cfg.RuntimeUID), RuntimeGID: uint32(cfg.RuntimeGID), //nolint:gosec // 已校验范围
		SecretsDir: oginit.SecretsDir, SecretsUID: uint32(cfg.AgentUID), SecretsGID: uint32(cfg.AgentGID), //nolint:gosec // 已校验范围
		EphemeralDir: oginit.T3EphemeralDir, EphemeralUID: uint32(cfg.AgentUID), EphemeralGID: uint32(cfg.AgentGID), //nolint:gosec // 已校验范围
		RuntimeReady: func(ctx context.Context) bool { return oginit.ProbeT3LoopbackReady(ctx, cfg.T3Port) },
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.ServeContext(ctx, lis)
	}()

	ra := oginit.NewProc("runtime-agent", out, logger)
	ra.Signal = oginit.SignalAs(self)
	ra.Run(oginit.ProcSpec{
		Path: cfg.RuntimeAgentBin,
		Env:  runtimeAgentEnv(), UID: uint32(cfg.RuntimeUID), GID: uint32(cfg.RuntimeGID), Dir: "/", //nolint:gosec // 已校验范围
	}, 0)

	go scrubSubscriptions(ctx, srv, agent, logger)
	<-ctx.Done()
	logger.Info("stopping")
	_ = lis.Close()
	runtime.Proc.Stop(10 * time.Second)
	ideProc.Stop(5 * time.Second)
	ra.Stop(5 * time.Second)
	if err := <-serveDone; err != nil {
		logger.Error("init.sock stopped", "error", err)
	}
	return nil
}

func runtimeAgentEnv() []string {
	env := []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/nonexistent", "LANG=C.UTF-8"}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "OPENGENT_") {
			env = append(env, kv)
		}
	}
	return env
}

func scrubSubscriptions(ctx context.Context, srv *oginit.Server, agent *oginit.AgentExec, logger *slog.Logger) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if allowDrivers, ready := srv.PersonalLoginDrivers(); ready {
			removed, err := agent.ScrubSubscriptions(ctx, false, allowDrivers)
			switch {
			case err != nil && ctx.Err() == nil:
				logger.Warn("subscription credential check failed", "error", err)
			case len(removed) > 0:
				logger.Warn("removed personal subscription credentials", "files", removed)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// external: Sandbox platforms omit the pre-mounted og-runtime tmpfs that Docker and K8s provide.
const runtimeStateDir = oginit.RuntimeStateDir

func prepareRuntimeIdentityAsUser(logger *slog.Logger, self, stateDir string, runtimeUID, runtimeGID int) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "prepare-runtime-identity", stateDir) //nolint:gosec // fixed helper subcommand
	cmd.Env = runtimeAgentEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{
			Uid:    uint32(runtimeUID), //nolint:gosec // validated non-negative runtime uid
			Gid:    uint32(runtimeGID), //nolint:gosec // validated non-negative runtime gid
			Groups: []uint32{},
		},
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		logger.Warn("prepare runtime identity directory as og-runtime", "dir", stateDir, "error", err, "detail", strings.TrimSpace(string(out)))
	}
}

func prepareRuntimeState(logger *slog.Logger, runtimeUID, runtimeGID int) {
	if err := os.MkdirAll(filepath.Dir(runtimeStateDir), 0o755); err != nil { //nolint:gosec // 公共父目录
		logger.Warn("create runtime state parent directory", "dir", filepath.Dir(runtimeStateDir), "error", err)
		return
	}
	if err := os.Mkdir(runtimeStateDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		logger.Warn("create runtime state directory", "dir", runtimeStateDir, "error", err)
		return
	}
	info, err := os.Stat(runtimeStateDir)
	if err != nil {
		logger.Warn("stat runtime state directory", "dir", runtimeStateDir, "error", err)
		return
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) == runtimeUID && int(st.Gid) == runtimeGID && info.Mode().Perm() == 0o700 {
		return
	}
	if err := os.Chown(runtimeStateDir, runtimeUID, runtimeGID); err != nil {
		logger.Warn("hand the runtime state directory to og-runtime", "dir", runtimeStateDir, "error", err)
		return
	}
	if err := os.Chmod(runtimeStateDir, 0o700); err != nil { //nolint:gosec // 目录需要可进入（0700）
		logger.Warn("restrict the runtime state directory", "dir", runtimeStateDir, "error", err)
	}
}
