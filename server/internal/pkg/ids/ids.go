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
	Tenant                         Kind = "tnt"
	TenantDomain                   Kind = "tdm"
	Project                        Kind = "prj"
	User                           Kind = "usr"
	Target                         Kind = "tgt"
	Node                           Kind = "nod"
	Instance                       Kind = "ins"
	Snapshot                       Kind = "snp"
	Secret                         Kind = "sec"
	Plan                           Kind = "pln"
	ServiceAccount                 Kind = "sa"
	Skill                          Kind = "skl"
	MCPServer                      Kind = "mcp"
	MCPProxyRequest                Kind = "mrq"
	Agent                          Kind = "agt"
	Operation                      Kind = "op"
	Session                        Kind = "ses"
	Invitation                     Kind = "inv"
	AuditLog                       Kind = "aud"
	Notification                   Kind = "ntf"
	AgentVersion                   Kind = "agv"
	RuntimeVersion                 Kind = "rtv"
	RuntimeVerification            Kind = "rvf"
	RuntimeRollout                 Kind = "rlo"
	EnvironmentRun                 Kind = "erun"
	DesktopRelease                 Kind = "drl"
	SSOProvider                    Kind = "sso"
	RegistrationToken              Kind = "rgt"
	InstanceTunnelToken            Kind = "itt"
	ModelProvider                  Kind = "mdp"
	GatewayTicket                  Kind = "gtk"
	InstanceClass                  Kind = "icl"
	BrandAsset                     Kind = "ast"
	LifecyclePolicy                Kind = "lcp"
	EgressRule                     Kind = "egr"
	EgressRequest                  Kind = "egq"
	EgressBlock                    Kind = "egb"
	ModelRequest                   Kind = "lrq"
	LLMUsageHourly                 Kind = "luh"
	LLMAttempt                     Kind = "lat"
	LLMBackendCost                 Kind = "lbc"
	UsageRecord                    Kind = "usg"
	SkillVersion                   Kind = "skv"
	AgentPlugin                    Kind = "plg"
	AgentPluginVersion             Kind = "plv"
	SSHInstall                     Kind = "ssi"
	APIToken                       Kind = "apt"
	BreakGlassGrant                Kind = "bkg"
	SignupRequest                  Kind = "sgr"
	ConnectAssertion               Kind = "asr"
	PoolGrant                      Kind = "pgr"
	ModelGatewayProvider           Kind = "mgw"
	ModelGatewayAccount            Kind = "mga"
	ModelGatewaySignin             Kind = "mgs"
	ModelCatalogEntry              Kind = "mce"
	ModelRouteGroup                Kind = "mrg"
	ModelRouteMember               Kind = "mrm"
	ModelRouteRevision             Kind = "mrr"
	ModelGatewayPlugin             Kind = "mgp"
	ModelGatewayPolicy             Kind = "mgpol"
	ModelGatewayManagedRef         Kind = "mkr"
	ModelVirtualKey                Kind = "mvk"
	ModelVirtualKeyEvent           Kind = "mve"
	ModelContinuation              Kind = "mcb"
	CustomImage                    Kind = "cim"
	CustomImageBuild               Kind = "cib"
	RegistryRobotCredential        Kind = "rrc"
	RelayCertRenewal               Kind = "rcr"
	AgentArtifact                  Kind = "aga"
	CLIOverride                    Kind = "clo"
	ProviderRequest                Kind = "pvq"
	Instruction                    Kind = "ist"
	Subagent                       Kind = "sag"
	AlertChannel                   Kind = "alc"
	AlertDelivery                  Kind = "ald"
	OTLPExporter                   Kind = "otl"
	ProviderPlugin                 Kind = "mpp"
	EphemeralLease                 Kind = "epl"
	SnapshotRestoreGrant           Kind = "srg"
	PluginEvalApproval             Kind = "pea"
	EvalSuite                      Kind = "evs"
	EvalRun                        Kind = "evr"
	EvalTrial                      Kind = "evt"
	EvalTrialPayload               Kind = "evp"
	EvalRecordedFixture            Kind = "evf"
	Placement                      Kind = "plm"
	PlacementTransition            Kind = "trp"
	OrphanCleanup                  Kind = "ocl"
	TargetMigration                Kind = "mig"
	NodeMigrationLease             Kind = "nml"
	TargetSandboxCredentialVersion Kind = "tcv"
)

