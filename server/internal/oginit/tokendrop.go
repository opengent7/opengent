package oginit

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	TokenDropProtocolVersion   = 1
	MaxTokenDropFrameBytes     = 512
	maxTokenDropResponseBytes  = 4096
	DefaultTokenDropSocketPath = "/run/opengent/tokendrop.sock" //nolint:gosec // socket path, not a credential
	TokenDropTokenFile         = "bootstrap-token"              //nolint:gosec // filename, not a credential
	TokenDropTokenPrefix       = "ogi_"                         //nolint:gosec // token prefix format, not a credential
	defaultTokenDropTimeout    = 5 * time.Second
)

const (
	ErrCodeTokenDropInvalidFrame      = "INVALID_FRAME"
	ErrCodeTokenDropFrameTooLarge     = "FRAME_TOO_LARGE"
	ErrCodeTokenDropUnauthorized      = "PEER_UNAUTHORIZED"
	ErrCodeTokenDropInstanceMismatch  = "INSTANCE_ID_MISMATCH"  //nolint:gosec // G101: protocol error code identifier, not a credential
	ErrCodeTokenDropPlacementMismatch = "PLACEMENT_ID_MISMATCH" //nolint:gosec // G101: protocol error code identifier, not a credential
	ErrCodeTokenDropUnsafeMount       = "UNSAFE_TMPFS_MOUNT"    //nolint:gosec // G101: protocol error code identifier, not a credential
	ErrCodeTokenDropWriteFailed       = "TOKEN_WRITE_FAILED"    //nolint:gosec // G101: protocol error code identifier, not a credential
)

var (
	ErrTokenDropInvalidFrame     = errors.New(ErrCodeTokenDropInvalidFrame)
	ErrTokenDropFrameTooLarge    = errors.New(ErrCodeTokenDropFrameTooLarge)
	ErrTokenDropPeerUnauthorized = errors.New(ErrCodeTokenDropUnauthorized)
)

type PeerCred struct {
	UID uint32
	GID uint32
	PID int32
}

type TokenDropFrame struct {
	Version     int    `json:"v"`
	InstanceID  string `json:"instance_id"`
	PlacementID string `json:"placement_id"`
	RunID       string `json:"run_id"`
	Repair      bool   `json:"repair"`
	Token       string `json:"token"`
}

type TokenDropResponse struct {
	OK        bool   `json:"ok"`
	ErrorCode string `json:"error_code,omitempty"`
	Error     string `json:"error,omitempty"`
}

func validTokenDropField(v string, maxLen int) bool {
	if v == "" || len(v) > maxLen {
		return false
	}
	for i := range len(v) {
		c := v[i]
		if c <= 0x20 || c >= 0x7f {
			return false
		}
	}
	return true
}

func ValidateTokenDropFrame(frame TokenDropFrame) error {
	if frame.Version != TokenDropProtocolVersion {
		return fmt.Errorf("%w: unsupported version %d", ErrTokenDropInvalidFrame, frame.Version)
	}
	if !validTokenDropField(frame.InstanceID, 128) {
		return fmt.Errorf("%w: invalid instance_id", ErrTokenDropInvalidFrame)
	}
	if !validTokenDropField(frame.PlacementID, 128) {
		return fmt.Errorf("%w: invalid placement_id", ErrTokenDropInvalidFrame)
	}
	if !validTokenDropField(frame.RunID, 128) {
		return fmt.Errorf("%w: invalid run_id", ErrTokenDropInvalidFrame)
	}
	if !validTokenDropField(frame.Token, 256) || !strings.HasPrefix(frame.Token, TokenDropTokenPrefix) || len(frame.Token) <= len(TokenDropTokenPrefix)+3 {
		return fmt.Errorf("%w: invalid bootstrap token", ErrTokenDropInvalidFrame)
	}
	return nil
}

func EncodeTokenDropFrame(frame TokenDropFrame) ([]byte, error) {
	if err := ValidateTokenDropFrame(frame); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(frame)
	if err != nil {
		return nil, fmt.Errorf("%w: marshal frame", ErrTokenDropInvalidFrame)
	}
	raw = append(raw, '\n')
	if len(raw) > MaxTokenDropFrameBytes {
		clear(raw)
		return nil, fmt.Errorf("%w: encoded frame exceeds %d bytes", ErrTokenDropFrameTooLarge, MaxTokenDropFrameBytes)
	}
	return raw, nil
}

