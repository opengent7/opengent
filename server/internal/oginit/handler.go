package oginit

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path"
	"sync"
	"time"
)

// Runtime 管理 T3 Runtime 进程。
type Runtime interface {
	// Start 以给定环境变量（重新）启动 T3 Runtime。prelaunch 是每次启动 T3 进程前（含崩溃后的自动重启）重新写入的
	// 文件（环境 ID，plan-client-instance-environment §6.2），成员在两次启动之间的修改不会被 T3 读到。
	Start(env map[string]string, prelaunch []File) error
	// Stop 停止 T3 Runtime，直到下一次 Start（快照打包前，M2 S3）。
	Stop()
	// Status 返回子进程是否运行及累计重启次数。
	Status() Status
}

// Agent 以 agent 身份执行操作。
type Agent interface {
	// SelfCheck 返回固定诊断项，诊断内容不得包含凭据。
	SelfCheck(ctx context.Context) ([]Check, error)
	// WriteFiles 把已经校验的配置写入 agent 家目录。
	WriteFiles(ctx context.Context, files []File) error
	// WriteSecrets 整体替换 SecretsDir 中的密钥文件。
	WriteSecrets(ctx context.Context, files []SecretFile) error
	// SyncCapabilities 执行 Skill、MCP 与插件的同步计划，返回警告与移除条目名称。
	SyncCapabilities(ctx context.Context, plan json.RawMessage) (CapabilityReport, error)
	// IssuePairing 签发配对凭据；label 写入凭据，经它建立的会话带同样的标签。
	IssuePairing(ctx context.Context, scopes []string, label string) (*Pairing, error)
	// RevokeSessions 吊销会话：label 为空时全部，否则只吊销该标签的会话。
	RevokeSessions(ctx context.Context, label string) (int, error)
	// IssueSession 签发给定权限、有效期与标签的 T3 会话令牌。
	IssueSession(ctx context.Context, scopes []string, ttl, label string) (string, error)
	// SignalProviderReload 写入 ProviderReloadFile，通知 T3 在 Provider 会话空闲时重建会话（M3 R13）。
	SignalProviderReload(ctx context.Context, revision int64) error
	// PackVolumes 以 agent 身份打包 /home/agent 与 /workspace（tar + zstd，M2 S3）。
	PackVolumes(ctx context.Context, w io.Writer, format int) error
	// UnpackVolumes 以 agent 身份从快照流恢复 /home/agent 与 /workspace。
	UnpackVolumes(ctx context.Context, r io.Reader, format int) error
	// NextScheduledRun 返回 T3 定时任务的最早下次运行时间；没有时为 nil（M6 J）。
	NextScheduledRun(ctx context.Context) (*time.Time, error)
	// InstallACP 安装 ACP Agent 的固定制品（M6 A2）；单个 Agent 的失败只体现在结果中。
	InstallACP(ctx context.Context, in []ACPInstall, env map[string]string) []ACPInstallResult
	// ScrubSubscriptions 删除（dryRun 时只列出）家目录中的个人订阅凭据文件，返回相对路径（R8、plan-model-gateway-plugins §7.1）。
	ScrubSubscriptions(ctx context.Context, dryRun bool) ([]string, error)
}

// PeerUID 返回 Unix 套接字对端进程的 uid（Linux 上为 SO_PEERCRED）。
type PeerUID func(conn net.Conn) (uint32, error)

// Server 处理 init.sock 请求。
type Server struct {
	Runtime Runtime
	Agent   Agent
	// IDE 为 nil 时 start_ide 不可用（M6 C17）。
	IDE IDE
	// Logs 为 nil 时 logs 不可用。
	Logs       *LogRing
	PeerUID    PeerUID
	AllowedUID uint32
	Logger     *slog.Logger

	applyMu sync.Mutex
	// latestRevision 由 applyMu 保护；0 表示尚未接收带版本的计划。
	latestRevision int64
	// appliedPlan 是 T3 已经加载（启动时）或已通知重载的计划摘要（不含版本），由 applyMu 保护；空表示未知。
	// 周期补偿同步每 15 分钟推送一次相同内容，摘要不变时不再通知 T3 重建会话。
	appliedPlan string
	// drain 在 og-init 进程生命周期内保存当前 T3 的启动轮次与排空持有者集合，跨 runtime-agent 重启存活（D-126）。
	drain DrainTracker
	// baselineMu 保护仅存进程内存的 capabilityBaseline，供 runtime-agent 单独重启后恢复热同步与重启判定（D-126）。
	baselineMu         sync.Mutex
	capabilityBaseline json.RawMessage
}

