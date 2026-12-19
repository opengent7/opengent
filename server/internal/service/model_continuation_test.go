package service

import (
	"net/url"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestContinuationCallerID(t *testing.T) {
	base := gateway.ContinuationCaller{TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1"}
	for _, tc := range []struct {
		name         string
		kind, ins, k string
		want         string
		ok           bool
	}{
		{"instance", domain.LLMCallerInstance, "ins_1", "", "ins_1", true},
		{"instance with a key", domain.LLMCallerInstance, "ins_1", "mvk_1", "", false},
		{"instance without id", domain.LLMCallerInstance, "", "", "", false},
		{"virtual key", domain.LLMCallerVirtualKey, "", "mvk_1", "mvk_1", true},
		{"virtual key bound to an instance is scoped by the key", domain.LLMCallerVirtualKey, "ins_1", "mvk_1", "mvk_1", true},
		{"virtual key without id", domain.LLMCallerVirtualKey, "ins_1", "", "", false},
		{"unknown kind", "other", "ins_1", "", "", false},
	} {
		c := base
		c.CallerKind, c.InstanceID, c.VirtualKeyID = tc.kind, tc.ins, tc.k
		id, ok := continuationCallerID(c)
		if ok != tc.ok || (ok && id != tc.want) {
			t.Errorf("%s: %q %v", tc.name, id, ok)
		}
	}
	if _, ok := continuationCallerID(gateway.ContinuationCaller{CallerKind: domain.LLMCallerInstance, InstanceID: "ins_1"}); ok {
		t.Error("a caller without tenant, project and member has no bindings")
	}
}

func TestBoundMember(t *testing.T) {
	base, _ := url.Parse("https://api.example.com")
	price := &gateway.ModelPriceSnapshot{CatalogEntryID: "mce_2"}
	rt := gateway.ModelRoute{
		RouteGroupID: "mrg_1", RevisionID: "mrr_1", Strategy: "order",
		Members: []route.Member{
			{ProviderID: "mgw_a", Accounts: []string{"mga_1", "mga_2"}},
			{ProviderID: "mgw_x", ConnectionCredential: true},
		},
		MemberIndexes: []int{0, 2},
		BaseURLs:      map[string]*url.URL{"mgw_a": base, "mgw_x": base},
		Prices:        []*gateway.ModelPriceSnapshot{nil, price},
	}
	for _, tc := range []struct {
		name     string
		b        gateway.ContinuationBinding
		ok       bool
		accounts []string
	}{
		{"native account", gateway.ContinuationBinding{MemberIndex: 0, ProviderID: "mgw_a", AccountID: "mga_2"}, true, []string{"mga_2"}},
		{"account disabled", gateway.ContinuationBinding{MemberIndex: 0, ProviderID: "mgw_a", AccountID: "mga_9"}, false, nil},
		{"external", gateway.ContinuationBinding{MemberIndex: 2, ProviderID: "mgw_x"}, true, nil},
		{"external with an account", gateway.ContinuationBinding{MemberIndex: 2, ProviderID: "mgw_x", AccountID: "mga_1"}, false, nil},
		{"member filtered out", gateway.ContinuationBinding{MemberIndex: 1, ProviderID: "mgw_a", AccountID: "mga_1"}, false, nil},
		{"index points at another connection", gateway.ContinuationBinding{MemberIndex: 2, ProviderID: "mgw_a", AccountID: "mga_1"}, false, nil},
	} {
		out, ok := boundMember(rt, tc.b)
		if ok != tc.ok {
			t.Fatalf("%s: ok %v", tc.name, ok)
		}
		if !ok {
			continue
		}
		if len(out.Members) != 1 || out.Members[0].ProviderID != tc.b.ProviderID || len(out.MemberIndexes) != 1 ||
			out.MemberIndexes[0] != tc.b.MemberIndex || out.RevisionID != "mrr_1" || len(out.BaseURLs) != 1 || out.BaseURLs[tc.b.ProviderID] != base {
			t.Fatalf("%s: %+v", tc.name, out)
		}
		if got := out.Members[0].Accounts; len(got) != len(tc.accounts) || (len(got) == 1 && got[0] != tc.accounts[0]) {
			t.Fatalf("%s: accounts %v", tc.name, got)
		}
	}
	if out, _ := boundMember(rt, gateway.ContinuationBinding{MemberIndex: 2, ProviderID: "mgw_x"}); len(out.Prices) != 1 || out.Prices[0] != price {
		t.Fatalf("price of the bound member: %+v", out.Prices)
	}

	emailsTrue := true
	piiCfg := &domain.PIIMaskingConfig{Emails: &emailsTrue}
	rt.ModelSlug = "claude-sonnet-4-5"
	rt.PIIMasking = true
	rt.PIIMaskingOverride = domain.RoutePIIBypass
	rt.PIIConfig = piiCfg
	rt.D129 = domain.EffectiveModelGatewayD129{
		PolicyRegex:              true,
		BodyCapture:              true,
		BodyCaptureMaxBytes:      4096,
		BodyCaptureRetentionDays: 7,
		UpstreamErrorEcho:        true,
	}
	rt.Policies = []domain.ModelGatewayPolicy{{
		ID:      "mgpol_1",
		Name:    "deny-all",
		Enabled: true,
		Mode:    domain.PolicyModeEnforce,
		Actions: domain.ModelGatewayPolicyActions{Deny: true},
	}}
	updatedAt := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	expAt := updatedAt.Add(time.Hour)
	rt.ProviderUpdatedAt = map[string]time.Time{
		"mgw_a": updatedAt,
		"mgw_x": updatedAt.Add(time.Minute),
	}
	rt.AccountMeta = map[string]gateway.AccountRouteMeta{
		"mga_1": {TokenVersion: 1, PlanType: "pro"},
		"mga_2": {TokenVersion: 7, PlanType: "enterprise", ExternalAccountRef: "acct_ext_2", TokenExpiresAt: &expAt},
	}
	outWithPol, ok := boundMember(rt, gateway.ContinuationBinding{MemberIndex: 0, ProviderID: "mgw_a", AccountID: "mga_2"})
	if !ok {
		t.Fatal("expected boundMember ok")
	}
	if outWithPol.ModelSlug != "claude-sonnet-4-5" || len(outWithPol.Policies) != 1 || outWithPol.Policies[0].ID != "mgpol_1" {
		t.Fatalf("boundMember dropped policies or ModelSlug: %+v", outWithPol)
	}
	if outWithPol.D129 != rt.D129 {
		t.Fatalf("boundMember dropped D129: got %+v want %+v", outWithPol.D129, rt.D129)
	}
	if outWithPol.PIIMaskingOverride != domain.RoutePIIBypass || outWithPol.PIIConfig != piiCfg {
		t.Fatalf("boundMember dropped PIIMaskingOverride or PIIConfig: override=%q cfg=%+v", outWithPol.PIIMaskingOverride, outWithPol.PIIConfig)
	}
	if got := outWithPol.ProviderUpdatedAt["mgw_a"]; !got.Equal(updatedAt) || len(outWithPol.ProviderUpdatedAt) != 1 {
		t.Fatalf("boundMember dropped ProviderUpdatedAt: %+v", outWithPol.ProviderUpdatedAt)
	}
	if got, ok := outWithPol.AccountMeta["mga_2"]; !ok || got.TokenVersion != 7 || got.PlanType != "enterprise" || got.ExternalAccountRef != "acct_ext_2" || got.TokenExpiresAt == nil || !got.TokenExpiresAt.Equal(expAt) || len(outWithPol.AccountMeta) != 1 {
		t.Fatalf("boundMember dropped AccountMeta: %+v", outWithPol.AccountMeta)
	}
}

func TestBestAutoGroupProtocolUsesUpstreamCloudConfig(t *testing.T) {
	bedrockRow := sqlc.ListEnabledCatalogEntriesForAutoGroupsRow{
		BackendModel:     "anthropic.claude-sonnet-4-5-v1:0",
		Protocols:        []string{domain.GatewayProtocolAnthropic},
		ProviderKind:     domain.GatewayKindNative,
		UpstreamProvider: domain.UpstreamBedrock,
		UpstreamConfig:   []byte(`{"aws_region":"us-east-1"}`),
	}
	if got := bestAutoGroupProtocol(bedrockRow); got != domain.GatewayProtocolAnthropic {
		t.Fatalf("bedrock bestAutoGroupProtocol = %q, want %q", got, domain.GatewayProtocolAnthropic)
	}

	vertexRow := sqlc.ListEnabledCatalogEntriesForAutoGroupsRow{
		BackendModel:     "gemini-2.5-pro",
		Protocols:        []string{domain.GatewayProtocolGemini},
		ProviderKind:     domain.GatewayKindNative,
		UpstreamProvider: domain.UpstreamVertex,
		UpstreamConfig:   []byte(`{"gcp_location":"us-central1","gcp_project_id":"demo-proj"}`),
	}
	if got := bestAutoGroupProtocol(vertexRow); got != domain.GatewayProtocolGemini {
		t.Fatalf("vertex bestAutoGroupProtocol = %q, want %q", got, domain.GatewayProtocolGemini)
	}
}
