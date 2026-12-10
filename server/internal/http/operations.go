package http

import (
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/opengent7/opengent/server/internal/http/gen"
)

const TenantHeader = "X-OpenGent-Tenant"

type tenantSource int

const (
	tenantNone tenantSource = iota
	tenantFromHeader
	tenantFromPath
)

type operation struct {
	id            string
	route         string
	public        bool
	tenant        tenantSource
	write         bool
	resourceType  string
	resourceParam string
}

type specMetadata struct {
	ops    map[string]operation
	limits map[string]int64
}

// 内嵌 OpenAPI 规范只读不变，进程内仅解码一次；调用方不得修改返回的映射。
var cachedSpecMetadata = sync.OnceValues(loadSpecMetadata)

func loadSpecMetadata() (specMetadata, error) {
	spec, err := gen.GetSpec()
	if err != nil {
		return specMetadata{}, fmt.Errorf("load embedded spec: %w", err)
	}
	ops := map[string]operation{}
	limits := map[string]int64{}
	for path, item := range spec.Paths.Map() {
		ginP := BaseURL + ginPath(path)
		for method, op := range item.Operations() {
			// 内嵌文档中的 operationId 已被生成器改为首字母大写，这里还原为契约中的 camelCase。
			name := strings.ToUpper(op.OperationID[:1]) + op.OperationID[1:]
			route := method + " " + ginP
			o := operation{
				id:     strings.ToLower(op.OperationID[:1]) + op.OperationID[1:],
				route:  route,
				public: op.Security != nil && len(*op.Security) == 0,
				write:  method != http.MethodGet && method != http.MethodHead,
			}
			if len(op.Tags) > 0 {
				o.resourceType = auditResourceType(op.Tags[0], name)
			}
			for _, p := range append(append(openapi3.Parameters{}, item.Parameters...), op.Parameters...) {
				switch {
				case p.Value.In == openapi3.ParameterInHeader && strings.EqualFold(p.Value.Name, TenantHeader):
					o.tenant = tenantFromHeader
				case p.Value.In == openapi3.ParameterInPath && p.Value.Name == "tenant":
					o.tenant = tenantFromPath
				}
				if p.Value.In == openapi3.ParameterInPath {
					o.resourceParam = p.Value.Name
				}
			}
			ops[name] = o
			if raw, ok := op.Extensions["x-max-body-bytes"]; ok {
				n, ok := raw.(float64)
				if !ok || n <= 0 {
					return specMetadata{}, fmt.Errorf("%s %s: x-max-body-bytes must be a positive number", method, path)
				}
				limits[route] = int64(n)
			}
		}
	}
	return specMetadata{ops: ops, limits: limits}, nil
}

func loadOperations() (map[string]operation, error) {
	m, err := cachedSpecMetadata()
	if err != nil {
		return nil, err
	}
	return m.ops, nil
}

func bodyLimits() (map[string]int64, error) {
	m, err := cachedSpecMetadata()
	if err != nil {
		return nil, err
	}
	return m.limits, nil
}

func ginPath(p string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(p, '{')
		if i < 0 {
			b.WriteString(p)
			return b.String()
		}
		j := strings.IndexByte(p[i:], '}')
		if j < 0 {
			b.WriteString(p)
			return b.String()
		}
		b.WriteString(p[:i] + ":" + p[i+1:i+j])
		p = p[i+j+1:]
	}
}

func auditResourceType(tag, operationID string) string {
	switch operationID {
	case "CreateRuntimeRollout", "ListRuntimeRollouts", "GetRuntimeRollout", "PauseRuntimeRollout", "ResumeRuntimeRollout", "CancelRuntimeRollout", "PromoteRuntimeRollout":
		return "runtime_rollout"
	case "RefreshToken", "Logout", "ListMySessions", "RevokeMySession":
		return "session"
	case "ListTargetNodes", "DeleteTargetNode", "CordonNode", "UncordonNode", "DrainNode":
		return "node"
	case "ListCapabilityAssignments", "SetCapabilityAssignment":
		return "capability_assignment"
	case "ListInstanceCapabilities", "SetInstanceCapabilities":
		return "instance"
	case "GetOperation", "CancelOperation":
		return "operation"
	case "ListMyNotifications":
		return "notification"
	case "ListTenantAgents", "UpdateTenantAgent":
		return "tenant_agent"
	case "ListTenantProviders", "UpdateTenantProvider":
		return "tenant_provider"
	case "ListProviderRequests", "CreateProviderRequest", "ApproveProviderRequest", "RejectProviderRequest":
		return "provider_enable_request"
	case "GetPlatformProviderPolicy", "UpdatePlatformProviderPolicy":
		return "platform_settings"
	}
	switch tag {
	case "egress":
		if strings.Contains(operationID, "Request") {
			return "egress_rule_request"
		}
		if strings.Contains(operationID, "Preset") {
			return "egress_preset"
		}
		return "egress_rule"
	case "domains":
		return "tenant_domain"
	case "me":
		return "user"
	case "capabilities":
		return "capability"
	case "lifecycle-policies":
		return "lifecycle_policy"
	case "model-gateway-policies":
		return "model_gateway_policy"
	case "break-glass":
		return "break_glass"
	case "instance-classes":
		return "instance_class"
	}
	return strings.ReplaceAll(strings.TrimSuffix(tag, "s"), "-", "_")
}
