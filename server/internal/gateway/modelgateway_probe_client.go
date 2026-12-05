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
	"github.com/opengent7/opengent/server/internal/pki"
)

// ErrModelGatewayUnavailable 表示 Gateway 的内部端点不可用：不可达、没有开启模型网关或返回了意外的响应。
var ErrModelGatewayUnavailable = errors.New("model gateway unavailable")

// ConnectionTestClient 是控制面调用 Gateway 内部端点（连接测试 ConnectionTestPath 与模型发现 ModelDiscoveryPath）的客户端：HTTPS + mTLS，以控制面的平台
// 组件证书认证，按平台 CA 与 serverName 校验 Gateway。
type ConnectionTestClient struct {
	base string
	http *http.Client
}

// connectionTestClientTimeout 比 Gateway 侧的测试上限多留出连接与排队的时间。
const connectionTestClientTimeout = DefaultConnectionTestTimeout + 5*time.Second

// NewConnectionTestClient 创建客户端；addr 是 Gateway 代换监听的 host:port（tunnel.credential_addr），cert 是控制面的平台组件
// 证书。
func NewConnectionTestClient(addr, serverName string, cert tls.Certificate, ca *pki.CA) *ConnectionTestClient {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, RootCAs: ca.Pool(), ServerName: serverName,
	}
	return &ConnectionTestClient{
		base: "https://" + addr,
		// each call bounds itself (post's timeout): a reconciliation read takes longer than a test
		http: &http.Client{Transport: tr},
	}
}

// TestModelConnection 请 Gateway 测试租户的连接。连接不存在时返回 ErrModelConnectionNotFound；Gateway 不可达或没有开启模型
// 网关时返回包装了 ErrModelGatewayUnavailable 的错误。
func (c *ConnectionTestClient) TestModelConnection(ctx context.Context, tenantID, providerID string) (ConnectionTestResult, error) {
	var out ConnectionTestResult
	if err := c.post(ctx, ConnectionTestPath, connReq(tenantID, providerID), 4<<10, connectionTestClientTimeout, &out); err != nil {
		return ConnectionTestResult{}, err
	}
	return out, nil
}

// ListUpstreamModels 请 Gateway 读取租户连接的上游模型目录（ModelDiscoveryPath），错误同 TestModelConnection。
func (c *ConnectionTestClient) ListUpstreamModels(ctx context.Context, tenantID, providerID string) (ModelDiscoveryResult, error) {
	var out ModelDiscoveryResult
	if err := c.post(ctx, ModelDiscoveryPath, connReq(tenantID, providerID), 1<<20, connectionTestClientTimeout, &out); err != nil {
		return ModelDiscoveryResult{}, err
	}
	return out, nil
}

// DetectProtocols 请 Gateway 探测自有供应商的各协议端点与可选的逐模型兼容矩阵（DetectProtocolsPath，D-124）。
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

// FetchUpstreamModels 请 Gateway 拉取已保存或未保存自有供应商的上游模型列表（FetchModelsPath，D-124）。
func (c *ConnectionTestClient) FetchUpstreamModels(ctx context.Context, req FetchModelsRequest) (ModelDiscoveryResult, error) {
	var out ModelDiscoveryResult
	if err := c.postJSON(ctx, FetchModelsPath, req, 2<<20, connectionTestClientTimeout, &out); err != nil {
		return ModelDiscoveryResult{}, err
	}
	return out, nil
}

// RouteGroupHealth 请 Gateway 读取指定租户已发布路由组候选的实时运行态（RouteHealthPath，D-125）。
func (c *ConnectionTestClient) RouteGroupHealth(ctx context.Context, req RouteHealthRequest) (RouteHealthResponse, error) {
	var out RouteHealthResponse
	if err := c.postJSON(ctx, RouteHealthPath, req, 4<<20, routeHealthClientTimeout, &out); err != nil {
		return RouteHealthResponse{}, err
	}
	return out, nil
}

// ResetRouteGroupCooldown 请 Gateway 清除指定租户路由组候选的内存冷却、慢启动与沉底状态（RouteResetCooldownPath，D-125）。
func (c *ConnectionTestClient) ResetRouteGroupCooldown(ctx context.Context, req RouteResetCooldownRequest) (RouteResetCooldownResponse, error) {
	var out RouteResetCooldownResponse
	if err := c.postJSON(ctx, RouteResetCooldownPath, req, 64<<10, routeHealthClientTimeout, &out); err != nil {
		return RouteResetCooldownResponse{}, err
	}
	return out, nil
}

// ManageModelConnection 请 Gateway 经连接插件的管理通道读取后端上报的数据（ManagementPath），错误同 TestModelConnection。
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

// TestModelProvider 请 Gateway 测试租户的模型供应商（ModelProviderTestPath）。供应商不存在时返回 ErrModelProviderNotFound；
// Gateway 不可达时返回包装了 ErrModelGatewayUnavailable 的错误。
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

// TestMCPServer 请 Gateway 测试租户的远程 MCP Server 连通性（MCPProxyTestPath，D-126）。
func (c *ConnectionTestClient) TestMCPServer(ctx context.Context, tenantID, mcpServerID string) (MCPProbeResult, error) {
	var out MCPProbeResult
	err := c.postJSON(ctx, MCPProxyTestPath, MCPProbeRequest{TenantID: tenantID, MCPServerID: mcpServerID}, 4<<10, MCPTestTimeout+5*time.Second, &out)
	if errors.Is(err, ErrModelConnectionNotFound) {
		return MCPProbeResult{}, ErrMCPServerNotFound
	}
	if err != nil {
		return MCPProbeResult{}, err
	}
	return out, nil
}

func connReq(tenantID, providerID string) ManagementRequest {
	return ManagementRequest{ConnectionTestRequest: ConnectionTestRequest{TenantID: tenantID, ProviderID: providerID}}
}

// post sends the request (tenant, connection and, for management, the op) to one of the Gateway's internal endpoints and decodes its answer (at
// most limit bytes) into out.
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
