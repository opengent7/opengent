package domain

import (
	"errors"
	"strings"
	"testing"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
)

func gatewayField(err error) string {
	var fe *GatewayFieldError
	if errors.As(err, &fe) {
		return fe.Field
	}
	return ""
}

func TestGatewayProviderSpecNormalize(t *testing.T) {
	native := GatewayProviderSpec{PluginKey: "opengent", Name: " Anthropic 主账号 ", UpstreamProvider: "anthropic"}
	external := GatewayProviderSpec{
		PluginKey: "cliproxyapi", Name: "CLIProxy", InferenceBaseURL: "https://cpa.example.com/", HasInferenceKey: true,
	}
	with := func(s GatewayProviderSpec, f func(*GatewayProviderSpec)) GatewayProviderSpec { f(&s); return s }
	cases := []struct {
		name      string
		in        GatewayProviderSpec
		kind      string
		wantField string
	}{
		{"native ok", native, GatewayKindNative, ""},
		{"native defaults to opengent", native, GatewayKindNative, ""},
		{"native forbids backend conversion", with(native, func(s *GatewayProviderSpec) { s.Conversion = GatewayConversionBackend }), "", "conversion"},
		{"native custom base url", with(native, func(s *GatewayProviderSpec) { s.UpstreamBaseURL = "https://llm.example.com/v1" }), GatewayKindNative, ""},
		{"native compatible needs url", with(native, func(s *GatewayProviderSpec) { s.UpstreamProvider = "openai_compatible" }), "", "upstream_base_url"},
		{"native unknown upstream", with(native, func(s *GatewayProviderSpec) { s.UpstreamProvider = "x" }), "", "upstream_provider"},
		{"native missing upstream", with(native, func(s *GatewayProviderSpec) { s.UpstreamProvider = "" }), "", "upstream_provider"},
		{"native forbids inference url", with(native, func(s *GatewayProviderSpec) { s.InferenceBaseURL = "https://x.example.com" }), "", "inference_base_url"},
		{"native forbids inference key", with(native, func(s *GatewayProviderSpec) { s.HasInferenceKey = true }), "", "inference_api_key"},
		{"native forbids management key", with(native, func(s *GatewayProviderSpec) { s.HasManagementKey = true }), "", "management_api_key"},
		{"native forbids scope ref", with(native, func(s *GatewayProviderSpec) { s.ExternalScopeRef = "group-1" }), "", "external_scope_ref"},
		{"external ok", external, GatewayKindExternal, ""},
		{"external backend conversion", with(external, func(s *GatewayProviderSpec) { s.Conversion = GatewayConversionBackend }), GatewayKindExternal, ""},
		{"external invalid conversion", with(external, func(s *GatewayProviderSpec) { s.Conversion = "relay" }), "", "conversion"},
		{"external with management", with(external, func(s *GatewayProviderSpec) {
			s.ManagementBaseURL, s.HasManagementKey = "https://cpa.example.com/admin", true
		}), GatewayKindExternal, ""},
		{"external management url without key", with(external, func(s *GatewayProviderSpec) { s.ManagementBaseURL = "https://cpa.example.com/admin" }), "", "management_base_url"},
		{"external management key without url", with(external, func(s *GatewayProviderSpec) { s.HasManagementKey = true }), "", "management_base_url"},
		{"external needs inference url", with(external, func(s *GatewayProviderSpec) { s.InferenceBaseURL = "" }), "", "inference_base_url"},
		{"external needs inference key", with(external, func(s *GatewayProviderSpec) { s.HasInferenceKey = false }), "", "inference_api_key"},
		{"external forbids upstream", with(external, func(s *GatewayProviderSpec) { s.UpstreamProvider = "openai" }), "", "upstream_provider"},
		{"external forbids upstream url", with(external, func(s *GatewayProviderSpec) { s.UpstreamBaseURL = "https://x.example.com" }), "", "upstream_base_url"},
		{"unknown plugin", with(native, func(s *GatewayProviderSpec) { s.PluginKey = "magpie" }), "", "plugin_key"},
		{"empty name", with(native, func(s *GatewayProviderSpec) { s.Name = "  " }), "", "name"},
		{"metadata address", with(external, func(s *GatewayProviderSpec) { s.InferenceBaseURL = "http://169.254.169.254/latest" }), "", "inference_base_url"},
		{"loopback address", with(native, func(s *GatewayProviderSpec) { s.UpstreamBaseURL = "http://127.0.0.1:8080" }), "", "upstream_base_url"},
		{"control chars in ref", with(external, func(s *GatewayProviderSpec) { s.ExternalScopeRef = "a\nb" }), "", "external_scope_ref"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, kind, err := c.in.Normalize()
			if c.wantField != "" {
				if gatewayField(err) != c.wantField || !errors.Is(err, ErrInvalidModelGateway) {
					t.Fatalf("want error on %s, got %v", c.wantField, err)
				}
				return
			}
			if err != nil || kind != c.kind {
				t.Fatalf("got kind %q err %v", kind, err)
			}
			if strings.HasSuffix(out.InferenceBaseURL, "/") || out.Name != strings.TrimSpace(c.in.Name) {
				t.Fatalf("not normalized: %+v", out)
			}
		})
	}
}

func TestNormalizeGatewayURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"":                                  true,
		"https://api.anthropic.com":         true,
		"http://10.0.0.5:8317/v1":           true,
		"http://169.254.169.254/":           false,
		"http://[fd00:ec2::254]/":           false,
		"http://metadata.google.internal/x": false,
		"http://localhost:3000":             false,
		"http://[::1]:80":                   false,
		"http://0.0.0.0":                    false,
		"ftp://example.com":                 false,
		"https://example.com/?a=1":          false,
	} {
		if _, err := NormalizeGatewayURL(raw); (err == nil) != ok {
			t.Errorf("%q: err=%v, want ok=%v", raw, err, ok)
		}
	}
	for raw, forbidden := range map[string]bool{
		"http://169.254.169.254/":    true,
		"http://[::ffff:a9fe:a9fe]/": true,
		"http://metadata.goog/":      true,
		"http://2852039166/":         true,
		"http://localhost:3000":      false,
		"http://127.0.0.1:8080":      false,
	} {
		_, err := NormalizeGatewayURL(raw)
		if err == nil || errors.Is(err, egress.ErrForbiddenDestination) != forbidden {
			t.Errorf("%q: err=%v, want forbidden=%v", raw, err, forbidden)
		}
	}
	_, _, err := GatewayProviderSpec{
		PluginKey: GatewayPluginCLIProxyAPI, Name: "x", InferenceBaseURL: "http://169.254.169.254", HasInferenceKey: true,
	}.Normalize()
	var fe *GatewayFieldError
	if !errors.As(err, &fe) || fe.Field != "inference_base_url" || !errors.Is(err, egress.ErrForbiddenDestination) || !errors.Is(err, ErrInvalidModelGateway) {
		t.Errorf("spec: %v", err)
	}
}

func TestValidateNewAccount(t *testing.T) {
	cases := []struct {
		kind, auth, field string
	}{
		{GatewayKindNative, AccountAuthAPIKey, ""},
		{GatewayKindNative, AccountAuthOAuthSubscription, "auth_kind"},
		{GatewayKindNative, AccountAuthDeviceCode, "auth_kind"},
		{GatewayKindNative, "password", "auth_kind"},
		{GatewayKindExternal, AccountAuthAPIKey, "provider_id"},
	}
	for _, c := range cases {
		if got := gatewayField(ValidateNewAccount(c.kind, c.auth)); got != c.field {
			t.Errorf("%s/%s: field %q, want %q", c.kind, c.auth, got, c.field)
		}
	}
	for status, ok := range map[string]bool{"active": true, "disabled": true, "error": false, "pending_authorization": false} {
		if (ValidateAccountStatus(status) == nil) != ok {
			t.Errorf("account status %s", status)
		}
	}
	if _, err := NormalizeAccountLabel(strings.Repeat("a", 101)); err == nil {
		t.Error("long labels must be rejected")
	}
	if l, err := NormalizeAccountLabel(" team key "); err != nil || l != "team key" {
		t.Errorf("label: %q %v", l, err)
	}
}

