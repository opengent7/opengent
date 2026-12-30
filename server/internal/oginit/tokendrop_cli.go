package oginit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	EnvTokenDropSocket       = "OPENGENT_TOKENDROP_SOCKET" //nolint:gosec // G101: environment variable name, not a credential
	DefaultTokenDropPeerUser = "og-tokendrop"              //nolint:gosec // G101: unix account name, not a credential

	maxTokenDropEnvFileBytes = 256 << 10
	maxParentDirSymlinkHops  = 16
	tokenDropEnvInstanceID   = "OPENGENT_INSTANCE_ID"     //nolint:gosec // G101: environment variable name, not a credential
	tokenDropEnvPlacementID  = "OPENGENT_PLACEMENT_ID"    //nolint:gosec // G101: environment variable name, not a credential
	tokenDropEnvTunnelToken  = "OPENGENT_TUNNEL_TOKEN"    //nolint:gosec // G101: environment variable name, not a credential
	tokenDropEnvBootstrapTok = "OPENGENT_BOOTSTRAP_TOKEN" //nolint:gosec // G101: environment variable name, not a credential
	tokenDropRuntimeUID      = uint32(10002)
	tokenDropRuntimeGID      = uint32(10002)
)

var (
	tokenDropDeniedUIDs = []uint32{0, 10001, 10002}
	tokenDropUmaskMu    sync.Mutex
)

type TokenDropServeConfig struct {
	SocketPath string
	EnvFile    string
	PeerUser   string
	StateDir   string
	Logger     *slog.Logger
}

type tokenDropServeDeps struct {
	lookupUser    func(username string) (*user.User, error)
	geteuid       func() int
	lchown        func(parentRoot *os.Root, baseName string, uid, gid int) error
	postBindLstat func(parentRoot *os.Root, baseName string) (os.FileInfo, error)
	peerCred      func(net.Conn) (PeerCred, error)
	verifyTmpfs   func(dir string, uid, gid uint32) error
	onReady       func(socketPath string)
}

type tokenDropBootstrapIdentity struct {
	InstanceID  string
	PlacementID string
}

type boundTokenDropSocket struct {
	lis        net.Listener
	parentRoot *os.Root
	baseName   string
	path       string
	boundInfo  os.FileInfo
}

func (b *boundTokenDropSocket) Close() {
	if b == nil {
		return
	}
	if b.lis != nil {
		_ = b.lis.Close()
	}
	if b.parentRoot != nil {
		removeSocketIfSameInode(b.parentRoot, b.baseName, b.boundInfo)
		_ = b.parentRoot.Close()
	}
}

func RunTokenDropClientCLI(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	envSocket := os.Getenv(EnvTokenDropSocket) //nolint:forbidigo // og-tokendrop-client inherits optional socket override from environment
	return runTokenDropClientCLI(ctx, args, envSocket, stdin, stdout)
}

func runTokenDropClientCLI(ctx context.Context, args []string, envSocket string, stdin io.Reader, stdout io.Writer) error {
	if stdout == nil {
		return errors.New("stdout is required")
	}
	failClient := func(msg string) error {
		writeTokenDropResponse(stdout, TokenDropResponse{
			OK:        false,
			ErrorCode: ErrCodeTokenDropInvalidFrame,
			Error:     msg,
		})
		return fmt.Errorf("%w: %s", ErrTokenDropInvalidFrame, msg)
	}

	fs := flag.NewFlagSet("og-tokendrop-client", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var socketFlag string
	fs.StringVar(&socketFlag, "socket", "", "")
	if err := fs.Parse(args); err != nil {
		return failClient("invalid arguments")
	}
	if fs.NArg() > 0 {
		return failClient("unexpected positional arguments")
	}

	socketSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "socket" {
			socketSet = true
		}
	})

	socketPath := DefaultTokenDropSocketPath
	if socketSet {
		socketPath = socketFlag
	} else if envSocket != "" {
		socketPath = envSocket
	}
	if err := validateAbsoluteFilePath(socketPath, "socket"); err != nil {
		return failClient(err.Error())
	}
	return RunTokenDropClient(ctx, socketPath, stdin, stdout)
}

