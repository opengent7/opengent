package ids

import (
	"crypto/rand"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
)

type Kind string

const (
	Tenant               Kind = "tnt"
	TenantDomain         Kind = "tdm"
	Project              Kind = "prj"
	User                 Kind = "usr"
	Target               Kind = "tgt"
	Node                 Kind = "nod"
	Instance             Kind = "ins"
	Snapshot             Kind = "snp"
	Secret               Kind = "sec"
	Plan                 Kind = "pln"
	ServiceAccount       Kind = "sa"
	Skill                Kind = "skl"
	MCPServer            Kind = "mcp"
	MCPProxyRequest      Kind = "mrq"
	Agent                Kind = "agt"
	Operation            Kind = "op"
	Session              Kind = "ses"
	Invitation           Kind = "inv"
	AuditLog             Kind = "aud"
	Notification         Kind = "ntf"
	AgentVersion         Kind = "agv"
	RuntimeVersion       Kind = "rtv"
	RuntimeVerification  Kind = "rvf"
	RuntimeRollout       Kind = "rlo"
	EnvironmentRun       Kind = "erun"
	DesktopRelease       Kind = "drl"
	SSOProvider          Kind = "sso"
	RegistrationToken    Kind = "rgt"
	InstanceTunnelToken  Kind = "itt"
	ModelProvider        Kind = "mdp"
	GatewayTicket        Kind = "gtk"
	InstanceClass        Kind = "icl"
	BrandAsset           Kind = "ast"
	LifecyclePolicy      Kind = "lcp"
	EgressRule           Kind = "egr"
	EgressRequest        Kind = "egq"
	EgressBlock          Kind = "egb"
	ModelRequest         Kind = "lrq"
	LLMUsageHourly       Kind = "luh"
	LLMAttempt           Kind = "lat"
	LLMBackendCost       Kind = "lbc"
	UsageRecord          Kind = "usg"
	SkillVersion         Kind = "skv"
	AgentPlugin          Kind = "plg"
	AgentPluginVersion   Kind = "plv"
	SSHInstall           Kind = "ssi"
	APIToken             Kind = "apt"
	BreakGlassGrant      Kind = "bkg"
	SignupRequest        Kind = "sgr"
	ConnectAssertion     Kind = "asr"
	PoolGrant            Kind = "pgr"
	ModelGatewayProvider Kind = "mgw"
	ModelGatewayAccount  Kind = "mga"
	ModelCatalogEntry    Kind = "mce"
	ModelRouteGroup      Kind = "mrg"
	ModelRouteMember     Kind = "mrm"
	ModelRouteRevision   Kind = "mrr"
	// ID 在迁移中固定，见 domain.GatewayPluginIDs。
	ModelGatewayPlugin      Kind = "mgp"
	ModelGatewayPolicy      Kind = "mgpol"
	ModelGatewayManagedRef  Kind = "mkr"
	ModelVirtualKey         Kind = "mvk"
	ModelVirtualKeyEvent    Kind = "mve"
	ModelContinuation       Kind = "mcb"
	CustomImage             Kind = "cim"
	CustomImageBuild        Kind = "cib"
	RegistryRobotCredential Kind = "rrc"
	RelayCertRenewal        Kind = "rcr"
	AgentArtifact           Kind = "aga"
)

// 平台资源池保留系统租户，须与迁移中的 app_pool_tenant() 一致。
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

// 小写 ULID（兼容子域名），同毫秒内单调递增。
func New(kind Kind) string {
	if !prefixes[kind] {
		panic(fmt.Sprintf("ids: unregistered kind %q", kind))
	}
	ulidMu.Lock()
	id := ulid.MustNew(ulid.Timestamp(time.Now()), ulidEntropy)
	ulidMu.Unlock()
	return string(kind) + "_" + strings.ToLower(id.String())
}

func Valid(kind Kind, s string) bool {
	prefix := string(kind) + "_"
	if !strings.HasPrefix(s, prefix) {
		return false
	}
	_, err := ulid.ParseStrict(strings.ToUpper(strings.TrimPrefix(s, prefix)))
	return err == nil
}

func IsServiceAccount(userID string) bool {
	return strings.HasPrefix(userID, string(ServiceAccount)+"_")
}
