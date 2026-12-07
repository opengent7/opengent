package errs

import (
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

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
