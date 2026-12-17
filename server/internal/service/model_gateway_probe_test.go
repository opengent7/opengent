package service

import (
	"context"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeProbeClient struct {
	detectCalls int
	fetchCalls  int
}

func (f *fakeProbeClient) DetectProtocols(_ context.Context, _ gateway.ProtocolDetectRequest) (gateway.ProtocolDetectResult, error) {
	f.detectCalls++
	return gateway.ProtocolDetectResult{CheckedAt: time.Now().UTC()}, nil
}

func (f *fakeProbeClient) FetchUpstreamModels(_ context.Context, _ gateway.FetchModelsRequest) (gateway.ModelDiscoveryResult, error) {
	f.fetchCalls++
	return gateway.ModelDiscoveryResult{CheckedAt: time.Now().UTC()}, nil
}

func TestModelGatewayTransientProbeRBACValidationAndRateLimit(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC))
	st := &scopeStore{}
	prober := &fakeProbeClient{}
	s := NewModelGatewayService(st, nil, nil).WithModelSync(nil, clk, 0, nil).WithProbeClient(prober)

	if _, err := s.DetectProtocols(gatewayCtx(authz.ProjectMember), gateway.ProtocolDetectRequest{BaseURL: "https://api.openai.com/v1"}); errCode(err) != errs.CodePermissionDenied {
		t.Fatalf("member detect err = %v, want PERMISSION_DENIED", err)
	}
	if _, err := s.FetchUpstreamModels(gatewayCtx(""), gateway.FetchModelsRequest{BaseURL: "https://api.openai.com/v1"}); errCode(err) != errs.CodeNotFound {
		t.Fatalf("non-member fetch err = %v, want NOT_FOUND", err)
	}
	if _, err := s.DetectProtocols(gatewayCtx(authz.TenantAdmin), gateway.ProtocolDetectRequest{BaseURL: "http://127.0.0.1:8080/v1"}); errCode(err) != errs.CodeInvalidArgument {
		t.Fatalf("loopback detect err = %v, want INVALID_ARGUMENT", err)
	}
	if _, err := s.FetchUpstreamModels(gatewayCtx(authz.TenantAdmin), gateway.FetchModelsRequest{BaseURL: "http://169.254.169.254/latest"}); errCode(err) != errs.CodeAddressNotAllowed {
		t.Fatalf("metadata fetch err = %v, want ADDRESS_NOT_ALLOWED", err)
	}
	if _, err := s.DetectProtocols(gatewayCtx(authz.TenantAdmin), gateway.ProtocolDetectRequest{
		BaseURL: "https://api.openai.com/v1", Models: make([]string, 13),
	}); errCode(err) != errs.CodeInvalidArgument {
		t.Fatalf(">12 models err = %v, want INVALID_ARGUMENT", err)
	}
	if prober.detectCalls != 0 || prober.fetchCalls != 0 {
		t.Fatalf("rejected calls must not reach gateway: detect=%d fetch=%d", prober.detectCalls, prober.fetchCalls)
	}

	sRL := NewModelGatewayService(&scopeStore{}, nil, nil).WithModelSync(nil, clk, 0, nil).WithProbeClient(&fakeProbeClient{})
	for i := range probeRateLimitPerMinute {
		if _, err := sRL.FetchUpstreamModels(gatewayCtx(authz.TenantAdmin), gateway.FetchModelsRequest{BaseURL: "https://api.openai.com/v1"}); err != nil {
			t.Fatalf("call %d failed unexpectedly: %v", i, err)
		}
	}
	if _, err := sRL.FetchUpstreamModels(gatewayCtx(authz.TenantAdmin), gateway.FetchModelsRequest{BaseURL: "https://api.openai.com/v1"}); errCode(err) != errs.CodeRateLimited {
		t.Fatalf("11th call err = %v, want RATE_LIMITED", err)
	}

	shared := memoryProbeLimiter{mem: ratelimit.NewMemory(probeRateLimitPerMinute, time.Minute, clk)}
	repA := NewModelGatewayService(&scopeStore{}, nil, nil).WithModelSync(nil, clk, 0, nil).WithProbeClient(&fakeProbeClient{}).WithProbeLimiter(shared)
	repB := NewModelGatewayService(&scopeStore{}, nil, nil).WithModelSync(nil, clk, 0, nil).WithProbeClient(&fakeProbeClient{}).WithProbeLimiter(shared)
	for i := range probeRateLimitPerMinute {
		svc := repA
		if i%2 == 1 {
			svc = repB
		}
		if _, err := svc.FetchUpstreamModels(gatewayCtx(authz.TenantAdmin), gateway.FetchModelsRequest{BaseURL: "https://api.openai.com/v1"}); err != nil {
			t.Fatalf("shared replica call %d failed: %v", i, err)
		}
	}
	if _, err := repA.FetchUpstreamModels(gatewayCtx(authz.TenantAdmin), gateway.FetchModelsRequest{BaseURL: "https://api.openai.com/v1"}); errCode(err) != errs.CodeRateLimited {
		t.Fatalf("11th call across two replicas err = %v, want RATE_LIMITED", err)
	}
}

