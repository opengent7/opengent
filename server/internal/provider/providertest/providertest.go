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
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

type Observation struct {
	Exists  bool
	Running bool
}

type Harness interface {
	Provider() lifecycle.Provider
	NewInstance(t *testing.T) provider.EnsureRequest
	Observe(ctx context.Context, inst provider.Instance) (Observation, error)
	WriteFile(ctx context.Context, inst provider.Instance, path, content string) error
	ReadFile(ctx context.Context, inst provider.Instance, path string) (string, error)
	PlatformCert() tls.Certificate
	Timeout() time.Duration
}

type RetainedDeleteHarness interface {
	VerifyRetainedDelete(ctx context.Context, inst provider.Instance, deleteErr error) error
}

type EnvRefresher interface {
	RefreshEnv(t *testing.T, inst provider.Instance) map[string]string
}

type SandboxDriverHarness interface {
	SandboxDriver() (name string, d sandbox.Driver, target sandbox.Target)
}

var markers = []string{"/home/agent/.og-conformance", "/workspace/.og-conformance"}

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
		if len(caps.EgressProfiles) == 0 {
			t.Fatalf("capabilities must declare at least one egress profile: %+v", caps)
		}
	})
	if sh, ok := h.(SandboxDriverHarness); ok {
		step("sandbox driver contract", func(t *testing.T) {
			name, drv, tgt := sh.SandboxDriver()
			CheckSandboxDriverContract(t, name, drv, tgt)
		})
	}
	step("ensure brings the instance up", func(t *testing.T) {
		req.AttemptID = nextAttempt()
		if err := p.Ensure(ctx, req); err != nil {
			t.Fatal(err)
		}
		waitFor(t, h, inst, "running", func(o Observation) bool { return o.Running })
		if insp, ok := p.(lifecycle.StopStateInspector); ok {
			stopped, known, err := insp.IsStopped(ctx, inst)
			if err != nil || !known || stopped {
				t.Fatalf("IsStopped while running = (stopped=%v, known=%v, err=%v), want (false, true, nil)", stopped, known, err)
			}
		}
		req.AllowCreateData = false
	})
	step("ensure is idempotent", func(t *testing.T) {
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
		if insp, ok := p.(lifecycle.StopStateInspector); ok {
			stopped, known, err := insp.IsStopped(ctx, inst)
			if err != nil || !known || !stopped {
				t.Fatalf("IsStopped after stop = (stopped=%v, known=%v, err=%v), want (true, true, nil)", stopped, known, err)
			}
		}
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
			deleted = true
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, h, inst, "deleted", func(o Observation) bool { return !o.Exists })
		deleted = true
	})
	if caps.Ephemeral {
		step("ephemeral capabilities contract", func(t *testing.T) {
			if !slices.Contains(caps.EgressProfiles, "default") {
				t.Fatalf("ephemeral provider must declare default egress profile: %+v", caps.EgressProfiles)
			}
		})
	}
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
