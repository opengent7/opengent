package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SSH 代为安装的上限（需求文档 §8.5.2；M4 S4）。
const (
	sshInstallTimeout       = 15 * time.Minute
	sshInstallStale         = 30 * time.Minute
	sshInstallOutputMB      = 16 << 10
	sshInstallFinishTimeout = 10 * time.Second
)

// SSHInstallInput 是 StartSSHInstall 的参数。PrivateKey 与 Password 二选一，只写不读。
type SSHInstallInput struct {
	Host, Username       string
	Port                 int
	PrivateKey, Password string
	HostKeyFingerprint   string
	KeepCredential       bool
}

// SSHDialer 建立 SSH 连接（测试中替换）。
type SSHDialer func(ctx context.Context, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error)

func dialSSH(ctx context.Context, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	// NewClientConn does not apply ClientConfig.Timeout. Bound both TCP setup and
	// authentication, including peers that accept TCP but never send an SSH banner.
	if cfg.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cfg.Timeout)
		defer cancel()
	}
	// 红线（AGENTS.md §3.6）：连接前检查解析出的地址，云元数据、链路本地等地址一律不连接；私有地址照常允许。
	d := egress.GuardedDialer{}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
		close(closed)
	})
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	// Detach cancellation after the handshake; installation sessions own the
	// established client. No temporary handshake deadline remains on the socket.
	if !stop() {
		<-closed
	}
	if ctx.Err() != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("SSH handshake: %w", ctx.Err())
	}
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("SSH handshake: %w", err)
	}
	return ssh.NewClient(c, chans, reqs), nil
}

// SetSSHDialer 替换 SSH 拨号（测试）。
func (s *TargetService) SetSSHDialer(d SSHDialer) { s.sshDial = d }

func sshCredentialPurpose(tenantID, installID string) string {
	return "ssh-install:" + tenantID + ":" + installID
}

func (in *SSHInstallInput) validate() error {
	in.Host, in.Username = strings.TrimSpace(in.Host), strings.TrimSpace(in.Username)
	if in.Port == 0 {
		in.Port = 22
	}
	switch {
	case in.Host == "" || len(in.Host) > 253 || strings.ContainsAny(in.Host, " \t/@"):
		return invalidArgument("host", errors.New("host must be an IP address or a host name"))
	case egress.ForbiddenHost(in.Host):
		return invalidArgument("host", fmt.Errorf("host must not be a cloud metadata or link-local address: %w", egress.ErrForbiddenDestination))
	case in.Port < 1 || in.Port > 65535:
		return invalidArgument("port", errors.New("port must be between 1 and 65535"))
	case in.Username == "" || len(in.Username) > 64 || strings.ContainsAny(in.Username, " \t@:"):
		return invalidArgument("username", errors.New("username is required"))
	case (in.PrivateKey == "") == (in.Password == ""):
		return invalidArgument("private_key", errors.New("exactly one of private_key and password is required"))
	case in.HostKeyFingerprint != "" && !strings.HasPrefix(in.HostKeyFingerprint, "SHA256:"):
		return invalidArgument("host_key_fingerprint", errors.New("host_key_fingerprint must use the SHA256 format"))
	}
	if in.PrivateKey != "" {
		if _, err := ssh.ParsePrivateKey([]byte(in.PrivateKey)); err != nil {
			return invalidArgument("private_key", errors.New("private_key must be an unencrypted PEM or OpenSSH private key"))
		}
	}
	return nil
}

