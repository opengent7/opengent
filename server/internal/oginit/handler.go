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
	"maps"
	"net"
	"path"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

type Runtime interface {
	// prelaunch 在每次启动（含崩溃重启）前重写，防止成员修改被 T3 读到。
	Start(env map[string]string, prelaunch []File) error
	Stop()
	Status() Status
}

type Agent interface {
	SelfCheck(ctx context.Context) ([]Check, error)
	WriteFiles(ctx context.Context, files []File) error
	WriteSecrets(ctx context.Context, files []SecretFile) error
	SyncCapabilities(ctx context.Context, plan json.RawMessage) (CapabilityReport, error)
	IssuePairing(ctx context.Context, scopes []string, label string) (*Pairing, error)
	RevokeSessions(ctx context.Context, label string) (int, error)
	IssueSession(ctx context.Context, scopes []string, ttl, label string) (string, error)
	SignalProviderReload(ctx context.Context, revision int64) error
	PackVolumes(ctx context.Context, w io.Writer, format int) error
	UnpackVolumes(ctx context.Context, r io.Reader, format int) error
	NextScheduledRun(ctx context.Context) (*time.Time, error)
	InstallACP(ctx context.Context, in []ACPInstall, env map[string]string) []ACPInstallResult
	InstallCLI(ctx context.Context, in []ACPInstall, sync bool, env map[string]string) []ACPInstallResult
	ListCLIOverrides(ctx context.Context) ([]string, error)
	ScrubSubscriptions(ctx context.Context, dryRun bool, allowDrivers []string) ([]string, error)
}

type PeerUID func(conn net.Conn) (uint32, error)

type Server struct {
	Runtime               Runtime
	Agent                 Agent
	IDE                   IDE
	Logs                  *LogRing
	PeerUID               PeerUID
	AllowedUID            uint32
	Logger                *slog.Logger
	ManagedPolicyPath     string
	ManagedPolicyLinkPath string

	applyMu        sync.Mutex
	latestRevision int64
	// 去版本号的已应用计划摘要（applyMu 保护），防止每 15m 周期补偿同步重复触发 T3 重建会话。
	appliedPlan          string
	drain                DrainTracker
	baselineMu           sync.Mutex
	capabilityBaseline   json.RawMessage
	policyMu             sync.Mutex
	policyApplied        bool
	personalLoginDrivers []string
	warmMu               sync.Mutex
	lastWarmDigest       string
	lastWarmRestarts     int
	lastWarmRunOpID      string
	lastWarmRemoved      []string
	lastWarmScrubbed     []string
	revokeMu             sync.Mutex
}

func (s *Server) setWarmState(digest string, restarts int, runOpID string, removed, scrubbed []string) {
	s.warmMu.Lock()
	s.lastWarmDigest = digest
	s.lastWarmRestarts = restarts
	s.lastWarmRunOpID = runOpID
	s.lastWarmRemoved = slices.Clone(removed)
	s.lastWarmScrubbed = slices.Clone(scrubbed)
	s.warmMu.Unlock()
}

// clearWarmDigest 仅清除热复用摘要，保留同 RunOpID 审计回执供冷回退与重试续传。
func (s *Server) clearWarmDigest() {
	s.warmMu.Lock()
	s.lastWarmDigest = ""
	s.lastWarmRestarts = 0
	s.warmMu.Unlock()
}

func (s *Server) clearWarmState() {
	s.setWarmState("", 0, "", nil, nil)
}

func (s *Server) setRunReceipts(runOpID string, removed, scrubbed []string) {
	s.warmMu.Lock()
	s.lastWarmRunOpID = runOpID
	s.lastWarmRemoved = slices.Clone(removed)
	s.lastWarmScrubbed = slices.Clone(scrubbed)
	s.warmMu.Unlock()
}

func (s *Server) getWarmState() (digest string, restarts int, runOpID string, removed, scrubbed []string) {
	s.warmMu.Lock()
	defer s.warmMu.Unlock()
	return s.lastWarmDigest, s.lastWarmRestarts, s.lastWarmRunOpID, slices.Clone(s.lastWarmRemoved), slices.Clone(s.lastWarmScrubbed)
}

