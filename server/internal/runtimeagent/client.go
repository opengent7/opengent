package runtimeagent

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

const ControlPort = 7444

const ForwardPort = 7443

// 实例已接受更新的能力计划，调用方须重建完整配置重试。
var ErrStaleConfiguration = errors.New("stale runtime configuration")

// 过期热同步被 og-init 忽略，调用方不得据此覆写重启标记。
var ErrStaleCapabilities = errors.New("stale runtime capabilities")

var ErrStaleRunOp = errors.New("stale runtime run operation")

// 经隧道访问实例控制 API：服务端自签名（身份由隧道路径保证），客户端以平台证书 mTLS 认证。
type Client struct {
	Dial                 func(ctx context.Context) (net.Conn, error)
	Cert                 tls.Certificate
	GetClientCertificate func(*tls.CertificateRequestInfo) (*tls.Certificate, error)
	// ReuseConnections 仅应在调用方会复用同一 Client 并显式 defer Close() 的循环场景中开启。
	ReuseConnections bool

	once   sync.Once
	tr     *http.Transport
	client *http.Client
}

// Close 释放已建立的空闲隧道连接（配合 ReuseConnections 使用）。
func (c *Client) Close() {
	if c.tr != nil {
		c.tr.CloseIdleConnections()
	}
}

// 一次性配对凭据，不得写入日志。
type Pairing struct {
	ID         string   `json:"id"`
	Credential string   `json:"credential"`
	Scopes     []string `json:"scopes"`
	ExpiresAt  string   `json:"expires_at"`
}

type StatusError struct {
	Method, Path string
	Code         int
	Body         string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s %s: status %d: %s", e.Method, e.Path, e.Code, e.Body)
}

func (c *Client) http() *http.Client {
	c.once.Do(func() {
		c.tr = &http.Transport{
			DisableKeepAlives:   !c.ReuseConnections,
			MaxIdleConns:        8,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     30 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
			// 不设全局 ResponseHeaderTimeout：PUT /v1/config 同步执行 ACP 安装与启动（预算最高 8m）、SelfCheck 75s，
			// 完成前不发响应头，统一由调用方 context deadline 控制超时。
			DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				raw, err := c.Dial(ctx)
				if err != nil {
					return nil, err
				}
				tlsCfg := &tls.Config{
					MinVersion:         tls.VersionTLS13,
					InsecureSkipVerify: true, //nolint:gosec // D-020：服务端证书自签名，实例身份由隧道路径保证
				}
				if c.GetClientCertificate != nil {
					tlsCfg.GetClientCertificate = c.GetClientCertificate
				} else {
					tlsCfg.Certificates = []tls.Certificate{c.Cert}
				}
				tc := tls.Client(raw, tlsCfg)
				if err := tc.HandshakeContext(ctx); err != nil {
					_ = raw.Close()
					return nil, err
				}
				return tc, nil
			},
		}
		c.client = &http.Client{Transport: c.tr}
	})
	return c.client
}

func (c *Client) do(ctx context.Context, method, path string, body, out any, want int) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://runtime-agent"+path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	// 未发生清理的完整配置及旧版 Runtime Agent 仍返回 204。
	if path == "/v1/config" && resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if resp.StatusCode != want {
		limit := int64(512)
		if _, ok := out.(*SyncResult); ok {
			limit = 1 << 20
		}
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
		if result, ok := out.(*SyncResult); ok {
			// 部分适配器失败时，成功执行的清理仍必须返回给控制面审计。
			var partial SyncResult
			if json.Unmarshal(msg, &partial) == nil {
				*result = partial
			}
		}
		if len(msg) > 512 {
			msg = msg[:512]
		}
		if path == "/v1/config" && resp.StatusCode == http.StatusConflict {
			return fmt.Errorf("%w: %s", ErrStaleConfiguration, bytes.TrimSpace(msg))
		}
		if path == "/v1/capabilities" && resp.StatusCode == http.StatusConflict && bytes.Contains(msg, []byte("stale")) {
			return fmt.Errorf("%w: %s", ErrStaleCapabilities, bytes.TrimSpace(msg))
		}
		if strings.HasPrefix(path, "/v1/drain") && resp.StatusCode == http.StatusConflict {
			return fmt.Errorf("%w: %s", ErrStaleRunOp, bytes.TrimSpace(msg))
		}
		return &StatusError{Method: method, Path: path, Code: resp.StatusCode, Body: string(bytes.TrimSpace(msg))}
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
	}
	return nil
}

