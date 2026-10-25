package docker

import (
	"strings"
	"testing"

	"github.com/moby/moby/api/types/mount"
)

func TestAgentPackageMounts(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	spec := Spec{AgentPackages: []AgentPackageMount{
		{Agent: "claude-code", Version: "2.1.300", SHA256: sha},
		{Agent: "../x", Version: "1", SHA256: sha},
		{Agent: "codex", Version: "0.1.0", SHA256: "short"},
	}}
	p := &Provider{opts: Options{AgentPackageDir: "/var/lib/opengent-node/agent-packages"}}
	ms := p.agentPackageMounts(spec)
	if len(ms) != 1 || ms[0].Type != mount.TypeBind || ms[0].Source != "/var/lib/opengent-node/agent-packages/"+sha ||
		ms[0].Target != "/opt/opengent/agents/claude-code/2.1.300" || !ms[0].ReadOnly {
		t.Fatalf("bind mounts: %+v", ms)
	}
	p.opts.AgentPackageVolume = "agent-packages"
	ms = p.agentPackageMounts(spec)
	if len(ms) != 1 || ms[0].Type != mount.TypeVolume || ms[0].Source != "agent-packages" || ms[0].VolumeOptions.Subpath != sha || !ms[0].ReadOnly {
		t.Fatalf("volume mounts: %+v", ms)
	}
	if got := agentPackagesLabel(spec); got != sha {
		t.Fatalf("label: %q", got)
	}
	if ms := (&Provider{}).agentPackageMounts(spec); ms != nil {
		t.Fatalf("mounts without a cache: %+v", ms)
	}
	// 没有制品的规格摘要与加入该字段之前相同（升级 Node Agent 不重建已有容器）。
	if h := specHash(Spec{InstanceID: "ins_1", Image: "img"}); h != specHash(Spec{InstanceID: "ins_1", Image: "img", AgentPackages: nil}) {
		t.Fatal("hash changed")
	}
	if specHash(Spec{InstanceID: "ins_1"}) == specHash(Spec{InstanceID: "ins_1", AgentPackages: spec.AgentPackages[:1]}) {
		t.Fatal("packages do not change the spec hash")
	}
}
