//go:build integration

package test

import (
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
)

func TestModelGatewayNewAPIConnector(t *testing.T) {
	runExternalGatewayConnectorTest(t, externalGatewayConnectorSpec{
		pluginKey:             "new-api",
		nativeName:            "native-nap",
		externalName:          "nap",
		backendVersion:        "v1.0.0-rc.44",
		inferenceBaseURL:      "https://newapi.example.com",
		managementBaseURL:     "https://newapi.example.com",
		modelSlug:             "nap-slug",
		externalModel:         "nap-claude",
		nativeKey:             "sk-ant-NAP-SECRET-NATIVE",
		inferenceKey:          "sk-NAPSECRETINFERENCE",
		managementKey:         "nap_SECRET_MANAGEMENT",
		instanceName:          "mg-nap",
		externalFailStatus:    "503",
		includeBackendTraceID: true,
		externalTraceIDs:      [4]string{newapitest.RequestID(1), newapitest.RequestID(2), newapitest.RequestID(3), newapitest.RequestID(4)},
		startBackend: func(t *testing.T, inferenceKey, managementKey, napModel string) externalGatewayBackend {
			nap := newapitest.New(t, newapitest.Options{Tokens: []string{inferenceKey}, ManagementKey: managementKey, Models: []string{napModel}})
			return externalGatewayBackend{
				url:     nap.URL,
				fail:    func() { nap.Fail(napModel, newapitest.NoAvailableChannel()) },
				recover: nap.Recover,
				verifyRequests: func(t *testing.T, inferenceKey, napModel string) {
					reqs := nap.Requests()
					if len(reqs) != 4 {
						t.Fatalf("New API requests %d: %+v", len(reqs), reqs)
					}
					for _, r := range reqs {
						if r.Authorization != "Bearer "+inferenceKey || r.XAPIKey != "" || r.Model != napModel || r.Path != "/v1/messages" ||
							!strings.HasPrefix(r.RequestID, "lrq_") || !strings.HasPrefix(r.AttemptID, "lat_") || strings.HasPrefix(r.Path, "/api/") || r.NewAPIUser != "" {
							t.Fatalf("New API saw %+v", r)
						}
					}
				},
			}
		},
	})
}
