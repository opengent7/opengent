//go:generate go test -run "^TestOpsCatalogGen$" -update

package main

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/opengent7/opengent/server/internal/http/actionpath"
	"github.com/opengent7/opengent/server/internal/http/gen"
)

type opsPlane string

const (
	planePlatform opsPlane = "platform"
	planeTenant   opsPlane = "tenant"
)

type riskLevel string

const (
	riskRead  riskLevel = "read"
	riskWrite riskLevel = "write"
	riskHigh  riskLevel = "high"
)

type tenantBinding int

const (
	tenantBindNone tenantBinding = iota
	tenantBindHeader
	tenantBindPath
	tenantBindPool
)

type paramSpec struct {
	Name        string
	In          string
	Required    bool
	Type        string
	Format      string
	Enum        []any
	Description string
}

type opSpec struct {
	ID                  string
	Plane               opsPlane
	Domain              string
	Method              string
	Path                string
	Summary             string
	Description         string
	Risk                riskLevel
	TenantBind          tenantBinding
	Idempotent          bool
	SessionOnly         bool
	Public              bool
	Streaming           bool
	RequestContentType  string
	ResponseContentType string
	PathParams          []paramSpec
	QueryParams         []paramSpec
	HasPagination       bool
	RequestSchema       *openapi3.SchemaRef
	RequestExample      any
}

type opsCatalog struct {
	platform     map[string]opSpec
	tenant       map[string]opSpec
	unclassified []string
}

func (c *opsCatalog) byPlane(p opsPlane) map[string]opSpec {
	if p == planePlatform {
		return c.platform
	}
	return c.tenant
}

var domainDescriptions = map[opsPlane]map[string]string{
	planePlatform: {
		"overview":              "Platform KPI overview and health checks",
		"tenants":               "Tenant lifecycle, plans, export, and super-admin view audit",
		"plans":                 "Platform subscription plans and default quota templates",
		"signup-requests":       "Self-service signup request review (approve / reject)",
		"projects":              "Cross-tenant project directory search",
		"users":                 "Cross-tenant user directory search",
		"pool":                  "Platform shared machine pool (targets, nodes, and tenant/plan grants)",
		"runtimes":              "Runtime versions, verification runs, and canary rollouts",
		"agents":                "Global Agent catalog, versions, and artifacts",
		"model-gateway-plugins": "Platform model gateway plugin allow/deny, defaults, and global settings",
		"image-builds":          "Platform-wide custom image build queue and global build settings",
		"relay":                 "Relay global settings and relay certificate renewal approvals",
		"settings":              "System settings, secret env allowlist, instance logs, sandbox, and brand assets",
		"desktop-releases":      "Desktop client release catalog and channel update policies",
		"audit":                 "Platform-level audit logs",
	},
	planeTenant: {
		"overview":               "Tenant overview, profile, system status, plans, and data export",
		"projects":               "Projects, project images, and project membership",
		"members":                "Tenant members and email invitations",
		"targets":                "Execution targets (Docker/K8s/SSH/Sandbox), credentials, registration tokens, and nodes",
		"instances":              "Instances, lifecycle actions, logs/events, snapshots, and async operations",
		"instance-classes":       "Instance compute resource classes",
		"agents":                 "Tenant agent switches, package policy, and published runtime/agent catalog",
		"capabilities":           "Skills, MCP servers, agent plugins, assignments, and instance capability bindings",
		"secrets":                "Encrypted secrets (write-only) and instance secret bindings",
		"egress":                 "Egress allowlist rules, presets, member requests, and block logs",
		"lifecycle":              "Idle/hibernate/reclaim lifecycle policies and effective merged view",
		"quotas":                 "Tenant, member-default, project, and per-member quotas",
		"custom-images":          "Custom images, revisions/approvals, builds, vulnerability scans, and build logs",
		"model-providers":        "Legacy / direct model providers and credential substitution settings",
		"model-gateway":          "Model gateway providers, presets, accounts, model catalog, sync, reconciliation, and plugins",
		"model-gateway-policies": "Model gateway declarative policy rules and dry-run evaluation",
		"model-route-groups":     "Model route groups, revisions, health, cooldowns, and publishing",
		"model-virtual-keys":     "Model gateway virtual keys (tenant governance and caller keys)",
		"agent-eval":             "AgentEval suites, 3-level capture gates, A/B runs, trials, decrypted payloads, and recorded fixtures",
		"service-accounts":       "Tenant service accounts and API keys (writes require interactive session)",
		"break-glass":            "Break-glass grants (writes/connect require interactive session) and instance shares",
		"settings":               "Tenant branding, security/image policies, SSO/OIDC, and verified domains",
		"usage":                  "Compute usage and LLM token/cost reports (including CSV exports)",
		"audit":                  "Tenant audit logs",
		"events":                 "Tenant SSE event stream",
	},
}

