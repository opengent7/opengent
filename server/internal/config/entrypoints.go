package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type NodeEntrypoint struct {
	LogLevel                   string `desc:"LogLevel 取 debug / info / warn / error。"`
	StateDir                   string
	SubnetPool                 string
	Egress                     string        `desc:"Egress 是实例出站方式：proxy（默认，经节点出站代理）或 open（直接出站，只用于本地开发，需同时设置 OPENGENT_NODE_DEV=1）。"`
	EgressImage                string        `desc:"EgressImage 是 Node Agent 创建的出站代理容器的镜像。"`
	EgressDir                  string        `desc:"EgressDir 是写入出站策略文件的目录（出站代理容器挂载同一目录读取）。"`
	EgressVolume               string        `desc:"EgressVolume 是挂载在 EgressDir 并与出站代理共用的 Docker 卷（Node Agent 运行在容器中时设置）。"`
	HostFirewall               string        `desc:"HostFirewall 是 proxy 模式下实例网络在宿主机上的默认拒绝：nftables（默认）或 off（见 arch-egress.md）。"`
	Development                bool          `desc:"Development 为真时才允许 Egress=open（只用于本地开发）。"`
	Mode                       string        `desc:"Mode 是实例实现：docker（默认）或 ssh（没有 Docker 的主机：systemd 单元，D-065）。"`
	DataDir                    string        `desc:"DataDir 是 ssh 模式下 rootfs 与实例数据的目录。"`
	InsecureRegistries         string        `desc:"InsecureRegistries 是 ssh 模式下经明文 HTTP 拉取镜像的仓库（逗号分隔；回环与私有地址总是明文）。"`
	BuildKitImage              string        `desc:"BuildKitImage 是构建机运行自定义镜像构建的 rootless BuildKit 镜像（CI3）；为空时使用内置的 digest 固定版本。"`
	TrivyImage                 string        `desc:"TrivyImage 是构建机扫描自定义镜像的 Trivy 镜像（CI4）；为空时使用内置的 digest 固定版本。"`
	Scope                      string        `desc:"Scope 是 Docker 模式下本节点资源的作用域标签（opengent.scope，例如 Compose 项目名）：同一主机上先后运行的不同部署互不接管对方的实例网络与出站代理。"`
	AgentPackageDir            string        `desc:"AgentPackageDir 是 Docker 模式下 Agent 制品的节点缓存目录（PRD §9.7），为空时为 <state-dir>/agent-packages；AgentPackageVolume 非空时实例改为从该 Docker 卷按子路径挂载（Node Agent 运行在容器中、缓存目录是同一个卷的挂载点）。"`
	AgentPackageVolume         string        `desc:"AgentPackageDir 是 Docker 模式下 Agent 制品的节点缓存目录（PRD §9.7），为空时为 <state-dir>/agent-packages；AgentPackageVolume 非空时实例改为从该 Docker 卷按子路径挂载（Node Agent 运行在容器中、缓存目录是同一个卷的挂载点）。"`
	AgentPackageConnectTimeout time.Duration `desc:"AgentPackageConnectTimeout 是下载制品时建立连接（含 TLS 握手）的上限，AgentPackageHeaderTimeout 是发出请求后等待响应头的上限（待确认第 272 项）：对象存储丢包时不必等 TCP 连接超时（Linux 约 127 秒）才退回镜像 CLI。"`
	AgentPackageHeaderTimeout  time.Duration `desc:"AgentPackageConnectTimeout 是下载制品时建立连接（含 TLS 握手）的上限，AgentPackageHeaderTimeout 是发出请求后等待响应头的上限（待确认第 272 项）：对象存储丢包时不必等 TCP 连接超时（Linux 约 127 秒）才退回镜像 CLI。"`
	AgentPackageReverify       bool          `desc:"AgentPackageReverify 为真时每次复用节点缓存中的制品前按下载时记录的目录摘要重新校验（待确认第 266 项，默认关）；不一致时重新下载。"`
}

const (
	DefaultAgentPackageConnectTimeout = 10 * time.Second
	DefaultAgentPackageHeaderTimeout  = 30 * time.Second
)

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

