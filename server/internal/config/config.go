package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
	"golang.org/x/net/publicsuffix"

	"github.com/opengent7/opengent/server/internal/egress/policy"
	"github.com/opengent7/opengent/server/internal/secret"
)

const (
	ModeProduction  = "production"
	ModeDevelopment = "development"
)

const (
	defaultEnvDomain = "env.localhost"
	defaultEnvScheme = "https"
)

type Server struct {
	Mode           string             `koanf:"mode" desc:"Mode 是运行模式，默认 production；本地开发显式设置 OPENGENT_MODE=development。"`
	HTTP           HTTP               `koanf:"http"`
	Database       Database           `koanf:"database"`
	Log            Log                `koanf:"log"`
	Auth           Auth               `koanf:"auth"`
	Bootstrap      Bootstrap          `koanf:"bootstrap"`
	Mail           Mail               `koanf:"mail"`
	Secrets        Secrets            `koanf:"secrets"`
	Tunnel         Tunnel             `koanf:"tunnel"`
	Lifecycle      Lifecycle          `koanf:"lifecycle"`
	ObjectStore    ObjectStore        `koanf:"objectstore" desc:"ObjectStore 是 S3 协议的对象存储（快照、桌面安装包；D-047）。"`
	Signup         Signup             `koanf:"signup" desc:"Signup 是租户自助注册（需求文档 §6.8.2，M5 T4）。"`
	IDP            IDP                `koanf:"idp" desc:"IDP 是国内身份提供方的开放平台地址（M5 T5）。"`
	Agents         Agents             `koanf:"agents" desc:"Agents 是 Agent 制品的来源（M6 A2）。"`
	ModelGateway   ServerModelGateway `koanf:"model_gateway" desc:"ModelGateway 告诉控制面部署是否开启了 Gateway 的模型网关插件（M6 L）：与 Gateway 读取同一个环境变量 OPENGENT_MODEL_GATEWAY__ENABLED。"`
	ImageBuild     ImageBuild         `koanf:"image_build" desc:"ImageBuild 是自定义镜像构建服务（PRD §9.6，D-081）。"`
	Registry       Registry           `koanf:"registry" desc:"Registry 是平台内置镜像仓库（自定义镜像，plan-custom-images 第五节，CI2）。"`
	Sandbox        Sandbox            `koanf:"sandbox" desc:"Sandbox 是沙箱平台驱动的部署开关（M7）。"`
	Targets        TargetsConfig      `koanf:"targets" desc:"Targets 是执行目标（自托管沙箱、Kubernetes API 与 SSH 安装）的平台级出站安全护栏配置。"`
	ModelProviders ModelProviders     `koanf:"model_providers" desc:"ModelProviders 是模型供应商的部署配置（第 233 项）。"`
	Runtime        RuntimeConfig      `koanf:"runtime" desc:"Runtime 是实例 Runtime 版本启动引导与镜像清单读取配置（D-131）。"`
	Capabilities   CapabilitiesConfig `koanf:"capabilities" desc:"Capabilities 是租户能力市场与导入相关的平台开关。"`
	Telemetry      TelemetryConfig    `koanf:"telemetry" desc:"Telemetry 是平台级元数据遥测导出配置（D-105 修订，OTLP/HTTP JSON）。"`
	Cache          Cache              `koanf:"cache" desc:"Cache 是缓存与跨副本限流后端配置；单副本默认 memory，多副本建议设为 redis（与 Gateway 共用 Valkey/Redis）。"`
}

type TelemetryConfig struct {
	OTLP TelemetryOTLPConfig `koanf:"otlp" desc:"OTLP 控制向 OpenTelemetry Collector 导出元数据级 LLM Trace 与 Metric。"`
}

type TelemetryOTLPConfig struct {
	Enabled       bool              `koanf:"enabled" desc:"Enabled 开启平台级 OTLP 导出（OPENGENT_TELEMETRY__OTLP__ENABLED），默认关闭。"`
	Endpoint      string            `koanf:"endpoint" desc:"Endpoint 是 OTLP/HTTP 接收器基址（例如 http://otel-collector:4318 或 https://otlp.example.com）；导出器会自动拼接 /v1/traces 与 /v1/metrics。"`
	ServiceName   string            `koanf:"service_name" desc:"ServiceName 写入 OTLP resource 的 service.name 属性，默认 opengent-gateway。"`
	Headers       map[string]string `koanf:"headers" desc:"Headers 是随 OTLP HTTP 请求发送的可选附加请求头（如鉴权令牌，不落日志）。"`
	ExportTraces  bool              `koanf:"export_traces" desc:"ExportTraces 控制是否导出 GenAI Semantic Conventions Span 至 /v1/traces，默认开启。"`
	ExportMetrics bool              `koanf:"export_metrics" desc:"ExportMetrics 控制是否导出 Token/延迟/请求计数指标至 /v1/metrics，默认开启。"`
	BatchSize     int               `koanf:"batch_size" desc:"BatchSize 是单批导出的最大记录条数，默认 64。"`
	FlushInterval time.Duration     `koanf:"flush_interval" desc:"FlushInterval 是后台异步刷盘周期，默认 5s。"`
}

func (t TelemetryConfig) validate() error {
	if !t.OTLP.Enabled {
		return nil
	}
	var errs []error
	u, err := url.Parse(strings.TrimSpace(t.OTLP.Endpoint))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, errors.New("telemetry.otlp.endpoint must be a valid http(s) URL when telemetry.otlp.enabled is true"))
	}
	if t.OTLP.BatchSize < 1 || t.OTLP.BatchSize > 1024 {
		errs = append(errs, errors.New("telemetry.otlp.batch_size must be between 1 and 1024"))
	}
	if t.OTLP.FlushInterval < 500*time.Millisecond || t.OTLP.FlushInterval > 5*time.Minute {
		errs = append(errs, errors.New("telemetry.otlp.flush_interval must be between 500ms and 5m"))
	}
	return errors.Join(errs...)
}

type CapabilitiesConfig struct {
	OnlineMarketplace bool `koanf:"online_marketplace" desc:"OnlineMarketplace（OPENGENT_CAPABILITIES__ONLINE_MARKETPLACE，默认开启）允许控制面在浏览和安装能力市场时向固定白名单上游（skills.sh 与 registry.modelcontextprotocol.io）实时检索并回源安装，上游不可达时自动降级到内置快照；离线环境可显式设为 false 关闭出网查询。"`
}

type RuntimeConfig struct {
	BootstrapImageRef     string   `koanf:"bootstrap_image_ref" desc:"BootstrapImageRef（OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF）为固定 digest 的 Runtime 镜像引用；非空时控制面启动会幂等登记该版本。"`
	BootstrapManifestFile string   `koanf:"bootstrap_manifest_file" desc:"BootstrapManifestFile（OPENGENT_RUNTIME__BOOTSTRAP_MANIFEST_FILE）可选指向本地 /opt/opengent/runtime.json 副本，用于离线部署免访问外部镜像仓库完成启动引导。"`
	InsecureRegistries    []string `koanf:"insecure_registries" desc:"InsecureRegistries（OPENGENT_RUNTIME__INSECURE_REGISTRIES）允许以明文 HTTP（含内网地址）读取 OCI Labels 的仓库 host[:port] 列表（如本地 Compose 仓库）。"`
	PrivateRegistries     []string `koanf:"private_registries" desc:"PrivateRegistries（OPENGENT_RUNTIME__PRIVATE_REGISTRIES）允许访问内网/私网地址（HTTPS）读取 OCI Labels 的私有仓库 host[:port] 列表；未配置时私网地址默认拒绝。"`
}

var runtimeBootstrapImageRefRE = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)

func (r RuntimeConfig) validate() error {
	var errs []error
	ref := strings.TrimSpace(r.BootstrapImageRef)
	if ref != "" && !runtimeBootstrapImageRefRE.MatchString(ref) {
		errs = append(errs, errors.New("runtime.bootstrap_image_ref must be pinned by digest (repo@sha256:<64 hex>)"))
	}
	if strings.TrimSpace(r.BootstrapManifestFile) != "" && ref == "" {
		errs = append(errs, errors.New("runtime.bootstrap_manifest_file requires runtime.bootstrap_image_ref"))
	}
	for _, h := range r.InsecureRegistries {
		if !validHostEntry(h) {
			errs = append(errs, fmt.Errorf("runtime.insecure_registries: %q must be a host name with an optional port", h))
		}
	}
	for _, h := range r.PrivateRegistries {
		if !validHostEntry(h) {
			errs = append(errs, fmt.Errorf("runtime.private_registries: %q must be a host name with an optional port", h))
		}
	}
	return errors.Join(errs...)
}

type ModelProviders struct {
	AutoTestInterval time.Duration `koanf:"auto_test_interval" desc:"AutoTestInterval（OPENGENT_MODEL_PROVIDERS__AUTO_TEST_INTERVAL，默认 6h，最短 1h）是开启了\"记住测试结果并定期自动测试\"的租户自动测试每个供应商的间隔。"`
}

type Sandbox struct {
	E2BPlatformEgress    bool `koanf:"e2b_platform_egress" desc:"E2BPlatformEgress（OPENGENT_SANDBOX__E2B_PLATFORM_EGRESS，默认关闭）让 e2b 驱动开放 egress=platform（M7-6）：只在该部署的 E2B 平台通过 platform 模式的出站一致性测试（红线：放行域名解析到元数据 / 私有地址时仍不可达，plan-m7-sandbox-drivers.md 5.4 第 2 点）后开启。"`
	VercelPlatformEgress bool `koanf:"vercel_platform_egress" desc:"VercelPlatformEgress（OPENGENT_SANDBOX__VERCEL_PLATFORM_EGRESS，默认关闭）同样让 vercel 驱动开放 egress=platform（M7-4）：Vercel 的 subnets.deny 优先于放行，红线由驱动显式下发，但真实平台上的红线一致性测试通过前不开放。"`

	E2BSessionCap        time.Duration `koanf:"e2b_session_cap" desc:"E2BSessionCap（默认 24h = E2B Pro 的连续运行上限）是 E2B 云（hosting=saas）目标的默认会话上限，0 表示不限时长、不做计划内重启。"`
	SessionRestartWindow time.Duration `koanf:"session_restart_window" desc:"单次运行上限前的计划内重启（M7-5，用户待确认第 100、134 项）：E2B 与 Vercel 的一次会话有硬上限，控制面在上限前 SessionRestartWindow（默认 30m）起、实例空闲（SessionIdleQuiet 内没有访问且实例内没有回合、终端、IDE、待确认）时重启，窗口起点按实例错开最多 SessionRestartJitter（默认 10m）；到上限前 SessionForceMargin（默认 5m）仍不空闲时排空后强制重启并通知所有者。"`
	SessionForceMargin   time.Duration `koanf:"session_force_margin" desc:"单次运行上限前的计划内重启（M7-5，用户待确认第 100、134 项）：E2B 与 Vercel 的一次会话有硬上限，控制面在上限前 SessionRestartWindow（默认 30m）起、实例空闲（SessionIdleQuiet 内没有访问且实例内没有回合、终端、IDE、待确认）时重启，窗口起点按实例错开最多 SessionRestartJitter（默认 10m）；到上限前 SessionForceMargin（默认 5m）仍不空闲时排空后强制重启并通知所有者。"`
	SessionIdleQuiet     time.Duration `koanf:"session_idle_quiet" desc:"单次运行上限前的计划内重启（M7-5，用户待确认第 100、134 项）：E2B 与 Vercel 的一次会话有硬上限，控制面在上限前 SessionRestartWindow（默认 30m）起、实例空闲（SessionIdleQuiet 内没有访问且实例内没有回合、终端、IDE、待确认）时重启，窗口起点按实例错开最多 SessionRestartJitter（默认 10m）；到上限前 SessionForceMargin（默认 5m）仍不空闲时排空后强制重启并通知所有者。"`
	SessionRestartJitter time.Duration `koanf:"session_restart_jitter" desc:"单次运行上限前的计划内重启（M7-5，用户待确认第 100、134 项）：E2B 与 Vercel 的一次会话有硬上限，控制面在上限前 SessionRestartWindow（默认 30m）起、实例空闲（SessionIdleQuiet 内没有访问且实例内没有回合、终端、IDE、待确认）时重启，窗口起点按实例错开最多 SessionRestartJitter（默认 10m）；到上限前 SessionForceMargin（默认 5m）仍不空闲时排空后强制重启并通知所有者。"`
	SessionMaxRestarts   int           `koanf:"session_max_restarts" desc:"同一目标上同时进行的计划内重启最多 SessionMaxRestarts 个（默认 5，强制重启不受限）。"`
}

