package http

import "testing"

func TestBodyLimits(t *testing.T) {
	limits, err := bodyLimits()
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"POST /api/v1/skills/:skill/versions", "POST /api/v1/agent-plugins/:plugin/versions"} {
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