func (c *Client) PutConfig(ctx context.Context, cfg ConfigRequest) error {
	_, err := c.PutConfigWithResult(ctx, cfg)
	return err
}

func (c *Client) PutConfigWithResult(ctx context.Context, cfg ConfigRequest) (SyncResult, error) {
	if cfg.Env == nil {
		cfg.Env = map[string]string{}
	}
	var out SyncResult
	err := c.do(ctx, http.MethodPut, "/v1/config", cfg, &out, http.StatusOK)
	return out, err
}

func (c *Client) PutCapabilities(ctx context.Context, caps Capabilities) (SyncResult, error) {
	var out SyncResult
	err := c.do(ctx, http.MethodPut, "/v1/capabilities", caps, &out, http.StatusOK)
	return out, err
}

var ErrModelsNotSupported = errors.New("the runtime agent cannot update models while running")

func (c *Client) PutModels(ctx context.Context, models ModelsRequest) (SyncResult, error) {
	if models.ModelProviders == nil {
		models.ModelProviders = []adapter.ModelProvider{}
	}
	var out SyncResult
	err := c.do(ctx, http.MethodPut, "/v1/models", models, &out, http.StatusOK)
	var se *StatusError
	if errors.As(err, &se) && (se.Code == http.StatusNotFound || se.Code == http.StatusMethodNotAllowed) {
		return out, ErrModelsNotSupported
	}
	return out, err
}

func (c *Client) Status(ctx context.Context) (StatusResponse, error) {
	var out StatusResponse
	err := c.do(ctx, http.MethodGet, "/v1/status", nil, &out, http.StatusOK)
	return out, err
}

func (c *Client) IssuePairing(ctx context.Context) (Pairing, error) {
	var out Pairing
	err := c.do(ctx, http.MethodPost, "/v1/pairing", nil, &out, http.StatusOK)
	return out, err
}

// 仅限只读范围；旧版 Runtime Agent 会忽略请求体签发成员凭据，调用方必须核对返回范围。
func (c *Client) IssueBreakGlassPairing(ctx context.Context, scopes []string, label string) (Pairing, error) {
	var out Pairing
	err := c.do(ctx, http.MethodPost, "/v1/pairing", map[string]any{"scopes": scopes, "label": label}, &out, http.StatusOK)
	return out, err
}

func (c *Client) RevokeLabeledSessions(ctx context.Context, label string) (int, error) {
	var out struct {
		Revoked int `json:"revoked"`
	}
	err := c.do(ctx, http.MethodPost, "/v1/sessions:revoke", map[string]string{"label": label}, &out, http.StatusOK)
	return out.Revoked, err
}

func (c *Client) RevokeSessions(ctx context.Context) (int, error) {
	var out struct {
		Revoked int `json:"revoked"`
	}
	err := c.do(ctx, http.MethodPost, "/v1/sessions:revoke", nil, &out, http.StatusOK)
	return out.Revoked, err
}

func (c *Client) Activity(ctx context.Context) (Activity, error) {
	var out Activity
	err := c.do(ctx, http.MethodGet, "/v1/activity", nil, &out, http.StatusOK)
	return out, err
}

// settled=false 表示超时但 T3 仍保持排空，调用方照常停止。
func (c *Client) Drain(ctx context.Context) (DrainResult, error) {
	return c.DrainFor(ctx, "", "")
}

// ErrDrainIfIdleUnsupported 表示旧版 Runtime Agent 尚未提供 POST /v1/drain-if-idle。
var ErrDrainIfIdleUnsupported = errors.New("runtime agent does not support conditional idle drain")

// runOpID 失配报 ErrStaleRunOp；所有 holder 释放且无无条件排空时才解除。
func (c *Client) DrainFor(ctx context.Context, holder, runOpID string) (DrainResult, error) {
	path := drainQueryPath("/v1/drain", holder, runOpID)
	var out DrainResult
	err := c.do(ctx, http.MethodPost, path, nil, &out, http.StatusOK)
	return out, err
}

