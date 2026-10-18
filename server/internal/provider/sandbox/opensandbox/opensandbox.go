// Package opensandbox 是 OpenSandbox 生命周期 API 的沙箱驱动（需求文档 §8.8.2；M2 U6，协议见 OpenSandbox 的
// specs/sandbox-lifecycle.yml）。以 OpenGent Runtime 镜像创建沙箱，家目录与 Workspace 是平台的命名卷（随沙箱删除），
// 休眠映射为平台暂停，出站只放行 Gateway（实例经实例主动隧道访问与出站）。
package opensandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

// apiKeyHeader 是 OpenSandbox 的认证头。
const apiKeyHeader = "OPEN-SANDBOX-API-KEY"

// metaInstance 是标记沙箱所属实例的元数据键。
const metaInstance = "opengent.instance"

// defaultEntrypoint 与 Runtime 镜像的 ENTRYPOINT 相同（OpenSandbox 创建时必须给出入口，以便在其前注入 execd）。
var defaultEntrypoint = []string{"tini", "--", "/opt/opengent/runtime/og-init"}

// Driver 实现 sandbox.Driver。
type Driver struct {
	// Allow 是实例可以访问的平台地址（host:port：注册服务、Tunnel Hub、凭据代换端点）；其余出站一律拒绝。
	Allow []string
	// HTTP 为空时使用默认客户端。创建沙箱是同步的（含拉取镜像与启动出站 sidecar），只受调用方 ctx 约束；其余调用各有
	// 30 秒上限。
	HTTP *http.Client
	// PollInterval 是等待状态变化的轮询间隔，默认 1 秒。
	PollInterval time.Duration
	// Entrypoint 为空时使用 Runtime 镜像的入口（tini + og-init）。
	Entrypoint []string
	// ExecdPort 是沙箱内 execd 的端口，默认 44772（恢复后经服务端代理写入引导令牌）。
	ExecdPort int
}

var _ sandbox.Driver = (*Driver)(nil)

// Capabilities 实现 sandbox.Driver。
func (d *Driver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSelfHosted,
		UserIsolation: true, CustomImage: true,
	}
}

// sandboxInfo 是生命周期 API 返回的沙箱（只取用到的字段）。
type sandboxInfo struct {
	ID     string `json:"id"`
	Status struct {
		State   string `json:"state"`
		Reason  string `json:"reason"`
		Message string `json:"message"`
	} `json:"status"`
}

// apiError 是平台返回的错误。
type apiError struct {
	Status  int
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *apiError) Error() string {
	return fmt.Sprintf("opensandbox: HTTP %d %s %s", e.Status, e.Code, e.Message)
}

func (d *Driver) client() *http.Client {
	if d.HTTP != nil {
		return d.HTTP
	}
	return http.DefaultClient
}

// callTimeout 是创建以外的平台调用的上限。
const callTimeout = 30 * time.Second

