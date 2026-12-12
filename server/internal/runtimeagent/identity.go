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
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	InstanceID    string
	EnrollAddr    string
	ServerName    string
	CAFingerprint string
	Token         string
	// og-runtime 0700 tmpfs 目录（容器重启消失，不进快照）。
	Dir         string
	EgressProxy string
	Version     string
	Logger      *slog.Logger
}

// 沙箱重建时补发的新引导令牌，优先于已失效的环境变量令牌，保存身份后仅删本次所用文件。
const BootstrapTokenFile = "bootstrap-token"

const (
	identityCert = "instance.pem"
	identityKey  = "instance-key.pem"
	identityCA   = "ca.pem"
)

type Identity struct {
	dir string
	CA  *x509.Certificate
	mu  sync.Mutex
	crt tls.Certificate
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
	return nil
}

var _ tunnel.CertStore = (*Identity)(nil)

const (
	enrollRetryInitial = 200 * time.Millisecond
	enrollRetryMax     = 5 * time.Second
)

func LoadOrEnrollIdentity(ctx context.Context, cfg IdentityConfig) (*Identity, error) {
	tokenFile := filepath.Join(cfg.Dir, BootstrapTokenFile)
	if id, err := loadIdentity(cfg.Dir, cfg.InstanceID, cfg.CAFingerprint); err == nil {
		cfg.Logger.InfoContext(ctx, "instance certificate loaded", "expires_at", id.crt.Leaf.NotAfter)
		return id, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		cfg.Logger.WarnContext(ctx, "saved instance certificate is unusable; enrolling again", "error", err)
	}
	// Claim token before RPC so a concurrent platform replacement keeps its name and isn't deleted.
	// Retain claimed file on any failure (including cancel/save error).
	pendingToken := tokenFile + ".pending"
	claimedToken := tokenFile + ".claimed"
	// Recover interrupted claim first; stage separately so empty publication cannot clobber usable pending token.
	if _, err := os.Stat(claimedToken); errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(tokenFile, claimedToken); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("claim bootstrap token: %w", err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("inspect claimed bootstrap token: %w", err)
	}
	if b, err := os.ReadFile(claimedToken); err == nil { //nolint:gosec // 固定的本机目录
		if strings.TrimSpace(string(b)) != "" {
			if err := os.Rename(claimedToken, pendingToken); err != nil {
				return nil, fmt.Errorf("save pending bootstrap token: %w", err)
			}
		} else if err := os.Remove(claimedToken); err != nil {
			return nil, fmt.Errorf("remove empty bootstrap token: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read claimed bootstrap token: %w", err)
	}
	usingFile := false
	if b, err := os.ReadFile(pendingToken); err == nil { //nolint:gosec // 固定的本机目录
		if token := strings.TrimSpace(string(b)); token != "" {
			cfg.Token, usingFile = token, true
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read bootstrap token: %w", err)
	}
	if cfg.Token == "" {
		return nil, errors.New("no instance certificate and no bootstrap token")
	}
	// 先确认能保存证书再兑换令牌：令牌只能使用一次，兑换后保存失败会让之后的重试全部被拒。
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("prepare identity directory: %w", err)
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
	node := &tunnelv1.NodeInfo{Hostname: cfg.InstanceID, AgentVersion: cfg.Version}
	retryDelay := enrollRetryInitial
	for {
		ectx, cancel := context.WithTimeout(ctx, 30*time.Second)
		e, err := tunnel.Enroll(ectx, cfg.EnrollAddr, cfg.ServerName, cfg.CAFingerprint, cfg.Token, node, opts...)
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
			cfg.Logger.InfoContext(ctx, "instance certificate issued", "expires_at", e.Cert.Leaf.NotAfter)
			return &Identity{dir: cfg.Dir, CA: e.CA, crt: e.Cert}, nil
		}
		if status.Code(errors.Unwrap(err)) == codes.PermissionDenied || status.Code(err) == codes.PermissionDenied {
			return nil, fmt.Errorf("instance bootstrap token rejected: %w", err)
		}
		cfg.Logger.WarnContext(ctx, "instance enrollment failed; retrying", "error", err, "retry_in", retryDelay)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(retryDelay):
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
	// DialContext 只管建连；CONNECT 握手中的阻塞读写也必须响应提前取消。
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
	// 把连接交给调用方前撤销回调；拨号 context 后续取消不能关闭已建立的隧道。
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

// Read 优先消费 CONNECT 响应解析器预读的数据，避免丢失隧道起始字节。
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

// 证书轮换时换新 http.Transport 并关闭旧空闲连接，防复用过期客户端证书。
type rotatingTransport struct {
	id         *Identity
	serverName string
	proxy      *url.URL
	mu         sync.Mutex
	serial     string
	tr         *http.Transport
}

func (r *rotatingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return r.current().RoundTrip(req)
}

func (r *rotatingTransport) current() *http.Transport {
	crt, _ := r.id.Certificate()
	serial := crt.Leaf.SerialNumber.Text(16)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tr != nil && r.serial == serial {
		return r.tr
	}
	if r.tr != nil {
		r.tr.CloseIdleConnections()
	}
	pool := x509.NewCertPool()
	pool.AddCert(r.id.CA)
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	if r.proxy != nil {
		tr.Proxy = http.ProxyURL(r.proxy)
	}
	tr.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: pool, ServerName: r.serverName, Certificates: []tls.Certificate{*crt},
	}
	r.serial, r.tr = serial, tr
	return tr
}

func (i *Identity) RenewLoop(ctx context.Context, endpoint, serverName, proxy string, logger *slog.Logger) {
	client, err := i.CredentialClient(serverName, proxy)
	if err != nil {
		logger.ErrorContext(ctx, "instance certificate renewal disabled", "error", err)
		return
	}
	for {
		crt, _ := i.Certificate()
		life := crt.Leaf.NotAfter.Sub(crt.Leaf.NotBefore)
		wait := time.Until(crt.Leaf.NotAfter.Add(-life / 3))
		if wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
		if err := i.renew(ctx, client, endpoint); err != nil {
			logger.WarnContext(ctx, "renew instance certificate", "error", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Minute):
			}
			continue
		}
		c, _ := i.Certificate()
		logger.InfoContext(ctx, "instance certificate renewed", "expires_at", c.Leaf.NotAfter)
	}
}

func (i *Identity) renew(ctx context.Context, client *http.Client, endpoint string) error {
	crt, _ := i.Certificate()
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