type OperatorEntrypoint struct {
	LogLevel             string         `desc:"LogLevel 取 debug / info / warn / error。"`
	Namespace            string         `desc:"Namespace 是 Operator 所在的命名空间：身份 Secret 与选主 Lease 放在这里。"`
	IdentitySecret       string         `desc:"IdentitySecret 保存注册后的节点身份、证书与私钥。"`
	EnrollAddr           string         `desc:"EnrollAddr / HubAddr 是首次注册时注册服务与 Tunnel Hub 的 host:port（与 Node Agent 的安装命令相同）；身份 Secret 已存在时不再使用 EnrollAddr。"`
	HubAddr              string         `desc:"EnrollAddr / HubAddr 是首次注册时注册服务与 Tunnel Hub 的 host:port（与 Node Agent 的安装命令相同）；身份 Secret 已存在时不再使用 EnrollAddr。"`
	ServerName           string         `desc:"ServerName 是注册服务与 Hub 证书中的主机名（平台的 tunnel.server_name）。"`
	CAFingerprint        string         `desc:"CAFingerprint 是平台 CA 证书 DER 的 SHA-256，首次注册时据此校验注册服务。"`
	TokenFile            string         `desc:"TokenFile 是一次性注册令牌所在的文件（Helm Chart 从 Secret 挂载）；注册成功后不再读取。"`
	ClusterName          string         `desc:"ClusterName 作为节点的主机名上报。"`
	LeaderElection       bool           `desc:"LeaderElection 为真（默认）时多副本经 Lease 选主，只有主副本连接平台并调和。"`
	HealthAddr           string         `desc:"HealthAddr / MetricsAddr 是健康检查与 Prometheus 指标的监听地址。"`
	MetricsAddr          string         `desc:"HealthAddr / MetricsAddr 是健康检查与 Prometheus 指标的监听地址。"`
	TunnelOnly           bool           `desc:"TunnelOnly 让 Operator 作为模式 B 的集群内隧道组件运行（需求文档 §8.3.1；M2 B2）：写入期望状态、回报结果、连到实例 Pod、维护出站策略，但不调和 AgentInstance（调和在平台控制面进行）。"`
	Image                string         `desc:"Image 是 Operator 自身的镜像：K8s 构建机的构建 Pod 用它运行受信的 prepare / publish 步骤（自定义镜像 CI7a）。"`
	BuildKitImage        string         `desc:"BuildKitImage 覆盖构建使用的 rootless BuildKit 镜像（内网同步副本，必须以 digest 固定）；为空时使用内置默认值。"`
	TrivyImage           string         `desc:"TrivyImage 覆盖漏洞扫描使用的 Trivy 镜像（同上）。"`
	BuildJavaDB          bool           `desc:"BuildJavaDB 为真时 K8s 构建也下载 Java 索引库（每次构建下载，约数百 MB）；默认不下载，跳过 jar / war。"`
	BuildBaseCacheClaim  string         `desc:"BuildBaseCacheClaim 是预置的 PVC 名称，用于跨构建复用基础镜像 OCI layout；为空时每次构建使用 emptyDir。"`
	BuildTrivyCacheClaim string         `desc:"BuildTrivyCacheClaim 是预置的 PVC 名称，用于跨构建复用 Trivy 漏洞库；为空时每次构建使用 emptyDir。"`
	Builds               OperatorBuilds `desc:"Builds 决定本集群是否作为自定义镜像构建机（OPENGENT_OPERATOR_BUILDS_ENABLED，Chart 按 builds.enabled 设置）。"`
	ScheduleTimeout      time.Duration  `desc:"ScheduleTimeout 是实例 Pod 无法调度（集群容量不足等）时等待的时间（OPENGENT_OPERATOR_SCHEDULE_TIMEOUT，默认 10m），超时后启动以容量不足失败并撤回 Pod。"`
	L1UserNamespaces     bool           `desc:"L1UserNamespaces 为真时对 L1（runc，未设置 RuntimeClass）实例 Pod 启用 Kubernetes User Namespaces（hostUsers: false，K8s v1.36 GA）；需 Linux ≥ 6.3、containerd ≥ 2.0 且存储卷支持 idmapped mounts。"`
}

type OperatorBuilds string

const (
	OperatorBuildsAuto OperatorBuilds = ""
	OperatorBuildsOn   OperatorBuilds = "on"
	OperatorBuildsOff  OperatorBuilds = "off"
)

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

const DefaultOperatorScheduleTimeout = 10 * time.Minute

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
		L1UserNamespaces:     envValue("OPENGENT_OPERATOR_L1_USER_NAMESPACES", "") == "1",
	}, nil
}

