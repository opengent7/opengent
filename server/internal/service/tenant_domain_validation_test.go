package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeTenantDomain(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{" ACME.COM ", "acme.com"},
		{"team.Acme.co.uk.", "team.acme.co.uk"},
		{"a-b.example", "a-b.example"},
		{"xn--bcher-kva.de", "xn--bcher-kva.de"},
		{"com", ""},
		{"co.uk", ""},
		{"github.io", ""},
		{"localhost", ""},
		{"127.0.0.1", ""},
		{"::1", ""},
		{"example.123", ""},
		{"example.c0m", ""},
		{"-a.example", ""},
		{"a-.example", ""},
		{"a..example", ""},
		{"a_b.example", ""},
		{"https://acme.com", ""},
		{"a@acme.com", ""},
		{"acme.com..", ""},
		{strings.Repeat("a", 64) + ".com", ""},
		{strings.Repeat("a.", 127) + "com", ""},
	} {
		t.Run(tc.input, func(t *testing.T) {
			got, err := normalizeTenantDomain(tc.input)
			if tc.want == "" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.want, got)
			}
		})
	}
}

func TestEmailDomain(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{"normalized", " User@Acme.COM ", "acme.com"},
		{"trailing dot", "user@team.acme.co.uk.", "team.acme.co.uk"},
		{"private suffix child", "user@team.github.io", "team.github.io"},
		{"public suffix", "user@co.uk", ""},
		{"private suffix", "user@github.io", ""},
		{"missing separator", "acme.com", ""},
		{"multiple separators", "user@extra@acme.com", ""},
		{"invalid domain", "user@a_b.example", ""},
		{"empty domain", "user@", ""},
		{"empty email", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, emailDomain(tc.input))
		})
	}
}
