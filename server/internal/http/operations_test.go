package http

import (
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/http/gen"
)

func TestBodyLimits(t *testing.T) {
	limits, err := bodyLimits()
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{
		"POST /api/v1/skills/:skill/versions",
		"POST /api/v1/skills/_actions/probe",
		"POST /api/v1/skills/_actions/import",
		"POST /api/v1/agent-plugins/:plugin/versions",
	} {
		if limits[route] < 10<<20 {
			t.Fatalf("%s must allow 10 MiB packages: %v", route, limits)
		}
	}
	if _, ok := limits["POST /api/v1/skills"]; ok {
		t.Fatal("other operations use the default limit")
	}
	if got := ginPath("/a/{x}/b/{y_z}/_actions/c"); got != "/a/:x/b/:y_z/_actions/c" {
		t.Fatalf("gin path: %s", got)
	}
}

func TestAuditResourceType(t *testing.T) {
	if got := auditResourceType("break-glass", "ApproveBreakGlassGrant"); got != "break_glass" {
		t.Fatalf("break-glass resource type = %q, want break_glass", got)
	}
	if got := auditResourceType("instance-classes", "CreateInstanceClass"); got != "instance_class" {
		t.Fatalf("instance-classes resource type = %q, want instance_class", got)
	}
	ops, err := loadOperations()
	if err != nil {
		t.Fatal(err)
	}
	for name, op := range ops {
		if !op.write {
			continue
		}
		if op.resourceType == "" {
			t.Errorf("write operation %s has empty audit resourceType", name)
		}
		if op.resourceType == "break_glas" || op.resourceType == "instance_classe" {
			t.Errorf("write operation %s has truncated audit resourceType %q", name, op.resourceType)
		}
	}
}

func TestAuthenticatedWritesDeclareIdempotency(t *testing.T) {
	spec, err := gen.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			if method == "GET" || method == "HEAD" || (op.Security != nil && len(*op.Security) == 0) {
				continue
			}
			found := false
			for _, p := range append(item.Parameters, op.Parameters...) {
				if p.Value.Name == "Idempotency-Key" && p.Value.In == "header" {
					found = true
				}
			}
			name := strings.ToUpper(op.OperationID[:1]) + op.OperationID[1:]
			if credentialResponseOperations[name] {
				if found {
					t.Errorf("%s %s returns a credential and must not declare Idempotency-Key", method, path)
				}
				continue
			}
			if !found {
				t.Errorf("%s %s missing Idempotency-Key", method, path)
			}
		}
	}
}
