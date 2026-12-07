package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// NodeEntrypoint 是 Node Agent 入口的环境配置；同名命令行参数仍具有更高优先级。
type NodeEntrypoint struct {
	// LogLevel 取 debug / info / warn / error。
	LogLevel   string
	StateDir   string
	SubnetPool string
	// Egress 是实例出站方式：proxy（默认，经节点出站代理）或 open（直接出站，只用于本地开发，需同时设置 OPENGENT_NODE_DEV=1）。
	Egress string
	// EgressImage 是 Node Agent 创建的出站代理容器的镜像。
	EgressImage string
	// EgressDir 是写入出站策略文件的目录（出站代理容器挂载同一目录读取）。
	EgressDir string
	// EgressVolume 是挂载在 EgressDir 并与出站代理共用的 Docker 卷（Node Agent 运行在容器中时设置）。
	EgressVolume string
	// HostFirewall 是 proxy 模式下实例网络在宿主机上的默认拒绝：nftables（默认）或 off（见 arch-egress.md）。
	HostFirewall string
	// Development 为真时才允许 Egress=open（只用于本地开发）。
	Development bool
	// Mode 是实例实现：docker（默认）或 ssh（没有 Docker 的主机：systemd 单元，D-065）。
	Mode string
	// DataDir 是 ssh 模式下 rootfs 与实例数据的目录。
	DataDir string
	// InsecureRegistries 是 ssh 模式下经明文 HTTP 拉取镜像的仓库（逗号分隔；回环与私有地址总是明文）。
	InsecureRegistries string
	// BuildKitImage 是构建机运行自定义镜像构建的 rootless BuildKit 镜像（CI3）；为空时使用内置的 digest 固定版本。
	BuildKitImage string
	// TrivyImage 是构建机扫描自定义镜像的 Trivy 镜像（CI4）；为空时使用内置的 digest 固定版本。
	TrivyImage string
	// Scope 是 Docker 模式下本节点资源的作用域标签（opengent.scope，例如 Compose 项目名）：同一主机上先后运行的不同部署
	// 互不接管对方的实例网络与出站代理。为空（默认）时与未设置之前相同。
	Scope string
	// AgentPackageDir 是 Docker 模式下 Agent 制品的节点缓存目录（PRD §9.7），为空时为 <state-dir>/agent-packages；
	// AgentPackageVolume 非空时实例改为从该 Docker 卷按子路径挂载（Node Agent 运行在容器中、缓存目录是同一个卷的挂载点）。
	AgentPackageDir    string
	AgentPackageVolume string
	// AgentPackageConnectTimeout 是下载制品时建立连接（含 TLS 握手）的上限，AgentPackageHeaderTimeout 是发出请求后等待响应头
	// 的上限（待确认第 272 项）：对象存储丢包时不必等 TCP 连接超时（Linux 约 127 秒）才退回镜像 CLI。一次启动等待下载的总上限
	// 仍是 3 分钟。
	AgentPackageConnectTimeout time.Duration
	AgentPackageHeaderTimeout  time.Duration
	// AgentPackageReverify 为真时每次复用节点缓存中的制品前按下载时记录的目录摘要重新校验（待确认第 266 项，默认关）；不一致时
	// 重新下载。
	AgentPackageReverify bool
}

// Agent 制品下载的默认连接与响应头超时（第 272 项）。
const (
	// DefaultAgentPackageConnectTimeout 限制制品下载建立连接与 TLS 握手的默认等待时间。
	DefaultAgentPackageConnectTimeout = 10 * time.Second
	// DefaultAgentPackageHeaderTimeout 限制制品下载等待响应头的默认时间。
	DefaultAgentPackageHeaderTimeout = 30 * time.Second
)

