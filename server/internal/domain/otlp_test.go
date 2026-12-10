package domain

import "testing"

func TestValidateTenantOTLPEndpoint(t *testing.T) {
	t.Parallel()
	valid := []struct {
		in   string
		want string
	}{
		{"https://otlp.example.com/otlp/", "https://otlp.example.com/otlp"},
		{"https://otlp-gateway.grafana.net/otlp", "https://otlp-gateway.grafana.net/otlp"},
	}
	for _, tc := range valid {
		got, err := ValidateTenantOTLPEndpoint(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ValidateTenantOTLPEndpoint(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}
	invalid := []string{
		"http://otlp.example.com/otlp",
		"https://user:pass@otlp.example.com/otlp",
		"https://otlp.example.com/otlp?api_key=secret",
		"https://otlp.example.com/otlp#frag",
		"https://127.0.0.1:4318",
		"https://169.254.169.254/latest",
	}
	for _, in := range invalid {
		if got, err := ValidateTenantOTLPEndpoint(in); err == nil {
			t.Errorf("ValidateTenantOTLPEndpoint(%q) = %q, want error", in, got)
		}
	}
}
