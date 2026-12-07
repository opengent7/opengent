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

// Vercel 参数差异：创建体 projectId、按名 ?projectId=、列表 ?project=；
// 仅 ?resume=true 会恢复沙箱，只读观察严禁带 resume。

const (
	callTimeout   = 60 * time.Second
	maxRetryAfter = 20 * time.Second
)

type apiError struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
}

func (e *apiError) Error() string {
	return fmt.Sprintf("vercel: HTTP %d %s", e.Status, strings.TrimSpace(e.Code+" "+e.Message))
}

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

func isBusy(err error) bool {
	e, ok := asAPI(err)
	return ok && (e.Code == codeSandboxStopping || e.Code == codeSnapshotting)
}

// 410 会话结束视为已停；排除 snapshot_not_found（数据已丢失，不可吞掉）。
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

// 兼容 409 与 400 bad_request "already exists"（OpenAPI 与实际 SDK fixture 差异）。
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

func endpointURL(t sandbox.Target, path string, q url.Values) string {
	if q == nil {
		q = url.Values{}
	}
	q.Set("teamId", t.Options[OptionTeamID])
	return strings.TrimRight(t.Endpoint, "/") + path + "?" + q.Encode()
}

// 429 按 Retry-After 重试；5xx 仅重试 GET/DELETE，POST 非幂等绝不自动重试。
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
	minRateLimitWait := 500 * time.Millisecond
	if d.retryBackoff > 0 {
		backoff = d.retryBackoff
		minRateLimitWait = d.retryBackoff
	}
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
			wait = max(e.RetryAfter, minRateLimitWait)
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
			err = ue.Err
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

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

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

// 时间字段均为 epoch 毫秒。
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

type apiSession struct {
	ID            string      `json:"id"`
	Status        string      `json:"status"` // pending | running | stopping | stopped | failed | aborted | snapshotting
	Timeout       int64       `json:"timeout"`
	RequestedAt   int64       `json:"requestedAt"`
	StartedAt     *int64      `json:"startedAt"`
	NetworkPolicy *policyView `json:"networkPolicy"`
}

type sandboxResponse struct {
	Sandbox apiSandbox  `json:"sandbox"`
	Session *apiSession `json:"session"`
	Resumed bool        `json:"resumed"`
}

// 应答始终返回旧版字段格式，与下发的 networkPolicy 结构不同。
type policyView struct {
	Mode           string   `json:"mode"`
	AllowedDomains []string `json:"allowedDomains"`
	AllowedCIDRs   []string `json:"allowedCIDRs"`
	DeniedCIDRs    []string `json:"deniedCIDRs"`
}

// 严禁使用 subnets.allow（放开全部 DNS 形成外传通道且绕过 SNI）与 TLS 终止注入规则。
type networkPolicy struct {
	Allow   []string `json:"allow"`
	Subnets *subnets `json:"subnets,omitempty"`
}

type subnets struct {
	Deny []string `json:"deny,omitempty"`
}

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

type commandRecord struct {
	ID       string `json:"id"`
	ExitCode *int   `json:"exitCode"`
}

type commandResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// 真实 Vercel wait 流不含输出，结束后须再读 /cmd/{id}/logs（上限 64 KiB）。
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

type commandEvent struct {
	Command *commandRecord  `json:"command"`
	Stream  string          `json:"stream"`
	Data    json.RawMessage `json:"data"`
}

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