func ParseTokenDropServeArgs(args []string) (TokenDropServeConfig, error) {
	fs := flag.NewFlagSet("tokendrop-serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	cfg := TokenDropServeConfig{
		SocketPath: DefaultTokenDropSocketPath,
		PeerUser:   DefaultTokenDropPeerUser,
		StateDir:   RuntimeStateDir,
	}
	fs.StringVar(&cfg.SocketPath, "socket", cfg.SocketPath, "")
	fs.StringVar(&cfg.EnvFile, "env-file", "", "")
	fs.StringVar(&cfg.PeerUser, "peer-user", cfg.PeerUser, "")
	fs.StringVar(&cfg.StateDir, "state-dir", cfg.StateDir, "")

	if err := fs.Parse(args); err != nil {
		return TokenDropServeConfig{}, fmt.Errorf("invalid tokendrop-serve arguments: %w", err)
	}
	if fs.NArg() > 0 {
		return TokenDropServeConfig{}, errors.New("tokendrop-serve does not accept positional arguments")
	}
	if err := validateTokenDropServeConfig(cfg); err != nil {
		return TokenDropServeConfig{}, err
	}
	return cfg, nil
}

func validateTokenDropServeConfig(cfg TokenDropServeConfig) error {
	if err := validateAbsoluteFilePath(cfg.SocketPath, "--socket"); err != nil {
		return err
	}
	if cfg.EnvFile == "" {
		return errors.New("--env-file is required")
	}
	if err := validateAbsoluteFilePath(cfg.EnvFile, "--env-file"); err != nil {
		return err
	}
	if err := validateAbsoluteDirPath(cfg.StateDir, "--state-dir"); err != nil {
		return err
	}
	if !validTokenDropField(cfg.PeerUser, 128) {
		return errors.New("--peer-user must be a valid non-empty user name")
	}
	return nil
}

func validateAbsoluteFilePath(p, label string) error {
	if p == "" || strings.ContainsRune(p, 0) || !filepath.IsAbs(p) {
		return fmt.Errorf("%s must be an absolute path", label)
	}
	if strings.HasSuffix(p, string(filepath.Separator)) || filepath.Clean(p) == string(filepath.Separator) {
		return fmt.Errorf("%s must reference a file path", label)
	}
	return nil
}

func validateAbsoluteDirPath(p, label string) error {
	if p == "" || strings.ContainsRune(p, 0) || !filepath.IsAbs(p) {
		return fmt.Errorf("%s must be an absolute path", label)
	}
	return nil
}

func RunTokenDropServeCLI(ctx context.Context, args []string, logger *slog.Logger) error {
	cfg, err := ParseTokenDropServeArgs(args)
	if err != nil {
		return err
	}
	cfg.Logger = logger
	return RunTokenDropServe(ctx, cfg)
}

func RunTokenDropServe(ctx context.Context, cfg TokenDropServeConfig) error {
	return runTokenDropServe(ctx, cfg, tokenDropServeDeps{})
}

func runTokenDropServe(ctx context.Context, cfg TokenDropServeConfig, deps tokenDropServeDeps) error {
	if err := validateTokenDropServeConfig(cfg); err != nil {
		return err
	}
	euidInt := os.Geteuid()
	if deps.geteuid != nil {
		euidInt = deps.geteuid()
	}
	if euidInt < 0 || euidInt > math.MaxInt32 {
		return fmt.Errorf("invalid effective uid %d", euidInt)
	}
	euid := uint32(euidInt)

	identity, err := loadTokenDropBootstrapEnv(cfg.EnvFile, euidInt)
	if err != nil {
		return err
	}

	lookup := user.Lookup
	if deps.lookupUser != nil {
		lookup = deps.lookupUser
	}
	peerUID, peerGID, err := resolveTokenDropPeerUser(cfg.PeerUser, lookup)
	if err != nil {
		return err
	}

	bound, err := bindTokenDropSocket(cfg.SocketPath, peerGID, euid, deps)
	if err != nil {
		return err
	}
	defer bound.Close()

	stopClose := context.AfterFunc(ctx, func() {
		_ = bound.lis.Close()
	})
	defer stopClose()

	srv := buildTokenDropServer(cfg, identity, peerUID, peerGID, deps)
	if cfg.Logger != nil {
		cfg.Logger.Info(
			"tokendrop listener ready",
			"socket", bound.path,
			"peer_user", cfg.PeerUser,
			"peer_uid", peerUID,
			"peer_gid", peerGID,
			"instance_id", identity.InstanceID,
			"placement_id", identity.PlacementID,
		)
	}
	if deps.onReady != nil {
		deps.onReady(bound.path)
	}
	return srv.ServeContext(ctx, bound.lis)
}

