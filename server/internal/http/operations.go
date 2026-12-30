//go:generate go run ../tools/httpopsgen ../../api/openapi.yaml operations_gen.go

package http

import (
	"maps"

	"github.com/opengent7/opengent/server/internal/http/opmeta"
)

const TenantHeader = opmeta.TenantHeader

type tenantSource = opmeta.TenantSource

const (
	tenantNone       = opmeta.TenantNone
	tenantFromHeader = opmeta.TenantFromHeader
	tenantFromPath   = opmeta.TenantFromPath
)

type operation struct {
	id            string
	route         string
	public        bool
	tenant        tenantSource
	write         bool
	resourceType  string
	resourceParam string
}

type specMetadata struct {
	ops    map[string]operation
	limits map[string]int64
}

func loadOperations() (map[string]operation, error) {
	return maps.Clone(generatedOperations), nil
}

func bodyLimits() (map[string]int64, error) {
	return maps.Clone(generatedBodyLimits), nil
}
