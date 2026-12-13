package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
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
	"github.com/opengent7/opengent/server/internal/runtimeagent/capapply"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
	"github.com/opengent7/opengent/server/internal/snapshot"
	"github.com/opengent7/opengent/server/internal/version"
)

// 路径需与 runtime/Dockerfile 一致；UID 由配置提供（SSH 目标按实例分配）。
const (
	agentHome    = "/home/agent"
	workspaceDir = "/workspace"
	t3Home       = "/home/agent/.t3"
	runDir       = "/run/opengent"
	socketPath   = runDir + "/init.sock"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "selfcheck" {
		home, err := os.UserHomeDir()
		if err != nil {
			os.Exit(1)
		}
		_ = json.NewEncoder(os.Stdout).Encode(oginit.RunSelfCheck(context.Background(), home, os.Args[2]))
		return
	}
	if len(os.Args) == 4 && os.Args[1] == "signal" {
		// 内部子命令：以目标进程的用户身份运行，向其进程组发信号（og-init 本身没有 CAP_KILL）。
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
		// 以 agent 身份执行，因为 0700 家目录仅对 agent 可读写。
		roots := snapshot.Roots{"home": agentHome, "workspace": workspaceDir}
		var err error
		raw := slices.Contains(os.Args[2:], "--raw")
		var input io.Reader = os.Stdin
		if slices.Contains(os.Args[2:], "--framed") {
			input = &oginit.FrameReader{R: os.Stdin}
		}
		switch {
		case os.Args[1] == "snapshot-pack" && raw:
			err = snapshot.PackTar(os.Stdout, roots)
		case os.Args[1] == "snapshot-pack":
			err = snapshot.Pack(os.Stdout, roots)
		case raw:
			err = snapshot.UnpackTar(input, roots)
		default:
			err = snapshot.Unpack(input, roots)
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
		// 以 agent 身份执行，确保在无 CAP_DAC_OVERRIDE 加固容器内可读写 /workspace 与 .opengent/verify。
		if err := oginit.RunVerifyFromStdin(context.Background(), workspaceDir); err != nil {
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
	logger.Info("starting", "version", version.Version)
	if err := run(logger, cfg, out, logs); err != nil {
		logger.Error("og-init exited", "error", err)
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

	prepareRuntimeState(logger, cfg.RuntimeUID, cfg.RuntimeGID)
	// /run 是 tmpfs，属 root；套接字对所有人可连接，授权依据是内核提供的对端 uid（没有 CAP_CHOWN，无法改属组）。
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
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	go func() {
		if err := srv.ServeContext(ctx, lis); err != nil {
			logger.Error("init.sock stopped", "error", err)
		}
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
	// 先停 T3（让在途事件落库），再停 Runtime Agent。
	runtime.Proc.Stop(10 * time.Second)
	ideProc.Stop(5 * time.Second)
	ra.Stop(5 * time.Second)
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

// 定期清除实例内个人订阅凭据（默认全禁，D-129 放行的驱动除外）；日志仅记录文件名。
// 安全不变量（D-131 M5）：T3 与 IDE 均仅在 OpStartRuntime 收到控制面权威白名单之后才会启动，
// 且 OpStartRuntime 在拉起 T3 前已同步执行 migrateSubscriptionState；因此此处仅在策略就绪后按内存白名单巡检，
// 避免实例从快照唤醒到首个 OpStartRuntime 到达前的窗口期误删已放行驱动的个人凭据。
// 策略收紧时，控制面经 runtime-agent 触发 OpSyncPersonalLogin 立即更新内存白名单并执行清理（B1）。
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

// Docker/K8s 已挂载为 og-runtime 所有的 tmpfs；沙箱平台无此挂载，由 og-init 启动时尽力创建并 chown。
const runtimeStateDir = "/var/lib/opengent-runtime"

func prepareRuntimeState(logger *slog.Logger, runtimeUID, runtimeGID int) {
	// 父目录（/var/lib）可能不存在：以 0755 创建，否则 og-runtime 无法进入。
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
