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

	"github.com/opengent7/opengent/server/internal/pki"
)

// ErrModelGatewayUnavailable 表示 Gateway 的连接测试端点不可用：不可达、没有开启模型网关或返回了意外的响应。
var ErrModelGatewayUnavailable = errors.New("model gateway unavailable")

// ConnectionTestClient 是控制面调用 Gateway 连接测试端点（ConnectionTestPath）的客户端：HTTPS + mTLS，以控制面的平台
// 组件证书认证，按平台 CA 与 serverName 校验 Gateway。
type ConnectionTestClient struct {
	url  string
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
		url:  "https://" + addr + ConnectionTestPath,
		http: &http.Client{Transport: tr, Timeout: connectionTestClientTimeout},
	}
}

// TestModelConnection 请 Gateway 测试租户的连接。连接不存在时返回 ErrModelConnectionNotFound；Gateway 不可达或没有开启模型
// 网关时返回包装了 ErrModelGatewayUnavailable 的错误。
func (c *ConnectionTestClient) TestModelConnection(ctx context.Context, tenantID, providerID string) (ConnectionTestResult, error) {
	var out ConnectionTestResult
	body, err := json.Marshal(ConnectionTestRequest{TenantID: tenantID, ProviderID: providerID})
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return out, fmt.Errorf("%w: %w", ErrModelGatewayUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if err != nil {
		return out, fmt.Errorf("%w: read response: %w", ErrModelGatewayUnavailable, err)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound && strings.TrimSpace(string(raw)) == connectionNotFoundBody:
		return out, ErrModelConnectionNotFound
	case resp.StatusCode != http.StatusOK:
		return out, fmt.Errorf("%w: gateway status %d", ErrModelGatewayUnavailable, resp.StatusCode)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return ConnectionTestResult{}, fmt.Errorf("%w: decode response: %w", ErrModelGatewayUnavailable, err)
	}
	return out, nil
}
