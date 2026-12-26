// external: harness:cmd-wiring-exempt (test-only helper package)

package storetest

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

func replaceDatabase(rawURL, dbName string) (string, error) {
	if !isSafeDBName(dbName) {
		return "", fmt.Errorf("invalid database name %q", dbName)
	}
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", errors.New("empty postgres dsn")
	}
	var out string
	if u, ok := parsePostgresURI(trimmed); ok {
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			return "", fmt.Errorf("parse postgres url query: %w", err)
		}
		deleteQueryKeysFold(q, "dbname", "database")
		u.RawQuery = q.Encode()
		u.Path = "/" + dbName
		u.RawPath = ""
		out = u.String()
	} else {
		if _, err := pgx.ParseConfig(trimmed); err != nil {
			return "", fmt.Errorf("parse postgres dsn: %w", err)
		}
		cleaned, err := stripLibpqKeys(trimmed, "dbname", "database")
		if err != nil {
			return "", err
		}
		out = appendLibpqPairs(cleaned, "dbname="+quoteLibpqValue(dbName))
	}
	cfg, err := pgx.ParseConfig(out)
	if err != nil {
		return "", fmt.Errorf("validate rewritten postgres dsn: %w", err)
	}
	if cfg.Database != dbName {
		return "", fmt.Errorf("rewritten postgres dsn resolved database %q, want %q", cfg.Database, dbName)
	}
	return out, nil
}

func ReplaceCredentials(rawURL, user, password string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", errors.New("empty postgres dsn")
	}
	if user == "" {
		return "", errors.New("empty postgres user")
	}
	var out string
	if u, ok := parsePostgresURI(trimmed); ok {
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			return "", fmt.Errorf("parse postgres url query: %w", err)
		}
		deleteQueryKeysFold(q, "user", "password")
		u.RawQuery = q.Encode()
		u.User = url.UserPassword(user, password)
		out = u.String()
	} else {
		if _, err := pgx.ParseConfig(trimmed); err != nil {
			return "", fmt.Errorf("parse postgres dsn: %w", err)
		}
		cleaned, err := stripLibpqKeys(trimmed, "user", "password")
		if err != nil {
			return "", err
		}
		out = appendLibpqPairs(cleaned, "user="+quoteLibpqValue(user), "password="+quoteLibpqValue(password))
	}
	cfg, err := pgx.ParseConfig(out)
	if err != nil {
		return "", fmt.Errorf("validate rewritten postgres credentials: %w", err)
	}
	if cfg.User != user || cfg.Password != password {
		return "", fmt.Errorf("rewritten postgres credentials mismatch for user %q", user)
	}
	return out, nil
}

func ReplaceHostPort(rawURL, hostPort string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", errors.New("empty postgres dsn")
	}
	host, portStr, err := net.SplitHostPort(hostPort)
	if err != nil {
		return "", fmt.Errorf("parse host:port %q: %w", hostPort, err)
	}
	portNum, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || portNum == 0 {
		return "", fmt.Errorf("invalid port %q", portStr)
	}
	var out string
	if u, ok := parsePostgresURI(trimmed); ok {
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			return "", fmt.Errorf("parse postgres url query: %w", err)
		}
		deleteQueryKeysFold(q, "host", "hostaddr", "port")
		u.RawQuery = q.Encode()
		u.Host = net.JoinHostPort(host, portStr)
		out = u.String()
	} else {
		if _, err := pgx.ParseConfig(trimmed); err != nil {
			return "", fmt.Errorf("parse postgres dsn: %w", err)
		}
		cleaned, err := stripLibpqKeys(trimmed, "host", "hostaddr", "port")
		if err != nil {
			return "", err
		}
		out = appendLibpqPairs(cleaned, "host="+quoteLibpqValue(host), "port="+portStr)
	}
	cfg, err := pgx.ParseConfig(out)
	if err != nil {
		return "", fmt.Errorf("validate rewritten postgres host/port: %w", err)
	}
	if cfg.Host != host || cfg.Port != uint16(portNum) {
		return "", fmt.Errorf("rewritten postgres dsn resolved %s:%d, want %s:%d", cfg.Host, cfg.Port, host, portNum)
	}
	return out, nil
}

func parsePostgresURI(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, false
	}
	if !strings.EqualFold(u.Scheme, "postgres") && !strings.EqualFold(u.Scheme, "postgresql") {
		return nil, false
	}
	return u, true
}

func deleteQueryKeysFold(q url.Values, targets ...string) {
	for k := range q {
		if matchesAnyFold(k, targets) {
			delete(q, k)
		}
	}
}

func stripLibpqKeys(dsn string, dropKeys ...string) (string, error) {
	var kept []string
	i := 0
	n := len(dsn)
	for i < n {
		for i < n && isASCIIWhitespace(dsn[i]) {
			i++
		}
		if i >= n {
			break
		}
		pairStart := i
		keyStart := i
		for i < n && dsn[i] != '=' && !isASCIIWhitespace(dsn[i]) {
			i++
		}
		key := dsn[keyStart:i]
		for i < n && isASCIIWhitespace(dsn[i]) {
			i++
		}
		if i >= n || dsn[i] != '=' {
			return "", fmt.Errorf("invalid libpq dsn near %q", key)
		}
		i++
		for i < n && isASCIIWhitespace(dsn[i]) {
			i++
		}
		if i < n && dsn[i] == '\'' {
			i++
			closed := false
			for i < n {
				if dsn[i] == '\\' {
					if i+1 >= n {
						return "", errors.New("unterminated escape in libpq dsn")
					}
					i += 2
					continue
				}
				if dsn[i] == '\'' {
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return "", errors.New("unterminated quoted value in libpq dsn")
			}
		} else {
			for i < n && !isASCIIWhitespace(dsn[i]) {
				if dsn[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				i++
			}
		}
		if !matchesAnyFold(key, dropKeys) {
			kept = append(kept, dsn[pairStart:i])
		}
	}
	return strings.Join(kept, " "), nil
}

func appendLibpqPairs(base string, pairs ...string) string {
	parts := make([]string, 0, len(pairs)+1)
	if base != "" {
		parts = append(parts, base)
	}
	parts = append(parts, pairs...)
	return strings.Join(parts, " ")
}

func quoteLibpqValue(v string) string {
	needsQuote := v == ""
	for i := range len(v) {
		c := v[i]
		if isASCIIWhitespace(c) || c == '\'' || c == '\\' || c == '=' {
			needsQuote = true
			break
		}
	}
	if !needsQuote {
		return v
	}
	var b strings.Builder
	b.WriteByte('\'')
	for i := range len(v) {
		c := v[i]
		if c == '\'' || c == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	b.WriteByte('\'')
	return b.String()
}

func matchesAnyFold(key string, targets []string) bool {
	for _, target := range targets {
		if strings.EqualFold(key, target) {
			return true
		}
	}
	return false
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}

func isSafeDBName(name string) bool {
	if name == "" || len(name) > 63 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}