func buildTokenDropServer(cfg TokenDropServeConfig, identity tokenDropBootstrapIdentity, peerUID, peerGID uint32, deps tokenDropServeDeps) *TokenDropServer {
	return &TokenDropServer{
		PeerCred:            deps.peerCred,
		AllowedUID:          peerUID,
		HasAllowedUID:       true,
		AllowedGID:          peerGID,
		RequireGID:          true,
		DenyUIDs:            slices.Clone(tokenDropDeniedUIDs),
		RuntimeStateDir:     filepath.Clean(cfg.StateDir),
		RuntimeUID:          tokenDropRuntimeUID,
		RuntimeGID:          tokenDropRuntimeGID,
		VerifyTmpfs:         deps.verifyTmpfs,
		ChownTokenFile:      true,
		ExpectedInstanceID:  identity.InstanceID,
		ExpectedPlacementID: identity.PlacementID,
		Logger:              cfg.Logger,
	}
}

func validateTokenDropEnvFileOwnerAndMode(uid uint32, mode os.FileMode, euid int) error {
	if !mode.IsRegular() {
		return errors.New("bootstrap env file must be a regular file")
	}
	if mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return errors.New("bootstrap env file must not have special mode bits")
	}
	if perm := mode.Perm(); perm&0o077 != 0 {
		return fmt.Errorf("bootstrap env file permissions %#o must be 0600 or stricter", perm)
	}
	if euid == 0 && uid != 0 {
		return fmt.Errorf("bootstrap env file must be owned by uid 0, got uid %d", uid)
	}
	return nil
}

func loadTokenDropBootstrapEnv(path string, euid int) (tokenDropBootstrapIdentity, error) {
	if err := validateAbsoluteFilePath(path, "--env-file"); err != nil {
		return tokenDropBootstrapIdentity{}, err
	}
	linfo, err := os.Lstat(path)
	if err != nil {
		return tokenDropBootstrapIdentity{}, fmt.Errorf("stat bootstrap env file: %w", err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file must not be a symlink")
	}
	if !linfo.Mode().IsRegular() {
		return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file must be a regular file")
	}

	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file must not be a symlink")
		}
		return tokenDropBootstrapIdentity{}, fmt.Errorf("open bootstrap env file: %w", err)
	}
	f := os.NewFile(uintptr(fd), path) //nolint:gosec // G115: successful unix.Open returns a non-negative file descriptor
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return tokenDropBootstrapIdentity{}, fmt.Errorf("fstat bootstrap env file: %w", err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file ownership metadata unavailable")
	}
	if err := validateTokenDropEnvFileOwnerAndMode(st.Uid, info.Mode(), euid); err != nil {
		return tokenDropBootstrapIdentity{}, err
	}
	if info.Size() > maxTokenDropEnvFileBytes {
		return tokenDropBootstrapIdentity{}, fmt.Errorf("bootstrap env file exceeds %d bytes", maxTokenDropEnvFileBytes)
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxTokenDropEnvFileBytes+1))
	if err != nil {
		return tokenDropBootstrapIdentity{}, fmt.Errorf("read bootstrap env file: %w", err)
	}
	defer clear(raw)
	if len(raw) > maxTokenDropEnvFileBytes {
		return tokenDropBootstrapIdentity{}, fmt.Errorf("bootstrap env file exceeds %d bytes", maxTokenDropEnvFileBytes)
	}

	return parseTokenDropBootstrapEnvJSON(raw)
}