func DecodeTokenDropFrame(raw []byte) (TokenDropFrame, error) {
	if len(raw) == 0 {
		return TokenDropFrame{}, fmt.Errorf("%w: empty frame", ErrTokenDropInvalidFrame)
	}
	if len(raw) > MaxTokenDropFrameBytes {
		return TokenDropFrame{}, fmt.Errorf("%w: exceeds %d bytes", ErrTokenDropFrameTooLarge, MaxTokenDropFrameBytes)
	}
	if raw[len(raw)-1] != '\n' {
		return TokenDropFrame{}, fmt.Errorf("%w: frame must end with newline", ErrTokenDropInvalidFrame)
	}
	payload := raw[:len(raw)-1]
	if bytes.ContainsAny(payload, "\r\n") {
		return TokenDropFrame{}, fmt.Errorf("%w: multiline frame is forbidden", ErrTokenDropInvalidFrame)
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	var frame TokenDropFrame
	if err := dec.Decode(&frame); err != nil {
		return TokenDropFrame{}, fmt.Errorf("%w: malformed json", ErrTokenDropInvalidFrame)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return TokenDropFrame{}, fmt.Errorf("%w: trailing json data", ErrTokenDropInvalidFrame)
	}
	if err := ValidateTokenDropFrame(frame); err != nil {
		return TokenDropFrame{}, err
	}
	return frame, nil
}

type TokenDropServer struct {
	PeerCred            func(net.Conn) (PeerCred, error)
	AllowedUID          uint32
	HasAllowedUID       bool
	AllowedGID          uint32
	RequireGID          bool
	DenyUIDs            []uint32
	RuntimeStateDir     string
	RuntimeUID          uint32
	RuntimeGID          uint32
	VerifyTmpfs         func(dir string, uid, gid uint32) error
	ChownTokenFile      bool
	ExpectedInstanceID  string
	ExpectedPlacementID string
	ConnTimeout         time.Duration
	Logger              *slog.Logger
	OnDelivered         func(redacted TokenDropFrame)

	writeMu sync.Mutex
}

const maxTokenDropConcurrentConns = 32

func (s *TokenDropServer) ServeContext(ctx context.Context, lis net.Listener) error {
	sem := make(chan struct{}, maxTokenDropConcurrentConns)
	var tempDelay time.Duration
	for {
		conn, err := lis.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			if tempDelay == 0 {
				tempDelay = 5 * time.Millisecond
			} else {
				tempDelay = min(tempDelay*2, time.Second)
			}
			if s.Logger != nil {
				s.Logger.Warn("tokendrop.sock accept error, retrying", "error", err, "delay", tempDelay)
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
		select {
		case sem <- struct{}{}:
			go func(c net.Conn) {
				defer func() { <-sem }()
				s.handleConn(c)
			}(conn)
		case <-ctx.Done():
			_ = conn.Close()
			return nil
		}
	}
}

func (s *TokenDropServer) timeout() time.Duration {
	if s.ConnTimeout > 0 {
		return s.ConnTimeout
	}
	return defaultTokenDropTimeout
}

func (s *TokenDropServer) peerCred(conn net.Conn) (PeerCred, error) {
	if s.PeerCred != nil {
		return s.PeerCred(conn)
	}
	return UnixPeerCred(conn)
}

func (s *TokenDropServer) runtimeDir() (dir string, uid, gid uint32) {
	dir = s.RuntimeStateDir
	if dir == "" {
		dir = RuntimeStateDir
	}
	uid, gid = s.RuntimeUID, s.RuntimeGID
	if uid == 0 {
		uid = 10002
	}
	if gid == 0 {
		gid = 10002
	}
	return dir, uid, gid
}

func (s *TokenDropServer) verifyStateDir(dir string, uid, gid uint32) error {
	if s.VerifyTmpfs != nil {
		return s.VerifyTmpfs(dir, uid, gid)
	}
	return VerifyEphemeralTmpfs(dir, uid, gid)
}

func (s *TokenDropServer) authorizePeer(conn net.Conn) (PeerCred, error) {
	cred, err := s.peerCred(conn)
	if err != nil {
		return PeerCred{}, fmt.Errorf("%w: %w", ErrTokenDropPeerUnauthorized, err)
	}
	if !s.HasAllowedUID {
		return PeerCred{}, fmt.Errorf("%w: allowed peer uid is not configured", ErrTokenDropPeerUnauthorized)
	}
	if slices.Contains(s.DenyUIDs, cred.UID) {
		return PeerCred{}, fmt.Errorf("%w: peer uid %d is denied", ErrTokenDropPeerUnauthorized, cred.UID)
	}
	if cred.UID != s.AllowedUID {
		return PeerCred{}, fmt.Errorf("%w: peer uid %d is not allowed", ErrTokenDropPeerUnauthorized, cred.UID)
	}
	if s.RequireGID && cred.GID != s.AllowedGID {
		return PeerCred{}, fmt.Errorf("%w: peer gid %d is not allowed", ErrTokenDropPeerUnauthorized, cred.GID)
	}
	return cred, nil
}

func readBoundedTokenDropLine(r io.Reader) ([]byte, error) {
	br := bufio.NewReaderSize(io.LimitReader(r, MaxTokenDropFrameBytes+1), MaxTokenDropFrameBytes+1)
	line, err := br.ReadBytes('\n')
	if len(line) > MaxTokenDropFrameBytes {
		clear(line)
		return nil, ErrTokenDropFrameTooLarge
	}
	if err != nil {
		clear(line)
		if errors.Is(err, io.EOF) {
			if len(line) == 0 {
				return nil, fmt.Errorf("%w: empty frame", ErrTokenDropInvalidFrame)
			}
			return nil, fmt.Errorf("%w: frame missing newline", ErrTokenDropInvalidFrame)
		}
		return nil, err
	}
	return line, nil
}

func writeTokenDropResponse(w io.Writer, resp TokenDropResponse) {
	_ = json.NewEncoder(w).Encode(resp)
}

func finishTokenDropConnResponse(conn net.Conn, resp TokenDropResponse) {
	writeTokenDropResponse(conn, resp)
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	_ = conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	var drain [MaxTokenDropFrameBytes + 64]byte
	defer clear(drain[:])
	_, _ = io.CopyBuffer(io.Discard, io.LimitReader(conn, MaxTokenDropFrameBytes+64), drain[:])
}

func redactTokenString(msg, secret string) string {
	if secret == "" || msg == "" {
		return msg
	}
	return strings.ReplaceAll(msg, secret, "[REDACTED]")
}

func (s *TokenDropServer) handleConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(s.timeout()))

	cred, err := s.authorizePeer(conn)
	if err != nil {
		if s.Logger != nil {
			s.Logger.Warn("rejected tokendrop.sock peer", "error", err)
		}
		finishTokenDropConnResponse(conn, TokenDropResponse{OK: false, ErrorCode: ErrCodeTokenDropUnauthorized, Error: "peer unauthorized"})
		return
	}

	line, err := readBoundedTokenDropLine(conn)
	if err != nil {
		code := ErrCodeTokenDropInvalidFrame
		msg := "invalid tokendrop frame"
		if errors.Is(err, ErrTokenDropFrameTooLarge) {
			code = ErrCodeTokenDropFrameTooLarge
			msg = "tokendrop frame exceeds 512 bytes"
		}
		finishTokenDropConnResponse(conn, TokenDropResponse{OK: false, ErrorCode: code, Error: msg})
		return
	}
	defer clear(line)

	frame, err := DecodeTokenDropFrame(line)
	if err != nil {
		code := ErrCodeTokenDropInvalidFrame
		if errors.Is(err, ErrTokenDropFrameTooLarge) {
			code = ErrCodeTokenDropFrameTooLarge
		}
		finishTokenDropConnResponse(conn, TokenDropResponse{OK: false, ErrorCode: code, Error: err.Error()})
		return
	}

	if s.ExpectedInstanceID == "" || frame.InstanceID != s.ExpectedInstanceID {
		finishTokenDropConnResponse(conn, TokenDropResponse{OK: false, ErrorCode: ErrCodeTokenDropInstanceMismatch, Error: "instance_id mismatch"})
		return
	}
	if s.ExpectedPlacementID == "" || frame.PlacementID != s.ExpectedPlacementID {
		finishTokenDropConnResponse(conn, TokenDropResponse{OK: false, ErrorCode: ErrCodeTokenDropPlacementMismatch, Error: "placement_id mismatch"})
		return
	}

	tokenBytes := []byte(frame.Token)
	defer clear(tokenBytes)

	if errCode, err := s.writeBootstrapToken(tokenBytes); err != nil {
		safeErr := redactTokenString(err.Error(), frame.Token)
		if s.Logger != nil {
			s.Logger.Warn("tokendrop write failed", "peer_uid", cred.UID, "instance_id", frame.InstanceID, "placement_id", frame.PlacementID, "run_id", frame.RunID, "error_code", errCode)
		}
		finishTokenDropConnResponse(conn, TokenDropResponse{OK: false, ErrorCode: errCode, Error: safeErr})
		return
	}

	if s.OnDelivered != nil {
		redacted := frame
		redacted.Token = ""
		s.OnDelivered(redacted)
	}
	finishTokenDropConnResponse(conn, TokenDropResponse{OK: true})
}

