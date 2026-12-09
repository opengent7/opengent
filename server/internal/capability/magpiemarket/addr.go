// Source: adapted from yetone/magpie internal/library/market_addr.go (MIT License; see NOTICE.md).
package magpiemarket

import (
	"regexp"
	"slices"
	"strings"
)

// codeHosts store repositories and container images under owner/name.
var codeHosts = map[string]bool{
	"github.com": true, "gitlab.com": true, "bitbucket.org": true, "codeberg.org": true, "gitee.com": true,
	"ghcr.io": true, "docker.io": true, "quay.io": true,
}

var (
	addrSchemeRE    = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://`)
	addrOwnerRepoRE = regexp.MustCompile(`^@?[a-z0-9][a-z0-9_.-]*/[a-z0-9_.-]+$`)
	addrHostRE      = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+(:\d+)?$`)
)

// CustomMCP is a suggested manual MCP server prefill when the user searches
// by an address (endpoint URL, npm/PyPI package, or repo) that is not listed in the catalog.
type CustomMCP struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"` // stdio | remote
	URL       string   `json:"url,omitempty"`
	Transport string   `json:"transport,omitempty"` // streamable_http | sse
	Command   string   `json:"command,omitempty"`
	Args      []string `json:"args,omitempty"`
}

// NormAddr normalizes an address for comparison: lower-case, without scheme, user,
// www., query, fragment, trailing slash, .git, registry web prefix, or version/tag.
func NormAddr(s string) string {
	a := strings.ToLower(strings.TrimSpace(s))
	if a == "" {
		return ""
	}
	if rest, ok := strings.CutPrefix(a, "git@"); ok {
		a = strings.Replace(rest, ":", "/", 1)
	}
	if addrSchemeRE.MatchString(a) {
		a = addrSchemeRE.ReplaceAllString(a, "")
		host, rest, ok := strings.Cut(a, "/")
		if _, h, found := strings.Cut(host, "@"); found {
			host = h
		}
		if a = host; ok {
			a += "/" + rest
		}
	}
	if i := strings.IndexAny(a, "?#"); i >= 0 {
		a = a[:i]
	}
	a = strings.TrimPrefix(a, "www.")
	a = strings.TrimRight(a, "/")
	a = strings.TrimSuffix(a, ".git")
	for _, p := range []string{
		"npmjs.com/package/", "npmjs.org/package/", "pypi.org/project/",
		"hub.docker.com/r/", "hub.docker.com/_/", "docker.io/library/", "docker.io/",
		"registry.hub.docker.com/r/",
	} {
		if rest, ok := strings.CutPrefix(a, p); ok {
			a = rest
			break
		}
	}
	last := a[strings.LastIndex(a, "/")+1:]
	if i := strings.LastIndex(last, "@"); i > 0 {
		a = a[:len(a)-len(last)+i]
		last = last[:i]
	}
	if i := strings.LastIndex(last, ":"); i > 0 && strings.Contains(a, "/") {
		a = a[:len(a)-len(last)+i]
	}
	return strings.TrimRight(a, "/")
}

// Address parses q as a normalized address if it looks like a URL, package, or owner/repo;
// returns "" for normal keyword queries.
func Address(q string) string {
	q = strings.TrimSpace(q)
	if q == "" || strings.ContainsAny(q, " \t\n") {
		return ""
	}
	low := strings.ToLower(q)
	a := NormAddr(q)
	if a == "" {
		return ""
	}
	host, _, hasPath := strings.Cut(a, "/")
	switch {
	case addrSchemeRE.MatchString(low) || strings.HasPrefix(low, "git@"):
	case strings.HasPrefix(low, "www."):
	case hasPath && addrHostRE.MatchString(host):
	case addrOwnerRepoRE.MatchString(a):
	default:
		return ""
	}
	return a
}