// StartSSHInstall 用管理员提供的 SSH 凭据登录 SSH 主机，预检后执行安装（异步）。凭据以主密钥加密保存到安装结束；
// 一次性注册令牌只在内存中，经 SSH 会话的标准输入交给远端 shell。
func (s *TargetService) StartSSHInstall(ctx context.Context, targetID string, in SSHInstallInput) (sqlc.TargetSshInstall, error) {
	if err := in.validate(); err != nil {
		return sqlc.TargetSshInstall{}, err
	}
	if sc, p, err := scopeAndPrincipal(ctx); err != nil {
		return sqlc.TargetSshInstall{}, err
	} else if authz.CanTenant(p, authz.TargetManage) != nil {
		if err := authz.CanTenant(p, authz.TargetSelfServe); err != nil {
			return sqlc.TargetSshInstall{}, err
		}
		if in.KeepCredential {
			return sqlc.TargetSshInstall{}, invalidArgument("keep_credential", errors.New("member SSH installs cannot retain credentials"))
		}
		return s.startMemberSSHInstall(ctx, sc.TenantID, p.UserID, targetID, in)
	}
	if s.install.CAFingerprint == "" || s.box == nil {
		return sqlc.TargetSshInstall{}, errs.New(errs.CodeUnavailable, "node enrollment and secrets.master_key must be configured")
	}
	var (
		rec   sqlc.TargetSshInstall
		token *RegistrationToken
		t     sqlc.ExecutionTarget
	)
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		var err error
		t, err = q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.tenantID, ID: targetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("target")
		}
		if err != nil {
			return err
		}
		if t.OwnerID.Valid {
			return errs.New(errs.CodePermissionDenied, "member-owned targets are read-only to administrators")
		}
		if t.Type != "ssh" {
			return errs.New(errs.CodeInvalidState, "only SSH targets can be installed over SSH").WithDetails(map[string]any{"type": t.Type})
		}
		n, err := q.CountRunningSSHInstalls(ctx, sqlc.CountRunningSSHInstallsParams{TenantID: sc.tenantID, TargetID: t.ID})
		if err != nil {
			return err
		}
		if n > 0 {
			return errs.New(errs.CodeConflict, "another installation is in progress for this target")
		}
		fingerprint := in.HostKeyFingerprint
		if fingerprint == "" {
			// 之前对同一主机记录过指纹时沿用（首次信任之后不再接受变化）。
			if fp, err := q.LatestSSHInstallFingerprint(ctx, sqlc.LatestSSHInstallFingerprintParams{
				TenantID: sc.tenantID, TargetID: t.ID, Host: in.Host, Port: int32(in.Port), //nolint:gosec // 已校验范围
			}); err == nil {
				fingerprint = fp
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		id := ids.New(ids.SSHInstall)
		method, secret := "private_key", in.PrivateKey
		if in.Password != "" {
			method, secret = "password", in.Password
		}
		enc, err := s.box.Seal([]byte(secret), sshCredentialPurpose(sc.tenantID, id))
		if err != nil {
			return err
		}
		if rec, err = q.CreateSSHInstall(ctx, sqlc.CreateSSHInstallParams{
			ID: id, TenantID: sc.tenantID, TargetID: t.ID, Host: in.Host, Port: int32(in.Port), Username: in.Username, //nolint:gosec // 已校验范围
			AuthMethod: method, CredentialEnc: enc, KeepCredential: in.KeepCredential, HostKeyFingerprint: fingerprint,
			CreatedBy: text(sc.userID),
		}); err != nil {
			return err
		}
		if token, err = s.issueRegistrationToken(ctx, q, sc, t); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createSSHInstall", ResourceType: "target", ResourceID: t.ID,
			Params: map[string]any{
				"install_id": id, "host": in.Host, "port": in.Port, "username": in.Username, "auth_method": method,
				"keep_credential": in.KeepCredential, "host_key_fingerprint": fingerprint,
			},
		})
	})
	if err != nil {
		return sqlc.TargetSshInstall{}, err
	}
	// 安装在请求结束后继续（最长 sshInstallTimeout），不随请求的 ctx 取消。
	go s.runSSHInstall(context.WithoutCancel(ctx), rec, in, token.Token, t.Type)
	return rec, nil
}

func (s *TargetService) startMemberSSHInstall(ctx context.Context, tenantID, userID, targetID string, in SSHInstallInput) (sqlc.TargetSshInstall, error) {
	var rec sqlc.TargetSshInstall
	var token *RegistrationToken
	var t sqlc.ExecutionTarget
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		t, err = q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: tenantID, ID: targetID})
		if err := memberOwnedTarget(t, err, userID); err != nil {
			return err
		}
		if err := memberSSHTargetsEnabled(ctx, q, tenantID); err != nil {
			return err
		}
		if s.install.CAFingerprint == "" || s.box == nil {
			return errs.New(errs.CodeUnavailable, "node enrollment and secrets.master_key must be configured")
		}
		n, err := q.CountRunningSSHInstalls(ctx, sqlc.CountRunningSSHInstallsParams{TenantID: tenantID, TargetID: t.ID})
		if err != nil {
			return err
		}
		if n > 0 {
			return errs.New(errs.CodeConflict, "another installation is in progress for this target")
		}
		fingerprint := in.HostKeyFingerprint
		if fingerprint == "" {
			if fp, err := q.LatestSSHInstallFingerprint(ctx, sqlc.LatestSSHInstallFingerprintParams{
				TenantID: tenantID, TargetID: t.ID, Host: in.Host, Port: int32(in.Port), //nolint:gosec // 已校验范围
			}); err == nil {
				fingerprint = fp
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		id := ids.New(ids.SSHInstall)
		method, secret := "private_key", in.PrivateKey
		if in.Password != "" {
			method, secret = "password", in.Password
		}
		enc, err := s.box.Seal([]byte(secret), sshCredentialPurpose(tenantID, id))
		if err != nil {
			return err
		}
		rec, err = q.CreateSSHInstall(ctx, sqlc.CreateSSHInstallParams{
			ID: id, TenantID: tenantID, TargetID: t.ID, Host: in.Host, Port: int32(in.Port), //nolint:gosec // 已校验范围
			Username: in.Username, AuthMethod: method, CredentialEnc: enc, KeepCredential: false,
			HostKeyFingerprint: fingerprint, CreatedBy: text(userID),
		})
		if err != nil {
			return err
		}
		token, err = s.issueRegistrationToken(ctx, q, tenantScope{tenantID: tenantID, userID: userID}, t)
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "createSSHInstall", ResourceType: "target", ResourceID: t.ID, Params: map[string]any{"install_id": id, "host": in.Host, "port": in.Port, "username": in.Username, "auth_method": method, "keep_credential": false, "host_key_fingerprint": fingerprint}})
	})
	if err != nil {
		return sqlc.TargetSshInstall{}, err
	}
	go s.runSSHInstall(context.WithoutCancel(ctx), rec, in, token.Token, t.Type)
	return rec, nil
}