func (d *Driver) do(ctx context.Context, t sandbox.Target, method, path string, body, out any) error {
	if method != http.MethodPost || path != "/sandboxes" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, callTimeout)
		defer cancel()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(t.Endpoint, "/")+"/v1"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set(apiKeyHeader, t.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.client().Do(req)
	if err != nil {
		return fmt.Errorf("opensandbox: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode}
		_ = json.Unmarshal(raw, e)
		return e
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func notFound(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// Check 实现 sandbox.Driver：列出沙箱以校验 Endpoint 与 API Key。
func (d *Driver) Check(ctx context.Context, endpoint, apiKey string) provider.SandboxCheck {
	err := d.do(ctx, sandbox.Target{Endpoint: endpoint, APIKey: apiKey}, http.MethodGet, "/sandboxes?pageSize=1", nil, nil)
	var e *apiError
	switch {
	case err == nil:
		return provider.SandboxCheck{Reachable: true, Authorized: true}
	case errors.As(err, &e) && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden):
		return provider.SandboxCheck{Reachable: true, Error: "the API key was rejected"}
	case errors.As(err, &e):
		return provider.SandboxCheck{Reachable: true, Error: e.Error()}
	}
	return provider.SandboxCheck{Error: err.Error()}
}

// find 返回实例当前的沙箱（按元数据查找，跳过已终止的）；没有时返回 nil。
func (d *Driver) find(ctx context.Context, t sandbox.Target, instanceID string) (*sandboxInfo, error) {
	var page struct {
		Items []sandboxInfo `json:"items"`
	}
	q := url.Values{"metadata": {metaInstance + "=" + instanceID}, "pageSize": {"20"}}
	if err := d.do(ctx, t, http.MethodGet, "/sandboxes?"+q.Encode(), nil, &page); err != nil {
		return nil, err
	}
	for i := range page.Items {
		switch page.Items[i].Status.State {
		case "Terminated", "Stopping":
			continue
		}
		return &page.Items[i], nil
	}
	return nil, nil
}

// wait 轮询沙箱直到进入 want；进入 Failed 或消失时返回错误。等待暂停时，经过 Pausing 后又回到 Running 表示暂停失败
// （Kubernetes 后端提交镜像失败时恢复运行，状态里没有失败原因），立即返回错误，不等到操作超时。
func (d *Driver) wait(ctx context.Context, t sandbox.Target, id, want string) error {
	interval := d.PollInterval
	if interval <= 0 {
		interval = time.Second
	}
	pausing := false
	for {
		var s sandboxInfo
		if err := d.do(ctx, t, http.MethodGet, "/sandboxes/"+url.PathEscape(id), nil, &s); err != nil {
			return err
		}
		switch s.Status.State {
		case want:
			return nil
		case "Failed", "Terminated":
			return fmt.Errorf("opensandbox: sandbox %s is %s: %s %s", id, s.Status.State, s.Status.Reason, s.Status.Message)
		case "Pausing":
			pausing = true
		case "Running":
			if want == "Paused" && pausing {
				return fmt.Errorf("opensandbox: pausing sandbox %s failed; the platform resumed it", id)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("opensandbox: waiting for %s to become %s: %w", id, want, ctx.Err())
		case <-time.After(interval):
		}
	}
}

// Ensure 实现 sandbox.Driver：已有沙箱时恢复（暂停中）或保持；失败的沙箱删除后重建（命名卷保留）；没有时创建。
func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	s, err := d.find(ctx, t, r.Instance.ID)
	if err != nil {
		return err
	}
	if s != nil {
		switch s.Status.State {
		case "Running":
			return nil
		case "Paused", "Pausing":
			if s.Status.State == "Pausing" {
				if err := d.wait(ctx, t, s.ID, "Paused"); err != nil {
					return err
				}
			}
			if err := d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.ID)+"/resume", nil, nil); err != nil {
				return err
			}
			if err := d.wait(ctx, t, s.ID, "Running"); err != nil {
				return err
			}
			return d.deliverToken(ctx, t, s.ID, r.Env[sandbox.TokenEnv])
		case "Pending", "Resuming":
			return d.wait(ctx, t, s.ID, "Running")
		default: // Failed：删除后重建，数据在命名卷中
			if err := d.do(ctx, t, http.MethodDelete, "/sandboxes/"+url.PathEscape(s.ID), nil, nil); err != nil && !notFound(err) {
				return err
			}
		}
	}
	var created sandboxInfo
	if err := d.do(ctx, t, http.MethodPost, "/sandboxes", d.createRequest(t, r), &created); err != nil {
		return err
	}
	if created.Status.State == "Running" {
		return nil
	}
	return d.wait(ctx, t, created.ID, "Running")
}

// deliverToken 经服务端代理调用沙箱内的 execd（root），把这次启动签发的引导令牌写入 og-runtime 的私有目录：Kubernetes
// 后端恢复时重新创建容器，实例证书与创建时的令牌都不可用（sandbox.TokenFile）。Docker 后端恢复后进程仍在、证书仍有效，
// 文件不会被使用，Runtime Agent 下次启动时删除它。
func (d *Driver) deliverToken(ctx context.Context, t sandbox.Target, id, token string) error {
	if token == "" {
		return nil
	}
	port := d.ExecdPort
	if port == 0 {
		port = 44772
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	meta, _ := json.Marshal(map[string]any{"path": sandbox.TokenFile, "owner": "og-runtime", "group": "og-runtime", "mode": 600})
	part, err := mw.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="metadata"; filename="metadata.json"`}, "Content-Type": {"application/json"},
	})
	if err == nil {
		_, _ = part.Write(meta)
		part, err = mw.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {`form-data; name="file"; filename="bootstrap-token"`}, "Content-Type": {"application/octet-stream"},
		})
	}
	if err != nil {
		return err
	}
	_, _ = part.Write([]byte(token))
	if err := mw.Close(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	u := fmt.Sprintf("%s/v1/sandboxes/%s/proxy/%d/files/upload", strings.TrimRight(t.Endpoint, "/"), url.PathEscape(id), port)
	// execd 刚随容器启动时代理可能暂时不通：短暂重试。
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body.Bytes()))
		if err != nil {
			return err
		}
		req.Header.Set(apiKeyHeader, t.APIKey)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := d.client().Do(req)
		if err == nil {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode < 300 {
				return nil
			}
			err = fmt.Errorf("HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		if attempt >= 9 {
			return fmt.Errorf("opensandbox: deliver the bootstrap token to %s: %w", id, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("opensandbox: deliver the bootstrap token to %s: %w", id, ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

// createRequest 组装创建请求：Runtime 镜像、引导环境、资源上限、两个命名卷与只放行 Gateway 的出站策略（目标选择由集群
// 限制出站时不下发：OpenSandbox 的 gVisor 运行时拒绝网络策略）。
func (d *Driver) createRequest(t sandbox.Target, r provider.EnsureRequest) map[string]any {
	vol := strings.ToLower(strings.TrimPrefix(r.Instance.ID, "ins_"))
	volume := func(name, path string) map[string]any {
		return map[string]any{
			"name": name, "mountPath": path,
			"pvc": map[string]any{"claimName": "og-" + vol + "-" + name, "createIfNotExists": true, "deleteOnSandboxTermination": true},
		}
	}
	var egress []map[string]any
	for _, a := range d.Allow {
		host, port, err := net.SplitHostPort(a)
		n, perr := strconv.Atoi(port)
		if err != nil || perr != nil {
			continue
		}
		egress = append(egress, map[string]any{"action": "allow", "target": host, "ports": []int{n}})
	}
	entry := d.Entrypoint
	if len(entry) == 0 {
		entry = defaultEntrypoint
	}
	req := map[string]any{
		"image":      map[string]any{"uri": r.Image},
		"entrypoint": entry,
		"env":        r.Env,
		"resourceLimits": map[string]any{
			"cpu": strconv.FormatInt(r.Resources.CPUMillis, 10) + "m", "memory": strconv.FormatInt(r.Resources.MemoryBytes>>20, 10) + "Mi",
		},
		"metadata": map[string]string{metaInstance: r.Instance.ID, "opengent.tenant": r.Instance.TenantID},
		"volumes":  []any{volume("home", "/home/agent"), volume("workspace", "/workspace")},
	}
	if !t.ClusterEgress {
		req["networkPolicy"] = map[string]any{"defaultAction": "deny", "egress": egress}
	}
	return req
}

// Stop 实现 sandbox.Driver：暂停沙箱（进程与数据保留）。没有沙箱时视为已停止。
func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	s, err := d.find(ctx, t, r.Instance.ID)
	if err != nil || s == nil {
		return err
	}
	switch s.Status.State {
	case "Paused":
		return nil
	case "Pausing":
		return d.wait(ctx, t, s.ID, "Paused")
	}
	if err := d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.ID)+"/pause", nil, nil); err != nil {
		return err
	}
	return d.wait(ctx, t, s.ID, "Paused")
}

// Delete 实现 sandbox.Driver：删除沙箱与随之创建的命名卷。没有沙箱时视为已删除。
func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	for range 10 {
		s, err := d.find(ctx, t, r.Instance.ID)
		if err != nil || s == nil {
			return err
		}
		if err := d.do(ctx, t, http.MethodDelete, "/sandboxes/"+url.PathEscape(s.ID), nil, nil); err != nil && !notFound(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d.PollInterval + 100*time.Millisecond):
		}
	}
	return fmt.Errorf("opensandbox: sandbox of %s still exists after deletion", r.Instance.ID)
}
