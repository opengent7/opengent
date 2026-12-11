package magpieplugin

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/egress"
	egresspolicy "github.com/opengent7/opengent/server/internal/egress/policy"
)

const (
	proxyTokenHeader       = "X-OpenGent-Proxy-Token" //nolint:gosec // G101: HTTP header name, not a credential
	proxyTargetURLHeader   = "X-OpenGent-Target-URL"
	proxyTargetMethodHdr   = "X-OpenGent-Target-Method"
	proxyRedirectHeader    = "X-OpenGent-Redirect"
	proxyReqHeadersHeader  = "X-OpenGent-Req-Headers"
	proxyRespStatusHeader  = "X-OpenGent-Resp-Status"
	proxyRespHeadersHeader = "X-OpenGent-Resp-Headers"
	proxyMaxRedirects      = 8
	proxyMaxReqBodyBytes   = 32 << 20
	proxyMaxRespBodyBytes  = 64 << 20
	proxyDialTimeout       = 15 * time.Second
)

// egressProxy 为 Magpie 插件子进程提供受 Go egress.GuardPublicTransport 保护的出站代理（优先 Unix Domain Socket，
// 配合 bwrap --unshare-all 空网络命名空间彻底阻断插件绕过代理直连宿主机回环/内网/云元数据）。
type egressProxy struct {
	srv           *http.Server
	ln            net.Listener
	unixLn        net.Listener
	unixDir       string
	unixPath      string
	url           string
	token         string
	allowLoopback bool
	client        *http.Client
}

func startEgressProxy(allowLoopback bool) (*egressProxy, error) {
	tokBytes := make([]byte, 32)
	if _, err := rand.Read(tokBytes); err != nil {
		return nil, fmt.Errorf("generate egress proxy token: %w", err)
	}
	token := hex.EncodeToString(tokBytes)

	// Prefer a short private Unix socket path well under the 104/108-byte sun_path limit.
	tmpRoot := ""
	if len(filepath.Join(os.TempDir(), "ogp-1234567890", "p.sock")) > 95 {
		tmpRoot = "/tmp"
	}
	var unixDir, unixPath string
	var unixLn net.Listener
	if dir, derr := os.MkdirTemp(tmpRoot, "ogp-*"); derr == nil {
		cand := filepath.Join(dir, "p.sock")
		if uln, lerr := net.Listen("unix", cand); lerr == nil {
			_ = os.Chmod(cand, 0o600)
			unixDir = dir
			unixPath = cand
			unixLn = uln
		} else {
			_ = os.RemoveAll(dir)
		}
	}

	var tcpLn net.Listener
	var proxyURL string
	if unixLn == nil {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, fmt.Errorf("listen egress proxy: %w", err)
		}
		tcpLn = ln
		proxyURL = "http://" + ln.Addr().String() + "/proxy"
	}

	var tr http.RoundTripper
	if allowLoopback {
		base := http.DefaultTransport.(*http.Transport).Clone()
		base.Proxy = nil
		if base.MaxIdleConns < 256 {
			base.MaxIdleConns = 256
		}
		if base.MaxIdleConnsPerHost < 64 {
			base.MaxIdleConnsPerHost = 64
		}
		tr = base
	} else {
		tr = egress.GuardPublicTransport(nil, nil)
	}

	p := &egressProxy{
		ln:            tcpLn,
		unixLn:        unixLn,
		unixDir:       unixDir,
		unixPath:      unixPath,
		url:           proxyURL,
		token:         token,
		allowLoopback: allowLoopback,
		client: &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/proxy", p.handleProxy)
	p.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	if unixLn != nil {
		go func() {
			_ = p.srv.Serve(unixLn)
		}()
	}
	if tcpLn != nil {
		go func() {
			_ = p.srv.Serve(tcpLn)
		}()
	}
	return p, nil
}