func (s *TokenDropServer) writeBootstrapToken(token []byte) (string, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	stateDir, runtimeUID, runtimeGID := s.runtimeDir()
	if err := s.verifyStateDir(stateDir, runtimeUID, runtimeGID); err != nil {
		return ErrCodeTokenDropUnsafeMount, fmt.Errorf("runtime state tmpfs check failed: %w", err)
	}
	if err := VerifyNoSymlinksUnder(stateDir, "identity"); err != nil {
		return ErrCodeTokenDropUnsafeMount, fmt.Errorf("unsafe identity path: %w", err)
	}

	parent, err := os.OpenRoot(stateDir)
	if err != nil {
		return ErrCodeTokenDropUnsafeMount, fmt.Errorf("open runtime state root: %w", err)
	}
	defer func() { _ = parent.Close() }()

	parentInfo, err := parent.Stat(".")
	if err != nil {
		return ErrCodeTokenDropUnsafeMount, fmt.Errorf("stat runtime state root: %w", err)
	}
	idInfo, err := parent.Lstat("identity")
	if err != nil {
		return ErrCodeTokenDropUnsafeMount, fmt.Errorf("lstat runtime identity dir: %w", err)
	}
	if idInfo.Mode()&os.ModeSymlink != 0 || !idInfo.IsDir() ||
		idInfo.Mode()&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0o700 {
		return ErrCodeTokenDropUnsafeMount, errors.New("identity directory must be a non-symlink 0700 directory without special mode bits")
	}
	if pSt, ok := parentInfo.Sys().(*syscall.Stat_t); ok {
		if iSt, ok := idInfo.Sys().(*syscall.Stat_t); ok {
			if pSt.Dev != iSt.Dev {
				return ErrCodeTokenDropUnsafeMount, errors.New("identity directory must remain on the verified tmpfs device")
			}
			if iSt.Uid != pSt.Uid || iSt.Gid != pSt.Gid {
				return ErrCodeTokenDropUnsafeMount, errors.New("identity directory owner must match verified runtime state dir")
			}
			if s.VerifyTmpfs == nil && (iSt.Uid != runtimeUID || iSt.Gid != runtimeGID) {
				return ErrCodeTokenDropUnsafeMount, errors.New("identity directory owner must match runtime uid/gid")
			}
		}
	}

	idRoot, err := parent.OpenRoot("identity")
	if err != nil {
		return ErrCodeTokenDropUnsafeMount, fmt.Errorf("open identity root: %w", err)
	}
	defer func() { _ = idRoot.Close() }()

	pinnedInfo, err := idRoot.Stat(".")
	if err != nil || !os.SameFile(idInfo, pinnedInfo) {
		return ErrCodeTokenDropUnsafeMount, errors.New("identity directory changed during verification")
	}

	if existing, lerr := idRoot.Lstat(TokenDropTokenFile); lerr == nil {
		if existing.Mode()&os.ModeSymlink != 0 || !existing.Mode().IsRegular() {
			return ErrCodeTokenDropUnsafeMount, errors.New("existing bootstrap-token target must be a regular file")
		}
		if eSt, ok := existing.Sys().(*syscall.Stat_t); ok && eSt.Nlink > 1 {
			return ErrCodeTokenDropUnsafeMount, errors.New("existing bootstrap-token target must not be a hard link")
		}
	} else if !errors.Is(lerr, os.ErrNotExist) {
		return ErrCodeTokenDropWriteFailed, fmt.Errorf("lstat existing bootstrap-token: %w", lerr)
	}

	tmpName := ".tokendrop-" + rand.Text()
	f, err := idRoot.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrCodeTokenDropWriteFailed, fmt.Errorf("create temp token file: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = idRoot.Remove(tmpName)
		}
	}()
	fInfo, err := f.Stat()
	if err != nil || !fInfo.Mode().IsRegular() {
		_ = f.Close()
		return ErrCodeTokenDropUnsafeMount, errors.New("temp token file is not a regular file")
	}
	if fSt, ok := fInfo.Sys().(*syscall.Stat_t); ok && fSt.Nlink != 1 {
		_ = f.Close()
		return ErrCodeTokenDropUnsafeMount, errors.New("temp token file has unexpected link count")
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return ErrCodeTokenDropWriteFailed, fmt.Errorf("chmod temp token file: %w", err)
	}
	if s.ChownTokenFile && os.Geteuid() == 0 {
		if err := f.Chown(int(runtimeUID), int(runtimeGID)); err != nil {
			_ = f.Close()
			return ErrCodeTokenDropWriteFailed, fmt.Errorf("chown temp token file: %w", err)
		}
	}
	if _, err := f.Write(token); err != nil {
		_ = f.Close()
		return ErrCodeTokenDropWriteFailed, fmt.Errorf("write temp token file: %w", err)
	}
	if err := f.Close(); err != nil {
		return ErrCodeTokenDropWriteFailed, fmt.Errorf("close temp token file: %w", err)
	}
	if err := idRoot.Rename(tmpName, TokenDropTokenFile); err != nil {
		return ErrCodeTokenDropWriteFailed, fmt.Errorf("commit bootstrap-token: %w", err)
	}
	cleanup = false
	return "", nil
}

