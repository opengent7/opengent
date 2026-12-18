package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	EnvPersonalLoginDrivers = "OPENGENT_PERSONAL_LOGIN_DRIVERS"

	ProviderRequestModeGateway       = "gateway"
	ProviderRequestModePersonalLogin = "personal_login"

	ProviderRequestStatusPending  = "pending"
	ProviderRequestStatusApproved = "approved"
	ProviderRequestStatusRejected = "rejected"

	MaxProviderRequestReasonLength = 1000
)

var (
	ErrInvalidPersonalLoginDriver    = errors.New("driver does not support personal subscription login")
	ErrPersonalLoginPlatformDisabled = errors.New("platform personal provider login master switch is disabled")
	ErrPersonalLoginDriverNotAllowed = errors.New("driver is not in the platform personal login allowlist")
	ErrInvalidProviderRequestMode    = errors.New("requested_mode must be gateway or personal_login")
	ErrInvalidProviderRequestReason  = errors.New("reason is required and must be at most 1000 characters")
	ErrInvalidProviderRequestStatus  = errors.New("status must be pending, approved, or rejected")
	ErrMemberProviderRequestsOff     = errors.New("member provider requests are disabled by tenant policy")
)

type PlatformProviderPolicy struct {
	AllowPersonalProviderLogin  bool     `json:"allow_personal_provider_login"`
	AllowedPersonalLoginDrivers []string `json:"allowed_personal_login_drivers"`
}

func DefaultPlatformProviderPolicy() PlatformProviderPolicy {
	return PlatformProviderPolicy{
		AllowPersonalProviderLogin:  false,
		AllowedPersonalLoginDrivers: []string{},
	}
}

func ParsePlatformProviderPolicy(raw []byte) (PlatformProviderPolicy, error) {
	p := DefaultPlatformProviderPolicy()
	if len(raw) == 0 {
		return p, nil
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, fmt.Errorf("parse platform provider policy: %w", err)
	}
	p.AllowedPersonalLoginDrivers = CanonicalPersonalLoginDriversLenient(p.AllowedPersonalLoginDrivers)
	return p, nil
}

func (p PlatformProviderPolicy) NormalizeAndValidate() (PlatformProviderPolicy, error) {
	drivers, err := ValidatePersonalLoginDrivers(p.AllowedPersonalLoginDrivers)
	if err != nil {
		return p, err
	}
	p.AllowedPersonalLoginDrivers = drivers
	return p, nil
}

func (p PlatformProviderPolicy) JSON() []byte {
	if p.AllowedPersonalLoginDrivers == nil {
		p.AllowedPersonalLoginDrivers = []string{}
	}
	raw, _ := json.Marshal(p)
	return raw
}

type ProviderPolicySwitches struct {
	AllowPersonalProviderLogin  bool     `json:"allow_personal_provider_login"`
	PersonalLoginDrivers        []string `json:"personal_login_drivers,omitempty"`
	AllowMemberProviderRequests bool     `json:"allow_member_provider_requests"`
}

func DefaultProviderPolicySwitches() ProviderPolicySwitches {
	return ProviderPolicySwitches{
		AllowPersonalProviderLogin:  false,
		PersonalLoginDrivers:        []string{},
		AllowMemberProviderRequests: true,
	}
}

func (s ProviderPolicySwitches) lenient() ProviderPolicySwitches {
	s.PersonalLoginDrivers = CanonicalPersonalLoginDriversLenient(s.PersonalLoginDrivers)
	return s
}

func (s ProviderPolicySwitches) Validate() error {
	_, err := ValidatePersonalLoginDrivers(s.PersonalLoginDrivers)
	return err
}

func ValidatePersonalLoginDrivers(drivers []string) ([]string, error) {
	seen := make(map[string]bool, len(drivers))
	for _, raw := range drivers {
		d := strings.TrimSpace(raw)
		if d == "" {
			return nil, fmt.Errorf("%w: %q", ErrUnknownProviderDriver, raw)
		}
		def, ok := LookupProviderDefinition(d)
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnknownProviderDriver, d)
		}
		if !def.SupportsPersonalLogin {
			return nil, fmt.Errorf("%w: %q", ErrInvalidPersonalLoginDriver, d)
		}
		seen[def.Driver] = true
	}
	out := make([]string, 0, len(seen))
	for _, def := range providerCatalog {
		if seen[def.Driver] {
			out = append(out, def.Driver)
		}
	}
	return out, nil
}

func CanonicalPersonalLoginDriversLenient(drivers []string) []string {
	seen := make(map[string]bool, len(drivers))
	for _, raw := range drivers {
		d := strings.TrimSpace(raw)
		def, ok := LookupProviderDefinition(d)
		if ok && def.SupportsPersonalLogin && def.Driver != ProviderDriverACPRegistry {
			seen[def.Driver] = true
		}
	}
	out := make([]string, 0, len(seen))
	for _, def := range providerCatalog {
		if seen[def.Driver] {
			out = append(out, def.Driver)
		}
	}
	return out
}

