package runtimeagent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type IdentityConfig struct {
	InstanceID       string
	EnrollAddr       string
	ServerName       string
	CAFingerprint    string
	Token            string
	Dir              string
	EgressProxy      string
	Version          string
	WaitForTokenFile bool
	Logger           *slog.Logger

	enrollFn       func(ctx context.Context, addr, serverName, caFingerprint, token string, node *tunnelv1.NodeInfo, opts ...grpc.DialOption) (*tunnel.Enrollment, error)
	tokenPollWait  time.Duration
	onWatcherClose func()
}

const (
	BootstrapTokenFile     = "bootstrap-token"
	NeedsTokenFile         = ".needs-token"
	EnvTunnelTokenDelivery = "OPENGENT_TUNNEL_TOKEN_DELIVERY" //nolint:gosec // env var name, not a credential
	TokenDeliveryFile      = "file"
)

const (
	identityCert = "instance.pem"
	identityKey  = "instance-key.pem"
	identityCA   = "ca.pem"
)

type cachedPlaceholder struct {
	value string
	info  os.FileInfo
}

type Identity struct {
	dir string
	CA  *x509.Certificate
	mu  sync.Mutex
	crt tls.Certificate

	placeholder           atomic.Pointer[cachedPlaceholder]
	afterPlaceholderWrite func()

	enrollCfg  IdentityConfig
	hasEnroll  bool
	agent      *Agent
	onReenroll func(context.Context, IdentityConfig) (*Identity, error)
	nowFunc    func() time.Time
	retryDelay time.Duration
}

func (i *Identity) bindAgent(a *Agent) {
	if i == nil {
		return
	}
	i.mu.Lock()
	i.agent = a
	i.mu.Unlock()
}

func (i *Identity) now() time.Time {
	i.mu.Lock()
	fn := i.nowFunc
	i.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (i *Identity) renewRetryInterval() time.Duration {
	i.mu.Lock()
	d := i.retryDelay
	i.mu.Unlock()
	if d > 0 {
		return d
	}
	return time.Minute
}

func (i *Identity) Certificate() (*tls.Certificate, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	c := i.crt
	return &c, nil
}

func (i *Identity) Replace(cert tls.Certificate) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if err := writeIdentity(i.dir, cert, nil); err != nil {
		return err
	}
	i.crt = cert
	i.placeholder.Store(nil)
	return nil
}

func (i *Identity) InvalidatePlaceholder() {
	if i == nil {
		return
	}
	i.mu.Lock()
	i.placeholder.Store(nil)
	i.mu.Unlock()
}

var _ tunnel.CertStore = (*Identity)(nil)

const (
	enrollRetryInitial     = 200 * time.Millisecond
	enrollRetryMax         = 5 * time.Second
	tokenFilePollInterval  = 20 * time.Millisecond
	tokenWatchFallbackWait = 250 * time.Millisecond
)