func TestCatalogEntrySpecNormalize(t *testing.T) {
	base := CatalogEntrySpec{BackendModel: "claude-sonnet-5", ModelSlug: "claude-sonnet", Protocols: []string{"chat", "anthropic", "chat"}}
	out, err := base.Normalize(GatewayKindNative)
	if err != nil || len(out.Protocols) != 2 || out.Protocols[0] != "anthropic" {
		t.Fatalf("normalize: %+v %v", out, err)
	}
	with := func(f func(*CatalogEntrySpec)) CatalogEntrySpec { s := base; f(&s); return s }
	cases := []struct {
		name, kind, field string
		in                CatalogEntrySpec
	}{
		{"route ref on native", GatewayKindNative, "backend_route_ref", with(func(s *CatalogEntrySpec) { s.BackendRouteRef = "group-a" })},
		{"route ref on external", GatewayKindExternal, "", with(func(s *CatalogEntrySpec) { s.BackendRouteRef = "group-a" })},
		{"bad slug", GatewayKindNative, "model_slug", with(func(s *CatalogEntrySpec) { s.ModelSlug = "-x" })},
		{"bad backend model", GatewayKindNative, "backend_model", with(func(s *CatalogEntrySpec) { s.BackendModel = "a b" })},
		{"no protocols", GatewayKindNative, "protocols", with(func(s *CatalogEntrySpec) { s.Protocols = nil })},
		{"unknown protocol", GatewayKindNative, "protocols", with(func(s *CatalogEntrySpec) { s.Protocols = []string{"unknown_proto"} })},
		{"negative context", GatewayKindNative, "context_tokens", with(func(s *CatalogEntrySpec) { s.ContextTokens = -1 })},
	}
	for _, c := range cases {
		_, err := c.in.Normalize(c.kind)
		if got := gatewayField(err); got != c.field {
			t.Errorf("%s: field %q (%v), want %q", c.name, got, err, c.field)
		}
	}
}

func TestNormalizeRouteMembers(t *testing.T) {
	m := func(p, model, proto string, w int32) RouteMember {
		return RouteMember{ProviderID: p, BackendModel: model, Protocol: proto, Weight: w}
	}
	out, err := NormalizeRouteMembers([]RouteMember{m("mgw_a", "m1", "anthropic", 0), m("mgw_b", "m1", "anthropic", 5), m("mgw_a", "m1", "chat", 1)})
	if err != nil || len(out) != 3 || out[0].Priority != 0 || out[2].Priority != 2 || out[0].Weight != 1 || out[1].Weight != 5 {
		t.Fatalf("members: %+v %v", out, err)
	}
	if out, err := NormalizeRouteMembers(nil); err != nil || len(out) != 0 {
		t.Fatal("drafts may be empty")
	}
	many := make([]RouteMember, MaxRouteMembers+1)
	for i := range many {
		many[i] = m("mgw_a", "m"+strings.Repeat("x", i+1), "chat", 1)
	}
	cases := map[string]struct {
		in    []RouteMember
		field string
	}{
		"too many":       {many, "members"},
		"duplicate":      {[]RouteMember{m("mgw_a", "m1", "chat", 1), m("mgw_a", "m1", "chat", 2)}, "members[1]"},
		"no provider":    {[]RouteMember{m("", "m1", "chat", 1)}, "members[0].provider_id"},
		"bad model":      {[]RouteMember{m("mgw_a", "", "chat", 1)}, "members[0].backend_model"},
		"bad protocol":   {[]RouteMember{m("mgw_a", "m1", "unknown_proto", 1)}, "members[0].protocol"},
		"weight too big": {[]RouteMember{m("mgw_a", "m1", "chat", MaxRouteWeight+1)}, "members[0].weight"},
		"weight < 0":     {[]RouteMember{m("mgw_a", "m1", "chat", -1)}, "members[0].weight"},
	}
	for name, c := range cases {
		_, err := NormalizeRouteMembers(c.in)
		if got := gatewayField(err); got != c.field {
			t.Errorf("%s: field %q (%v), want %q", name, got, err, c.field)
		}
	}
	for strategy, ok := range map[string]bool{"order": true, "weighted": true, "smart": false, "": false, "WEIGHTED": false} {
		if (ValidateRouteStrategy(strategy) == nil) != ok {
			t.Errorf("strategy %q: want ok=%v", strategy, ok)
		}
	}
	for w, ok := range map[int32]bool{0: true, 1: true, 50: true, MaxRouteWeight: true, MaxRouteWeight + 1: false, 1000: false, -1: false} {
		_, err := NormalizeRouteMembers([]RouteMember{m("mgw_a", "m1", "chat", w)})
		if (err == nil) != ok {
			t.Errorf("weight %d: %v, want ok=%v", w, err, ok)
		}
	}
}

