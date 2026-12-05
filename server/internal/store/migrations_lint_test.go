package store

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

var (
	migrationLegacyRE        = regexp.MustCompile(`^000(?:0[1-9]|[12][0-9]|30)_[a-z0-9_]+\.sql$`)
	migrationTimestampRE     = regexp.MustCompile(`^\d{14}_[a-z0-9_]+\.sql$`)
	pgCreateEnumRE           = regexp.MustCompile(`(?is)\bCREATE\s+TYPE\b[^;]*\bAS\s+ENUM\b`)
	pgBareTimestampRE        = regexp.MustCompile(`(?i)\bTIMESTAMP(?:\s*\(\s*\d+\s*\))?\b`)
	pgTimestampTZRE          = regexp.MustCompile(`(?i)\bTIMESTAMP(?:\s*\(\s*\d+\s*\))?\s+WITH\s+TIME\s+ZONE\b`)
	migrationStringLiteralRE = regexp.MustCompile(`'(?:''|[^'])*'`)
	sqlLineCommentRE         = regexp.MustCompile(`--[^\n]*`)
	sqlBlockCommentRE        = regexp.MustCompile(`(?s)/\*.*?\*/`)
)

// TestMigrationsStaticConventions checks migration naming, up/down sections,
// no PostgreSQL ENUM types (except upstream River), and timestamptz usage without requiring Docker.
func TestMigrationsStaticConventions(t *testing.T) {
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("no migrations found")
	}

	allowEnum := map[string]bool{
		"00009_river.sql": true, // upstream riverqueue/river schema
	}

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		name := e.Name()
		if !migrationLegacyRE.MatchString(name) && !migrationTimestampRE.MatchString(name) {
			t.Errorf("%s: filename must match YYYYMMDDHHMMSS_<snake_case>.sql (legacy 00001..00030 preserved)", name)
		}
		raw, err := fs.ReadFile(migrations, "migrations/"+name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		text := string(raw)
		if !strings.Contains(text, "-- +goose Up") {
			t.Errorf("%s: missing '-- +goose Up' directive", name)
		}
		_, downSection, hasDown := strings.Cut(text, "-- +goose Down")
		if !hasDown {
			t.Errorf("%s: missing '-- +goose Down' directive", name)
		} else {
			// Ensure Down section is not completely blank (either SQL or an explicit comment explaining why).
			if strings.TrimSpace(downSection) == "" {
				t.Errorf("%s: '-- +goose Down' section must contain rollback SQL or a comment explaining why rollback is a no-op", name)
			}
		}

		// Strip comments and string literals before DDL checks.
		code := sqlBlockCommentRE.ReplaceAllString(text, " ")
		code = sqlLineCommentRE.ReplaceAllString(code, " ")
		code = migrationStringLiteralRE.ReplaceAllString(code, "''")

		if !allowEnum[name] && pgCreateEnumRE.MatchString(code) {
			t.Errorf("%s: uses CREATE TYPE ... AS ENUM; use text + CHECK constraint instead", name)
		}
		strippedTZ := pgTimestampTZRE.ReplaceAllString(code, " ")
		if pgBareTimestampRE.MatchString(strippedTZ) {
			t.Errorf("%s: uses bare TIMESTAMP without time zone; use timestamptz instead", name)
		}
	}
}