type TargetsConfig struct {
	BlockPrivateTargets   bool     `koanf:"block_private_targets" desc:"BlockPrivateTargets 开启后禁止控制面在接入与预检自托管沙箱、Kubernetes API 或 SSH 安装时拨号 RFC1918/CGNAT/ULA 等私网地址，防止多租户 SaaS 中租户探测平台 VPC/K8s 内网服务。"`
	AllowedPrivateTargets []string `koanf:"allowed_private_targets" desc:"AllowedPrivateTargets 是 BlockPrivateTargets=true 时的私网放行白名单（逗号分隔的 CIDR、IP、主机名或 http(s) URL）；云元数据、链路本地与回环地址永不放行。"`
}

func (s Sandbox) validate() error {
	var errs []error
	if s.SessionForceMargin < time.Minute {
		errs = append(errs, errors.New("sandbox.session_force_margin must be at least 1m"))
	}
	if s.SessionIdleQuiet < 0 || s.SessionRestartJitter < 0 {
		errs = append(errs, errors.New("sandbox.session_idle_quiet and sandbox.session_restart_jitter must not be negative"))
	}
	if s.SessionRestartWindow <= s.SessionForceMargin+s.SessionRestartJitter {
		errs = append(errs, errors.New("sandbox.session_restart_window must be longer than session_force_margin plus session_restart_jitter"))
	}
	if s.SessionMaxRestarts < 1 {
		errs = append(errs, errors.New("sandbox.session_max_restarts must be at least 1"))
	}
	if s.E2BSessionCap < 0 || (s.E2BSessionCap > 0 && s.E2BSessionCap <= s.SessionRestartWindow) {
		errs = append(errs, errors.New("sandbox.e2b_session_cap must be 0 (no cap) or longer than sandbox.session_restart_window"))
	}
	return errors.Join(errs...)
}

type Registry struct {
	Enabled               bool          `koanf:"enabled" desc:"Enabled（OPENGENT_REGISTRY__ENABLED）默认关闭：关闭时 token 接口返回 503，实例不会得到仓库凭据。"`
	Host                  string        `koanf:"host" desc:"Host 是镜像引用中的仓库地址（host[:port]，例如 registry.example.com，或经 Gateway 的 /v2/ 时为平台域名）。"`
	Namespace             string        `koanf:"namespace" desc:"Namespace 是平台仓库的顶层目录：租户镜像在 <namespace>/t-<租户>/<key>，平台镜像在 <namespace>/platform/。"`
	Service               string        `koanf:"service" desc:"Service 与 Issuer 必须与仓库的 auth.token.service / auth.token.issuer 一致。"`
	Issuer                string        `koanf:"issuer" desc:"Service 与 Issuer 必须与仓库的 auth.token.service / auth.token.issuer 一致。"`
	TokenKeyFile          string        `koanf:"token_key_file" desc:"TokenKeyFile / TokenCertFile 是令牌签名私钥与自签名证书（PEM；证书即仓库的 rootcertbundle）。"`
	TokenCertFile         string        `koanf:"token_cert_file" desc:"TokenKeyFile / TokenCertFile 是令牌签名私钥与自签名证书（PEM；证书即仓库的 rootcertbundle）。"`
	TokenKeyGenerate      bool          `koanf:"token_key_generate" desc:"TokenKeyGenerate 为 true 时两个文件都不存在则生成（单机部署，写入与仓库共享的卷）。"`
	URL                   string        `koanf:"url" desc:"URL 是控制面访问仓库 API 的内部地址（回收任务删除 manifest）；为空时回收只标记、不删除。"`
	PullTokenTTL          time.Duration `koanf:"pull_token_ttl" desc:"PullTokenTTL 是 Docker / SSH 节点每次拉取使用的令牌有效期，默认 10 分钟。"`
	RobotTokenTTL         time.Duration `koanf:"robot_token_ttl" desc:"RobotTokenTTL 是机器人凭据换取的拉取令牌有效期，默认 5 分钟。"`
	RobotTTL              time.Duration `koanf:"robot_ttl" desc:"RobotTTL 是机器人凭据的有效期（默认 60 天）；剩余不足 RobotRotateBefore（默认 30 天）时下次下发前轮换。"`
	RobotRotateBefore     time.Duration `koanf:"robot_rotate_before" desc:"RobotTTL 是机器人凭据的有效期（默认 60 天）；剩余不足 RobotRotateBefore（默认 30 天）时下次下发前轮换。"`
	TokenRateLimit        int           `koanf:"token_rate_limit" desc:"TokenRateLimit 是 GET /api/v1/registry/token 每个来源 IP 每分钟的总请求上限（默认 300）。"`
	TokenAuthFailureLimit int           `koanf:"token_auth_failure_limit" desc:"TokenAuthFailureLimit 是 GET /api/v1/registry/token 每个来源 IP / 每个凭据每分钟允许的鉴权失败上限（默认 20）。"`
}

type ImageBuild struct {
	Enabled                  bool   `koanf:"enabled" desc:"Enabled（OPENGENT_IMAGE_BUILD__ENABLED）默认关闭：构建机与平台仓库属于部署，没有部署时 :build 返回 503 BUILD_SERVICE_UNAVAILABLE；镜像与修订的维护不受影响。"`
	RequireSandboxedBuilders bool   `koanf:"require_sandboxed_builders" desc:"RequireSandboxedBuilders（默认 true）：构建容器只在上报了 gVisor（runsc）或 Kata 运行时的构建机上运行（D-081，多租户部署的要求）。"`
	AllowTenantBuilders      bool   `koanf:"allow_tenant_builders" desc:"AllowTenantBuilders（默认 false）：允许超级管理员标记 build_enabled 的租户机器构建本租户的镜像（单租户部署，同一主机不能运行两套 Node Agent）。"`
	TrivyDBRepository        string `koanf:"trivy_db_repository" desc:"TrivyDBRepository 是漏洞库的 OCI 仓库（逗号分隔，按顺序尝试；CI4）。"`
	TrivyJavaDBRepository    string `koanf:"trivy_java_db_repository" desc:"TrivyJavaDBRepository 是 Java 索引库（扫描 jar / war 需要），同上；为空时跳过 Java 归档。"`
}

func Repositories(list string) []string {
	var out []string
	for _, r := range strings.Split(list, ",") {
		if r = strings.TrimSpace(r); r != "" {
			out = append(out, r)
		}
	}
	return out
}

type ServerModelGateway struct {
	Enabled                 bool          `koanf:"enabled" desc:"Enabled 与 Gateway 的 model_gateway.enabled 取同一个值：关闭时实例启动配置不下发模型网关条目。"`
	AttemptUnknownAfter     time.Duration `koanf:"attempt_unknown_after" desc:"AttemptUnknownAfter 是模型网关尝试保持 dispatching 多久后标为 unknown，默认 1 小时，最短 5 分钟。"`
	ModelSyncInterval       time.Duration `koanf:"model_sync_interval" desc:"ModelSyncInterval 是开启了定期同步的连接读取上游模型列表的间隔，默认 6 小时，最短 1 小时。"`
	BackendCostSyncInterval time.Duration `koanf:"backend_cost_sync_interval" desc:"BackendCostSyncInterval 是外部后端实际费用的周期同步间隔（第 202 项）：默认 0 不做周期同步（产品决定 166：不轮询），只有租户管理员手动同步；大于 0 时（1–24 小时）对租户安全策略开启了 record_backend_cost 的租户的外部连接按此间隔同步昨天与今天。"`
	PublicURL               string        `koanf:"public_url" desc:"PublicURL 是 Gateway 上实例外调用方的推理入口（虚拟 Key，P1；与 Gateway 读取同一个变量 OPENGENT_MODEL_GATEWAY__PUBLIC_URL）。"`
	PluginDigestMismatch    string        `koanf:"plugin_digest_mismatch" desc:"PluginDigestMismatch 是插件 manifest 摘要不一致时的处理（与 Gateway 读取同一个变量 OPENGENT_MODEL_GATEWAY__PLUGIN_DIGEST_MISMATCH，D-084 第 92 项）：fail（默认）拒绝启动；disable_plugin 照常启动，该插件在目录中标为 digest_mismatch、对所有租户停用。"`
	BundledSub2APIURLs      []string      `koanf:"bundled_sub2api_urls" desc:"BundledSub2APIURLs 是平台自带的 Sub2API（Compose profile sub2api、Helm sub2api.enabled）在集群 / Compose 网络中的地址，逗号分隔（OPENGENT_MODEL_GATEWAY__BUNDLED_SUB2API_URLS，Compose 与 Helm 在启用时设置）。"`
	PluginCatalogURL        string        `koanf:"plugin_catalog_url" desc:"PluginCatalogURL 是 Magpie 社区供应商插件目录地址（OpenCode v1 插件市场 tagged.json）；为空时使用默认社区地址，设为 \"off\" 可在离线环境禁用远端拉取。"`
}

const (
	PluginDigestMismatchFail    = "fail"
	PluginDigestMismatchDisable = "disable_plugin"
)

func validPluginDigestMismatch(v string) bool {
	return v == "" || v == PluginDigestMismatchFail || v == PluginDigestMismatchDisable
}

type Agents struct {
	NPMRegistry             string        `koanf:"npm_registry" desc:"NPMRegistry 是实例安装 npm 制品时使用的 npm 源（默认 https://registry.npmjs.org/），可改为内网或国内镜像；出站预设 agent_packages 按它的主机放行。"`
	ArtifactPresignTTL      time.Duration `koanf:"artifact_presign_ttl" desc:"ArtifactPresignTTL 是 Agent 制品预签名下载地址的有效期（待确认第 263 项）；0（默认）沿用 objectstore.presign_ttl。"`
	NPMTarballHosts         []string      `koanf:"npm_tarball_hosts" desc:"NPMTarballHosts 是\"拉取制品\"时允许的 tarball 主机（待确认第 264 项）：为空（默认）时 dist.tarball 可以指向任何主机（仍经出站红线拒绝云元数据与链路本地地址）；设置后只允许这些主机与 npm_registry 的主机。"`
	AntigravityManifestBase string        `koanf:"antigravity_manifest_base" desc:"AntigravityManifestBase 是 Antigravity CLI 官方发布清单的基地址（默认 https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests），可改为内网镜像地址；为空时使用官方默认地址。"`
}

