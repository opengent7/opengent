package provider

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

type EgressSpec struct {
	Domains              bool
	Wildcards            bool
	WildcardIncludesApex bool
	DomainPorts          []uint16
	PlainHTTP            bool
	IPv6                 bool
	DenyCIDRs            bool
	DenyDomains          bool
	DenyOverridesAllow   bool
	PrivateDenied        bool
	OpenResolver         bool
	MaxRules             int
	MaxDomains           int
}

type NativeEgress struct {
	Platform     []string `json:"platform"`
	AllowDomains []string `json:"allow_domains"`
	DenyCIDRs    []string `json:"deny_cidrs"`
	DenyDomains  []string `json:"deny_domains"`
	Minimal      bool     `json:"minimal,omitempty"`
}

func (p NativeEgress) Digest() string {
	norm := p
	for _, s := range []*[]string{&norm.Platform, &norm.AllowDomains, &norm.DenyCIDRs, &norm.DenyDomains} {
		v := slices.Clone(*s)
		slices.Sort(v)
		*s = slices.Compact(v)
		if *s == nil {
			*s = []string{}
		}
	}
	raw, _ := json.Marshal(norm)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

func (p NativeEgress) Tightens(old NativeEgress) bool {
	missing := func(from, in []string) bool {
		for _, v := range from {
			if !slices.Contains(in, v) {
				return true
			}
		}
		return false
	}
	return missing(old.Platform, p.Platform) || missing(old.AllowDomains, p.AllowDomains) ||
		missing(p.DenyCIDRs, old.DenyCIDRs) || missing(p.DenyDomains, old.DenyDomains)
}