// DrainIfIdleFor 仅在实例完全无运行中任务时原子关闭排空门闸；旧版 Runtime Agent 返回 ErrDrainIfIdleUnsupported。
func (c *Client) DrainIfIdleFor(ctx context.Context, holder, runOpID string) (DrainIfIdleResult, error) {
	path := drainQueryPath("/v1/drain-if-idle", holder, runOpID)
	var out DrainIfIdleResult
	err := c.do(ctx, http.MethodPost, path, nil, &out, http.StatusOK)
	var se *StatusError
	if errors.As(err, &se) && (se.Code == http.StatusNotFound || se.Code == http.StatusMethodNotAllowed || se.Code == http.StatusNotImplemented) {
		return DrainIfIdleResult{}, ErrDrainIfIdleUnsupported
	}
	return out, err
}

func (c *Client) Undrain(ctx context.Context) error {
	return c.UndrainFor(ctx, "", "")
}

func (c *Client) UndrainFor(ctx context.Context, holder, runOpID string) error {
	return c.do(ctx, http.MethodDelete, drainQueryPath("/v1/drain", holder, runOpID), nil, nil, http.StatusNoContent)
}

func drainQueryPath(base, holder, runOpID string) string {
	q := url.Values{}
	if holder != "" {
		q.Set("holder", holder)
	}
	if runOpID != "" {
		q.Set("run_op_id", runOpID)
	}
	if encoded := q.Encode(); encoded != "" {
		return base + "?" + encoded
	}
	return base
}

var ErrNoJob = errors.New("runtime agent has no such job")

func (c *Client) StartSnapshot(ctx context.Context, req SnapshotRequest) error {
	return c.do(ctx, http.MethodPost, "/v1/snapshot", req, nil, http.StatusAccepted)
}

func (c *Client) SnapshotStatus(ctx context.Context) (JobStatus, error) {
	return c.jobStatus(ctx, "/v1/snapshot")
}

func (c *Client) StartRestore(ctx context.Context, req RestoreRequest) error {
	return c.do(ctx, http.MethodPost, "/v1/restore", req, nil, http.StatusAccepted)
}

func (c *Client) RestoreStatus(ctx context.Context) (JobStatus, error) {
	return c.jobStatus(ctx, "/v1/restore")
}

func (c *Client) jobStatus(ctx context.Context, path string) (JobStatus, error) {
	var out JobStatus
	err := c.do(ctx, http.MethodGet, path, nil, &out, http.StatusOK)
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusNotFound {
		return out, ErrNoJob
	}
	return out, err
}

type Check = oginit.Check

type LogTail = oginit.LogTail

type ConfigureTimings = oginit.ConfigureTimings

// 旧版无此接口返回 404 *StatusError。
func (c *Client) Logs(ctx context.Context, tail int) (LogTail, error) {
	var out LogTail
	path := "/v1/logs"
	if tail > 0 {
		path += "?tail=" + strconv.Itoa(tail)
	}
	err := c.do(ctx, http.MethodGet, path, nil, &out, http.StatusOK)
	return out, err
}

func (c *Client) SelfCheck(ctx context.Context) ([]Check, error) {
	var out []Check
	err := c.do(ctx, http.MethodGet, "/v1/selfcheck", nil, &out, http.StatusOK)
	return out, err
}

const EnvironmentDescriptorPath = "/.well-known/t3/environment"

// 描述符来自成员可控实例，仅暴露固定分类与状态码，严禁将底层 err 写入日志或任务队列。
type DescriptorError struct {
	Category string
	Status   int
	err      error
}

func (e *DescriptorError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("GET %s: %s (status %d)", EnvironmentDescriptorPath, e.Category, e.Status)
	}
	return fmt.Sprintf("GET %s: %s", EnvironmentDescriptorPath, e.Category)
}

func (e *DescriptorError) Unwrap() error { return e.err }

// Dial 必须连 ForwardPort；禁跟随重定向，仅接受直接 200。
func (c *Client) EnvironmentID(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://runtime-agent"+EnvironmentDescriptorPath, nil)
	if err != nil {
		return "", err
	}
	hc := c.http()
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := hc.Do(req)
	if err != nil {
		return "", &DescriptorError{Category: "transport", err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", &DescriptorError{Category: "status", Status: resp.StatusCode}
	}
	const limit = 64 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return "", &DescriptorError{Category: "transport", Status: resp.StatusCode, err: err}
	}
	invalid := &DescriptorError{Category: "invalid_descriptor", Status: resp.StatusCode}
	if len(body) > limit {
		return "", invalid
	}
	var out struct {
		EnvironmentID string `json:"environmentId"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&out); err != nil || out.EnvironmentID == "" {
		return "", invalid
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", invalid
	}
	return out.EnvironmentID, nil
}
