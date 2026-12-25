package e2b

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/sandboxtest"
)

func TestTemplateRedactsRegistryPasswordBeforeRecording(t *testing.T) {
	for _, failedStatus := range []bool{false, true} {
		name := map[bool]string{false: "build request", true: "build status"}[failedStatus]
		t.Run(name, func(t *testing.T) {
			auth := robot()
			auth.Password = "robot-private-password-0001"
			rec := &sandboxtest.FailureRecorder{}
			var echoed string
			d := &Driver{Templates: rec, HTTP: &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				status, body := http.StatusOK, any(map[string]any{})
				switch {
				case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
					status = http.StatusNotFound
				case r.URL.Path == "/v3/templates":
					body = map[string]any{"templateID": "tpl_1", "buildID": "build_1"}
				case r.Method == http.MethodPost:
					var request struct {
						FromImageRegistry struct {
							Password string `json:"password"`
						} `json:"fromImageRegistry"`
					}
					require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
					echoed = request.FromImageRegistry.Password
					require.Equal(t, auth.Password, echoed)
					if failedStatus {
						body = map[string]any{"templateID": "tpl_1", "buildID": "build_1"}
					} else {
						status, body = http.StatusBadRequest, map[string]any{"message": "rejected " + echoed}
					}
				case strings.HasSuffix(r.URL.Path, "/status"):
					body = map[string]any{"status": "failed", "reason": map[string]any{"message": "pull failed: " + echoed}}
				default:
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				raw, err := json.Marshal(body)
				require.NoError(t, err)
				return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
			})}}
			_, err := d.template(context.Background(), sandbox.Target{Endpoint: "https://sandbox.example"}, customImage, ensureReq("ins_test").Resources, auth)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), auth.Password)
			assert.Contains(t, err.Error(), "[redacted]")
			assert.Equal(t, "failed", rec.Got.Status)
			assert.NotContains(t, rec.Got.Error, auth.Password)
			assert.Contains(t, rec.Got.Error, "[redacted]")
		})
	}
}
