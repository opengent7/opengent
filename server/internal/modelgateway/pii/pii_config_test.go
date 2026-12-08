package pii

import (
	"strings"
	"testing"
)

func TestDryRunConfigurableCategoriesAndTerms(t *testing.T) {
	cfg := Config{
		Emails:         true,
		Phones:         false,
		IPs:            true,
		Secrets:        true,
		CreditCards:    true,
		NationalIDs:    true,
		CustomTerms:    []string{"Project Apollo", "Apollo"},
		AllowlistTerms: []string{"support@acme.example", "127.0.0.1"},
	}
	in := "Email alice@example.com or support@acme.example, phone 13812345678, IP 10.20.30.40 and 127.0.0.1, secret Project Apollo!"
	res := DryRun(in, cfg)

	if strings.Contains(res.MaskedText, "alice@example.com") {
		t.Fatalf("alice@example.com should be masked: %s", res.MaskedText)
	}
	if !strings.Contains(res.MaskedText, "support@acme.example") {
		t.Fatalf("allowlisted email should stay intact: %s", res.MaskedText)
	}
	if !strings.Contains(res.MaskedText, "13812345678") {
		t.Fatalf("disabled phone category should stay intact: %s", res.MaskedText)
	}
	if strings.Contains(res.MaskedText, "10.20.30.40") {
		t.Fatalf("non-allowlisted IP should be masked: %s", res.MaskedText)
	}
	if !strings.Contains(res.MaskedText, "127.0.0.1") {
		t.Fatalf("allowlisted IP should stay intact: %s", res.MaskedText)
	}
	if strings.Contains(res.MaskedText, "Project Apollo") || strings.Contains(res.MaskedText, "Apollo") {
		t.Fatalf("custom term should be masked longest-first: %s", res.MaskedText)
	}
	if res.ReplacementCount != 3 {
		t.Fatalf("replacement_count = %d, want 3 (masked=%s)", res.ReplacementCount, res.MaskedText)
	}
}

func FuzzPIICustomTerms(f *testing.F) {
	f.Add("Contact alice@example.com about Project Apollo on 10.0.0.1", "Project Apollo", "alice@example.com")
	f.Add("__OG_PII_CUSTOM_0123456789ab__ foo bar", "CUSTOM", "bar")
	f.Add("regex metachars [a-z]+ (.*)* $$$ ^^^ \\1", "[a-z]+", "")
	f.Fuzz(func(t *testing.T, text, customTerm, allowTerm string) {
		if len(text) > 4096 || len(customTerm) > 128 || len(allowTerm) > 128 {
			return
		}
		cfg := Config{
			Emails:         true,
			Phones:         true,
			IPs:            true,
			Secrets:        true,
			CreditCards:    true,
			NationalIDs:    true,
			CustomTerms:    []string{customTerm},
			AllowlistTerms: []string{allowTerm},
		}
		res := DryRun(text, cfg)
		if res.ReplacementCount < 0 {
			t.Fatalf("negative replacement count: %d", res.ReplacementCount)
		}
	})
}