const PoolTenant = "tnt_0000000000000000000000000p"

var prefixes = map[Kind]bool{
	TenantDomain: true, Tenant: true, Project: true, User: true, Target: true, Node: true, Instance: true,
	Snapshot: true, Secret: true, Plan: true, ServiceAccount: true, Skill: true, MCPServer: true, MCPProxyRequest: true,
	Agent: true, Operation: true, Session: true, Invitation: true, AuditLog: true, Notification: true,
	AgentVersion: true, RuntimeVersion: true, DesktopRelease: true, SSOProvider: true, RegistrationToken: true, InstanceTunnelToken: true, ModelProvider: true, GatewayTicket: true, InstanceClass: true,
	BrandAsset: true, LifecyclePolicy: true, EgressRule: true, EgressRequest: true, EgressBlock: true, UsageRecord: true, ModelRequest: true, LLMUsageHourly: true, LLMAttempt: true, LLMBackendCost: true, SkillVersion: true, AgentPlugin: true, AgentPluginVersion: true,
	SSHInstall: true, APIToken: true, BreakGlassGrant: true, SignupRequest: true, ConnectAssertion: true, RuntimeRollout: true, RuntimeVerification: true, PoolGrant: true,
	ModelGatewayProvider: true, ModelGatewayAccount: true, ModelGatewaySignin: true, ModelCatalogEntry: true, ModelRouteGroup: true, ModelRouteMember: true,
	ModelRouteRevision: true, ModelGatewayPlugin: true, ModelGatewayPolicy: true, ModelGatewayManagedRef: true, ModelVirtualKey: true, ModelVirtualKeyEvent: true, ModelContinuation: true, CustomImage: true, CustomImageBuild: true, RegistryRobotCredential: true,
	RelayCertRenewal: true, AgentArtifact: true, CLIOverride: true, ProviderRequest: true, EnvironmentRun: true,
	Instruction: true, Subagent: true, AlertChannel: true, AlertDelivery: true, OTLPExporter: true, ProviderPlugin: true,
	EphemeralLease: true, SnapshotRestoreGrant: true, PluginEvalApproval: true, EvalSuite: true, EvalRun: true, EvalTrial: true, EvalTrialPayload: true, EvalRecordedFixture: true,
	Placement: true, PlacementTransition: true, OrphanCleanup: true, TargetMigration: true, NodeMigrationLease: true, TargetSandboxCredentialVersion: true,
}

var (
	ulidMu      sync.Mutex
	ulidEntropy = ulid.Monotonic(rand.Reader, 0)
)

func New(kind Kind) string {
	if !prefixes[kind] {
		panic(fmt.Sprintf("ids: unregistered kind %q", kind))
	}
	ulidMu.Lock()
	id := ulid.MustNew(ulid.Timestamp(time.Now()), ulidEntropy)
	ulidMu.Unlock()
	return string(kind) + "_" + strings.ToLower(id.String())
}

var crockfordValid = func() (t [256]bool) {
	for _, c := range "0123456789ABCDEFGHJKMNPQRSTVWXYZabcdefghjkmnpqrstvwxyz" {
		t[c] = true
	}
	return t
}()

func Valid(kind Kind, s string) bool {
	klen := len(kind)
	if len(s) != klen+1+ulid.EncodedSize || s[klen] != '_' || s[:klen] != string(kind) {
		return false
	}
	u := s[klen+1:]
	if u[0] < '0' || u[0] > '7' {
		return false
	}
	for i := 1; i < ulid.EncodedSize; i++ {
		if !crockfordValid[u[i]] {
			return false
		}
	}
	return true
}

func IsServiceAccount(userID string) bool {
	return strings.HasPrefix(userID, string(ServiceAccount)+"_")
}