func (s *Server) setCapabilityBaseline(raw json.RawMessage) {
	s.baselineMu.Lock()
	if len(raw) == 0 {
		s.capabilityBaseline = nil
	} else {
		s.capabilityBaseline = append(json.RawMessage(nil), raw...)
	}
	s.baselineMu.Unlock()
}

func (s *Server) getCapabilityBaseline() json.RawMessage {
	s.baselineMu.Lock()
	defer s.baselineMu.Unlock()
	if len(s.capabilityBaseline) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), s.capabilityBaseline...)
}

// Serve 接受连接直到监听关闭。
func (s *Server) Serve(lis net.Listener) error {
	for {
		conn, err := lis.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.handle(conn)
	}
}

func (s *Server) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Minute))
	// 授权依据是内核提供的对端 uid：套接字文件本身对所有人可连接（og-init 没有 CAP_CHOWN，无法改属组）。
	uid, err := s.PeerUID(conn)
	if err != nil || uid != s.AllowedUID {
		s.Logger.Warn("rejected init.sock connection", "peer_uid", uid, "error", err)
		_ = json.NewEncoder(conn).Encode(Response{Error: "forbidden"})
		return
	}
	// 解包请求的请求行之后紧跟数据流：后续读取必须继续使用同一个缓冲读取器。
	br := bufio.NewReader(conn)
	line, err := br.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		line, err = readLongLine(br, line)
	}
	if err != nil && len(line) == 0 {
		return
	}
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		_ = json.NewEncoder(conn).Encode(Response{Error: "invalid request"})
		return
	}
	switch req.Op {
	case OpPackVolumes, OpUnpackVolumes:
		// 快照的流可能很大：不受 10 分钟的连接期限限制，由调用方的超时与连接关闭结束。
		_ = conn.SetDeadline(time.Time{})
		s.handleStream(conn, br, req.Op, req.Format)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	_ = json.NewEncoder(conn).Encode(s.Handle(ctx, req))
}

