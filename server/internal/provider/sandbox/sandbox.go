// Package sandbox 是沙箱平台目标的 API 型 Provider（需求文档 §8.8；M2 U5）：控制面调用平台 API 创建、暂停、恢复、删除
// 沙箱，实例经实例主动隧道访问。平台差异只在驱动内处理（opensandbox、e2b 等，按协议而不是按厂商实现）；本包把
// lifecycle 的 Provider 调用路由到目标配置的驱动，异步执行并回报结果。
package sandbox

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
)

// Target 是沙箱目标的连接配置（API Key 只在本次调用中使用）。
type Target struct {
	ID       string
	TenantID string
	Driver   string
	Endpoint string
	APIKey   string
	// SandboxURL 是沙箱流量入口（E2B 协议自托管时的 client-proxy；为空时由驱动按平台约定推导）。
	SandboxURL string
	// ClusterEgress 表示出站的网络层限制由集群执行（管理员配置的 NetworkPolicy），驱动不下发网络策略。
	ClusterEgress bool
}

// 恢复沙箱时补发的引导令牌（M2 U6）。有的平台恢复时重新创建容器（OpenSandbox 的 Kubernetes 后端：暂停把容器提交为镜像
// 后删除 Pod），实例证书与创建时环境变量中的一次性令牌都不可用；驱动把这次启动签发的新令牌写入 og-runtime 的私有目录，
// Runtime Agent 没有证书时优先使用它（runtimeagent.BootstrapTokenFile）。
const (
	TokenEnv  = "OPENGENT_TUNNEL_TOKEN"                              //nolint:gosec // 环境变量名，不是凭据
	TokenFile = "/var/lib/opengent-runtime/identity/bootstrap-token" //nolint:gosec // 文件路径，不是凭据
)

// 实例访问平台三个服务的地址（控制面每次启动注入，service.BootstrapEnv）。
const (
	EnrollEnv     = "OPENGENT_TUNNEL_ENROLL"
	HubEnv        = "OPENGENT_TUNNEL_HUB"
	CredentialEnv = "OPENGENT_CREDENTIAL_ENDPOINT" //nolint:gosec // 环境变量名，不是凭据
)

// PlatformAddrs 返回创建沙箱时放行的平台地址（host:port）：本次启动注入实例的注册服务、Tunnel Hub 与凭据代换地址。地址按
// 目标的平台入口选择（直连或公网中继，D-080），出站放行与实例实际拨号的地址因此总是一致。环境中没有这些地址时（测试）
// 用 fallback。
func PlatformAddrs(env map[string]string, fallback []string) []string {
	var out []string
	for _, k := range []string{EnrollEnv, HubEnv, CredentialEnv} {
		if a := env[k]; a != "" && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return fallback
	}
	return out
}

// Driver 是一种沙箱平台协议的实现。Ensure 创建或恢复沙箱直到平台确认运行（幂等：同一实例已有沙箱时恢复或保持）；Stop
// 暂停（保留数据）；Delete 删除沙箱与数据。方法同步执行到平台给出结果。
type Driver interface {
	Capabilities() provider.Capabilities
	Check(ctx context.Context, endpoint, apiKey string) provider.SandboxCheck
	Ensure(ctx context.Context, t Target, r provider.EnsureRequest) error
	Stop(ctx context.Context, t Target, r provider.StopRequest) error
	Delete(ctx context.Context, t Target, r provider.DeleteRequest) error
}

// Template 是目标上由 Runtime 镜像构建的模板（需要模板的平台，如 E2B：CPU 与内存由模板决定，按"镜像 × 规格"命名）。
type Template struct {
	Name     string
	Image    string
	CPUCount int64
	MemoryMB int64
	// Status 取 building / ready / failed。
	Status string
	Error  string
}

// TemplateRecorder 记录目标上模板的构建状态（展示用；模板是否可用以平台为准）。
type TemplateRecorder interface {
	RecordSandboxTemplate(ctx context.Context, t Target, tpl Template) error
}

// TemplatePreparer 由需要模板的驱动实现：接入目标或默认 Runtime 版本变更后预先构建，首次启动不必等待构建。
type TemplatePreparer interface {
	Prepare(ctx context.Context, t Target, image string, res provider.Resources) error
}

// Renewer 由单次运行时长有上限的平台实现（E2B）：控制面在到期前定期续期运行中的沙箱。
type Renewer interface {
	Renew(ctx context.Context, t Target, inst provider.Instance) error
}

