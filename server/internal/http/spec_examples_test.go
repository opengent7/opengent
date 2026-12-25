package http

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/opengent7/opengent/server/internal/http/gen"
)

var cachedTestSpec = sync.OnceValues(gen.GetSpec)

func TestSpecExamplesMatchSchemas(t *testing.T) {
	doc, err := cachedTestSpec()
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Validate(context.Background(), openapi3.EnableExamplesValidation()); err != nil {
		t.Fatal(err)
	}
}

func TestSpecOperationsHaveExamples(t *testing.T) {
	doc, err := cachedTestSpec()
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

var notFoundExempt = map[string]bool{"oidcAuthorize": true, "oidcCallback": true, "updateDesktopReleasePolicy": true}

func TestSpecErrorResponses(t *testing.T) {
	doc, err := cachedTestSpec()
	if err != nil {
		t.Fatal(err)
	}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			id := strings.ToLower(op.OperationID[:1]) + op.OperationID[1:]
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
