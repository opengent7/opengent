package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	RoutePIIInherit = "inherit"
	RoutePIIForceOn = "force_on"
	RoutePIIBypass  = "bypass"

	MaxPIICustomTerms    = 100
	MaxPIIAllowlistTerms = 100
	MaxPIITermBytes      = 128
	MaxPIITestTextBytes  = 8192
)

var ErrInvalidPIIConfig = errors.New("invalid model_gateway_pii_config")

// PIIMaskingConfig controls tenant-level in-memory PII masking categories and zero-regex literal terms.
// Nil boolean pointers default to enabled (true) for Emails/Phones/Secrets/CreditCards/NationalIDs,
// and disabled (false) for IPs (opt-in to avoid masking routine dev/local IP addresses).
type PIIMaskingConfig struct {
	Emails         *bool    `json:"emails,omitempty"`
	Phones         *bool    `json:"phones,omitempty"`
	IPs            *bool    `json:"ips,omitempty"`
	Secrets        *bool    `json:"secrets,omitempty"`
	CreditCards    *bool    `json:"credit_cards,omitempty"`
	NationalIDs    *bool    `json:"national_ids,omitempty"`
	CustomTerms    []string `json:"custom_terms,omitempty"`
	AllowlistTerms []string `json:"allowlist_terms,omitempty"`
}

func boolValOrTrue(p *bool) bool {
	return p == nil || *p
}

func (c *PIIMaskingConfig) EmailsEnabled() bool      { return c == nil || boolValOrTrue(c.Emails) }
func (c *PIIMaskingConfig) PhonesEnabled() bool      { return c == nil || boolValOrTrue(c.Phones) }
func (c *PIIMaskingConfig) IPsEnabled() bool         { return c != nil && c.IPs != nil && *c.IPs }
func (c *PIIMaskingConfig) SecretsEnabled() bool     { return c == nil || boolValOrTrue(c.Secrets) }
func (c *PIIMaskingConfig) CreditCardsEnabled() bool { return c == nil || boolValOrTrue(c.CreditCards) }

func (c *PIIMaskingConfig) NationalIDsEnabled() bool { return c == nil || boolValOrTrue(c.NationalIDs) }

func normalizeTermList(field string, in []string, maxCount int) ([]string, error) {
	if len(in) > maxCount {
		return nil, fmt.Errorf("%w: %s exceeds maximum %d terms", ErrInvalidPIIConfig, field, maxCount)
	}
	var out []string
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if len(t) > MaxPIITermBytes {
			return nil, fmt.Errorf("%w: %s term exceeds %d bytes", ErrInvalidPIIConfig, field, MaxPIITermBytes)
		}
		if strings.ContainsAny(t, "\x00\r\n") {
			return nil, fmt.Errorf("%w: %s term must not contain control characters", ErrInvalidPIIConfig, field)
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out, nil
}

func (c *PIIMaskingConfig) NormalizeAndValidate() (*PIIMaskingConfig, error) {
	if c == nil {
		return nil, nil
	}
	custom, err := normalizeTermList("custom_terms", c.CustomTerms, MaxPIICustomTerms)
	if err != nil {
		return nil, err
	}
	allow, err := normalizeTermList("allowlist_terms", c.AllowlistTerms, MaxPIIAllowlistTerms)
	if err != nil {
		return nil, err
	}
	cloneBool := func(p *bool) *bool {
		if p == nil {
			return nil
		}
		v := *p
		return &v
	}
	return &PIIMaskingConfig{
		Emails:         cloneBool(c.Emails),
		Phones:         cloneBool(c.Phones),
		IPs:            cloneBool(c.IPs),
		Secrets:        cloneBool(c.Secrets),
		CreditCards:    cloneBool(c.CreditCards),
		NationalIDs:    cloneBool(c.NationalIDs),
		CustomTerms:    custom,
		AllowlistTerms: allow,
	}, nil
}

func ValidRoutePIIOverride(v string) bool {
	return v == RoutePIIInherit || v == RoutePIIForceOn || v == RoutePIIBypass
}

func EffectiveRoutePIIMasking(tenantDefault bool, override string, policyRequired bool) bool {
	if policyRequired {
		return true
	}
	switch override {
	case RoutePIIForceOn:
		return true
	case RoutePIIBypass:
		return false
	default:
		return tenantDefault
	}
}

func NormalizeRoutePIIOverride(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return RoutePIIInherit
	}
	return v
}

func PIIConfigEqual(a, b *PIIMaskingConfig) bool {
	return a.EmailsEnabled() == b.EmailsEnabled() &&
		a.PhonesEnabled() == b.PhonesEnabled() &&
		a.IPsEnabled() == b.IPsEnabled() &&
		a.SecretsEnabled() == b.SecretsEnabled() &&
		a.CreditCardsEnabled() == b.CreditCardsEnabled() &&
		a.NationalIDsEnabled() == b.NationalIDsEnabled() &&
		slices.Equal(a.safeCustom(), b.safeCustom()) &&
		slices.Equal(a.safeAllow(), b.safeAllow())
}

func (c *PIIMaskingConfig) safeCustom() []string {
	if c == nil {
		return nil
	}
	return c.CustomTerms
}

func (c *PIIMaskingConfig) safeAllow() []string {
	if c == nil {
		return nil
	}
	return c.AllowlistTerms
}
