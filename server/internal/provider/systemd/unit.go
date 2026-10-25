// Package systemd 是 SSH 目标（Linux 主机，没有 Docker）上的实例实现（需求文档 §8.5；M4 S2，D-065）：每个实例是一个
// systemd 单元，以 RootDirectory= 运行 Runtime 镜像展平后的只读 rootfs，家目录与工作区经 BindPaths= 挂入，单元内照常
// 运行 og-init 与 Runtime Agent。每个实例使用独立的主机 UID 与只有回环接口的网络命名空间，出站只经 Node Agent 在其中
// 提供的入口。Node Agent 以 root 运行并调用 systemctl。
package systemd

import (
	"bytes"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// 单元内的固定路径（与 Runtime 镜像一致，og-init 依赖它们）。
const (
	unitHome      = "/home/agent"
	unitWorkspace = "/workspace"
	unitEntry     = "/usr/bin/tini"
	unitOGInit    = "/opt/opengent/runtime/og-init"
)

// Identity 是实例的主机身份。实例在自己的网络命名空间中运行（只有回环接口），Runtime Agent、T3 与本地模型端点使用
// 默认端口。
type Identity struct {
	AgentUID, RuntimeUID int
}

// UnitSpec 是渲染单元文件所需的参数。
type UnitSpec struct {
	InstanceID   string
	Rootfs       string
	Home         string
	Workspace    string
	Passwd       string
	Group        string
	Resolv       string
	Hosts        string
	NetNS        string
	EnvFile      string
	CPUMillis    int64
	MemoryBytes  int64
	TasksMax     int64
	StopGraceSec int
	Identity     Identity
	// AgentPackages 是只读挂入的 Agent 制品（PRD §9.7）；挂载点已在 rootfs 中创建。
	AgentPackages []ReadOnlyBind
}

// ReadOnlyBind 是一个只读绑定挂载（主机路径 → 单元内路径）。
type ReadOnlyBind struct {
	Source string
	Target string
}

// 单元在 rootfs 中挂载的目标（BindPaths / BindReadOnlyPaths / TemporaryFileSystem）。展平镜像时预先创建：
// SELinux 主机上 rootfs 标为 bin_t，systemd 不能在其中创建挂载点（单元以 226/NAMESPACE 失败）。
var (
	mountPointFiles = []string{"etc/passwd", "etc/group", "etc/resolv.conf", "etc/hosts"}
	mountPointDirs  = []string{"home/agent", "workspace", "run/opengent", "var/lib/opengent-runtime", "tmp", "var/tmp"}
)

// UnitName 返回实例的单元名（实例 ID 只含字母数字与下划线，单元名中用连字符）。
func UnitName(instanceID string) string {
	return "opengent-instance-" + strings.ToLower(strings.ReplaceAll(instanceID, "_", "-")) + ".service"
}

// RenderUnit 渲染实例的单元文件。单元以 root 运行 og-init（只保留切换身份与修改属主的能力），其余沙箱选项限制对主机
// 内核与文件系统的访问；运行状态与临时目录使用单元私有的 tmpfs。
func RenderUnit(s UnitSpec) string {
	var b strings.Builder
	w := func(k string, v any) { fmt.Fprintf(&b, "%s=%v\n", k, v) }
	b.WriteString("# 由 OpenGent Node Agent 生成，不要手工修改。\n[Unit]\n")
	w("Description", "OpenGent instance "+s.InstanceID)
	w("After", "network-online.target")
	b.WriteString("\n[Service]\n")
	w("Type", "simple")
	w("RootDirectory", s.Rootfs)
	// RootDirectory 只改变进程根目录，不会使多个实例共用的镜像目录只读。
	w("ProtectSystem", "strict")
	w("ReadWritePaths", unitHome+" "+unitWorkspace)
	w("MountAPIVFS", "yes")
	w("PrivateDevices", "yes")
	w("BindPaths", s.Home+":"+unitHome+" "+s.Workspace+":"+unitWorkspace)
	w("BindReadOnlyPaths", s.Passwd+":/etc/passwd "+s.Group+":/etc/group "+s.Resolv+":/etc/resolv.conf "+s.Hosts+":/etc/hosts")
	for _, m := range s.AgentPackages {
		w("BindReadOnlyPaths", m.Source+":"+m.Target)
	}
	// 实例的网络命名空间只有回环接口：出站只能经 Node Agent 在其中提供的入口（DNS、80 / 443 与 CONNECT）。
	w("NetworkNamespacePath", s.NetNS)
	rt := strconv.Itoa(s.Identity.RuntimeUID)
	w("TemporaryFileSystem", "/run/opengent:mode=0755 /var/lib/opengent-runtime:mode=0700,uid="+rt+",gid="+rt+" /tmp:mode=1777 /var/tmp:mode=1777")
	w("EnvironmentFile", s.EnvFile)
	w("ExecStart", unitEntry+" -- "+unitOGInit)
	w("KillMode", "mixed")
	w("TimeoutStopSec", max(s.StopGraceSec, 1)+5)
	w("Restart", "on-failure")
	w("RestartSec", 5)
	if s.CPUMillis > 0 {
		// CPUQuota 以百分比表示（100% 为一个核）。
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

// RenderEnv 渲染单元的环境文件（0600，由 root 读取）：平台下发的环境加上本实例的身份与出站代理。值放在双引号内（可以
// 跨行，例如平台 CA 的 PEM），转义反斜杠、双引号与 $。
func RenderEnv(env map[string]string, id Identity) (string, error) {
	all := make(map[string]string, len(env)+10)
	for k, v := range env {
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
		// systemd 的环境文件：双引号内转义反斜杠与双引号。
		fmt.Fprintf(&b, "%s=\"%s\"\n", k, strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`).Replace(v))
	}
	return b.String(), nil
}

// RewriteAccounts 把 rootfs 中 agent / og-runtime 的 UID 与 GID 改为实例的主机身份：passwd 的第 3 / 4 列
// 分别为 UID / GID，group 的第 3 列为 GID。
func RewriteAccounts(content []byte, group bool, id Identity) []byte {
	ids := map[string]int{"agent": id.AgentUID, "og-runtime": id.RuntimeUID}
	var out bytes.Buffer
	// 账户文件已完整读入内存；直接遍历行，避免大型 group 成员列表触发 Scanner 的长度上限而静默截断。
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