// GetSSHInstall 返回安装记录（超过时限仍未结束的先标记为失败）。
func (s *TargetService) GetSSHInstall(ctx context.Context, targetID, installID string) (sqlc.TargetSshInstall, error) {
	_ = s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		return q.FailStaleSSHInstalls(ctx, ts(s.clock.Now().Add(-sshInstallStale)))
	})
	var out sqlc.TargetSshInstall
	if sc, p, err := scopeAndPrincipal(ctx); err != nil {
		return out, err
	} else if authz.CanTenant(p, authz.TargetManage) != nil {
		if err := authz.CanTenant(p, authz.TargetSelfServe); err != nil {
			return out, err
		}
		return s.getMemberSSHInstall(ctx, sc.TenantID, p.UserID, targetID, installID)
	}
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		var err error
		out, err = q.GetSSHInstall(ctx, sqlc.GetSSHInstallParams{TenantID: sc.tenantID, TargetID: targetID, ID: installID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("ssh install")
		}
		return err
	})
	return out, err
}

func (s *TargetService) getMemberSSHInstall(ctx context.Context, tenantID, userID, targetID, installID string) (sqlc.TargetSshInstall, error) {
	var out sqlc.TargetSshInstall
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries) error {
		t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: tenantID, ID: targetID})
		if err := memberOwnedTarget(t, err, userID); err != nil {
			return err
		}
		out, err = q.GetSSHInstall(ctx, sqlc.GetSSHInstallParams{TenantID: tenantID, TargetID: targetID, ID: installID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("ssh install")
		}
		return err
	})
	return out, err
}

// runSSHInstall 执行预检与安装并记录结果。输出中的令牌被替换，只保存末尾。
func (s *TargetService) runSSHInstall(parent context.Context, rec sqlc.TargetSshInstall, in SSHInstallInput, token, targetType string) {
	ctx, cancel := context.WithTimeout(parent, sshInstallTimeout)
	defer cancel()
	scope := store.Scope{TenantID: rec.TenantID}
	update := func(ctx context.Context, fn func(q *sqlc.Queries) error) {
		if err := s.store.WithScope(ctx, scope, fn); err != nil && s.logger != nil {
			s.logger.WarnContext(ctx, "record ssh install", "install_id", rec.ID, "error", err)
		}
	}
	update(ctx, func(q *sqlc.Queries) error {
		return q.StartSSHInstall(ctx, sqlc.StartSSHInstallParams{TenantID: rec.TenantID, ID: rec.ID})
	})
	// 标准输出与标准错误由两个 goroutine 写入同一个缓冲区：加锁。
	out := &lockedBuffer{token: token}
	finish := func(err error) {
		// 安装超时后仍需记录失败并清除不保留的凭据；收尾使用独立、有界的上下文。
		finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), sshInstallFinishTimeout)
		defer finishCancel()
		status, msg := "succeeded", ""
		if err != nil {
			status, msg = "failed", err.Error()
		}
		text := out.String()
		update(finishCtx, func(q *sqlc.Queries) error {
			return q.FinishSSHInstall(finishCtx, sqlc.FinishSSHInstallParams{TenantID: rec.TenantID, ID: rec.ID, Status: status, Error: msg, Output: text})
		})
	}
	auth := []ssh.AuthMethod{ssh.Password(in.Password)}
	if in.PrivateKey != "" {
		signer, err := ssh.ParsePrivateKey([]byte(in.PrivateKey))
		if err != nil {
			finish(fmt.Errorf("parse private key: %w", err))
			return
		}
		auth = []ssh.AuthMethod{ssh.PublicKeys(signer)}
	}
	expected := rec.HostKeyFingerprint
	cfg := &ssh.ClientConfig{
		User: in.Username, Auth: auth, Timeout: 20 * time.Second,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			fp := ssh.FingerprintSHA256(key)
			if expected != "" && fp != expected {
				return fmt.Errorf("host key mismatch: got %s, want %s", fp, expected)
			}
			if expected == "" {
				update(ctx, func(q *sqlc.Queries) error {
					return q.SetSSHInstallFingerprint(ctx, sqlc.SetSSHInstallFingerprintParams{TenantID: rec.TenantID, ID: rec.ID, HostKeyFingerprint: fp})
				})
			}
			return nil
		},
	}
	dial := s.sshDial
	if dial == nil {
		dial = dialSSH
	}
	client, err := dial(ctx, net.JoinHostPort(in.Host, strconv.Itoa(in.Port)), cfg)
	if err != nil {
		finish(fmt.Errorf("connect: %w", err))
		return
	}
	defer func() { _ = client.Close() }()
	// NewSession 等待远端确认通道，尚未进入下面的 select；超时必须关闭整个连接才能解除等待。
	stopClose := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stopClose()
	run := func(script string) error {
		sess, err := client.NewSession()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		defer func() { _ = sess.Close() }()
		sess.Stdin = strings.NewReader(script)
		sess.Stdout, sess.Stderr = out, out
		done := make(chan error, 1)
		go func() { done <- sess.Run("bash -s") }()
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			_ = sess.Close()
			return ctx.Err()
		}
	}
	out.WriteString("== preflight\n")
	if err := run(sshPreflight); err != nil {
		finish(fmt.Errorf("preflight: %w", err))
		return
	}
	cmd := s.installCommand(targetType, token)
	if in.Username == "root" {
		cmd = strings.Replace(cmd, "| sudo bash -s --", "| bash -s --", 1)
	}
	out.WriteString("== install\n")
	if err := run(cmd + "\n"); err != nil {
		finish(fmt.Errorf("install: %w", err))
		return
	}
	finish(nil)
}

