package domain

import (
	"slices"
	"testing"
)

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

func TestValidateOTLPHeaders(t *testing.T) {
	t.Parallel()
	clean, names, err := ValidateOTLPHeaders(map[string]string{
		" X-Custom ":    " val ",
		"Authorization": "Bearer abc",
	})
	if err != nil {
		t.Fatalf("valid headers rejected: %v", err)
	}
	if !slices.Equal(names, []string{"Authorization", "X-Custom"}) || clean["X-Custom"] != "val" || clean["Authorization"] != "Bearer abc" {
		t.Fatalf("unexpected clean=%v names=%v", clean, names)
	}
	for _, tc := range []struct {
		name    string
		headers map[string]string
	}{
		{"trimmed collision", map[string]string{"X-Foo": "1", " X-Foo ": "2"}},
		{"case-insensitive collision", map[string]string{"Authorization": "Bearer a", "authorization": "Bearer b"}},
		{"empty value", map[string]string{"X-Foo": "   "}},
		{"forbidden header", map[string]string{"Host": "example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if clean, names, err := ValidateOTLPHeaders(tc.headers); err == nil {
				t.Fatalf("expected error, got clean=%v names=%v", clean, names)
			}
		})
	}
}