// DataKeeper 由持久卷独立于计算资源保留的驱动实现（OpenSandbox）：Delete 带 KeepData 时只删除计算资源、保留卷
// （做不到时返回 provider.ErrDataNotProtected 且不做任何改动），Ensure 按 DataGeneration 选择卷。
type DataKeeper interface {
	KeepsData() bool
}

// Router 把 lifecycle 的 Provider 调用路由到目标的驱动。
type Router struct {
	Drivers map[string]Driver
	// Lookup 读取目标的驱动、Endpoint 与解密后的 API Key。
	Lookup func(ctx context.Context, tenantID, targetID string) (Target, error)
	// Report 回报一次指令的结果（lifecycle.Controller.RecordProviderResult）。
	Report func(ctx context.Context, attemptID string, err error) error
	// Dialer 经实例主动隧道打开到实例端口的连接。
	Dialer interface {
		Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error)
	}
	// Timeout 是一次平台调用的上限，默认 10 分钟（首次拉取 Runtime 镜像较慢）。
	Timeout time.Duration
	Logger  *slog.Logger
}

// Capabilities 是沙箱目标的共同能力：没有节点、经实例主动隧道访问与出站、隔离由平台提供。驱动的差异（暂停或停止）在
// 驱动内处理，控制器不依赖它们。
func (r *Router) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, UserIsolation: true, Nodes: false,
		// 私有仓库拉取在 CI7 核对各平台后再开放（plan-custom-images 第十节）。
		CustomImage: false,
	}
}

// Ensure 实现 lifecycle.Provider：异步创建或恢复沙箱，完成后回报结果。
func (r *Router) Ensure(ctx context.Context, req provider.EnsureRequest) error {
	return r.dispatch(ctx, req.Instance, req.AttemptID, "ensure", func(ctx context.Context, d Driver, t Target) error {
		return d.Ensure(ctx, t, req)
	})
}

// Stop 实现 lifecycle.Provider：异步暂停沙箱。
func (r *Router) Stop(ctx context.Context, req provider.StopRequest) error {
	return r.dispatch(ctx, req.Instance, req.AttemptID, "stop", func(ctx context.Context, d Driver, t Target) error {
		return d.Stop(ctx, t, req)
	})
}

// Delete 实现 lifecycle.Provider：异步删除沙箱。
func (r *Router) Delete(ctx context.Context, req provider.DeleteRequest) error {
	return r.dispatch(ctx, req.Instance, req.AttemptID, "delete", func(ctx context.Context, d Driver, t Target) error {
		if k, ok := d.(DataKeeper); req.KeepData && (!ok || !k.KeepsData()) {
			return provider.ErrDataNotProtected
		}
		return d.Delete(ctx, t, req)
	})
}

// Renew 为运行中的实例续期（驱动不需要续期时什么也不做）。同步执行。
func (r *Router) Renew(ctx context.Context, inst provider.Instance) error {
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	rn, ok := r.Drivers[t.Driver].(Renewer)
	if !ok {
		return nil
	}
	return rn.Renew(ctx, t, inst)
}

// KeepsData 报告实例所在目标的驱动能否在删除计算资源时保留持久卷（sandbox.DataKeeper）。读取目标失败时为 false。
func (r *Router) KeepsData(ctx context.Context, inst provider.Instance) bool {
	if inst.TargetID == "" {
		return false
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		r.Logger.WarnContext(ctx, "load sandbox target", "target_id", inst.TargetID, "error", err)
		return false
	}
	k, ok := r.Drivers[t.Driver].(DataKeeper)
	return ok && k.KeepsData()
}

// Dial 实现 lifecycle.Provider：经实例主动隧道。
func (r *Router) Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error) {
	return r.Dialer.Dial(ctx, inst, port)
}

// dispatch 读取目标配置后在后台执行驱动调用。读取失败时同步返回错误（控制器按下发失败重试）。
func (r *Router) dispatch(ctx context.Context, inst provider.Instance, attemptID, action string, call func(context.Context, Driver, Target) error) error {
	if inst.TargetID == "" {
		return fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	d, ok := r.Drivers[t.Driver]
	if !ok {
		return fmt.Errorf("sandbox driver %s is not available", t.Driver)
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	go func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		err := call(cctx, d, t)
		if err != nil {
			r.Logger.WarnContext(cctx, "sandbox platform call failed", "action", action, "instance_id", inst.ID, "target_id", t.ID, "driver", t.Driver, "error", err)
		}
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer rcancel()
		if rerr := r.Report(rctx, attemptID, err); rerr != nil {
			r.Logger.WarnContext(rctx, "record sandbox result", "attempt_id", attemptID, "error", rerr)
		}
	}()
	return nil
}