type EgressEntrypoint struct {
	LogLevel       string        `desc:"LogLevel 取 debug / info / warn / error。"`
	PolicyFile     string        `desc:"PolicyFile 是 Node Agent 写入的出站策略文件。"`
	PolicyConfig   string        `desc:"PolicyConfig 是 K8s Operator 写入策略的 ConfigMap（namespace/name），设置后代替 PolicyFile。"`
	ListenIP       string        `desc:"ListenIP 是代理与 DNS 的监听地址。"`
	ProxyIP        string        `desc:"ProxyIP 是 DNS 应答中返回的 IPv4 地址：auto（客户端所在网络上的本机地址）、具体地址或 service:<namespace>/<name>（其 Cluster IP）。"`
	Ports          string        `desc:"Ports 是按 SNI / Host 转发的端口（逗号分隔）；port=listen-port 表示在另一端口监听（例如 443=8443）。"`
	ConnectPort    uint          `desc:"ConnectPort 是 HTTP CONNECT 端口（0 表示关闭）；DNSPort 是 DNS 端口。"`
	DNSPort        uint          `desc:"ConnectPort 是 HTTP CONNECT 端口（0 表示关闭）；DNSPort 是 DNS 端口。"`
	UpstreamDNS    string        `desc:"UpstreamDNS 是上游 DNS 的 host:port；为空时使用系统解析器。"`
	ReloadInterval time.Duration `desc:"ReloadInterval 是出站代理轮询检查策略文件元数据变更的周期。"`
}

const DefaultEgressReloadInterval = 250 * time.Millisecond

func LoadEgressEnv() (EgressEntrypoint, error) {
	connectPort, connectErr := envPort("OPENGENT_EGRESS_CONNECT_PORT", 3128)
	dnsPort, dnsErr := envPort("OPENGENT_EGRESS_DNS_PORT", 53)
	reloadInterval, reloadErr := envDuration("OPENGENT_EGRESS_RELOAD_INTERVAL", DefaultEgressReloadInterval)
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
		ReloadInterval: reloadInterval,
	}, errors.Join(connectErr, dnsErr, reloadErr)
}

type RuntimeAgentEntrypoint struct {
	LogLevel            string `desc:"LogLevel 取 debug / info / warn / error。"`
	PlatformCA          string `desc:"PlatformCA 是平台内部 CA 证书（PEM 内容），用于校验访问两个 mTLS 端口的客户端证书。"`
	ForwardAddr         string `desc:"ForwardAddr 是转发到 T3 Runtime 的 mTLS 端口（Gateway 经此访问 T3）；ControlAddr 是控制 API 的 mTLS 端口（arch-platform.md）。"`
	ControlAddr         string `desc:"ForwardAddr 是转发到 T3 Runtime 的 mTLS 端口（Gateway 经此访问 T3）；ControlAddr 是控制 API 的 mTLS 端口（arch-platform.md）。"`
	RuntimeAddr         string `desc:"RuntimeAddr 是 T3 Runtime 在实例内回环上的地址。"`
	InitSocket          string `desc:"InitSocket 是 og-init 的 Unix 套接字。"`
	AgentUID            int    `desc:"AgentUID 是运行 T3 与终端的用户（统计终端前台进程只看该用户）。"`
	EgressProxy         string `desc:"EgressProxy 是执行目标注入的出站代理地址（快照访问对象存储时使用）。"`
	InstanceID          string `desc:"InstanceID 与 Tunnel* 是实例证书的引导配置（M2 U3、V1，所有目标）；InstanceTunnel 只在没有节点的目标上为 true，此时还要以实例证书建立实例主动隧道。"`
	InstanceTunnel      bool   `desc:"InstanceID 与 Tunnel* 是实例证书的引导配置（M2 U3、V1，所有目标）；InstanceTunnel 只在没有节点的目标上为 true，此时还要以实例证书建立实例主动隧道。"`
	IdentityDir         string `desc:"InstanceID 与 Tunnel* 是实例证书的引导配置（M2 U3、V1，所有目标）；InstanceTunnel 只在没有节点的目标上为 true，此时还要以实例证书建立实例主动隧道。"`
	EgressMode          string `desc:"EgressMode 是沙箱目标的出站方式（M7-6，OPENGENT_EGRESS_MODE）：platform 表示出站由沙箱平台的原生策略执行、直连互联网；为空或其他值按 tunnel 处理。"`
	CredentialEndpoint  string `desc:"CredentialEndpoint 是模型凭据代换端点的 host:port（D-057）；为空表示不使用代换。"`
	ModelAddr           string `desc:"CredentialEndpoint 是模型凭据代换端点的 host:port（D-057）；为空表示不使用代换。"`
	TunnelEnroll        string `desc:"TunnelEnroll / TunnelHub 是兑换实例证书的注册服务与实例主动隧道的 Tunnel Hub（host:port）；TunnelServerName 与 TunnelCAFingerprint 用于校验它们；TunnelToken 是执行目标注入的一次性引导令牌。"`
	TunnelHub           string `desc:"TunnelEnroll / TunnelHub 是兑换实例证书的注册服务与实例主动隧道的 Tunnel Hub（host:port）；TunnelServerName 与 TunnelCAFingerprint 用于校验它们；TunnelToken 是执行目标注入的一次性引导令牌。"`
	TunnelServerName    string `desc:"TunnelEnroll / TunnelHub 是兑换实例证书的注册服务与实例主动隧道的 Tunnel Hub（host:port）；TunnelServerName 与 TunnelCAFingerprint 用于校验它们；TunnelToken 是执行目标注入的一次性引导令牌。"`
	TunnelCAFingerprint string `desc:"TunnelEnroll / TunnelHub 是兑换实例证书的注册服务与实例主动隧道的 Tunnel Hub（host:port）；TunnelServerName 与 TunnelCAFingerprint 用于校验它们；TunnelToken 是执行目标注入的一次性引导令牌。"`
	TunnelToken         string `desc:"TunnelEnroll / TunnelHub 是兑换实例证书的注册服务与实例主动隧道的 Tunnel Hub（host:port）；TunnelServerName 与 TunnelCAFingerprint 用于校验它们；TunnelToken 是执行目标注入的一次性引导令牌。"`
	TunnelTokenDelivery string `desc:"TunnelTokenDelivery 为 file 时表示一次性引导令牌经由身份目录中的 bootstrap-token 文件投递，不在容器环境变量中注入 OPENGENT_TUNNEL_TOKEN。"`
}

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
		TunnelTokenDelivery: envValue("OPENGENT_TUNNEL_TOKEN_DELIVERY", ""),
	}, err
}