func (p *egressProxy) close() {
	if p == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = p.srv.Shutdown(ctx)
	if p.unixDir != "" {
		_ = os.RemoveAll(p.unixDir)
	}
}

func (p *egressProxy) checkTargetURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("invalid upstream URL")
	}
	if u.User != nil {
		return nil, errors.New("userinfo not allowed in upstream URL")
	}
	// Always block cloud metadata addresses, even when allowLoopback is enabled for local tests.
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if egresspolicy.ForbiddenHost(host) {
		return nil, errors.New("blocked cloud metadata host")
	}
	if ip, perr := netip.ParseAddr(host); perr == nil && egresspolicy.ForbiddenAddr(ip) {
		return nil, errors.New("blocked cloud metadata host")
	}
	if !p.allowLoopback {
		if egresspolicy.IsPrivateHost(host) || egresspolicy.CheckURL(u) != nil {
			return nil, errors.New("blocked private or metadata destination")
		}
	}
	return u, nil
}

func isRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func sameProxyOrigin(a, b *url.URL) bool {
	portOf := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if strings.EqualFold(u.Scheme, "https") {
			return "443"
		}
		return "80"
	}
	if !strings.EqualFold(a.Hostname(), b.Hostname()) {
		return false
	}
	if strings.EqualFold(a.Scheme, b.Scheme) && portOf(a) == portOf(b) {
		return true
	}
	return strings.EqualFold(a.Scheme, "http") && strings.EqualFold(b.Scheme, "https") && portOf(a) == "80" && portOf(b) == "443"
}

func stripCrossOriginCredHeaders(h http.Header) http.Header {
	out := h.Clone()
	for k := range out {
		lk := strings.ToLower(k)
		if lk == "authorization" || lk == "proxy-authorization" || lk == "cookie" ||
			lk == "x-api-key" || lk == "api-key" || lk == "x-goog-api-key" ||
			strings.HasSuffix(lk, "-api-key") || strings.HasSuffix(lk, "-token") {
			out.Del(k)
		}
	}
	return out
}