// LoadNodeEnv 读取 Node Agent 环境配置。defaultEgressImage 随构建版本变化，由入口传入。
func LoadNodeEnv(defaultEgressImage string) (NodeEntrypoint, error) {
	connect, err := envDuration("OPENGENT_NODE_AGENT_PACKAGE_CONNECT_TIMEOUT", DefaultAgentPackageConnectTimeout)
	if err != nil {
		return NodeEntrypoint{}, err
	}
	header, err := envDuration("OPENGENT_NODE_AGENT_PACKAGE_HEADER_TIMEOUT", DefaultAgentPackageHeaderTimeout)
	if err != nil {
		return NodeEntrypoint{}, err
	}
	return NodeEntrypoint{
		LogLevel:     envValue("OPENGENT_NODE_LOG_LEVEL", "info"),
		StateDir:     "/var/lib/opengent-node",
		Egress:       envValue("OPENGENT_NODE_EGRESS", "proxy"),
		EgressImage:  envValue("OPENGENT_NODE_EGRESS_IMAGE", defaultEgressImage),
		EgressDir:    envValue("OPENGENT_NODE_EGRESS_DIR", "/var/lib/opengent-egress"),
		EgressVolume: envValue("OPENGENT_NODE_EGRESS_VOLUME", ""),
		HostFirewall: envValue("OPENGENT_NODE_HOST_FIREWALL", "nftables"),
		Development:  envValue("OPENGENT_NODE_DEV", "0") == "1",
		Mode:         envValue("OPENGENT_NODE_MODE", "docker"),
		DataDir:      envValue("OPENGENT_NODE_DATA_DIR", "/var/lib/opengent"),

		InsecureRegistries: envValue("OPENGENT_NODE_INSECURE_REGISTRIES", ""),
		BuildKitImage:      envValue("OPENGENT_NODE_BUILDKIT_IMAGE", ""),
		TrivyImage:         envValue("OPENGENT_NODE_TRIVY_IMAGE", ""),
		Scope:              envValue("OPENGENT_NODE_SCOPE", ""),
		AgentPackageDir:    envValue("OPENGENT_NODE_AGENT_PACKAGE_DIR", ""),
		AgentPackageVolume: envValue("OPENGENT_NODE_AGENT_PACKAGE_VOLUME", ""),

		AgentPackageConnectTimeout: connect,
		AgentPackageHeaderTimeout:  header,
		AgentPackageReverify:       envValue("OPENGENT_NODE_AGENT_PACKAGE_REVERIFY", "0") == "1",
	}, nil
}