// sshPreflight 报告主机的发行版、systemd、cgroup、架构与磁盘，并确认可以提权（安装脚本自己还会做完整检查）。
const sshPreflight = `set -e
. /etc/os-release 2>/dev/null && echo "os: $PRETTY_NAME"
echo "arch: $(uname -m)"
echo "kernel: $(uname -r)"
echo "systemd: $(systemctl --version 2>/dev/null | head -1)"
[ -f /sys/fs/cgroup/cgroup.controllers ] && echo "cgroup: v2" || echo "cgroup: v1"
df -h / | tail -1
command -v docker >/dev/null && echo "note: Docker is installed; Docker mode gives stronger isolation"
if [ "$(id -u)" -ne 0 ]; then sudo -n true || { echo "the user needs root or passwordless sudo" >&2; exit 1; }; fi
command -v curl >/dev/null || { echo "curl is required" >&2; exit 1; }
`

type lockedBuffer struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	token   string
	pending string
}

// Write 串行化 SSH 标准输出与标准错误的并发写入。
func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		// 限制单次脱敏的临时分配，避免一次大 Write 绕过内存上限。
		size := min(len(p), sshInstallOutputMB)
		data := b.pending + string(p[:size])
		p = p[size:]
		b.pending = ""
		if b.token != "" {
			for {
				i := strings.Index(data, b.token)
				if i < 0 {
					break
				}
				b.appendTail(data[:i])
				b.appendTail("[token]")
				data = data[i+len(b.token):]
			}
			// 未完成的令牌前缀必须留到下次 Write；先截断原始流会泄漏令牌尾部。
			for size := min(len(data), len(b.token)-1); size > 0; size-- {
				if strings.HasSuffix(data, b.token[:size]) {
					b.pending = strings.Clone(data[len(data)-size:])
					data = data[:len(data)-size]
					break
				}
			}
		}
		b.appendTail(data)
	}
	return n, nil
}

// appendTail 只保留已经脱敏的输出；调用方持有 mu。
func (b *lockedBuffer) appendTail(s string) {
	if len(s) >= sshInstallOutputMB {
		b.buf.Reset()
		s = s[len(s)-sshInstallOutputMB:]
	} else if excess := b.buf.Len() + len(s) - sshInstallOutputMB; excess > 0 {
		b.buf.Next(excess)
	}
	_, _ = b.buf.WriteString(s)
}

// WriteString 将安装阶段标记与远端输出写入同一并发安全缓冲区。
func (b *lockedBuffer) WriteString(s string) { _, _ = b.Write([]byte(s)) }

// String 返回输出快照，避免读取与 SSH 写入发生竞态。
func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := b.buf.String()
	if b.pending != "" {
		// 超时可能在令牌尚未写完时取快照，不能暴露未决前缀。
		text += "[token]"
	}
	if len(text) > sshInstallOutputMB {
		text = text[len(text)-sshInstallOutputMB:]
	}
	return text
}
