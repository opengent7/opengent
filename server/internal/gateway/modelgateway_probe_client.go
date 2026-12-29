package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/magpieplugin"
	"github.com/opengent7/opengent/server/internal/pki"
)

var ErrModelGatewayUnavailable = errors.New("model gateway unavailable")

const (
	maxGatewayInstancePeerCache = 1024
	maxGatewayPeerResolveIPs    = 16
	maxGatewayVIPConflictRetry  = 4
)

type ConnectionTestClient struct {
	addr            string
	host            string
	port            string
	base            string
	http            *http.Client
	noKeepAliveHTTP *http.Client
	instancePeers   sync.Map
	peerCount       atomic.Int32
	lookupIPAddr    func(ctx context.Context, host string) ([]net.IPAddr, error)
	resolvePeersFn  func(ctx context.Context) []string
}

const connectionTestClientTimeout = DefaultConnectionTestTimeout + 5*time.Second

func NewConnectionTestClient(addr, serverName string, cert tls.Certificate, ca *pki.CA) *ConnectionTestClient {
	return newConnectionTestClient(addr, serverName, &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, RootCAs: ca.Pool(),
	})
}

func NewDynamicConnectionTestClient(addr, serverName string, cert *pki.DynamicCertificate, ca *pki.CA) *ConnectionTestClient {
	return newConnectionTestClient(addr, serverName, &tls.Config{
		MinVersion: tls.VersionTLS13, GetClientCertificate: cert.GetClientCertificate, RootCAs: ca.Pool(),
	})
}

func newConnectionTestClient(addr, serverName string, tlsCfg *tls.Config) *ConnectionTestClient {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
		port = "443"
	}
	tlsServerName := serverName
	if tlsServerName == "" && host != "" && net.ParseIP(host) == nil {
		tlsServerName = host
	}
	tlsCfg.ServerName = tlsServerName
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	if tr.MaxIdleConns < 256 {
		tr.MaxIdleConns = 256
	}
	if tr.MaxIdleConnsPerHost < 64 {
		tr.MaxIdleConnsPerHost = 64
	}
	tr.TLSClientConfig = tlsCfg
	noKeepTr := tr.Clone()
	noKeepTr.DisableKeepAlives = true
	return &ConnectionTestClient{
		addr:            addr,
		host:            host,
		port:            port,
		base:            "https://" + addr,
		http:            &http.Client{Transport: tr},
		noKeepAliveHTTP: &http.Client{Transport: noKeepTr},
		lookupIPAddr:    net.DefaultResolver.LookupIPAddr,
	}
}

