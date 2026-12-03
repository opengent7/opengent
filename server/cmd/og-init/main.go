// Command og-init：实例容器内 tini 之后的 init 进程（需求文档 §7.3；D-010）。
//
// 以 root 运行，容器只保留 CAP_SETUID / CAP_SETGID：
//   - 以 og-runtime 身份启动 Runtime Agent；
//   - 经 /run/opengent/init.sock 只向 Runtime Agent（按对端 uid 校验）开放 start_runtime / issue_pairing /
//     revoke_sessions / status / start_ide 等固定的操作；
//   - 收到 start_runtime 后以 agent 身份写入家目录配置并启动 T3 Runtime（只监听 127.0.0.1:3773）。
//
// `og-init write-files` 是内部子命令：由 og-init 以 agent 身份执行，把配置文件写入 agent 家目录；
// `og-init write-secrets` 同样以 agent 身份执行，把密钥文件写入 tmpfs（oginit.SecretsDir）；
// `og-init write-capabilities` 以 agent 身份把 Skill、MCP 与插件写入各 Agent 的目录与配置；
// `og-init install-acp` 以 agent 身份把 ACP Agent 的固定制品安装到 ~/.opengent/acp（M6 A2）；
// `og-init snapshot-pack` / `snapshot-unpack` 以 agent 身份把家目录与工作区打包到标准输出或从标准输入恢复（快照，M2 S3）。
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

// 路径与 Runtime 镜像一致（runtime/Dockerfile）；agent 与 og-runtime 的 UID 来自配置（默认与镜像中的用户一致，SSH 目标
// 每个实例不同，D-065）。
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
		// 内部子命令：以 agent 身份执行 Skill、MCP 与插件的同步计划（标准输入），在标准输出打印警告。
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
		// 内部子命令：以 agent 身份运行（由 og-init 启动），只有 agent 能读写 0700 的家目录。
		roots := snapshot.Roots{"home": agentHome, "workspace": workspaceDir}
		var err error
		// --raw：未压缩的 tar 流（格式 v2，由 Runtime Agent 逐块压缩）。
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
		// 以 agent 身份运行（由 og-init 启动），删除订阅凭据文件（R8）。
		if err := oginit.ScrubSubscriptionsCommand(agentHome, len(os.Args) > 2 && os.Args[2] == oginit.ScrubDryRunFlag); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "install-acp" {
		// 以 agent 身份运行（由 og-init 启动），把 ACP Agent 的固定制品安装到持久卷（M6 A2）。
		if err := oginit.InstallACPFromStdin(context.Background(), agentHome); err != nil {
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
	cfg, cfgErr := config.LoadOGInitEnv()
	// og-init、Runtime Agent 与 T3 的系统日志同时进入内存缓冲，供管理员在实例详情查看（code-server 的输出不进入）。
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
		UID: uint32(cfg.AgentUID), GID: uint32(cfg.AgentGID), Home: agentHome, T3Home: t3Home, //nolint:gosec // 已校验范围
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
	// code-server（M6 C17）：按需启动，空闲后退出；镜像不含 code-server 时 start_ide 报错。
	ideProc := oginit.NewProc("code-server", oginit.Stdout, logger)
	ideProc.Signal = oginit.SignalAs(self)
	ide := &oginit.CodeServer{
		Proc: ideProc, Agent: agent, Bin: cfg.CodeServerBin, Workspace: workspaceDir, Port: cfg.IDEPort,
		Clock: clock.Real{}, Logger: logger.With("process", "code-server"),
	}
	srv := &oginit.Server{Runtime: runtime, Agent: agent, IDE: ide, Logs: logs, PeerUID: oginit.UnixPeerUID, AllowedUID: uint32(cfg.RuntimeUID), Logger: logger} //nolint:gosec // 已校验范围
	go func() {
		if err := srv.Serve(lis); err != nil {
			logger.Error("init.sock stopped", "error", err)
		}
	}()

	ra := oginit.NewProc("runtime-agent", out, logger)
	ra.Signal = oginit.SignalAs(self)
	ra.Run(oginit.ProcSpec{
		Path: cfg.RuntimeAgentBin,
		Env:  runtimeAgentEnv(), UID: uint32(cfg.RuntimeUID), GID: uint32(cfg.RuntimeGID), Dir: "/", //nolint:gosec // 已校验范围
	}, 0)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	go scrubSubscriptions(ctx, agent, logger)
	<-ctx.Done()
	logger.Info("stopping")
	// 先停 T3（让在途事件落库），再停 Runtime Agent。
	runtime.Proc.Stop(10 * time.Second)
	ideProc.Stop(5 * time.Second)
	ra.Stop(5 * time.Second)
	return nil
}

// runtimeAgentEnv 只把平台引导变量（OPENGENT_*）与基础变量传给 Runtime Agent。这里读取完整环境是为了给
// 子进程透传白名单变量，不负责解释业务配置；配置解析集中在 internal/config。
func runtimeAgentEnv() []string {
	env := []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/nonexistent", "LANG=C.UTF-8"}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "OPENGENT_") {
			env = append(env, kv)
		}
	}
	return env
}

// scrubSubscriptions 定期删除实例内出现的个人订阅凭据（R8）：平台模式的模型凭据由平台下发。只记录文件名。
func scrubSubscriptions(ctx context.Context, agent *oginit.AgentExec, logger *slog.Logger) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		removed, err := agent.ScrubSubscriptions(ctx, false)
		switch {
		case err != nil && ctx.Err() == nil:
			logger.Warn("subscription credential check failed", "error", err)
		case len(removed) > 0:
			logger.Warn("removed personal subscription credentials", "files", removed)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// runtimeStateDir 是 og-runtime 的私有目录（实例证书等）。Docker 与 K8s 目标挂载为 og-runtime 所有的 tmpfs；沙箱平台
// （M2 U6）没有这个挂载，og-init 在启动时创建并交给 og-runtime（尽力而为：没有 CAP_CHOWN 时只记录，Runtime Agent 会报告
// 无法保存证书）。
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
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) == runtimeUID {
		return // 执行目标已挂载为 og-runtime 所有（Docker、K8s 的 tmpfs）
	}
	if err := os.Chown(runtimeStateDir, runtimeUID, runtimeGID); err != nil {
		logger.Warn("hand the runtime state directory to og-runtime", "dir", runtimeStateDir, "error", err)
		return
	}
	if err := os.Chmod(runtimeStateDir, 0o700); err != nil { //nolint:gosec // 目录需要可进入（0700）
		logger.Warn("restrict the runtime state directory", "dir", runtimeStateDir, "error", err)
	}
}