// OperatorEntrypoint 是 K8s / K3s Operator 的环境配置（M2 K2），由 Helm Chart 注入；同名命令行参数优先。
type OperatorEntrypoint struct {
	// LogLevel 取 debug / info / warn / error。
	LogLevel string
	// Namespace 是 Operator 所在的命名空间：身份 Secret 与选主 Lease 放在这里。
	Namespace string
	// IdentitySecret 保存注册后的节点身份、证书与私钥。
	IdentitySecret string
	// EnrollAddr / HubAddr 是首次注册时注册服务与 Tunnel Hub 的 host:port（与 Node Agent 的安装命令相同）；身份 Secret
	// 已存在时不再使用 EnrollAddr。
	EnrollAddr string
	HubAddr    string
	// ServerName 是注册服务与 Hub 证书中的主机名（平台的 tunnel.server_name）。
	ServerName string
	// CAFingerprint 是平台 CA 证书 DER 的 SHA-256，首次注册时据此校验注册服务。
	CAFingerprint string
	// TokenFile 是一次性注册令牌所在的文件（Helm Chart 从 Secret 挂载）；注册成功后不再读取。
	TokenFile string
	// ClusterName 作为节点的主机名上报。
	ClusterName string
	// LeaderElection 为真（默认）时多副本经 Lease 选主，只有主副本连接平台并调和。
	LeaderElection bool
	// HealthAddr / MetricsAddr 是健康检查与 Prometheus 指标的监听地址。
	HealthAddr  string
	MetricsAddr string
	// TunnelOnly 让 Operator 作为模式 B 的集群内隧道组件运行（需求文档 §8.3.1；M2 B2）：写入期望状态、回报结果、连到实例
	// Pod、维护出站策略，但不调和 AgentInstance（调和在平台控制面进行）。
	TunnelOnly bool
	// Image 是 Operator 自身的镜像：K8s 构建机的构建 Pod 用它运行受信的 prepare / publish 步骤（自定义镜像 CI7a）。为空时
	// 本集群不能执行构建。Helm Chart 与模式 B 的组件部署注入。
	Image string
	// BuildKitImage 覆盖构建使用的 rootless BuildKit 镜像（内网同步副本，必须以 digest 固定）；为空时使用内置默认值。
	BuildKitImage string
	// TrivyImage 覆盖漏洞扫描使用的 Trivy 镜像（同上）。
	TrivyImage string
	// BuildJavaDB 为真时 K8s 构建也下载 Java 索引库（每次构建下载，约数百 MB）；默认不下载，跳过 jar / war。
	BuildJavaDB bool
	// BuildBaseCacheClaim 是预置的 PVC 名称，用于跨构建复用基础镜像 OCI layout；为空时每次构建使用 emptyDir。
	BuildBaseCacheClaim string
	// BuildTrivyCacheClaim 是预置的 PVC 名称，用于跨构建复用 Trivy 漏洞库；为空时每次构建使用 emptyDir。
	BuildTrivyCacheClaim string
	// Builds 决定本集群是否作为自定义镜像构建机（OPENGENT_OPERATOR_BUILDS_ENABLED，Chart 按 builds.enabled 设置）。
	Builds OperatorBuilds
	// ScheduleTimeout 是实例 Pod 无法调度（集群容量不足等）时等待的时间（OPENGENT_OPERATOR_SCHEDULE_TIMEOUT，默认 10m），
	// 超时后启动以容量不足失败并撤回 Pod。应小于控制面的 lifecycle.ensure_timeout。模式 B 的调和在控制面进行，使用
	// lifecycle.schedule_timeout。
	ScheduleTimeout time.Duration
}

// OperatorBuilds 是 Operator 的自定义镜像构建开关（CI7a）。
type OperatorBuilds string

const (
	// OperatorBuildsAuto 即未设置：集群具备 ImageBuild CRD、构建命名空间及其中的权限时调和构建。用于模式 B 的隧道组件
	// （权限随 RBAC 清单下发）与不设置该变量的旧版 Chart。
	OperatorBuildsAuto OperatorBuilds = ""
	// OperatorBuildsOn 对应 Chart builds.enabled=true。条件未满足时记录告警并定期重新检查，不影响实例调和。
	OperatorBuildsOn OperatorBuilds = "on"
	// OperatorBuildsOff 对应 Chart 默认（builds.enabled=false）。不调和、不受理构建：没有构建命名空间与其中的权限，
	// 即使集群装有 ImageBuild CRD 也不能监视它。
	OperatorBuildsOff OperatorBuilds = "off"
)

// ParseOperatorBuilds 解析 OPENGENT_OPERATOR_BUILDS_ENABLED：1 / true / on 开启，0 / false / off 关闭，其他（含未设置）自动。
func ParseOperatorBuilds(v string) OperatorBuilds {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return OperatorBuildsOn
	case "0", "false", "no", "off":
		return OperatorBuildsOff
	default:
		return OperatorBuildsAuto
	}
}

// DefaultOperatorScheduleTimeout 是 Operator 等待实例 Pod 调度的默认时间，与控制面 lifecycle.schedule_timeout 的默认值相同。
const DefaultOperatorScheduleTimeout = 10 * time.Minute

