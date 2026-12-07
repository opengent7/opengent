// Package ids 生成带类型前缀的 ULID（AGENTS.md §3.3），例如 "ins_01j9…"。
//
// 新增资源类型时在 prefixes 中登记，未登记的前缀会在 New 时 panic（属于编程错误）。
package ids

import (
	"crypto/rand"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
)

// Kind 是资源类型。
type Kind string

// 已登记的资源类型。
const (
	// Tenant 标识租户。
	Tenant Kind = "tnt"
	// TenantDomain 标识租户验证的域名。
	TenantDomain Kind = "tdm"
	// Project 标识租户内的项目。
	Project Kind = "prj"
	// User 标识用户账号。
	User Kind = "usr"
	// Target 标识执行目标。
	Target Kind = "tgt"
	// Node 标识接入平台的节点。
	Node Kind = "nod"
	// Instance 标识成员私有实例。
	Instance Kind = "ins"
	// Snapshot 标识实例快照。
	Snapshot Kind = "snp"
	// Secret 标识托管密钥记录。
	Secret Kind = "sec"
	// Plan 标识平台套餐。
	Plan Kind = "pln"
	// ServiceAccount 标识服务账号及其对应用户记录。
	ServiceAccount Kind = "sa"
	// Skill 标识 Skill 条目。
	Skill Kind = "skl"
	// MCPServer 标识 MCP Server 条目。
	MCPServer Kind = "mcp"
	// MCPProxyRequest 标识远程 MCP Gateway 代理的单次请求元数据审计记录（D-126）。
	MCPProxyRequest Kind = "mrq"
	// Agent 标识 Agent 目录条目。
	Agent Kind = "agt"
	// Operation 标识异步操作。
	Operation Kind = "op"
	// Session 标识登录会话。
	Session Kind = "ses"
	// Invitation 标识成员邀请。
	Invitation Kind = "inv"
	// AuditLog 标识审计记录。
	AuditLog Kind = "aud"
	// Notification 标识站内通知。
	Notification Kind = "ntf"
	// AgentVersion 标识 Agent 版本。
	AgentVersion Kind = "agv"
	// RuntimeVersion 标识实例 Runtime 版本。
	RuntimeVersion Kind = "rtv"
	// RuntimeVerification identifies a platform Runtime verification report.
	RuntimeVerification Kind = "rvf"
	// RuntimeRollout is a platform Runtime release plan.
	RuntimeRollout Kind = "rlo"
	// EnvironmentRun 是发布命令为实例环境 ID 确认更换的运行标识（plan-client-instance-environment §6.2；就绪时运行标识
	// 是操作 ID）。
	EnvironmentRun Kind = "erun"
	// DesktopRelease 是桌面端版本。
	DesktopRelease Kind = "drl"
	// SSOProvider 标识租户单点登录配置。
	SSOProvider Kind = "sso"
	// RegistrationToken 是节点注册令牌。
	RegistrationToken Kind = "rgt"
	// InstanceTunnelToken 是实例主动隧道的引导令牌（M2 U3）。
	InstanceTunnelToken Kind = "itt"
	// ModelProvider 是模型供应商。
	ModelProvider Kind = "mdp"
	// GatewayTicket 是 Gateway 一次性票据（记录 ID，票据本身是不透明令牌）。
	GatewayTicket Kind = "gtk"
	// InstanceClass 是实例规格。
	InstanceClass Kind = "icl"
	// BrandAsset 是品牌素材（Logo 图片）。
	BrandAsset Kind = "ast"
	// LifecyclePolicy 是生命周期策略。
	LifecyclePolicy Kind = "lcp"
	// EgressRule 是出站规则；EgressRequest 是项目的出站放行申请。
	EgressRule Kind = "egr"
	// EgressRequest 标识等待审批的出站放行申请。
	EgressRequest Kind = "egq"
	// EgressBlock 是出站拦截记录。
	EgressBlock Kind = "egb"
	// ModelRequest 是模型请求账本中的一次请求（M6 L 阶段 0）。
	ModelRequest Kind = "lrq"
	// LLMUsageHourly 是模型请求的小时汇总。
	LLMUsageHourly Kind = "luh"
	// LLMAttempt 是模型网关一次请求中的一次上游尝试（M6 L 阶段 1，llm_attempts）。
	LLMAttempt Kind = "lat"
	// LLMBackendCost 是外部后端上报的一条实际费用（第 202 项，llm_backend_costs）。
	LLMBackendCost Kind = "lbc"
	// UsageRecord 是用量的小时汇总（M1b G7）。
	UsageRecord Kind = "usg"
	// SkillVersion、AgentPlugin、AgentPluginVersion 是 Skill 版本、Agent 插件及其版本（M1b S1）。
	SkillVersion Kind = "skv"
	// AgentPlugin 标识 Agent 插件条目。
	AgentPlugin Kind = "plg"
	// AgentPluginVersion 标识 Agent 插件的发布版本。
	AgentPluginVersion Kind = "plv"
	// SSHInstall 是平台经 SSH 代为安装 Node Agent 的一次执行（M4 S4）。
	SSHInstall Kind = "ssi"
	// APIToken 是个人 API Token（M5 A1）。
	APIToken Kind = "apt"
	// BreakGlassGrant 是受控访问授权（M5 B1）。
	BreakGlassGrant Kind = "bkg"
	// SignupRequest 是租户自助注册申请（M5 T4）。
	SignupRequest Kind = "sgr"
	// ConnectAssertion 是连接断言的 jti（M5 R9）。
	ConnectAssertion Kind = "asr"
	// PoolGrant 是平台资源池机器的分配（M6 R）。
	PoolGrant Kind = "pgr"
	// 模型网关（M6 L 阶段 1，plan-model-gateway-plugins.md §5）：自有供应商配置或外部连接、账户、模型目录条目、
	// 路由组、路由组成员与路由组发布版本。
	// ModelGatewayProvider 标识模型网关自有供应商配置或外部连接。
	ModelGatewayProvider Kind = "mgw"
	// ModelGatewayAccount 标识模型网关连接下的账户。
	ModelGatewayAccount Kind = "mga"
	// ModelCatalogEntry 标识模型目录条目。
	ModelCatalogEntry Kind = "mce"
	// ModelRouteGroup 标识模型路由组。
	ModelRouteGroup Kind = "mrg"
	// ModelRouteMember 标识模型路由组成员。
	ModelRouteMember Kind = "mrm"
	// ModelRouteRevision 标识模型路由组的发布版本。
	ModelRouteRevision Kind = "mrr"
	// ModelGatewayPlugin 是模型网关插件目录中的一个插件（plan §6.1；平台级，ID 在迁移中固定，见 domain.GatewayPluginIDs）。
	ModelGatewayPlugin Kind = "mgp"
	// ModelGatewayPolicy 标识租户级模型网关声明式策略规则（D-127）。
	ModelGatewayPolicy Kind = "mgpol"
	// ModelGatewayManagedRef 是 OpenGent 在外部后端上托管的对象（托管轮换的推理 Key，PR E.7）。
	ModelGatewayManagedRef Kind = "mkr"
	// ModelVirtualKey 是实例外调用方的模型网关虚拟 Key（plan §5.3，P1）：ID 是令牌 ogvk.<id>.<secret> 中非秘密的定位值；
	// ModelVirtualKeyEvent 是它的签发、轮换、吊销与拒绝事件（只追加）。
	ModelVirtualKey Kind = "mvk"
	// ModelVirtualKeyEvent 标识虚拟 Key 的只追加审计事件。
	ModelVirtualKeyEvent Kind = "mve"
	// ModelContinuation 是模型网关有状态 continuation 的绑定（Responses 的 previous_response_id → 连接、账户与发布版本，plan §5.2）。
	ModelContinuation Kind = "mcb"
	// 自定义镜像（PRD §9.6，D-081）：镜像定义、构建与平台仓库的机器人凭据。修订以（镜像，修订号）标识，没有单独的 ID。
	// CustomImage 标识自定义镜像定义。
	CustomImage Kind = "cim"
	// CustomImageBuild 标识自定义镜像的一次构建。
	CustomImageBuild Kind = "cib"
	// RegistryRobotCredential 标识平台镜像仓库的机器人凭据记录。
	RegistryRobotCredential Kind = "rrc"
	// RelayCertRenewal 是公网中继证书的续期申请（D-080；确认事项 49 的人工确认模式）。平台级，不属于任何租户。
	RelayCertRenewal Kind = "rcr"
	// AgentArtifact 是 Agent 版本在某个平台上的制品（PRD §9.3，plan-execution-runtime.md 6.1）。平台级，不属于任何租户。
	AgentArtifact Kind = "aga"
)

