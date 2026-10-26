package service

import (
	"errors"
	"net"
	"strings"

	"golang.org/x/net/publicsuffix"

	"github.com/opengent7/opengent/server/internal/domain"
)

// normalizeTenantDomain validates a DNS name used as an exact email domain.
func normalizeTenantDomain(value string) (string, error) {
	name := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(value), "."))
	labels := strings.Split(name, ".")
	if len(name) > 253 || len(labels) < 2 || net.ParseIP(name) != nil {
		return "", errors.New("domain must be a DNS name with at least two labels")
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("invalid DNS label")
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return "", errors.New("invalid DNS label character")
			}
		}
	}
	for _, c := range labels[len(labels)-1] {
		if c < 'a' || c > 'z' {
			return "", errors.New("last DNS label must be alphabetic")
		}
	}
	// The label rule alone accepts co.uk. Use the existing x/net suffix data
	// to reject shared registry boundaries, including private suffixes.
	if suffix, _ := publicsuffix.PublicSuffix(name); suffix == name {
		return "", errors.New("domain must not be a public suffix")
	}
	return name, nil
}

// emailDomain returns the normalized exact domain, or empty for an invalid email.
func emailDomain(email string) string {
	email = domain.NormalizeEmail(email)
	if strings.Count(email, "@") != 1 {
		return ""
	}
	name, err := normalizeTenantDomain(strings.SplitN(email, "@", 2)[1])
	if err != nil {
		return ""
	}
	return name
}
