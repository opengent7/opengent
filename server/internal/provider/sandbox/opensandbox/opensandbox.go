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

	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const apiKeyHeader = "OPEN-SANDBOX-API-KEY"

const (
	metaInstance     = "opengent.instance"
	metaStorage      = "opengent.storage"
	retainedStorage  = "retained-v1"
	ephemeralStorage = "ephemeral-v1"
)

// OpenSandbox 1.1.1 无公开删卷接口，严禁在持久卷仍残留时误报彻底清除。
var ErrDataCleanupRequired = errors.New("opensandbox: DATA_CLEANUP_REQUIRED: persistent volumes are retained; verified backend volume cleanup is required")

// OpenSandbox 创建时必须显式提供入口以便前置注入 execd。
var defaultEntrypoint = []string{"tini", "--", "/opt/opengent/runtime/og-init"}

type Driver struct {
	Allow        []string
	HTTP         *http.Client
	PollInterval time.Duration
	Entrypoint   []string
	ExecdPort    int

	stopGate sandbox.AttemptGate
}

var (
	_ sandbox.Driver                   = (*Driver)(nil)
	_ sandbox.DataKeeper               = (*Driver)(nil)
	_ sandbox.EphemeralAbsenceVerifier = (*Driver)(nil)
)

func (d *Driver) KeepsData() bool { return true }

func (d *Driver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistenceDisk, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSelfHosted,
		UserIsolation: true, CustomImage: true, Ephemeral: true, Fork: true,
		EgressProfiles: []string{"default", "hermetic"},
	}
}

type sandboxInfo struct {
	ID       string            `json:"id"`
	Metadata map[string]string `json:"metadata"`
	Status   struct {
		State   string `json:"state"`
		Reason  string `json:"reason"`
		Message string `json:"message"`
	} `json:"status"`
}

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
		e.Message, e.Code = sandbox.Redact(e.Message, t.APIKey), sandbox.Redact(e.Code, t.APIKey)
		return e
	}
	if out != nil {
		if len(raw) == 0 {
			return errors.New("opensandbox: empty response body")
		}
		return json.Unmarshal(raw, out)
	}
	return nil
}

func notFound(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	var page struct {
		Items *[]json.RawMessage `json:"items"`
	}
	err := d.do(ctx, t, http.MethodGet, "/sandboxes?pageSize=1", nil, &page)
	var e *apiError
	switch {
	case err == nil && page.Items != nil:
		return provider.SandboxCheck{Reachable: true, Authorized: true}
	case err == nil:
		return provider.SandboxCheck{Error: "unexpected response from sandbox endpoint"}
	case errors.Is(err, egress.ErrForbiddenDestination):
		return provider.SandboxCheck{Error: "destination address is not allowed"}
	case errors.As(err, &e) && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden):
		return provider.SandboxCheck{Reachable: true, Error: "the API key was rejected"}
	case errors.As(err, &e):
		// 不回显上游原始 HTTP 状态或响应体，也不在非认证响应上暴露 reachable=true（SSRF-04）。
		return provider.SandboxCheck{Error: "unexpected response from sandbox endpoint"}
	}
	// 折叠底层拨号/DNS/TLS 报错，防止连通性检查沦为内网端口与协议探测 Oracle（SSRF-04）。
	return provider.SandboxCheck{Error: "cannot reach sandbox endpoint"}
}

// 须包含 Stopping 态沙箱（仍持有卷，不可误判缺失）；发现重复活跃沙箱时拒绝任何变更。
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

// 等暂停时若 Pausing 后回落 Running 即判失败（K8s 后端镜像提交失败无原因字段，立即中止）。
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

// 仅独立保留卷的失败计算可替换；普通恢复缺失卷时绝不新建。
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

// 经 execd 写入 TokenFile，供 K8s 后端重建容器恢复时重注册（Docker 后端不读，下次启动清除）。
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

func VolumeName(instanceID string, generation int32, name string) string {
	vol := strings.ToLower(strings.TrimPrefix(instanceID, "ins_"))
	if generation > 0 {
		return "og-" + vol + "-g" + strconv.FormatInt(int64(generation), 10) + "-" + name
	}
	return "og-" + vol + "-" + name
}

// ClusterEgress 时不下发网络策略：OpenSandbox 的 gVisor 运行时拒绝网络策略。
func (d *Driver) createRequest(t sandbox.Target, r provider.EnsureRequest) map[string]any {
	ephemeral := r.Instance.IsEphemeral()
	storageTag := retainedStorage
	if ephemeral {
		storageTag = ephemeralStorage
	}
	volume := func(name, path string) map[string]any {
		return map[string]any{
			"name": name, "mountPath": path,
			"pvc": map[string]any{
				"claimName":                  VolumeName(r.Instance.ID, r.DataGeneration, name),
				"createIfNotExists":          r.AllowCreateData || ephemeral,
				"deleteOnSandboxTermination": ephemeral,
			},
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
		image["auth"] = map[string]any{"username": r.RegistryAuth.Username, "password": r.RegistryAuth.Password}
	}
	req := map[string]any{
		"image":      image,
		"entrypoint": entry,
		"env":        r.Env,
		"resourceLimits": map[string]any{
			"cpu": strconv.FormatInt(r.Resources.CPUMillis, 10) + "m", "memory": strconv.FormatInt(r.Resources.MemoryBytes>>20, 10) + "Mi",
		},
		"metadata": map[string]string{metaInstance: r.Instance.ID, "opengent.tenant": r.Instance.TenantID, metaStorage: storageTag},
		"volumes":  []any{volume("home", "/home/agent"), volume("workspace", "/workspace")},
	}
	if !t.ClusterEgress {
		req["networkPolicy"] = map[string]any{"defaultAction": "deny", "egress": egress}
	}
	return req
}

func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	key := ""
	if r.AttemptID != "" {
		key = t.ID + "\x00" + r.Instance.ID + "\x00" + r.AttemptID
	}
	return d.stopGate.Do(ctx, key, func() error {
		return d.stopOnce(ctx, t, r)
	})
}