func mergeSortedUnique(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, v := range list {
			if _, ok := seen[v]; ok {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	return out
}

func (s *Server) setPersonalLoginDrivers(drivers []string) {
	s.policyMu.Lock()
	s.policyApplied = true
	s.personalLoginDrivers = slices.Clone(drivers)
	s.policyMu.Unlock()
}

// PersonalLoginDrivers 返回已生效的 D-129 个人订阅登录白名单与是否已由控制面下发过策略。
func (s *Server) PersonalLoginDrivers() ([]string, bool) {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	if !s.policyApplied {
		return nil, false
	}
	return slices.Clone(s.personalLoginDrivers), true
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

func (s *Server) Serve(lis net.Listener) error {
	return s.ServeContext(context.Background(), lis)
}

func (s *Server) ServeContext(ctx context.Context, lis net.Listener) error {
	var tempDelay time.Duration
	for {
		conn, err := lis.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			// 瞬时 Accept 错误（如 EMFILE/ENFILE/ECONNABORTED）退避重试，避免 PID 1 退出导致容器崩盘。
			if tempDelay == 0 {
				tempDelay = 5 * time.Millisecond
			} else {
				tempDelay = min(tempDelay*2, time.Second)
			}
			if s.Logger != nil {
				s.Logger.Warn("init.sock accept error, retrying", "error", err, "delay", tempDelay)
			}
			timer := time.NewTimer(tempDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
			continue
		}
		tempDelay = 0
		go s.handle(ctx, conn)
	}
}

func (s *Server) handle(parentCtx context.Context, conn net.Conn) {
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
		// 解除 10m 连接期限，大快照流由调用方超时控制。
		_ = conn.SetDeadline(time.Time{})
		s.handleStream(parentCtx, conn, br, req.Op, req.Format)
		return
	}
	timeout := 8 * time.Minute
	if req.Op == OpIssuePairing || req.Op == OpRevokeSessions || req.Op == OpIssueAdminSession || req.Op == OpIssueDrainSession {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()
	_ = json.NewEncoder(conn).Encode(s.Handle(ctx, req))
}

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

// 打包/解包前 T3 必须已停止（确保 WAL 已合并、无并发写入），明文仅经分帧流走 init.sock。
func (s *Server) handleStream(ctx context.Context, conn net.Conn, br *bufio.Reader, op string, format int) {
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

// 返回的错误信息不得包含密钥或凭据。
func (s *Server) Handle(ctx context.Context, req Request) Response {
	fail := func(err error) Response {
		s.Logger.Warn("init.sock request failed", "op", req.Op, "error", err)
		return Response{Error: err.Error()}
	}
	switch req.Op {
	case OpStopRuntime:
		s.clearWarmState()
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
		opStart := time.Now()
		if err := ValidateEnv(req.Env); err != nil {
			return fail(err)
		}
		if err := ValidateFiles(req.Files); err != nil {
			return fail(err)
		}
		if err := ValidateSecrets(req.Secrets); err != nil {
			return fail(err)
		}
		// Runtime 侧使用宽松规范化：向前兼容未来控制面新增驱动，始终丢弃未知项与 acpRegistry（D-131 H2）。
		personalLoginDrivers := domain.CanonicalPersonalLoginDriversLenient(req.PersonalLoginDrivers)
		if len(req.ManagedPolicy) > 0 {
			if err := ValidateManagedPolicy(req.ManagedPolicy); err != nil {
				return fail(err)
			}
			if !s.managedPolicyAvailable() {
				return fail(errors.New("managed policy is not available on this runtime"))
			}
		} else if s.managedPolicyAvailable() {
			// 本 Runtime 具备只读 ManagedPolicy 能力时拒绝无策略启动，防止瞬时故障或降级请求静默放开策略（D-131 R2）。
			return fail(errors.New("managed policy is required on this runtime"))
		}
		// 在改动任何状态前先解析启动轮次 ID，熵源不可用时 fail closed 保留既有状态。
		runOpID, err := ResolveRunOpID(req.RunOpID)
		if err != nil {
			return fail(err)
		}
		s.applyMu.Lock()
		defer s.applyMu.Unlock()
		if s.acceptCapabilityRevision(req.Capabilities) {
			return Response{OK: true, Stale: true}
		}
		digest := warmStartDigest(req, personalLoginDrivers)
		prevDigest, prevRestarts, prevRunOpID, prevRemoved, prevScrubbed := s.getWarmState()
		if req.AllowWarm {
			rtStatus := s.Runtime.Status()
			if prevDigest != "" && prevDigest == digest && rtStatus.RuntimeRunning && rtStatus.Restarts == prevRestarts {
				s.setPersonalLoginDrivers(personalLoginDrivers)
				s.drain.ResetForRun(runOpID)
				s.setCapabilityBaseline(req.CapabilityBaseline)
				var removed, scrubbed []string
				if req.RunOpID != "" && req.RunOpID == prevRunOpID {
					removed = slices.Clone(prevRemoved)
					scrubbed = slices.Clone(prevScrubbed)
				} else {
					s.setWarmState(prevDigest, prevRestarts, req.RunOpID, nil, nil)
				}
				s.Logger.Info("runtime warm-resumed", "env_keys", len(req.Env), "files", len(req.Files), "secrets", len(req.Secrets))
				return Response{
					OK:                    true,
					Warm:                  true,
					Removed:               removed,
					ScrubbedSubscriptions: scrubbed,
					Timings:               &ConfigureTimings{TotalMS: MSPtr(time.Since(opStart))},
				}
			}
		}
		var carryRemoved, carryScrubbed []string
		if req.RunOpID != "" && req.RunOpID == prevRunOpID {
			carryRemoved = prevRemoved
			carryScrubbed = prevScrubbed
			s.clearWarmDigest()
		} else {
			s.clearWarmState()
		}
		timings := &ConfigureTimings{}
		scrubStart := time.Now()
		scrubbedNow, err := s.migrateSubscriptionState(ctx, personalLoginDrivers)
		timings.ScrubMS = MSPtr(time.Since(scrubStart))
		scrubbed := mergeSortedUnique(carryScrubbed, scrubbedNow)
		if req.RunOpID != "" {
			s.setRunReceipts(req.RunOpID, carryRemoved, scrubbed)
		}
		if err != nil {
			timings.TotalMS = MSPtr(time.Since(opStart))
			response := fail(err)
			response.Removed = carryRemoved
			response.ScrubbedSubscriptions = scrubbed
			response.Timings = timings
			return response
		}
		s.setPersonalLoginDrivers(personalLoginDrivers)
		filesSecretsStart := time.Now()
		if err := s.Agent.WriteFiles(ctx, req.Files); err != nil {
			timings.FilesSecretsMS = MSPtr(time.Since(filesSecretsStart))
			timings.TotalMS = MSPtr(time.Since(opStart))
			response := fail(err)
			response.Removed = carryRemoved
			response.ScrubbedSubscriptions = scrubbed
			response.Timings = timings
			return response
		}
		if err := s.Agent.WriteSecrets(ctx, req.Secrets); err != nil {
			timings.FilesSecretsMS = MSPtr(time.Since(filesSecretsStart))
			timings.TotalMS = MSPtr(time.Since(opStart))
			response := fail(err)
			response.Removed = carryRemoved
			response.ScrubbedSubscriptions = scrubbed
			response.Timings = timings
			return response
		}
		timings.FilesSecretsMS = MSPtr(time.Since(filesSecretsStart))
		// 适配器安装失败不阻止 T3 启动；协议、配置与执行错误仍阻止实例就绪。
		capSyncStart := time.Now()
		report, syncErr := s.syncCapabilities(ctx, req.Capabilities)
		timings.CapSyncMS = MSPtr(time.Since(capSyncStart))
		removed := mergeSortedUnique(carryRemoved, report.Removed)
		if req.RunOpID != "" {
			s.setRunReceipts(req.RunOpID, removed, scrubbed)
		}
		var applyErr *CapabilityApplyError
		if syncErr != nil && !errors.As(syncErr, &applyErr) {
			timings.TotalMS = MSPtr(time.Since(opStart))
			response := fail(syncErr)
			response.Warnings, response.Removed, response.ScrubbedSubscriptions = report.Warnings, removed, scrubbed
			response.Timings = timings
			return response
		}
		if len(req.ManagedPolicy) > 0 {
			if err := writeManagedPolicyFile(s.ManagedPolicyPath, req.ManagedPolicy); err != nil {
				timings.TotalMS = MSPtr(time.Since(opStart))
				response := fail(err)
				response.Warnings, response.Removed, response.ScrubbedSubscriptions = report.Warnings, removed, scrubbed
				response.Timings = timings
				return response
			}
		}
		s.drain.ResetForRun("")
		s.setCapabilityBaseline(nil)
		startRuntimeStart := time.Now()
		if err := s.Runtime.Start(req.Env, prelaunchFiles(req.Files)); err != nil {
			timings.StartRuntimeMS = MSPtr(time.Since(startRuntimeStart))
			timings.TotalMS = MSPtr(time.Since(opStart))
			s.appliedPlan = ""
			response := fail(err)
			response.Warnings, response.Removed, response.ScrubbedSubscriptions = report.Warnings, removed, scrubbed
			response.Timings = timings
			return response
		}
		timings.StartRuntimeMS = MSPtr(time.Since(startRuntimeStart))
		s.drain.ResetForRun(runOpID)
		s.setCapabilityBaseline(req.CapabilityBaseline)
		// T3 刚（重新）启动，已经加载了这份计划；部分失败的计划在重试成功后仍需通知。
		s.appliedPlan = ""
		if applyErr == nil {
			s.appliedPlan = planDigest(req.Capabilities)
			s.setWarmState(digest, s.Runtime.Status().Restarts, req.RunOpID, removed, scrubbed)
		}
		if applyErr != nil {
			report.Warnings = append(report.Warnings, applyErr.Error())
			s.Logger.Warn("runtime started with capability failures", "failures", len(applyErr.Failures))
		}
		timings.TotalMS = MSPtr(time.Since(opStart))
		s.Logger.Info("runtime (re)started", "env_keys", len(req.Env), "files", len(req.Files), "secrets", len(req.Secrets))
		return Response{
			OK:                    true,
			Warnings:              report.Warnings,
			Removed:               removed,
			ScrubbedSubscriptions: scrubbed,
			Timings:               timings,
		}
	case OpSyncCapabilities:
		if len(req.Capabilities) == 0 {
			return fail(errors.New("capabilities are required"))
		}
		s.applyMu.Lock()
		defer s.applyMu.Unlock()
		if s.acceptCapabilityRevision(req.Capabilities) {
			return Response{OK: true, Stale: true}
		}
		s.clearWarmDigest()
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
		s.clearWarmDigest()
		// T3 监听 settings.json 变更并自动重建 Provider，无需重载信号或重启。
		if err := s.Agent.WriteFiles(ctx, req.Files); err != nil {
			return fail(err)
		}
		if len(req.CapabilityBaseline) > 0 {
			s.setCapabilityBaseline(req.CapabilityBaseline)
		}
		s.Logger.Info("model settings updated")
		return Response{OK: true}
	case OpSyncPersonalLogin:
		// 平台或租户收紧 D-129 白名单时立即更新 og-init 内存白名单并清理已撤销驱动的磁盘凭据（D-131 B1）。
		allowed := domain.CanonicalPersonalLoginDriversLenient(req.PersonalLoginDrivers)
		s.applyMu.Lock()
		defer s.applyMu.Unlock()
		s.clearWarmDigest()
		s.setPersonalLoginDrivers(allowed)
		scrubbed, err := s.migrateSubscriptionState(ctx, allowed)
		if err != nil {
			response := fail(err)
			response.ScrubbedSubscriptions = scrubbed
			return response
		}
		s.Logger.Info("personal login allowlist synced", "drivers", len(allowed), "scrubbed", len(scrubbed))
		return Response{OK: true, ScrubbedSubscriptions: scrubbed}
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
	case OpRunVerify:
		if req.Verify == nil {
			return fail(errors.New("verify request is required"))
		}
		if err := ValidateVerifyRequest(*req.Verify); err != nil {
			return fail(err)
		}
		var (
			res *VerifyResult
			err error
		)
		if len(req.Env) > 0 {
			if vre, ok := s.Agent.(VerifyRunnerWithEnv); ok {
				res, err = vre.RunVerifyWithEnv(ctx, *req.Verify, req.Env)
			} else if vr, ok := s.Agent.(VerifyRunner); ok {
				res, err = vr.RunVerify(ctx, *req.Verify)
			} else {
				return fail(errors.New("run_verify is not supported by this runtime agent"))
			}
		} else {
			vr, ok := s.Agent.(VerifyRunner)
			if !ok {
				return fail(errors.New("run_verify is not supported by this runtime agent"))
			}
			res, err = vr.RunVerify(ctx, *req.Verify)
		}
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, Verify: res}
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
		s.Logger.Info("pairing credential issued", "pairing_id", p.ID, "label", label)
		return Response{OK: true, Pairing: p}
	case OpRevokeSessions:
		if req.Label != "" && !breakGlassLabel.MatchString(req.Label) {
			return fail(fmt.Errorf("invalid session label %q", req.Label))
		}
		s.revokeMu.Lock()
		n, err := s.Agent.RevokeSessions(ctx, req.Label)
		s.revokeMu.Unlock()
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
	case OpIssueAdminSession:
		token, err := s.Agent.IssueSession(ctx, AdminScopes, "10m", "opengent-admin")
		if err != nil {
			return fail(err)
		}
		s.Logger.Info("admin session issued")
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
			if !r.OK || !r.Cached {
				s.clearWarmDigest()
			}
			if r.OK {
				s.Logger.Info("acp agent installed", "agent", r.Key, "version", r.Version, "cached", r.Cached)
			} else {
				s.Logger.Warn("acp agent install failed", "agent", r.Key, "version", r.Version, "error", r.Error)
			}
		}
		return Response{OK: true, ACP: res}
	case OpInstallCLI:
		if err := ValidateACPInstalls(req.CLI); err != nil {
			return fail(err)
		}
		if err := ValidateEnv(req.Env); err != nil {
			return fail(err)
		}
		res := s.Agent.InstallCLI(ctx, req.CLI, req.SyncCLI, req.Env)
		for _, r := range res {
			if !r.OK || !r.Cached {
				s.clearWarmDigest()
			}
			if r.OK {
				s.Logger.Info("cli override installed", "cli", r.Key, "version", r.Version, "cached", r.Cached)
			} else {
				s.Logger.Warn("cli override install failed", "cli", r.Key, "version", r.Version, "error", r.Error)
			}
		}
		return Response{OK: true, CLI: res}
	case OpListCLIOverrides:
		keys, err := s.Agent.ListCLIOverrides(ctx)
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, InstalledCLIOverrides: keys}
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
		st.ManagedPolicy = s.managedPolicyAvailable()
		return Response{OK: true, Status: &st}
	}
	return fail(errors.New("unknown operation"))
}

func (s *Server) managedPolicyAvailable() bool {
	return managedPolicyReady(s.ManagedPolicyPath, s.ManagedPolicyLinkPath)
}

// 有残留订阅凭据时先停 T3 防写回，删除失败保持停机；无残留则空操作。
// 即使部分删除失败也返回已删除的脱敏路径，确保控制面不漏记审计。
func (s *Server) migrateSubscriptionState(ctx context.Context, allowDrivers []string) ([]string, error) {
	found, err := s.Agent.ScrubSubscriptions(ctx, true, allowDrivers)
	if err != nil {
		return nil, fmt.Errorf("check personal subscription credentials: %w", err)
	}
	if len(found) == 0 {
		return nil, nil
	}
	s.Runtime.Stop()
	removed, err := s.Agent.ScrubSubscriptions(ctx, false, allowDrivers)
	removed = SanitizeScrubbedSubscriptionPaths(removed)
	if len(removed) > 0 {
		s.Logger.Warn("removed personal subscription credentials before starting the runtime", "files", removed)
	}
	if err != nil {
		return removed, fmt.Errorf("remove personal subscription credentials: %w", err)
	}
	return removed, nil
}

// 须持 applyMu：返回 true 表示已有更新版本不得再改状态；同版本允许重试，0 仅在未收过版本时兼容。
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

// 须持 applyMu：计划摘要未变或未执行不通知；部分失败/通知失败不记摘要以便重试后再通知。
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
	_ = json.Unmarshal(plan, &meta)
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

func planDigest(plan json.RawMessage) string {
	var fields map[string]json.RawMessage
	if len(plan) == 0 || json.Unmarshal(plan, &fields) != nil || fields == nil {
		return ""
	}
	delete(fields, "revision")
	canonical, err := json.Marshal(fields)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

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

// 约定 start_runtime 最后一个文件为环境 ID 文件，每次启动 T3 前重写。
func prelaunchFiles(files []File) []File {
	for i := len(files) - 1; i >= 0; i-- {
		if path.Clean(files[i].Path) == EnvironmentIDFilePath && !files[i].Delete && !files[i].MergeJSON {
			return []File{files[i]}
		}
	}
	return nil
}

// 计算启动配置确定性摘要（仅驻留内存，绝不记录日志；排除每次操作变化的 RunOpID、CapabilityBaseline 随机盐与 Capability Revision）。
func warmStartDigest(req Request, personalLoginDrivers []string) string {
	h := sha256.New()
	writeStr := func(v string) {
		_, _ = io.WriteString(h, strconv.Itoa(len(v))+":")
		_, _ = io.WriteString(h, v)
		_, _ = io.WriteString(h, ";")
	}
	writeBool := func(v bool) {
		if v {
			_, _ = io.WriteString(h, "1;")
		} else {
			_, _ = io.WriteString(h, "0;")
		}
	}
	envKeys := slices.Sorted(maps.Keys(req.Env))
	writeStr("env:" + strconv.Itoa(len(envKeys)))
	for _, k := range envKeys {
		writeStr(k)
		writeStr(req.Env[k])
	}
	writeStr("files:" + strconv.Itoa(len(req.Files)))
	for _, f := range req.Files {
		writeStr(path.Clean(f.Path))
		writeStr(f.Content)
		writeStr(strconv.FormatUint(uint64(f.Mode), 10))
		writeBool(f.Delete)
		writeBool(f.MergeJSON)
		mlKeys := slices.Sorted(maps.Keys(f.ModelLists))
		writeStr(strconv.Itoa(len(mlKeys)))
		for _, mk := range mlKeys {
			writeStr(mk)
			vals := f.ModelLists[mk]
			writeStr(strconv.Itoa(len(vals)))
			for _, mv := range vals {
				writeStr(mv)
			}
		}
	}
	secrets := slices.Clone(req.Secrets)
	slices.SortFunc(secrets, func(a, b SecretFile) int {
		if a.Name < b.Name {
			return -1
		}
		if a.Name > b.Name {
			return 1
		}
		return 0
	})
	writeStr("secrets:" + strconv.Itoa(len(secrets)))
	for _, sec := range secrets {
		writeStr(sec.Name)
		writeStr(sec.Content)
	}
	writeStr("plan:" + planDigest(req.Capabilities))
	writeStr("policy:" + string(req.ManagedPolicy))
	writeStr("personal:" + strconv.Itoa(len(personalLoginDrivers)))
	for _, drv := range personalLoginDrivers {
		writeStr(drv)
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum)
}
