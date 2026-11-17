package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompare(t *testing.T) {
	base := map[string]string{"listProjects": "GET /projects", "startInstance": "POST /instances/{id}:start"}
	for _, tc := range []struct {
		name string
		cur  map[string]string
		want []string
	}{
		{"unchanged plus a new operation", map[string]string{
			"listProjects": "GET /projects", "startInstance": "POST /instances/{id}:start", "createProject": "POST /projects",
		}, nil},
		{
			"renamed",
			map[string]string{"listAllProjects": "GET /projects", "startInstance": "POST /instances/{id}:start"},
			[]string{"listProjects (GET /projects) was removed or renamed"},
		},
		{
			"moved",
			map[string]string{"listProjects": "GET /v2/projects", "startInstance": "PUT /instances/{id}:start"},
			[]string{"listProjects moved from GET /projects to GET /v2/projects", "startInstance moved from POST /instances/{id}:start to PUT /instances/{id}:start"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, compare(base, tc.cur))
		})
	}
}

func TestLoad(t *testing.T) {
	name := filepath.Join(t.TempDir(), "openapi.yaml")
	require.NoError(t, os.WriteFile(name, []byte(`
openapi: 3.0.3
paths:
  /projects:
    parameters: [{name: x, in: query}]
    get: {operationId: listProjects}
    post: {operationId: createProject}
  /instances/{id}:start:
    post: {operationId: startInstance}
`), 0o600))
	ops, err := load(name)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"listProjects": "GET /projects", "createProject": "POST /projects", "startInstance": "POST /instances/{id}:start",
	}, ops)

	require.NoError(t, os.WriteFile(name, []byte("paths:\n  /x:\n    get: {summary: no id}\n"), 0o600))
	_, err = load(name)
	assert.ErrorContains(t, err, "GET /x has no operationId")
}
