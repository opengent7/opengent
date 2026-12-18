package domain

import (
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	GatewayTierInference = "inference"
	GatewayTierSelf      = "self"
	GatewayTierDedicated = "dedicated"
)

const (
	GatewayManagementNotConfigured = "management_not_configured"
	GatewayManagementForbidden     = "management_forbidden"
	GatewayIsolationRequired       = "isolation_required"
	GatewayBackendPrecondition     = "backend_precondition"
)

const (
	GatewayCapabilityReasonNotOffered         = "not_offered"
	GatewayCapabilityReasonTierUnavailable    = "tier_unavailable"
	GatewayCapabilityReasonConnectionDisabled = "connection_disabled"
)

const (
	GatewayManageQuotaRead      = "quota.read"
	GatewayManageUsageRead      = "usage.read"
	GatewayManagePricingRead    = "pricing.read"
	GatewayManageRoutesRead     = "routes.read"
	GatewayManageAccountsRead   = "accounts.read"
	GatewayManageScopeProbe     = "scope.probe"
	GatewayManageUsageReconcile = "usage.reconcile"
)

func ValidGatewayManageOp(op string) bool {
	switch op {
	case GatewayManageQuotaRead, GatewayManageUsageRead, GatewayManagePricingRead, GatewayManageRoutesRead, GatewayManageAccountsRead,
		GatewayManageScopeProbe, GatewayManageUsageReconcile, GatewayManageTokensRotate, GatewayManageTokensCleanup:
		return true
	}
	return false
}

const (
	GatewayManagementScopeNone      = "none"
	GatewayManagementScopeSelf      = "self"
	GatewayManagementScopeDedicated = "dedicated"
)

const (
	GatewayManagementProbePending          = "pending"
	GatewayManagementProbeOK               = "ok"
	GatewayManagementProbeIdentityMismatch = "identity_mismatch"
	GatewayManagementProbePrivileged       = "privileged_credential"
	GatewayManagementProbeUnavailable      = "unavailable"
	GatewayManagementProbeNotPrivileged    = "not_privileged"
	GatewayManagementProbeSharedBackend    = "shared_backend"
	GatewayManagementProbeBundledBackend   = "bundled_backend"
)

type ManagementScopeInput struct {
	Scope            string
	External         bool
	OfferedTiers     []string
	HasManagement    bool
	ScopeRef         string
	ScopeRefRequired bool
}

func ValidateManagementScope(in ManagementScopeInput) error {
	switch in.Scope {
	case GatewayManagementScopeNone:
		return nil
	case GatewayManagementScopeDedicated:
		switch {
		case !in.External || !slices.Contains(in.OfferedTiers, GatewayTierDedicated):
			return gatewayErr("management_scope", "dedicated is not offered by this plugin")
		case !in.HasManagement:
			return gatewayErr("management_scope", "dedicated needs a management connection (management_base_url and management_api_key)")
		case in.ScopeRefRequired && !positiveDecimal(in.ScopeRef):
			return gatewayErr("external_scope_ref", "is required for the dedicated management scope (the ID of the connection's group on the backend)")
		}
		return nil
	case GatewayManagementScopeSelf:
	default:
		return gatewayErr("management_scope", "must be none, self or dedicated")
	}
	switch {
	case !in.External || !slices.Contains(in.OfferedTiers, GatewayTierSelf):
		return gatewayErr("management_scope", "self is not offered by this plugin")
	case !in.HasManagement:
		return gatewayErr("management_scope", "self needs a management connection (management_base_url and management_api_key)")
	case in.ScopeRef == "":
		return gatewayErr("external_scope_ref", "is required for the self management scope (the backend user's ID or username)")
	}
	return nil
}

func positiveDecimal(s string) bool {
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == s
}

func DedicatedScopeRefRequired(pluginKey string) bool { return pluginKey == GatewayPluginSub2API }

func ValidDedicatedAttestation(attestation, name string) bool {
	a := strings.TrimSpace(attestation)
	return a != "" && a == strings.TrimSpace(name)
}

func DedicatedProbeResult(privileged bool, id, scopeRef string, bundled, shared bool) string {
	switch {
	case !privileged:
		return GatewayManagementProbeNotPrivileged
	case scopeRef != "" && id != scopeRef:
		return GatewayManagementProbeIdentityMismatch
	case bundled:
		return GatewayManagementProbeBundledBackend
	case shared:
		return GatewayManagementProbeSharedBackend
	}
	return GatewayManagementProbeOK
}

type ManagementScopeState struct {
	Scope, Result              string
	DedicatedAllowed, Attested bool
	Bundled                    bool
}

func (s ManagementScopeState) Effective() string {
	c := ConfirmedManagementScope(s.Scope, s.Result)
	if c == GatewayManagementScopeDedicated && (!s.DedicatedAllowed || !s.Attested || s.Bundled) {
		return ""
	}
	return c
}

var hostKeyRE = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]*)://(?:[^@/?#]*@)?(\[[^\]]*\]|[^:/?#]*)(?::([0-9]*))?`)

func BackendHostKey(raw string) string {
	m := hostKeyRE.FindStringSubmatch(raw)
	if m == nil {
		return ""
	}
	host := strings.ToLower(strings.TrimRight(m[2], "."))
	if host == "" {
		return ""
	}
	port := m[3]
	if port == "" {
		port = "80"
		if strings.EqualFold(m[1], "https") {
			port = "443"
		}
	}
	return host + ":" + port
}