func (c *ConnectionTestClient) TestModelConnection(ctx context.Context, tenantID, providerID string) (ConnectionTestResult, error) {
	var out ConnectionTestResult
	if err := c.postJSON(ctx, ConnectionTestPath, connReq(tenantID, providerID), 4<<10, connectionTestClientTimeout, &out); err != nil {
		return ConnectionTestResult{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) ListUpstreamModels(ctx context.Context, tenantID, providerID string) (ModelDiscoveryResult, error) {
	var out ModelDiscoveryResult
	if err := c.postJSON(ctx, ModelDiscoveryPath, connReq(tenantID, providerID), 1<<20, connectionTestClientTimeout, &out); err != nil {
		return ModelDiscoveryResult{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) DetectProtocols(ctx context.Context, req ProtocolDetectRequest) (ProtocolDetectResult, error) {
	var out ProtocolDetectResult
	timeout := DefaultProtocolDetectTimeout + 5*time.Second
	if req.PerModel && len(req.Models) > 0 {
		n := min(len(req.Models), MaxProbeModels)
		if scaled := min(time.Duration(n)*6*time.Second, 60*time.Second) + 5*time.Second; scaled > timeout {
			timeout = scaled
		}
	}
	if err := c.postJSON(ctx, DetectProtocolsPath, req, 2<<20, timeout, &out); err != nil {
		return ProtocolDetectResult{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) FetchUpstreamModels(ctx context.Context, req FetchModelsRequest) (ModelDiscoveryResult, error) {
	var out ModelDiscoveryResult
	if err := c.postJSON(ctx, FetchModelsPath, req, 2<<20, connectionTestClientTimeout, &out); err != nil {
		return ModelDiscoveryResult{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) RouteGroupHealth(ctx context.Context, req RouteHealthRequest) (RouteHealthResponse, error) {
	var out RouteHealthResponse
	if err := c.postJSON(ctx, RouteHealthPath, req, 4<<20, routeHealthClientTimeout, &out); err != nil {
		return RouteHealthResponse{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) RouteGroupHealthBatch(ctx context.Context, req RouteHealthBatchRequest) (RouteHealthBatchResponse, error) {
	var out RouteHealthBatchResponse
	if err := c.postJSONStrict(ctx, RouteHealthBatchPath, req, maxRouteHealthBatchResponseBytes, routeHealthClientTimeout, &out); err != nil {
		var se *gatewayStatusError
		if errors.As(err, &se) && isBatchUnsupportedStatus(se) {
			return RouteHealthBatchResponse{}, fmt.Errorf("%w: %w", ErrRouteHealthBatchUnsupported, err)
		}
		return RouteHealthBatchResponse{}, err
	}
	return out, nil
}

type gatewayStatusError struct {
	status               int
	instanceCertRequired bool
}

func (e *gatewayStatusError) Error() string {
	return fmt.Sprintf("%s: gateway status %d", ErrModelGatewayUnavailable, e.status)
}

func (e *gatewayStatusError) Unwrap() error {
	return ErrModelGatewayUnavailable
}

func isBatchUnsupportedStatus(se *gatewayStatusError) bool {
	switch se.status {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return true
	case http.StatusForbidden:
		return se.instanceCertRequired
	default:
		return false
	}
}

func (c *ConnectionTestClient) ResetRouteGroupCooldown(ctx context.Context, req RouteResetCooldownRequest) (RouteResetCooldownResponse, error) {
	var out RouteResetCooldownResponse
	if err := c.postJSON(ctx, RouteResetCooldownPath, req, 64<<10, routeHealthClientTimeout, &out); err != nil {
		return RouteResetCooldownResponse{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) TestPIIMasking(ctx context.Context, req PIITestRequest) (PIITestResponse, error) {
	var out PIITestResponse
	if err := c.postJSON(ctx, PIITestPath, req, 64<<10, piiTestClientTimeout, &out); err != nil {
		return PIITestResponse{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) ManageModelConnection(ctx context.Context, req ManagementRequest) (ManagementResult, error) {
	var out ManagementResult
	timeout := connectionTestClientTimeout
	switch req.Op {
	case domain.GatewayManageUsageReconcile:
		timeout = ReconcileTimeout + 5*time.Second
	case domain.GatewayManageTokensRotate:
		timeout = RotationTimeout + 15*time.Second
	}
	if err := c.postJSON(ctx, ManagementPath, req, 4<<20, timeout, &out); err != nil {
		return ManagementResult{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) TestModelProvider(ctx context.Context, tenantID, providerID string) (ConnectionTestResult, error) {
	var out ConnectionTestResult
	err := c.postJSON(ctx, ModelProviderTestPath, connReq(tenantID, providerID), 4<<10, connectionTestClientTimeout, &out)
	if errors.Is(err, ErrModelConnectionNotFound) {
		return ConnectionTestResult{}, ErrModelProviderNotFound
	}
	if err != nil {
		return ConnectionTestResult{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) TestMCPServer(ctx context.Context, tenantID, mcpServerID string) (MCPProbeResult, error) {
	var out MCPProbeResult
	err := c.postJSON(ctx, MCPProxyTestPath, MCPProbeRequest{TenantID: tenantID, MCPServerID: mcpServerID}, 256<<10, MCPTestTimeout+5*time.Second, &out)
	if errors.Is(err, ErrModelConnectionNotFound) {
		return MCPProbeResult{}, ErrMCPServerNotFound
	}
	if err != nil {
		return MCPProbeResult{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) InstallProviderPlugin(ctx context.Context, req ProviderPluginInstallRequest) (ProviderPluginInspectResponse, error) {
	var out ProviderPluginInspectResponse
	if err := c.postJSON(ctx, ProviderPluginInstallPath, req, 4<<20, providerPluginInstallTimeout+5*time.Second, &out); err != nil {
		return ProviderPluginInspectResponse{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) InspectProviderPlugin(ctx context.Context, req ProviderPluginInspectRequest) (ProviderPluginInspectResponse, error) {
	var out ProviderPluginInspectResponse
	if err := c.postJSON(ctx, ProviderPluginInspectPath, req, 4<<20, providerPluginRPCTimeout+5*time.Second, &out); err != nil {
		return ProviderPluginInspectResponse{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) fanoutPeers(ctx context.Context, path string, req any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	peers := c.resolvePeerAddrs(ctx)
	if len(peers) == 0 {
		var out map[string]any
		return c.postJSON(ctx, path, req, 16<<10, 10*time.Second, &out)
	}
	var lastErr error
	for _, peerAddr := range peers {
		var out map[string]any
		if _, err := c.postJSONTarget(ctx, c.http, "https://"+peerAddr, c.addr, path, req, 16<<10, &out); err != nil {
			lastErr = err
		}
	}
	return lastErr
}

func (c *ConnectionTestClient) EvictProviderPlugin(ctx context.Context, req ProviderPluginEvictRequest) error {
	return c.fanoutPeers(ctx, ProviderPluginEvictPath, req)
}

func (c *ConnectionTestClient) StartSubscriptionDevice(ctx context.Context, req SubscriptionStartDeviceRequest) (SubscriptionStartDeviceResponse, error) {
	var out SubscriptionStartDeviceResponse
	if err := c.postJSON(ctx, SubscriptionStartDevicePath, req, 64<<10, subscriptionRPCTimeout+5*time.Second, &out); err != nil {
		return SubscriptionStartDeviceResponse{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) PollSubscriptionDevice(ctx context.Context, req SubscriptionPollDeviceRequest) (SubscriptionPollDeviceResponse, error) {
	var out SubscriptionPollDeviceResponse
	if err := c.postJSON(ctx, SubscriptionPollDevicePath, req, 256<<10, subscriptionRPCTimeout+5*time.Second, &out); err != nil {
		return SubscriptionPollDeviceResponse{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) ExchangeSubscriptionCode(ctx context.Context, req SubscriptionExchangeCodeRequest) (SubscriptionExchangeCodeResponse, error) {
	var out SubscriptionExchangeCodeResponse
	if err := c.postJSON(ctx, SubscriptionExchangeCodePath, req, 256<<10, subscriptionRPCTimeout+5*time.Second, &out); err != nil {
		return SubscriptionExchangeCodeResponse{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) RefreshSubscriptionToken(ctx context.Context, req SubscriptionRefreshTokenRequest) (SubscriptionRefreshTokenResponse, error) {
	var out SubscriptionRefreshTokenResponse
	if err := c.postJSON(ctx, SubscriptionRefreshTokenPath, req, 256<<10, subscriptionRPCTimeout+5*time.Second, &out); err != nil {
		return SubscriptionRefreshTokenResponse{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) FetchSubscriptionUsage(ctx context.Context, req SubscriptionFetchUsageRequest) (SubscriptionFetchUsageResponse, error) {
	var out SubscriptionFetchUsageResponse
	if err := c.postJSON(ctx, SubscriptionFetchUsagePath, req, 256<<10, subscriptionRPCTimeout+5*time.Second, &out); err != nil {
		return SubscriptionFetchUsageResponse{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) RevokeSubscriptionToken(ctx context.Context, req SubscriptionRevokeTokenRequest) (SubscriptionRevokeTokenResponse, error) {
	var out SubscriptionRevokeTokenResponse
	if err := c.postJSON(ctx, SubscriptionRevokeTokenPath, req, 64<<10, 20*time.Second, &out); err != nil {
		return SubscriptionRevokeTokenResponse{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) EvictSubscriptionSession(ctx context.Context, req SubscriptionEvictSessionRequest) error {
	return c.fanoutPeers(ctx, SubscriptionEvictSessionPath, req)
}

func (c *ConnectionTestClient) StartProviderPluginOAuth(ctx context.Context, req ProviderPluginOAuthStartRequest) (magpieplugin.OAuthStartResult, error) {
	var out magpieplugin.OAuthStartResult
	ctx, cancel := context.WithTimeout(ctx, providerPluginRPCTimeout+5*time.Second)
	defer cancel()
	remoteAddr, err := c.postJSONTarget(ctx, c.http, c.base, "", ProviderPluginOAuthStartPath, req, 256<<10, &out)
	if err != nil {
		return magpieplugin.OAuthStartResult{}, err
	}
	if out.OK && out.GatewayInstanceID != "" && remoteAddr != "" {
		c.rememberInstancePeer(out.GatewayInstanceID, remoteAddr)
	}
	return out, nil
}

func (c *ConnectionTestClient) FinishProviderPluginOAuth(ctx context.Context, req ProviderPluginOAuthFinishRequest) (magpieplugin.AuthCallbackResult, error) {
	var out magpieplugin.AuthCallbackResult
	timeout := providerPluginRPCTimeout + 5*time.Second
	if req.ExpectedGatewayInstanceID == "" {
		if err := c.postJSON(ctx, ProviderPluginOAuthFinishPath, req, 256<<10, timeout, &out); err != nil {
			return magpieplugin.AuthCallbackResult{}, err
		}
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	tried := map[string]bool{}
	var lastErr error
	if rawPeer, ok := c.instancePeers.Load(req.ExpectedGatewayInstanceID); ok {
		if peerAddr, ok := rawPeer.(string); ok && peerAddr != "" {
			tried[peerAddr] = true
			_, err := c.postJSONTarget(ctx, c.http, "https://"+peerAddr, c.addr, ProviderPluginOAuthFinishPath, req, 256<<10, &out)
			if err == nil {
				return out, nil
			}
			lastErr = err
			c.instancePeers.Delete(req.ExpectedGatewayInstanceID)
		}
	}

	peers := c.resolvePeerAddrs(ctx)
	for _, peerAddr := range peers {
		if tried[peerAddr] {
			continue
		}
		tried[peerAddr] = true
		_, err := c.postJSONTarget(ctx, c.http, "https://"+peerAddr, c.addr, ProviderPluginOAuthFinishPath, req, 256<<10, &out)
		if err == nil {
			c.rememberInstancePeer(req.ExpectedGatewayInstanceID, peerAddr)
			return out, nil
		}
		lastErr = err
	}

	if len(peers) <= 1 && (lastErr == nil || errors.Is(lastErr, ErrGatewayInstanceConflict)) {
		client := c.noKeepAliveHTTP
		if client == nil {
			client = c.http
		}
		for range maxGatewayVIPConflictRetry {
			if ctx.Err() != nil {
				break
			}
			remoteAddr, err := c.postJSONTarget(ctx, client, c.base, "", ProviderPluginOAuthFinishPath, req, 256<<10, &out)
			if err == nil {
				if remoteAddr != "" {
					c.rememberInstancePeer(req.ExpectedGatewayInstanceID, remoteAddr)
				}
				return out, nil
			}
			lastErr = err
			if !errors.Is(err, ErrGatewayInstanceConflict) {
				break
			}
		}
	}
	if lastErr == nil {
		lastErr = ErrGatewayInstanceConflict
	}
	return magpieplugin.AuthCallbackResult{}, lastErr
}

func (c *ConnectionTestClient) rememberInstancePeer(instanceID, peerAddr string) {
	if instanceID == "" || peerAddr == "" {
		return
	}
	if _, existed := c.instancePeers.Load(instanceID); !existed {
		if c.peerCount.Add(1) > maxGatewayInstancePeerCache {
			c.instancePeers.Range(func(k, _ any) bool {
				c.instancePeers.Delete(k)
				return true
			})
			c.peerCount.Store(1)
		}
	}
	c.instancePeers.Store(instanceID, peerAddr)
}

func (c *ConnectionTestClient) resolvePeerAddrs(ctx context.Context) []string {
	if c.resolvePeersFn != nil {
		return c.resolvePeersFn(ctx)
	}
	if c.host == "" {
		return nil
	}
	if ip := net.ParseIP(c.host); ip != nil {
		return []string{net.JoinHostPort(ip.String(), c.port)}
	}
	lookup := c.lookupIPAddr
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	ips, err := lookup(ctx, c.host)
	if err != nil || len(ips) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(ips), maxGatewayPeerResolveIPs))
	seen := make(map[string]bool, len(ips))
	for _, ipa := range ips {
		if ipa.IP == nil {
			continue
		}
		hp := net.JoinHostPort(ipa.IP.String(), c.port)
		if seen[hp] {
			continue
		}
		seen[hp] = true
		out = append(out, hp)
		if len(out) >= maxGatewayPeerResolveIPs {
			break
		}
	}
	return out
}

func (c *ConnectionTestClient) ProviderPluginAPIKey(ctx context.Context, req ProviderPluginAPIKeyRequest) (magpieplugin.AuthCallbackResult, error) {
	var out magpieplugin.AuthCallbackResult
	if err := c.postJSON(ctx, ProviderPluginAPIKeyPath, req, 256<<10, providerPluginRPCTimeout+5*time.Second, &out); err != nil {
		return magpieplugin.AuthCallbackResult{}, err
	}
	return out, nil
}

func connReq(tenantID, providerID string) ManagementRequest {
	return ManagementRequest{ConnectionTestRequest: ConnectionTestRequest{TenantID: tenantID, ProviderID: providerID}}
}

func (c *ConnectionTestClient) postJSON(ctx context.Context, path string, in any, limit int64, timeout time.Duration, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err := c.postJSONTarget(ctx, c.http, c.base, "", path, in, limit, out)
	return err
}

func (c *ConnectionTestClient) postJSONStrict(ctx context.Context, path string, in any, limit int64, timeout time.Duration, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err := c.postJSONTargetWithOptions(ctx, c.http, c.base, "", path, in, limit, true, out)
	return err
}

func (c *ConnectionTestClient) postJSONTarget(ctx context.Context, client *http.Client, baseURL, hostHeader, path string, in any, limit int64, out any) (string, error) {
	return c.postJSONTargetWithOptions(ctx, client, baseURL, hostHeader, path, in, limit, false, out)
}

func (c *ConnectionTestClient) postJSONTargetWithOptions(ctx context.Context, client *http.Client, baseURL, hostHeader, path string, in any, limit int64, strictUniqueKeys bool, out any) (string, error) {
	body, err := json.Marshal(in)
	defer clear(body)
	if err != nil {
		return "", fmt.Errorf("encode gateway internal request: %w", err)
	}
	var remoteAddr string
	traceCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Conn != nil && info.Conn.RemoteAddr() != nil {
				remoteAddr = info.Conn.RemoteAddr().String()
			}
		},
	})
	req, err := http.NewRequestWithContext(traceCtx, http.MethodPost, baseURL+path, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("create gateway internal request: %w", err)
	}
	if hostHeader != "" {
		req.Host = hostHeader
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return remoteAddr, fmt.Errorf("%w: %w", ErrModelGatewayUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	readLimit := limit
	if readLimit < math.MaxInt64 {
		readLimit++
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, readLimit))
	if err != nil {
		return remoteAddr, fmt.Errorf("%w: read response: %w", ErrModelGatewayUnavailable, err)
	}
	if int64(len(raw)) > limit {
		return remoteAddr, fmt.Errorf("%w: response body exceeds %d byte limit", ErrModelGatewayUnavailable, limit)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound && strings.TrimSpace(string(raw)) == connectionNotFoundBody:
		return remoteAddr, ErrModelConnectionNotFound
	case resp.StatusCode == http.StatusConflict && strings.TrimSpace(string(raw)) == routeRevisionConflictBody:
		return remoteAddr, ErrRouteRevisionConflict
	case resp.StatusCode == http.StatusConflict && strings.TrimSpace(string(raw)) == gatewayInstanceConflictBody:
		return remoteAddr, ErrGatewayInstanceConflict
	case resp.StatusCode != http.StatusOK:
		return remoteAddr, &gatewayStatusError{
			status:               resp.StatusCode,
			instanceCertRequired: resp.StatusCode == http.StatusForbidden && strings.TrimSpace(string(raw)) == instanceCertRequiredBody,
		}
	}
	if strictUniqueKeys {
		if err := validateUniqueJSONObject(raw); err != nil {
			return remoteAddr, fmt.Errorf("%w: decode response: %w", ErrModelGatewayUnavailable, err)
		}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return remoteAddr, fmt.Errorf("%w: decode response: %w", ErrModelGatewayUnavailable, err)
	}
	return remoteAddr, nil
}

const maxStrictJSONDepth = 64

type jsonUniqueKeyScanner struct {
	data     []byte
	pos      int
	keyStack [][]byte
}

func validateUniqueJSONObject(raw []byte) error {
	s := jsonUniqueKeyScanner{data: raw}
	s.skipWS()
	if s.pos >= len(s.data) || s.data[s.pos] != '{' {
		return errors.New("expected JSON object")
	}
	if err := s.scanObject(0); err != nil {
		return err
	}
	s.skipWS()
	if s.pos != len(s.data) {
		return errors.New("trailing data after JSON object")
	}
	return nil
}

func (s *jsonUniqueKeyScanner) skipWS() {
	for s.pos < len(s.data) {
		switch s.data[s.pos] {
		case ' ', '\t', '\r', '\n':
			s.pos++
		default:
			return
		}
	}
}

func (s *jsonUniqueKeyScanner) scanObject(depth int) error {
	if depth >= maxStrictJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	s.pos++
	s.skipWS()
	if s.pos < len(s.data) && s.data[s.pos] == '}' {
		s.pos++
		return nil
	}
	base := len(s.keyStack)
	err := s.scanObjectMembers(depth, base)
	s.keyStack = s.keyStack[:base]
	return err
}

func (s *jsonUniqueKeyScanner) scanObjectMembers(depth, base int) error {
	var seenMap map[string]struct{}
	for {
		s.skipWS()
		key, err := s.scanCanonicalKey()
		if err != nil {
			return err
		}
		if seenMap != nil {
			if _, dup := seenMap[string(key)]; dup {
				return fmt.Errorf("duplicate JSON object key %q", string(key))
			}
			seenMap[string(key)] = struct{}{}
		} else {
			for i := base; i < len(s.keyStack); i++ {
				if bytes.Equal(s.keyStack[i], key) {
					return fmt.Errorf("duplicate JSON object key %q", string(key))
				}
			}
			s.keyStack = append(s.keyStack, key)
			if len(s.keyStack)-base >= 16 {
				seenMap = make(map[string]struct{}, 32)
				for i := base; i < len(s.keyStack); i++ {
					seenMap[string(s.keyStack[i])] = struct{}{}
				}
			}
		}
		s.skipWS()
		if s.pos >= len(s.data) || s.data[s.pos] != ':' {
			return errors.New("expected ':' in JSON object")
		}
		s.pos++
		if err := s.scanValue(depth + 1); err != nil {
			return err
		}
		s.skipWS()
		if s.pos >= len(s.data) {
			return io.ErrUnexpectedEOF
		}
		switch s.data[s.pos] {
		case ',':
			s.pos++
		case '}':
			s.pos++
			return nil
		default:
			return errors.New("expected ',' or '}' in JSON object")
		}
	}
}

func (s *jsonUniqueKeyScanner) scanArray(depth int) error {
	if depth >= maxStrictJSONDepth {
		return errors.New("JSON nesting depth exceeded")
	}
	s.pos++
	s.skipWS()
	if s.pos < len(s.data) && s.data[s.pos] == ']' {
		s.pos++
		return nil
	}
	for {
		if err := s.scanValue(depth + 1); err != nil {
			return err
		}
		s.skipWS()
		if s.pos >= len(s.data) {
			return io.ErrUnexpectedEOF
		}
		switch s.data[s.pos] {
		case ',':
			s.pos++
		case ']':
			s.pos++
			return nil
		default:
			return errors.New("expected ',' or ']' in JSON array")
		}
	}
}

func (s *jsonUniqueKeyScanner) scanValue(depth int) error {
	s.skipWS()
	if s.pos >= len(s.data) {
		return io.ErrUnexpectedEOF
	}
	switch s.data[s.pos] {
	case '{':
		return s.scanObject(depth)
	case '[':
		return s.scanArray(depth)
	case '"':
		_, _, err := s.scanStringRaw()
		return err
	case 't':
		return s.expectLiteral("true")
	case 'f':
		return s.expectLiteral("false")
	case 'n':
		return s.expectLiteral("null")
	default:
		return s.scanNumber()
	}
}

func (s *jsonUniqueKeyScanner) expectLiteral(lit string) error {
	if len(s.data)-s.pos < len(lit) || string(s.data[s.pos:s.pos+len(lit)]) != lit {
		return errors.New("invalid JSON literal")
	}
	s.pos += len(lit)
	return nil
}

func (s *jsonUniqueKeyScanner) scanNumber() error {
	start := s.pos
	for s.pos < len(s.data) {
		c := s.data[s.pos]
		if (c >= '0' && c <= '9') || c == '-' || c == '+' || c == '.' || c == 'e' || c == 'E' {
			s.pos++
			continue
		}
		break
	}
	if s.pos == start {
		return errors.New("invalid JSON value")
	}
	return nil
}

func (s *jsonUniqueKeyScanner) scanStringRaw() ([]byte, bool, error) {
	if s.pos >= len(s.data) || s.data[s.pos] != '"' {
		return nil, false, errors.New("expected JSON string")
	}
	start := s.pos + 1
	s.pos = start
	hasEscape := false
	for s.pos < len(s.data) {
		c := s.data[s.pos]
		if c == '"' {
			out := s.data[start:s.pos]
			s.pos++
			return out, hasEscape, nil
		}
		if c == '\\' {
			hasEscape = true
			s.pos += 2
			if s.pos > len(s.data) {
				return nil, false, io.ErrUnexpectedEOF
			}
			continue
		}
		if c < 0x20 {
			return nil, false, errors.New("unescaped control character in JSON string")
		}
		s.pos++
	}
	return nil, false, io.ErrUnexpectedEOF
}

func (s *jsonUniqueKeyScanner) scanCanonicalKey() ([]byte, error) {
	quoteStart := s.pos
	content, hasEscape, err := s.scanStringRaw()
	if err != nil {
		return nil, err
	}
	if !hasEscape {
		needsFold := false
		for _, b := range content {
			if b >= 0x80 || (b >= 'A' && b <= 'Z') {
				needsFold = true
				break
			}
		}
		if !needsFold {
			return content, nil
		}
		return []byte(canonicalFoldJSONKey(string(content))), nil
	}
	var decoded string
	if err := json.Unmarshal(s.data[quoteStart:s.pos], &decoded); err != nil {
		return nil, err
	}
	return []byte(canonicalFoldJSONKey(decoded)), nil
}

func canonicalFoldJSONKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= 'A' && r <= 'Z' {
			b.WriteRune(r + ('a' - 'A'))
			continue
		}
		if r < 0x80 {
			b.WriteRune(r)
			continue
		}
		minR := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < minR {
				minR = f
			}
		}
		if minR >= 'A' && minR <= 'Z' {
			minR += 'a' - 'A'
		}
		b.WriteRune(minR)
	}
	return b.String()
}
