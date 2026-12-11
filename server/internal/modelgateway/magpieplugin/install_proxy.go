package magpieplugin

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/egress"
)

// installProxy 为 bun add / npm install 提供临时本机认证 HTTP/CONNECT 正向代理，
// 所有出站连接均经 egress.GuardedDialer(BlockPrivate+BlockLoopback) 与 GuardPublicTransport 校验，
// 防止传递依赖或 github: tarball URL 在安装阶段触发内网或云元数据 SSRF。
type installProxy struct {
	ln     net.Listener
	srv    *http.Server
	url    string
	auth   string
	dialer *egress.GuardedDialer
	tr     http.RoundTripper
}

func startInstallProxy() (*installProxy, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, fmt.Errorf("install proxy token: %w", err)
	}
	token := hex.EncodeToString(raw[:])
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen install proxy: %w", err)
	}
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("og:"+token))
	p := &installProxy{
		ln:   ln,
		url:  "http://og:" + token + "@" + ln.Addr().String(),
		auth: auth,
		dialer: &egress.GuardedDialer{
			Dialer:           net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second},
			BlockLoopback:    true,
			BlockDNSLoopback: true,
			BlockPrivate:     true,
		},
		tr: egress.GuardPublicTransport(nil, nil),
	}
	p.srv = &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		_ = p.srv.Serve(ln)
	}()
	return p, nil
}

func (p *installProxy) close() {
	if p == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = p.srv.Shutdown(ctx)
}

func (p *installProxy) authorized(r *http.Request) bool {
	got := strings.TrimSpace(r.Header.Get("Proxy-Authorization"))
	return subtle.ConstantTimeCompare([]byte(got), []byte(p.auth)) == 1
}

func (p *installProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.authorized(r) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="opengent-install"`)
		http.Error(w, "proxy authentication required", http.StatusProxyAuthRequired)
		return
	}
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	p.handleHTTP(w, r)
}

func (p *installProxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	target := r.Host
	if target == "" {
		http.Error(w, "missing target host", http.StatusBadRequest)
		return
	}
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(target, "443")
	}
	upstream, err := p.dialer.DialContext(r.Context(), "tcp", target)
	if err != nil {
		http.Error(w, "blocked or unreachable upstream", http.StatusForbidden)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = upstream.Close()
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	clientConn, buf, err := hj.Hijack()
	if err != nil {
		_ = upstream.Close()
		return
	}
	defer func() {
		_ = clientConn.Close()
		_ = upstream.Close()
	}()
	if _, err := io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	if buf != nil && buf.Reader.Buffered() > 0 {
		if _, err := io.CopyN(upstream, buf, int64(buf.Reader.Buffered())); err != nil {
			return
		}
	}
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(upstream, clientConn)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(clientConn, upstream)
		done <- struct{}{}
	}()
	<-done
}

func (p *installProxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL == nil || (r.URL.Scheme != "http" && r.URL.Scheme != "https") || r.URL.Host == "" {
		http.Error(w, "invalid proxy request URL", http.StatusBadRequest)
		return
	}
	outReq := r.Clone(r.Context())
	outReq.RequestURI = ""
	outReq.Header.Del("Proxy-Authorization")
	outReq.Header.Del("Proxy-Connection")
	resp, err := p.tr.RoundTrip(outReq)
	if err != nil {
		http.Error(w, "blocked or unreachable upstream", http.StatusForbidden)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	for k, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