type IDP struct {
	FeishuAccountsURL string `koanf:"feishu_accounts_url" desc:"FeishuAccountsURL / FeishuOpenURL 是飞书的登录授权与开放接口地址，默认 https://accounts.feishu.cn、https://open.feishu.cn。"`
	FeishuOpenURL     string `koanf:"feishu_open_url" desc:"FeishuAccountsURL / FeishuOpenURL 是飞书的登录授权与开放接口地址，默认 https://accounts.feishu.cn、https://open.feishu.cn。"`
	DingTalkLoginURL  string `koanf:"dingtalk_login_url" desc:"DingTalkLoginURL / DingTalkAPIURL 是钉钉的登录授权与开放接口地址，默认 https://login.dingtalk.com、https://api.dingtalk.com。"`
	DingTalkAPIURL    string `koanf:"dingtalk_api_url" desc:"DingTalkLoginURL / DingTalkAPIURL 是钉钉的登录授权与开放接口地址，默认 https://login.dingtalk.com、https://api.dingtalk.com。"`
	WeComLoginURL     string `koanf:"wecom_login_url" desc:"WeComLoginURL / WeComAPIURL 是企业微信的扫码登录与开放接口地址，默认 https://login.work.weixin.qq.com、https://qyapi.weixin.qq.com。"`
	WeComAPIURL       string `koanf:"wecom_api_url" desc:"WeComLoginURL / WeComAPIURL 是企业微信的扫码登录与开放接口地址，默认 https://login.work.weixin.qq.com、https://qyapi.weixin.qq.com。"`
	WeComOpenURL      string `koanf:"wecom_open_url" desc:"WeComOpenURL 是企业微信客户端内网页授权（snsapi_privateinfo）的地址，默认 https://open.weixin.qq.com。"`
}

const (
	SignupDisabled = "disabled"
	SignupOpen     = "open"
	SignupApproval = "approval"
)

type Signup struct {
	Mode      string `koanf:"mode" desc:"Mode：disabled（默认，不开放）、open（邮箱验证后立即创建租户）、approval（邮箱验证后等待超级管理员审批）。"`
	PlanKey   string `koanf:"plan_key" desc:"PlanKey 是自助注册的租户使用的套餐；为空时为默认套餐。"`
	RateLimit int    `koanf:"rate_limit" desc:"RateLimit 是每个来源 IP 每小时允许的注册请求数。"`
}

const (
	AddressingAuto    = "auto"
	AddressingPath    = "path"
	AddressingVirtual = "virtual"
)

type ObjectStore struct {
	Endpoint        string        `koanf:"endpoint" desc:"Endpoint 是 host[:port]，不含协议（例如 oss-cn-hangzhou.aliyuncs.com、minio:9000）。"`
	Secure          bool          `koanf:"secure" desc:"Secure 为 true 时使用 HTTPS。"`
	Region          string        `koanf:"region" desc:"Region 是签名使用的区域；MinIO 等不区分区域的服务保持默认值。"`
	Bucket          string        `koanf:"bucket" desc:"Bucket 是平台使用的桶（快照、桌面安装包、Agent 制品），需预先创建。"`
	AccessKey       string        `koanf:"access_key" desc:"AccessKey / SecretKey 是访问凭据；只来自环境变量或配置文件，不写日志。"`
	SecretKey       string        `koanf:"secret_key" desc:"AccessKey / SecretKey 是访问凭据；只来自环境变量或配置文件，不写日志。"`
	AddressingStyle string        `koanf:"addressing_style" desc:"AddressingStyle 取 auto / path / virtual。"`
	CAFile          string        `koanf:"ca_file" desc:"CAFile 是自建服务的 CA 证书（PEM）；为空时使用系统根证书。"`
	PresignTTL      time.Duration `koanf:"presign_ttl" desc:"PresignTTL 是预签名 URL 的有效期（实例侧直接上传 / 下载快照时使用）。"`
}

func (o ObjectStore) Enabled() bool { return o.Endpoint != "" }

type Lifecycle struct {
	Workers                 int           `koanf:"workers" desc:"Workers 是生命周期队列的总并发上限（>= 3 时在默认队列、instance_operation_v2 与自动能力重启队列 instance_capability_restart_v1 之间切分，<= 2 时各队列保留 1 个最小槽位）。"`
	DrainV2Only             bool          `koanf:"drain_v2_only" desc:"DrainV2Only 开启回滚排空模式：仅消费 instance_operation_v2 与 instance_capability_restart_v1 队列，不注册周期清扫任务、不消费 default 队列，用于完整回滚到上一版本前阻止后台新建操作与旧任务交接，直至在途操作归零。"`
	EnsureTimeout           time.Duration `koanf:"ensure_timeout" desc:"EnsureTimeout 是等待节点创建并启动容器（含拉取镜像）的上限。"`
	ReadyTimeout            time.Duration `koanf:"ready_timeout" desc:"ReadyTimeout 是容器启动后等待 Runtime 就绪的上限。"`
	ScheduleTimeout         time.Duration `koanf:"schedule_timeout" desc:"ScheduleTimeout 是等待容量的上限：创建实例时没有节点放得下，或模式 B 集群中的实例 Pod 无法调度时，等待其他实例释放资源或集群扩容的时间，超过后以 NO_CAPACITY 失败。"`
	StopGrace               time.Duration `koanf:"stop_grace" desc:"StopGrace 是优雅停止的等待时间（需求文档 §5.3.2 graceful_timeout）。"`
	IdleCheckInterval       time.Duration `koanf:"idle_check_interval" desc:"IdleCheckInterval 是空闲休眠检查的间隔。"`
	MetricsListenAddr       string        `koanf:"metrics_listen_addr" desc:"MetricsListenAddr 非空时在该地址（host:port）提供生命周期启动指标的 /metrics（Prometheus），默认关闭，不要对外开放。"`
	PrewarmSandboxTemplates bool          `koanf:"prewarm_sandbox_templates" desc:"PrewarmSandboxTemplates 默认关闭；开启后，当 Runtime 版本设为平台默认版本（含自动晋升为默认）时，异步在活跃租户的就绪沙箱目标上预热默认规格模板（遵循 D-151：仅预热模板，绝不预建成员实例）。"`
}

type Tunnel struct {
	EnrollListenAddr     string        `koanf:"enroll_listen_addr" desc:"EnrollListenAddr 是控制面注册服务（gRPC over TLS）的监听地址；为空表示不启用节点接入。"`
	HubListenAddr        string        `koanf:"hub_listen_addr" desc:"HubListenAddr 是 Gateway 中 Tunnel Hub（gRPC over mTLS）的监听地址；为空表示不承载 Hub。"`
	EnrollPublicAddr     string        `koanf:"enroll_public_addr" desc:"EnrollPublicAddr 与 HubPublicAddr 是节点访问注册服务与 Tunnel Hub 的 host:port，写入安装命令。"`
	HubPublicAddr        string        `koanf:"hub_public_addr" desc:"EnrollPublicAddr 与 HubPublicAddr 是节点访问注册服务与 Tunnel Hub 的 host:port，写入安装命令。"`
	ServerName           string        `koanf:"server_name" desc:"ServerName 是注册服务与 Hub 证书中的主机名，节点据此校验。"`
	ControlListenAddr    string        `koanf:"control_listen_addr" desc:"ControlListenAddr 是 Gateway 中 NodeControlService（gRPC over mTLS，只接受平台组件证书）的监听地址；ControlAddr 是控制面访问它的 host:port（D-021）。"`
	ControlAddr          string        `koanf:"control_addr" desc:"ControlListenAddr 是 Gateway 中 NodeControlService（gRPC over mTLS，只接受平台组件证书）的监听地址；ControlAddr 是控制面访问它的 host:port（D-021）。"`
	CACertFile           string        `koanf:"ca_cert_file" desc:"CACertFile / CAKeyFile 是平台内部 CA 的证书与私钥文件。"`
	CAKeyFile            string        `koanf:"ca_key_file" desc:"CACertFile / CAKeyFile 是平台内部 CA 的证书与私钥文件。"`
	CAGenerate           bool          `koanf:"ca_generate" desc:"CAGenerate 允许控制面在 CA 文件不存在时生成（单机 Compose 部署：CA 保存在数据卷中）。"`
	NodeCertTTL          time.Duration `koanf:"node_cert_ttl" desc:"NodeCertTTL 是签发给节点、实例与平台组件的证书有效期；到期前由持有方在线续期。"`
	RegistrationTokenTTL time.Duration `koanf:"registration_token_ttl" desc:"RegistrationTokenTTL 是机器注册令牌（安装命令中的一次性令牌）的有效期。"`
	ControlAdvertiseAddr string        `koanf:"control_advertise_addr" desc:"ControlAdvertiseAddr 是其他 Gateway 副本访问本副本 NodeControlService 的 host:port（多副本时为 Pod 地址，例如 10.42.0.17:8445）。"`
	OperatorChart        string        `koanf:"operator_chart" desc:"OperatorChart 覆盖 K8s / K3s 目标安装命令中的 Operator Chart（例如内网镜像的 Chart 仓库或 OCI 地址，安装命令固定为与控制面同版本的 Chart，见 version.ChartVersion）。"`
	CredentialListenAddr string        `koanf:"credential_listen_addr" desc:"CredentialListenAddr 是 Gateway 中模型凭据代换端点（HTTPS，mTLS，只接受实例证书；D-057）的监听地址；为空表示不提供。"`
	CredentialPublicAddr string        `koanf:"credential_public_addr" desc:"CredentialListenAddr 是 Gateway 中模型凭据代换端点（HTTPS，mTLS，只接受实例证书；D-057）的监听地址；为空表示不提供。"`
	CredentialAddr       string        "koanf:\"credential_addr\" desc:\"CredentialAddr 是控制面访问 Gateway 代换监听的 host:port（例如 Compose 中的 gateway:8446）：模型网关的连接测试（`:test`）经其内部端点 `/internal/model-gateway/test` 执行，以控制面的平台组件证书认证。\""
	RelayEntry           RelayEntry    `koanf:"relay_entry" desc:"RelayEntry 是公网中继公布给沙箱的地址（D-080）：只在控制面使用，沙箱目标选择 platform_entry=relay 时代替上面的公布地址注入实例并放行出站。"`
	K8sOperatorImage     string        `koanf:"k8s_operator_image" desc:"K8sOperatorImage / K8sEgressImage 覆盖模式 B 集群内组件的镜像（默认为与平台同版本的公开镜像，D-052）。"`
	K8sEgressImage       string        `koanf:"k8s_egress_image" desc:"K8sOperatorImage / K8sEgressImage 覆盖模式 B 集群内组件的镜像（默认为与平台同版本的公开镜像，D-052）。"`
}

type RelayEntry struct {
	EnrollAddr     string `koanf:"enroll_addr" desc:"EnrollAddr / HubAddr / CredentialAddr 是沙箱经中继访问注册服务、Tunnel Hub 与凭据代换端点的 host:port。"`
	HubAddr        string `koanf:"hub_addr" desc:"EnrollAddr / HubAddr / CredentialAddr 是沙箱经中继访问注册服务、Tunnel Hub 与凭据代换端点的 host:port。"`
	CredentialAddr string `koanf:"credential_addr" desc:"EnrollAddr / HubAddr / CredentialAddr 是沙箱经中继访问注册服务、Tunnel Hub 与凭据代换端点的 host:port。"`
}

