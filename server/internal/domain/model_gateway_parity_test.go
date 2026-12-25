package domain

import "testing"

func TestGatewayProviderSpecPerProtocolURLsAndOfficialGemini(t *testing.T) {
	spec, kind, err := (GatewayProviderSpec{
		PluginKey:        GatewayPluginOpenGent,
		Name:             "TokenRhythm",
		BaseAPI:          GatewayProtocolChat,
		ChatBaseURL:      "https://tokenrhythm.studio/v1/",
		ResponsesBaseURL: "https://tokenrhythm.studio/v1",
		AnthropicBaseURL: "https://tokenrhythm.studio",
		ModelsURL:        "https://tokenrhythm.studio/v1/models",
		AuthHeader:       GatewayAuthHeaderBoth,
	}).Normalize()
	if err != nil {
		t.Fatalf("Normalize failed: %v", err)
	}
	if kind != GatewayKindNative {
		t.Fatalf("kind = %q, want native", kind)
	}
	if spec.UpstreamProvider != UpstreamOpenAICompatible {
		t.Fatalf("auto-derived upstream_provider = %q, want openai_compatible", spec.UpstreamProvider)
	}
	if spec.UpstreamBaseURL != "https://tokenrhythm.studio/v1" {
		t.Fatalf("PrimaryLegacyURL fallback = %q", spec.UpstreamBaseURL)
	}

	zhipu, _, err := (GatewayProviderSpec{
		PluginKey:   GatewayPluginOpenGent,
		Name:        "Zhipu",
		ChatBaseURL: "https://open.bigmodel.cn/api/paas/v4",
	}).Normalize()
	if err != nil {
		t.Fatalf("Zhipu Normalize failed: %v", err)
	}
	resolved, ok := ResolveNativeProviderURLWithGemini(zhipu.UpstreamProvider, UpstreamCloudConfig{}, zhipu.UpstreamBaseURL, zhipu.ChatBaseURL, "", "", "", GatewayProtocolChat)
	if !ok || resolved.Raw != "https://open.bigmodel.cn/api/paas/v4" || resolved.PathStyle != GatewayPathStyleVersioned {
		t.Fatalf("ResolveNativeProviderURLWithGemini(zhipu) = %+v, %v", resolved, ok)
	}

	gem, ok := OfficialProviderURL(UpstreamGemini, GatewayProtocolChat)
	if !ok || gem.Raw != "https://generativelanguage.googleapis.com/v1beta/openai" || gem.PathStyle != GatewayPathStyleVersioned {
		t.Fatalf("OfficialProviderURL(gemini) = %+v, %v", gem, ok)
	}
}

