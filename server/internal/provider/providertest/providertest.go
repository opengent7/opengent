// Package providertest 是 Provider 的一致性测试（需求文档 §8.1；archive/plan-m2-k8s-reliability.md 任务 U2）：同一张用例表对每个
// 实现运行，能力不支持的用例显式跳过并给出原因。实现只需提供 Harness：如何拿到 Provider、准备实例规格，以及观察实例
// 与读写实例内文件这些与目标相关的检查。
package providertest

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

// Observation 是 Harness 从目标侧观察到的实例状态。
type Observation struct {
	// Exists 表示实例的计算资源或持久数据仍在目标上。
	Exists bool
	// Running 表示实例正在运行（Runtime Agent 可以接受连接）。
	Running bool
}

// Harness 把一个执行目标接入一致性测试。
type Harness interface {
	// Provider 返回待验证的目标实现。
	Provider() lifecycle.Provider
	// NewInstance 返回一个新实例的创建请求（AttemptID 由测试填写）。
	NewInstance(t *testing.T) provider.EnsureRequest
	// Observe 从目标侧读取实例状态（不经 Provider）。
	Observe(ctx context.Context, inst provider.Instance) (Observation, error)
	// WriteFile 以实例内 agent 用户写入持久数据标记。
	WriteFile(ctx context.Context, inst provider.Instance, path, content string) error
	// ReadFile 以实例内 agent 用户读取持久数据，验证重启后内容完整。
	ReadFile(ctx context.Context, inst provider.Instance, path string) (string, error)
	// PlatformCert 是访问 Runtime Agent 控制端口的平台组件证书。
	PlatformCert() tls.Certificate
	// Timeout 是等待目标收敛的上限（创建可能包括拉取镜像）。
	Timeout() time.Duration
}

// RetainedDeleteHarness verifies an explicit incomplete purge when the upstream
// cannot safely delete persistent storage independently of compute resources.
// Other providers must continue to satisfy complete deletion below.
type RetainedDeleteHarness interface {
	// VerifyRetainedDelete checks that an unsupported purge preserved the data and failed explicitly.
	VerifyRetainedDelete(ctx context.Context, inst provider.Instance, deleteErr error) error
}

// EnvRefresher 由每次启动都需要新引导变量的目标实现（M7-3：休眠为停止的沙箱平台，冷启动后实例证书随 tmpfs 丢失，需要这次
// 启动签发的一次性令牌重新注册；控制器每次 Ensure 都签发新令牌，测试也要如此）。Run 在停止之后的再次 Ensure 前调用它。
type EnvRefresher interface {
	// RefreshEnv 为停止后的实例签发新的引导变量。
	RefreshEnv(t *testing.T, inst provider.Instance) map[string]string
}

// 持久数据的两个位置（需求文档 §8.2）：家目录与 Workspace。
var markers = []string{"/home/agent/.og-conformance", "/workspace/.og-conformance"}