func (r RelayEntry) Enabled() bool {
	return r.EnrollAddr != "" || r.HubAddr != "" || r.CredentialAddr != ""
}

func (r RelayEntry) validate(credentialPublic string) error {
	if !r.Enabled() {
		return nil
	}
	var errs []error
	for name, v := range map[string]string{"enroll_addr": r.EnrollAddr, "hub_addr": r.HubAddr, "credential_addr": r.CredentialAddr} {
		if v == "" {
			continue
		}
		if host, port, err := net.SplitHostPort(v); err != nil || host == "" || port == "" {
			errs = append(errs, fmt.Errorf("tunnel.relay_entry.%s must be host:port", name))
		}
	}
	if r.EnrollAddr == "" || r.HubAddr == "" {
		errs = append(errs, errors.New("tunnel.relay_entry: enroll_addr and hub_addr must both be set"))
	}
	switch {
	case credentialPublic != "" && r.CredentialAddr == "":
		errs = append(errs, errors.New("tunnel.relay_entry.credential_addr is required when tunnel.credential_public_addr is set"))
	case credentialPublic == "" && r.CredentialAddr != "":
		errs = append(errs, errors.New("tunnel.relay_entry.credential_addr requires tunnel.credential_public_addr (the credential endpoint is not enabled)"))
	}
	return errors.Join(errs...)
}

type Secrets struct {
	MasterKey      string `koanf:"master_key" desc:"MasterKey 是信封加密的主密钥（32 字节，标准 Base64），控制面与 Gateway 使用同一个值；丢失后已保存的密钥无法解密。"`
	LegacyAADWrite bool   `koanf:"legacy_aad_write" desc:"LegacyAADWrite 用于从 D-150 之前版本滚动升级期间保持旧副本兼容：设为 true 时仍持久化 bound_destination 并兼容读取 v0/v1，但新写与轮换密文暂按 aad_version=0 封装；全部副本升级完毕后恢复默认 false 即自动写入 aad_version=1。"`
}

type Mail struct {
	SMTPAddr   string        `koanf:"smtp_addr" desc:"SMTPAddr 是 SMTP 服务器的 host:port；为空表示不发送邮件。"`
	From       string        `koanf:"from" desc:"From 是发件人（可带显示名，例如 OpenGent <noreply@example.com>）。"`
	Username   string        `koanf:"username" desc:"Username / Password 是 SMTP 认证凭据；为空时不认证。"`
	Password   string        `koanf:"password" desc:"Username / Password 是 SMTP 认证凭据；为空时不认证。"`
	RequireTLS bool          `koanf:"require_tls" desc:"RequireTLS 为 true 时服务器不支持 STARTTLS 即失败；本地开发（Mailpit）设为 false。"`
	Timeout    time.Duration `koanf:"timeout" desc:"Timeout 是一次发送（连接到完成）的上限。"`
}

type HTTP struct {
	InstanceClientVersionHeader bool          `koanf:"instance_client_version_header" desc:"仅在所有实例 Gateway 已允许跨源的 X-OpenGent-Client-Version 头后启用，向已授权的客户端声明该能力。"`
	Addr                        string        `koanf:"addr" desc:"Addr 是 API 的监听地址；对外入口是 Gateway，控制面默认只监听回环。"`
	ReadTimeout                 time.Duration `koanf:"read_timeout" desc:"ReadTimeout 是读取整个请求（含请求体）的上限。"`
	ShutdownTimeout             time.Duration `koanf:"shutdown_timeout" desc:"ShutdownTimeout 是收到停止信号后等待进行中请求结束的上限。"`
	PublicURL                   string        `koanf:"public_url" desc:"PublicURL 是用户访问平台的地址（不带结尾斜杠），用于邮件中的链接。"`
	TrustedProxies              []string      `koanf:"trusted_proxies" desc:"TrustedProxies 是可信反向代理（如 Gateway）的 IP 或 CIDR，逗号分隔；只采信它们给出的 X-Forwarded-For。"`
	EnvDomain                   string        `koanf:"env_domain" desc:"EnvDomain 与 EnvScheme 组成实例地址 {scheme}://{instanceId}.{env_domain}，由 :connect 返回给客户端（与 Gateway 的 http.env_domain 一致，需求文档 §7.7）。"`
	RequireDistinctEnvDomain    bool          `koanf:"require_distinct_env_domain" desc:"RequireDistinctEnvDomain 为 true 时，要求 http.env_domain 与 http.public_url 使用不同的可注册站点（SaaS 多租户生产强约束，需求文档 §7.7 / §18.1）；私有化同域降级可保持 false。"`
	PreviewDomain               string        `koanf:"preview_domain" desc:"PreviewDomain 与 EnvScheme 组成端口预览地址 {scheme}://{port}-{instanceId}.{preview_domain}（M6 P）；为空表示不提供。"`
	EnvScheme                   string        `koanf:"env_scheme" desc:"PreviewDomain 与 EnvScheme 组成端口预览地址 {scheme}://{port}-{instanceId}.{preview_domain}（M6 P）；为空表示不提供。"`
	EnvPort                     int           `koanf:"env_port" desc:"EnvPort 是实例地址中的端口；0 表示协议默认端口（本地部署 Gateway 监听 8080 时设置）。"`
	MaxBodyBytes                int64         `koanf:"max_body_bytes" desc:"MaxBodyBytes 是 API 请求体大小上限（字节）。"`
}

type Auth struct {
	SigningKey              string        `koanf:"signing_key" desc:"SigningKey 是 Access Token 的 Ed25519 私钥种子（32 字节，标准 Base64）。"`
	AccessTokenTTL          time.Duration `koanf:"access_token_ttl" desc:"AccessTokenTTL / RefreshTokenTTL 是 Access Token 与 Refresh Token 的有效期。"`
	RefreshTokenTTL         time.Duration `koanf:"refresh_token_ttl" desc:"AccessTokenTTL / RefreshTokenTTL 是 Access Token 与 Refresh Token 的有效期。"`
	RefreshReuseGrace       time.Duration `koanf:"refresh_reuse_grace" desc:"RefreshReuseGrace 内重放已轮换的 Refresh Token 视为并发刷新，不吊销整次登录。"`
	LockoutThreshold        int           `koanf:"lockout_threshold" desc:"LockoutThreshold 次连续密码错误后锁定 (IP, 邮箱) 或已认证改密账号 LockoutDuration。"`
	LockoutDuration         time.Duration `koanf:"lockout_duration" desc:"LockoutThreshold 次连续密码错误后锁定 (IP, 邮箱) 或已认证改密账号 LockoutDuration。"`
	LoginRateLimit          int           `koanf:"login_rate_limit" desc:"LoginRateLimit 是每个来源 IP 在 LoginRateWindow 内允许的登录请求数。"`
	LoginRateWindow         time.Duration `koanf:"login_rate_window" desc:"LoginRateLimit 是每个来源 IP 在 LoginRateWindow 内允许的登录请求数。"`
	LoginEmailRateLimit     int           `koanf:"login_email_rate_limit" desc:"LoginEmailRateLimit 是每个归一化邮箱在 LockoutDuration 内跨全网允许的最大登录失败次数（默认 20，对存在与不存在邮箱一致，超限返回 429）。"`
	ServiceAccountRateLimit int           `koanf:"service_account_rate_limit" desc:"ServiceAccountRateLimit 是每个服务账号每分钟允许的 API 请求数（需求文档 §6.2：按服务账号单独限流）。"`
	NativeRedirectURIs      []string      `koanf:"native_redirect_uris" desc:"NativeRedirectURIs 是桌面端登录（授权码 + PKCE）允许跳回的地址，按完整字符串匹配。"`
	SSOFlowV2               bool          `koanf:"sso_flow_v2" desc:"SSOFlowV2 开启 SSO 浏览器绑定（__Host-og_sso）与两段完成提交（plan-client-instance-environment.md §6.4），默认关闭。"`
}

func (a Auth) SigningKeySeed() ([]byte, error) {
	if a.SigningKey == "" {
		return nil, nil
	}
	seed, err := base64.StdEncoding.DecodeString(a.SigningKey)
	if err != nil {
		return nil, fmt.Errorf("auth.signing_key is not valid base64: %w", err)
	}
	if len(seed) != 32 {
		return nil, fmt.Errorf("auth.signing_key must decode to 32 bytes, got %d", len(seed))
	}
	return seed, nil
}

type Bootstrap struct {
	AdminEmail          string `koanf:"admin_email" desc:"AdminEmail / AdminName 是首次启动时创建的超级管理员的邮箱与显示名；已有超级管理员时不使用。"`
	AdminName           string `koanf:"admin_name" desc:"AdminEmail / AdminName 是首次启动时创建的超级管理员的邮箱与显示名；已有超级管理员时不使用。"`
	AdminPassword       string `koanf:"admin_password" desc:"AdminPassword 是初始密码；为空时生成随机密码，首次登录后必须修改。"`
	InitialPasswordFile string `koanf:"initial_password_file" desc:"InitialPasswordFile 是生成的初始密码写入的文件（权限 0600，文件已存在则拒绝覆盖）。"`
}

func (c *Server) IsDevelopment() bool { return c.Mode == ModeDevelopment }

type Database struct {
	URL            string `koanf:"url" desc:"URL 是 PostgreSQL 连接串（postgres://…）；迁移以该账号（表所有者）执行，查询切换到 AppRole。"`
	MaxConns       int32  `koanf:"max_conns" desc:"MaxConns 是连接池的最大连接数。"`
	MigrateOnStart bool   `koanf:"migrate_on_start" desc:"MigrateOnStart 为 true 时启动时先执行数据库迁移（goose up）再打开连接池。"`
	AppRole        string `koanf:"app_role" desc:"AppRole 是应用查询时切换到的数据库角色，使行级安全生效；为空则不切换（仅限开发与测试，生产模式拒绝为空）。"`
}

type Log struct {
	Level  string `koanf:"level" desc:"Level 取 debug / info / warn / error。"`
	Format string `koanf:"format" desc:"Format 取 json（默认）或 text。"`
}

