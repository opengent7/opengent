package gateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
)

func (p *CredentialProxy) serveMCPServerTest(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	if p.MCPProber == nil {
		http.NotFound(w, r)
		return
	}
	if !isControlPlane(leaf) {
		http.Error(w, "control plane certificate required", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req MCPProbeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || req.TenantID == "" || req.MCPServerID == "" {
		http.Error(w, "tenant_id and mcp_server_id are required", http.StatusBadRequest)
		return
	}
	start := p.now()
	up, err := p.MCPProber.MCPServerProbe(r.Context(), req.TenantID, req.MCPServerID)
	var res MCPProbeResult
	switch {
	case errors.Is(err, ErrMCPServerNotFound):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(connectionNotFoundBody))
		return
	case errors.Is(err, ErrMCPMissingSecret):
		end := p.now()
		res = MCPProbeResult{
			OK: false, ErrorClass: domain.MCPProxyErrorMissingSecret, Transport: normalizeMCPTransport(up.Transport),
			LatencyMS: max(end.Sub(start).Milliseconds(), 0), CheckedAt: end.UTC(),
		}
	case err != nil:
		p.Logger.ErrorContext(r.Context(), "load mcp server for test", "tenant_id", req.TenantID, "mcp_server_id", req.MCPServerID, "error", err)
		end := p.now()
		res = MCPProbeResult{
			OK: false, ErrorClass: domain.MCPProxyErrorInternal, Transport: normalizeMCPTransport(up.Transport),
			LatencyMS: max(end.Sub(start).Milliseconds(), 0), CheckedAt: end.UTC(),
		}
	default:
		res = p.probeMCPServer(r.Context(), up)
	}
	p.Logger.InfoContext(r.Context(), "mcp server test", "tenant_id", req.TenantID, "mcp_server_id", req.MCPServerID,
		"transport", res.Transport, "ok", res.OK, "error_class", res.ErrorClass, "status_code", res.StatusCode, "latency_ms", res.LatencyMS)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

func normalizeMCPTransport(t string) string {
	if t == "sse" {
		return "sse"
	}
	return "streamable_http"
}

const (
	mcpProbeInitBody     = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"opengent-probe","version":"1.0"}}}`
	mcpProbeMaxBodyBytes = 64 << 10
)

func (p *CredentialProxy) probeMCPServer(ctx context.Context, up MCPUpstream) MCPProbeResult {
	start := p.now()
	transport := normalizeMCPTransport(up.Transport)
	done := func(class string, status int) MCPProbeResult {
		end := p.now()
		return MCPProbeResult{
			OK:         class == "",
			ErrorClass: class,
			Transport:  transport,
			StatusCode: status,
			LatencyMS:  max(end.Sub(start).Milliseconds(), 0),
			CheckedAt:  end.UTC(),
		}
	}
	if up.BuiltinWebSearch != nil {
		return p.probeBuiltinWebSearch(ctx, up)
	}
	if p.checkMCPURL(up.BaseURL) != nil {
		return done(domain.MCPProxyErrorForbiddenAddress, 0)
	}
	ctx, cancel := context.WithTimeout(ctx, MCPTestTimeout)
	defer cancel()
	var (
		req *http.Request
		err error
	)
	if transport == "sse" {
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, up.BaseURL.String(), nil)
		if err == nil {
			req.Header.Set("Accept", "text/event-stream")
		}
	} else {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, up.BaseURL.String(), strings.NewReader(mcpProbeInitBody))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
		}
	}
	if err != nil {
		return done(domain.MCPProxyErrorForbiddenAddress, 0)
	}
	applyMCPUpstreamHeaders(req.Header, up.Headers)
	client := &http.Client{
		Transport:     p.mcpTransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		switch {
		case errors.Is(err, egress.ErrForbiddenDestination):
			return done(domain.MCPProxyErrorForbiddenAddress, 0)
		case errors.Is(ctx.Err(), context.DeadlineExceeded) || classifyMCPTransportError(err) == domain.MCPProxyErrorTimeout:
			return done(domain.MCPProxyErrorTimeout, 0)
		default:
			return done(domain.MCPProxyErrorUpstreamUnreachable, 0)
		}
	}
	defer func() { _ = resp.Body.Close() }()
	// external: Go net/http detaches 101 response bodies from req.Context, so reading them can block forever and leak sockets.
	if resp.StatusCode < 200 {
		return done(domain.MCPProxyErrorUpstreamHTTP, resp.StatusCode)
	}
	ct := resp.Header.Get("Content-Type")
	eventStream := isEventStream(ct)
	var (
		bodyBytes   int64
		bodyReadErr error
	)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && transport != "sse" && !eventStream && isJSONMediaType(ct) {
		bodyBytes, bodyReadErr = io.Copy(io.Discard, io.LimitReader(resp.Body, mcpProbeMaxBodyBytes+1))
	}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if transport == "sse" {
			if !eventStream {
				return done(domain.MCPProxyErrorUpstreamHTTP, resp.StatusCode)
			}
			tools, truncated := p.probeMCPSSETools(ctx, client, up, resp.Body)
			res := done("", resp.StatusCode)
			res.Tools = tools
			res.ToolsTruncated = truncated
			return res
		}
		if !isJSONMediaType(ct) && !eventStream {
			return done(domain.MCPProxyErrorUpstreamHTTP, resp.StatusCode)
		}
		if !eventStream && bodyReadErr != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) || classifyMCPTransportError(bodyReadErr) == domain.MCPProxyErrorTimeout {
				return done(domain.MCPProxyErrorTimeout, resp.StatusCode)
			}
			return done(domain.MCPProxyErrorUpstreamUnreachable, resp.StatusCode)
		}
		if !eventStream && bodyBytes > mcpProbeMaxBodyBytes {
			return done(domain.MCPProxyErrorUpstreamHTTP, resp.StatusCode)
		}
		sessionID := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id"))
		tools, truncated := p.probeMCPStreamableTools(ctx, client, up, sessionID)
		res := done("", resp.StatusCode)
		res.Tools = tools
		res.ToolsTruncated = truncated
		return res
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return done(domain.MCPProxyErrorAuth, resp.StatusCode)
	case resp.StatusCode == http.StatusTooManyRequests:
		return done(domain.MCPProxyErrorRateLimited, resp.StatusCode)
	default:
		return done(domain.MCPProxyErrorUpstreamHTTP, resp.StatusCode)
	}
}

func isEventStream(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	return err == nil && strings.EqualFold(mt, "text/event-stream")
}

func isJSONMediaType(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	return err == nil && strings.EqualFold(mt, "application/json")
}

type errTrackingReadCloser struct {
	io.ReadCloser
	onReadErr func(error)
}

func (e *errTrackingReadCloser) Read(p []byte) (int, error) {
	n, err := e.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && e.onReadErr != nil {
		e.onReadErr(err)
	}
	return n, err
}

func classifyMCPTransportError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, egress.ErrForbiddenDestination):
		return domain.MCPProxyErrorForbiddenAddress
	case errors.Is(err, errUnsupportedSSEEncoding):
		return "unsupported_encoding"
	case errors.Is(err, context.DeadlineExceeded):
		return domain.MCPProxyErrorTimeout
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return domain.MCPProxyErrorTimeout
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "dns_error"
	}
	var tlsRecordErr tls.RecordHeaderError
	var unknownAuthErr x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var certInvalidErr x509.CertificateInvalidError
	if errors.As(err, &tlsRecordErr) || errors.As(err, &unknownAuthErr) || errors.As(err, &hostErr) || errors.As(err, &certInvalidErr) {
		return "tls_error"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return "connection_error"
	}
	return domain.MCPProxyErrorUpstreamUnreachable
}