var sessionOnlyOps = map[string]bool{
	"listMySessions":                    true,
	"listMyAPITokens":                   true,
	"createMyAPIToken":                  true,
	"revokeMyAPIToken":                  true,
	"changeMyPassword":                  true,
	"logout":                            true,
	"revokeMySession":                   true,
	"createNativeAuthorization":         true,
	"connectInstance":                   true,
	"revokeInstanceSessions":            true,
	"transferInstance":                  true,
	"createServiceAccount":              true,
	"updateServiceAccount":              true,
	"createServiceAccountKey":           true,
	"revokeServiceAccountKey":           true,
	"createBreakGlassGrant":             true,
	"approveBreakGlassGrant":            true,
	"denyBreakGlassGrant":               true,
	"revokeBreakGlassGrant":             true,
	"connectBreakGlassGrant":            true,
	"createTenant":                      true,
	"deleteTenant":                      true,
	"updatePlan":                        true,
	"approveSignupRequest":              true,
	"rejectSignupRequest":               true,
	"updateSystemSettings":              true,
	"updateSecretEnvSettings":           true,
	"updateInstanceLogSettings":         true,
	"updateModelGatewaySettings":        true,
	"updatePlatformProviderPolicy":      true,
	"updatePlatformT3Policy":            true,
	"updateAgentPackageSettings":        true,
	"updateImageBuildSettings":          true,
	"updateRelaySettings":               true,
	"updateRuntimeRegistrationSettings": true,
	"updateRuntimeVerificationSettings": true,
	"updateSandboxDriverSettings":       true,
	"updateMultiCloudRollout":           true,
	"resolveMultiCloudTransition":       true,
	"clearMultiCloudFreshCreateGrant":   true,
	"destroyTargetReclaimablePlacement": true,
	"updateSandboxInstanceSettings":     true,
	"updateDesktopReleasePolicy":        true,
	"rollbackRuntimeRollout":            true,
	"inviteTenantMember":                true,
	"updateTenantMember":                true,
	"disableTenantMember":               true,
	"revokeInvitation":                  true,
	"putTenantSSO":                      true,
	"testTenantSSO":                     true,
	"testTenantSSODraft":                true,
	"setTenantSecurityPolicy":           true,
	"updateTenantT3Policy":              true,
	"createTenantDomain":                true,
	"updateTenantDomain":                true,
	"verifyTenantDomain":                true,
	"deleteTenantDomain":                true,
	"createSSHInstall":                  true,
	"createMcpConnection":               true,
	"openInstanceIde":                   true,
	"createGatewayTicket":               true,
	"openInstancePreview":               true,
	"createInstanceShare":               true,
}

var cliSessionBearerAllowedOps = map[string]bool{
	"updateMultiCloudRollout":           true,
	"resolveMultiCloudTransition":       true,
	"clearMultiCloudFreshCreateGrant":   true,
	"destroyTargetReclaimablePlacement": true,
}

