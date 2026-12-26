// external: harness:cmd-wiring-exempt (test-only helper package)

package storetest

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
)

func replaceDatabase(rawURL, dbName string) (string, error) {
	if !isSafeDBName(dbName) {
		return "", fmt.Errorf("invalid database name %q", dbName)
	}
	if u, err := url.Parse(rawURL); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		if u.Host == "" {
			return "", fmt.Errorf("postgres url missing host")
		}
		u.Path = "/" + dbName
		u.RawPath = ""
		return u.String(), nil
	}
	if _, err := pgx.ParseConfig(rawURL); err != nil {
		return "", fmt.Errorf("parse postgres dsn: %w", err)
	}
	rebuilt := strings.TrimSpace(rawURL) + " dbname=" + dbName
	cfg, err := pgx.ParseConfig(rebuilt)
	if err != nil || cfg.Database != dbName {
		return "", fmt.Errorf("rewrite database in dsn: %w", err)
	}
	return rebuilt, nil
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