// LoadOperatorEnv 读取 Operator 的环境配置。
func LoadOperatorEnv() (OperatorEntrypoint, error) {
	scheduleTimeout, err := envDuration("OPENGENT_OPERATOR_SCHEDULE_TIMEOUT", DefaultOperatorScheduleTimeout)
	if err != nil {
		return OperatorEntrypoint{}, err
	}
	return OperatorEntrypoint{
		LogLevel:             envValue("OPENGENT_OPERATOR_LOG_LEVEL", "info"),
		Namespace:            envValue("OPENGENT_OPERATOR_NAMESPACE", "opengent-system"),
		IdentitySecret:       envValue("OPENGENT_OPERATOR_IDENTITY_SECRET", "opengent-operator-identity"),
		EnrollAddr:           envValue("OPENGENT_OPERATOR_ENROLL", ""),
		HubAddr:              envValue("OPENGENT_OPERATOR_HUB", ""),
		ServerName:           envValue("OPENGENT_OPERATOR_SERVER_NAME", ""),
		CAFingerprint:        envValue("OPENGENT_OPERATOR_CA_FINGERPRINT", ""),
		TokenFile:            envValue("OPENGENT_OPERATOR_TOKEN_FILE", "/etc/opengent-operator/registration/token"),
		ClusterName:          envValue("OPENGENT_OPERATOR_CLUSTER_NAME", "kubernetes"),
		LeaderElection:       envValue("OPENGENT_OPERATOR_LEADER_ELECTION", "1") == "1",
		HealthAddr:           envValue("OPENGENT_OPERATOR_HEALTH_ADDR", ":8081"),
		MetricsAddr:          envValue("OPENGENT_OPERATOR_METRICS_ADDR", ":8080"),
		TunnelOnly:           envValue("OPENGENT_OPERATOR_TUNNEL_ONLY", "") == "1",
		Image:                envValue("OPENGENT_OPERATOR_IMAGE", ""),
		BuildKitImage:        envValue("OPENGENT_OPERATOR_BUILDKIT_IMAGE", ""),
		TrivyImage:           envValue("OPENGENT_OPERATOR_TRIVY_IMAGE", ""),
		BuildJavaDB:          envValue("OPENGENT_OPERATOR_BUILD_JAVA_DB", "") == "1",
		BuildBaseCacheClaim:  envValue("OPENGENT_OPERATOR_BUILD_BASE_CACHE_CLAIM", ""),
		BuildTrivyCacheClaim: envValue("OPENGENT_OPERATOR_BUILD_TRIVY_CACHE_CLAIM", ""),
		Builds:               ParseOperatorBuilds(envValue("OPENGENT_OPERATOR_BUILDS_ENABLED", "")),
		ScheduleTimeout:      scheduleTimeout,
	}, nil
}

// EgressEntrypoint 是出站代理入口的环境配置；同名命令行参数仍具有更高优先级。
type EgressEntrypoint struct {
	// LogLevel 取 debug / info / warn / error。
	LogLevel string
	// PolicyFile 是 Node Agent 写入的出站策略文件。
	PolicyFile string
	// PolicyConfig 是 K8s Operator 写入策略的 ConfigMap（namespace/name），设置后代替 PolicyFile。
	PolicyConfig string
	// ListenIP 是代理与 DNS 的监听地址。
	ListenIP string
	// ProxyIP 是 DNS 应答中返回的 IPv4 地址：auto（客户端所在网络上的本机地址）、具体地址或 service:<namespace>/<name>（其 Cluster IP）。
	ProxyIP string
	// Ports 是按 SNI / Host 转发的端口（逗号分隔）；port=listen-port 表示在另一端口监听（例如 443=8443）。
	Ports string
	// ConnectPort 是 HTTP CONNECT 端口（0 表示关闭）；DNSPort 是 DNS 端口。
	ConnectPort uint
	DNSPort     uint
	// UpstreamDNS 是上游 DNS 的 host:port；为空时使用系统解析器。
	UpstreamDNS    string
	ReloadInterval time.Duration
}

