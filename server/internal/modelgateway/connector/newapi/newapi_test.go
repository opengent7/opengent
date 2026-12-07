package newapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/conntest"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	// 假令牌不可含 -：New API TokenAuth 会按 - 截断。
	inferenceKey  = "sk-NAPIFAKEINFERENCESECRETKEY0001"
	managementKey = "nap_FAKE_SECRET_MANAGEMENT"
	backendModel  = "claude-backend"
)

func newEnv(t *testing.T) (*newapitest.Server, conntest.Harness) {
	t.Helper()
	fake := newapitest.New(t, newapitest.Options{
		Tokens: []string{strings.TrimPrefix(inferenceKey, "sk-")}, ManagementKey: managementKey, Models: []string{backendModel},
	})
	logs, logger := conntest.NewLogger()
	conn := newapi.New(connector.Options{Logger: logger})
	base, _ := url.Parse(fake.URL)
	t.Cleanup(func() {
		for _, r := range fake.Requests() {
			if strings.HasPrefix(r.Path, "/api/") || strings.Contains(r.Authorization, managementKey) || r.NewAPIUser != "" {
				t.Errorf("the connector used the management channel: %+v", r)
			}
		}
	})
	return fake, conntest.Harness{
		Env:      &conntest.Env{Conn: conn, Logs: logs, Base: base, Model: backendModel, Secrets: []string{inferenceKey, strings.TrimPrefix(inferenceKey, "sk-"), managementKey}},
		Requests: fake.Requests,
		Fail: func(model string, f conntest.StreamFailure) {
			fake.Fail(model, newapitest.Failure{
				EndWithoutTerminal: f.EndWithoutTerminal, StallAfterFirstEvent: f.StallAfterFirstEvent, StallBeforeHeaders: f.StallBeforeHeaders,
			})
		},
		Close: fake.Close,
	}
}

var napiContract = conntest.Contract{
	New:              func(t *testing.T) conntest.Harness { _, h := newEnv(t); return h },
	PluginKey:        "new-api",
	InferenceKey:     inferenceKey,
	WrongKey:         "sk-NAPIWRONG",
	BackendModel:     backendModel,
	TranslatedInput:  31,
	TranslatedOutput: 9,
	ExpectTraceID:    newapitest.RequestID,
	CancelStallProto: wire.Chat,
	HealthProtos:     []wire.Protocol{wire.Chat, wire.Anthropic},
	ProtocolCases: []conntest.ProtocolCase{
		{Proto: wire.Anthropic, Stream: true, End: "message_stop", Usage: meter.Usage{Input: 31, Output: 9, CacheRead: 4, CacheWrite: 2, ResponseID: "msg_NAPIFAKE"}},
		{Proto: wire.Anthropic, Stream: false, End: `"end_turn"`, Usage: meter.Usage{Input: 13, Output: 5, ResponseID: "msg_NAPIFAKE"}},
		{Proto: wire.Chat, Stream: true, End: "[DONE]", Usage: meter.Usage{Input: 14, Output: 5, CacheRead: 7, ResponseID: "chatcmpl-NAPIFAKE"}},
		{Proto: wire.Chat, Stream: false, End: `"stop"`, Usage: meter.Usage{Input: 11, Output: 3, ResponseID: "chatcmpl-NAPIFAKE"}},
		{Proto: wire.Responses, Stream: true, End: "response.completed", Usage: meter.Usage{Input: 33, Output: 6, CacheRead: 8, ResponseID: "resp_NAPIFAKE"}},
		{Proto: wire.Responses, Stream: false, End: `"completed"`, Usage: meter.Usage{Input: 12, Output: 4, ResponseID: "resp_NAPIFAKE"}},
	},
}

func TestManifest(t *testing.T) {
	m := newapi.New(connector.Options{}).Manifest()
	if m.PluginKey != "new-api" || m.Version != "1.4.2" || m.Kind != modelgateway.KindExternalConnector || m.ConnectionMode != modelgateway.ConnectionExternalService ||
		m.ContractVersion != modelgateway.ContractVersion || len(m.SupportedProtocols) != 3 ||
		strings.Join(m.BackendVersions, ",") != "v1.0.0-rc.44" ||
		strings.Join(m.CredentialPurposes, ",") != "backend_inference,backend_management" ||
		strings.Join(m.Capabilities, ",") != "inference,health,models,quota.read,usage.read,usage.reconcile,pricing.read,accounts.read,routes.read,tokens.issue" {
		t.Fatalf("manifest %+v", m)
	}
	for _, c := range m.Capabilities {
		if got := m.CapabilityStatus(c); got != modelgateway.CapabilitySupported {
			t.Errorf("%s: %s", c, got)
		}
	}
	if len(m.OptionalCapabilities) != 1 {
		t.Fatalf("optional %v", m.OptionalCapabilities)
	}
	if m.CapabilityTiers[modelgateway.CapabilityQuotaRead] != modelgateway.TierInference {
		t.Fatalf("quota.read tier %q", m.CapabilityTiers[modelgateway.CapabilityQuotaRead])
	}
	if _, ok := m.CapabilityTiers[modelgateway.CapabilityOAuth]; ok {
		t.Fatal("New API offers no OAuth")
	}
	for _, c := range append(m.OptionalCapabilities, modelgateway.CapabilityOAuth, "accounts.write") {
		if got := m.CapabilityStatus(c); got != modelgateway.CapabilityUnsupported {
			t.Errorf("%s: %s, want unsupported", c, got)
		}
	}
	for _, c := range append(slices.Clone(m.OptionalCapabilities), modelgateway.CapabilityUsageRead, modelgateway.CapabilityRoutesRead) {
		tier, ok := m.CapabilityTiers[c]
		if !ok || !modelgateway.ValidTier(tier) {
			t.Errorf("%s has no tier", c)
		}
		if _, ok := newapi.ManagementScopes[c]; tier != modelgateway.TierInference && !ok {
			t.Errorf("%s has no PAT scope", c)
		}
	}
	for c, scopes := range newapi.ManagementScopes {
		for _, s := range scopes {
			if s == newapi.RevealScope || s == "option:write" {
				t.Errorf("%s asks for %s", c, s)
			}
		}
	}
	if _, err := json.Marshal(m); err != nil {
		t.Fatal(err)
	}
}

