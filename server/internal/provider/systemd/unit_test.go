package systemd

import (
	"strings"
	"testing"
)

func TestRenderUnit(t *testing.T) {
	id := Identity{AgentUID: 200010, RuntimeUID: 200011}
	u := RenderUnit(UnitSpec{
		InstanceID: "ins_01ABC", Rootfs: "/var/lib/opengent/runtimes/sha256-x/rootfs",
		Home: "/var/lib/opengent/instances/ins_01ABC/home", Workspace: "/var/lib/opengent/instances/ins_01ABC/workspace",
		Passwd: "/p", Group: "/g", Resolv: "/r", Hosts: "/h", NetNS: "/run/netns/og-1", EnvFile: "/e",
		BootstrapEnvFile: "/run/opengent-node/instances/ins_01ABC/bootstrap.env",
		CPUMillis:        2000, MemoryBytes: 4 << 30, TasksMax: 4096, StopGraceSec: 10, Identity: id,
	})
	for _, want := range []string{
		"RootDirectory=/var/lib/opengent/runtimes/sha256-x/rootfs",
		"ProtectSystem=strict\n", "ReadWritePaths=/home/agent /workspace\n",
		"TemporaryFileSystem=/run/opengent:mode=0755 /tmp:mode=1777 /var/tmp:mode=1777\n",
		"TemporaryFileSystem=/var/lib/opengent-runtime:mode=0700,uid=200011,gid=200011,nosuid,nodev,noexec,size=16m\n",
		"TemporaryFileSystem=/run/opengent/secrets:mode=0700,uid=200010,gid=200010,nosuid,nodev,noexec,size=16m\n",
		"TemporaryFileSystem=/run/opengent/t3-ephemeral:mode=0700,uid=200010,gid=200010,nosuid,nodev,noexec,size=16m\n",
		"EnvironmentFile=/e\n",
		"EnvironmentFile=-/run/opengent-node/instances/ins_01ABC/bootstrap.env\n",
		"BindPaths=/var/lib/opengent/instances/ins_01ABC/home:/home/agent /var/lib/opengent/instances/ins_01ABC/workspace:/workspace",
		"BindReadOnlyPaths=/p:/etc/passwd /g:/etc/group /r:/etc/resolv.conf /h:/etc/hosts", "NetworkNamespacePath=/run/netns/og-1",
		"ExecStart=/usr/bin/tini -- /opt/opengent/runtime/og-init",
		"CPUQuota=200%", "MemoryMax=4294967296", "TasksMax=4096", "NoNewPrivileges=yes", "TimeoutStopSec=15",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("unit lacks %q:\n%s", want, u)
		}
	}
	if UnitName("ins_01ABC") != "opengent-instance-ins-01abc.service" {
		t.Fatal(UnitName("ins_01ABC"))
	}
}

func TestRenderEnv(t *testing.T) {
	id := Identity{AgentUID: 200010, RuntimeUID: 200011}
	env, err := RenderEnv(map[string]string{"OPENGENT_TUNNEL_TOKEN": `a"b$c\d`, "OPENGENT_INSTANCE_ID": "ins_1"}, id)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(env, "OPENGENT_TUNNEL_TOKEN=") || !strings.Contains(env, `OPENGENT_TUNNEL_TOKEN_DELIVERY="file"`) {
		t.Fatalf("persistent env must strip OPENGENT_TUNNEL_TOKEN:\n%s", env)
	}
	for _, want := range []string{
		`OPENGENT_INSTANCE_ID="ins_1"`, `OPENGENT_EGRESS_PROXY="http://127.0.0.1:3128"`,
		`OPENGENT_AGENT_UID="200010"`, `OPENGENT_RUNTIME_GID="200011"`,
	} {
		if !strings.Contains(env, want) {
			t.Errorf("env lacks %s:\n%s", want, env)
		}
	}
	bs, err := RenderBootstrapEnv(`a"b$c\d`)
	if err != nil {
		t.Fatal(err)
	}
	if bs != "OPENGENT_TUNNEL_TOKEN=\"a\\\"b\\$c\\\\d\"\n" {
		t.Fatalf("bootstrap env = %q", bs)
	}
	pem, err := RenderEnv(map[string]string{"OPENGENT_PLATFORM_CA": "-----BEGIN-----\nabc\n-----END-----\n"}, id)
	if err != nil || !strings.Contains(pem, "OPENGENT_PLATFORM_CA=\"-----BEGIN-----\nabc\n-----END-----\n\"") {
		t.Fatalf("multi-line value: %v\n%s", err, pem)
	}
	if _, err := RenderEnv(map[string]string{"BAD KEY": "x"}, id); err == nil {
		t.Fatal("invalid keys must be rejected")
	}
}

func TestRewriteAccounts(t *testing.T) {
	id := Identity{AgentUID: 200010, RuntimeUID: 200011}
	passwd := "root:x:0:0:root:/root:/bin/bash\nagent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n" //nolint:gosec // 账户文件样例，不是凭据
	got := string(RewriteAccounts([]byte(passwd), false, id))
	if !strings.Contains(got, "agent:x:200010:200010::/home/agent") || !strings.Contains(got, "og-runtime:x:200011:200011:") || !strings.HasPrefix(got, "root:x:0:0") {
		t.Fatal(got)
	}
	group := "root:x:0:\nagent:x:10001:\nog-runtime:x:10002:\n"
	if g := string(RewriteAccounts([]byte(group), true, id)); !strings.Contains(g, "agent:x:200010:") || !strings.Contains(g, "og-runtime:x:200011:") {
		t.Fatal(g)
	}
}

func TestRewriteAccountsPreservesLongGroupLines(t *testing.T) {
	members := strings.Repeat("member,", 10000) + "last"
	input := "large:x:123:" + members + "\r\nagent:x:10001:\r\nog-runtime:x:10002:"
	want := "large:x:123:" + members + "\nagent:x:200010:\nog-runtime:x:200011:\n"
	got := string(RewriteAccounts([]byte(input), true, Identity{AgentUID: 200010, RuntimeUID: 200011}))
	if got != want {
		t.Fatalf("long group line or following account records were lost: got %d bytes, want %d", len(got), len(want))
	}
}
