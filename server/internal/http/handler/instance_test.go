package handler

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// TestWithLifecycleTimesSandbox 覆盖实例响应中沙箱目标的提示：sandbox.wake 只对沙箱目标上的实例给出，forced_restart_at 与
// session_deadline / planned_restart_at 一起给出；其他实例不带这些字段。
func TestWithLifecycleTimesSandbox(t *testing.T) {
	deadline := time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC)
	planned, forced := deadline.Add(-30*time.Minute), deadline.Add(-5*time.Minute)
	times := map[string]service.InstanceTimes{
		"ins_running": {SessionDeadline: &deadline, PlannedRestart: &planned, ForcedRestart: &forced, SandboxWake: "cold"},
		"ins_asleep":  {SandboxWake: "warm"},
	}
	running := withLifecycleTimes(gen.Instance{Id: "ins_running"}, times)
	if running.Sandbox == nil || running.Sandbox.Wake != gen.Cold || running.ForcedRestartAt == nil || !running.ForcedRestartAt.Equal(forced) ||
		running.SessionDeadline == nil || running.PlannedRestartAt == nil {
		t.Fatalf("running sandbox instance: %+v", running)
	}
	if asleep := withLifecycleTimes(gen.Instance{Id: "ins_asleep"}, times); asleep.Sandbox == nil || asleep.Sandbox.Wake != gen.Warm || asleep.ForcedRestartAt != nil {
		t.Fatalf("hibernated sandbox instance: %+v", asleep)
	}
	other := withLifecycleTimes(gen.Instance{Id: "ins_docker"}, times)
	raw, err := json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"sandbox"`, `"forced_restart_at"`, `"session_deadline"`} {
		if strings.Contains(string(raw), field) {
			t.Fatalf("a non-sandbox instance must omit %s: %s", field, raw)
		}
	}
}
