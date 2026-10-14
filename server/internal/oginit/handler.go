package oginit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"
)

// Runtime 管理 T3 Runtime 进程。
type Runtime interface {
	// Start 以给定环境变量（重新）启动 T3 Runtime。
	Start(env map[string]string) error
	Status() Status
}

// Agent 以 agent 身份执行操作。
type Agent interface {
	WriteFiles(ctx context.Context, files []File) error
	// WriteSecrets 整体替换 SecretsDir 中的密钥文件。
	WriteSecrets(ctx context.Context, files []SecretFile) error
	// SyncCapabilities 执行 Skill、MCP 与插件的同步计划，返回警告。
	SyncCapabilities(ctx context.Context, plan json.RawMessage) ([]string, error)
	IssuePairing(ctx context.Context, scopes []string) (*Pairing, error)
	RevokeSessions(ctx context.Context) (int, error)
	IssueSession(ctx context.Context, scopes []string, ttl, label string) (string, error)
}

// PeerUID 返回 Unix 套接字对端进程的 uid（Linux 上为 SO_PEERCRED）。
type PeerUID func(conn net.Conn) (uint32, error)

// Server 处理 init.sock 请求。
type Server struct {
	Runtime    Runtime
	Agent      Agent
	PeerUID    PeerUID
	AllowedUID uint32
	Logger     *slog.Logger

	applyMu sync.Mutex
	// latestRevision 由 applyMu 保护；0 表示尚未接收带版本的计划。
	latestRevision int64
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
	line, err := bufio.NewReader(io.LimitReader(conn, MaxRequestBytes)).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return
	}
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		_ = json.NewEncoder(conn).Encode(Response{Error: "invalid request"})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	_ = json.NewEncoder(conn).Encode(s.Handle(ctx, req))
}

// Handle 执行一个请求。错误信息只包含原因，不包含任何密钥或凭据。
func (s *Server) Handle(ctx context.Context, req Request) Response {
	fail := func(err error) Response {
		s.Logger.Warn("init.sock request failed", "op", req.Op, "error", err)
		return Response{Error: err.Error()}
	}
	switch req.Op {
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
		s.applyMu.Lock()
		defer s.applyMu.Unlock()
		if s.acceptCapabilityRevision(req.Capabilities) {
			return Response{OK: true, Stale: true}
		}
		if err := s.Agent.WriteFiles(ctx, req.Files); err != nil {
			return fail(err)
		}
		if err := s.Agent.WriteSecrets(ctx, req.Secrets); err != nil {
			return fail(err)
		}
		// 适配器安装失败不阻止 T3 启动；协议、配置与执行错误仍阻止实例就绪。
		warnings, syncErr := s.syncCapabilities(ctx, req.Capabilities)
		var applyErr *CapabilityApplyError
		if syncErr != nil && !errors.As(syncErr, &applyErr) {
			return fail(syncErr)
		}
		if err := s.Runtime.Start(req.Env); err != nil {
			return fail(err)
		}
		if applyErr != nil {
			warnings = append(warnings, applyErr.Error())
			s.Logger.Warn("runtime started with capability failures", "failures", len(applyErr.Failures))
		}
		s.Logger.Info("runtime (re)started", "env_keys", len(req.Env), "files", len(req.Files), "secrets", len(req.Secrets))
		return Response{OK: true, Warnings: warnings}
	case OpSyncCapabilities:
		if len(req.Capabilities) == 0 {
			return fail(errors.New("capabilities are required"))
		}
		s.applyMu.Lock()
		defer s.applyMu.Unlock()
		if s.acceptCapabilityRevision(req.Capabilities) {
			return Response{OK: true, Stale: true}
		}
		warnings, err := s.syncCapabilities(ctx, req.Capabilities)
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, Warnings: warnings}
	case OpIssuePairing:
		p, err := s.Agent.IssuePairing(ctx, MemberScopes)
		if err != nil {
			return fail(err)
		}
		// 凭据只出现在响应中，不写日志。
		s.Logger.Info("pairing credential issued", "pairing_id", p.ID)
		return Response{OK: true, Pairing: p}
	case OpRevokeSessions:
		n, err := s.Agent.RevokeSessions(ctx)
		if err != nil {
			return fail(err)
		}
		s.Logger.Info("sessions revoked", "count", n)
		return Response{OK: true, Revoked: n}
	case OpIssueReaderSession:
		token, err := s.Agent.IssueSession(ctx, ReaderScopes, "24h", "opengent-activity")
		if err != nil {
			return fail(err)
		}
		s.Logger.Info("reader session issued")
		return Response{OK: true, Token: token}
	case OpStatus:
		st := s.Runtime.Status()
		return Response{OK: true, Status: &st}
	}
	return fail(errors.New("unknown operation"))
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

// syncCapabilities 以 agent 身份执行同步计划。
func (s *Server) syncCapabilities(ctx context.Context, plan json.RawMessage) ([]string, error) {
	if len(plan) == 0 {
		return nil, nil
	}
	warnings, err := s.Agent.SyncCapabilities(ctx, plan)
	for _, w := range warnings {
		s.Logger.Warn("capability sync", "warning", w)
	}
	if err != nil {
		return warnings, fmt.Errorf("sync capabilities: %w", err)
	}
	if len(warnings) == 0 {
		s.Logger.Info("capabilities synced")
	}
	return warnings, nil
}
