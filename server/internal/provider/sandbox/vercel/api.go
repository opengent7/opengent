package vercel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

// Vercel REST API 的调用（https://vercel.com/openapi.json 与 @vercel/sandbox 3.9.0 的 api-client，2026-10-24）：认证为
// `Authorization: Bearer <Access Token>`，每个请求带 `?teamId=`；项目在创建时放在请求体（projectId），按名称读取 / 修改 /
// 删除时放在 `?projectId=`，列表放在 `?project=`。沙箱级调用按名称（项目内唯一），会话级调用（命令、停止、续期、网络策略）
// 按当前会话 ID。服务端从不自动恢复已停止的沙箱：只有 `GET /v2/sandboxes/{name}?resume=true` 会恢复（"任何调用都会恢复"
// 是 SDK 的逻辑），因此观察与校验只用不带 resume 的 GET。

const (
	// callTimeout 是单次平台调用的上限（镜像同步与等待另有总上限：调用方 ctx）。
	callTimeout = 60 * time.Second
	// maxRetryAfter 是遵守 429 Retry-After 的最长等待（与 SDK 相同：超过 20 秒不重试）。
	maxRetryAfter = 20 * time.Second
)

// apiError 是平台返回的错误：`{"error":{"code","message"}}`。
type apiError struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
}

// Error 返回平台状态码及已脱敏的错误说明。
func (e *apiError) Error() string {
	return fmt.Sprintf("vercel: HTTP %d %s", e.Status, strings.TrimSpace(e.Code+" "+e.Message))
}

// 错误码（已核实的来自 SDK 与文档；fixture 中出现的标为未核实，见 plan-m7-sandbox-drivers.md "M7-4 实施记录"）。
const (
	codeNotFound         = "not_found"
	codeSandboxStopping  = "sandbox_stopping"
	codeSnapshotting     = "sandbox_snapshotting"
	codeSnapshotNotFound = "snapshot_not_found"
	codeImageNotReady    = "image_not_ready"
	codeTimeoutInvalid   = "sandbox_timeout_invalid"
)

func asAPI(err error) (*apiError, bool) {
	var e *apiError
	ok := errors.As(err, &e)
	return e, ok
}

func isNotFound(err error) bool {
	e, ok := asAPI(err)
	return ok && (e.Status == http.StatusNotFound || e.Code == codeNotFound)
}

// isBusy 报告沙箱正在停止或快照（SDK 在 422 sandbox_stopping / sandbox_snapshotting 时等待后重试）。
func isBusy(err error) bool {
	e, ok := asAPI(err)
	return ok && (e.Code == codeSandboxStopping || e.Code == codeSnapshotting)
}

// isGone 报告会话已结束（410；SDK 视为沙箱已停止）。快照丢失（snapshot_not_found）不在其中：那表示数据已不可恢复。
func isGone(err error) bool {
	e, ok := asAPI(err)
	return ok && e.Status == http.StatusGone && e.Code != codeSnapshotNotFound
}

func isSnapshotLost(err error) bool {
	e, ok := asAPI(err)
	return ok && e.Code == codeSnapshotNotFound
}

func isImageNotReady(err error) bool {
	e, ok := asAPI(err)
	return ok && e.Code == codeImageNotReady
}

// isNameTaken 报告创建时名称已存在：OpenAPI 列出 409，SDK 的测试 fixture 返回 400 bad_request "already exists"（两者都按
// 已存在处理）。
func isNameTaken(err error) bool {
	e, ok := asAPI(err)
	return ok && (e.Status == http.StatusConflict ||
		(e.Status == http.StatusBadRequest && strings.Contains(strings.ToLower(e.Message), "already exists")))
}

func isConflict(err error) bool {
	e, ok := asAPI(err)
	return ok && e.Status == http.StatusConflict
}

func isAuth(err error) bool {
	e, ok := asAPI(err)
	return ok && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden)
}

func (d *Driver) client() *http.Client {
	if d.HTTP != nil {
		return d.HTTP
	}
	return http.DefaultClient
}

// endpointURL 组装请求地址：每个请求都带 teamId。
func endpointURL(t sandbox.Target, path string, q url.Values) string {
	if q == nil {
		q = url.Values{}
	}
	q.Set("teamId", t.Options[OptionTeamID])
	return strings.TrimRight(t.Endpoint, "/") + path + "?" + q.Encode()
}