func parseTokenDropBootstrapEnvJSON(raw []byte) (tokenDropBootstrapIdentity, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file contains malformed json")
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file must be a json object")
	}

	seen := make(map[string]struct{})
	var identity tokenDropBootstrapIdentity
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file contains malformed json")
		}
		key, ok := keyTok.(string)
		if !ok {
			return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file contains malformed json")
		}
		trimmedKey := strings.TrimSpace(key)
		if key == tokenDropEnvTunnelToken || trimmedKey == tokenDropEnvTunnelToken {
			return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file must not contain " + tokenDropEnvTunnelToken)
		}
		if key == tokenDropEnvBootstrapTok || trimmedKey == tokenDropEnvBootstrapTok {
			return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file must not contain " + tokenDropEnvBootstrapTok)
		}
		if _, dup := seen[key]; dup {
			return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file contains duplicate key")
		}
		seen[key] = struct{}{}

		valTok, err := dec.Token()
		if err != nil {
			return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file contains malformed json")
		}
		val, ok := valTok.(string)
		if !ok {
			return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file values must be strings")
		}
		switch key {
		case tokenDropEnvInstanceID:
			identity.InstanceID = val
		case tokenDropEnvPlacementID:
			identity.PlacementID = val
		}
	}

	endTok, err := dec.Token()
	if err != nil {
		return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file contains malformed json")
	}
	if endDelim, ok := endTok.(json.Delim); !ok || endDelim != '}' {
		return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file contains malformed json")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file contains trailing json data")
	}

	if !validTokenDropField(identity.InstanceID, 128) {
		return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file missing or invalid " + tokenDropEnvInstanceID)
	}
	if !validTokenDropField(identity.PlacementID, 128) {
		return tokenDropBootstrapIdentity{}, errors.New("bootstrap env file missing or invalid " + tokenDropEnvPlacementID)
	}
	return identity, nil
}

func resolveTokenDropPeerUser(peerUser string, lookup func(string) (*user.User, error)) (uid, gid uint32, err error) {
	if !validTokenDropField(peerUser, 128) {
		return 0, 0, errors.New("peer user name is invalid")
	}
	u, err := lookup(peerUser)
	if err != nil || u == nil {
		return 0, 0, fmt.Errorf("lookup peer user %q: %w", peerUser, err)
	}
	uid, err = parseTokenDropUnixID(u.Uid, "uid")
	if err != nil {
		return 0, 0, fmt.Errorf("peer user %q %w", peerUser, err)
	}
	gid, err = parseTokenDropUnixID(u.Gid, "gid")
	if err != nil {
		return 0, 0, fmt.Errorf("peer user %q %w", peerUser, err)
	}
	if slices.Contains(tokenDropDeniedUIDs, uid) {
		return 0, 0, fmt.Errorf("peer user %q resolves to disallowed uid %d", peerUser, uid)
	}
	return uid, gid, nil
}

func parseTokenDropUnixID(raw, label string) (uint32, error) {
	if raw == "" {
		return 0, fmt.Errorf("%s is empty", label)
	}
	v, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || v == math.MaxUint32 || v > math.MaxInt32 {
		return 0, fmt.Errorf("invalid %s %q", label, raw)
	}
	return uint32(v), nil
}

func validateTrustedDirMeta(path string, uid uint32, mode os.FileMode, euid uint32) error {
	if mode&os.ModeSymlink != 0 || !mode.IsDir() {
		return fmt.Errorf("socket parent path %s is not a directory", path)
	}
	if perm := mode.Perm(); perm&0o022 != 0 {
		return fmt.Errorf("socket parent directory %s permissions %#o must not be group- or world-writable", path, perm)
	}
	if euid == 0 {
		if uid != 0 {
			return fmt.Errorf("socket parent directory %s must be owned by uid 0, got uid %d", path, uid)
		}
		return nil
	}
	if uid != 0 && uid != euid {
		return fmt.Errorf("socket parent directory %s must be owned by uid 0 or %d, got uid %d", path, euid, uid)
	}
	return nil
}