var highRiskOps = map[string]bool{
	"suspendTenant":                            true,
	"deleteTenant":                             true,
	"restoreTenant":                            true,
	"setTenantPlan":                            true,
	"updatePlan":                               true,
	"blockRuntime":                             true,
	"deprecateRuntime":                         true,
	"setDefaultRuntime":                        true,
	"promoteRuntimeRollout":                    true,
	"cancelRuntimeRollout":                     true,
	"rollbackRuntimeRollout":                   true,
	"blockAgentVersion":                        true,
	"deprecateAgentVersion":                    true,
	"updateAgent":                              true,
	"denyModelGatewayPlugin":                   true,
	"setModelGatewayPluginTenantDefault":       true,
	"setModelGatewayPluginDedicatedManagement": true,
	"updateModelGatewaySettings":               true,
	"deletePoolTarget":                         true,
	"deletePoolTargetNode":                     true,
	"drainPoolNode":                            true,
	"deletePoolGrant":                          true,
	"updateSystemSettings":                     true,
	"updateSecretEnvSettings":                  true,
	"updateInstanceLogSettings":                true,
	"updateSandboxInstanceSettings":            true,
	"updateSandboxDriverSettings":              true,
	"updateMultiCloudRollout":                  true,
	"resolveMultiCloudTransition":              true,
	"clearMultiCloudFreshCreateGrant":          true,
	"updateAgentPackageSettings":               true,
	"updateRuntimeRegistrationSettings":        true,
	"updateRuntimeVerificationSettings":        true,
	"createRuntimeCliOverride":                 true,
	"blockRuntimeCliOverride":                  true,
	"deleteRuntimeCliOverride":                 true,
	"updatePlatformProviderPolicy":             true,
	"updateImageBuildSettings":                 true,
	"updateRelaySettings":                      true,
	"updateDesktopReleasePolicy":               true,
	"changeTenantPlan":                         true,
	"setTenantSecurityPolicy":                  true,
	"setTenantImagePolicy":                     true,
	"putTenantSSO":                             true,
	"deleteTenantDomain":                       true,
	"deleteProject":                            true,
	"archiveProject":                           true,
	"disableTenantMember":                      true,
	"removeProjectMember":                      true,
	"deleteTarget":                             true,
	"deleteTargetNode":                         true,
	"drainNode":                                true,
	"setTargetVisibility":                      true,
	"setTargetK8sCredential":                   true,
	"setTargetSandboxCredential":               true,
	"reapplyTargetSandboxEgress":               true,
	"destroyTargetReclaimablePlacement":        true,
	"deleteInstance":                           true,
	"migrateInstanceTarget":                    true,
	"rebuildInstance":                          true,
	"restoreInstance":                          true,
	"archiveInstance":                          true,
	"transferInstance":                         true,
	"createInstanceShare":                      true,
	"revokeInstanceSessions":                   true,
	"deleteInstanceSnapshot":                   true,
	"deleteInstanceClass":                      true,
	"deleteSecret":                             true,
	"deleteSkill":                              true,
	"deleteMcpServer":                          true,
	"deleteAgentPlugin":                        true,
	"deleteEgressRule":                         true,
	"setEgressPreset":                          true,
	"deleteLifecyclePolicy":                    true,
	"deleteCustomImage":                        true,
	"deprecateCustomImage":                     true,
	"cancelCustomImageBuild":                   true,
	"waiveCustomImageBuildScan":                true,
	"deleteModelProvider":                      true,
	"updateModelProviderSettings":              true,
	"deleteModelGatewayProvider":               true,
	"deleteModelGatewayAccount":                true,
	"deleteModelCatalogEntry":                  true,
	"rotateModelGatewayProviderInferenceKey":   true,
	"disableModelGatewayPlugin":                true,
	"deleteModelGatewayPolicy":                 true,
	"deleteModelRouteGroup":                    true,
	"publishModelRouteGroup":                   true,
	"revokeModelVirtualKey":                    true,
	"revokeMyModelKey":                         true,
	"rotateMyModelKey":                         true,
	"updateTenantAgent":                        true,
	"updateTenantProvider":                     true,
	"approveProviderRequest":                   true,
	"rejectProviderRequest":                    true,
	"updateTenantAgentPackagePolicy":           true,
	"setMemberQuotaDefaults":                   true,
	"setProjectQuota":                          true,
	"setMemberQuota":                           true,
}