func waitTokenPoll(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	select {
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func ensureNeedsTokenMarker(dir string) error {
	if _, err := os.Lstat(filepath.Join(dir, NeedsTokenFile)); err == nil {
		return nil
	}
	return writeNeedsTokenMarker(dir)
}

func shouldWaitForTokenFile(cfg IdentityConfig) bool {
	return cfg.WaitForTokenFile || cfg.Token == ""
}

func clearStaleIdentityFiles(dir string) {
	for _, name := range []string{identityCert, identityKey, identityCA} {
		_ = os.Remove(filepath.Join(dir, name))
	}
}

func writeNeedsTokenMarker(dir string) error {
	return writeFileAtomic(filepath.Join(dir, NeedsTokenFile), []byte("1\n"), 0o600)
}

func removeNeedsTokenMarker(dir string) {
	_ = os.Remove(filepath.Join(dir, NeedsTokenFile))
}

func claimBootstrapToken(dir, fallbackToken string) (token string, usingFile bool, pendingPath string, err error) {
	tokenFile := filepath.Join(dir, BootstrapTokenFile)
	pendingToken := tokenFile + ".pending"
	claimedToken := tokenFile + ".claimed"
	if _, err := os.Stat(claimedToken); errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(tokenFile, claimedToken); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", false, pendingToken, fmt.Errorf("claim bootstrap token: %w", err)
		}
	} else if err != nil {
		return "", false, pendingToken, fmt.Errorf("inspect claimed bootstrap token: %w", err)
	}
	if b, err := os.ReadFile(claimedToken); err == nil { //nolint:gosec // 固定的本机目录
		if strings.TrimSpace(string(b)) != "" {
			if err := os.Rename(claimedToken, pendingToken); err != nil {
				return "", false, pendingToken, fmt.Errorf("save pending bootstrap token: %w", err)
			}
		} else if err := os.Remove(claimedToken); err != nil {
			return "", false, pendingToken, fmt.Errorf("remove empty bootstrap token: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, pendingToken, fmt.Errorf("read claimed bootstrap token: %w", err)
	}
	if b, err := os.ReadFile(pendingToken); err == nil { //nolint:gosec // 固定的本机目录
		if t := strings.TrimSpace(string(b)); t != "" {
			return t, true, pendingToken, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, pendingToken, fmt.Errorf("read bootstrap token: %w", err)
	}
	return strings.TrimSpace(fallbackToken), false, pendingToken, nil
}

func newEnrolledIdentity(cfg IdentityConfig, ca *x509.Certificate, crt tls.Certificate) *Identity {
	reEnroll := cfg
	reEnroll.Token = ""
	reEnroll.WaitForTokenFile = true
	return &Identity{
		dir:       cfg.Dir,
		CA:        ca,
		crt:       crt,
		enrollCfg: reEnroll,
		hasEnroll: cfg.EnrollAddr != "",
	}
}

func LoadOrEnrollIdentity(ctx context.Context, cfg IdentityConfig) (*Identity, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("prepare identity directory: %w", err)
	}
	if id, err := loadIdentity(cfg.Dir, cfg.InstanceID, cfg.CAFingerprint); err == nil {
		removeNeedsTokenMarker(cfg.Dir)
		id.enrollCfg = cfg
		id.enrollCfg.Token = ""
		id.enrollCfg.WaitForTokenFile = true
		id.hasEnroll = cfg.EnrollAddr != ""
		cfg.Logger.InfoContext(ctx, "instance certificate loaded", "expires_at", id.crt.Leaf.NotAfter)
		return id, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		cfg.Logger.WarnContext(ctx, "saved instance certificate is unusable; enrolling again", "error", err)
	}
	clearStaleIdentityFiles(cfg.Dir)
	if err := writeNeedsTokenMarker(cfg.Dir); err != nil {
		return nil, fmt.Errorf("mark identity needs token: %w", err)
	}
	probe, err := os.CreateTemp(cfg.Dir, ".probe-")
	if err != nil {
		return nil, fmt.Errorf("identity directory is not writable: %w", err)
	}
	_ = probe.Close()
	_ = os.Remove(probe.Name())

	var opts []grpc.DialOption
	if cfg.EgressProxy != "" {
		proxy, err := url.Parse(cfg.EgressProxy)
		if err != nil || proxy.Host == "" {
			return nil, fmt.Errorf("invalid egress proxy %q", cfg.EgressProxy)
		}
		opts = append(opts, grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			return dialViaProxy(ctx, proxy.Host, addr)
		}))
	}
	waitForFile := shouldWaitForTokenFile(cfg)
	fallbackToken := cfg.Token
	node := &tunnelv1.NodeInfo{Hostname: cfg.InstanceID, AgentVersion: cfg.Version}
	enrollFn := cfg.enrollFn
	if enrollFn == nil {
		enrollFn = tunnel.Enroll
	}
	pollInterval := cfg.tokenPollWait
	if pollInterval <= 0 {
		pollInterval = tokenFilePollInterval
	}
	var watcher *tokenDirWatcher
	if waitForFile {
		watcher = newTokenDirWatcher(cfg.Dir)
		defer func() {
			watcher.Close()
			if cfg.onWatcherClose != nil {
				cfg.onWatcherClose()
			}
		}()
	}
	retryDelay := enrollRetryInitial
	for {
		watcher.Drain()
		token, usingFile, pendingToken, err := claimBootstrapToken(cfg.Dir, fallbackToken)
		if err != nil {
			return nil, err
		}
		if token == "" {
			if !waitForFile {
				return nil, errors.New("no instance certificate and no bootstrap token")
			}
			_ = ensureNeedsTokenMarker(cfg.Dir)
			if err := watcher.Wait(ctx, pollInterval); err != nil {
				return nil, err
			}
			if id, lerr := loadIdentity(cfg.Dir, cfg.InstanceID, cfg.CAFingerprint); lerr == nil {
				removeNeedsTokenMarker(cfg.Dir)
				return newEnrolledIdentity(cfg, id.CA, id.crt), nil
			}
			continue
		}
		ectx, cancel := context.WithTimeout(ctx, 30*time.Second)
		e, err := enrollFn(ectx, cfg.EnrollAddr, cfg.ServerName, cfg.CAFingerprint, token, node, opts...)
		cancel()
		if err == nil {
			if e.NodeID != cfg.InstanceID {
				return nil, fmt.Errorf("enrolled as %s, want %s", e.NodeID, cfg.InstanceID)
			}
			if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
				return nil, err
			}
			if err := writeIdentity(cfg.Dir, e.Cert, e.CA); err != nil {
				return nil, fmt.Errorf("save instance certificate: %w", err)
			}
			if usingFile {
				if err := os.Remove(pendingToken); err != nil && !errors.Is(err, os.ErrNotExist) {
					cfg.Logger.WarnContext(ctx, "remove used bootstrap token", "error", err)
				}
			}
			removeNeedsTokenMarker(cfg.Dir)
			cfg.Logger.InfoContext(ctx, "instance certificate issued", "expires_at", e.Cert.Leaf.NotAfter)
			return newEnrolledIdentity(cfg, e.CA, e.Cert), nil
		}
		if status.Code(errors.Unwrap(err)) == codes.PermissionDenied || status.Code(err) == codes.PermissionDenied {
			if !waitForFile {
				return nil, fmt.Errorf("instance bootstrap token rejected: %w", err)
			}
			cfg.Logger.WarnContext(ctx, "bootstrap token rejected; waiting for replacement", "error", err)
			if usingFile {
				_ = os.Remove(pendingToken)
			} else {
				fallbackToken = ""
			}
			_ = writeNeedsTokenMarker(cfg.Dir)
			timer := time.NewTimer(retryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
			retryDelay = min(retryDelay*2, enrollRetryMax)
			continue
		}
		cfg.Logger.WarnContext(ctx, "instance enrollment failed; retrying", "error", err, "retry_in", retryDelay)
		timer := time.NewTimer(retryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		retryDelay = min(retryDelay*2, enrollRetryMax)
	}
}

func loadIdentity(dir, instanceID, caFingerprint string) (*Identity, error) {
	dirInfo, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if dirInfo.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("identity directory %s has overly permissive mode %04o", dir, dirInfo.Mode().Perm())
	}
	crt, err := tls.LoadX509KeyPair(filepath.Join(dir, identityCert), filepath.Join(dir, identityKey))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("load instance certificate: %w", err)
	}
	caPEM, err := os.ReadFile(filepath.Join(dir, identityCA)) //nolint:gosec // 固定的本机目录
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(caPEM)
	if blk == nil {
		return nil, errors.New("ca.pem: no certificate")
	}
	ca, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return nil, err
	}
	if wantFP := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(caFingerprint), ":", "")); wantFP != "" {
		if gotFP := tunnel.CertificateFingerprint(ca); gotFP != wantFP {
			return nil, errors.New("saved ca.pem does not match pinned CA fingerprint")
		}
	}
	leaf := crt.Leaf
	if err := leaf.CheckSignatureFrom(ca); err != nil {
		return nil, fmt.Errorf("saved certificate is not signed by ca.pem: %w", err)
	}
	if id, err := pki.InstanceIDFromCertificate(leaf); err != nil || id != instanceID {
		return nil, fmt.Errorf("saved certificate does not belong to instance %s", instanceID)
	}
	if !time.Now().Before(leaf.NotAfter) {
		return nil, errors.New("saved instance certificate has expired")
	}
	return &Identity{dir: dir, CA: ca, crt: crt}, nil
}