func TestCompilePublishSnapshotEnabledOnlyManualAndTargetMemberRef(t *testing.T) {
	tr, fa := true, false
	draft := []RouteMember{
		{ID: "mrm_a", ProviderID: "mgw_1", BackendModel: "m1", Protocol: "chat", Priority: 0, Weight: 1, Enabled: &fa},
		{ID: "mrm_b", ProviderID: "mgw_1", BackendModel: "m2", Protocol: "chat", Priority: 1, Weight: 2, Enabled: &tr, ReasoningEffort: "high"},
		{ID: "mrm_c", ProviderID: "mgw_2", BackendModel: "m3", Protocol: "anthropic", Priority: 2, Weight: 3, Enabled: &tr},
	}
	plugins := map[string]string{"mgw_1": "opengent", "mgw_2": "opengent"}
	cr := &ContentRoutingPolicy{
		Rules: []ContentRoutingRule{
			{Name: "to-disabled", TargetMemberRef: "mrm_a", TargetMemberIndex: 0},
			{Name: "to-c", TargetMemberRef: "mrm_c", TargetMemberIndex: 2, ReasoningEffort: "medium"},
		},
	}

	snap, members := CompilePublishSnapshot(
		RouteStrategyFastest, RouteAffinityAuto, RouteSinkKeep,
		30, 60, "", draft, plugins, cr,
	)
	if snap.Strategy != RouteStrategyFastest || snap.AffinityMode != RouteAffinityAuto || snap.SinkMode != RouteSinkKeep {
		t.Fatalf("unexpected strategy snapshot: %+v", snap)
	}
	if len(members) != 2 || members[0].ID != "mrm_b" || members[1].ID != "mrm_c" {
		t.Fatalf("expected enabled members [mrm_b, mrm_c], got %+v", members)
	}
	if snap.ContentRouting == nil || len(snap.ContentRouting.Rules) != 1 || snap.ContentRouting.Rules[0].TargetMemberIndex != 1 {
		t.Fatalf("expected rule remapped to index 1 (and disabled rule dropped), got %+v", snap.ContentRouting)
	}

	mSnap, mMembers := CompilePublishSnapshot(
		RouteStrategyManual, RouteAffinitySession, RouteSinkSink,
		0, 0, "mrm_c", draft, plugins, cr,
	)
	if mSnap.Strategy != RouteStrategyOrder || mSnap.DisplayStrategy != RouteStrategyManual || mSnap.ManualMemberRef != "mrm_c" {
		t.Fatalf("unexpected manual snapshot: %+v", mSnap)
	}
	if mSnap.ContentRouting != nil {
		t.Fatalf("manual strategy should omit content routing in snapshot")
	}
	if len(mMembers) != 1 || mMembers[0].ID != "mrm_c" {
		t.Fatalf("manual snapshot should contain only mrm_c, got %+v", mMembers)
	}

	hasURL := true
	cands := []PublishCandidate{
		{Member: draft[0], ProviderFound: true, ProviderStatus: GatewayStatusActive, ProviderHasURL: &hasURL, EntryFound: true, EntryEnabled: true, EntryProtocols: []string{"chat"}},
		{Member: draft[1], ProviderFound: true, ProviderStatus: GatewayStatusActive, ProviderHasURL: &hasURL, EntryFound: true, EntryEnabled: true, EntryProtocols: []string{"chat"}},
	}
	if err := ValidatePublishWithManual(RouteGroupDraft, RouteStrategyManual, "mrm_a", nil, cands); err == nil {
		t.Fatalf("expected error when manual_member_ref points to disabled member")
	}

	brokenSibling := PublishCandidate{Member: draft[2], ProviderFound: false}
	okManual := PublishCandidate{Member: draft[1], ProviderFound: true, ProviderStatus: GatewayStatusActive, ProviderHasURL: &hasURL, EntryFound: true, EntryEnabled: true, EntryProtocols: []string{"chat"}}
	if err := ValidatePublishWithManual(RouteGroupDraft, RouteStrategyManual, "mrm_b", nil, []PublishCandidate{okManual, brokenSibling}); err != nil {
		t.Fatalf("manual publish should validate only selected member, got err=%v", err)
	}
}

