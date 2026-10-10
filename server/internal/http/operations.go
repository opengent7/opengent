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
	id string
	// public 表示声明了 `security: []`。
	public bool
	tenant tenantSource
	// write 表示会修改状态（非 GET / HEAD）。
	write bool
	// resourceType 取第一个 tag 的单数形式（projects → project），与 service 记录的成功审计一致。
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
	for _, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			// 内嵌文档中的 operationId 已被生成器改为首字母大写，这里还原为契约中的 camelCase。
			name := strings.ToUpper(op.OperationID[:1]) + op.OperationID[1:]
			o := operation{
				id:     strings.ToLower(op.OperationID[:1]) + op.OperationID[1:],
				public: op.Security != nil && len(*op.Security) == 0,
				write:  method != http.MethodGet && method != http.MethodHead,
			}
			if len(op.Tags) > 0 {
				o.resourceType = strings.TrimSuffix(op.Tags[0], "s")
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