var serverDefaults = map[string]any{
	"http.addr":                              "127.0.0.1:8081",
	"http.read_timeout":                      "30s",
	"http.max_body_bytes":                    1 << 20,
	"http.shutdown_timeout":                  "20s",
	"database.max_conns":                     20,
	"database.migrate_on_start":              true,
	"database.app_role":                      "opengent_app",
	"log.level":                              "info",
	"log.format":                             "json",
	"auth.access_token_ttl":                  "15m",
	"auth.refresh_token_ttl":                 "720h",
	"auth.refresh_reuse_grace":               "30s",
	"auth.lockout_threshold":                 5,
	"auth.lockout_duration":                  "15m",
	"auth.login_rate_limit":                  20,
	"auth.login_rate_window":                 "1m",
	"auth.login_email_rate_limit":            20,
	"auth.service_account_rate_limit":        600,
	"signup.mode":                            "disabled",
	"agents.npm_registry":                    "https://registry.npmjs.org/",
	"capabilities.online_marketplace":        true,
	"telemetry.otlp.enabled":                 false,
	"telemetry.otlp.service_name":            "opengent-gateway",
	"telemetry.otlp.export_traces":           true,
	"telemetry.otlp.export_metrics":          true,
	"telemetry.otlp.batch_size":              64,
	"telemetry.otlp.flush_interval":          "5s",
	"model_gateway.enabled":                  false,
	"image_build.enabled":                    false,
	"image_build.require_sandboxed_builders": true,
	"image_build.allow_tenant_builders":      false,
	"image_build.trivy_db_repository":        "mirror.gcr.io/aquasec/trivy-db:2,ghcr.io/aquasecurity/trivy-db:2",
	"image_build.trivy_java_db_repository":   "mirror.gcr.io/aquasec/trivy-java-db:1,ghcr.io/aquasecurity/trivy-java-db:1",
	"registry.enabled":                       false,
	"registry.namespace":                     "opengent",
	"registry.service":                       "opengent-registry",
	"registry.issuer":                        "opengent",
	"registry.pull_token_ttl":                "10m",
	"registry.robot_token_ttl":               "5m",
	"registry.robot_ttl":                     "1440h",
	"registry.robot_rotate_before":           "720h",
	"registry.token_rate_limit":              300,
	"registry.token_auth_failure_limit":      20,
	"model_gateway.attempt_unknown_after":    "1h",
	"model_gateway.model_sync_interval":      "6h",
	"model_providers.auto_test_interval":     "6h",
	"model_gateway.public_url":               "",
	"model_gateway.plugin_digest_mismatch":   PluginDigestMismatchFail,
	"signup.rate_limit":                      10,
	"auth.native_redirect_uris":              []string{"opengent://auth/callback"},
	"http.public_url":                        "http://localhost:8080",
	"http.env_domain":                        defaultEnvDomain,
	"http.require_distinct_env_domain":       false,
	"http.env_scheme":                        defaultEnvScheme,
	"mail.from":                              "OpenGent <noreply@opengent.local>",
	"tunnel.enroll_public_addr":              "localhost:8443",
	"tunnel.hub_public_addr":                 "localhost:8444",
	"tunnel.server_name":                     "localhost",
	"tunnel.node_cert_ttl":                   "720h",
	"tunnel.registration_token_ttl":          "24h",
	"mail.require_tls":                       true,
	"lifecycle.workers":                      10,
	"lifecycle.ensure_timeout":               "15m",
	"lifecycle.ready_timeout":                "5m",
	"lifecycle.schedule_timeout":             "10m",
	"lifecycle.stop_grace":                   "60s",
	"lifecycle.idle_check_interval":          "1m",
	"lifecycle.metrics_listen_addr":          "",
	"lifecycle.prewarm_sandbox_templates":    false,
	"sandbox.e2b_session_cap":                "24h",
	"sandbox.session_restart_window":         "30m",
	"sandbox.session_force_margin":           "5m",
	"sandbox.session_idle_quiet":             "10m",
	"sandbox.session_restart_jitter":         "10m",
	"sandbox.session_max_restarts":           5,
	"objectstore.secure":                     true,
	"objectstore.region":                     "us-east-1",
	"objectstore.addressing_style":           AddressingAuto,
	"objectstore.presign_ttl":                "15m",
	"mail.timeout":                           "15s",
	"bootstrap.admin_email":                  "admin@opengent.local",
	"bootstrap.admin_name":                   "Super Admin",
	"mode":                                   ModeProduction,
}

func LoadServer(configFile string) (*Server, error) {
	var cfg Server
	if err := load(serverDefaults, configFile, &cfg); err != nil {
		return nil, err
	}
	return &cfg, cfg.Validate()
}

func load(defaults map[string]any, configFile string, out any) error {
	return loadPrefixed(defaults, configFile, "OPENGENT_", func(key, value string) (string, any) {
		if key == "http.trusted_proxies" || key == "http.allowed_origins" || key == "auth.native_redirect_uris" ||
			key == "model_gateway.trusted_proxies" || key == "model_gateway.bundled_sub2api_urls" ||
			key == "model_gateway.allowed_private_upstreams" || key == "targets.allowed_private_targets" ||
			key == "agents.npm_tarball_hosts" ||
			key == "runtime.insecure_registries" || key == "runtime.private_registries" {
			return key, splitList(value)
		}
		if key == "relay.peers" {
			return key, parseRelayPeers(value)
		}
		return key, value
	}, out)
}

func loadPrefixed(defaults map[string]any, configFile, prefix string, value func(key, value string) (string, any), out any) error {
	k := koanf.New(".")
	if err := k.Load(confmap.Provider(defaults, "."), nil); err != nil {
		return err
	}
	if configFile != "" {
		if err := k.Load(file.Provider(configFile), yaml.Parser()); err != nil {
			return fmt.Errorf("load config file %s: %w", configFile, err)
		}
	}
	envProvider := env.Provider(".", env.Opt{
		Prefix: prefix,
		TransformFunc: func(key, v string) (string, any) {
			return value(strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(key, prefix)), "__", "."), v)
		},
	})
	if err := k.Load(envProvider, nil); err != nil {
		return err
	}
	if err := k.Unmarshal("", out); err != nil {
		return fmt.Errorf("decode config: %w", err)
	}
	return nil
}

type Gateway struct {
	Mode         string          `koanf:"mode" desc:"Mode 与控制面相同：production（默认）或 development。"`
	HTTP         GatewayHTTP     `koanf:"http"`
	Auth         GatewayAuth     `koanf:"auth"`
	Database     Database        `koanf:"database"`
	Log          Log             `koanf:"log"`
	Tunnel       Tunnel          `koanf:"tunnel" desc:"M1a 中 Gateway 承载 Tunnel Hub（D-019）；平台入口与实例代理在任务 C1–C3 接入。"`
	Cache        Cache           `koanf:"cache" desc:"Cache 保存隧道归属（节点 → 持有其隧道的 Gateway 副本，需求文档 §7.5；M2 H2）。"`
	Secrets      Secrets         `koanf:"secrets" desc:"Secrets 与控制面相同：模型凭据代换端点用主密钥解密供应商 Key（D-057）。"`
	ObjectStore  ObjectStore     `koanf:"objectstore" desc:"ObjectStore 与控制面相同：启用时桌面端更新源从 platform/downloads/desktop/ 读取（M2 S5），本地目录作为回退。"`
	ModelGateway ModelGateway    `koanf:"model_gateway" desc:"ModelGateway 是挂在模型凭据代换端点上的模型网关插件（M6 L，D-077）。"`
	Relay        GatewayRelay    `koanf:"relay" desc:"Relay 是公网中继的连接器（D-080）：Gateway 向外连接中继，把经中继进来的沙箱连接接到 Hub、代换端点与注册服务。"`
	Telemetry    TelemetryConfig `koanf:"telemetry" desc:"Telemetry 是平台级元数据遥测导出配置（D-105 修订，OTLP/HTTP JSON）。"`
}

type ModelGateway struct {
	Enabled                   bool          "koanf:\"enabled\" desc:\"Enabled 打开代换端点上的 `/m/{protocol}/…` 路径（OPENGENT_MODEL_GATEWAY__ENABLED），默认关闭；关闭时 `/m/` 一律 404，与未引入模型网关时相同。\""
	MaxRequestBytes           int64         `koanf:"max_request_bytes" desc:"MaxRequestBytes 是单个请求体（解压后）的上限，默认 128 MiB。"`
	RequestReadTimeout        time.Duration `koanf:"request_read_timeout" desc:"RequestReadTimeout 是读取请求体的空闲时限（每收到字节即顺延），默认 60 秒。"`
	MaxAttempts               int           `koanf:"max_attempts" desc:"MaxAttempts 是一次请求首轮（首字节之前）最多尝试的上游（账户）次数，默认 3；若路由组开启 patience_sec（上限 240 秒），全员临时限流或过载时还会在 patience 窗口内按退避（2s→30s，最多 12 轮）与各候选 Retry-After 重试临时繁忙候选（D-124a）。"`
	AccountMaxConcurrency     int           `koanf:"account_max_concurrency" desc:"AccountMaxConcurrency 是每个账户同时在上游的请求数上限的默认值，默认 0（不限）；超出时排队，满了换下一个候选。"`
	AccountMaxRPM             int           `koanf:"account_max_rpm" desc:"AccountMaxRPM 是每个账户每分钟发往上游的请求数上限的默认值，默认 0（不限）。"`
	AffinityTTL               time.Duration `koanf:"affinity_ttl" desc:"AffinityTTL 是会话粘连（同一会话固定到上次回答的账户，只在内存中保存会话键的哈希，D-078）的有效期，默认 1 小时。"`
	ContinuationTTL           time.Duration `koanf:"continuation_ttl" desc:"ContinuationTTL 是有状态 continuation 绑定（Responses 的回复被上游保存后，previous_response_id → 产生它的连接、账户与路由组发布版本，保存在数据库中、只存响应 ID 的哈希）的有效期，默认 168h（7 天），取值 1h–720h（上游保存回复 30 天）。"`
	PublicURL                 string        "koanf:\"public_url\" desc:\"PublicURL 是实例外调用方（虚拟 Key，P1）的推理入口，例如 https://models.example.com：Gateway HTTP 监听上 Host 为该主机的请求只提供 `/m/{protocol}/…`，以虚拟 Key 鉴权。\""
	PublicIPRateLimit         int           `koanf:"public_ip_rate_limit" desc:"PublicIPRateLimit 是推理入口每个客户端 IP 每分钟的请求上限（在鉴权之前计数），默认 1200，0 为不限。"`
	PublicAuthFailureLimit    int           `koanf:"public_auth_failure_limit" desc:"PublicAuthFailureLimit 是每个客户端 IP 每分钟允许的鉴权失败次数，默认 30；用完后该 IP 在本分钟内的请求不再查库，一律 429。"`
	TrustedProxies            []string      `koanf:"trusted_proxies" desc:"TrustedProxies 是推理入口前的可信反向代理（Ingress / 负载均衡）的 IP 或 CIDR：只有来自它们的请求才采信 X-Forwarded-For（取最右侧的非可信地址）作为客户端 IP。"`
	MetricsListenAddr         string        `koanf:"metrics_listen_addr" desc:"MetricsListenAddr 非空时在该地址（host:port）提供模型网关的 /metrics（Prometheus，例如允许列表之外被拒的端点计数）。"`
	PluginDigestMismatch      string        `koanf:"plugin_digest_mismatch" desc:"PluginDigestMismatch 是插件 manifest 摘要不一致时的处理（与控制面读取同一个变量，见 ServerModelGateway）：fail（默认）拒绝启动；disable_plugin 照常启动，不注册该插件，路由时把它的成员按插件不可用跳过（digest_mismatch），并计入 opengent_model_gateway_plugin_digest_mismatch。"`
	ManagementLockoutRecovery string        `koanf:"management_lockout_recovery" desc:"ManagementLockoutRecovery 是外部后端管理请求连续被拒后的地址级暂停如何解除（第 172 项）：restart（默认）直到 Gateway 重启；cooldown 距最后一次被拒满 30 分钟后自动解除。"`
	PluginRuntime             string        `koanf:"plugin_runtime" desc:"PluginRuntime 是执行 Magpie / OpenCode v1 供应商插件的 JS 运行时路径（bun 或 node）；为空时自动在 PATH 中依次探测 bun、node。"`
	PluginStorageDir          string        `koanf:"plugin_storage_dir" desc:"PluginStorageDir 是 Gateway 存放已安装 Magpie / OpenCode v1 供应商插件包的隔离目录；为空时使用系统临时目录子路径。"`
	PluginCatalogURL          string        `koanf:"plugin_catalog_url" desc:"PluginCatalogURL 是 Magpie 社区供应商插件目录地址（与 ServerModelGateway 同名变量）；设为 \"off\" 禁用远端目录。"`
	PluginSandboxMode         string        `koanf:"plugin_sandbox_mode" desc:"PluginSandboxMode 控制 Magpie / OpenCode v1 供应商插件子进程的 OS 级沙箱隔离（D-134）：auto（默认，Linux 下启用 --unshare-all 空网络命名空间与受控 Unix Socket 出站代理，生产模式缺失可用 bwrap 时默认拒绝启动，仅非生产环境告警降级）、bwrap（强制模式，任意环境下必须存在可用 bwrap，否则拒绝启动）、off（显式关闭 OS 沙箱）。"`
	BlockPrivateUpstreams     bool          `koanf:"block_private_upstreams" desc:"BlockPrivateUpstreams 开启后禁止模型网关（/m/、/p/、外部连接器与保存前探测）访问 RFC1918/CGNAT/ULA 等私网地址，防止多租户 SaaS 中租户探测或代理平台 VPC/K8s 内网服务。"`
	AllowedPrivateUpstreams   []string      `koanf:"allowed_private_upstreams" desc:"AllowedPrivateUpstreams 是 BlockPrivateUpstreams=true 时的私网放行白名单（逗号分隔的 CIDR、IP、主机名或 http(s) URL）；平台自带的 BundledSub2APIURLs 会自动加入放行名单，云元数据、链路本地与回环地址永不放行。"`
	BundledSub2APIURLs        []string      `koanf:"bundled_sub2api_urls" desc:"BundledSub2APIURLs 与 ServerModelGateway 读取同一环境变量（OPENGENT_MODEL_GATEWAY__BUNDLED_SUB2API_URLS），在 BlockPrivateUpstreams=true 时自动豁免平台自带 Sub2API 地址。"`
}