// AllowAbsent=false 时未查到沙箱绝不返 nil（防瞬态空列表误报停机）。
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
		// 本次未发 POST /pause，只读等待失败须标 ErrStopNotDispatched 并保留底层错误。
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

// 须等旧计算彻底终止后，新沙箱才能挂载保留卷。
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

// pauseKnown 直接按已定位的沙箱 ID 暂停计算资源并确认状态，禁止经 AllowAbsent 二次列表查询把瞬态缺失误判为已停机。
func (d *Driver) pauseKnown(ctx context.Context, t sandbox.Target, s *sandboxInfo) error {
	switch s.Status.State {
	case "Paused", "Terminated", "Failed":
		return nil
	case "Pausing":
		return d.wait(ctx, t, s.ID, "Paused")
	}
	if err := d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.ID)+"/pause", nil, nil); err != nil {
		if notFound(err) {
			var cur sandboxInfo
			if gerr := d.do(ctx, t, http.MethodGet, "/sandboxes/"+url.PathEscape(s.ID), nil, &cur); notFound(gerr) || (gerr == nil && cur.Status.State == "Terminated") {
				return nil
			}
		}
		return err
	}
	return d.wait(ctx, t, s.ID, "Paused")
}

// 重建仅删计算资源；彻底销毁 durable 实例因无法删卷返 ErrDataCleanupRequired；
// ephemeral 实例（D-144）采用 deleteOnSandboxTermination=true + opengent.storage=ephemeral-v1，
// 删后必须实证核验 Get==NotFound 且 ephemeral-v1 列表为空，未确认则返 ErrDataCleanupRequired。
// KeepData 仅删独立保留卷的计算，旧式非独立卷沙箱原样保留并拒删。
func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	s, err := d.find(ctx, t, r.Instance.ID)
	if err != nil {
		return err
	}
	if r.Instance.IsEphemeral() && !r.Rebuild && !r.KeepData {
		handle := ""
		if s != nil {
			if s.Metadata[metaStorage] != ephemeralStorage {
				return fmt.Errorf("%w: sandbox %s does not carry %s=%s", ErrDataCleanupRequired, s.ID, metaStorage, ephemeralStorage)
			}
			handle = s.ID
			if err := d.deleteCompute(ctx, t, s.ID); err != nil {
				return err
			}
		}
		absent, verr := d.VerifyEphemeralAbsent(ctx, t, r.Instance, handle)
		if verr != nil {
			return fmt.Errorf("%w: %w", ErrDataCleanupRequired, verr)
		}
		if !absent {
			return fmt.Errorf("%w: ephemeral sandbox or volume still present for %s", ErrDataCleanupRequired, r.Instance.ID)
		}
		return nil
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
			// 立即删除（默认零宽限）直接进入 phaseDelete；在返回 ErrDataCleanupRequired 保留卷供 D-068
			// 核验清理前必须直接按已知 ID 暂停运行中的计算资源，避免控制面释放配额后沙箱继续运行。
			if err := d.pauseKnown(ctx, t, s); err != nil {
				return err
			}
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

// VerifyEphemeralAbsent performs D-144 positive proof of absence for ephemeral OpenSandbox
// instances: checks BOTH GET /sandboxes/{providerHandle} == NotFound/Terminated AND that
// listing metadata opengent.storage=ephemeral-v1 returns zero active entries for inst.ID.
func (d *Driver) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	if providerHandle != "" {
		var s sandboxInfo
		err := d.do(ctx, t, http.MethodGet, "/sandboxes/"+url.PathEscape(providerHandle), nil, &s)
		if err == nil && s.Status.State != "Terminated" {
			return false, nil
		}
		if err != nil && !notFound(err) {
			return false, err
		}
	}
	for number := 1; number <= 1000; number++ {
		var page struct {
			Items      []sandboxInfo `json:"items"`
			Pagination struct {
				TotalPages  int  `json:"totalPages"`
				HasNextPage bool `json:"hasNextPage"`
			} `json:"pagination"`
		}
		q := url.Values{"metadata": {metaStorage + "=" + ephemeralStorage}, "pageSize": {"100"}, "page": {strconv.Itoa(number)}}
		if err := d.do(ctx, t, http.MethodGet, "/sandboxes?"+q.Encode(), nil, &page); err != nil {
			return false, err
		}
		for i := range page.Items {
			s := &page.Items[i]
			if s.Status.State == "Terminated" {
				continue
			}
			if s.Metadata[metaInstance] == inst.ID {
				return false, nil
			}
		}
		if !page.Pagination.HasNextPage && page.Pagination.TotalPages <= number {
			return true, nil
		}
	}
	return false, errors.New("opensandbox: ephemeral absence verification exceeded safe pagination limit")
}