// LoadEgressEnv 读取出站代理环境配置。端口不是 0–65535 的整数时返回错误，不静默回退到默认值。
func LoadEgressEnv() (EgressEntrypoint, error) {
	connectPort, connectErr := envPort("OPENGENT_EGRESS_CONNECT_PORT", 3128)
	dnsPort, dnsErr := envPort("OPENGENT_EGRESS_DNS_PORT", 53)
	return EgressEntrypoint{
		LogLevel:       envValue("OPENGENT_EGRESS_LOG_LEVEL", "info"),
		PolicyFile:     envValue("OPENGENT_EGRESS_POLICY_FILE", "/etc/opengent-egress/policy.json"),
		PolicyConfig:   envValue("OPENGENT_EGRESS_POLICY_CONFIGMAP", ""),
		ListenIP:       envValue("OPENGENT_EGRESS_LISTEN_IP", "0.0.0.0"),
		ProxyIP:        envValue("OPENGENT_EGRESS_PROXY_IP", ""),
		Ports:          envValue("OPENGENT_EGRESS_PORTS", "80,443"),
		ConnectPort:    connectPort,
		DNSPort:        dnsPort,
		UpstreamDNS:    envValue("OPENGENT_EGRESS_UPSTREAM_DNS", ""),
		ReloadInterval: 5 * time.Second,
	}, errors.Join(connectErr, dnsErr)
}

// RuntimeAgentEntrypoint 是实例内 Runtime Agent 的引导配置。
type RuntimeAgentEntrypoint struct {
	// LogLevel 取 debug / info / warn / error。
	LogLevel string
	// PlatformCA 是平台内部 CA 证书（PEM 内容），用于校验访问两个 mTLS 端口的客户端证书。
	PlatformCA string
	// ForwardAddr 是转发到 T3 Runtime 的 mTLS 端口（Gateway 经此访问 T3）；ControlAddr 是控制 API 的 mTLS 端口（arch-platform.md）。
	ForwardAddr string
	ControlAddr string
	// RuntimeAddr 是 T3 Runtime 在实例内回环上的地址。
	RuntimeAddr string
	// InitSocket 是 og-init 的 Unix 套接字。
	InitSocket string
	// AgentUID 是运行 T3 与终端的用户（统计终端前台进程只看该用户）。
	AgentUID int
	// EgressProxy 是执行目标注入的出站代理地址（快照访问对象存储时使用）。
	EgressProxy string
	// InstanceID 与 Tunnel* 是实例证书的引导配置（M2 U3、V1，所有目标）；InstanceTunnel 只在没有节点的目标上为
	// true，此时还要以实例证书建立实例主动隧道。IdentityDir 保存兑换后的证书（og-runtime 的 0700 目录，tmpfs）。
	InstanceID     string
	InstanceTunnel bool
	IdentityDir    string
	// EgressMode 是沙箱目标的出站方式（M7-6，OPENGENT_EGRESS_MODE）：platform 表示出站由沙箱平台的原生策略执行、直连
	// 互联网；为空或其他值按 tunnel 处理。
	EgressMode string
	// CredentialEndpoint 是模型凭据代换端点的 host:port（D-057）；为空表示不使用代换。ModelAddr 是本地模型端点的回环
	// 监听地址。
	CredentialEndpoint string
	ModelAddr          string
	// TunnelEnroll / TunnelHub 是兑换实例证书的注册服务与实例主动隧道的 Tunnel Hub（host:port）；TunnelServerName 与
	// TunnelCAFingerprint 用于校验它们；TunnelToken 是执行目标注入的一次性引导令牌。
	TunnelEnroll        string
	TunnelHub           string
	TunnelServerName    string
	TunnelCAFingerprint string
	TunnelToken         string
}