func TestCallProtocols(t *testing.T)                 { napiContract.RunCallProtocols(t) }
func TestCallTranslated(t *testing.T)                { napiContract.RunCallTranslated(t) }
func TestCallStreamEndsWithoutTerminal(t *testing.T) { napiContract.RunStreamEndsWithoutTerminal(t) }
func TestCallCancelAndDeadline(t *testing.T)         { napiContract.RunCancelAndDeadline(t) }
func TestCallUnsupported(t *testing.T)               { napiContract.RunUnsupported(t) }
func TestHealthAndValidate(t *testing.T)             { napiContract.RunHealthAndValidate(t) }

func TestCallErrors(t *testing.T) {
	cases := []struct {
		name       string
		fail       *newapitest.Failure
		key, model string
		class      modelgateway.ErrorClass
		status     int
		retryAfter time.Duration
	}{
		{name: "invalid token", key: "sk-NAPIWRONG", class: modelgateway.ErrorAuth, status: 401},
		{name: "missing token (refused before sending)", key: "", class: modelgateway.ErrorAuth},
		{name: "token disabled, expired or exhausted", fail: ptr(newapitest.InvalidToken()), class: modelgateway.ErrorAuth, status: 401},
		{name: "token has no access to the model", fail: ptr(newapitest.TokenModelForbidden()), class: modelgateway.ErrorAuth, status: 403},
		{name: "insufficient user quota", fail: ptr(newapitest.InsufficientQuota()), class: modelgateway.ErrorAuth, status: 403},
		{name: "channel upstream rate limited", fail: ptr(newapitest.UpstreamRateLimited("")), class: modelgateway.ErrorRateLimited, status: 429},
		{name: "rate limited with Retry-After", fail: ptr(newapitest.UpstreamRateLimited("30")), class: modelgateway.ErrorRateLimited, status: 429, retryAfter: 30 * time.Second},
		{name: "no available channel", fail: ptr(newapitest.NoAvailableChannel()), class: modelgateway.ErrorUpstreamHTTP, status: 503},
		{name: "unknown model is no available channel", model: "not-registered", class: modelgateway.ErrorUpstreamHTTP, status: 503},
		{name: "channel upstream unreachable", fail: ptr(newapitest.UpstreamRequestFailed()), class: modelgateway.ErrorUpstreamHTTP, status: 500},
	}
	for _, proto := range []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%s %s", proto, tc.name), func(t *testing.T) {
				fake, h := newEnv(t)
				if tc.fail != nil {
					fake.Fail(backendModel, *tc.fail)
				}
				key := inferenceKey
				if tc.fail == nil && tc.model == "" {
					key = tc.key
				}
				conntest.AssertErrorCall(t, h, proto, key, tc.model, tc.class, tc.status, tc.retryAfter, false, newapitest.RequestID)
			})
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestCallStreamCut(t *testing.T) {
	for _, proto := range []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses} {
		fake, h := newEnv(t)
		fake.Fail(backendModel, newapitest.Failure{DropAfterFirstEvent: true})
		_, res, err := h.Env.Call(context.Background(), t, proto, proto, true, inferenceKey)
		if modelgateway.Classify(err) != modelgateway.ErrorUpstreamStream || !res.Wrote || (res.Complete && !res.StreamFailed) {
			t.Fatalf("%s drop: %+v %v", proto, res, err)
		}
		h.Env.AssertNoLeak(t, res, err)

		fake, h = newEnv(t)
		fake.Fail(backendModel, newapitest.Failure{CutAfterFirstEvent: true})
		w, res, err := h.Env.Call(context.Background(), t, proto, proto, true, inferenceKey)
		if modelgateway.Classify(err) != modelgateway.ErrorUpstreamStream || !res.Wrote || res.Complete || !res.StreamFailed || !strings.Contains(w.Body.String(), "SECRET_UPSTREAM_ERROR") {
			t.Fatalf("%s cut: %+v %v", proto, res, err)
		}
		h.Env.AssertNoLeak(t, res, err)
	}
}
