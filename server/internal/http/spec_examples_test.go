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
