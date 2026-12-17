package store

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"regexp"
	"slices"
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
	// Composite FOREIGN KEY (a, b, ...) ON DELETE SET NULL without a column list attempts to NULL out
	// every referencing column (including NOT NULL tenant_id), failing with SQLSTATE 23502 on delete.
	pgCompositeFKSetNullBareRE = regexp.MustCompile(`(?is)\bFOREIGN\s+KEY\s*\([^)]*,[^)]*\)\s*REFERENCES\s+[^(]+\([^)]+\)\s*ON\s+DELETE\s+SET\s+NULL(?:\s*[^(\s]|$)`)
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
	// Historical migration whose bare composite ON DELETE SET NULL is fixed by 20261215180000.
	allowLegacyCompositeFKSetNullBare := map[string]bool{
		"20261213220000_model_gateway_subscriptions_and_magpie_sync.sql": true,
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
		upSection, downSection, hasDown := strings.Cut(text, "-- +goose Down")
		if !hasDown {
			t.Errorf("%s: missing '-- +goose Down' directive", name)
		} else {
			if strings.TrimSpace(downSection) == "" {
				t.Errorf("%s: '-- +goose Down' section must contain rollback SQL or a comment explaining why rollback is a no-op", name)
			}
		}

		code := stripSQLCommentsAndStrings(text)
		upCode := stripSQLCommentsAndStrings(upSection)

		if !allowEnum[name] && pgCreateEnumRE.MatchString(code) {
			t.Errorf("%s: uses CREATE TYPE ... AS ENUM; use text + CHECK constraint instead", name)
		}
		strippedTZ := pgTimestampTZRE.ReplaceAllString(code, " ")
		if pgBareTimestampRE.MatchString(strippedTZ) {
			t.Errorf("%s: uses bare TIMESTAMP without time zone; use timestamptz instead", name)
		}
		if !allowLegacyCompositeFKSetNullBare[name] && pgCompositeFKSetNullBareRE.MatchString(upCode) {
			t.Errorf("%s: composite FOREIGN KEY uses bare ON DELETE SET NULL; specify column list e.g. ON DELETE SET NULL (nullable_col) to avoid NULLing NOT NULL tenant_id (SQLSTATE 23502)", name)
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
	if !pgCompositeFKSetNullBareRE.MatchString("FOREIGN KEY (tenant_id, account_id) REFERENCES accounts (tenant_id, id) ON DELETE SET NULL;") {
		t.Fatal("expected composite FK bare ON DELETE SET NULL to be detected")
	}
	if pgCompositeFKSetNullBareRE.MatchString("FOREIGN KEY (tenant_id, account_id) REFERENCES accounts (tenant_id, id) ON DELETE SET NULL (account_id);") {
		t.Fatal("expected column-scoped ON DELETE SET NULL (account_id) to be allowed")
	}
}

func parseMigrationsSum(raw string) (map[string]string, error) {
	sums := make(map[string]string)
	for lineNo, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) != 2 {
			return nil, fs.ErrInvalid
		}
		digest, name := fields[0], fields[1]
		if len(digest) != 64 {
			return nil, fs.ErrInvalid
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return nil, err
		}
		if _, dup := sums[name]; dup {
			return nil, fs.ErrExist
		}
		if lineNo < 0 {
			return nil, fs.ErrInvalid
		}
		sums[name] = digest
	}
	return sums, nil
}

// TestMigrationsImmutable 校验已入库迁移的 SHA-256 与 append-only 清单 server/internal/store/migrations.sum 一致。
// 不依赖 git 历史，浅克隆与 tarball 构建均可直接拦截对已合并迁移的改写、删除或重命名。
func TestMigrationsImmutable(t *testing.T) {
	rawSum, err := os.ReadFile("migrations.sum")
	if err != nil {
		t.Fatalf("read migrations.sum: %v", err)
	}
	recorded, err := parseMigrationsSum(string(rawSum))
	if err != nil {
		t.Fatalf("parse migrations.sum: %v", err)
	}
	if len(recorded) == 0 {
		t.Fatal("migrations.sum is empty")
	}

	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	actual := make(map[string]string, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		content, readErr := fs.ReadFile(migrations, "migrations/"+e.Name())
		if readErr != nil {
			t.Fatalf("read migrations/%s: %v", e.Name(), readErr)
		}
		sum := sha256.Sum256(content)
		actual[e.Name()] = hex.EncodeToString(sum[:])
	}

	// 1. 禁止修改、删除或重命名任何已登记迁移。
	recordedNames := make([]string, 0, len(recorded))
	for name := range recorded {
		recordedNames = append(recordedNames, name)
	}
	slices.Sort(recordedNames)
	for _, name := range recordedNames {
		want := recorded[name]
		got, ok := actual[name]
		if !ok {
			t.Errorf("merged migration %s was deleted or renamed; never remove merged migrations", name)
			continue
		}
		if got != want {
			t.Errorf("merged migration %s was modified (want sha256 %s, got %s); never edit merged migrations — add a new forward migration instead", name, want, got)
		}
	}

	// 2. 新迁移必须显式追加到 migrations.sum（只追加，不改写既有行）。
	actualNames := make([]string, 0, len(actual))
	for name := range actual {
		actualNames = append(actualNames, name)
	}
	slices.Sort(actualNames)
	for _, name := range actualNames {
		if _, ok := recorded[name]; !ok {
			t.Errorf("new migration %s is missing from server/internal/store/migrations.sum; append this line:\n%s  %s", name, actual[name], name)
		}
	}
}

// TestHelmRequiredMigrationVersionSync 守卫 Helm Chart 中 Gateway initContainer 等待的最低迁移版本
// 与仓库中最新的 SQL 迁移版本号保持一致，避免已有库滚动升级时 Gateway 抢跑读取尚未迁移的新列。
func TestHelmRequiredMigrationVersionSync(t *testing.T) {
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var latest string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		ver, _, ok := strings.Cut(e.Name(), "_")
		if !ok {
			continue
		}
		if len(ver) == 14 && ver > latest {
			latest = ver
		}
	}
	if latest == "" {
		t.Fatal("no timestamped SQL migration found")
	}

	const relPath = "../../../deploy/helm/opengent/files/required-migration-version"
	raw, err := os.ReadFile(relPath)
	if err != nil {
		t.Fatalf("read %s: %v", relPath, err)
	}
	got := strings.TrimSpace(string(raw))
	if got != latest {
		t.Fatalf("deploy/helm/opengent/files/required-migration-version = %q, want latest migration %q; update that file when adding migrations", got, latest)
	}
}