// PoolTenant 是平台资源池的保留系统租户（M6 R）：资源池机器记在它名下，它不能有成员与项目。
// 与迁移中的 app_pool_tenant() 一致。
const PoolTenant = "tnt_0000000000000000000000000p"

var prefixes = map[Kind]bool{
	TenantDomain: true, Tenant: true, Project: true, User: true, Target: true, Node: true, Instance: true,
	Snapshot: true, Secret: true, Plan: true, ServiceAccount: true, Skill: true, MCPServer: true, MCPProxyRequest: true,
	Agent: true, Operation: true, Session: true, Invitation: true, AuditLog: true, Notification: true,
	AgentVersion: true, RuntimeVersion: true, DesktopRelease: true, SSOProvider: true, RegistrationToken: true, InstanceTunnelToken: true, ModelProvider: true, GatewayTicket: true, InstanceClass: true,
	BrandAsset: true, LifecyclePolicy: true, EgressRule: true, EgressRequest: true, EgressBlock: true, UsageRecord: true, ModelRequest: true, LLMUsageHourly: true, LLMAttempt: true, LLMBackendCost: true, SkillVersion: true, AgentPlugin: true, AgentPluginVersion: true,
	SSHInstall: true, APIToken: true, BreakGlassGrant: true, SignupRequest: true, ConnectAssertion: true, RuntimeRollout: true, RuntimeVerification: true, PoolGrant: true,
	ModelGatewayProvider: true, ModelGatewayAccount: true, ModelCatalogEntry: true, ModelRouteGroup: true, ModelRouteMember: true,
	ModelRouteRevision: true, ModelGatewayPlugin: true, ModelGatewayPolicy: true, ModelGatewayManagedRef: true, ModelVirtualKey: true, ModelVirtualKeyEvent: true, ModelContinuation: true, CustomImage: true, CustomImageBuild: true, RegistryRobotCredential: true,
	RelayCertRenewal: true, AgentArtifact: true, EnvironmentRun: true,
}