func addrsOf(list ...string) []string {
	var out []string
	for _, s := range list {
		if a := NormAddr(s); a != "" && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

func hostOf(a string) string {
	host, _, _ := strings.Cut(a, "/")
	if strings.HasPrefix(a, "@") || !strings.Contains(host, ".") {
		return ""
	}
	return host
}

// AddrScore scores how well address query q matches a server's normalized addresses:
// 3 exact match, 2 server is under q (e.g. repo for subdir server), 1 q is under server, 0 none.
func AddrScore(q string, addrs []string) int {
	best := 0
	for _, e := range addrs {
		cands := []string{e}
		if hostOf(q) == "" && hostOf(e) != "" {
			_, rest, _ := strings.Cut(e, "/")
			cands = append(cands, rest)
		}
		for _, c := range cands {
			if c == "" {
				continue
			}
			depth := strings.Count(c, "/")
			if hostOf(c) == "" {
				depth++
			}
			switch {
			case c == q:
				best = max(best, 3)
			case strings.HasPrefix(c, q+"/"):
				best = max(best, 2)
			case depth >= 2 && strings.HasPrefix(q, c+"/"):
				best = max(best, 1)
			}
		}
	}
	return best
}

// AddrTerms derives up to 2 registry search terms from a normalized address.
func AddrTerms(a string) []string {
	var terms []string
	add := func(t string) {
		t = strings.TrimPrefix(t, "@")
		if len(t) >= 2 && !slices.Contains(terms, t) && len(terms) < 2 {
			terms = append(terms, t)
		}
	}
	host := hostOf(a)
	p := a
	if host != "" {
		_, p, _ = strings.Cut(a, "/")
	}
	parts := strings.Split(p, "/")
	switch {
	case host == "" || codeHosts[host]:
		if len(parts) >= 2 {
			add(parts[1])
		}
		add(parts[0])
	default:
		add(SiteName(host))
		add(parts[len(parts)-1])
	}
	return terms
}

// SiteName extracts a clean site identifier from a hostname (e.g. "context7" from "mcp.context7.com").
func SiteName(host string) string {
	host, _, _ = strings.Cut(host, ":")
	labels := strings.Split(host, ".")
	if len(labels) > 1 {
		labels = labels[:len(labels)-1]
	}
	for i := len(labels) - 1; i >= 0; i-- {
		switch labels[i] {
		case "www", "mcp", "api", "app", "docs", "server", "co", "com":
			continue
		}
		return labels[i]
	}
	return ""
}

// CustomAt returns a prefill suggestion when q is an address and no item in found matched it directly.
func CustomAt(q string, found []Item) *CustomMCP {
	a := Address(q)
	if a == "" || slices.ContainsFunc(found, func(it Item) bool { return it.Match }) {
		return nil
	}
	q = strings.TrimSpace(q)
	low := strings.ToLower(q)
	host := hostOf(a)
	parts := strings.Split(a, "/")
	name := parts[len(parts)-1]
	switch {
	case strings.Contains(low, "npmjs.com/package/") || strings.Contains(low, "npmjs.org/package/") || strings.HasPrefix(a, "@"):
		return &CustomMCP{Name: SlugifyName(name), Kind: "stdio", Command: "npx", Args: []string{"-y", a}}
	case strings.Contains(low, "pypi.org/project/"):
		return &CustomMCP{Name: SlugifyName(name), Kind: "stdio", Command: "uvx", Args: []string{a}}
	case host != "" && !codeHosts[host] && strings.HasPrefix(low, "https://"):
		transport := "streamable_http"
		if strings.HasSuffix(strings.TrimRight(low, "/"), "/sse") {
			transport = "sse"
		}
		return &CustomMCP{Name: SlugifyName(SiteName(host)), Kind: "remote", URL: q, Transport: transport}
	case host != "" && codeHosts[host] && len(parts) >= 3:
		name = parts[2]
	case host == "" && len(parts) >= 2:
		name = parts[1]
	}
	return &CustomMCP{Name: SlugifyName(name), Kind: "stdio"}
}