type OGInitEntrypoint struct {
	LogLevel        string `desc:"LogLevel 取 debug / info / warn / error。"`
	T3Bin           string `desc:"T3Bin / RuntimeAgentBin 是镜像中 T3 Runtime 与 Runtime Agent 的可执行文件。"`
	RuntimeAgentBin string `desc:"T3Bin / RuntimeAgentBin 是镜像中 T3 Runtime 与 Runtime Agent 的可执行文件。"`
	AgentUID        int    `desc:"AgentUID / AgentGID 与 RuntimeUID / RuntimeGID 是 agent 与 og-runtime 的身份。"`
	AgentGID        int    `desc:"AgentUID / AgentGID 与 RuntimeUID / RuntimeGID 是 agent 与 og-runtime 的身份。"`
	RuntimeUID      int    `desc:"AgentUID / AgentGID 与 RuntimeUID / RuntimeGID 是 agent 与 og-runtime 的身份。"`
	RuntimeGID      int    `desc:"AgentUID / AgentGID 与 RuntimeUID / RuntimeGID 是 agent 与 og-runtime 的身份。"`
	T3Port          int    `desc:"T3Port 是 T3 Runtime 在回环上的端口（SSH 目标的实例共用主机网络，每个实例一个端口）。"`
	CodeServerBin   string `desc:"CodeServerBin 是镜像中的 code-server（M6 C17）；IDEPort 是它在回环上的端口。"`
	IDEPort         int    `desc:"CodeServerBin 是镜像中的 code-server（M6 C17）；IDEPort 是它在回环上的端口。"`
}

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

type BuildStepEntrypoint struct {
	Proxy string `desc:"Proxy 是受信步骤访问镜像仓库与漏洞库时使用的出站代理 CONNECT 地址（host:port）；为空时直接连接。"`
}

func LoadBuildStepEnv() BuildStepEntrypoint {
	return BuildStepEntrypoint{Proxy: envValue("OPENGENT_BUILD_PROXY", "")}
}

type OGCTLEntrypoint struct {
	BaseURL       string `desc:"BaseURL 是平台地址（Gateway）。"`
	APIKey        string `desc:"APIKey 是通用 API 令牌或服务账号令牌（供 ogctl api 使用）。"`
	PlatformToken string "desc:\"PlatformToken 是平台超管运维专用令牌（供 ogctl platform 使用，须为超级管理员个人 API Token `ogt_...`，不与租户令牌混用）。\""
	TenantToken   string "desc:\"TenantToken 是租户管理专用令牌（供 ogctl tenant 使用，推荐租户服务账号 Key `ogsa_...` 或租户管理员个人 API Token `ogt_...`，不与平台令牌混用）。\""
	Tenant        string `desc:"Tenant 是默认租户（slug 或 ID，对应 X-OpenGent-Tenant）。"`
}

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