var (
	ulidMu      sync.Mutex
	ulidEntropy = ulid.Monotonic(rand.Reader, 0)
)

// New 生成指定类型的新 ID。ULID 部分为小写，便于在子域名中使用；同一毫秒内按 ULID 单调递增，避免同毫秒乱序比较歧义（D-126）。
func New(kind Kind) string {
	if !prefixes[kind] {
		panic(fmt.Sprintf("ids: unregistered kind %q", kind))
	}
	ulidMu.Lock()
	id := ulid.MustNew(ulid.Timestamp(time.Now()), ulidEntropy)
	ulidMu.Unlock()
	return string(kind) + "_" + strings.ToLower(id.String())
}

// Valid 判断 s 是否为指定类型的合法 ID。
func Valid(kind Kind, s string) bool {
	prefix := string(kind) + "_"
	if !strings.HasPrefix(s, prefix) {
		return false
	}
	_, err := ulid.ParseStrict(strings.ToUpper(strings.TrimPrefix(s, prefix)))
	return err == nil
}

// IsServiceAccount 报告用户 ID 是否属于服务账号：服务账号对应的用户记录与服务账号同 ID（M5 A2）。
func IsServiceAccount(userID string) bool {
	return strings.HasPrefix(userID, string(ServiceAccount)+"_")
}