const (
	ManagementLockoutRestart  = "restart"
	ManagementLockoutCooldown = "cooldown"

	PluginSandboxAuto  = "auto"
	PluginSandboxBwrap = "bwrap"
	PluginSandboxOff   = "off"
)

func (m ModelGateway) ManagementLockoutCooldownDuration() time.Duration {
	if m.ManagementLockoutRecovery == ManagementLockoutCooldown {
		return 30 * time.Minute
	}
	return 0
}

type Cache struct {
	Driver   string `koanf:"driver" desc:"Driver 取 memory（默认）或 redis。"`
	RedisURL string `koanf:"redis_url" desc:"RedisURL 是 redis:// 或 rediss:// 地址，可含密码；只来自环境变量或配置文件，不写日志。"`
}

type GatewayAuth struct {
	SigningKey string `koanf:"signing_key" desc:"SigningKey 与控制面的 auth.signing_key 相同，用于校验平台 Access Token。"`
}

type GatewayHTTP struct {
	Addr                     string        `koanf:"addr" desc:"Addr 是监听地址；为空表示不提供 HTTP 入口（只承载 Tunnel Hub）。"`
	ControlPlaneURL          string        "koanf:\"control_plane_url\" desc:\"ControlPlaneURL 是控制面地址，`/api/v1/*` 转发到这里。\""
	EnvDomain                string        `koanf:"env_domain" desc:"EnvDomain 是实例域名后缀（需求文档 §7.7 env_domain）；为空表示不提供实例代理。"`
	RequireDistinctEnvDomain bool          `koanf:"require_distinct_env_domain" desc:"RequireDistinctEnvDomain 为 true 时，要求 http.env_domain 与 http.allowed_origins 中的所有 http(s) 来源使用不同可注册站点（SaaS 多租户生产强约束，需求文档 §7.7 / §18.1）。"`
	PreviewDomain            string        `koanf:"preview_domain" desc:"PreviewDomain 是端口预览域名后缀（需求文档 §7.2，M6 P），例如 preview.example.com；为空表示不提供端口预览。"`
	InstallDir               string        `koanf:"install_dir" desc:"InstallDir 存放节点安装脚本与二进制，经 /install/ 下载；为空表示不提供。"`
	DownloadsDir             string        `koanf:"downloads_dir" desc:"DownloadsDir 存放桌面端版本产物；为空表示禁用下载。"`
	WebRoot                  string        `koanf:"web_root" desc:"WebRoot 是用户 Web 静态资源目录；为空时返回占位页。"`
	AdminRoot                string        "koanf:\"admin_root\" desc:\"AdminRoot 是 Admin Web 构建产物目录，在 /admin/ 下提供；为空表示不提供（M3 前 `/` 跳转到 `/admin/`）。\""
	AllowedOrigins           []string      `koanf:"allowed_origins" desc:"AllowedOrigins 是允许跨域访问实例的来源（用户 Web 的平台地址、桌面端自定义协议源，逗号分隔）。"`
	PublicScheme             string        `koanf:"public_scheme" desc:"PublicScheme 是用户访问 Gateway 的协议，写入转发到实例的 X-Forwarded-Proto，默认 https。"`
	EnvPort                  int           `koanf:"env_port" desc:"EnvPort 是实例地址中的端口（与控制面的 http.env_port 一致）；0 表示协议默认端口。"`
	RegistryURL              string        `koanf:"registry_url" desc:"RegistryURL 是平台内置镜像仓库的内部地址（例如 http://image-registry:5000）；非空时平台域名下的 /v2/ 转发到仓库（自定义镜像，CI2）。"`
	TrustedProxies           []string      `koanf:"trusted_proxies" desc:"TrustedProxies 是平台 HTTP 入口前的可信反向代理（Ingress / 负载均衡 / Nginx）的 IP 或 CIDR（逗号分隔）：只有来自这些地址的请求才采信 X-Forwarded-For（从右向左取首个非可信地址）并重写为转发到控制面与仓库的 X-Forwarded-For；为空（默认）时一律丢弃客户端带来的 X-Forwarded-* 与 X-Real-Ip 并按直连对端地址重写。"`
	ShutdownTimeout          time.Duration `koanf:"shutdown_timeout" desc:"ShutdownTimeout 是收到停止信号后等待进行中请求结束的上限。"`
}

var gatewayDefaults = map[string]any{
	"mode":                                      ModeProduction,
	"database.max_conns":                        10,
	"database.app_role":                         "opengent_app",
	"log.level":                                 "info",
	"log.format":                                "json",
	"http.env_domain":                           defaultEnvDomain,
	"http.require_distinct_env_domain":          false,
	"http.public_scheme":                        defaultEnvScheme,
	"http.shutdown_timeout":                     "20s",
	"tunnel.hub_listen_addr":                    ":8444",
	"tunnel.control_listen_addr":                "127.0.0.1:8445",
	"tunnel.server_name":                        "localhost",
	"tunnel.node_cert_ttl":                      "720h",
	"objectstore.secure":                        true,
	"objectstore.region":                        "us-east-1",
	"objectstore.addressing_style":              AddressingAuto,
	"objectstore.presign_ttl":                   "15m",
	"model_gateway.enabled":                     false,
	"model_gateway.max_request_bytes":           128 << 20,
	"model_gateway.request_read_timeout":        "60s",
	"model_gateway.max_attempts":                3,
	"model_gateway.account_max_concurrency":     0,
	"model_gateway.account_max_rpm":             0,
	"model_gateway.affinity_ttl":                "1h",
	"model_gateway.continuation_ttl":            "168h",
	"model_gateway.public_url":                  "",
	"model_gateway.public_ip_rate_limit":        1200,
	"model_gateway.public_auth_failure_limit":   30,
	"model_gateway.metrics_listen_addr":         "",
	"model_gateway.plugin_digest_mismatch":      PluginDigestMismatchFail,
	"model_gateway.management_lockout_recovery": ManagementLockoutRestart,
	"model_gateway.plugin_sandbox_mode":         PluginSandboxAuto,
	"model_gateway.block_private_upstreams":     false,
	"relay.connections_per_peer":                2,
	"relay.max_streams":                         2048,
	"relay.cert_ttl":                            "2160h",
	"telemetry.otlp.enabled":                    false,
	"telemetry.otlp.service_name":               "opengent-gateway",
	"telemetry.otlp.export_traces":              true,
	"telemetry.otlp.export_metrics":             true,
	"telemetry.otlp.batch_size":                 64,
	"telemetry.otlp.flush_interval":             "5s",
}

func LoadGateway(configFile string) (*Gateway, error) {
	var cfg Gateway
	if err := load(gatewayDefaults, configFile, &cfg); err != nil {
		return nil, err
	}
	return &cfg, cfg.Validate()
}

