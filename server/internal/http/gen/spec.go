package gen

import (
	"github.com/getkin/kin-openapi/openapi3"

	"github.com/opengent7/opengent/server/api"
	"github.com/opengent7/opengent/server/internal/http/actionpath"
)

// GetSpec loads the full OpenAPI specification from server/api/openapi.yaml
// with action paths rewritten to Gin internal form, matching the routes
// registered in api.gen.go while keeping all responses and examples intact.
func GetSpec() (*openapi3.T, error) {
	doc, err := openapi3.NewLoader().LoadFromData(api.OpenAPIYAML)
	if err != nil {
		return nil, err
	}
	if doc.Paths != nil {
		rewritten := openapi3.NewPathsWithCapacity(doc.Paths.Len())
		rewritten.Extensions = doc.Paths.Extensions
		for path, item := range doc.Paths.Map() {
			rewritten.Set(actionpath.ToInternal(path), item)
		}
		doc.Paths = rewritten
	}
	return doc, nil
}
