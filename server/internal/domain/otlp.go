package domain

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
)

const OTLPProtocolHTTPJSON = "http/json"

type OTLPHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func ValidateOTLPExporterName(name string) (string, error) {
	n := strings.TrimSpace(name)
	if n == "" || utf8.RuneCountInString(n) > 80 || strings.ContainsAny(n, "\r\n\x00") {
		return "", errors.New("name must be 1-80 single-line characters")
	}
	return n, nil
}

// ValidateTenantOTLPEndpoint enforces HTTPS and rejects private/loopback/metadata addresses for tenant-configured endpoints.
func ValidateTenantOTLPEndpoint(raw string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(s) > 512 {
		return "", errors.New("endpoint must be a valid https base URL without credentials, query, or fragment")
	}
	if egress.IsPrivateHost(u.Hostname()) || egress.CheckURL(u) != nil {
		return "", errors.New("endpoint must not point to a private or metadata address")
	}
	return s, nil
}

func ValidateOTLPHeaders(headers map[string]string) (map[string]string, []string, error) {
	if len(headers) == 0 {
		return nil, []string{}, nil
	}
	if len(headers) > 10 {
		return nil, nil, errors.New("at most 10 custom headers allowed")
	}
	clean := make(map[string]string, len(headers))
	names := make([]string, 0, len(headers))
	for k, v := range headers {
		name := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if !headerNamePattern.MatchString(name) || IsForbiddenMCPHeader(name) {
			return nil, nil, fmt.Errorf("invalid header name %q", k)
		}
		if val == "" || len(val) > 1024 || controlCharPattern.MatchString(val) {
			return nil, nil, fmt.Errorf("invalid header value for %q", name)
		}
		clean[name] = val
		names = append(names, name)
	}
	slices.Sort(names)
	return clean, names, nil
}