var poolTargetAliases = map[string]string{
	"listTargets":             "listPoolTargets",
	"createTarget":            "createPoolTarget",
	"getTarget":               "getPoolTarget",
	"updateTarget":            "updatePoolTarget",
	"deleteTarget":            "deletePoolTarget",
	"createRegistrationToken": "createPoolRegistrationToken",
	"listTargetNodes":         "listPoolTargetNodes",
	"deleteTargetNode":        "deletePoolTargetNode",
	"cordonNode":              "cordonPoolNode",
	"uncordonNode":            "uncordonPoolNode",
	"drainNode":               "drainPoolNode",
}

var nonAdminTags = map[string]bool{
	"auth":        true,
	"invitations": true,
	"me":          true,
	"registry":    true,
}

var (
	loadOpsCatalog = sync.OnceValues(buildOpsCatalog)

	openAPISpecMu  sync.Mutex
	openAPISpecDoc *openapi3.T
	openAPISpecErr error
	openAPISpecSet bool
)

func loadOpenAPISpec() (*openapi3.T, error) {
	openAPISpecMu.Lock()
	defer openAPISpecMu.Unlock()
	if !openAPISpecSet {
		openAPISpecDoc, openAPISpecErr = gen.GetSpec()
		openAPISpecSet = true
	}
	return openAPISpecDoc, openAPISpecErr
}

func resetOpenAPISpecCache() {
	openAPISpecMu.Lock()
	openAPISpecDoc = nil
	openAPISpecErr = nil
	openAPISpecSet = false
	openAPISpecMu.Unlock()
}

func buildOpsCatalog() (*opsCatalog, error) {
	cat := &opsCatalog{
		platform: make(map[string]opSpec, len(generatedPlatformOps)),
		tenant:   make(map[string]opSpec, len(generatedTenantOps)),
	}
	for _, op := range generatedPlatformOps {
		cat.platform[op.ID] = op
	}
	for _, op := range generatedTenantOps {
		cat.tenant[op.ID] = op
	}
	return cat, nil
}

func buildOpsCatalogFromSpec(spec *openapi3.T) *opsCatalog {
	cat := &opsCatalog{
		platform: map[string]opSpec{},
		tenant:   map[string]opSpec{},
	}

	paths := make([]string, 0, len(spec.Paths.Map()))
	for p := range spec.Paths.Map() {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	for _, rawPath := range paths {
		item := spec.Paths.Find(rawPath)
		if item == nil {
			continue
		}
		extPath := actionpath.ToExternal(rawPath)
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			op := item.GetOperation(method)
			if op == nil || op.OperationID == "" {
				continue
			}
			opID := lowerFirst(op.OperationID)
			tag := ""
			if len(op.Tags) > 0 {
				tag = op.Tags[0]
			}
			base := extractOpSpec(spec, opID, method, extPath, item, op)

			if nonAdminTags[tag] || opID == "getBrandAsset" || opID == "getPublicBranding" {
				continue
			}

			placed := false
			for _, placement := range classifyOp(opID, tag, base.TenantBind) {
				entry := base
				entry.Plane = placement.plane
				entry.Domain = placement.domain
				if placement.alias != "" {
					entry.ID = placement.alias
				}
				if placement.overrideBind != 0 {
					entry.TenantBind = placement.overrideBind
				}
				entry.Risk = computeRisk(entry.ID, entry.Method)
				cat.byPlane(entry.Plane)[entry.ID] = entry
				placed = true
			}
			if !placed {
				cat.unclassified = append(cat.unclassified, fmt.Sprintf("%s (%s %s tag=%s)", opID, method, extPath, tag))
			}
		}
	}
	sort.Strings(cat.unclassified)
	return cat
}