func (p *egressProxy) handleProxy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	gotTok := r.Header.Get(proxyTokenHeader)
	if len(gotTok) != len(p.token) || subtle.ConstantTimeCompare([]byte(gotTok), []byte(p.token)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	rawURL := r.Header.Get(proxyTargetURLHeader)
	firstURL, err := p.checkTargetURL(rawURL)
	if err != nil {
		writeProxyError(w, http.StatusForbidden, err.Error())
		return
	}
	method := strings.ToUpper(strings.TrimSpace(r.Header.Get(proxyTargetMethodHdr)))
	if method == "" {
		method = http.MethodGet
	}
	redirectMode := strings.ToLower(strings.TrimSpace(r.Header.Get(proxyRedirectHeader)))
	if redirectMode == "" {
		redirectMode = "follow"
	}

	reqHeaders := make(http.Header)
	if encHdr := strings.TrimSpace(r.Header.Get(proxyReqHeadersHeader)); encHdr != "" {
		rawHdr, derr := base64.StdEncoding.DecodeString(encHdr)
		if derr != nil {
			writeProxyError(w, http.StatusBadRequest, "invalid proxy headers encoding")
			return
		}
		var parsed map[string][]string
		if uerr := json.Unmarshal(rawHdr, &parsed); uerr != nil {
			writeProxyError(w, http.StatusBadRequest, "invalid proxy headers payload")
			return
		}
		for k, vals := range parsed {
			lk := strings.ToLower(strings.TrimSpace(k))
			if lk == "" || lk == "host" || lk == "content-length" || lk == "connection" || lk == "transfer-encoding" {
				continue
			}
			for _, v := range vals {
				reqHeaders.Add(k, v)
			}
		}
	}

	var bodyBytes []byte
	if r.Body != nil {
		rawBody, rerr := io.ReadAll(io.LimitReader(r.Body, proxyMaxReqBodyBytes+1))
		if rerr != nil {
			writeProxyError(w, http.StatusBadRequest, "failed to read request body")
			return
		}
		if len(rawBody) > proxyMaxReqBodyBytes {
			writeProxyError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		if len(rawBody) > 0 {
			bodyBytes = rawBody
		}
	}

	curURL := firstURL
	curMethod := method
	curHeaders := reqHeaders
	curBody := bodyBytes

	var resp *http.Response
	for hop := 0; hop <= proxyMaxRedirects; hop++ {
		var bodyReader io.Reader
		if len(curBody) > 0 {
			bodyReader = bytes.NewReader(curBody)
		}
		outReq, rerr := http.NewRequestWithContext(r.Context(), curMethod, curURL.String(), bodyReader) //nolint:gosec // G704: egress proxy validates scheme/userinfo and dials solely via egress.GuardPublicTransport
		if rerr != nil {
			writeProxyError(w, http.StatusBadRequest, "invalid upstream request")
			return
		}
		outReq.Header = curHeaders.Clone()
		res, derr := p.client.Do(outReq) //nolint:gosec // Guarded by egress.GuardPublicTransport with per-hop URL checks
		if derr != nil {
			if errors.Is(derr, egress.ErrForbiddenDestination) {
				writeProxyError(w, http.StatusForbidden, "blocked private or metadata destination")
				return
			}
			writeProxyError(w, http.StatusBadGateway, "upstream request failed")
			return
		}
		loc := res.Header.Get("Location")
		if !isRedirectStatus(res.StatusCode) || loc == "" {
			resp = res
			break
		}
		if redirectMode == "manual" {
			resp = res
			break
		}
		if redirectMode == "error" {
			_ = res.Body.Close()
			writeProxyError(w, http.StatusBadGateway, "redirect blocked by redirect=error")
			return
		}
		_ = res.Body.Close()
		if hop == proxyMaxRedirects {
			writeProxyError(w, http.StatusBadGateway, "too many redirects")
			return
		}
		ref, perr := url.Parse(loc)
		if perr != nil {
			writeProxyError(w, http.StatusBadGateway, "invalid redirect location")
			return
		}
		nextURL, cerr := p.checkTargetURL(curURL.ResolveReference(ref).String())
		if cerr != nil {
			writeProxyError(w, http.StatusForbidden, cerr.Error())
			return
		}
		if !sameProxyOrigin(firstURL, nextURL) {
			curHeaders = stripCrossOriginCredHeaders(curHeaders)
		}
		if res.StatusCode == http.StatusSeeOther || ((res.StatusCode == http.StatusMovedPermanently || res.StatusCode == http.StatusFound) && curMethod == http.MethodPost) {
			curMethod = http.MethodGet
			curBody = nil
			curHeaders.Del("Content-Type")
			curHeaders.Del("Content-Length")
		}
		curURL = nextURL
	}
	if resp == nil {
		writeProxyError(w, http.StatusBadGateway, "no upstream response")
		return
	}
	defer func() { _ = resp.Body.Close() }()

	respHdrMap := make(map[string][]string, len(resp.Header))
	for k, vals := range resp.Header {
		cp := make([]string, len(vals))
		copy(cp, vals)
		respHdrMap[strings.ToLower(k)] = cp
	}
	hdrJSON, _ := json.Marshal(respHdrMap)
	w.Header().Set(proxyRespStatusHeader, strconv.Itoa(resp.StatusCode))
	w.Header().Set(proxyRespHeadersHeader, base64.StdEncoding.EncodeToString(hdrJSON))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)

	flusher, canFlush := w.(http.Flusher)
	buf := make([]byte, 32<<10)
	var written int64
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if written+int64(n) > proxyMaxRespBodyBytes {
				return
			}
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			written += int64(n)
			if canFlush {
				flusher.Flush()
			}
		}
		if rerr != nil {
			return
		}
	}
}

func writeProxyError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
