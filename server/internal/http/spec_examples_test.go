package http

import (
	"context"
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
