package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/magpieplugin"
	"github.com/opengent7/opengent/server/internal/pki"
)

var ErrModelGatewayUnavailable = errors.New("model gateway unavailable")

type ConnectionTestClient struct {
	base string
	http *http.Client
}

const connectionTestClientTimeout = DefaultConnectionTestTimeout + 5*time.Second

func NewConnectionTestClient(addr, serverName string, cert tls.Certificate, ca *pki.CA) *ConnectionTestClient {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, RootCAs: ca.Pool(), ServerName: serverName,
	}
	return &ConnectionTestClient{
		base: "https://" + addr,
		http: &http.Client{Transport: tr},
	}
}

func (c *ConnectionTestClient) TestModelConnection(ctx context.Context, tenantID, providerID string) (ConnectionTestResult, error) {
	var out ConnectionTestResult
	if err := c.post(ctx, ConnectionTestPath, connReq(tenantID, providerID), 4<<10, connectionTestClientTimeout, &out); err != nil {
		return ConnectionTestResult{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) ListUpstreamModels(ctx context.Context, tenantID, providerID string) (ModelDiscoveryResult, error) {
	var out ModelDiscoveryResult
	if err := c.post(ctx, ModelDiscoveryPath, connReq(tenantID, providerID), 1<<20, connectionTestClientTimeout, &out); err != nil {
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
	if err := c.post(ctx, ManagementPath, req, 4<<20, timeout, &out); err != nil {
		return ManagementResult{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) TestModelProvider(ctx context.Context, tenantID, providerID string) (ConnectionTestResult, error) {
	var out ConnectionTestResult
	err := c.post(ctx, ModelProviderTestPath, connReq(tenantID, providerID), 4<<10, connectionTestClientTimeout, &out)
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

func (c *ConnectionTestClient) StartProviderPluginOAuth(ctx context.Context, req ProviderPluginOAuthStartRequest) (magpieplugin.OAuthStartResult, error) {
	var out magpieplugin.OAuthStartResult
	if err := c.postJSON(ctx, ProviderPluginOAuthStartPath, req, 256<<10, providerPluginRPCTimeout+5*time.Second, &out); err != nil {
		return magpieplugin.OAuthStartResult{}, err
	}
	return out, nil
}

func (c *ConnectionTestClient) FinishProviderPluginOAuth(ctx context.Context, req ProviderPluginOAuthFinishRequest) (magpieplugin.AuthCallbackResult, error) {
	var out magpieplugin.AuthCallbackResult
	if err := c.postJSON(ctx, ProviderPluginOAuthFinishPath, req, 256<<10, providerPluginRPCTimeout+5*time.Second, &out); err != nil {
		return magpieplugin.AuthCallbackResult{}, err
	}
	return out, nil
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

func (c *ConnectionTestClient) post(ctx context.Context, path string, in ManagementRequest, limit int64, timeout time.Duration, out any) error {
	return c.postJSON(ctx, path, in, limit, timeout, out)
}

func (c *ConnectionTestClient) postJSON(ctx context.Context, path string, in any, limit int64, timeout time.Duration, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	body, err := json.Marshal(in)
	defer clear(body)
	if err != nil {
		return fmt.Errorf("encode gateway internal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create gateway internal request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrModelGatewayUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return fmt.Errorf("%w: read response: %w", ErrModelGatewayUnavailable, err)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound && strings.TrimSpace(string(raw)) == connectionNotFoundBody:
		return ErrModelConnectionNotFound
	case resp.StatusCode == http.StatusConflict && strings.TrimSpace(string(raw)) == routeRevisionConflictBody:
		return ErrRouteRevisionConflict
	case resp.StatusCode == http.StatusConflict && strings.TrimSpace(string(raw)) == gatewayInstanceConflictBody:
		return ErrGatewayInstanceConflict
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("%w: gateway status %d", ErrModelGatewayUnavailable, resp.StatusCode)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%w: decode response: %w", ErrModelGatewayUnavailable, err)
	}
	return nil
}