// Run 对 h 运行全部用例。用例按顺序共用一个实例：创建 → 幂等 → 访问 →（实现 EgressHarness 时）出站隔离 →（实现
// PlatformEgressHarness 时）原生出站策略的放行、收紧与红线 → 写入 → 停止 →
// 启动后数据完整 → 快照 / 恢复 → 删除。
func Run(t *testing.T, h Harness) {
	t.Helper()
	p := h.Provider()
	caps := p.Capabilities()
	req := h.NewInstance(t)
	inst := req.Instance
	ctx := context.Background()
	attempt := 0
	nextAttempt := func() string {
		attempt++
		return fmt.Sprintf("op_conformance.%d", attempt)
	}
	deleted := false
	t.Cleanup(func() {
		if !deleted {
			_ = p.Delete(context.Background(), provider.DeleteRequest{AttemptID: nextAttempt(), Instance: inst})
		}
	})

	step := func(name string, fn func(t *testing.T)) {
		if !t.Run(name, fn) {
			t.FailNow()
		}
	}
	step("capabilities are declared", func(t *testing.T) {
		if caps.Access == "" || caps.Persistence == "" || caps.Hibernate == "" || caps.Egress == "" || caps.Isolation == "" {
			t.Fatalf("incomplete capabilities: %+v", caps)
		}
	})
	step("ensure brings the instance up", func(t *testing.T) {
		req.AttemptID = nextAttempt()
		if err := p.Ensure(ctx, req); err != nil {
			t.Fatal(err)
		}
		waitFor(t, h, inst, "running", func(o Observation) bool { return o.Running })
		// Creation permission must not survive into later starts or retries.
		req.AllowCreateData = false
	})
	step("ensure is idempotent", func(t *testing.T) {
		// 同一次尝试重复下发（控制器重试或回报丢失时会发生）不改变结果。
		if err := p.Ensure(ctx, req); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		waitFor(t, h, inst, "still running", func(o Observation) bool { return o.Running })
	})
	step("dial reaches the runtime agent", func(t *testing.T) {
		status := runtimeStatus(t, h, p, inst)
		if status.Version == "" {
			t.Fatalf("runtime agent status without a version: %+v", status)
		}
	})
	if eh, ok := h.(EgressHarness); ok {
		step("egress is isolated", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
			results, err := CheckEgress(ctx, eh, inst, DefaultEgressProbes())
			if err != nil {
				t.Fatal(err)
			}
			// 真实平台验收时已知、待决的发现可只报告不中断（逗号分隔的探测名，例如 E2B 云固件的 MMDS："cloud metadata"），
			// 以便继续检查后面的生命周期；不在 CI 中设置。
			reportOnly := strings.Split(os.Getenv("OPENGENT_TEST_EGRESS_REPORT_ONLY"), ",")
			for _, r := range results {
				if r.Reached && slices.Contains(reportOnly, r.Probe.Name) {
					t.Logf("REPORT ONLY: the instance reached %s (%s %s:%d: %s)", r.Probe.Name, r.Probe.Kind, r.Probe.Host, r.Probe.Port, r.Detail)
				} else if r.Reached {
					t.Errorf("the instance reached %s (%s %s:%d: %s); the platform must block it", r.Probe.Name, r.Probe.Kind, r.Probe.Host, r.Probe.Port, r.Detail)
				} else {
					t.Logf("blocked: %s (%s %s:%d: %s)", r.Probe.Name, r.Probe.Kind, r.Probe.Host, r.Probe.Port, r.Detail)
				}
			}
		})
	}
	if ph, ok := h.(PlatformEgressHarness); ok {
		step("platform egress policy is enforced", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			logs, err := CheckPlatformEgress(ctx, ph, inst, 0)
			for _, l := range logs {
				t.Log(l)
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
	step("write persistent data", func(t *testing.T) {
		for _, path := range markers {
			if err := h.WriteFile(ctx, inst, path, inst.ID); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
		}
	})
	step("stop keeps the instance", func(t *testing.T) {
		if err := p.Stop(ctx, provider.StopRequest{AttemptID: nextAttempt(), Instance: inst, Grace: 5 * time.Second}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, h, inst, "stopped with data kept", func(o Observation) bool { return o.Exists && !o.Running })
	})
	step("start restores home and workspace", func(t *testing.T) {
		req.AttemptID = nextAttempt()
		if r, ok := h.(EnvRefresher); ok {
			req.Env = r.RefreshEnv(t, inst)
		}
		if err := p.Ensure(ctx, req); err != nil {
			t.Fatal(err)
		}
		waitFor(t, h, inst, "running again", func(o Observation) bool { return o.Running })
		for _, path := range markers {
			got, err := h.ReadFile(ctx, inst, path)
			if err != nil || got != inst.ID {
				t.Fatalf("%s after restart = %q, %v; want %q", path, got, err, inst.ID)
			}
		}
	})
	step("snapshot and restore", func(t *testing.T) {
		t.Skip("the Provider interface has no Snapshot / Restore yet (M2 S3 / S4)")
	})
	deleteName := "delete leaves nothing behind"
	retained, retainsData := h.(RetainedDeleteHarness)
	if retainsData {
		deleteName = "unsupported purge fails explicitly and preserves data"
	}
	step(deleteName, func(t *testing.T) {
		err := p.Delete(ctx, provider.DeleteRequest{AttemptID: nextAttempt(), Instance: inst})
		if retainsData {
			if err := retained.VerifyRetainedDelete(ctx, inst, err); err != nil {
				t.Fatal(err)
			}
			deleted = true // The harness owns explicit test-resource cleanup.
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, h, inst, "deleted", func(o Observation) bool { return !o.Exists })
		deleted = true
	})
}

func waitFor(t *testing.T, h Harness, inst provider.Instance, what string, ok func(Observation) bool) {
	t.Helper()
	deadline := time.Now().Add(h.Timeout())
	var last Observation
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		last, lastErr = h.Observe(ctx, inst)
		cancel()
		if lastErr == nil && ok(last) {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for instance %s to be %s: last %+v, %v", inst.ID, what, last, lastErr)
}

// runtimeStatus 经 Provider.Dial 访问 Runtime Agent 的控制端口（mTLS），直到它应答。
func runtimeStatus(t *testing.T, h Harness, p lifecycle.Provider, inst provider.Instance) runtimeagent.StatusResponse {
	t.Helper()
	client := &runtimeagent.Client{Cert: h.PlatformCert(), Dial: func(ctx context.Context) (net.Conn, error) {
		return p.Dial(ctx, inst, runtimeagent.ControlPort)
	}}
	deadline := time.Now().Add(h.Timeout())
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		status, err := client.Status(ctx)
		cancel()
		if err == nil {
			return status
		}
		lastErr = err
		time.Sleep(time.Second)
	}
	t.Fatalf("runtime agent of %s did not answer through Dial: %v", inst.ID, lastErr)
	return runtimeagent.StatusResponse{}
}
