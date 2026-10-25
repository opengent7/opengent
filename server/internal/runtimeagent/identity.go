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
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// IdentityConfig 是兑换实例证书的引导配置（需求文档 §8.8.3；M2 U3、V1），来自实例启动时注入的环境变量。所有目标的实例
// 都有实例证书：没有节点的目标用它建立实例主动隧道，节点型目标用它访问模型凭据代换端点（D-057）。
type IdentityConfig struct {
	InstanceID    string
	EnrollAddr    string
	ServerName    string
	CAFingerprint string
	// Token 是一次性引导令牌；兑换后证书保存在 Dir，Runtime Agent 重启后从这里读取（令牌已失效）。
	Token string
	// Dir 是 og-runtime 的 0700 目录（tmpfs：容器重启后消失，不进入快照）。
	Dir string
	// EgressProxy 不为空时经它（HTTP CONNECT）访问注册服务：节点型目标的实例只能经出站代理访问平台。
	EgressProxy string
	Version     string
	Logger      *slog.Logger
}

// BootstrapTokenFile 是 Dir 中补发的引导令牌（sandbox.TokenFile）：恢复时重新创建容器的沙箱平台由驱动写入，没有证书时
// 优先于环境变量中的令牌（创建时的令牌已经用过）。成功保存身份后只删除本次使用的文件。
const BootstrapTokenFile = "bootstrap-token"

// 证书文件。
const (
	identityCert = "instance.pem"
	identityKey  = "instance-key.pem"
	identityCA   = "ca.pem"
)

// Identity 是实例证书（tunnel.CertStore）：证书轮换后原子替换文件。
type Identity struct {
	dir string
	CA  *x509.Certificate
	mu  sync.Mutex
	crt tls.Certificate
}

// Certificate 返回当前证书。
func (i *Identity) Certificate() (*tls.Certificate, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	c := i.crt
	return &c, nil
}

// Replace 保存轮换后的证书。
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

// enrollRetry 是注册失败（平台暂不可达）时的重试间隔。
const enrollRetry = 5 * time.Second

// LoadOrEnrollIdentity 读取已保存的实例证书；没有（或不属于本实例、已过期）时用引导令牌兑换并保存。平台暂不可达时
// 重试直到 ctx 结束；令牌被拒绝（已用、过期、实例已删除）时返回错误。
func LoadOrEnrollIdentity(ctx context.Context, cfg IdentityConfig) (*Identity, error) {
	tokenFile := filepath.Join(cfg.Dir, BootstrapTokenFile)
	if id, err := loadIdentity(cfg.Dir, cfg.InstanceID); err == nil {
		cfg.Logger.InfoContext(ctx, "instance certificate loaded", "expires_at", id.crt.Leaf.NotAfter)
		return id, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		cfg.Logger.WarnContext(ctx, "saved instance certificate is unusable; enrolling again", "error", err)
	}
	// Claim the file before enrollment. A replacement published during the RPC
	// keeps its original name and must not be deleted by this attempt. Retain
	// the claimed file on every failure, including cancellation and save errors.
	pendingToken := tokenFile + ".pending"
	claimedToken := tokenFile + ".claimed"
	// Stage separately so an empty publication cannot replace the last usable
	// pending token. Recover an interrupted claim before touching newer files.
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
		cfg.Logger.WarnContext(ctx, "instance enrollment failed; retrying", "error", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(enrollRetry):
		}
	}
}

func loadIdentity(dir, instanceID string) (*Identity, error) {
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
	leaf := crt.Leaf
	if id, err := pki.InstanceIDFromCertificate(leaf); err != nil || id != instanceID {
		return nil, fmt.Errorf("saved certificate does not belong to instance %s", instanceID)
	}
	if !time.Now().Before(leaf.NotAfter) {
		return nil, errors.New("saved instance certificate has expired")
	}
	return &Identity{dir: dir, CA: ca, crt: crt}, nil
}

// writeIdentity 原子写入私钥（0600）、证书与 CA（ca 为 nil 时不写）。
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

// dialViaProxy 经 HTTP CONNECT 代理建立到 addr 的 TCP 连接（出站代理按域名与端口放行）。
// errEgressRefused 表示出站代理拒绝了 CONNECT（例如实例刚连上隧道、出站策略还没下发）。
var errEgressRefused = errors.New("egress proxy refused CONNECT")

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
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		_ = conn.Close()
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

// CredentialClient 返回访问模型凭据代换端点的 HTTP 客户端（D-057）：以实例证书做 mTLS，只信任平台 CA 签发、名称为
// serverName 的服务端证书；proxy 不为空时经出站代理（CONNECT）访问。证书续期后改用新的连接池：端点只接受当前证书，
// 复用以旧证书建立的连接会被拒绝。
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

// rotatingTransport 为每张证书使用独立的 http.Transport，证书变化时换新并关闭旧的空闲连接。
type rotatingTransport struct {
	id         *Identity
	serverName string
	proxy      *url.URL
	mu         sync.Mutex
	serial     string
	tr         *http.Transport
}

// RoundTrip 使用当前实例证书的连接池，证书续期后不再复用旧连接。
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

// RenewLoop 在证书剩余有效期不足三分之一时经凭据代换端点续期（节点型目标的实例没有隧道，D-057），直到 ctx 结束。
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