func TestProviderBackendChangedStrictPerProtocolAndModelsURL(t *testing.T) {
	base := sqlc.ModelGatewayProvider{
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		UpstreamProvider: domain.UpstreamOpenAICompatible,
		ChatBaseUrl:      "https://tokenrhythm.studio/v1",
	}
	sameOrigin := domain.GatewayProviderSpec{
		PluginKey:        domain.GatewayPluginOpenGent,
		UpstreamProvider: domain.UpstreamOpenAICompatible,
		ChatBaseURL:      "https://tokenrhythm.studio/v1",
		AnthropicBaseURL: "https://tokenrhythm.studio",
	}
	if providerBackendChanged(base, sameOrigin) {
		t.Fatal("adding empty sibling protocol URL on exact same origin+prefix should be allowed")
	}

	foreignModels := sameOrigin
	foreignModels.ModelsURL = "https://attacker.example/v1/models"
	if !providerBackendChanged(base, foreignModels) {
		t.Fatal("pointing models_url to a foreign host must trigger providerBackendChanged")
	}
	wrongVersionModels := sameOrigin
	wrongVersionModels.ModelsURL = "https://tokenrhythm.studio/v1beta/models"
	if !providerBackendChanged(base, wrongVersionModels) {
		t.Fatal("pointing models_url to /v1beta/models when chat_base_url is /v1 must trigger providerBackendChanged")
	}
	exactModels := sameOrigin
	exactModels.ModelsURL = "https://tokenrhythm.studio/v1/models"
	if providerBackendChanged(base, exactModels) {
		t.Fatal("setting exact effective catalog URL /v1/models should not count as backend change")
	}
	baseWithDefaultModels := base
	baseWithDefaultModels.ModelsUrl = "https://tokenrhythm.studio/v1/models"
	if providerBackendChanged(baseWithDefaultModels, sameOrigin) {
		t.Fatal("clearing an explicit models_url equal to the default catalog URL must not count as backend change")
	}
	baseWithCustomModels := base
	baseWithCustomModels.ModelsUrl = "https://catalog.other.example/models"
	if !providerBackendChanged(baseWithCustomModels, sameOrigin) {
		t.Fatal("clearing a foreign models_url must count as backend change")
	}

	diffPath := sameOrigin
	diffPath.ChatBaseURL = "https://tokenrhythm.studio/tenant-b/v1"
	if !providerBackendChanged(base, diffPath) {
		t.Fatal("changing chat_base_url path on same host must trigger providerBackendChanged")
	}

	multiHost := sqlc.ModelGatewayProvider{
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		UpstreamProvider: domain.UpstreamOpenAICompatible,
		ChatBaseUrl:      "https://a.example.com/v1",
		AnthropicBaseUrl: "https://b.example.com",
	}
	movedToB := domain.GatewayProviderSpec{
		PluginKey:        domain.GatewayPluginOpenGent,
		UpstreamProvider: domain.UpstreamOpenAICompatible,
		ChatBaseURL:      "https://a.example.com/v1",
		ResponsesBaseURL: "https://b.example.com/v1",
		AnthropicBaseURL: "https://b.example.com",
	}
	if !providerBackendChanged(multiHost, movedToB) {
		t.Fatal("multi-host provider adding responses URL on host B must trigger providerBackendChanged")
	}

	multiHostDefaultModels := sqlc.ModelGatewayProvider{
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		UpstreamProvider: domain.UpstreamOpenAICompatible,
		BaseApi:          domain.GatewayProtocolChat,
		ChatBaseUrl:      "https://chat.example/v1",
		AnthropicBaseUrl: "https://anth.example",
		ModelsUrl:        "https://chat.example/v1/models",
	}
	multiHostClearedModels := domain.GatewayProviderSpec{
		PluginKey:        domain.GatewayPluginOpenGent,
		UpstreamProvider: domain.UpstreamOpenAICompatible,
		BaseAPI:          domain.GatewayProtocolChat,
		ChatBaseURL:      "https://chat.example/v1",
		AnthropicBaseURL: "https://anth.example",
		ModelsURL:        "",
	}
	if providerBackendChanged(multiHostDefaultModels, multiHostClearedModels) {
		t.Fatal("clearing models_url matching selected chat catalog on multi-host provider must NOT count as backend change")
	}
	multiHostClearedSwitch := multiHostClearedModels
	multiHostClearedSwitch.BaseAPI = domain.GatewayProtocolAnthropic
	if !providerBackendChanged(multiHostDefaultModels, multiHostClearedSwitch) {
		t.Fatal("clearing models_url while switching base_api to another host must count as backend change")
	}
	unusedLegacyModels := sqlc.ModelGatewayProvider{
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		UpstreamProvider: domain.UpstreamOpenAICompatible,
		BaseApi:          domain.GatewayProtocolChat,
		UpstreamBaseUrl:  "https://legacy.example/v1",
		ChatBaseUrl:      "https://chat.example/v1",
		ModelsUrl:        "https://chat.example/v1/models",
	}
	unusedLegacyCleared := domain.GatewayProviderSpec{
		PluginKey:        domain.GatewayPluginOpenGent,
		UpstreamProvider: domain.UpstreamOpenAICompatible,
		BaseAPI:          domain.GatewayProtocolChat,
		UpstreamBaseURL:  "https://legacy.example/v1",
		ChatBaseURL:      "https://chat.example/v1",
		ModelsURL:        "",
	}
	if providerBackendChanged(unusedLegacyModels, unusedLegacyCleared) {
		t.Fatal("clearing equivalent models_url with unused legacy upstream_base_url must NOT count as backend change")
	}

	// Legacy single-URL provider migrated via protocol detection to equivalent per-protocol URLs on the exact same backend.
	legacyRelay := sqlc.ModelGatewayProvider{
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		UpstreamProvider: domain.UpstreamOpenAI,
		UpstreamBaseUrl:  "https://modelflare.dev",
	}
	legacyToPerProtoAll := domain.GatewayProviderSpec{
		PluginKey:        domain.GatewayPluginOpenGent,
		UpstreamProvider: domain.UpstreamOpenAI,
		ChatBaseURL:      "https://modelflare.dev/v1",
		ResponsesBaseURL: "https://modelflare.dev/v1",
		AnthropicBaseURL: "https://modelflare.dev",
	}
	if providerBackendChanged(legacyRelay, legacyToPerProtoAll) {
		t.Fatal("migrating legacy upstream_base_url to identical per-protocol wire endpoints must NOT count as backend change")
	}
	legacyToPerProtoPartial := domain.GatewayProviderSpec{
		PluginKey:        domain.GatewayPluginOpenGent,
		UpstreamProvider: domain.UpstreamOpenAI,
		ChatBaseURL:      "https://modelflare.dev/v1",
		ResponsesBaseURL: "https://modelflare.dev/v1",
	}
	if providerBackendChanged(legacyRelay, legacyToPerProtoPartial) {
		t.Fatal("migrating legacy upstream_base_url to a subset of identical per-protocol wire endpoints must NOT count as backend change")
	}
	legacyToDiffPath := legacyToPerProtoAll
	legacyToDiffPath.ChatBaseURL = "https://modelflare.dev/tenant-b/v1"
	if !providerBackendChanged(legacyRelay, legacyToDiffPath) {
		t.Fatal("migrating legacy upstream_base_url to a different path prefix MUST count as backend change")
	}
	legacyToDiffHost := legacyToPerProtoAll
	legacyToDiffHost.AnthropicBaseURL = "https://evil.example"
	if !providerBackendChanged(legacyRelay, legacyToDiffHost) {
		t.Fatal("migrating legacy upstream_base_url to a different host MUST count as backend change")
	}
	legacyClearedToOfficial := domain.GatewayProviderSpec{
		PluginKey:        domain.GatewayPluginOpenGent,
		UpstreamProvider: domain.UpstreamOpenAI,
	}
	if !providerBackendChanged(legacyRelay, legacyClearedToOfficial) {
		t.Fatal("clearing legacy upstream_base_url back to official upstream host MUST count as backend change")
	}
}

