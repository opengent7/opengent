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

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

// ControlPort 是 Runtime Agent 的 mTLS 控制端口。
const ControlPort = 7444

// ForwardPort 是 Runtime Agent 转发端口的默认值（Gateway 经它访问实例内的 T3）。
const ForwardPort = 7443

// ErrStaleConfiguration 表示实例已接受更新的能力计划，调用方必须重建完整配置后重试。
var ErrStaleConfiguration = errors.New("stale runtime configuration")

// ErrStaleCapabilities 表示实例已应用更新序号的能力同步计划，本次过期热同步被 og-init 忽略（不得据此覆写重启标记）。
var ErrStaleCapabilities = errors.New("stale runtime capabilities")

// ErrStaleRunOp 表示实例已进入新的启动轮次，Runtime 拒绝了携带旧 run_op_id 的排空请求（D-126）。
var ErrStaleRunOp = errors.New("stale runtime run operation")

// Client 是平台访问实例内 Runtime Agent 控制 API 的客户端（D-020）。连接经节点隧道到达实例，
// 因此 Dial 由调用方提供；Runtime Agent 使用自签名服务端证书，身份由隧道路径保证，客户端以平台组件证书认证。
type Client struct {
	Dial func(ctx context.Context) (net.Conn, error)
	Cert tls.Certificate
}

// Pairing 是 Runtime Agent 返回的一次性配对凭据。凭据不得写日志。
type Pairing struct {
	ID         string   `json:"id"`
	Credential string   `json:"credential"`
	Scopes     []string `json:"scopes"`
	ExpiresAt  string   `json:"expires_at"`
}

// StatusError 是 Runtime Agent 返回的非预期 HTTP 状态。
type StatusError struct {
	Method, Path string
	Code         int
	Body         string
}

// Error 返回控制请求的方法、路径、状态码与 Runtime Agent 给出的原因。
func (e *StatusError) Error() string {
	return fmt.Sprintf("%s %s: status %d: %s", e.Method, e.Path, e.Code, e.Body)
}

func (c *Client) http() *http.Client {
	return &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			raw, err := c.Dial(ctx)
			if err != nil {
				return nil, err
			}
			tc := tls.Client(raw, &tls.Config{
				MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{c.Cert},
				InsecureSkipVerify: true, //nolint:gosec // D-020：服务端证书自签名，实例身份由隧道路径保证
			})
			if err := tc.HandshakeContext(ctx); err != nil {
				_ = raw.Close()
				return nil, err
			}
			return tc, nil
		},
	}}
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

// PutConfig 下发期望配置并启动 T3 Runtime。
func (c *Client) PutConfig(ctx context.Context, cfg ConfigRequest) error {
	_, err := c.PutConfigWithResult(ctx, cfg)
	return err
}

// PutConfigWithResult 下发配置并返回启动时的能力清理结果；兼容旧版 Runtime Agent 的空响应。
func (c *Client) PutConfigWithResult(ctx context.Context, cfg ConfigRequest) (SyncResult, error) {
	if cfg.Env == nil {
		cfg.Env = map[string]string{}
	}
	var out SyncResult
	err := c.do(ctx, http.MethodPut, "/v1/config", cfg, &out, http.StatusOK)
	return out, err
}

// PutCapabilities 同步 Skill、MCP 与插件（不重启 T3）。
func (c *Client) PutCapabilities(ctx context.Context, caps Capabilities) (SyncResult, error) {
	var out SyncResult
	err := c.do(ctx, http.MethodPut, "/v1/capabilities", caps, &out, http.StatusOK)
	return out, err
}

// ErrModelsNotSupported 表示 Runtime Agent 是不支持运行中更新模型列表的旧版本（没有 PUT /v1/models），模型变更在下一次
// 启动类操作生效。
var ErrModelsNotSupported = errors.New("the runtime agent cannot update models while running")

