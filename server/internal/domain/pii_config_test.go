package domain

import "testing"

func TestPIIMaskingConfigDefaults(t *testing.T) {
	var nilCfg *PIIMaskingConfig
	if !nilCfg.EmailsEnabled() || !nilCfg.PhonesEnabled() || !nilCfg.SecretsEnabled() || !nilCfg.CreditCardsEnabled() || !nilCfg.NationalIDsEnabled() {
		t.Fatal("nil config should enable default PII categories except IPs")
	}
	if nilCfg.IPsEnabled() {
		t.Fatal("nil config must default IPsEnabled() to false (matching gateway pii.DefaultConfig)")
	}

	emptyCfg := &PIIMaskingConfig{}
	if emptyCfg.IPsEnabled() {
		t.Fatal("empty config with nil IPs pointer must default IPsEnabled() to false")
	}
	tr := true
	onCfg := &PIIMaskingConfig{IPs: &tr}
	if !onCfg.IPsEnabled() {
		t.Fatal("explicit IPs=true must enable IPsEnabled()")
	}
}

func TestEffectiveRoutePIIMasking(t *testing.T) {
	if !EffectiveRoutePIIMasking(false, RoutePIIBypass, true) {
		t.Fatal("policyRequired must override bypass")
	}
	if !EffectiveRoutePIIMasking(false, RoutePIIForceOn, false) {
		t.Fatal("force_on must enable masking when tenant default is off")
	}
	if EffectiveRoutePIIMasking(true, RoutePIIBypass, false) {
		t.Fatal("bypass must disable masking when policyRequired is false")
	}
	if !EffectiveRoutePIIMasking(true, RoutePIIInherit, false) {
		t.Fatal("inherit must follow tenant default=true")
	}
	if EffectiveRoutePIIMasking(false, RoutePIIInherit, false) {
		t.Fatal("inherit must follow tenant default=false")
	}
}