func TestMemberSurfaceSignatureDetectsProviderSwapAndEnabledToggle(t *testing.T) {
	tTrue, tFalse := true, false
	a := []domain.RouteMember{
		{ProviderID: "mgp_1", BackendModel: "gpt-5", Protocol: domain.GatewayProtocolResponses, Enabled: &tTrue},
	}
	b := []domain.RouteMember{
		{ProviderID: "mgp_2", BackendModel: "gpt-5", Protocol: domain.GatewayProtocolResponses, Enabled: &tTrue},
	}
	c := []domain.RouteMember{
		{ProviderID: "mgp_1", BackendModel: "gpt-5", Protocol: domain.GatewayProtocolResponses, Enabled: &tTrue},
		{ProviderID: "mgp_2", BackendModel: "claude", Protocol: domain.GatewayProtocolAnthropic, Enabled: &tFalse},
	}
	sigA := memberSurfaceSignature(a)
	sigB := memberSurfaceSignature(b)
	sigC := memberSurfaceSignature(c)
	if len(sigA) != 1 || len(sigB) != 1 || sigA[0] == sigB[0] {
		t.Fatalf("provider swap with identical protocol must change surface signature: a=%v b=%v", sigA, sigB)
	}
	if len(sigC) != 1 || sigC[0] != sigA[0] {
		t.Fatalf("disabled member must be excluded from surface signature: a=%v c=%v", sigA, sigC)
	}
}

