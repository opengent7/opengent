// Package sandbox 是沙箱平台目标的 API 型 Provider（需求文档 §8.8；M2 U5）：控制面调用平台 API 创建、暂停、恢复、删除
// 沙箱，实例经实例主动隧道访问。平台差异只在驱动内处理（opensandbox、e2b 等，按协议而不是按厂商实现）；本包把
// lifecycle 的 Provider 调用路由到目标配置的驱动，异步执行并回报结果。
package sandbox

import (
	"context"
	"fmt"
	"log/slog"
	"net"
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
		CustomImage: true,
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
		return d.Delete(ctx, t, req)
	})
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