// readLongLine 读完超过缓冲区大小的请求行（同步计划可能很大），总长不超过 MaxRequestBytes。
func readLongLine(br *bufio.Reader, first []byte) ([]byte, error) {
	line := append([]byte(nil), first...)
	for {
		chunk, err := br.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > MaxRequestBytes {
			return nil, errors.New("request too large")
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

// handleStream 处理打包与解包：T3 必须已停止（数据库 WAL 已合并、没有进程在写），明文只以分帧的流经过 init.sock。
func (s *Server) handleStream(conn net.Conn, br *bufio.Reader, op string, format int) {
	ctx := context.Background()
	respond := func(err error) {
		if err != nil {
			s.Logger.Warn("init.sock stream failed", "op", op, "error", err)
			_ = json.NewEncoder(conn).Encode(Response{Error: err.Error()})
			return
		}
		_ = json.NewEncoder(conn).Encode(Response{OK: true})
	}
	if s.Runtime.Status().RuntimeRunning {
		if op == OpPackVolumes {
			_ = (FrameWriter{W: conn}).Close()
		}
		respond(errors.New("stop the runtime before packing or unpacking volumes"))
		return
	}
	if op == OpPackVolumes {
		fw := FrameWriter{W: conn}
		err := s.Agent.PackVolumes(ctx, fw, format)
		if cerr := fw.Close(); err == nil {
			err = cerr
		}
		respond(err)
		return
	}
	fr := &FrameReader{R: br}
	err := s.Agent.UnpackVolumes(ctx, fr, format)
	if err == nil {
		// 子命令已读完归档；确认流以结束帧收尾（被截断的流不能当作成功）。
		if _, rerr := io.Copy(io.Discard, fr); rerr != nil {
			err = rerr
		}
	}
	respond(err)
}

// Handle 执行一个请求。错误信息只包含原因，不包含任何密钥或凭据。
func (s *Server) Handle(ctx context.Context, req Request) Response {
	fail := func(err error) Response {
		s.Logger.Warn("init.sock request failed", "op", req.Op, "error", err)
		return Response{Error: err.Error()}
	}
	switch req.Op {
	case OpStopRuntime:
		s.Runtime.Stop()
		s.drain.ResetForRun("")
		s.setCapabilityBaseline(nil)
		return Response{OK: true}
	case OpDrainState:
		if req.Drain == nil {
			return fail(errors.New("drain command is required"))
		}
		return s.drain.Handle(*req.Drain, s.Runtime.Status().RuntimeRunning)
	case OpCapabilityBaseline:
		if !s.Runtime.Status().RuntimeRunning {
			return Response{OK: true}
		}
		return Response{OK: true, CapabilityBaseline: s.getCapabilityBaseline()}
	case OpStartRuntime:
		if err := ValidateEnv(req.Env); err != nil {
			return fail(err)
		}
		if err := ValidateFiles(req.Files); err != nil {
			return fail(err)
		}
		if err := ValidateSecrets(req.Secrets); err != nil {
			return fail(err)
		}
		// 在改动任何磁盘文件、修订号、排空状态或重启 T3 之前先解析本次启动轮次 ID；
		// 旧控制面省略 run_op_id 且熵源不可用时 fail closed，完整保留现有运行与排空状态（D-126）。
		runOpID, err := ResolveRunOpID(req.RunOpID)
		if err != nil {
			return fail(err)
		}
		s.applyMu.Lock()
		defer s.applyMu.Unlock()
		if s.acceptCapabilityRevision(req.Capabilities) {
			return Response{OK: true, Stale: true}
		}
		if err := s.migrateSubscriptionState(ctx); err != nil {
			return fail(err)
		}
		if err := s.Agent.WriteFiles(ctx, req.Files); err != nil {
			return fail(err)
		}
		if err := s.Agent.WriteSecrets(ctx, req.Secrets); err != nil {
			return fail(err)
		}
		// 适配器安装失败不阻止 T3 启动；协议、配置与执行错误仍阻止实例就绪。
		report, syncErr := s.syncCapabilities(ctx, req.Capabilities)
		var applyErr *CapabilityApplyError
		if syncErr != nil && !errors.As(syncErr, &applyErr) {
			response := fail(syncErr)
			response.Warnings, response.Removed = report.Warnings, report.Removed
			return response
		}
		s.drain.ResetForRun("")
		s.setCapabilityBaseline(nil)
		if err := s.Runtime.Start(req.Env, prelaunchFiles(req.Files)); err != nil {
			s.appliedPlan = ""
			response := fail(err)
			response.Warnings, response.Removed = report.Warnings, report.Removed
			return response
		}
		s.drain.ResetForRun(runOpID)
		s.setCapabilityBaseline(req.CapabilityBaseline)
		// T3 刚（重新）启动，已经加载了这份计划；部分失败的计划在重试成功后仍需通知。
		s.appliedPlan = ""
		if applyErr == nil {
			s.appliedPlan = planDigest(req.Capabilities)
		}
		if applyErr != nil {
			report.Warnings = append(report.Warnings, applyErr.Error())
			s.Logger.Warn("runtime started with capability failures", "failures", len(applyErr.Failures))
		}
		s.Logger.Info("runtime (re)started", "env_keys", len(req.Env), "files", len(req.Files), "secrets", len(req.Secrets))
		return Response{OK: true, Warnings: report.Warnings, Removed: report.Removed}
	case OpSyncCapabilities:
		if len(req.Capabilities) == 0 {
			return fail(errors.New("capabilities are required"))
		}
		s.applyMu.Lock()
		defer s.applyMu.Unlock()
		if s.acceptCapabilityRevision(req.Capabilities) {
			return Response{OK: true, Stale: true}
		}
		report, err := s.syncCapabilities(ctx, req.Capabilities)
		// 相同计划也会清理同步间隙新增的个人条目，已加载的会话必须重新读取配置。
		if len(report.Removed) > 0 {
			s.appliedPlan = ""
		}
		if w := s.reloadAfterSync(ctx, req.Capabilities, err); w != "" {
			report.Warnings = append(report.Warnings, w)
		}
		if err != nil {
			response := fail(err)
			response.Warnings, response.Removed = report.Warnings, report.Removed
			return response
		}
		return Response{OK: true, Warnings: report.Warnings, Removed: report.Removed}
	case OpSyncModels:
		if err := ValidModelSettingsFiles(req.Files); err != nil {
			return fail(err)
		}
		s.applyMu.Lock()
		defer s.applyMu.Unlock()
		// T3 监视设置文件，重新读取后重建对应的 Provider 实例并推送给客户端；不需要重载信号，也不重启 T3。
		if err := s.Agent.WriteFiles(ctx, req.Files); err != nil {
			return fail(err)
		}
		if len(req.CapabilityBaseline) > 0 {
			s.setCapabilityBaseline(req.CapabilityBaseline)
		}
		s.Logger.Info("model settings updated")
		return Response{OK: true}
	case OpSelfCheck:
		checks, err := s.Agent.SelfCheck(ctx)
		if err != nil {
			return Response{Error: "selfcheck failed"}
		}
		c := Check{Name: "runtime_running", Status: "pass", Detail: "T3 runtime is running"}
		if !s.Runtime.Status().RuntimeRunning {
			c.Status, c.Detail = "fail", "T3 runtime is not running"
		}
		return Response{OK: true, Checks: append(checks, c)}
	case OpIssuePairing:
		scopes, label := MemberScopes, "opengent"
		if len(req.Scopes) > 0 || req.Label != "" {
			if err := ValidBreakGlassPairing(req.Scopes, req.Label); err != nil {
				return fail(err)
			}
			scopes, label = req.Scopes, req.Label
		}
		p, err := s.Agent.IssuePairing(ctx, scopes, label)
		if err != nil {
			return fail(err)
		}
		// 凭据只出现在响应中，不写日志。
		s.Logger.Info("pairing credential issued", "pairing_id", p.ID, "label", label)
		return Response{OK: true, Pairing: p}
	case OpRevokeSessions:
		if req.Label != "" && !breakGlassLabel.MatchString(req.Label) {
			return fail(fmt.Errorf("invalid session label %q", req.Label))
		}
		n, err := s.Agent.RevokeSessions(ctx, req.Label)
		if err != nil {
			return fail(err)
		}
		s.Logger.Info("sessions revoked", "count", n, "label", req.Label)
		return Response{OK: true, Revoked: n}
	case OpIssueReaderSession:
		token, err := s.Agent.IssueSession(ctx, ReaderScopes, "24h", "opengent-activity")
		if err != nil {
			return fail(err)
		}
		s.Logger.Info("reader session issued")
		return Response{OK: true, Token: token}
	case OpNextScheduledRun:
		next, err := s.Agent.NextScheduledRun(ctx)
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, NextScheduledRun: next}
	case OpIssueDrainSession:
		token, err := s.Agent.IssueSession(ctx, DrainScopes, "10m", "opengent-drain")
		if err != nil {
			return fail(err)
		}
		s.Logger.Info("drain session issued")
		return Response{OK: true, Token: token}
	case OpInstallACP:
		if err := ValidateACPInstalls(req.ACP); err != nil {
			return fail(err)
		}
		if err := ValidateEnv(req.Env); err != nil {
			return fail(err)
		}
		res := s.Agent.InstallACP(ctx, req.ACP, req.Env)
		for _, r := range res {
			if r.OK {
				s.Logger.Info("acp agent installed", "agent", r.Key, "version", r.Version, "cached", r.Cached)
			} else {
				s.Logger.Warn("acp agent install failed", "agent", r.Key, "version", r.Version, "error", r.Error)
			}
		}
		return Response{OK: true, ACP: res}
	case OpStartIDE:
		if s.IDE == nil {
			return fail(errors.New("the IDE is not available in this runtime"))
		}
		if err := ValidateEnv(req.Env); err != nil {
			return fail(err)
		}
		var opts IDEOptions
		if req.IDE != nil {
			opts = *req.IDE
		}
		if err := opts.Validate(); err != nil {
			return fail(err)
		}
		st, err := s.IDE.Start(ctx, req.Env, opts)
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, IDE: &st}
	case OpLogs:
		if s.Logs == nil {
			return fail(errors.New("logs are not available"))
		}
		lines, truncated := s.Logs.Tail(req.Tail)
		return Response{OK: true, Logs: &LogTail{Lines: lines, Truncated: truncated}}
	case OpStatus:
		st := s.Runtime.Status()
		st.RestoreProtocol = RestoreProtocolStagedV1
		st.RunOpID = s.drain.RunOpID()
		return Response{OK: true, Status: &st}
	}
	return fail(errors.New("unknown operation"))
}

// migrateSubscriptionState 在写入平台配置、（重新）启动 T3 之前清除残留的个人订阅凭据（plan-model-gateway-plugins §7.1）：
// 迁移前以 Codex setupMode=managed 登录的 ChatGPT 凭据（T3 自有的凭据存储与 shadow home）、Codex 的 ChatGPT auth.json 与其他
// Agent 的订阅登录。有残留时先停止 T3（运行中的 managed 会话不能在删除之后重新写回凭据），再删除；删除失败时 T3 保持停止，
// start_runtime 失败，控制面重试，平台 Provider 不会以旧的 managed 状态启动。没有残留时不停止 T3，重复应用、重启与唤醒
// 都是空操作。只删除凭据文件，会话、Workspace 与 CODEX_HOME 中的其他数据保留。
func (s *Server) migrateSubscriptionState(ctx context.Context) error {
	found, err := s.Agent.ScrubSubscriptions(ctx, true)
	if err != nil {
		return fmt.Errorf("check personal subscription credentials: %w", err)
	}
	if len(found) == 0 {
		return nil
	}
	s.Runtime.Stop()
	removed, err := s.Agent.ScrubSubscriptions(ctx, false)
	if err != nil {
		return fmt.Errorf("remove personal subscription credentials: %w", err)
	}
	// 只记录文件路径（不含内容）。
	s.Logger.Warn("removed personal subscription credentials before starting the runtime", "files", removed)
	return nil
}

// acceptCapabilityRevision 在完整应用前接受计划版本。返回 true 表示已有更新版本，调用方不得再修改实例状态。
// 相同版本允许重试；revision 0 只在尚未接收带版本的计划时兼容。调用方必须持有 applyMu。
func (s *Server) acceptCapabilityRevision(plan json.RawMessage) bool {
	var meta struct {
		Revision int64 `json:"revision"`
	}
	valid := len(plan) == 0
	if len(plan) > 0 {
		valid = json.Unmarshal(plan, &meta) == nil
	}
	if valid && meta.Revision < s.latestRevision {
		s.Logger.Info("skipped stale capability plan", "revision", meta.Revision, "latest_revision", s.latestRevision)
		return true
	}
	if valid && meta.Revision > s.latestRevision {
		s.latestRevision = meta.Revision
	}
	return false
}

// reloadAfterSync 在热同步后通知 T3 于 Provider 会话空闲时重建会话（M3 R13），返回警告（没有则为空）。调用方必须持有 applyMu。
//   - 同步成功：计划内容（不含版本）与 T3 已加载的相同则不通知，否则通知并记录摘要；
//   - 适配器部分失败：其余 Agent 的文件已经更新，同样通知，但不记录摘要，重试成功后再通知一次；
//   - 计划无法执行：什么都没写，不通知。
//
// 通知失败不影响同步结果，只返回一条警告：文件已经写好，最迟在会话因空闲超时或实例重启而重建时生效；摘要不记录，
// 下一次同步（含周期补偿）会重试通知。start_runtime 不需要通知，T3 随后（重新）启动时本来就读取新配置。
func (s *Server) reloadAfterSync(ctx context.Context, plan json.RawMessage, syncErr error) string {
	var applyErr *CapabilityApplyError
	if syncErr != nil && !errors.As(syncErr, &applyErr) {
		return ""
	}
	digest := planDigest(plan)
	if syncErr == nil && digest != "" && digest == s.appliedPlan {
		return ""
	}
	s.appliedPlan = ""
	var meta struct {
		Revision int64 `json:"revision"`
	}
	_ = json.Unmarshal(plan, &meta) // 计划已由同步解析过；版本只用于信号内容
	if err := s.Agent.SignalProviderReload(ctx, meta.Revision); err != nil {
		s.Logger.Warn("signal provider session reload", "error", err)
		return "provider session reload was not signalled; agent sessions pick up the new configuration when they restart: " + err.Error()
	}
	if syncErr == nil {
		s.appliedPlan = digest
	}
	s.Logger.Info("provider session reload signalled", "revision", meta.Revision)
	return ""
}

// planDigest 返回同步计划去掉版本号后的摘要；计划为空或无法解析时返回空串（视为未知，总是通知）。
func planDigest(plan json.RawMessage) string {
	var fields map[string]json.RawMessage
	if len(plan) == 0 || json.Unmarshal(plan, &fields) != nil || fields == nil {
		return ""
	}
	delete(fields, "revision")
	canonical, err := json.Marshal(fields) // 顶层键按字典序输出
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// syncCapabilities 以 agent 身份执行同步计划。
func (s *Server) syncCapabilities(ctx context.Context, plan json.RawMessage) (CapabilityReport, error) {
	if len(plan) == 0 {
		return CapabilityReport{}, nil
	}
	report, err := s.Agent.SyncCapabilities(ctx, plan)
	for _, w := range report.Warnings {
		s.Logger.Warn("capability sync", "warning", w)
	}
	if err != nil {
		return report, fmt.Errorf("sync capabilities: %w", err)
	}
	if len(report.Warnings) == 0 {
		s.Logger.Info("capabilities synced")
	}
	return report, nil
}

// prelaunchFiles 返回每次启动 T3 前都要重写的文件：start_runtime 中最后一个环境 ID 文件。
func prelaunchFiles(files []File) []File {
	for i := len(files) - 1; i >= 0; i-- {
		if path.Clean(files[i].Path) == EnvironmentIDFilePath && !files[i].Delete && !files[i].MergeJSON {
			return []File{files[i]}
		}
	}
	return nil
}