func validateTrustedDirInfo(path string, info os.FileInfo, euid uint32) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("socket parent directory %s ownership metadata unavailable", path)
	}
	return validateTrustedDirMeta(path, st.Uid, info.Mode(), euid)
}

func splitAbsUnixPath(cleanAbs string) []string {
	trimmed := strings.TrimPrefix(cleanAbs, string(filepath.Separator))
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, string(filepath.Separator))
}

func validateTrustedSocketParentDir(parentDir string, euid uint32) (string, error) {
	canonical, _, err := walkTrustedSocketParentDir(parentDir, euid, false, os.Lstat, os.Readlink)
	return canonical, err
}

func ensureTrustedSocketParentDir(parentDir string, euid uint32) (string, os.FileInfo, error) {
	return walkTrustedSocketParentDir(parentDir, euid, true, os.Lstat, os.Readlink)
}

func walkTrustedSocketParentDir(
	parentDir string,
	euid uint32,
	createMissing bool,
	lstatFn func(string) (os.FileInfo, error),
	readlinkFn func(string) (string, error),
) (string, os.FileInfo, error) {
	if err := validateAbsoluteDirPath(parentDir, "socket parent directory"); err != nil {
		return "", nil, err
	}
	cleanTarget := filepath.Clean(parentDir)
	hops := 0

	for {
		rootInfo, err := lstatFn(string(filepath.Separator))
		if err != nil {
			return "", nil, fmt.Errorf("lstat root directory: %w", err)
		}
		if err := validateTrustedDirInfo(string(filepath.Separator), rootInfo, euid); err != nil {
			return "", nil, err
		}

		parts := splitAbsUnixPath(cleanTarget)
		cur := string(filepath.Separator)
		curInfo := rootInfo
		restarted := false

		for i, part := range parts {
			isFinal := i == len(parts)-1
			next := filepath.Join(cur, part)
			info, err := lstatFn(next)
			if err != nil {
				if createMissing && errors.Is(err, os.ErrNotExist) {
					if mkErr := os.Mkdir(next, 0o755); mkErr != nil && !errors.Is(mkErr, os.ErrExist) { //nolint:gosec // G301: socket parent directory requires 0755 traversal for og-tokendrop
						return "", nil, fmt.Errorf("create socket parent directory %s: %w", next, mkErr)
					}
					info, err = lstatFn(next)
				}
				if err != nil {
					return "", nil, fmt.Errorf("lstat socket parent directory %s: %w", next, err)
				}
			}

			if info.Mode()&os.ModeSymlink != 0 {
				st, ok := info.Sys().(*syscall.Stat_t)
				if !ok {
					return "", nil, fmt.Errorf("socket parent symlink %s ownership metadata unavailable", next)
				}
				if isFinal {
					return "", nil, fmt.Errorf("socket parent directory %s must not be a symlink", next)
				}
				if st.Uid != 0 {
					return "", nil, fmt.Errorf("socket parent ancestor symlink %s must be owned by uid 0, got uid %d", next, st.Uid)
				}
				hops++
				if hops > maxParentDirSymlinkHops {
					return "", nil, fmt.Errorf("socket parent directory %s exceeds symlink limit", parentDir)
				}
				linkTarget, rerr := readlinkFn(next)
				if rerr != nil {
					return "", nil, fmt.Errorf("readlink socket parent ancestor %s: %w", next, rerr)
				}
				rest := parts[i+1:]
				if filepath.IsAbs(linkTarget) {
					cleanTarget = filepath.Clean(filepath.Join(append([]string{linkTarget}, rest...)...))
				} else {
					cleanTarget = filepath.Clean(filepath.Join(append([]string{cur, linkTarget}, rest...)...))
				}
				restarted = true
				break
			}

			if err := validateTrustedDirInfo(next, info, euid); err != nil {
				return "", nil, err
			}
			cur = next
			curInfo = info
		}

		if !restarted {
			return cur, curInfo, nil
		}
	}
}

