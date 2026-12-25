package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/egress"
	egresspolicy "github.com/opengent7/opengent/server/internal/egress/policy"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	sshInstallTimeout       = 15 * time.Minute
	sshInstallStale         = 30 * time.Minute
	sshInstallOutputMB      = 16 << 10
	sshInstallFinishTimeout = 10 * time.Second
)

type SSHInstallInput struct {
	Host, Username       string
	Port                 int
	PrivateKey, Password string
	HostKeyFingerprint   string
	KeepCredential       bool
}

type SSHDialer func(ctx context.Context, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error)

type sshDialOptions struct {
	blockLoopback       bool
	blockPrivate        bool
	allowedPrivateCIDRs []netip.Prefix
	allowedPrivateHosts []string
}

func dialSSH(ctx context.Context, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	return dialSSHWithOptions(ctx, addr, cfg, sshDialOptions{})
}

func dialSSHWithOptions(ctx context.Context, addr string, cfg *ssh.ClientConfig, opts sshDialOptions) (*ssh.Client, error) {
	if cfg.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cfg.Timeout)
		defer cancel()
	}
	d := egress.GuardedDialer{
		BlockLoopback:       opts.blockLoopback,
		BlockDNSLoopback:    true,
		BlockPrivate:        opts.blockPrivate,
		AllowedPrivateCIDRs: opts.allowedPrivateCIDRs,
		AllowedPrivateHosts: opts.allowedPrivateHosts,
	}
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

func (s *TargetService) StartSSHInstall(ctx context.Context, targetID string, in SSHInstallInput) (SSHInstallView, error) {
	if err := requireHumanSession(ctx); err != nil {
		return SSHInstallView{}, err
	}
	if err := in.validate(); err != nil {
		return SSHInstallView{}, err
	}
	if s.blockLoopback && egresspolicy.IsLoopbackHost(in.Host) {
		return SSHInstallView{}, invalidArgument("host", fmt.Errorf("host must not be a loopback address: %w", egress.ErrForbiddenDestination))
	}
	if s.install.CAFingerprint == "" || s.box == nil {
		return SSHInstallView{}, errs.New(errs.CodeUnavailable, "node enrollment and secrets.master_key must be configured")
	}
	var (
		rec   sqlc.TargetSshInstall
		token *RegistrationToken
		t     sqlc.ExecutionTarget
	)
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		var err error
		t, err = q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.tenantID, ID: targetID})
		if err != nil {
			return notFoundOr(err, "target")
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
			if fp, err := q.LatestSSHInstallFingerprint(ctx, sqlc.LatestSSHInstallFingerprintParams{
				TenantID: sc.tenantID, TargetID: t.ID, Host: in.Host, Port: int32(in.Port), //nolint:gosec // 已校验范围
			}); err == nil {
				fingerprint = fp
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if fingerprint == "" && !s.install.Development {
			return invalidArgument("host_key_fingerprint",
				errors.New("host_key_fingerprint is required in production mode (run ssh-keygen -lf on the host's public key)"))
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
		return SSHInstallView{}, err
	}
	go s.runSSHInstall(context.WithoutCancel(ctx), rec, in, token.Token, t.Type)
	return newSSHInstallView(rec), nil
}

func (s *TargetService) GetSSHInstall(ctx context.Context, targetID, installID string) (SSHInstallView, error) {
	_ = s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		return q.FailStaleSSHInstalls(ctx, ts(s.clock.Now().Add(-sshInstallStale)))
	})
	var out sqlc.TargetSshInstall
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		var err error
		out, err = q.GetSSHInstall(ctx, sqlc.GetSSHInstallParams{TenantID: sc.tenantID, TargetID: targetID, ID: installID})
		return notFoundOr(err, "ssh install")
	})
	if err != nil {
		return SSHInstallView{}, err
	}
	return newSSHInstallView(out), nil
}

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
	out := &lockedBuffer{token: token}
	finish := func(err error) {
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
		dial = func(ctx context.Context, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
			return dialSSHWithOptions(ctx, addr, cfg, sshDialOptions{
				blockLoopback:       s.blockLoopback,
				blockPrivate:        s.blockPrivateTargets,
				allowedPrivateCIDRs: s.allowedPrivateCIDRs,
				allowedPrivateHosts: s.allowedPrivateHosts,
			})
		}
	}
	client, err := dial(ctx, net.JoinHostPort(in.Host, strconv.Itoa(in.Port)), cfg)
	if err != nil {
		finish(sanitizeSSHConnectError(err))
		return
	}
	defer func() { _ = client.Close() }()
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

const sshPreflight = `set -e
if [ -r /etc/os-release ]; then . /etc/os-release 2>/dev/null; echo "os: $PRETTY_NAME"; else echo "os: unknown"; fi
echo "arch: $(uname -m)"
echo "kernel: $(uname -r)"
command -v systemctl >/dev/null || { echo "systemd: unavailable; SSH node mode requires systemd" >&2; exit 1; }
systemd_output=$(systemctl --version 2>/dev/null) || { echo "systemd: unable to query version" >&2; exit 1; }
read -r manager version _ <<< "$systemd_output" || exit 1
if [[ "$manager" != systemd || ! "$version" =~ ^[0-9]+$ ]] || [ "$version" -lt 245 ]; then
  echo "systemd >= 245 is required for SSH mode; upgrade the host before installation" >&2
  exit 1
fi
echo "systemd: $version"
[ -f /sys/fs/cgroup/cgroup.controllers ] || { echo "SSH mode requires cgroup v2" >&2; exit 1; }
echo "cgroup: v2"
echo "Check the connected Node Agent for data_protection and in_place_identity_repair before scheduling. Upgrade the Node Agent if either capability is missing."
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

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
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

func (b *lockedBuffer) appendTail(s string) {
	if len(s) >= sshInstallOutputMB {
		b.buf.Reset()
		s = s[len(s)-sshInstallOutputMB:]
	} else if excess := b.buf.Len() + len(s) - sshInstallOutputMB; excess > 0 {
		b.buf.Next(excess)
	}
	_, _ = b.buf.WriteString(s)
}

func (b *lockedBuffer) WriteString(s string) { _, _ = b.Write([]byte(s)) }

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := b.buf.String()
	if b.pending != "" {
		text += "[token]"
	}
	if len(text) > sshInstallOutputMB {
		text = text[len(text)-sshInstallOutputMB:]
	}
	return text
}

func sanitizeSSHConnectError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, egress.ErrForbiddenDestination):
		return errors.New("connect: destination address is not allowed")
	case strings.Contains(err.Error(), "host key mismatch"):
		return fmt.Errorf("connect: %w", err)
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("connect: SSH connection timed out")
	default:
		return errors.New("connect: SSH connection or authentication failed")
	}
}
