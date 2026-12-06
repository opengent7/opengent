// Package opensandbox 是 OpenSandbox 生命周期 API 的沙箱驱动（需求文档 §8.8.2；M2 U6，协议见 OpenSandbox 的
// specs/sandbox-lifecycle.yml）。以 OpenGent Runtime 镜像创建沙箱，家目录与 Workspace 是独立保留的命名卷，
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
const (
	metaInstance    = "opengent.instance"
	metaStorage     = "opengent.storage"
	retainedStorage = "retained-v1"
)

// ErrDataCleanupRequired means compute deletion cannot prove deletion of independent data
// volumes. OpenSandbox 1.1.1 has no public volume deletion API; never report a false purge.
var ErrDataCleanupRequired = errors.New("opensandbox: DATA_CLEANUP_REQUIRED: persistent volumes are retained; verified backend volume cleanup is required")

// defaultEntrypoint 与 Runtime 镜像的 ENTRYPOINT 相同（OpenSandbox 创建时必须给出入口，以便在其前注入 execd）。
var defaultEntrypoint = []string{"tini", "--", "/opt/opengent/runtime/og-init"}

// Driver 实现 sandbox.Driver。
type Driver struct {
	// Allow 是实例可以访问的平台地址（host:port：注册服务、Tunnel Hub、凭据代换端点）；其余出站一律拒绝。只在启动环境中
	// 没有平台地址时使用：正常情况下放行本次注入实例的地址（按目标的平台入口选择，D-080；sandbox.PlatformAddrs）。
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

	stopGate sandbox.AttemptGate
}

var (
	_ sandbox.Driver     = (*Driver)(nil)
	_ sandbox.DataKeeper = (*Driver)(nil)
)

// KeepsData 实现 sandbox.DataKeeper：新卷以 deleteOnSandboxTermination=false 创建，独立于计算资源保留。
func (d *Driver) KeepsData() bool { return true }

// Capabilities 实现 sandbox.Driver。
func (d *Driver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistenceDisk, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSelfHosted,
		// 自定义镜像（M7-8）：创建请求的 image.auth 带平台仓库的机器人凭据（OpenSandbox 规范 ImageSpec.auth，release-1.1.1
		// 起；Docker 后端用于 docker pull，Kubernetes 后端写成随沙箱删除的 imagePullSecret）。
		UserIsolation: true, CustomImage: true,
	}
}

// sandboxInfo 是生命周期 API 返回的沙箱（只取用到的字段）。
type sandboxInfo struct {
	ID       string            `json:"id"`
	Metadata map[string]string `json:"metadata"`
	Status   struct {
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

// Error 返回平台状态码及已脱敏的错误说明。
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
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("opensandbox: read response body: %w", err)
	}
	if resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode}
		_ = json.Unmarshal(raw, e)
		// 错误信息中回显的 API Key 被替换掉（AGENTS.md §3.6）。
		e.Message, e.Code = sandbox.Redact(e.Message, t.APIKey), sandbox.Redact(e.Code, t.APIKey)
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

// Check 实现 sandbox.Driver：列出沙箱以校验 Endpoint 与 API Key（自托管平台的资源上限由部署决定，不报告）。
func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	err := d.do(ctx, t, http.MethodGet, "/sandboxes?pageSize=1", nil, nil)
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