func (c *Gateway) Validate() error {
	var errs []error
	if err := c.ObjectStore.validate(); err != nil {
		errs = append(errs, err)
	}
	if err := c.Relay.validate(c.Tunnel); err != nil {
		errs = append(errs, err)
	}
	if c.HTTP.RegistryURL != "" {
		if u, err := url.Parse(c.HTTP.RegistryURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, errors.New("http.registry_url must be an http(s) URL"))
		}
	}
	if c.Database.URL == "" {
		errs = append(errs, errors.New("database.url is required (OPENGENT_DATABASE__URL)"))
	}
	if c.Database.MaxConns <= 0 {
		errs = append(errs, errors.New("database.max_conns must be positive"))
	}
	if c.HTTP.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("http.shutdown_timeout must be positive"))
	}
	switch c.Cache.Driver {
	case "", "memory":
	case "redis":
		if c.Cache.RedisURL == "" {
			errs = append(errs, errors.New("cache.redis_url is required when cache.driver is redis"))
		}
		if c.Tunnel.ControlAdvertiseAddr == "" || c.Tunnel.ControlListenAddr == "" {
			errs = append(errs, errors.New("tunnel.control_listen_addr and tunnel.control_advertise_addr are required when cache.driver is redis (several Gateway replicas)"))
		}
	default:
		errs = append(errs, fmt.Errorf("cache.driver must be memory or redis, got %q", c.Cache.Driver))
	}
	if c.Tunnel.ControlAdvertiseAddr != "" {
		if _, _, err := net.SplitHostPort(c.Tunnel.ControlAdvertiseAddr); err != nil {
			errs = append(errs, fmt.Errorf("tunnel.control_advertise_addr must be host:port: %w", err))
		}
	}
	if (c.Tunnel.HubListenAddr != "" || c.Tunnel.ControlListenAddr != "") && (c.Tunnel.CACertFile == "" || c.Tunnel.CAKeyFile == "") {
		errs = append(errs, errors.New("tunnel.ca_cert_file and tunnel.ca_key_file are required when tunnel.hub_listen_addr or tunnel.control_listen_addr is set"))
	}
	if c.HTTP.Addr != "" {
		if u, err := url.Parse(c.HTTP.ControlPlaneURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, errors.New("http.control_plane_url must be an absolute http(s) URL"))
		}
	}
	for _, p := range c.HTTP.TrustedProxies {
		if _, err := ParseIPOrCIDR(p); err != nil {
			errs = append(errs, fmt.Errorf("http.trusted_proxies: %w", err))
		}
	}
	if err := validateEnvironment(c.HTTP.EnvDomain, c.HTTP.PublicScheme, "http.public_scheme"); err != nil {
		errs = append(errs, err)
	}
	if err := validatePreviewDomain(c.HTTP.PreviewDomain, c.HTTP.EnvDomain); err != nil {
		errs = append(errs, err)
	}
	if c.HTTP.RequireDistinctEnvDomain && c.HTTP.EnvDomain != "" {
		hasHTTPOrigin := false
		for _, origin := range c.HTTP.AllowedOrigins {
			if u, err := url.Parse(strings.TrimSpace(origin)); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" {
				hasHTTPOrigin = true
			}
			if EnvDomainSharesSite(origin, c.HTTP.EnvDomain) {
				errs = append(errs, errors.New("http.env_domain must use a distinct registrable domain from http.allowed_origins when http.require_distinct_env_domain is enabled (PRD §7.7)"))
				break
			}
		}
		if !hasHTTPOrigin {
			errs = append(errs, errors.New("http.allowed_origins must include at least one http(s) origin when http.require_distinct_env_domain is enabled (PRD §7.7)"))
		}
	}
	if c.HTTP.Addr != "" && c.HTTP.EnvDomain != "" {
		if c.Auth.SigningKey == "" {
			errs = append(errs, errors.New("auth.signing_key is required when http.env_domain is set (same key as the control plane)"))
		} else if _, err := (Auth{SigningKey: c.Auth.SigningKey}).SigningKeySeed(); err != nil {
			errs = append(errs, err)
		}
		if c.Tunnel.CACertFile == "" || c.Tunnel.CAKeyFile == "" {
			errs = append(errs, errors.New("tunnel.ca_cert_file and tunnel.ca_key_file are required when http.env_domain is set"))
		}
	}
	if c.Tunnel.ControlListenAddr != "" && c.Tunnel.HubListenAddr == "" {
		errs = append(errs, errors.New("tunnel.control_listen_addr requires tunnel.hub_listen_addr"))
	}
	if c.ModelGateway.Enabled {
		if c.Tunnel.CredentialListenAddr == "" {
			errs = append(errs, errors.New("model_gateway.enabled requires tunnel.credential_listen_addr"))
		}
		if c.ModelGateway.MaxRequestBytes <= 0 || c.ModelGateway.RequestReadTimeout <= 0 {
			errs = append(errs, errors.New("model_gateway.max_request_bytes and model_gateway.request_read_timeout must be positive"))
		}
		if c.ModelGateway.MaxAttempts < 1 || c.ModelGateway.MaxAttempts > 10 || c.ModelGateway.AffinityTTL <= 0 ||
			c.ModelGateway.AccountMaxConcurrency < 0 || c.ModelGateway.AccountMaxConcurrency > 1000 ||
			c.ModelGateway.AccountMaxRPM < 0 || c.ModelGateway.AccountMaxRPM > 10000 {
			errs = append(errs, errors.New("model_gateway.max_attempts must be 1-10, affinity_ttl positive, account_max_concurrency 0-1000 and account_max_rpm 0-10000"))
		}
		if ttl := c.ModelGateway.ContinuationTTL; ttl < time.Hour || ttl > 720*time.Hour {
			errs = append(errs, errors.New("model_gateway.continuation_ttl must be 1h-720h"))
		}
	}
	if c.ModelGateway.PublicURL != "" {
		if err := validateModelPublicURL(c.ModelGateway.PublicURL, c.Mode == ModeDevelopment, c.HTTP.EnvDomain, c.HTTP.PreviewDomain,
			c.HTTP.AllowedOrigins); err != nil {
			errs = append(errs, err)
		}
		if !c.ModelGateway.Enabled || c.HTTP.Addr == "" {
			errs = append(errs, errors.New("model_gateway.public_url requires model_gateway.enabled and http.addr"))
		}
	}
	if c.ModelGateway.PublicIPRateLimit < 0 || c.ModelGateway.PublicAuthFailureLimit < 0 {
		errs = append(errs, errors.New("model_gateway.public_ip_rate_limit and model_gateway.public_auth_failure_limit must not be negative"))
	}
	if a := c.ModelGateway.MetricsListenAddr; a != "" {
		if _, _, err := net.SplitHostPort(a); err != nil {
			errs = append(errs, fmt.Errorf("model_gateway.metrics_listen_addr must be host:port: %w", err))
		} else if !c.ModelGateway.Enabled {
			errs = append(errs, errors.New("model_gateway.metrics_listen_addr requires model_gateway.enabled"))
		}
	}
	for _, p := range c.ModelGateway.TrustedProxies {
		if _, err := ParseIPOrCIDR(p); err != nil {
			errs = append(errs, fmt.Errorf("model_gateway.trusted_proxies: %w", err))
		}
	}
	if !validPluginDigestMismatch(c.ModelGateway.PluginDigestMismatch) {
		errs = append(errs, errors.New("model_gateway.plugin_digest_mismatch must be fail or disable_plugin"))
	}
	if r := c.ModelGateway.ManagementLockoutRecovery; r != "" && r != ManagementLockoutRestart && r != ManagementLockoutCooldown {
		errs = append(errs, errors.New("model_gateway.management_lockout_recovery must be restart or cooldown"))
	}
	if sm := c.ModelGateway.PluginSandboxMode; sm != "" && sm != PluginSandboxAuto && sm != PluginSandboxBwrap && sm != PluginSandboxOff {
		errs = append(errs, errors.New("model_gateway.plugin_sandbox_mode must be auto, bwrap or off"))
	}
	if _, _, err := policy.ParsePrivateAllowlist(c.ModelGateway.AllowedPrivateUpstreams); err != nil {
		errs = append(errs, fmt.Errorf("model_gateway.allowed_private_upstreams: %w", err))
	}
	for _, raw := range c.ModelGateway.BundledSub2APIURLs {
		if u, err := url.Parse(raw); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			errs = append(errs, fmt.Errorf("model_gateway.bundled_sub2api_urls: %q is not an http(s) URL", raw))
		}
	}
	if c.Mode != ModeProduction && c.Mode != ModeDevelopment {
		errs = append(errs, fmt.Errorf("mode must be %q or %q, got %q", ModeProduction, ModeDevelopment, c.Mode))
	}
	if c.Mode == ModeProduction && c.Database.AppRole == "" {
		errs = append(errs, errAppRoleRequired)
	}
	if err := c.Telemetry.validate(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

var errAppRoleRequired = errors.New("database.app_role is required in production mode: without it queries bypass row-level security")

func (c *Server) Validate() error {
	var errs []error
	switch c.Signup.Mode {
	case SignupDisabled, SignupOpen, SignupApproval:
	default:
		errs = append(errs, errors.New("signup.mode must be disabled, open or approval"))
	}
	if c.Signup.RateLimit <= 0 {
		errs = append(errs, errors.New("signup.rate_limit must be positive"))
	}
	if u, err := url.Parse(c.Agents.NPMRegistry); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		errs = append(errs, errors.New("agents.npm_registry must be an https URL without credentials"))
	}
	if t := c.Agents.ArtifactPresignTTL; t != 0 && (t < time.Minute || t > 12*time.Hour) {
		errs = append(errs, errors.New("agents.artifact_presign_ttl must be 0 (use objectstore.presign_ttl) or between 1m and 12h"))
	}
	for _, h := range c.Agents.NPMTarballHosts {
		if !validHostEntry(h) {
			errs = append(errs, fmt.Errorf("agents.npm_tarball_hosts: %q must be a host name with an optional port", h))
		}
	}
	if raw := strings.TrimSpace(c.Agents.AntigravityManifestBase); raw != "" {
		if u, err := url.Parse(raw); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			errs = append(errs, errors.New("agents.antigravity_manifest_base must be an https URL without credentials"))
		}
	}
	for name, v := range map[string]string{
		"idp.feishu_accounts_url": c.IDP.FeishuAccountsURL, "idp.feishu_open_url": c.IDP.FeishuOpenURL,
		"idp.dingtalk_login_url": c.IDP.DingTalkLoginURL, "idp.dingtalk_api_url": c.IDP.DingTalkAPIURL,
		"idp.wecom_login_url": c.IDP.WeComLoginURL, "idp.wecom_api_url": c.IDP.WeComAPIURL,
		"idp.wecom_open_url": c.IDP.WeComOpenURL,
	} {
		if v == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || u.Host == "" || (u.Scheme != "https" && (u.Scheme != "http" || c.Mode != ModeDevelopment)) {
			errs = append(errs, fmt.Errorf("%s must be an https URL", name))
		}
	}
	if c.Database.URL == "" {
		errs = append(errs, errors.New("database.url is required (OPENGENT_DATABASE__URL)"))
	}
	if err := c.Registry.validate(); err != nil {
		errs = append(errs, err)
	}
	if err := c.Runtime.validate(); err != nil {
		errs = append(errs, err)
	}
	if _, _, err := policy.ParsePrivateAllowlist(c.Targets.AllowedPrivateTargets); err != nil {
		errs = append(errs, fmt.Errorf("targets.allowed_private_targets: %w", err))
	}
	if err := c.Telemetry.validate(); err != nil {
		errs = append(errs, err)
	}
	if c.HTTP.Addr == "" {
		errs = append(errs, errors.New("http.addr is required"))
	}
	for _, u := range c.Auth.NativeRedirectURIs {
		if err := validateNativeRedirectURI(u); err != nil {
			errs = append(errs, fmt.Errorf("auth.native_redirect_uris: %w", err))
		}
	}
	if c.HTTP.MaxBodyBytes < 1<<10 {
		errs = append(errs, errors.New("http.max_body_bytes must be at least 1024"))
	}
	if c.HTTP.EnvPort < 0 || c.HTTP.EnvPort > 65535 {
		errs = append(errs, errors.New("http.env_port must be between 0 and 65535"))
	}
	if err := validateEnvironment(c.HTTP.EnvDomain, c.HTTP.EnvScheme, "http.env_scheme"); err != nil {
		errs = append(errs, err)
	}
	if err := validatePreviewDomain(c.HTTP.PreviewDomain, c.HTTP.EnvDomain); err != nil {
		errs = append(errs, err)
	}
	if c.Database.MaxConns <= 0 {
		errs = append(errs, errors.New("database.max_conns must be positive"))
	}
	for _, p := range c.HTTP.TrustedProxies {
		if net.ParseIP(p) == nil {
			if _, _, err := net.ParseCIDR(p); err != nil {
				errs = append(errs, fmt.Errorf("http.trusted_proxies: %q is not an IP or CIDR", p))
			}
		}
	}
	if _, err := secret.ParseMasterKey(c.Secrets.MasterKey); err != nil {
		errs = append(errs, err)
	}
	if _, err := c.Auth.SigningKeySeed(); err != nil {
		errs = append(errs, err)
	}
	a := c.Auth
	if a.AccessTokenTTL <= 0 || a.RefreshTokenTTL <= a.AccessTokenTTL {
		errs = append(errs, errors.New("auth: access_token_ttl must be positive and shorter than refresh_token_ttl"))
	}
	if a.LockoutThreshold <= 0 || a.LockoutDuration <= 0 || a.LoginRateLimit <= 0 || a.LoginRateWindow <= 0 || a.LoginEmailRateLimit < 0 || a.ServiceAccountRateLimit <= 0 || a.RefreshReuseGrace < 0 {
		errs = append(errs, errors.New("auth: lockout and rate limit settings must be positive"))
	}
	switch c.Cache.Driver {
	case "", "memory":
	case "redis":
		if c.Cache.RedisURL == "" {
			errs = append(errs, errors.New("cache.redis_url is required when cache.driver is redis"))
		}
	default:
		errs = append(errs, fmt.Errorf("cache.driver must be memory or redis, got %q", c.Cache.Driver))
	}
	if u, err := url.Parse(c.HTTP.PublicURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.HasSuffix(c.HTTP.PublicURL, "/") {
		errs = append(errs, errors.New("http.public_url must be an absolute http(s) URL without a trailing slash"))
	} else if c.HTTP.RequireDistinctEnvDomain && c.HTTP.EnvDomain != "" && EnvDomainSharesSite(c.HTTP.PublicURL, c.HTTP.EnvDomain) {
		errs = append(errs, errors.New("http.env_domain must use a distinct registrable domain from http.public_url when http.require_distinct_env_domain is enabled (PRD §7.7)"))
	}
	if (c.Tunnel.EnrollListenAddr != "" || c.Tunnel.ControlAddr != "") && (c.Tunnel.CACertFile == "" || c.Tunnel.CAKeyFile == "") {
		errs = append(errs, errors.New("tunnel.ca_cert_file and tunnel.ca_key_file are required when tunnel.enroll_listen_addr or tunnel.control_addr is set"))
	}
	if err := c.Tunnel.RelayEntry.validate(c.Tunnel.CredentialPublicAddr); err != nil {
		errs = append(errs, err)
	}
	if c.Lifecycle.Workers <= 0 || c.Lifecycle.EnsureTimeout <= 0 || c.Lifecycle.ReadyTimeout <= 0 || c.Lifecycle.StopGrace <= 0 ||
		c.Lifecycle.ScheduleTimeout <= 0 {
		errs = append(errs, errors.New("lifecycle: workers and timeouts must be positive"))
	} else if c.Lifecycle.ScheduleTimeout >= c.Lifecycle.EnsureTimeout {
		errs = append(errs, errors.New("lifecycle.schedule_timeout must be shorter than lifecycle.ensure_timeout: waiting for a pod to be scheduled counts towards starting it"))
	}
	if a := c.Lifecycle.MetricsListenAddr; a != "" {
		if _, _, err := net.SplitHostPort(a); err != nil {
			errs = append(errs, fmt.Errorf("lifecycle.metrics_listen_addr must be host:port: %w", err))
		}
	}
	if err := c.ObjectStore.validate(); err != nil {
		errs = append(errs, err)
	}
	if err := c.Sandbox.validate(); err != nil {
		errs = append(errs, err)
	}
	if !strings.Contains(c.Bootstrap.AdminEmail, "@") {
		errs = append(errs, errors.New("bootstrap.admin_email must be an email address"))
	}
	if c.ModelGateway.AttemptUnknownAfter < 5*time.Minute {
		errs = append(errs, errors.New("model_gateway.attempt_unknown_after must be at least 5m"))
	}
	if c.ModelGateway.PublicURL != "" {
		if err := validateModelPublicURL(c.ModelGateway.PublicURL, c.Mode == ModeDevelopment, c.HTTP.EnvDomain, c.HTTP.PreviewDomain,
			[]string{c.HTTP.PublicURL}); err != nil {
			errs = append(errs, err)
		}
	}
	if c.ModelGateway.ModelSyncInterval < time.Hour {
		errs = append(errs, errors.New("model_gateway.model_sync_interval must be at least 1h"))
	}
	if c.ModelProviders.AutoTestInterval < time.Hour {
		errs = append(errs, errors.New("model_providers.auto_test_interval must be at least 1h"))
	}
	if i := c.ModelGateway.BackendCostSyncInterval; i != 0 && (i < time.Hour || i > 24*time.Hour) {
		errs = append(errs, errors.New("model_gateway.backend_cost_sync_interval must be 0 (off) or between 1h and 24h"))
	}
	if !validPluginDigestMismatch(c.ModelGateway.PluginDigestMismatch) {
		errs = append(errs, errors.New("model_gateway.plugin_digest_mismatch must be fail or disable_plugin"))
	}
	for _, raw := range c.ModelGateway.BundledSub2APIURLs {
		if u, err := url.Parse(raw); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			errs = append(errs, fmt.Errorf("model_gateway.bundled_sub2api_urls: %q is not an http(s) URL", raw))
		}
	}
	switch c.Mode {
	case ModeDevelopment:
	case ModeProduction:
		if c.Auth.SigningKey == "" {
			errs = append(errs, errors.New("auth.signing_key is required in production mode (OPENGENT_AUTH__SIGNING_KEY)"))
		}
		if c.Bootstrap.AdminPassword == "" && c.Bootstrap.InitialPasswordFile == "" {
			errs = append(errs, errors.New("bootstrap.admin_password or bootstrap.initial_password_file is required in production mode"))
		}
		if c.Database.AppRole == "" {
			errs = append(errs, errAppRoleRequired)
		}
		if c.ImageBuild.Enabled && !c.ImageBuild.RequireSandboxedBuilders && !c.ImageBuild.AllowTenantBuilders {
			errs = append(errs, errors.New("image_build.require_sandboxed_builders may only be disabled in production for "+
				"single-tenant deployments (image_build.allow_tenant_builders=true)"))
		}
	default:
		errs = append(errs, fmt.Errorf("mode must be %q or %q, got %q", ModeProduction, ModeDevelopment, c.Mode))
	}
	return errors.Join(errs...)
}