// PutModels 在运行中更新模型网关的模型列表（不重启 T3）；需要重启才能生效时返回 restart_required。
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

// Status 查询就绪状态。
func (c *Client) Status(ctx context.Context) (StatusResponse, error) {
	var out StatusResponse
	err := c.do(ctx, http.MethodGet, "/v1/status", nil, &out, http.StatusOK)
	return out, err
}

// IssuePairing 经 og-init 以 agent 身份签发一次性配对凭据。
func (c *Client) IssuePairing(ctx context.Context) (Pairing, error) {
	var out Pairing
	err := c.do(ctx, http.MethodPost, "/v1/pairing", nil, &out, http.StatusOK)
	return out, err
}

// IssueBreakGlassPairing 签发受控访问（Break-glass）的只读配对凭据：范围只能取 orchestration:read / filesystem:read，
// 经它建立的会话带 label，可按标签单独吊销。旧版 Runtime Agent 忽略请求体并签发成员凭据，调用方必须核对返回的范围。
func (c *Client) IssueBreakGlassPairing(ctx context.Context, scopes []string, label string) (Pairing, error) {
	var out Pairing
	err := c.do(ctx, http.MethodPost, "/v1/pairing", map[string]any{"scopes": scopes, "label": label}, &out, http.StatusOK)
	return out, err
}

// RevokeLabeledSessions 只吊销带该标签的 T3 会话（受控访问到期或吊销），返回吊销数量。
func (c *Client) RevokeLabeledSessions(ctx context.Context, label string) (int, error) {
	var out struct {
		Revoked int `json:"revoked"`
	}
	err := c.do(ctx, http.MethodPost, "/v1/sessions:revoke", map[string]string{"label": label}, &out, http.StatusOK)
	return out.Revoked, err
}

// RevokeSessions 吊销实例内的全部 T3 会话，返回吊销数量。
func (c *Client) RevokeSessions(ctx context.Context) (int, error) {
	var out struct {
		Revoked int `json:"revoked"`
	}
	err := c.do(ctx, http.MethodPost, "/v1/sessions:revoke", nil, &out, http.StatusOK)
	return out.Revoked, err
}

// Activity 读取实例内的活跃度（进行中的回合、待处理的权限确认、终端前台进程）。
func (c *Client) Activity(ctx context.Context) (Activity, error) {
	var out Activity
	err := c.do(ctx, http.MethodGet, "/v1/activity", nil, &out, http.StatusOK)
	return out, err
}

// Drain 让实例内的 T3 进入排空（拒绝新的 run）并等待在途副作用提交（M3 R6）。返回 settled=false 表示等待超时，
// T3 仍保持排空；调用方照常停止实例。
func (c *Client) Drain(ctx context.Context) (DrainResult, error) {
	return c.DrainFor(ctx, "", "")
}

// DrainFor 以指定持有者与启动轮次标识让实例内 T3 进入排空；runOpID 非空时 Runtime 原子校验当前启动轮次，
// 不匹配则返回 ErrStaleRunOp；holder 非空时仅在所有持有者释放且无无条件排空时才解除排空（D-126）。
func (c *Client) DrainFor(ctx context.Context, holder, runOpID string) (DrainResult, error) {
	path := drainQueryPath(holder, runOpID)
	var out DrainResult
	err := c.do(ctx, http.MethodPost, path, nil, &out, http.StatusOK)
	return out, err
}

// Undrain 解除实例内 T3 的排空状态，恢复接受新的 run。
func (c *Client) Undrain(ctx context.Context) error {
	return c.UndrainFor(ctx, "", "")
}

// UndrainFor 释放指定持有者与启动轮次的排空门闸；若启动轮次已变化或仍有其他持有者 / 无条件停止排空，保持 T3 状态（D-126）。
func (c *Client) UndrainFor(ctx context.Context, holder, runOpID string) error {
	return c.do(ctx, http.MethodDelete, drainQueryPath(holder, runOpID), nil, nil, http.StatusNoContent)
}