func bindTokenDropSocket(socketPath string, peerGID, euid uint32, deps tokenDropServeDeps) (*boundTokenDropSocket, error) {
	if err := validateAbsoluteFilePath(socketPath, "--socket"); err != nil {
		return nil, err
	}
	cleanPath := filepath.Clean(socketPath)
	parentDir := filepath.Dir(cleanPath)
	baseName := filepath.Base(cleanPath)

	trustedParent, validatedInfo, err := ensureTrustedSocketParentDir(parentDir, euid)
	if err != nil {
		return nil, err
	}

	parentRoot, err := os.OpenRoot(trustedParent)
	if err != nil {
		return nil, fmt.Errorf("open trusted socket parent directory: %w", err)
	}
	closeParentRoot := true
	defer func() {
		if closeParentRoot {
			_ = parentRoot.Close()
		}
	}()

	pinnedParentInfo, err := parentRoot.Stat(".")
	if err != nil {
		return nil, fmt.Errorf("stat pinned socket parent directory: %w", err)
	}
	if !os.SameFile(validatedInfo, pinnedParentInfo) {
		return nil, errors.New("socket parent directory changed during verification")
	}
	if err := validateTrustedDirInfo(trustedParent, pinnedParentInfo, euid); err != nil {
		return nil, err
	}

	if existing, lerr := parentRoot.Lstat(baseName); lerr == nil {
		if existing.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("refusing to replace non-socket path at tokendrop socket location")
		}
		if err := parentRoot.Remove(baseName); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("remove stale tokendrop socket: %w", err)
		}
	} else if !errors.Is(lerr, os.ErrNotExist) {
		return nil, fmt.Errorf("lstat tokendrop socket path: %w", lerr)
	}

	resolvedPath := filepath.Join(trustedParent, baseName)
	lis, err := listenUnixRestricted(resolvedPath)
	if err != nil {
		return nil, fmt.Errorf("listen tokendrop socket: %w", err)
	}
	if ul, ok := lis.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}

	postParentInfo, perr := os.Lstat(trustedParent)
	if perr != nil || !os.SameFile(pinnedParentInfo, postParentInfo) {
		_ = lis.Close()
		cleanupNewlyBoundSocket(parentRoot, pinnedParentInfo, trustedParent, baseName, euid)
		return nil, errors.New("socket parent directory changed during binding")
	}

	lstatBound := func(root *os.Root, name string) (os.FileInfo, error) {
		return root.Lstat(name)
	}
	if deps.postBindLstat != nil {
		lstatBound = deps.postBindLstat
	}
	boundInfo, err := lstatBound(parentRoot, baseName)
	if err != nil || boundInfo == nil || boundInfo.Mode()&os.ModeSocket == 0 {
		_ = lis.Close()
		cleanupNewlyBoundSocket(parentRoot, pinnedParentInfo, trustedParent, baseName, euid)
		return nil, errors.New("failed to verify newly bound tokendrop socket")
	}
	if _, ok := boundInfo.Sys().(*syscall.Stat_t); !ok {
		_ = lis.Close()
		cleanupNewlyBoundSocket(parentRoot, pinnedParentInfo, trustedParent, baseName, euid)
		return nil, errors.New("tokendrop socket inode metadata unavailable")
	}

	bound := &boundTokenDropSocket{
		lis:        lis,
		parentRoot: parentRoot,
		baseName:   baseName,
		path:       resolvedPath,
		boundInfo:  boundInfo,
	}
	if err := applyTokenDropSocketOwnershipAndMode(bound, peerGID, euid, deps); err != nil {
		bound.Close()
		closeParentRoot = false
		return nil, err
	}

	closeParentRoot = false
	return bound, nil
}

