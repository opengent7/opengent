package errs

import (
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestCodesMatchContract 保证服务端可能返回的错误码与 openapi.yaml 的 ErrorCode 枚举一致：SDK 的错误码常量与 Admin Web
// 的文案都从枚举生成或按枚举检查，只在这里登记而不进契约的错误码客户端无法识别。
func TestCodesMatchContract(t *testing.T) {
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas struct {
				ErrorCode struct {
					Enum []string `yaml:"enum"`
				} `yaml:"ErrorCode"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	contract := spec.Components.Schemas.ErrorCode.Enum
	var codes []string
	for _, c := range Codes() {
		codes = append(codes, string(c))
	}
	slices.Sort(codes)
	slices.Sort(contract)
	if !slices.Equal(codes, contract) {
		t.Fatalf("errs codes and the openapi.yaml ErrorCode enum differ (update both):\nerrs:     %v\ncontract: %v", codes, contract)
	}
}

// TestCodesAreDocumented 保证每个错误码在运行时文档 spec-api-errors.md 中有说明（HTTP 状态、含义与 details）。
func TestCodesAreDocumented(t *testing.T) {
	doc, err := os.ReadFile("../../../../docs/runtime/spec-api-errors.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range Codes() {
		if !strings.Contains(string(doc), "| `"+string(c)+"` |") {
			t.Errorf("error code %s is not described in docs/runtime/spec-api-errors.md", c)
		}
	}
}