// do 发送 JSON 请求。429 按 Retry-After（不超过 20 秒）重试，5xx 只对 GET / DELETE 重试两次（400 / 800 毫秒退避，与 SDK
// 相同）；POST 不在 5xx 时重试（创建、命令不是幂等的，由上层按名称与状态调和）。
func (d *Driver) do(ctx context.Context, t sandbox.Target, method, path string, q url.Values, body, out any) error {
	var raw []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		raw = b
	}
	backoff := 400 * time.Millisecond
	for attempt := 0; ; attempt++ {
		resp, err := d.send(ctx, t, method, path, q, raw, "application/json")
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()
		if err != nil {
			return fmt.Errorf("vercel: read response body: %w", err)
		}
		if resp.StatusCode < 300 {
			if out != nil && len(data) > 0 {
				if err := json.Unmarshal(data, out); err != nil {
					return fmt.Errorf("vercel: decode %s %s: %w", method, path, err)
				}
			}
			return nil
		}
		e := decodeError(resp, data, t.APIKey)
		var wait time.Duration
		switch {
		case resp.StatusCode == http.StatusTooManyRequests && attempt < 3 && e.RetryAfter <= maxRetryAfter:
			wait = max(e.RetryAfter, 500*time.Millisecond)
		case resp.StatusCode >= 500 && attempt < 2 && (method == http.MethodGet || method == http.MethodDelete):
			wait, backoff = backoff, backoff*2
		default:
			return e
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (after %w)", e, ctx.Err())
		case <-time.After(wait):
		}
	}
}

// send 发出一次请求（调用方关闭 Body）。令牌只出现在请求头中，不进入错误与日志。
func (d *Driver) send(ctx context.Context, t sandbox.Target, method, path string, q url.Values, body []byte, contentType string) (*http.Response, error) {
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(cctx, method, endpointURL(t, path, q), rd)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+t.APIKey)
	req.Header.Set("User-Agent", "opengent-sandbox-vercel")
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := d.client().Do(req)
	if err != nil {
		cancel()
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // 不重复输出带查询参数的地址
		}
		return nil, fmt.Errorf("vercel: %s %s: %w", method, path, err)
	}
	resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

// Close 关闭响应流并释放单次请求的超时计时器。
func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// decodeError 解码错误应答；平台在错误信息中回显的 Access Token 被替换掉（AGENTS.md §3.6）。
func decodeError(resp *http.Response, data []byte, token string) *apiError {
	e := &apiError{Status: resp.StatusCode}
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &body) == nil {
		e.Code, e.Message = sandbox.Redact(body.Error.Code, token), sandbox.Redact(body.Error.Message, token)
	}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s >= 0 {
		e.RetryAfter = time.Duration(s) * time.Second
	}
	return e
}

// apiSandbox 是沙箱（只取用到的字段；时间为 epoch 毫秒）。
type apiSandbox struct {
	Name               string         `json:"name"`
	Status             string         `json:"status"` // running | stopping | stopped
	CurrentSessionID   string         `json:"currentSessionId"`
	CurrentSnapshotID  string         `json:"currentSnapshotId"`
	Region             string         `json:"region"`
	Image              string         `json:"image"`
	Persistent         *bool          `json:"persistent"`
	SnapshotExpiration *int64         `json:"snapshotExpiration"`
	KeepLastSnapshots  *keepLast      `json:"keepLastSnapshots"`
	NetworkPolicy      *policyView    `json:"networkPolicy"`
	Tags               map[string]any `json:"tags"`
}

type keepLast struct {
	Count         int    `json:"count"`
	Expiration    *int64 `json:"expiration,omitempty"`
	DeleteEvicted *bool  `json:"deleteEvicted,omitempty"`
}

// apiSession 是一次运行（会话 ID 为 sbx_…）。
type apiSession struct {
	ID            string      `json:"id"`
	Status        string      `json:"status"` // pending | running | stopping | stopped | failed | aborted | snapshotting
	Timeout       int64       `json:"timeout"`
	RequestedAt   int64       `json:"requestedAt"`
	StartedAt     *int64      `json:"startedAt"`
	NetworkPolicy *policyView `json:"networkPolicy"`
}

// sandboxResponse 是创建、读取与恢复的应答。
type sandboxResponse struct {
	Sandbox apiSandbox  `json:"sandbox"`
	Session *apiSession `json:"session"`
	Resumed bool        `json:"resumed"`
}

// policyView 是应答中的网络策略：应答总是旧格式（mode、allowedDomains、allowedCIDRs、deniedCIDRs）。
type policyView struct {
	Mode           string   `json:"mode"`
	AllowedDomains []string `json:"allowedDomains"`
	AllowedCIDRs   []string `json:"allowedCIDRs"`
	DeniedCIDRs    []string `json:"deniedCIDRs"`
}

// networkPolicy 是下发的网络策略（SDK 的格式）：默认拒绝，只按 SNI 放行 Allow 中的域名，Subnets.Deny 优先于所有放行。
// 从不使用 subnets.allow（会放开全部 DNS 解析，形成 DNS 外传通道；CIDR 放行也绕过 SNI 判定）与 TLS 终止的注入规则。
type networkPolicy struct {
	Allow   []string `json:"allow"`
	Subnets *subnets `json:"subnets,omitempty"`
}

