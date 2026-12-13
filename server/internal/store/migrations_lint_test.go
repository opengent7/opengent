package store

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

var (
	migrationLegacyRE    = regexp.MustCompile(`^000(?:0[1-9]|[12][0-9]|30)_[a-z0-9_]+\.sql$`)
	migrationTimestampRE = regexp.MustCompile(`^\d{14}_[a-z0-9_]+\.sql$`)
	pgCreateEnumRE       = regexp.MustCompile(`(?is)\bCREATE\s+TYPE\b[^;]*\bAS\s+ENUM\b`)
	pgBareTimestampRE    = regexp.MustCompile(`(?i)\bTIMESTAMP(?:\s*\(\s*\d+\s*\))?\b`)
	pgTimestampTZRE      = regexp.MustCompile(`(?i)\bTIMESTAMP(?:\s*\(\s*\d+\s*\))?\s+WITH\s+TIME\s+ZONE\b`)
	// set_config('app.platform_scope', '<val>', ...) 只允许 'on' 或 ''（app_platform_scope() 严格比对 'on'）。
	pgPlatformScopeLiteralRE = regexp.MustCompile(`(?is)\bset_config\s*\(\s*'app\.platform_scope'\s*,\s*'([^']*)'`)
)

// stripSQLCommentsAndStrings 在单次词法扫描中同步剥离 -- 行注释、嵌套 /* ... */ 块注释与单引号字符串字面量，
// 防止字符串内的 '--' 或 '/*' 掩盖后续 SQL，以及注释内的单引号吞噬合法 SQL。
func stripSQLCommentsAndStrings(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	for i := 0; i < len(src); {
		switch {
		case src[i] == '-' && i+1 < len(src) && src[i+1] == '-':
			i += 2
			for i < len(src) && src[i] != '\n' {
				i++
			}
			b.WriteByte(' ')
			if i < len(src) && src[i] == '\n' {
				b.WriteByte('\n')
				i++
			}
		case src[i] == '/' && i+1 < len(src) && src[i+1] == '*':
			depth := 1
			i += 2
			for i < len(src) && depth > 0 {
				if src[i] == '/' && i+1 < len(src) && src[i+1] == '*' {
					depth++
					i += 2
				} else if src[i] == '*' && i+1 < len(src) && src[i+1] == '/' {
					depth--
					i += 2
				} else {
					i++
				}
			}
			b.WriteByte(' ')
		case (src[i] == 'E' || src[i] == 'e') && i+1 < len(src) && src[i+1] == '\'' &&
			(i == 0 || !isSQLIdentByte(src[i-1])):
			i += 2
			for i < len(src) {
				if src[i] == '\\' && i+1 < len(src) {
					i += 2
					continue
				}
				if src[i] == '\'' {
					if i+1 < len(src) && src[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			b.WriteString("''")
		case src[i] == '\'':
			i++
			for i < len(src) {
				if src[i] == '\'' {
					if i+1 < len(src) && src[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			b.WriteString("''")
		default:
			b.WriteByte(src[i])
			i++
		}
	}
	return b.String()
}

func isSQLIdentByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$'
}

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
	// 已合并历史迁移保持不可修改；新迁移严禁使用除 'on' / '' 以外的 app.platform_scope 值。
	allowLegacyPlatformScopeTrue := map[string]bool{
		"20261015161847_lifecycle_policy_scope_references.sql": true,
		"20261019180000_snapshot_pack_owner.sql":               true,
		"20261212120000_project_delete_cascades.sql":           true,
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
			if strings.TrimSpace(downSection) == "" {
				t.Errorf("%s: '-- +goose Down' section must contain rollback SQL or a comment explaining why rollback is a no-op", name)
			}
		}

		code := stripSQLCommentsAndStrings(text)

		if !allowEnum[name] && pgCreateEnumRE.MatchString(code) {
			t.Errorf("%s: uses CREATE TYPE ... AS ENUM; use text + CHECK constraint instead", name)
		}
		strippedTZ := pgTimestampTZRE.ReplaceAllString(code, " ")
		if pgBareTimestampRE.MatchString(strippedTZ) {
			t.Errorf("%s: uses bare TIMESTAMP without time zone; use timestamptz instead", name)
		}
		if !allowLegacyPlatformScopeTrue[name] {
			for _, m := range pgPlatformScopeLiteralRE.FindAllStringSubmatch(text, -1) {
				if val := m[1]; val != "on" && val != "" {
					t.Errorf("%s: sets app.platform_scope=%q; app_platform_scope() strictly requires 'on' (or '' to clear)", name, val)
				}
			}
		}
	}
}

func TestMigrationsStaticGuardResistsCommentStringSmuggling(t *testing.T) {
	bad := []string{
		"SELECT '--'; CREATE TYPE bad_enum AS ENUM ('a');",
		"SELECT '/*'; CREATE TYPE bad_enum AS ENUM ('a'); -- */",
		"-- don't ignore\nCREATE TYPE bad_enum AS ENUM ('a');",
		"/* don't ignore */ CREATE TYPE bad_enum AS ENUM ('a');",
		"/* outer /* inner */ still comment */ CREATE TYPE bad_enum AS ENUM ('a');",
		"SELECT '--'; CREATE TABLE t (ts TIMESTAMP);",
	}
	for _, sql := range bad {
		code := stripSQLCommentsAndStrings(sql)
		strippedTZ := pgTimestampTZRE.ReplaceAllString(code, " ")
		if !pgCreateEnumRE.MatchString(code) && !pgBareTimestampRE.MatchString(strippedTZ) {
			t.Fatalf("failed to detect forbidden DDL after stripping comments/strings:\nsql:  %s\ncode: %s", sql, code)
		}
	}
	good := []string{
		"COMMENT ON COLUMN t.c IS 'CREATE TYPE x AS ENUM and TIMESTAMP and --';",
		"CREATE TABLE t (ts TIMESTAMP WITH TIME ZONE);",
		"/* CREATE TYPE x AS ENUM ('a'); */ SELECT 1;",
	}
	for _, sql := range good {
		code := stripSQLCommentsAndStrings(sql)
		strippedTZ := pgTimestampTZRE.ReplaceAllString(code, " ")
		if pgCreateEnumRE.MatchString(code) || pgBareTimestampRE.MatchString(strippedTZ) {
			t.Fatalf("false positive on valid SQL:\nsql:  %s\ncode: %s", sql, code)
		}
	}
	if m := pgPlatformScopeLiteralRE.FindStringSubmatch("SELECT set_config('app.platform_scope', 'true', true);"); len(m) < 2 || m[1] != "true" {
		t.Fatalf("expected platform_scope literal guard to capture 'true', got %v", m)
	}
}
