package handler

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestWithLifecycleTimesSandbox 覆盖实例响应中沙箱目标的提示：sandbox.wake 与 sandbox.upgrade_apply 只对沙箱目标上的实例
// 给出（没有待生效变更时也给出 upgrade_apply，upgrade_pending 省略），forced_restart_at 与 session_deadline /
// planned_restart_at 一起给出；其他实例不带这些字段。
func TestWithLifecycleTimesSandbox(t *testing.T) {
	deadline := time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC)
	planned, forced := deadline.Add(-30*time.Minute), deadline.Add(-5*time.Minute)
	times := map[string]service.InstanceTimes{
		"ins_running": {SessionDeadline: &deadline, PlannedRestart: &planned, ForcedRestart: &forced, SandboxWake: "cold", SandboxUpgradeApply: "on_rebuild"},
		"ins_asleep":  {SandboxWake: "warm", SandboxUpgradeApply: "auto_rebuild"},
		"ins_pending": {
			SandboxWake: "warm", SandboxUpgradeApply: "on_rebuild",
			SandboxUpgrade: &service.SandboxUpgradeView{Apply: "on_rebuild", SandboxRuntimeVersionID: "rtv_old"},
		},
	}
	running := withLifecycleTimes(gen.Instance{Id: "ins_running"}, times)
	if running.Sandbox == nil || running.Sandbox.Wake != gen.Cold || running.ForcedRestartAt == nil || !running.ForcedRestartAt.Equal(forced) ||
		running.SessionDeadline == nil || running.PlannedRestartAt == nil {
		t.Fatalf("running sandbox instance: %+v", running)
	}
	if running.Sandbox.UpgradeApply != gen.SandboxUpgradeApplyOnRebuild {
		t.Fatalf("running sandbox instance upgrade_apply: %+v", running.Sandbox)
	}
	asleep := withLifecycleTimes(gen.Instance{Id: "ins_asleep"}, times)
	if asleep.Sandbox == nil || asleep.Sandbox.Wake != gen.Warm || asleep.ForcedRestartAt != nil ||
		asleep.Sandbox.UpgradeApply != gen.SandboxUpgradeApplyAutoRebuild || asleep.Sandbox.UpgradePending != nil {
		t.Fatalf("hibernated sandbox instance: %+v", asleep)
	}
	raw, err := json.Marshal(asleep.Sandbox)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"upgrade_apply":"auto_rebuild","wake":"warm"}` {
		t.Fatalf("sandbox hints without a pending upgrade: %s", raw)
	}
	pending := withLifecycleTimes(gen.Instance{Id: "ins_pending"}, times)
	if pending.Sandbox == nil || pending.Sandbox.UpgradeApply != gen.SandboxUpgradeApplyOnRebuild || pending.Sandbox.UpgradePending == nil ||
		pending.Sandbox.UpgradePending.Apply != gen.InstanceSandboxUpgradeApplyOnRebuild {
		t.Fatalf("sandbox instance with a pending upgrade: %+v", pending.Sandbox)
	}
	other := withLifecycleTimes(gen.Instance{Id: "ins_docker"}, times)
	raw, err = json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"sandbox"`, `"upgrade_apply"`, `"forced_restart_at"`, `"session_deadline"`} {
		if strings.Contains(string(raw), field) {
			t.Fatalf("a non-sandbox instance must omit %s: %s", field, raw)
		}
	}
}

// TestInstanceDTORebuildWarning 覆盖 t3code#57：实例上保存的重建保护结果出现在实例响应的 rebuild_warning 中（快照字段可选），
// 没有或无法解析时省略。
func TestInstanceDTORebuildWarning(t *testing.T) {
	at := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	snapAt := at.Add(-2 * time.Hour)
	inst := sqlc.AgentInstance{ID: "ins_1", RebuildWarning: domain.MarshalRebuildWarning(domain.InstanceRebuildWarning{
		Code: "rebuild_data_not_protected", Reason: domain.RebuildWarningConfirmationRequired, SnapshotID: "snp_1",
		SnapshotCompletedAt: &snapAt, OperationID: "op_1", OccurredAt: at,
	})}
	b, err := json.Marshal(instanceDTO(inst))
	if err != nil {
		t.Fatal(err)
	}
	want := `"rebuild_warning":{"code":"rebuild_data_not_protected","occurred_at":"2026-10-24T09:00:00Z","operation_id":"op_1",` +
		`"reason":"confirmation_required","snapshot_completed_at":"2026-10-24T07:00:00Z","snapshot_id":"snp_1"}`
	if !strings.Contains(string(b), want) {
		t.Fatalf("instance JSON = %s, want %s", b, want)
	}
	inst.RebuildWarning = domain.MarshalRebuildWarning(domain.InstanceRebuildWarning{
		Code: "rebuild_data_not_protected", Reason: domain.RebuildWarningNoSnapshot, OccurredAt: at,
	})
	if w := instanceDTO(inst).RebuildWarning; w == nil || w.SnapshotId != nil || w.SnapshotCompletedAt != nil || w.OperationId != nil {
		t.Fatalf("no-snapshot warning = %+v", w)
	}
	for _, raw := range []string{"", "null", "{", `{"reason":"no_snapshot"}`} {
		inst.RebuildWarning = []byte(raw)
		if w := instanceDTO(inst).RebuildWarning; w != nil {
			t.Fatalf("rebuild_warning for %q = %+v, want omitted", raw, w)
		}
	}
}