func SendTokenDropUnix(ctx context.Context, socketPath string, frame TokenDropFrame) error {
	if socketPath == "" {
		socketPath = DefaultTokenDropSocketPath
	}
	wire, err := EncodeTokenDropFrame(frame)
	if err != nil {
		return err
	}
	defer clear(wire)

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return fmt.Errorf("dial tokendrop socket: %w", err)
	}
	defer func() { _ = conn.Close() }()

	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(defaultTokenDropTimeout)
	}
	_ = conn.SetDeadline(deadline)

	_, writeErr := conn.Write(wire)
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	rawResp, readErr := io.ReadAll(io.LimitReader(conn, maxTokenDropResponseBytes+1))
	if readErr == nil && len(rawResp) > 0 && len(rawResp) <= maxTokenDropResponseBytes {
		var resp TokenDropResponse
		if json.Unmarshal(bytes.TrimSpace(rawResp), &resp) == nil && !resp.OK {
			safeErr := redactTokenString(resp.Error, frame.Token)
			if resp.ErrorCode != "" {
				return fmt.Errorf("tokendrop rejected (%s): %s", resp.ErrorCode, safeErr)
			}
			return fmt.Errorf("tokendrop rejected: %s", safeErr)
		}
	}
	if writeErr != nil {
		return fmt.Errorf("write tokendrop frame: %w", writeErr)
	}
	if readErr != nil {
		return fmt.Errorf("read tokendrop response: %w", readErr)
	}
	if len(rawResp) > maxTokenDropResponseBytes {
		return errors.New("tokendrop response exceeds maximum size")
	}
	var resp TokenDropResponse
	if err := json.Unmarshal(bytes.TrimSpace(rawResp), &resp); err != nil {
		return fmt.Errorf("decode tokendrop response: %w", err)
	}
	if !resp.OK {
		safeErr := redactTokenString(resp.Error, frame.Token)
		if resp.ErrorCode != "" {
			return fmt.Errorf("tokendrop rejected (%s): %s", resp.ErrorCode, safeErr)
		}
		return fmt.Errorf("tokendrop rejected: %s", safeErr)
	}
	return nil
}