func describeOpRequest(op opSpec) (*describedField, any, error) {
	if op.RequestContentType == "" && op.RequestSchema == nil && op.RequestExample == nil {
		return nil, nil, nil
	}
	spec, err := loadOpenAPISpec()
	if err != nil {
		return nil, nil, err
	}
	schemaRef := op.RequestSchema
	example := op.RequestExample
	if schemaRef == nil && example == nil && spec.Paths != nil {
		if item := spec.Paths.Find(actionpath.ToInternal(op.Path)); item != nil {
			if rawOp := item.GetOperation(op.Method); rawOp != nil && rawOp.RequestBody != nil {
				if rb := resolveRequestBodyRef(spec, rawOp.RequestBody); rb != nil && len(rb.Content) > 0 {
					mt := rb.Content[op.RequestContentType]
					if mt == nil {
						mt = rb.Content[pickContentType(rb.Content)]
					}
					if mt != nil {
						schemaRef = mt.Schema
						example = extractMediaExample(mt)
					}
				}
			}
		}
	}
	var schema *describedField
	if schemaRef != nil {
		schema = describeSchema(spec, schemaRef, 4)
	}
	return schema, example, nil
}

func extractMediaExample(mt *openapi3.MediaType) any {
	if mt == nil {
		return nil
	}
	if mt.Example != nil {
		return mt.Example
	}
	if len(mt.Examples) == 0 {
		return nil
	}
	keys := make([]string, 0, len(mt.Examples))
	for k := range mt.Examples {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		ex := mt.Examples[k]
		if ex != nil && ex.Value != nil && ex.Value.Value != nil {
			return ex.Value.Value
		}
	}
	return nil
}

type opPlacement struct {
	plane        opsPlane
	domain       string
	alias        string
	overrideBind tenantBinding
}