type subnets struct {
	Deny []string `json:"deny,omitempty"`
}

// matches 报告平台上保存的策略与期望的一致（顺序无关）。读不到策略时视为不一致（宁可多下发一次）。
func (p networkPolicy) matches(v *policyView) bool {
	if v == nil || v.Mode != "custom" || len(v.AllowedCIDRs) > 0 {
		return false
	}
	var deny []string
	if p.Subnets != nil {
		deny = p.Subnets.Deny
	}
	return sameSet(p.Allow, v.AllowedDomains) && sameSet(deny, v.DeniedCIDRs)
}

func sameSet(a, b []string) bool {
	m := map[string]int{}
	for _, v := range a {
		m[v] |= 1
	}
	for _, v := range b {
		m[v] |= 2
	}
	for _, f := range m {
		if f != 3 {
			return false
		}
	}
	return true
}

// commandRecord 是一条命令。ExitCode 为 nil 表示仍在运行。
type commandRecord struct {
	ID       string `json:"id"`
	ExitCode *int   `json:"exitCode"`
}

// commandResult 是带 wait 执行的命令的结果。
type commandResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// runWait 在会话中执行命令并等待结束。`wait: true` 的应答是 JSON 行流：先 {command}，最后带退出码的 {command}；出错时
// {stream:"error", data:{code, message}}。真实 Vercel 的流中没有输出（与 @vercel/sandbox 相同，输出只能经
// GET …/cmd/{id}/logs 读取，2026-10-26 实测），命令结束后再读一次日志。输出只保留前 64 KiB。
func (d *Driver) runWait(ctx context.Context, t sandbox.Target, sessionID string, cmd map[string]any) (commandResult, error) {
	cmd["wait"] = true
	raw, err := json.Marshal(cmd)
	if err != nil {
		return commandResult{}, err
	}
	base := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/cmd"
	resp, err := d.send(ctx, t, http.MethodPost, base, nil, raw, "application/json")
	if err != nil {
		return commandResult{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return commandResult{}, decodeError(resp, data, t.APIKey)
	}
	var res commandResult
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		ev, err := decodeCommandEvent(sc.Bytes())
		if err != nil {
			return res, err
		}
		if ev == nil || ev.Command == nil || ev.Command.ExitCode == nil {
			continue
		}
		res.ExitCode = *ev.Command.ExitCode
		res.Stdout, res.Stderr, err = d.commandLogs(ctx, t, base+"/"+url.PathEscape(ev.Command.ID)+"/logs")
		return res, err
	}
	if err := sc.Err(); err != nil {
		return res, fmt.Errorf("vercel: command stream: %w", err)
	}
	return res, errors.New("vercel: the command stream ended before the command exited")
}

// commandEvent 是命令流或日志流中的一行。
type commandEvent struct {
	Command *commandRecord  `json:"command"`
	Stream  string          `json:"stream"`
	Data    json.RawMessage `json:"data"`
}

// decodeCommandEvent 解析一行；空行返回 nil，{stream:"error"} 返回错误。
func decodeCommandEvent(line []byte) (*commandEvent, error) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return nil, nil
	}
	var ev commandEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return nil, fmt.Errorf("vercel: command stream: %w", err)
	}
	if ev.Stream == "error" {
		var e struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(ev.Data, &e)
		return nil, fmt.Errorf("vercel: command failed: %s %s", e.Code, e.Message)
	}
	return &ev, nil
}

// commandLogs 读取已结束命令的输出（JSON 行流 {stream, data}）。
func (d *Driver) commandLogs(ctx context.Context, t sandbox.Target, path string) (stdout, stderr string, err error) {
	resp, err := d.send(ctx, t, http.MethodGet, path, nil, nil, "")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return "", "", fmt.Errorf("vercel: command logs: %w", decodeError(resp, data, t.APIKey))
	}
	var out, errOut strings.Builder
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		ev, err := decodeCommandEvent(sc.Bytes())
		if err != nil {
			return out.String(), errOut.String(), err
		}
		if ev == nil || (ev.Stream != "stdout" && ev.Stream != "stderr") {
			continue
		}
		var s string
		if json.Unmarshal(ev.Data, &s) != nil {
			s = string(ev.Data)
		}
		b := &out
		if ev.Stream == "stderr" {
			b = &errOut
		}
		if b.Len() < 64<<10 {
			b.WriteString(s)
		}
	}
	if err := sc.Err(); err != nil {
		return out.String(), errOut.String(), fmt.Errorf("vercel: command logs: %w", err)
	}
	return out.String(), errOut.String(), nil
}