// find includes stopping sandboxes: they may still own volumes and must not be mistaken for
// missing compute. A duplicate active sandbox is ambiguous, so no mutation is safe.
func (d *Driver) find(ctx context.Context, t sandbox.Target, instanceID string) (*sandboxInfo, error) {
	var found *sandboxInfo
	for number := 1; number <= 1000; number++ {
		var page struct {
			Items      []sandboxInfo `json:"items"`
			Pagination struct {
				TotalPages  int  `json:"totalPages"`
				HasNextPage bool `json:"hasNextPage"`
			} `json:"pagination"`
		}
		q := url.Values{"metadata": {metaInstance + "=" + instanceID}, "pageSize": {"100"}, "page": {strconv.Itoa(number)}}
		if err := d.do(ctx, t, http.MethodGet, "/sandboxes?"+q.Encode(), nil, &page); err != nil {
			return nil, err
		}
		for i := range page.Items {
			s := &page.Items[i]
			if s.Status.State == "Terminated" {
				continue
			}
			if found != nil {
				return nil, fmt.Errorf("opensandbox: multiple active sandboxes for %s; refusing to change persistent data", instanceID)
			}
			found = s
		}
		if !page.Pagination.HasNextPage && page.Pagination.TotalPages <= number {
			return found, nil
		}
	}
	return nil, errors.New("opensandbox: sandbox listing exceeded the safe pagination limit")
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

// Ensure replaces failed compute only when its volumes were created with independent retention.
// Snapshot preparation and ordinary recovery must never create missing volumes.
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
		case "Failed":
			if s.Metadata[metaStorage] != retainedStorage {
				return fmt.Errorf("opensandbox: legacy sandbox %s may delete its data volumes; refusing automatic replacement; recover its data or rebuild from a verified snapshot", s.ID)
			}
			if err := d.deleteCompute(ctx, t, s.ID); err != nil {
				return err
			}
		default:
			return fmt.Errorf("opensandbox: sandbox %s is %s; refusing replacement until its state is safe", s.ID, s.Status.State)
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
			err = fmt.Errorf("HTTP %d %s", resp.StatusCode, sandbox.Redact(strings.TrimSpace(string(raw)), token, t.APIKey))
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

// VolumeName 是实例第 generation 组持久卷中 name（home / workspace）的卷名：第 0 组为 og-<ULID>-<name>（与旧版本相同），
// 之后为 og-<ULID>-g<N>-<name>。无法备份当前数据的重建换用下一组卷，旧卷保持不动，供管理员人工找回（D-079）。
func VolumeName(instanceID string, generation int32, name string) string {
	vol := strings.ToLower(strings.TrimPrefix(instanceID, "ins_"))
	if generation > 0 {
		return "og-" + vol + "-g" + strconv.FormatInt(int64(generation), 10) + "-" + name
	}
	return "og-" + vol + "-" + name
}

// createRequest 组装创建请求：Runtime 镜像、引导环境、资源上限、两个命名卷与只放行 Gateway 的出站策略（目标选择由集群
// 限制出站时不下发：OpenSandbox 的 gVisor 运行时拒绝网络策略）。
func (d *Driver) createRequest(t sandbox.Target, r provider.EnsureRequest) map[string]any {
	volume := func(name, path string) map[string]any {
		return map[string]any{
			"name": name, "mountPath": path,
			"pvc": map[string]any{"claimName": VolumeName(r.Instance.ID, r.DataGeneration, name), "createIfNotExists": r.AllowCreateData, "deleteOnSandboxTermination": false},
		}
	}
	var egress []map[string]any
	for _, a := range sandbox.PlatformAddrs(r.Env, d.Allow) {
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
	image := map[string]any{"uri": r.Image}
	if r.RegistryAuth.Robot() {
		// 只有机器人凭据（用户名 + 密码）能经仓库的 token 接口换取拉取令牌；短期令牌只给节点使用。
		image["auth"] = map[string]any{"username": r.RegistryAuth.Username, "password": r.RegistryAuth.Password}
	}
	req := map[string]any{
		"image":      image,
		"entrypoint": entry,
		"env":        r.Env,
		"resourceLimits": map[string]any{
			"cpu": strconv.FormatInt(r.Resources.CPUMillis, 10) + "m", "memory": strconv.FormatInt(r.Resources.MemoryBytes>>20, 10) + "Mi",
		},
		"metadata": map[string]string{metaInstance: r.Instance.ID, "opengent.tenant": r.Instance.TenantID, metaStorage: retainedStorage},
		"volumes":  []any{volume("home", "/home/agent"), volume("workspace", "/workspace")},
	}
	if !t.ClusterEgress {
		req["networkPolicy"] = map[string]any{"defaultAction": "deny", "egress": egress}
	}
	return req
}

// Stop 实现 sandbox.Driver：暂停沙箱（进程与数据保留）。没有沙箱时视为已停止。非空 AttemptID 经 stopGate 抑制重复下发（D-126）。
func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	key := ""
	if r.AttemptID != "" {
		key = t.ID + "\x00" + r.Instance.ID + "\x00" + r.AttemptID
	}
	return d.stopGate.Do(ctx, key, func() error {
		return d.stopOnce(ctx, t, r)
	})
}

// ErrSandboxMissing 表示实例沙箱在重启 Stop 路径中未查到（例如瞬态空列表）：AllowAbsent=false 时绝不按已停止返回 nil（D-126）。
var ErrSandboxMissing = errors.New("opensandbox: the instance's sandbox was not found")

func (d *Driver) stopOnce(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	s, err := d.find(ctx, t, r.Instance.ID)
	if err != nil {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
	}
	if s == nil {
		if r.AllowAbsent {
			return nil
		}
		return fmt.Errorf("%w: %w (%s)", provider.ErrStopNotDispatched, ErrSandboxMissing, r.Instance.ID)
	}
	switch s.Status.State {
	case "Paused":
		return nil
	case "Pausing":
		// 仅执行只读等待、本次未发送 POST /pause；若等待失败则标记 ErrStopNotDispatched 同时保留底层错误（D-126）。
		if err := d.wait(ctx, t, s.ID, "Paused"); err != nil {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
		}
		return nil
	}
	if r.AllowStop != nil {
		allow, ferr := r.AllowStop(ctx)
		if ferr != nil {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, ferr)
		}
		if !allow {
			return provider.ErrStaleStop
		}
	}
	if err := d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.ID)+"/pause", nil, nil); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && ae.Status != http.StatusRequestTimeout && ae.Status != http.StatusTooManyRequests && ae.Status != http.StatusConflict {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
		}
		return err
	}
	return d.wait(ctx, t, s.ID, "Paused")
}