func writeIdentity(dir string, cert tls.Certificate, ca *x509.Certificate) error {
	key, ok := cert.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return errors.New("instance key must be ECDSA")
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	if ca != nil {
		if err := writeFileAtomic(filepath.Join(dir, identityCA), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw}), 0o600); err != nil {
			return err
		}
	}
	if err := writeFileAtomic(filepath.Join(dir, identityKey), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		return err
	}
	var certPEM []byte
	for _, c := range cert.Certificate {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c})...)
	}
	return writeFileAtomic(filepath.Join(dir, identityCert), certPEM, 0o600)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

var errEgressRefused = errors.New("egress proxy refused CONNECT")

func isConnectHandshakeRefusal(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

func dialViaProxy(ctx context.Context, proxy, addr string) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", proxy)
	if err != nil {
		return nil, err
	}
	canceled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
		close(canceled)
	})
	defer stop()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: addr}, Host: addr, Header: http.Header{}}
	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		if ctx.Err() == nil && (errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)) {
			return nil, fmt.Errorf("%w %s: %w", errEgressRefused, addr, err)
		}
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		_ = conn.Close()
		if ctx.Err() == nil && isConnectHandshakeRefusal(err) {
			return nil, fmt.Errorf("%w %s: %w", errEgressRefused, addr, err)
		}
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("%w %s: %s", errEgressRefused, addr, resp.Status)
	}
	if !stop() {
		<-canceled
		return nil, ctx.Err()
	}
	_ = conn.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: conn, r: br}, nil
	}
	return conn, nil
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func (i *Identity) CredentialClient(serverName, proxy string) (*http.Client, error) {
	var proxyURL *url.URL
	if proxy != "" {
		u, err := url.Parse(proxy)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("invalid egress proxy %q", proxy)
		}
		proxyURL = u
	}
	return &http.Client{Transport: &rotatingTransport{id: i, serverName: serverName, proxy: proxyURL}}, nil
}