func classifyOp(opID, tag string, bind tenantBinding) []opPlacement {
	switch tag {
	case "system":
		if opID == "getHealth" {
			return []opPlacement{
				{plane: planePlatform, domain: "overview"},
				{plane: planeTenant, domain: "overview"},
			}
		}
		return []opPlacement{{plane: planeTenant, domain: "overview"}}

	case "plans":
		return []opPlacement{{plane: planePlatform, domain: "plans"}}

	case "pool-grants":
		return []opPlacement{{plane: planePlatform, domain: "pool"}}

	case "desktop-releases":
		return []opPlacement{{plane: planePlatform, domain: "desktop-releases"}}

	case "runtimes":
		out := []opPlacement{{plane: planePlatform, domain: "runtimes"}}
		if opID == "listRuntimes" {
			out = append(out, opPlacement{plane: planeTenant, domain: "agents"})
		}
		return out

	case "agents":
		if bind == tenantBindHeader {
			return []opPlacement{{plane: planeTenant, domain: "agents"}}
		}
		out := []opPlacement{{plane: planePlatform, domain: "agents"}}
		if opID == "listAgents" || opID == "getAgent" || opID == "listAgentVersions" {
			out = append(out, opPlacement{plane: planeTenant, domain: "agents"})
		}
		return out

	case "providers":
		if bind == tenantBindHeader {
			return []opPlacement{{plane: planeTenant, domain: "agents"}}
		}
		return []opPlacement{
			{plane: planePlatform, domain: "agents"},
			{plane: planeTenant, domain: "agents"},
		}

	case "audit-logs":
		if bind == tenantBindHeader {
			return []opPlacement{{plane: planeTenant, domain: "audit"}}
		}
		return []opPlacement{{plane: planePlatform, domain: "audit"}}

	case "model-gateway-plugins":
		if bind == tenantBindHeader {
			return []opPlacement{{plane: planeTenant, domain: "model-gateway"}}
		}
		return []opPlacement{{plane: planePlatform, domain: "model-gateway-plugins"}}

	case "platform":
		switch opID {
		case "getPlatformOverview":
			return []opPlacement{{plane: planePlatform, domain: "overview"}}
		case "listSignupRequests", "approveSignupRequest", "rejectSignupRequest":
			return []opPlacement{{plane: planePlatform, domain: "signup-requests"}}
		case "listPlatformProjects":
			return []opPlacement{{plane: planePlatform, domain: "projects"}}
		case "listPlatformUsers":
			return []opPlacement{{plane: planePlatform, domain: "users"}}
		case "enterTenantView":
			return []opPlacement{{plane: planePlatform, domain: "tenants"}}
		case "getModelGatewaySettings", "updateModelGatewaySettings":
			return []opPlacement{{plane: planePlatform, domain: "model-gateway-plugins"}}
		case "listPlatformImageBuilds", "getImageBuildSettings", "updateImageBuildSettings":
			return []opPlacement{{plane: planePlatform, domain: "image-builds"}}
		case "getRelaySettings", "updateRelaySettings", "listRelayCertRenewals", "approveRelayCertRenewal", "rejectRelayCertRenewal":
			return []opPlacement{{plane: planePlatform, domain: "relay"}}
		case "getRuntimeRegistrationSettings", "updateRuntimeRegistrationSettings", "updateRuntimeVerificationSettings",
			"listRuntimeCliOverrides", "createRuntimeCliOverride", "blockRuntimeCliOverride", "deleteRuntimeCliOverride":
			return []opPlacement{{plane: planePlatform, domain: "runtimes"}}
		case "getPlatformProviderPolicy", "updatePlatformProviderPolicy":
			return []opPlacement{{plane: planePlatform, domain: "agents"}}
		default:
			return []opPlacement{{plane: planePlatform, domain: "settings"}}
		}

	case "tenants":
		switch opID {
		case "updatePlan":
			return []opPlacement{{plane: planePlatform, domain: "plans"}}
		case "listTenants", "createTenant", "suspendTenant", "resumeTenant", "setTenantPlan":
			return []opPlacement{{plane: planePlatform, domain: "tenants"}}
		case "getTenant", "updateTenant", "deleteTenant", "restoreTenant", "exportTenantData":
			return []opPlacement{
				{plane: planePlatform, domain: "tenants"},
				{plane: planeTenant, domain: "overview"},
			}
		case "listAvailablePlans", "changeTenantPlan":
			return []opPlacement{{plane: planeTenant, domain: "overview"}}
		default:
			return []opPlacement{{plane: planeTenant, domain: "settings"}}
		}

	case "targets":
		out := []opPlacement{{plane: planeTenant, domain: "targets"}}
		if alias, ok := poolTargetAliases[opID]; ok {
			out = append(out, opPlacement{
				plane:        planePlatform,
				domain:       "pool",
				alias:        alias,
				overrideBind: tenantBindPool,
			})
		}
		return out

	case "projects":
		return []opPlacement{{plane: planeTenant, domain: "projects"}}
	case "members":
		return []opPlacement{{plane: planeTenant, domain: "members"}}
	case "instances", "operations", "snapshots":
		return []opPlacement{{plane: planeTenant, domain: "instances"}}
	case "instance-classes":
		return []opPlacement{{plane: planeTenant, domain: "instance-classes"}}
	case "skills", "mcp-servers", "agent-plugins", "capabilities", "instructions", "subagents":
		return []opPlacement{{plane: planeTenant, domain: "capabilities"}}
	case "secrets":
		return []opPlacement{{plane: planeTenant, domain: "secrets"}}
	case "egress":
		return []opPlacement{{plane: planeTenant, domain: "egress"}}
	case "lifecycle-policies":
		return []opPlacement{{plane: planeTenant, domain: "lifecycle"}}
	case "quotas":
		return []opPlacement{{plane: planeTenant, domain: "quotas"}}
	case "custom-images":
		return []opPlacement{{plane: planeTenant, domain: "custom-images"}}
	case "model-providers":
		return []opPlacement{{plane: planeTenant, domain: "model-providers"}}
	case "model-gateway":
		return []opPlacement{{plane: planeTenant, domain: "model-gateway"}}
	case "model-gateway-policies":
		return []opPlacement{{plane: planeTenant, domain: "model-gateway-policies"}}
	case "model-route-groups":
		return []opPlacement{{plane: planeTenant, domain: "model-route-groups"}}
	case "model-virtual-keys":
		return []opPlacement{{plane: planeTenant, domain: "model-virtual-keys"}}
	case "agent-eval":
		return []opPlacement{{plane: planeTenant, domain: "agent-eval"}}
	case "service-accounts":
		return []opPlacement{{plane: planeTenant, domain: "service-accounts"}}
	case "break-glass":
		return []opPlacement{{plane: planeTenant, domain: "break-glass"}}
	case "branding", "domains", "alert-channels", "alert-deliveries", "telemetry":
		return []opPlacement{{plane: planeTenant, domain: "settings"}}
	case "usage", "llm-usage":
		return []opPlacement{{plane: planeTenant, domain: "usage"}}
	case "events":
		return []opPlacement{{plane: planeTenant, domain: "events"}}
	}
	return nil
}