func TestAccountLimits(t *testing.T) {
	n := func(v int32) *int32 { return &v }
	cases := []struct {
		name          string
		in            AccountLimits
		field         string
		conc, rpm     int
		defConc, defR int
	}{
		{"defaults", AccountLimits{}, "", 4, 60, 4, 60},
		{"zero means unlimited", AccountLimits{MaxConcurrency: n(0), MaxRPM: n(0)}, "", 0, 0, 4, 60},
		{"override one", AccountLimits{MaxRPM: n(10)}, "", 4, 10, 4, 60},
		{"override both", AccountLimits{MaxConcurrency: n(2), MaxRPM: n(MaxAccountRPM)}, "", 2, MaxAccountRPM, 0, 0},
		{"max concurrency", AccountLimits{MaxConcurrency: n(MaxAccountConcurrency)}, "", MaxAccountConcurrency, 0, 0, 0},
		{"concurrency too big", AccountLimits{MaxConcurrency: n(MaxAccountConcurrency + 1)}, "limits.max_concurrency", 0, 0, 0, 0},
		{"concurrency negative", AccountLimits{MaxConcurrency: n(-1)}, "limits.max_concurrency", 0, 0, 0, 0},
		{"rpm too big", AccountLimits{MaxRPM: n(MaxAccountRPM + 1)}, "limits.max_rpm", 0, 0, 0, 0},
		{"rpm negative", AccountLimits{MaxRPM: n(-5)}, "limits.max_rpm", 0, 0, 0, 0},
	}
	for _, c := range cases {
		err := c.in.Validate()
		if got := gatewayField(err); got != c.field {
			t.Errorf("%s: field %q (%v), want %q", c.name, got, err, c.field)
		}
		if c.field != "" {
			continue
		}
		if conc, rpm := c.in.Effective(c.defConc, c.defR); conc != c.conc || rpm != c.rpm {
			t.Errorf("%s: effective %d/%d, want %d/%d", c.name, conc, rpm, c.conc, c.rpm)
		}
	}
}

func TestRouteGroupStatusChange(t *testing.T) {
	cases := []struct {
		want        string
		hasRevision bool
		out         string
		ok          bool
	}{
		{RouteGroupDisabled, false, RouteGroupDisabled, true},
		{RouteGroupDisabled, true, RouteGroupDisabled, true},
		{RouteGroupPublished, true, RouteGroupPublished, true},
		{RouteGroupPublished, false, RouteGroupDraft, true},
		{RouteGroupDraft, false, RouteGroupDraft, true},
		{RouteGroupDraft, true, RouteGroupPublished, true},
		{"archived", true, "", false},
	}
	for _, c := range cases {
		got, err := RouteGroupStatusChange(c.want, c.hasRevision)
		if (err == nil) != c.ok || got != c.out {
			t.Errorf("%s/%v: got %q %v", c.want, c.hasRevision, got, err)
		}
	}
}