const rotatingTransportMaxIdleConnsPerHost = 64

type rotatingTransport struct {
	id         *Identity
	serverName string
	proxy      *url.URL
	mu         sync.RWMutex
	serial     *big.Int
	tr         *http.Transport
}

func (r *rotatingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tr, err := r.current()
	if err != nil {
		return nil, err
	}
	return tr.RoundTrip(req)
}

func (r *rotatingTransport) current() (*http.Transport, error) {
	crt, err := r.id.Certificate()
	if err != nil || crt == nil || crt.Leaf == nil {
		return nil, errors.New("instance certificate is unavailable")
	}
	r.mu.RLock()
	if r.tr != nil && r.serial != nil && r.serial.Cmp(crt.Leaf.SerialNumber) == 0 {
		tr := r.tr
		r.mu.RUnlock()
		return tr, nil
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tr != nil && r.serial != nil && r.serial.Cmp(crt.Leaf.SerialNumber) == 0 {
		return r.tr, nil
	}
	if r.tr != nil {
		r.tr.CloseIdleConnections()
	}
	r.id.mu.Lock()
	ca := r.id.CA
	r.id.mu.Unlock()
	pool := x509.NewCertPool()
	if ca != nil {
		pool.AddCert(ca)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = rotatingTransportMaxIdleConnsPerHost
	tr.Proxy = nil
	if r.proxy != nil {
		tr.Proxy = http.ProxyURL(r.proxy)
	}
	tr.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: pool, ServerName: r.serverName, Certificates: []tls.Certificate{*crt},
	}
	r.serial, r.tr = new(big.Int).Set(crt.Leaf.SerialNumber), tr
	return tr, nil
}

func (i *Identity) handleExpiredIdentity(ctx context.Context, logger *slog.Logger) bool {
	i.mu.Lock()
	agent := i.agent
	dir := i.dir
	hasEnroll := i.hasEnroll
	enrollCfg := i.enrollCfg
	enrollFn := i.onReenroll
	i.crt = tls.Certificate{}
	i.placeholder.Store(nil)
	i.mu.Unlock()

	if agent != nil {
		agent.ClearIdentity()
	}
	if dir != "" {
		clearStaleIdentityFiles(dir)
		if err := writeNeedsTokenMarker(dir); err != nil {
			logger.WarnContext(ctx, "mark expired identity needs token", "error", err)
		}
	}
	if !hasEnroll && enrollFn == nil {
		logger.WarnContext(ctx, "instance certificate expired without enrollment configuration")
		return false
	}
	if enrollFn == nil {
		enrollFn = LoadOrEnrollIdentity
	}
	enrollCfg.Token = ""
	enrollCfg.WaitForTokenFile = true
	enrollCfg.Logger = logger
	logger.WarnContext(ctx, "instance certificate expired; waiting for replacement bootstrap token")
	next, err := enrollFn(ctx, enrollCfg)
	if err != nil {
		if ctx.Err() == nil {
			logger.ErrorContext(ctx, "re-enroll expired instance identity", "error", err)
		}
		return false
	}
	nextCert, err := next.Certificate()
	if err != nil || nextCert == nil || nextCert.Leaf == nil {
		return false
	}
	i.mu.Lock()
	i.CA = next.CA
	i.crt = *nextCert
	i.placeholder.Store(nil)
	agent = i.agent
	i.mu.Unlock()
	if agent != nil {
		agent.SetIdentity(i)
	}
	return true
}

func (i *Identity) RenewLoop(ctx context.Context, endpoint, serverName, proxy string, logger *slog.Logger) {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	client, err := i.CredentialClient(serverName, proxy)
	if err != nil {
		logger.ErrorContext(ctx, "instance certificate renewal disabled", "error", err)
		return
	}
	for {
		crt, err := i.Certificate()
		if err != nil || crt == nil || crt.Leaf == nil || !i.now().Before(crt.Leaf.NotAfter) {
			if !i.handleExpiredIdentity(ctx, logger) {
				return
			}
			client, err = i.CredentialClient(serverName, proxy)
			if err != nil {
				logger.ErrorContext(ctx, "instance certificate renewal disabled", "error", err)
				return
			}
			continue
		}
		life := crt.Leaf.NotAfter.Sub(crt.Leaf.NotBefore)
		wait := crt.Leaf.NotAfter.Add(-life / 3).Sub(i.now())
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		if !i.now().Before(crt.Leaf.NotAfter) {
			continue
		}
		if err := i.renew(ctx, client, endpoint); err != nil {
			logger.WarnContext(ctx, "renew instance certificate", "error", err)
			remaining := crt.Leaf.NotAfter.Sub(i.now())
			if remaining <= 0 {
				continue
			}
			retryWait := min(i.renewRetryInterval(), remaining)
			timer := time.NewTimer(retryWait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}
		c, _ := i.Certificate()
		logger.InfoContext(ctx, "instance certificate renewed", "expires_at", c.Leaf.NotAfter)
	}
}

func (i *Identity) renew(ctx context.Context, client *http.Client, endpoint string) error {
	crt, err := i.Certificate()
	if err != nil || crt == nil || crt.Leaf == nil {
		return errors.New("instance certificate is unavailable")
	}
	key, csr, err := pki.NewKeyAndCSR(crt.Leaf.Subject.CommonName)
	if err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, "https://"+endpoint+"/v1/certificate", bytes.NewReader(csr))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/pkcs10")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	der, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("renewal rejected: %s", resp.Status)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return fmt.Errorf("parse renewed certificate: %w", err)
	}
	return i.Replace(tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf})
}