// LoadRuntimeAgentEnv 读取 Runtime Agent 环境配置。UID 不是非负整数时返回错误。
func LoadRuntimeAgentEnv() (RuntimeAgentEntrypoint, error) {
	uid, err := envUID("OPENGENT_AGENT_UID", 10001)
	return RuntimeAgentEntrypoint{
		LogLevel:            envValue("OPENGENT_LOG_LEVEL", "info"),
		PlatformCA:          envValue("OPENGENT_PLATFORM_CA", ""),
		ForwardAddr:         envValue("OPENGENT_FORWARD_ADDR", ":7443"),
		ControlAddr:         envValue("OPENGENT_CONTROL_ADDR", ":7444"),
		RuntimeAddr:         envValue("OPENGENT_RUNTIME_ADDR", "127.0.0.1:3773"),
		InitSocket:          envValue("OPENGENT_INIT_SOCKET", "/run/opengent/init.sock"),
		AgentUID:            uid,
		EgressProxy:         envValue("OPENGENT_EGRESS_PROXY", ""),
		InstanceID:          envValue("OPENGENT_INSTANCE_ID", ""),
		InstanceTunnel:      envValue("OPENGENT_INSTANCE_TUNNEL", "") == "1",
		EgressMode:          envValue("OPENGENT_EGRESS_MODE", ""),
		IdentityDir:         envValue("OPENGENT_IDENTITY_DIR", "/var/lib/opengent-runtime/identity"),
		CredentialEndpoint:  envValue("OPENGENT_CREDENTIAL_ENDPOINT", ""),
		ModelAddr:           envValue("OPENGENT_MODEL_ADDR", "127.0.0.1:7447"),
		TunnelEnroll:        envValue("OPENGENT_TUNNEL_ENROLL", ""),
		TunnelHub:           envValue("OPENGENT_TUNNEL_HUB", ""),
		TunnelServerName:    envValue("OPENGENT_TUNNEL_SERVER_NAME", ""),
		TunnelCAFingerprint: envValue("OPENGENT_TUNNEL_CA_FINGERPRINT", ""),
		TunnelToken:         envValue("OPENGENT_TUNNEL_TOKEN", ""),
	}, err
}

// OGInitEntrypoint 是实例 init 进程自身的配置。传给子进程的完整环境仍由入口按白名单组装。
type OGInitEntrypoint struct {
	// LogLevel 取 debug / info / warn / error。
	LogLevel string
	// T3Bin / RuntimeAgentBin 是镜像中 T3 Runtime 与 Runtime Agent 的可执行文件。
	T3Bin           string
	RuntimeAgentBin string
	// AgentUID / AgentGID 与 RuntimeUID / RuntimeGID 是 agent 与 og-runtime 的身份。容器目标使用镜像中的 10001 / 10002；
	// SSH 目标的实例共用主机内核，每个实例分配独立的主机 UID（D-065）。
	AgentUID, AgentGID     int
	RuntimeUID, RuntimeGID int
	// T3Port 是 T3 Runtime 在回环上的端口（SSH 目标的实例共用主机网络，每个实例一个端口）。
	T3Port int
	// CodeServerBin 是镜像中的 code-server（M6 C17）；IDEPort 是它在回环上的端口。
	CodeServerBin string
	IDEPort       int
}

// LoadOGInitEnv 读取 og-init 环境配置。
func LoadOGInitEnv() (OGInitEntrypoint, error) {
	c := OGInitEntrypoint{
		LogLevel:        envValue("OPENGENT_LOG_LEVEL", "info"),
		T3Bin:           envValue("OPENGENT_T3_BIN", "/usr/local/bin/t3"),
		RuntimeAgentBin: envValue("OPENGENT_RUNTIME_AGENT_BIN", "/opt/opengent/runtime/runtime-agent"),
		CodeServerBin:   envValue("OPENGENT_CODE_SERVER_BIN", "/opt/code-server/bin/code-server"),
	}
	var errsList []error
	get := func(key string, fallback int) int {
		v, err := envUID(key, fallback)
		if err != nil {
			errsList = append(errsList, err)
		}
		return v
	}
	c.AgentUID = get("OPENGENT_AGENT_UID", 10001)
	c.AgentGID = get("OPENGENT_AGENT_GID", c.AgentUID)
	c.RuntimeUID = get("OPENGENT_RUNTIME_UID", 10002)
	c.RuntimeGID = get("OPENGENT_RUNTIME_GID", c.RuntimeUID)
	c.T3Port = get("OPENGENT_T3_PORT", 3773)
	if c.T3Port < 1 || c.T3Port > 65535 {
		errsList = append(errsList, fmt.Errorf("OPENGENT_T3_PORT=%d is not a TCP port", c.T3Port))
	}
	c.IDEPort = get("OPENGENT_IDE_PORT", 13337)
	if c.IDEPort < 1024 || c.IDEPort > 65535 || c.IDEPort == c.T3Port {
		errsList = append(errsList, fmt.Errorf("OPENGENT_IDE_PORT=%d must be an unprivileged TCP port other than the T3 port", c.IDEPort))
	}
	if c.AgentUID == 0 || c.RuntimeUID == 0 || c.AgentUID == c.RuntimeUID {
		errsList = append(errsList, errors.New("agent and og-runtime must be distinct non-root users"))
	}
	return c, errors.Join(errsList...)
}