func EnvDomainSharesSite(originOrURL, envDomain string) bool {
	u, err := url.Parse(strings.TrimSpace(originOrURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	env := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(envDomain)), "*."), "."), ".")
	if host == "" || env == "" {
		return false
	}
	if host == env || strings.HasSuffix(host, "."+env) || strings.HasSuffix(env, "."+host) {
		return true
	}
	if net.ParseIP(host) != nil || net.ParseIP(env) != nil {
		return false
	}
	siteA, errA := publicsuffix.EffectiveTLDPlusOne(host)
	siteB, errB := publicsuffix.EffectiveTLDPlusOne(env)
	return errA == nil && errB == nil && siteA == siteB
}

func validateEnvironment(domain, scheme, schemeKey string) error {
	if domain == "" {
		return nil
	}
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("%s must be http or https", schemeKey)
	}
	invalid := errors.New("http.env_domain must be a DNS name such as env.example.com (without scheme, port or leading dot)")
	if len(domain) > 253 {
		return invalid
	}
	for _, label := range strings.Split(domain, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return invalid
		}
		for _, c := range label {
			if c != '-' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
				return invalid
			}
		}
	}
	return nil
}

func validateNativeRedirectURI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return fmt.Errorf("%q is not an absolute URI", raw)
	}
	if u.Fragment != "" || u.RawQuery != "" {
		return fmt.Errorf("%q must not have a query or fragment", raw)
	}
	switch u.Scheme {
	case "https":
		return fmt.Errorf("%q: use a custom scheme or a loopback http address for desktop clients", raw)
	case "http":
		if h := u.Hostname(); h != "127.0.0.1" && h != "::1" {
			return fmt.Errorf("%q: http is only allowed on 127.0.0.1 or [::1]", raw)
		}
	}
	return nil
}

func validHostEntry(h string) bool {
	if h == "" || strings.ContainsAny(h, "/@?# ") {
		return false
	}
	host := h
	if hh, port, err := net.SplitHostPort(h); err == nil {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return false
		}
		host = hh
	}
	return host != "" && !strings.Contains(host, ":")
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (o ObjectStore) validate() error {
	if !o.Enabled() {
		return nil
	}
	var errs []error
	if strings.Contains(o.Endpoint, "://") || strings.Contains(o.Endpoint, "/") {
		errs = append(errs, errors.New("objectstore.endpoint must be host[:port] without a scheme or path (use objectstore.secure for https)"))
	}
	if o.Bucket == "" || o.AccessKey == "" || o.SecretKey == "" {
		errs = append(errs, errors.New("objectstore.bucket, objectstore.access_key and objectstore.secret_key are required when objectstore.endpoint is set"))
	}
	switch o.AddressingStyle {
	case AddressingAuto, AddressingPath, AddressingVirtual:
	default:
		errs = append(errs, fmt.Errorf("objectstore.addressing_style must be %q, %q or %q", AddressingAuto, AddressingPath, AddressingVirtual))
	}
	if o.PresignTTL < time.Minute || o.PresignTTL > 12*time.Hour {
		errs = append(errs, errors.New("objectstore.presign_ttl must be between 1m and 12h"))
	}
	return errors.Join(errs...)
}

func validateModelPublicURL(raw string, dev bool, env, preview string, reserved []string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && (u.Scheme != "http" || !dev)) || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("model_gateway.public_url must be an https URL with only a host, such as https://models.example.com (http only in development mode)")
	}
	host := strings.ToLower(u.Hostname())
	for _, d := range []string{env, preview} {
		d = strings.ToLower(strings.TrimPrefix(d, "."))
		if d != "" && (host == d || strings.HasSuffix(host, "."+d)) {
			return errors.New("model_gateway.public_url must not be under http.env_domain or http.preview_domain")
		}
	}
	for _, r := range reserved {
		ru, err := url.Parse(r)
		if err == nil && ru.Hostname() != "" && strings.EqualFold(ru.Hostname(), host) {
			return errors.New("model_gateway.public_url must use its own host, not the platform or console host")
		}
	}
	return nil
}

func ModelGatewayEndpoint(publicURL, path string) string {
	return strings.TrimSuffix(publicURL, "/") + path
}

func validatePreviewDomain(preview, env string) error {
	if preview == "" {
		return nil
	}
	if err := validateEnvironment(preview, "https", "http.preview_domain"); err != nil {
		return errors.New("http.preview_domain must be a DNS name such as preview.example.com (without scheme, port or leading dot)")
	}
	p, e := "."+strings.ToLower(preview), "."+strings.ToLower(env)
	if env != "" && (strings.HasSuffix(p, e) || strings.HasSuffix(e, p)) {
		return errors.New("http.preview_domain must not overlap http.env_domain")
	}
	return nil
}

func (r Registry) validate() error {
	var errs []error
	if r.TokenRateLimit < 0 || r.TokenAuthFailureLimit < 0 {
		errs = append(errs, errors.New("registry.token_rate_limit and registry.token_auth_failure_limit must not be negative"))
	}
	if !r.Enabled {
		return errors.Join(errs...)
	}
	if r.Host == "" || strings.ContainsAny(r.Host, "/ ") {
		errs = append(errs, errors.New("registry.host must be host[:port] when the registry is enabled"))
	}
	if !registryNamespace.MatchString(r.Namespace) {
		errs = append(errs, errors.New("registry.namespace must be lowercase path components"))
	}
	if r.Service == "" || r.Issuer == "" {
		errs = append(errs, errors.New("registry.service and registry.issuer are required"))
	}
	if r.TokenKeyFile == "" || r.TokenCertFile == "" {
		errs = append(errs, errors.New("registry.token_key_file and registry.token_cert_file are required"))
	}
	if r.URL != "" {
		if u, err := url.Parse(r.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, errors.New("registry.url must be an http(s) URL"))
		}
	}
	if r.PullTokenTTL < time.Minute || r.PullTokenTTL > time.Hour || r.RobotTokenTTL < time.Minute || r.RobotTokenTTL > time.Hour {
		errs = append(errs, errors.New("registry.pull_token_ttl and registry.robot_token_ttl must be between 1m and 1h"))
	}
	if r.RobotTTL < 24*time.Hour || r.RobotRotateBefore <= 0 || r.RobotRotateBefore >= r.RobotTTL {
		errs = append(errs, errors.New("registry.robot_ttl must be at least 24h and longer than registry.robot_rotate_before"))
	}
	return errors.Join(errs...)
}

var registryNamespace = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*$`)

func ParseIPOrCIDR(s string) (*net.IPNet, error) {
	if ip := net.ParseIP(s); ip != nil {
		bits := 128
		if ip.To4() != nil {
			ip, bits = ip.To4(), 32
		}
		return &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}, nil
	}
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		return nil, fmt.Errorf("%q is not an IP or CIDR", s)
	}
	return n, nil
}
