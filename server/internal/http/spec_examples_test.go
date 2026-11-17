package http

import (
	"context"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/opengent7/opengent/server/internal/http/gen"
)

// TestSpecExamplesMatchSchemas 校验 openapi.yaml（经生成代码嵌入的副本）：所有示例都符合各自的 schema。示例会进入三种 SDK
// 的文档注释与接口文档；给 schema 增加必填字段时不同步修改示例，这里失败。
func TestSpecExamplesMatchSchemas(t *testing.T) {
	doc, err := gen.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Validate(context.Background(), openapi3.EnableExamplesValidation()); err != nil {
		t.Fatal(err)
	}
}

// TestSpecOperationsHaveExamples 检查 AGENTS.md §3.3"请求 / 响应都有示例"：每个 JSON 请求体与成功响应在媒体类型或 schema 上有示例。
func TestSpecOperationsHaveExamples(t *testing.T) {
	doc, err := gen.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	hasExample := func(m *openapi3.MediaType) bool {
		if m.Example != nil || len(m.Examples) > 0 {
			return true
		}
		return m.Schema != nil && m.Schema.Value != nil && m.Schema.Value.Example != nil
	}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			var missing []string
			if op.RequestBody != nil && op.RequestBody.Value != nil {
				if m := op.RequestBody.Value.Content.Get("application/json"); m != nil && !hasExample(m) {
					missing = append(missing, "request")
				}
			}
			for code, r := range op.Responses.Map() {
				if code[0] != '2' || r.Value == nil {
					continue
				}
				if m := r.Value.Content.Get("application/json"); m != nil && !hasExample(m) {
					missing = append(missing, code)
				}
			}
			if len(missing) > 0 {
				t.Errorf("%s (%s %s) has no example for %v", op.OperationID, method, path, missing)
			}
		}
	}
}

// notFoundExempt 是带路径参数但不会返回 404 的接口：OIDC 登录以 302 跳回登录页报告错误；桌面端更新策略的 channel 是固定
// 集合，取值不合法时为 400。
var notFoundExempt = map[string]bool{"oidcAuthorize": true, "oidcCallback": true, "updateDesktopReleasePolicy": true}

// TestSpecErrorResponses 检查每个接口列出了中间件必然可能返回的状态（AGENTS.md §3.3"列出可能的错误码"）：需要认证的列出
// 401，带请求体的列出 400（请求体无法解析时统一返回 INVALID_ARGUMENT），带路径参数的列出 404（不存在或跨租户）。
func TestSpecErrorResponses(t *testing.T) {
	doc, err := gen.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			id := strings.ToLower(op.OperationID[:1]) + op.OperationID[1:] // 嵌入的 spec 中首字母大写
			security := doc.Security
			if op.Security != nil {
				security = *op.Security
			}
			authenticated := false
			for _, req := range security {
				if len(req) > 0 {
					authenticated = true
				}
			}
			var missing []string
			if authenticated && op.Responses.Value("401") == nil {
				missing = append(missing, "401")
			}
			if op.RequestBody != nil && op.Responses.Value("400") == nil {
				missing = append(missing, "400")
			}
			if strings.Contains(path, "{") && !notFoundExempt[id] && op.Responses.Value("404") == nil {
				missing = append(missing, "404")
			}
			if len(missing) > 0 {
				t.Errorf("%s (%s %s) does not list %v", id, method, path, missing)
			}
		}
	}
}
