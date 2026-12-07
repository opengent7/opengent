package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestRunRejectsEmptyDocument(t *testing.T) {
	for _, content := range []string{"", "# comment only\n"} {
		t.Run(content, func(t *testing.T) {
			dir := t.TempDir()
			in, out := filepath.Join(dir, "input.yaml"), filepath.Join(dir, "output.yaml")
			require.NoError(t, os.WriteFile(in, []byte(content), 0o600))
			require.ErrorContains(t, run(in, out), "empty document")
			_, err := os.Stat(out)
			require.ErrorIs(t, err, os.ErrNotExist)
		})
	}
}

func TestRunRewritesActionPathsAndStripsErrorResponses(t *testing.T) {
	const input = `openapi: 3.0.3
paths:
  /instances/{instance}:start:
    parameters:
      - name: instance
        in: path
        required: true
        schema:
          type: string
    post:
      operationId: startInstance
      responses:
        "200":
          description: ok
        "202":
          description: accepted
        "302":
          description: redirect
        "400":
          $ref: "#/components/responses/BadRequest"
        "401":
          $ref: "#/components/responses/Unauthorized"
        "403":
          $ref: "#/components/responses/Forbidden"
        "404":
          $ref: "#/components/responses/NotFound"
        "409":
          $ref: "#/components/responses/Conflict"
        "422":
          $ref: "#/components/responses/Unprocessable"
        "429":
          $ref: "#/components/responses/TooManyRequests"
        "500":
          $ref: "#/components/responses/Internal"
        "502":
          $ref: "#/components/responses/BadGateway"
        "503":
          $ref: "#/components/responses/Unavailable"
        default:
          $ref: "#/components/responses/Internal"
  /only-errors:
    get:
      operationId: onlyErrors
      responses:
        "400":
          description: bad
components:
  responses:
    BadRequest:
      description: kept in components
  schemas:
    InstanceClass:
      type: object
      properties:
        default:
          type: boolean
`
	dir := t.TempDir()
	in, out := filepath.Join(dir, "input.yaml"), filepath.Join(dir, "output.yaml")
	require.NoError(t, os.WriteFile(in, []byte(input), 0o600))
	require.NoError(t, run(in, out))

	raw, err := os.ReadFile(out)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &doc))

	paths := doc["paths"].(map[string]any)
	require.NotContains(t, paths, "/instances/{instance}:start")
	require.Contains(t, paths, "/instances/{instance}/_actions/start")

	startItem := paths["/instances/{instance}/_actions/start"].(map[string]any)
	startPost := startItem["post"].(map[string]any)
	startResponses := startPost["responses"].(map[string]any)
	require.Equal(t, []string{"200", "202", "302"}, sortedKeys(startResponses))

	// Operation with only error responses retains them instead of producing an empty map.
	onlyErrorsGet := paths["/only-errors"].(map[string]any)["get"].(map[string]any)
	require.Equal(t, []string{"400"}, sortedKeys(onlyErrorsGet["responses"].(map[string]any)))

	// Components (including responses and schema properties named "default") stay intact.
	comps := doc["components"].(map[string]any)
	require.Contains(t, comps["responses"].(map[string]any), "BadRequest")
	schemas := comps["schemas"].(map[string]any)
	props := schemas["InstanceClass"].(map[string]any)["properties"].(map[string]any)
	require.Contains(t, props, "default")
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