func TestProbeDestinationAuthorizedAndSameModelProviderEndpoint(t *testing.T) {
	prov := sqlc.ModelGatewayProvider{
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		UpstreamProvider: domain.UpstreamOpenAICompatible,
		UpstreamBaseUrl:  "https://vendor.example/v1",
	}
	same := "https://vendor.example/v1"
	sameBeta := "https://vendor.example/v1beta"
	sameModels := "https://vendor.example/v1/models"
	foreign := "https://attacker.example/v1"
	foreignModels := "https://attacker.example/v1/models"
	if !probeDestinationAuthorized(prov, nil, &same, nil, nil, nil, nil, nil, transientProbeCleared{}) {
		t.Fatal("unchanged base_url must be authorized")
	}
	if !probeDestinationAuthorized(prov, nil, &sameBeta, nil, nil, nil, nil, &sameModels, transientProbeCleared{}) {
		t.Fatal("same origin+prefix /v1beta and /v1/models must be authorized")
	}
	if probeDestinationAuthorized(prov, nil, &foreign, nil, nil, nil, nil, nil, transientProbeCleared{}) {
		t.Fatal("foreign base_url override must be rejected")
	}
	if probeDestinationAuthorized(prov, nil, nil, nil, nil, nil, nil, &foreignModels, transientProbeCleared{}) {
		t.Fatal("foreign models_url override must be rejected")
	}

	// Cloudflare AI Gateway path-tenanted isolation: same host, different tenant path prefix must be rejected.
	cfProv := sqlc.ModelGatewayProvider{
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		UpstreamProvider: domain.UpstreamOpenAICompatible,
		ChatBaseUrl:      "https://gateway.ai.cloudflare.com/v1/acct-a/gw1/openai/v1",
	}
	cfSame := "https://gateway.ai.cloudflare.com/v1/acct-a/gw1/openai/v1beta"
	cfOtherTenant := "https://gateway.ai.cloudflare.com/v1/acct-b/gw1/openai/v1"
	cfOtherModels := "https://gateway.ai.cloudflare.com/v1/acct-b/gw1/openai/v1/models"
	if !probeDestinationAuthorized(cfProv, nil, nil, &cfSame, nil, nil, nil, nil, transientProbeCleared{}) {
		t.Fatal("Cloudflare same account/gateway /v1beta tweak must be authorized")
	}
	if probeDestinationAuthorized(cfProv, nil, nil, &cfOtherTenant, nil, nil, nil, nil, transientProbeCleared{}) {
		t.Fatal("Cloudflare different account path prefix on same host must be rejected")
	}
	if probeDestinationAuthorized(cfProv, nil, nil, nil, nil, nil, nil, &cfOtherModels, transientProbeCleared{}) {
		t.Fatal("Cloudflare models_url pointing to another account path prefix must be rejected")
	}

	// Cloud templated destination changes (Vertex project / Azure host) must be rejected.
	vertexProv := sqlc.ModelGatewayProvider{
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		UpstreamProvider: domain.UpstreamVertex,
		UpstreamConfig:   []byte(`{"gcp_project_id":"corp-prod","gcp_location":"us-central1"}`),
	}
	otherVertex := &domain.UpstreamCloudConfig{GCPProjectID: "attacker-proj", GCPLocation: "us-central1"}
	if probeDestinationAuthorized(vertexProv, otherVertex, nil, nil, nil, nil, nil, nil, transientProbeCleared{}) {
		t.Fatal("Vertex gcp_project_id change must be rejected")
	}
	azureProv := sqlc.ModelGatewayProvider{
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		UpstreamProvider: domain.UpstreamAzure,
		ChatBaseUrl:      "https://corp-east.openai.azure.com/openai/v1",
	}
	otherAzureURL := "https://attacker-res.openai.azure.com/openai/v1"
	if probeDestinationAuthorized(azureProv, nil, nil, &otherAzureURL, nil, nil, nil, nil, transientProbeCleared{}) {
		t.Fatal("Azure resource host change must be rejected")
	}

	// Clearing custom URL on an openai provider falls back to api.openai.com, which is a different destination.
	relayOpenAI := sqlc.ModelGatewayProvider{
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		UpstreamProvider: domain.UpstreamOpenAI,
		ChatBaseUrl:      "https://relay.example.com/v1",
	}
	if probeDestinationAuthorized(relayOpenAI, nil, nil, nil, nil, nil, nil, nil, transientProbeCleared{chat: true}) {
		t.Fatal("clearing custom chat_base_url to fall back to api.openai.com must be rejected")
	}

	if sameModelProviderEndpoint(domain.ModelProviderOpenAI, "https://vendor.example/v1", domain.ModelProviderOpenAI, "https://attacker.example/v1") {
		t.Fatal("foreign base_url must fail sameModelProviderEndpoint")
	}
	if !sameModelProviderEndpoint(domain.ModelProviderOpenAI, "https://vendor.example", domain.ModelProviderOpenAI, "https://vendor.example/v1") {
		t.Fatal("same-origin /v1 tweak must pass sameModelProviderEndpoint")
	}
	if sameModelProviderEndpoint(domain.ModelProviderAnthropic, "", domain.ModelProviderOpenAI, "") {
		t.Fatal("switching default official provider host must fail sameModelProviderEndpoint")
	}
}