// BuildStepEntrypoint 是 K8s 构建 Pod 中受信步骤（opengent-operator build-step）的环境配置，由 Operator 注入
// （变量名与 imagebuild.EnvProxy 相同）。
type BuildStepEntrypoint struct {
	// Proxy 是受信步骤访问镜像仓库与漏洞库时使用的出站代理 CONNECT 地址（host:port）；为空时直接连接。
	Proxy string
}

// LoadBuildStepEnv 读取构建步骤的环境配置。
func LoadBuildStepEnv() BuildStepEntrypoint {
	return BuildStepEntrypoint{Proxy: envValue("OPENGENT_BUILD_PROXY", "")}
}

// OGCTLEntrypoint 是命令行客户端的环境配置。
type OGCTLEntrypoint struct {
	// BaseURL 是平台地址（Gateway）。
	BaseURL string
	// APIKey 是通用 API 令牌或服务账号令牌（供 ogctl api 使用）。
	APIKey string
	// PlatformToken 是平台超管运维专用令牌（供 ogctl platform 使用，须为超级管理员个人 API Token `ogt_...`，不与租户令牌混用）。
	PlatformToken string
	// TenantToken 是租户管理专用令牌（供 ogctl tenant 使用，推荐租户服务账号 Key `ogsa_...` 或租户管理员个人 API Token `ogt_...`，不与平台令牌混用）。
	TenantToken string
	// Tenant 是默认租户（slug 或 ID，对应 X-OpenGent-Tenant）。
	Tenant string
}

// LoadOGCTLEnv 读取 ogctl 环境配置。
func LoadOGCTLEnv() OGCTLEntrypoint {
	return OGCTLEntrypoint{
		BaseURL:       envValue("OPENGENT_BASE_URL", "http://localhost:8080"),
		APIKey:        envValue("OPENGENT_API_KEY", ""),
		PlatformToken: envValue("OPENGENT_PLATFORM_TOKEN", ""),
		TenantToken:   envValue("OPENGENT_TENANT_TOKEN", ""),
		Tenant:        envValue("OPENGENT_TENANT", ""),
	}
}

func envValue(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

// envDuration 读取正的时长（Go 时长格式，例如 10s、1m）。
func envDuration(key string, fallback time.Duration) (time.Duration, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return fallback, fmt.Errorf("%s=%q is not a positive duration (for example 10s)", key, raw)
	}
	return d, nil
}

func envPort(key string, fallback uint) (uint, error) {
	raw := envValue(key, strconv.FormatUint(uint64(fallback), 10))
	value, err := strconv.ParseUint(raw, 10, 16)
	if err != nil {
		return fallback, fmt.Errorf("%s=%q is not a port number (0-65535)", key, raw)
	}
	return uint(value), nil
}

func envUID(key string, fallback int) (int, error) {
	raw := envValue(key, strconv.Itoa(fallback))
	value, err := strconv.ParseUint(raw, 10, 31)
	if err != nil {
		return fallback, fmt.Errorf("%s=%q is not a non-negative user ID", key, raw)
	}
	return int(value), nil
}
