package http

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/opengent7/opengent/server/internal/http/gen"
)

// TenantHeader 是租户内资源指定当前租户的请求头（AGENTS.md §3.3）。
const TenantHeader = "X-OpenGent-Tenant"

// tenantSource 表示接口从哪里取当前租户。
type tenantSource int

const (
	tenantNone tenantSource = iota
	tenantFromHeader
	tenantFromPath
)

// operation 是从 openapi.yaml 中读出的接口元数据，使认证、租户解析与审计规则只在契约中定义一次。
type operation struct {
	// id 是 operationId（camelCase），也是审计动作名。
	id    string
	route string
	// public 表示声明了 `security: []`。
	public bool
	tenant tenantSource
	// write 表示会修改状态（非 GET / HEAD）。
	write bool
	// resourceType 按操作语义确定，普通资源默认取 tag 单数，与 service 成功审计一致。
	resourceType string
	// resourceParam 是路径中最后一个参数名，其值作为审计的资源 ID。
	resourceParam string
}

// loadOperations 读取内嵌 OpenAPI 文档。键为生成代码使用的操作名（operationId 首字母大写）。
func loadOperations() (map[string]operation, error) {
	spec, err := gen.GetSpec()
	if err != nil {
		return nil, fmt.Errorf("load embedded spec: %w", err)
	}
	ops := map[string]operation{}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			// 内嵌文档中的 operationId 已被生成器改为首字母大写，这里还原为契约中的 camelCase。
			name := strings.ToUpper(op.OperationID[:1]) + op.OperationID[1:]
			o := operation{
				id:     strings.ToLower(op.OperationID[:1]) + op.OperationID[1:],
				route:  method + " " + BaseURL + ginPath(path),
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
		}
	}
	return ops, nil
}

// bodyLimits 读取接口在契约中声明的请求体上限（扩展字段 x-max-body-bytes，例如上传 Skill 与插件包）。
// 键为 "方法 Gin 路由"（与 c.FullPath() 一致）。
func bodyLimits() (map[string]int64, error) {
	spec, err := gen.GetSpec()
	if err != nil {
		return nil, fmt.Errorf("load embedded spec: %w", err)
	}
	out := map[string]int64{}
	for p, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			raw, ok := op.Extensions["x-max-body-bytes"]
			if !ok {
				continue
			}
			n, ok := raw.(float64)
			if !ok || n <= 0 {
				return nil, fmt.Errorf("%s %s: x-max-body-bytes must be a positive number", method, p)
			}
			out[method+" "+BaseURL+ginPath(p)] = int64(n)
		}
	}
	return out, nil
}

// ginPath 把契约路径参数 {name} 改写为 Gin 的 :name。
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
	}
	return strings.ReplaceAll(strings.TrimSuffix(tag, "s"), "-", "_")
}