func applyTokenDropSocketOwnershipAndMode(bound *boundTokenDropSocket, peerGID, euid uint32, deps tokenDropServeDeps) error {
	if euid == 0 {
		lchownFn := func(root *os.Root, name string, uid, gid int) error {
			return root.Lchown(name, uid, gid)
		}
		if deps.lchown != nil {
			lchownFn = deps.lchown
		}
		if err := lchownFn(bound.parentRoot, bound.baseName, 0, int(peerGID)); err != nil {
			return fmt.Errorf("lchown tokendrop socket: %w", err)
		}
	}

	preChmodInfo, err := bound.parentRoot.Lstat(bound.baseName)
	if err != nil || preChmodInfo.Mode()&os.ModeSocket == 0 || !os.SameFile(bound.boundInfo, preChmodInfo) {
		return errors.New("tokendrop socket changed before chmod")
	}
	if err := bound.parentRoot.Chmod(bound.baseName, 0o660); err != nil { //nolint:gosec // G302: tokendrop.sock requires 0660 root:og-tokendrop
		return fmt.Errorf("chmod tokendrop socket: %w", err)
	}

	postInfo, err := bound.parentRoot.Lstat(bound.baseName)
	if err != nil || postInfo.Mode()&os.ModeSocket == 0 || !os.SameFile(bound.boundInfo, postInfo) {
		return errors.New("tokendrop socket changed during binding")
	}
	if postInfo.Mode().Perm() != 0o660 {
		return fmt.Errorf("tokendrop socket mode %#o does not match 0660", postInfo.Mode().Perm())
	}
	if euid == 0 && deps.lchown == nil {
		postSt, ok := postInfo.Sys().(*syscall.Stat_t)
		if !ok || postSt.Uid != 0 || postSt.Gid != peerGID {
			return errors.New("tokendrop socket ownership mismatch after lchown")
		}
	}
	return nil
}

func listenUnixRestricted(socketPath string) (net.Listener, error) {
	tokenDropUmaskMu.Lock()
	oldMask := syscall.Umask(0o177)
	defer func() {
		syscall.Umask(oldMask)
		tokenDropUmaskMu.Unlock()
	}()
	return net.Listen("unix", socketPath)
}

func removeSocketIfSameInode(parentRoot *os.Root, baseName string, boundInfo os.FileInfo) {
	if parentRoot == nil || boundInfo == nil {
		return
	}
	curInfo, err := parentRoot.Lstat(baseName)
	if err != nil || curInfo.Mode()&os.ModeSocket == 0 || !os.SameFile(boundInfo, curInfo) {
		return
	}
	_ = parentRoot.Remove(baseName)
}

func isNewlyBoundOwnedSocket(info os.FileInfo, euid uint32) bool {
	if info == nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0o600 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == euid
}

func cleanupNewlyBoundSocket(parentRoot *os.Root, pinnedParentInfo os.FileInfo, trustedParent, baseName string, euid uint32) {
	if parentRoot != nil && pinnedParentInfo != nil {
		if curParent, err := os.Lstat(trustedParent); err == nil && os.SameFile(pinnedParentInfo, curParent) {
			if info, err := parentRoot.Lstat(baseName); err == nil && isNewlyBoundOwnedSocket(info, euid) {
				removeSocketIfSameInode(parentRoot, baseName, info)
			}
			return
		}
	}
	canonParent, validatedInfo, err := walkTrustedSocketParentDir(trustedParent, euid, false, os.Lstat, os.Readlink)
	if err != nil {
		return
	}
	curRoot, err := os.OpenRoot(canonParent)
	if err != nil {
		return
	}
	defer func() { _ = curRoot.Close() }()
	curPinned, err := curRoot.Stat(".")
	if err != nil || !os.SameFile(validatedInfo, curPinned) {
		return
	}
	if err := validateTrustedDirInfo(canonParent, curPinned, euid); err != nil {
		return
	}
	info, err := curRoot.Lstat(baseName)
	if err != nil || !isNewlyBoundOwnedSocket(info, euid) {
		return
	}
	removeSocketIfSameInode(curRoot, baseName, info)
}