func RunTokenDropClient(ctx context.Context, socketPath string, stdin io.Reader, stdout io.Writer) error {
	if stdin == nil || stdout == nil {
		return errors.New("stdin and stdout are required")
	}
	line, err := readBoundedTokenDropLine(stdin)
	if err != nil {
		code := ErrCodeTokenDropInvalidFrame
		if errors.Is(err, ErrTokenDropFrameTooLarge) {
			code = ErrCodeTokenDropFrameTooLarge
		}
		writeTokenDropResponse(stdout, TokenDropResponse{OK: false, ErrorCode: code, Error: err.Error()})
		return err
	}
	defer clear(line)

	frame, err := DecodeTokenDropFrame(line)
	if err != nil {
		code := ErrCodeTokenDropInvalidFrame
		if errors.Is(err, ErrTokenDropFrameTooLarge) {
			code = ErrCodeTokenDropFrameTooLarge
		}
		writeTokenDropResponse(stdout, TokenDropResponse{OK: false, ErrorCode: code, Error: err.Error()})
		return err
	}
	if err := SendTokenDropUnix(ctx, socketPath, frame); err != nil {
		safeErr := redactTokenString(err.Error(), frame.Token)
		writeTokenDropResponse(stdout, TokenDropResponse{OK: false, ErrorCode: ErrCodeTokenDropWriteFailed, Error: safeErr})
		return errors.New(safeErr)
	}
	writeTokenDropResponse(stdout, TokenDropResponse{OK: true})
	return nil
}
