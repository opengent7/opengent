package egress

import (
	"net/netip"

	"github.com/opengent7/opengent/server/internal/egress/policy"
)

const (
	ActionAllow = policy.ActionAllow
	ActionDeny  = policy.ActionDeny
)

var DefaultPorts = policy.DefaultPorts

type Rule = policy.Rule

type Policy = policy.Policy

type Matcher = policy.Matcher

func NormalizeHost(h string) string { return policy.NormalizeHost(h) }

func IsMetadataHost(host string) bool { return policy.IsMetadataHost(host) }

func IsMetadata(a netip.Addr) bool { return policy.IsMetadata(a) }

func IsPrivate(a netip.Addr) bool { return policy.IsPrivate(a) }

func WildcardMatchesMetadataHost(suffix string, includeApex bool) bool {
	return policy.WildcardMatchesMetadataHost(suffix, includeApex)
}

func CanonicalPrefix(p netip.Prefix) netip.Prefix { return policy.CanonicalPrefix(p) }

func OverlapsMetadata(p netip.Prefix) bool { return policy.OverlapsMetadata(p) }

func OverlapsForbiddenOrLoopback(p netip.Prefix) bool { return policy.OverlapsForbiddenOrLoopback(p) }

func OverlapsPrivate(p netip.Prefix) bool { return policy.OverlapsPrivate(p) }

func WithinPrivate(p netip.Prefix) bool { return policy.WithinPrivate(p) }

func MetadataPrefixes() []netip.Prefix { return policy.MetadataPrefixes() }