// IsStopped 实现 sandbox.StopStateInspector：仅当明确读到原沙箱处于 Paused 终态时返回 stopped=true, known=true，
// Running 返回 stopped=false, known=true；列表中暂时缺失（s == nil）或处于 Pending/Pausing/Resuming 等过渡态时一律返回 known=false（D-126）。
func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	s, err := d.find(ctx, t, inst.ID)
	if err != nil {
		return false, false, err
	}
	if s == nil {
		return false, false, nil
	}
	switch s.Status.State {
	case "Paused":
		return true, true, nil
	case "Running":
		return false, true, nil
	default:
		return false, false, nil
	}
}

// deleteCompute waits for termination before another sandbox can attach the retained volumes.
func (d *Driver) deleteCompute(ctx context.Context, t sandbox.Target, id string) error {
	if err := d.do(ctx, t, http.MethodDelete, "/sandboxes/"+url.PathEscape(id), nil, nil); err != nil && !notFound(err) {
		return err
	}
	interval := d.PollInterval
	if interval <= 0 {
		interval = time.Second
	}
	for {
		var s sandboxInfo
		err := d.do(ctx, t, http.MethodGet, "/sandboxes/"+url.PathEscape(id), nil, &s)
		if notFound(err) || (err == nil && s.Status.State == "Terminated") {
			return nil
		}
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

// Delete replaces compute for a snapshot-backed rebuild. Final purge reports retained data
// rather than releasing the instance record while unmanaged volumes still hold user data.
// KeepData (the current data was not captured) only deletes compute whose volumes are retained
// independently; a legacy sandbox would take its volumes with it, so it is left untouched.
func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	s, err := d.find(ctx, t, r.Instance.ID)
	if err != nil {
		return err
	}
	if r.KeepData {
		if s == nil {
			return nil
		}
		if s.Metadata[metaStorage] != retainedStorage {
			return fmt.Errorf("%w: legacy sandbox %s may delete its volumes with it", provider.ErrDataNotProtected, s.ID)
		}
		return d.deleteCompute(ctx, t, s.ID)
	}
	if s != nil {
		if !r.Rebuild && s.Metadata[metaStorage] == retainedStorage {
			return ErrDataCleanupRequired
		}
		if err := d.deleteCompute(ctx, t, s.ID); err != nil {
			return err
		}
	}
	if !r.Rebuild {
		return ErrDataCleanupRequired
	}
	return nil
}