func extractOpSpec(spec *openapi3.T, opID, method, extPath string, item *openapi3.PathItem, op *openapi3.Operation) opSpec {
	out := opSpec{
		ID:          opID,
		Method:      method,
		Path:        extPath,
		Summary:     strings.TrimSpace(op.Summary),
		Description: strings.TrimSpace(op.Description),
		SessionOnly: sessionOnlyOps[opID],
		Public:      op.Security != nil && len(*op.Security) == 0,
	}

	seenParam := map[string]bool{}
	collectParams := func(refs openapi3.Parameters) {
		for _, ref := range refs {
			p := resolveParamRef(spec, ref)
			if p == nil {
				continue
			}
			key := p.In + ":" + strings.ToLower(p.Name)
			if seenParam[key] {
				continue
			}
			seenParam[key] = true
			if p.In == openapi3.ParameterInHeader {
				if strings.EqualFold(p.Name, "X-OpenGent-Tenant") {
					out.TenantBind = tenantBindHeader
				}
				if strings.EqualFold(p.Name, "Idempotency-Key") {
					out.Idempotent = true
				}
				continue
			}
			ps := paramSpec{
				Name:        p.Name,
				In:          p.In,
				Required:    p.Required,
				Description: strings.TrimSpace(p.Description),
			}
			if p.Schema != nil {
				if s := resolveSchemaRef(spec, p.Schema); s != nil {
					ps.Type = schemaTypeString(s)
					ps.Format = s.Format
					ps.Enum = s.Enum
				}
			}
			switch p.In {
			case openapi3.ParameterInPath:
				if p.Name == "tenant" {
					out.TenantBind = tenantBindPath
				}
				out.PathParams = append(out.PathParams, ps)
			case openapi3.ParameterInQuery:
				if p.Name == "page_token" {
					out.HasPagination = true
				}
				out.QueryParams = append(out.QueryParams, ps)
			}
		}
	}
	collectParams(op.Parameters)
	collectParams(item.Parameters)

	if op.RequestBody != nil {
		rb := resolveRequestBodyRef(spec, op.RequestBody)
		if rb != nil && len(rb.Content) > 0 {
			ct := pickContentType(rb.Content)
			out.RequestContentType = ct
			if mt := rb.Content[ct]; mt != nil {
				out.RequestSchema = mt.Schema
				out.RequestExample = extractMediaExample(mt)
			}
		}
	}

	if op.Responses != nil {
		codes := make([]string, 0, len(op.Responses.Map()))
		for code := range op.Responses.Map() {
			if strings.HasPrefix(code, "2") {
				codes = append(codes, code)
			}
		}
		sort.Strings(codes)
		for _, code := range codes {
			rr := op.Responses.Value(code)
			r := resolveResponseRef(spec, rr)
			if r != nil && len(r.Content) > 0 {
				out.ResponseContentType = pickContentType(r.Content)
				if out.ResponseContentType == "text/event-stream" {
					out.Streaming = true
				}
				break
			}
		}
	}

	return out
}

func computeRisk(opID, method string) riskLevel {
	if method == http.MethodGet || method == http.MethodHead {
		return riskRead
	}
	if highRiskOps[opID] {
		return riskHigh
	}
	return riskWrite
}

func lowerFirst(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToLower(s[:1]) + s[1:]
}

func pickContentType(content openapi3.Content) string {
	if _, ok := content["application/json"]; ok {
		return "application/json"
	}
	keys := make([]string, 0, len(content))
	for k := range content {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return ""
	}
	return keys[0]
}