func drainQueryPath(holder, runOpID string) string {
	q := url.Values{}
	if holder != "" {
		q.Set("holder", holder)
	}
	if runOpID != "" {
		q.Set("run_op_id", runOpID)
	}
	if encoded := q.Encode(); encoded != "" {
		return "/v1/drain?" + encoded
	}
	return "/v1/drain"
}

// ErrNoJob 表示 Runtime Agent 没有该类任务的记录（例如容器重启后内存中的任务状态丢失）。
var ErrNoJob = errors.New("runtime agent has no such job")

// StartSnapshot 启动快照任务（同一快照的重复请求沿用已有任务）。
func (c *Client) StartSnapshot(ctx context.Context, req SnapshotRequest) error {
	return c.do(ctx, http.MethodPost, "/v1/snapshot", req, nil, http.StatusAccepted)
}

// SnapshotStatus 返回最近一次快照任务的状态；没有任务时返回 ErrNoJob。
func (c *Client) SnapshotStatus(ctx context.Context) (JobStatus, error) {
	return c.jobStatus(ctx, "/v1/snapshot")
}

// StartRestore 启动恢复任务（同一快照的重复请求沿用已有任务）。
func (c *Client) StartRestore(ctx context.Context, req RestoreRequest) error {
	return c.do(ctx, http.MethodPost, "/v1/restore", req, nil, http.StatusAccepted)
}

// RestoreStatus 返回最近一次恢复任务的状态；没有任务时返回 ErrNoJob。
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

// Check is an instance self-check result, containing no configuration or credentials.
type Check = oginit.Check

// LogTail 是实例系统日志缓冲中最近的行（旧的在前）。
type LogTail = oginit.LogTail

// Logs 读取实例系统日志缓冲中最近 tail 行（0 为上限）；旧版 Runtime Agent 没有该接口时返回 Code 为 404 的 *StatusError。
func (c *Client) Logs(ctx context.Context, tail int) (LogTail, error) {
	var out LogTail
	path := "/v1/logs"
	if tail > 0 {
		path += "?tail=" + strconv.Itoa(tail)
	}
	err := c.do(ctx, http.MethodGet, path, nil, &out, http.StatusOK)
	return out, err
}

// SelfCheck verifies the T3 and agent CLIs, agent home, and running Runtime.
func (c *Client) SelfCheck(ctx context.Context) ([]Check, error) {
	var out []Check
	err := c.do(ctx, http.MethodGet, "/v1/selfcheck", nil, &out, http.StatusOK)
	return out, err
}

// EnvironmentDescriptorPath 是 T3 的环境描述符（经转发端口读取，plan-client-instance-environment §6.2）。
const EnvironmentDescriptorPath = "/.well-known/t3/environment"

// DescriptorError 是读取环境描述符的失败。描述符来自成员可控的实例，错误只含固定的类别与 HTTP 状态，不含响应正文或
// 底层错误文本（错误会持久化在任务队列中）；底层错误可经 Unwrap 取得，不得记录。
type DescriptorError struct {
	// Category 是 transport、status、invalid_descriptor 之一。
	Category string
	Status   int
	err      error
}

// Error 返回类别与状态。
func (e *DescriptorError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("GET %s: %s (status %d)", EnvironmentDescriptorPath, e.Category, e.Status)
	}
	return fmt.Sprintf("GET %s: %s", EnvironmentDescriptorPath, e.Category)
}

// Unwrap 返回底层错误（不得写入日志或任务队列）。
func (e *DescriptorError) Unwrap() error { return e.err }

// EnvironmentID 读取 T3 实际使用的环境 ID（描述符的 environmentId）。Client 的 Dial 必须连到 ForwardPort。不跟随重定向，
// 只接受直接的 200。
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
	// 正文必须恰好是一个 JSON 值。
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
