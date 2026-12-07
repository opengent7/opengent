package api

import _ "embed"

// OpenAPIYAML embeds the full OpenAPI 3 specification from openapi.yaml.
//
//go:embed openapi.yaml
var OpenAPIYAML []byte