func resolveParamRef(spec *openapi3.T, ref *openapi3.ParameterRef) *openapi3.Parameter {
	if ref == nil {
		return nil
	}
	if ref.Value != nil {
		return ref.Value
	}
	if ref.Ref != "" && spec.Components != nil {
		name := strings.TrimPrefix(ref.Ref, "#/components/parameters/")
		if target := spec.Components.Parameters[name]; target != nil {
			return target.Value
		}
	}
	return nil
}

func resolveRequestBodyRef(spec *openapi3.T, ref *openapi3.RequestBodyRef) *openapi3.RequestBody {
	if ref == nil {
		return nil
	}
	if ref.Value != nil {
		return ref.Value
	}
	if ref.Ref != "" && spec.Components != nil {
		name := strings.TrimPrefix(ref.Ref, "#/components/requestBodies/")
		if target := spec.Components.RequestBodies[name]; target != nil {
			return target.Value
		}
	}
	return nil
}

func resolveResponseRef(spec *openapi3.T, ref *openapi3.ResponseRef) *openapi3.Response {
	if ref == nil {
		return nil
	}
	if ref.Value != nil {
		return ref.Value
	}
	if ref.Ref != "" && spec.Components != nil {
		name := strings.TrimPrefix(ref.Ref, "#/components/responses/")
		if target := spec.Components.Responses[name]; target != nil {
			return target.Value
		}
	}
	return nil
}

func resolveSchemaRef(spec *openapi3.T, ref *openapi3.SchemaRef) *openapi3.Schema {
	if ref == nil {
		return nil
	}
	if ref.Value != nil {
		return ref.Value
	}
	if ref.Ref != "" && spec.Components != nil {
		name := strings.TrimPrefix(ref.Ref, "#/components/schemas/")
		if target := spec.Components.Schemas[name]; target != nil {
			return target.Value
		}
	}
	return nil
}

func schemaTypeString(s *openapi3.Schema) string {
	if s == nil {
		return "any"
	}
	if s.Type != nil && len(*s.Type) > 0 {
		t := (*s.Type)[0]
		if t == openapi3.TypeArray && s.Items != nil && s.Items.Value != nil {
			return "array<" + schemaTypeString(s.Items.Value) + ">"
		}
		return t
	}
	if len(s.OneOf) > 0 {
		return "oneOf"
	}
	if len(s.AnyOf) > 0 {
		return "anyOf"
	}
	if len(s.AllOf) > 0 {
		return "object"
	}
	return "any"
}

type describedField struct {
	Type        string                    `json:"type"`
	Required    bool                      `json:"required,omitempty"`
	Format      string                    `json:"format,omitempty"`
	Enum        []any                     `json:"enum,omitempty"`
	Description string                    `json:"description,omitempty"`
	Properties  map[string]describedField `json:"properties,omitempty"`
	Items       *describedField           `json:"items,omitempty"`
}

func describeSchema(spec *openapi3.T, ref *openapi3.SchemaRef, depth int) *describedField {
	if ref == nil || depth <= 0 {
		return nil
	}
	s := resolveSchemaRef(spec, ref)
	if s == nil {
		return nil
	}
	out := &describedField{
		Type:        schemaTypeString(s),
		Format:      s.Format,
		Enum:        s.Enum,
		Description: strings.TrimSpace(s.Description),
	}
	if len(s.Properties) > 0 {
		out.Properties = make(map[string]describedField, len(s.Properties))
		for name, prop := range s.Properties {
			if sub := describeSchema(spec, prop, depth-1); sub != nil {
				sub.Required = slices.Contains(s.Required, name)
				out.Properties[name] = *sub
			}
		}
	}
	if len(s.AllOf) > 0 {
		if out.Properties == nil {
			out.Properties = map[string]describedField{}
		}
		for _, part := range s.AllOf {
			if sub := describeSchema(spec, part, depth); sub != nil {
				for k, v := range sub.Properties {
					out.Properties[k] = v
				}
			}
		}
		if len(out.Properties) == 0 {
			out.Properties = nil
		}
	}
	if s.Items != nil {
		out.Items = describeSchema(spec, s.Items, depth-1)
	}
	return out
}