func TestValidatePublish(t *testing.T) {
	ok := PublishCandidate{
		Member:        RouteMember{ProviderID: "mgw_a", BackendModel: "m1", Protocol: "chat"},
		ProviderFound: true, ProviderStatus: GatewayStatusActive, EntryFound: true, EntryEnabled: true,
		EntryProtocols: []string{"anthropic", "chat"},
	}
	with := func(f func(*PublishCandidate)) PublishCandidate { c := ok; f(&c); return c }
	weighted := func(w int32) PublishCandidate { return with(func(c *PublishCandidate) { c.Member.Weight = w }) }
	cases := []struct {
		name     string
		status   string
		allowed  []string
		cands    []PublishCandidate
		index    int
		strategy string
	}{
		{"ok", RouteGroupDraft, nil, []PublishCandidate{ok}, -2, ""},
		{"republish", RouteGroupPublished, nil, []PublishCandidate{ok}, -2, ""},
		{"disabled group", RouteGroupDisabled, nil, []PublishCandidate{ok}, -1, ""},
		{"no members", RouteGroupDraft, nil, nil, -1, ""},
		{"provider gone", RouteGroupDraft, nil, []PublishCandidate{ok, with(func(c *PublishCandidate) { c.ProviderFound = false })}, 1, ""},
		{"provider disabled", RouteGroupDraft, nil, []PublishCandidate{with(func(c *PublishCandidate) { c.ProviderStatus = GatewayStatusDisabled })}, 0, ""},
		{"provider narrower than group", RouteGroupDraft, nil, []PublishCandidate{with(func(c *PublishCandidate) { c.ProviderAllowed = []string{"prj_1"} })}, 0, ""},
		{"provider covers group", RouteGroupDraft, []string{"prj_1"}, []PublishCandidate{with(func(c *PublishCandidate) { c.ProviderAllowed = []string{"prj_1", "prj_2"} })}, -2, ""},
		{"provider misses a project", RouteGroupDraft, []string{"prj_1", "prj_3"}, []PublishCandidate{with(func(c *PublishCandidate) { c.ProviderAllowed = []string{"prj_1"} })}, 0, ""},
		{"not in catalog", RouteGroupDraft, nil, []PublishCandidate{with(func(c *PublishCandidate) { c.EntryFound = false })}, 0, ""},
		{"catalog disabled", RouteGroupDraft, nil, []PublishCandidate{with(func(c *PublishCandidate) { c.EntryEnabled = false })}, 0, ""},
		{"protocol unsupported", RouteGroupDraft, nil, []PublishCandidate{with(func(c *PublishCandidate) { c.Member.Protocol = "responses" })}, 0, ""},
		{"weighted", RouteGroupDraft, nil, []PublishCandidate{weighted(3), weighted(1)}, -2, RouteStrategyWeighted},
		{"weighted max", RouteGroupPublished, nil, []PublishCandidate{weighted(MaxRouteWeight)}, -2, RouteStrategyWeighted},
		{"weighted zero weight", RouteGroupDraft, nil, []PublishCandidate{weighted(2), weighted(0)}, 1, RouteStrategyWeighted},
		{"weighted weight too big", RouteGroupDraft, nil, []PublishCandidate{weighted(MaxRouteWeight + 1)}, 0, RouteStrategyWeighted},
		{"order ignores weights", RouteGroupDraft, nil, []PublishCandidate{weighted(0)}, -2, RouteStrategyOrder},
		{"weighted no members", RouteGroupDraft, nil, nil, -1, RouteStrategyWeighted},
		{"unknown strategy", RouteGroupDraft, nil, []PublishCandidate{ok}, -1, "smart"},
	}
	for _, c := range cases {
		if c.strategy == "" {
			c.strategy = RouteStrategyOrder
		}
		err := ValidatePublish(c.status, c.strategy, c.allowed, c.cands)
		var p PublishProblem
		switch {
		case c.index == -2 && err != nil:
			t.Errorf("%s: unexpected %v", c.name, err)
		case c.index == -1 && (err == nil || errors.As(err, &p) || !errors.Is(err, ErrRouteGroupNotPublishable)):
			t.Errorf("%s: want group-level error, got %v", c.name, err)
		case c.index >= 0 && (!errors.As(err, &p) || p.Index != c.index || !errors.Is(err, ErrRouteGroupNotPublishable)):
			t.Errorf("%s: want member %d error, got %v", c.name, c.index, err)
		}
	}
}

func TestProjectScopeCovers(t *testing.T) {
	cases := []struct {
		outer, inner []string
		want         bool
	}{
		{nil, nil, true},
		{nil, []string{"a"}, true},
		{[]string{"a"}, nil, false},
		{[]string{"a", "b"}, []string{"b"}, true},
		{[]string{"a"}, []string{"a", "b"}, false},
	}
	for _, c := range cases {
		if got := ProjectScopeCovers(c.outer, c.inner); got != c.want {
			t.Errorf("%v ⊇ %v: got %v", c.outer, c.inner, got)
		}
	}
}

func TestSecretSelectable(t *testing.T) {
	for purpose, want := range map[string]bool{
		"": true, SecretPurposeGeneral: true, SecretPurposeUpstreamCredential: false,
		SecretPurposeBackendInference: false, SecretPurposeBackendManagement: false,
	} {
		if SecretSelectable(purpose) != want {
			t.Errorf("%q: want %v", purpose, want)
		}
	}
}

func TestCanDeleteRouteGroup(t *testing.T) {
	for status, ok := range map[string]bool{RouteGroupDraft: true, RouteGroupDisabled: true, RouteGroupPublished: false} {
		if err := CanDeleteRouteGroup(status); (err == nil) != ok || (!ok && !errors.Is(err, ErrRouteGroupInUse)) {
			t.Errorf("%s: %v", status, err)
		}
	}
}