func TestResolveNativeProviderURLNoCrossProtocolFallbackAndSavedOverrides(t *testing.T) {
	spec, _, err := (GatewayProviderSpec{
		PluginKey:        GatewayPluginOpenGent,
		Name:             "Anthropic Relay",
		AnthropicBaseURL: "https://relay.example.com/api/anthropic",
	}).Normalize()
	if err != nil {
		t.Fatalf("Normalize failed: %v", err)
	}
	if spec.UpstreamProvider != UpstreamOpenAICompatible {
		t.Fatalf("expected openai_compatible (no official fallback), got %q", spec.UpstreamProvider)
	}
	if u, ok := ResolveNativeProviderURLWithGemini(spec.UpstreamProvider, UpstreamCloudConfig{}, spec.UpstreamBaseURL, spec.ChatBaseURL, spec.ResponsesBaseURL, spec.AnthropicBaseURL, "", GatewayProtocolChat); ok {
		t.Fatalf("chat must NOT fall back when only anthropic_base_url is set, got %+v", u)
	}
	if u, ok := ResolveNativeProviderURLWithGemini(spec.UpstreamProvider, UpstreamCloudConfig{}, spec.UpstreamBaseURL, spec.ChatBaseURL, spec.ResponsesBaseURL, spec.AnthropicBaseURL, "", GatewayProtocolAnthropic); !ok || u.Raw != "https://relay.example.com/api/anthropic" {
		t.Fatalf("anthropic URL = %+v ok=%v", u, ok)
	}

	for _, bad := range []string{
		"http://0x7f000001/v1",
		"http://127.1/v1",
		"http://１２７.０.０.１/v1",
		"http://127。0。0。1/v1",
		"http://ｌｏｃａｌｈｏｓｔ/v1",
		"http://１６９.２５４.１６９.２５４/v1",
		"http://[::ffff:127.0.0.1]/v1",
		"http://[64:ff9b::127.0.0.1]/v1",
		"http://[64:ff9b:1::127.0.0.1]/v1",
		"http://[64:ff9b:1:0:7f:0:100:0]/v1",
		"http://[64:ff9b:1:0:7f:0:100:beef]/v1",
		"http://[64:ff9b:1:7f:0:1::]/v1",
		"http://[64:ff9b:1:7f:0:1:dead:beef]/v1",
		"http://[64:ff9b:1:7f00:0:100::]/v1",
		"http://[64:ff9b:1:7f00:0:100:dead:beef]/v1",
		"http://[64:ff9b:1:0:a9:fe:a9fe:beef]/v1",
	} {
		if _, err := NormalizeGatewayURL(bad); err == nil {
			t.Fatalf("NormalizeGatewayURL(%q) must reject loopback/forbidden form", bad)
		}
	}

	en := true
	members := []RouteMember{
		{ID: "mrm_real_1", ProviderID: "mgw_1", BackendModel: "m1", Protocol: "chat", Priority: 0, Enabled: &en},
		{ID: "mrm_real_2", ProviderID: "mgw_1", BackendModel: "m2", Protocol: "chat", Priority: 1, Enabled: &en},
	}
	idMap := map[string]string{"draft_1": "mrm_real_1", "draft_2": "mrm_real_2"}
	hasTools := true
	cr := &ContentRoutingPolicy{
		Rules: []ContentRoutingRule{{Name: "r1", HasTools: &hasTools, TargetMemberIndex: 0, TargetMemberRef: "draft_2"}},
	}
	rm, rcr, err := ResolveAndValidateMemberRefs(members, "draft_2", cr, idMap)
	if err != nil || rm != "mrm_real_2" || rcr.Rules[0].TargetMemberRef != "mrm_real_2" || rcr.Rules[0].TargetMemberIndex != 1 {
		t.Fatalf("remapped manual=%q cr=%+v err=%v", rm, rcr, err)
	}
	if _, _, err := ResolveAndValidateMemberRefs(members, "mrm_missing", nil, idMap); err == nil {
		t.Fatal("dangling manual_member_ref must fail validation")
	}
	badCR := &ContentRoutingPolicy{
		Rules: []ContentRoutingRule{{Name: "r1", HasTools: &hasTools, TargetMemberIndex: 0, TargetMemberRef: "mrm_missing"}},
	}
	if _, _, err := ResolveAndValidateMemberRefs(members, "", badCR, idMap); err == nil {
		t.Fatal("dangling target_member_ref must fail validation")
	}
}

func TestSameOriginAndCatalogAllowEscapedSpaceRejectEncodedSlash(t *testing.T) {
	u := "https://vendor.example/tenant%20one/v1"
	norm, err := NormalizeGatewayURL(u)
	if err != nil || norm != u {
		t.Fatalf("NormalizeGatewayURL(%q) = %q, %v", u, norm, err)
	}
	if !SameOriginAndPrefix(u, u) {
		t.Fatalf("SameOriginAndPrefix(%q, %q) must be true", u, u)
	}
	if !SameOriginAndPrefix(u, "https://vendor.example/tenant%20one") {
		t.Fatalf("SameOriginAndPrefix should match version-stripped sibling with escaped space")
	}
	if SameOriginAndPrefix(u, "https://vendor.example/tenant%20one%2fv1") {
		t.Fatalf("encoded slash %%2f must still be rejected by SameOriginAndPrefix")
	}
}