func PersonalLoginDriversShrank(prev, next []string) bool {
	nextSet := make(map[string]bool, len(next))
	for _, d := range CanonicalPersonalLoginDriversLenient(next) {
		nextSet[d] = true
	}
	for _, d := range CanonicalPersonalLoginDriversLenient(prev) {
		if !nextSet[d] {
			return true
		}
	}
	return false
}

func EffectivePersonalLoginDrivers(platform PlatformProviderPolicy, tenant ProviderPolicySwitches) []string {
	if !platform.AllowPersonalProviderLogin || !tenant.AllowPersonalProviderLogin {
		return nil
	}
	platSet := make(map[string]bool, len(platform.AllowedPersonalLoginDrivers))
	for _, d := range platform.AllowedPersonalLoginDrivers {
		if def, ok := LookupProviderDefinition(d); ok && def.SupportsPersonalLogin {
			platSet[def.Driver] = true
		}
	}
	tenSet := make(map[string]bool, len(tenant.PersonalLoginDrivers))
	for _, d := range tenant.PersonalLoginDrivers {
		if platSet[d] {
			tenSet[d] = true
		}
	}
	if len(tenSet) == 0 {
		return nil
	}
	out := make([]string, 0, len(tenSet))
	for _, def := range providerCatalog {
		if tenSet[def.Driver] {
			out = append(out, def.Driver)
		}
	}
	return out
}

func ValidateTenantPersonalLoginAgainstPlatform(platform PlatformProviderPolicy, tenant ProviderPolicySwitches) error {
	drivers, err := ValidatePersonalLoginDrivers(tenant.PersonalLoginDrivers)
	if err != nil {
		return err
	}
	if !tenant.AllowPersonalProviderLogin && len(drivers) == 0 {
		return nil
	}
	if !platform.AllowPersonalProviderLogin {
		return ErrPersonalLoginPlatformDisabled
	}
	for _, d := range drivers {
		if !slices.Contains(platform.AllowedPersonalLoginDrivers, d) {
			return fmt.Errorf("%w: %q", ErrPersonalLoginDriverNotAllowed, d)
		}
	}
	return nil
}

func FormatPersonalLoginDriversEnv(drivers []string) string {
	norm := CanonicalPersonalLoginDriversLenient(drivers)
	return strings.Join(norm, ",")
}

func ParsePersonalLoginDriversEnv(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return CanonicalPersonalLoginDriversLenient(strings.Split(raw, ","))
}

func ValidateProviderRequestMode(mode string) (string, error) {
	m := strings.TrimSpace(mode)
	switch m {
	case ProviderRequestModeGateway, ProviderRequestModePersonalLogin:
		return m, nil
	default:
		return "", ErrInvalidProviderRequestMode
	}
}

func ValidateProviderRequestStatus(status string) (string, error) {
	s := strings.TrimSpace(status)
	switch s {
	case "", ProviderRequestStatusPending, ProviderRequestStatusApproved, ProviderRequestStatusRejected:
		return s, nil
	default:
		return "", ErrInvalidProviderRequestStatus
	}
}

func ValidateProviderRequestReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	if r == "" || utf8.RuneCountInString(r) > MaxProviderRequestReasonLength {
		return "", ErrInvalidProviderRequestReason
	}
	return r, nil
}

var providerPersonalLoginEgressDomains = map[string][]string{
	ProviderDriverClaudeAgent: {
		"api.anthropic.com",
		"claude.ai",
		"console.anthropic.com",
	},
	ProviderDriverCodex: {
		"api.openai.com",
		"auth.openai.com",
		"chatgpt.com",
	},
	ProviderDriverOpenCode: {
		"api.anthropic.com",
		"api.openai.com",
		"opencode.ai",
	},
	ProviderDriverPi: {
		"api.anthropic.com",
		"api.openai.com",
	},
	ProviderDriverAntigravity: {
		"oauth2.googleapis.com",
		"accounts.google.com",
		"generativelanguage.googleapis.com",
		"cloudcode-pa.googleapis.com",
	},
	ProviderDriverCursor: {
		"api2.cursor.sh",
		"cursor.com",
		"authenticator.cursor.sh",
	},
	ProviderDriverKiro: {
		"prod.us-east-1.auth.desktop.kiro.dev",
		"oidc.us-east-1.amazonaws.com",
		"codewhisperer.us-east-1.amazonaws.com",
	},
}

func ProviderPersonalLoginEgressDomains(driver string) []string {
	domains := providerPersonalLoginEgressDomains[strings.TrimSpace(driver)]
	if len(domains) == 0 {
		return nil
	}
	return slices.Clone(domains)
}

func ProviderPersonalLoginEgressRules(driver string) []EgressRule {
	domains := ProviderPersonalLoginEgressDomains(driver)
	if len(domains) == 0 {
		return nil
	}
	rules := make([]EgressRule, 0, len(domains))
	for _, d := range domains {
		r, err := (EgressRule{
			Domain: d,
			Ports:  []int32{443},
			Action: "allow",
		}).Normalize()
		if err == nil {
			rules = append(rules, r)
		}
	}
	return rules
}
