package handler

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
)

var (
	openAPICamelCaseRE = regexp.MustCompile(`^[a-z][a-zA-Z0-9]*$`)
	openAPISnakeCaseRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

func TestOpenAPIConventions(t *testing.T) {
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(raw, &root); err != nil {
		t.Fatalf("parse openapi.yaml: %v", err)
	}

	comps, _ := root["components"].(map[string]any)
	schemas, _ := comps["schemas"].(map[string]any)
	params, _ := comps["parameters"].(map[string]any)
	reqBodies, _ := comps["requestBodies"].(map[string]any)
	paths, _ := root["paths"].(map[string]any)
	if len(paths) == 0 {
		t.Fatal("openapi.yaml has no paths")
	}

	resolveParam := func(p any) map[string]any {
		pm, _ := p.(map[string]any)
		if ref, ok := pm["$ref"].(string); ok {
			name := strings.TrimPrefix(ref, "#/components/parameters/")
			pm, _ = params[name].(map[string]any)
		}
		return pm
	}
	resolveRequestBody := func(v any) map[string]any {
		rb, _ := v.(map[string]any)
		if ref, ok := rb["$ref"].(string); ok {
			name := strings.TrimPrefix(ref, "#/components/requestBodies/")
			rb, _ = reqBodies[name].(map[string]any)
		}
		return rb
	}
	resolveSchema := func(s map[string]any) map[string]any {
		if ref, ok := s["$ref"].(string); ok {
			name := strings.TrimPrefix(ref, "#/components/schemas/")
			if target, ok := schemas[name].(map[string]any); ok {
				return target
			}
		}
		return s
	}
	hasTenantHeader := func(plist any) bool {
		ps, _ := plist.([]any)
		for _, p := range ps {
			pm := resolveParam(p)
			if pm != nil && pm["in"] == "header" && strings.EqualFold(fmt.Sprint(pm["name"]), "X-OpenGent-Tenant") {
				return true
			}
		}
		return false
	}
	var schemaHasProperty func(sc map[string]any, target string, depth int) bool
	schemaHasProperty = func(sc map[string]any, target string, depth int) bool {
		if sc == nil || depth > 8 {
			return false
		}
		sc = resolveSchema(sc)
		if props, ok := sc["properties"].(map[string]any); ok {
			if _, has := props[target]; has {
				return true
			}
		}
		for _, key := range []string{"allOf", "oneOf", "anyOf"} {
			if items, ok := sc[key].([]any); ok {
				for _, item := range items {
					if sub, ok := item.(map[string]any); ok && schemaHasProperty(sub, target, depth+1) {
						return true
					}
				}
			}
		}
		return false
	}

	seenOpIDs := map[string]string{}
	for path, pv := range paths {
		item, ok := pv.(map[string]any)
		if !ok {
			continue
		}
		if strings.Contains(path, "{tenant}") && !strings.HasPrefix(path, "/tenants/{tenant}") {
			t.Errorf("%s: {tenant} path parameter is only allowed under /tenants/{tenant}; use X-OpenGent-Tenant header", path)
		}
		for method, mv := range item {
			if strings.HasPrefix(method, "x-") || method == "parameters" {
				continue
			}
			op, ok := mv.(map[string]any)
			if !ok {
				continue
			}
			label := strings.ToUpper(method) + " " + path

			opID, _ := op["operationId"].(string)
			if opID == "" {
				t.Errorf("%s: missing operationId", label)
			} else {
				if !openAPICamelCaseRE.MatchString(opID) {
					t.Errorf("%s: operationId %q must be camelCase", label, opID)
				}
				if prev, dup := seenOpIDs[opID]; dup {
					t.Errorf("%s: duplicate operationId %q (already used by %s)", label, opID, prev)
				}
				seenOpIDs[opID] = label
			}

			if tags, _ := op["tags"].([]any); len(tags) == 0 {
				t.Errorf("%s: must declare at least one tag for SDK namespacing", label)
			}

			for _, plist := range []any{item["parameters"], op["parameters"]} {
				ps, _ := plist.([]any)
				for _, p := range ps {
					pm := resolveParam(p)
					if pm != nil && pm["in"] == "query" && pm["name"] == "offset" {
						t.Errorf("%s: offset pagination is forbidden; use cursor pagination (page_size/page_token)", label)
					}
				}
			}

			if hasTenantHeader(item["parameters"]) || hasTenantHeader(op["parameters"]) {
				rb := resolveRequestBody(op["requestBody"])
				content, _ := rb["content"].(map[string]any)
				appJSON, _ := content["application/json"].(map[string]any)
				if sc, ok := appJSON["schema"].(map[string]any); ok {
					if schemaHasProperty(sc, "tenant_id", 0) {
						t.Errorf("%s: tenant-scoped request body must not include tenant_id (derive from X-OpenGent-Tenant context)", label)
					}
				}
			}
		}
	}

	for sname, sv := range schemas {
		sm, _ := sv.(map[string]any)
		props, _ := sm["properties"].(map[string]any)
		for pname := range props {
			if !openAPISnakeCaseRE.MatchString(pname) {
				t.Errorf("schema %s.%s: JSON field name must be snake_case", sname, pname)
			}
		}
	}
}

func TestProviderCatalogDriversMatchOpenAPI(t *testing.T) {
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(raw, &root); err != nil {
		t.Fatalf("parse openapi.yaml: %v", err)
	}
	comps, _ := root["components"].(map[string]any)
	schemas, _ := comps["schemas"].(map[string]any)
	pdk, _ := schemas["ProviderDriverKind"].(map[string]any)
	rawEnum, _ := pdk["enum"].([]any)
	var specDrivers []string
	for _, item := range rawEnum {
		if s, ok := item.(string); ok {
			specDrivers = append(specDrivers, s)
		}
	}
	catalogDrivers := domain.KnownProviderDrivers()
	slices.Sort(specDrivers)
	slices.Sort(catalogDrivers)
	if !slices.Equal(specDrivers, catalogDrivers) {
		t.Fatalf("OpenAPI ProviderDriverKind enum drifted from domain.ProviderCatalog():\n  openapi: %v\n  catalog: %v", specDrivers, catalogDrivers)
	}
	for _, driver := range catalogDrivers {
		if !gen.ProviderDriverKind(driver).Valid() {
			t.Errorf("generated gen.ProviderDriverKind(%q).Valid() = false; run make gen", driver)
		}
	}
}