func TestIsOfficialCloudHostAndSavedCloudProbeURL(t *testing.T) {
	for _, tc := range []struct {
		prov string
		url  string
		want bool
	}{
		{UpstreamBedrock, "https://bedrock-runtime.us-east-1.amazonaws.com", true},
		{UpstreamBedrock, "https://bedrock.us-west-2.amazonaws.com", true},
		{UpstreamBedrock, "https://bedrock-runtime-fips.us-gov-west-1.amazonaws.com", true},
		{UpstreamBedrock, "https://bedrock-runtime.cn-north-1.amazonaws.com.cn", true},
		{UpstreamBedrock, "https://bedrock-mantle.us-east-1.api.aws", true},
		{UpstreamBedrock, "https://bedrock-runtime.us-east-1.amazonaws.com:8443", false},
		{UpstreamBedrock, "https://bedrock-runtime.evil.sub.amazonaws.com", false},
		{UpstreamBedrock, "https://bedrock..amazonaws.com", false},
		{UpstreamBedrock, "https://bedrock-runtime.us-east-1.amazonaws.com.evil.com", false},
		{UpstreamVertex, "https://aiplatform.googleapis.com", true},
		{UpstreamVertex, "https://aiplatform.googleapis.com:8443", false},
		{UpstreamVertex, "https://us-central1-aiplatform.googleapis.com", true},
		{UpstreamVertex, "https://aiplatform.us-central1.rep.googleapis.com", true},
		{UpstreamVertex, "https://evil.sub-aiplatform.googleapis.com", false},
		{UpstreamAzure, "https://corp-openai.openai.azure.com/openai/v1", true},
		{UpstreamAzure, "https://sub.corp.openai.azure.com/openai/v1", false},
	} {
		if got := IsOfficialCloudHost(tc.prov, tc.url); got != tc.want {
			t.Errorf("IsOfficialCloudHost(%q, %q) = %v, want %v", tc.prov, tc.url, got, tc.want)
		}
	}

	// Azure saved credentials must stay bound to a saved resource host, not another tenant/attacker Azure resource.
	azureSingle := SavedProviderURLSet{UpstreamProvider: UpstreamAzure, UpstreamBaseURL: "https://corp.openai.azure.com/openai/deployments/gpt4"}
	if !IsAllowedSavedCloudProbeURL(UpstreamAzure, "https://corp.openai.azure.com/openai/v1", azureSingle) {
		t.Fatal("expected Azure same-host path override to be allowed")
	}
	if IsAllowedSavedCloudProbeURL(UpstreamAzure, "https://attacker.openai.azure.com/openai/v1", azureSingle) {
		t.Fatal("Azure saved credentials must NOT be redirected to a different Azure resource host")
	}
	// Multi-prefix Azure saved provider on the same host should still allow same-host probes and block others.
	azureMultiPrefix := SavedProviderURLSet{
		UpstreamProvider: UpstreamAzure,
		ChatBaseURL:      "https://corp.openai.azure.com/openai/deployments/gpt4",
		ResponsesBaseURL: "https://corp.openai.azure.com/openai/v1",
	}
	if !IsAllowedSavedCloudProbeURL(UpstreamAzure, "https://corp.openai.azure.com/openai/models", azureMultiPrefix) {
		t.Fatal("expected multi-prefix Azure same-host probe to be allowed")
	}
	if IsAllowedSavedCloudProbeURL(UpstreamAzure, "https://attacker.openai.azure.com/openai/models", azureMultiPrefix) {
		t.Fatal("multi-prefix Azure must NOT allow another Azure resource host")
	}
	// Empty Azure saved URL set must fail closed.
	if IsAllowedSavedCloudProbeURL(UpstreamAzure, "https://corp.openai.azure.com/openai/v1", SavedProviderURLSet{UpstreamProvider: UpstreamAzure}) {
		t.Fatal("empty Azure saved URL set must fail closed")
	}
	// Bedrock & Vertex saved credentials may switch across official cloud regions/modes, even without an explicit saved BaseURL,
	// while still rejecting non-official hosts.
	bedrockCloudOnly := SavedProviderURLSet{UpstreamProvider: UpstreamBedrock}
	if !IsAllowedSavedCloudProbeURL(UpstreamBedrock, "https://bedrock-mantle.us-west-2.api.aws", bedrockCloudOnly) {
		t.Fatal("expected Bedrock official region/mode switch to be allowed")
	}
	if IsAllowedSavedCloudProbeURL(UpstreamBedrock, "https://attacker.example/v1", bedrockCloudOnly) {
		t.Fatal("Bedrock without saved BaseURL must still block arbitrary non-official hosts")
	}
}
