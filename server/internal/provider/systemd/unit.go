package systemd

import (
	"bytes"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

const (
	unitHome       = "/home/agent"
	unitWorkspace  = "/workspace"
	unitEntry      = "/usr/bin/tini"
	unitOGInit     = "/opt/opengent/runtime/og-init"
	envTunnelToken = "OPENGENT_TUNNEL_TOKEN" //nolint:gosec // env var name
)

type Identity struct {
	AgentUID, RuntimeUID int
}

type UnitSpec struct {
	InstanceID       string
	Rootfs           string
	Home             string
	Workspace        string
	Passwd           string
	Group            string
	Resolv           string
	Hosts            string
	NetNS            string
	EnvFile          string
	BootstrapEnvFile string
	CPUMillis        int64
	MemoryBytes      int64
	TasksMax         int64
	StopGraceSec     int
	Identity         Identity
	AgentPackages    []ReadOnlyBind
}

type ReadOnlyBind struct {
	Source string
	Target string
}

// external: Under SELinux bin_t, systemd fails with 226/NAMESPACE if mount points are not pre-created in rootfs.
var (
	mountPointFiles = []string{"etc/passwd", "etc/group", "etc/resolv.conf", "etc/hosts"}
	mountPointDirs  = []string{
		"home/agent", "workspace",
		"run/opengent", "run/opengent/secrets", "run/opengent/t3-ephemeral",
		"var/lib/opengent-runtime", "tmp", "var/tmp",
	}
)

func UnitName(instanceID string) string {
	return "opengent-instance-" + strings.ToLower(strings.ReplaceAll(instanceID, "_", "-")) + ".service"
}

func RenderUnit(s UnitSpec) string {
	var b strings.Builder
	w := func(k string, v any) { fmt.Fprintf(&b, "%s=%v\n", k, v) }
	b.WriteString("# 由 OpenGent Node Agent 生成，不要手工修改。\n[Unit]\n")
	w("Description", "OpenGent instance "+s.InstanceID)
	w("After", "network-online.target")
	b.WriteString("\n[Service]\n")
	w("Type", "simple")
	w("RootDirectory", s.Rootfs)
	w("ProtectSystem", "strict")
	w("ReadWritePaths", unitHome+" "+unitWorkspace)
	w("MountAPIVFS", "yes")
	w("PrivateDevices", "yes")
	w("BindPaths", s.Home+":"+unitHome+" "+s.Workspace+":"+unitWorkspace)
	w("BindReadOnlyPaths", s.Passwd+":/etc/passwd "+s.Group+":/etc/group "+s.Resolv+":/etc/resolv.conf "+s.Hosts+":/etc/hosts")
	for _, m := range s.AgentPackages {
		w("BindReadOnlyPaths", m.Source+":"+m.Target)
	}
	w("NetworkNamespacePath", s.NetNS)
	ag := strconv.Itoa(s.Identity.AgentUID)
	rt := strconv.Itoa(s.Identity.RuntimeUID)
	w("TemporaryFileSystem", "/run/opengent:mode=0755 /tmp:mode=1777 /var/tmp:mode=1777")
	w("TemporaryFileSystem", "/var/lib/opengent-runtime:mode=0700,uid="+rt+",gid="+rt+",nosuid,nodev,noexec,size=16m")
	w("TemporaryFileSystem", "/run/opengent/secrets:mode=0700,uid="+ag+",gid="+ag+",nosuid,nodev,noexec,size=16m")
	w("TemporaryFileSystem", "/run/opengent/t3-ephemeral:mode=0700,uid="+ag+",gid="+ag+",nosuid,nodev,noexec,size=16m")
	w("EnvironmentFile", s.EnvFile)
	if s.BootstrapEnvFile != "" {
		w("EnvironmentFile", "-"+s.BootstrapEnvFile)
	}
	w("ExecStart", unitEntry+" -- "+unitOGInit)
	w("KillMode", "mixed")
	w("TimeoutStopSec", max(s.StopGraceSec, 1)+5)
	w("Restart", "on-failure")
	w("RestartSec", 5)
	if s.CPUMillis > 0 {
		w("CPUQuota", strconv.FormatInt(max(s.CPUMillis/10, 1), 10)+"%")
	}
	if s.MemoryBytes > 0 {
		w("MemoryMax", s.MemoryBytes)
		w("MemorySwapMax", 0)
	}
	w("TasksMax", max(s.TasksMax, 64))
	w("NoNewPrivileges", "yes")
	w("CapabilityBoundingSet", "CAP_SETUID CAP_SETGID CAP_CHOWN CAP_KILL CAP_DAC_OVERRIDE CAP_FOWNER")
	w("AmbientCapabilities", "")
	for _, k := range []string{
		"ProtectKernelTunables", "ProtectKernelModules", "ProtectKernelLogs", "ProtectControlGroups", "ProtectClock",
		"ProtectHostname", "RestrictSUIDSGID", "LockPersonality", "RestrictRealtime", "RestrictNamespaces",
	} {
		w(k, "yes")
	}
	w("SystemCallArchitectures", "native")
	b.WriteString("\n[Install]\nWantedBy=multi-user.target\n")
	return b.String()
}

func RenderEnv(env map[string]string, id Identity) (string, error) {
	all := make(map[string]string, len(env)+10)
	for k, v := range env {
		if k == envTunnelToken {
			continue
		}
		all[k] = v
	}
	for k, v := range map[string]string{
		"OPENGENT_AGENT_UID":    strconv.Itoa(id.AgentUID),
		"OPENGENT_AGENT_GID":    strconv.Itoa(id.AgentUID),
		"OPENGENT_RUNTIME_UID":  strconv.Itoa(id.RuntimeUID),
		"OPENGENT_RUNTIME_GID":  strconv.Itoa(id.RuntimeUID),
		"OPENGENT_EGRESS_PROXY": "http://" + entryConnect.String(),
	} {
		all[k] = v
	}
	all["OPENGENT_TUNNEL_TOKEN_DELIVERY"] = "file"
	return formatEnvLines(all)
}

func RenderBootstrapEnv(token string) (string, error) {
	if token == "" {
		return "", nil
	}
	return formatEnvLines(map[string]string{envTunnelToken: token})
}

func formatEnvLines(all map[string]string) (string, error) {
	keys := make([]string, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		v := all[k]
		if strings.ContainsAny(k, "=\n\r \t\"") || k == "" || strings.ContainsRune(v, 0) {
			return "", fmt.Errorf("environment variable %q cannot be written to a unit environment file", k)
		}
		fmt.Fprintf(&b, "%s=\"%s\"\n", k, strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`).Replace(v))
	}
	return b.String(), nil
}

func RewriteAccounts(content []byte, group bool, id Identity) []byte {
	ids := map[string]int{"agent": id.AgentUID, "og-runtime": id.RuntimeUID}
	var out bytes.Buffer
	for raw := range bytes.Lines(content) {
		line := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
		f := strings.Split(line, ":")
		if v, ok := ids[f[0]]; ok && len(f) >= 3 {
			f[2] = strconv.Itoa(v)
			if !group && len(f) >= 4 {
				f[3] = strconv.Itoa(v)
			}
			line = strings.Join(f, ":")
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.Bytes()
}
