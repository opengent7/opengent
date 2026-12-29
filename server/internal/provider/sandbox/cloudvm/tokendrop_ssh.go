package cloudvm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/egress/policy"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const (
	defaultSSHTokenDropTimeout = 15 * time.Second
	maxSSHResponseBytes        = 4096
)

var (
	ErrSSHHostKeyMissing  = errors.New("SSH_HOST_KEY_MISSING")
	ErrSSHHostKeyInvalid  = errors.New("SSH_HOST_KEY_INVALID")
	ErrHostKeyMismatch    = errors.New("HOST_KEY_MISMATCH")
	ErrForbiddenVMAddress = errors.New("FORBIDDEN_VM_ADDRESS")
)

func ParseExpectedSSHHostPubKey(authorized string) (ssh.PublicKey, error) {
	trimmed := strings.TrimSpace(authorized)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: expected_ssh_host_pubkey is required", ErrSSHHostKeyMissing)
	}
	if strings.ContainsAny(trimmed, "\r\n") {
		return nil, fmt.Errorf("%w: expected_ssh_host_pubkey must be a single line", ErrSSHHostKeyInvalid)
	}
	pub, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(trimmed))
	if err != nil {
		return nil, fmt.Errorf("%w: parse authorized key: %w", ErrSSHHostKeyInvalid, err)
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("%w: unexpected trailing data in authorized key", ErrSSHHostKeyInvalid)
	}
	if pub.Type() != ssh.KeyAlgoED25519 {
		return nil, fmt.Errorf("%w: only %s host keys are allowed, got %q", ErrSSHHostKeyInvalid, ssh.KeyAlgoED25519, pub.Type())
	}
	return pub, nil
}

func ValidateVMSSHAddress(addr string) error {
	trimmed := strings.TrimSpace(addr)
	host, portStr, err := net.SplitHostPort(trimmed)
	if err != nil || !validHostCharacters(host) || portStr == "" {
		return fmt.Errorf("%w: invalid ssh address %q", ErrForbiddenVMAddress, trimmed)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("%w: invalid ssh port in %q", ErrForbiddenVMAddress, trimmed)
	}
	if egress.ForbiddenHost(host) || egress.IsPrivateHost(host) || policy.IsLoopbackHost(host) {
		return fmt.Errorf("%w: forbidden ssh host %q", ErrForbiddenVMAddress, host)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" || egress.ForbiddenAddr(ip) || policy.IsPrivate(ip) || egress.IsLoopbackAddr(ip) {
			return fmt.Errorf("%w: forbidden ssh ip %s", ErrForbiddenVMAddress, ip)
		}
	}
	return nil
}

type TokenDropSSHRequest struct {
	Address            string
	ExpectedHostPubKey string
	ClientSigner       ssh.Signer
	Frame              oginit.TokenDropFrame
	Timeout            time.Duration
	DialContext        func(ctx context.Context, network, addr string) (net.Conn, error)
}

var defaultVMSSHDialer = &egress.GuardedDialer{
	Dialer:           net.Dialer{Timeout: defaultSSHTokenDropTimeout},
	BlockLoopback:    true,
	BlockDNSLoopback: true,
	BlockPrivate:     true,
}

func DeliverTokenOverSSH(ctx context.Context, req TokenDropSSHRequest) error {
	expectedPub, err := ParseExpectedSSHHostPubKey(req.ExpectedHostPubKey)
	if err != nil {
		return sandbox.RedactError(err, req.Frame.Token)
	}
	if req.ClientSigner == nil {
		return errors.New("tokendrop ssh client signer is required")
	}
	wire, err := oginit.EncodeTokenDropFrame(req.Frame)
	if err != nil {
		return sandbox.RedactError(err, req.Frame.Token)
	}
	defer clear(wire)

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultSSHTokenDropTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	dial := req.DialContext
	if dial == nil {
		if err := ValidateVMSSHAddress(req.Address); err != nil {
			return err
		}
		dial = defaultVMSSHDialer.DialContext
	} else if _, _, err := net.SplitHostPort(strings.TrimSpace(req.Address)); err != nil {
		return fmt.Errorf("%w: invalid ssh address %q", ErrForbiddenVMAddress, strings.TrimSpace(req.Address))
	}

	rawConn, err := dial(cctx, "tcp", req.Address)
	if err != nil {
		if errors.Is(err, egress.ErrForbiddenDestination) {
			return fmt.Errorf("%w: %w", ErrForbiddenVMAddress, err)
		}
		return sandbox.RedactError(fmt.Errorf("dial vm ssh: %w", err), req.Frame.Token)
	}
	defer func() { _ = rawConn.Close() }()
	if dl, ok := cctx.Deadline(); ok {
		_ = rawConn.SetDeadline(dl)
	}

	pinned := ssh.FixedHostKey(expectedPub)
	sshCfg := &ssh.ClientConfig{
		User:              TokenDropUser,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(req.ClientSigner)},
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519},
		HostKeyCallback: func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			if key == nil || key.Type() != ssh.KeyAlgoED25519 {
				return fmt.Errorf("%w: unexpected host key type", ErrHostKeyMismatch)
			}
			if err := pinned(hostname, remote, key); err != nil {
				return fmt.Errorf("%w: remote host key does not match expected placement key", ErrHostKeyMismatch)
			}
			return nil
		},
		Timeout: timeout,
	}

	sshConn, chans, reqs, err := ssh.NewClientConn(rawConn, req.Address, sshCfg)
	if err != nil {
		if errors.Is(err, ErrHostKeyMismatch) {
			return err
		}
		return sandbox.RedactError(fmt.Errorf("vm ssh handshake failed: %w", err), req.Frame.Token)
	}
	client := ssh.NewClient(sshConn, chans, reqs)
	defer func() { _ = client.Close() }()

	sess, err := client.NewSession()
	if err != nil {
		return sandbox.RedactError(fmt.Errorf("open vm tokendrop session: %w", err), req.Frame.Token)
	}
	defer func() { _ = sess.Close() }()

	sess.Stdin = bytes.NewReader(wire)
	var stdout limitedBuffer
	stdout.limit = maxSSHResponseBytes
	sess.Stdout = &stdout

	runErr := sess.Run(TokenDropForcedCommand)
	respBytes := bytes.TrimSpace(stdout.buf.Bytes())
	if len(respBytes) > 0 {
		var resp oginit.TokenDropResponse
		if uerr := json.Unmarshal(respBytes, &resp); uerr == nil {
			if !resp.OK {
				return sandbox.RedactError(fmt.Errorf("vm tokendrop rejected (%s): %s", resp.ErrorCode, resp.Error), req.Frame.Token)
			}
			if runErr == nil {
				return nil
			}
		}
	}
	if runErr != nil {
		return sandbox.RedactError(fmt.Errorf("vm tokendrop command failed: %w", runErr), req.Frame.Token)
	}
	return errors.New("vm tokendrop returned empty or unparseable response")
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	rem := l.limit - l.buf.Len()
	if rem <= 0 {
		return len(p), io.ErrShortWrite
	}
	if len(p) > rem {
		_, _ = l.buf.Write(p[:rem])
		return rem, io.ErrShortWrite
	}
	return l.buf.Write(p)
}