func BackendIdentityKey(address string) string {
	key := BackendHostKey(address)
	if key == "" {
		return ""
	}
	host := key[:strings.LastIndex(key, ":")]
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		return ""
	}
	return key
}

func ManagementProbeResult(id, name string, privileged bool, scopeRef string) string {
	switch {
	case privileged:
		return GatewayManagementProbePrivileged
	case scopeRef != "" && (scopeRef == id || (name != "" && scopeRef == name)):
		return GatewayManagementProbeOK
	}
	return GatewayManagementProbeIdentityMismatch
}

var probeClassRE = regexp.MustCompile(`^[a-z_]{1,64}$`)

func ManagementProbeFailure(class string) string {
	if class == "" || class == GatewayManagementProbeOK || !probeClassRE.MatchString(class) {
		return GatewayTestInternal
	}
	return class
}

func ConfirmedManagementScope(scope, result string) string {
	if (scope == GatewayManagementScopeSelf || scope == GatewayManagementScopeDedicated) && result == GatewayManagementProbeOK {
		return scope
	}
	return ""
}

const MaxExternalUsageDays = 90

const (
	MaxExternalRequestIDLen = 128
	MaxExternalTokenNameLen = 128
)

func ValidExternalUsageFilter(requestID, tokenName string) bool {
	if len(requestID) > MaxExternalRequestIDLen || len(tokenName) > MaxExternalTokenNameLen || !utf8.ValidString(tokenName) {
		return false
	}
	for _, r := range requestID {
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	for _, r := range tokenName {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

type ConnectionCapabilityInput struct {
	External                bool
	Active                  bool
	Supported, Declared     []string
	Verified                []string
	Tiers                   map[string]string
	AvailableTiers          []string
	HasManagementCredential bool
	NeedsGrant              []string
	Grants                  []string
	Plugin                  GatewayPluginState
}

type ConnectionCapability struct {
	Name   string
	Tier   string
	Status string
	Reason string
}

func EffectiveConnectionCapabilities(in ConnectionCapabilityInput, dataPlane, management []string) []ConnectionCapability {
	available, pluginReason := in.Plugin.Available()
	out := make([]ConnectionCapability, 0, len(dataPlane)+len(management))
	item := func(name, tier string, offered, tiered bool) ConnectionCapability {
		c := ConnectionCapability{Name: name, Tier: tier, Status: GatewayCapabilityUnsupported}
		switch {
		case !offered || !slices.Contains(in.Declared, name):
			c.Reason = GatewayCapabilityReasonNotOffered
		case !slices.Contains(in.Supported, name) || !slices.Contains(in.Verified, name):
			c.Reason = GatewayPluginReasonNotVerified
		case tiered && !slices.Contains(in.AvailableTiers, tier):
			c.Reason = GatewayCapabilityReasonTierUnavailable
		case slices.Contains(in.NeedsGrant, name) && !slices.Contains(in.Grants, name):
			c.Reason = GatewayCapabilityReasonCredentialScopeMissing
		case !available:
			c.Reason = pluginReason
		case !in.Active:
			c.Reason = GatewayCapabilityReasonConnectionDisabled
		default:
			c.Status = GatewayCapabilitySupported
		}
		return c
	}
	for _, name := range dataPlane {
		if slices.Contains(in.Declared, name) {
			out = append(out, item(name, GatewayTierInference, true, false))
		}
	}
	for _, name := range management {
		tier, offered := in.Tiers[name]
		offered = offered && in.External
		if !offered {
			tier = ""
		}
		out = append(out, item(name, tier, offered, true))
	}
	return out
}

func ExternalAvailableTiers(external bool, effective string) []string {
	if !external {
		return nil
	}
	tiers := []string{GatewayTierInference}
	switch effective {
	case GatewayManagementScopeSelf:
		tiers = append(tiers, GatewayTierSelf)
	case GatewayManagementScopeDedicated:
		tiers = append(tiers, GatewayTierSelf, GatewayTierDedicated)
	}
	return tiers
}

func UnavailableCapabilityClass(c ConnectionCapability, hasManagementCredential bool) string {
	switch c.Reason {
	case GatewayCapabilityReasonNotOffered, GatewayPluginReasonNotVerified:
		return GatewayTestUnsupported
	case GatewayCapabilityReasonTierUnavailable:
		if !hasManagementCredential {
			return GatewayManagementNotConfigured
		}
		return GatewayIsolationRequired
	case GatewayCapabilityReasonCredentialScopeMissing:
		return GatewayManagementForbidden
	}
	return GatewayTestDisabled
}

func ExternalUsageRange(from, to *time.Time, now time.Time) (time.Time, time.Time, error) {
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) }
	today := day(now.UTC())
	end := today
	if to != nil {
		end = day(*to)
	}
	start := end.AddDate(0, 0, -29)
	if from != nil {
		start = day(*from)
	}
	oldest := today.AddDate(0, 0, -(MaxExternalUsageDays - 1))
	switch {
	case end.After(today):
		return time.Time{}, time.Time{}, gatewayErr("to", "must not be after today")
	case end.Before(oldest):
		return time.Time{}, time.Time{}, gatewayErr("to", "must be within the last 90 days")
	case start.After(end):
		return time.Time{}, time.Time{}, gatewayErr("from", "must not be after to")
	case start.Before(oldest):
		if from == nil {
			start = oldest
			break
		}
		return time.Time{}, time.Time{}, gatewayErr("from", "must be within the last 90 days")
	}
	return start, end, nil
}
