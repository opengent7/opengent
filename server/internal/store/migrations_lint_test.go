package store

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	migrationLegacyRE          = regexp.MustCompile(`^000(?:0[1-9]|[12][0-9]|30)_[a-z0-9_]+\.sql$`)
	migrationTimestampRE       = regexp.MustCompile(`^\d{14}_[a-z0-9_]+\.sql$`)
	pgCreateEnumRE             = regexp.MustCompile(`(?is)\bCREATE\s+TYPE\b[^;]*\bAS\s+ENUM\b`)
	pgBareTimestampRE          = regexp.MustCompile(`(?i)\bTIMESTAMP(?:\s*\(\s*\d+\s*\))?\b`)
	pgTimestampTZRE            = regexp.MustCompile(`(?i)\bTIMESTAMP(?:\s*\(\s*\d+\s*\))?\s+WITH\s+TIME\s+ZONE\b`)
	pgPlatformScopeLiteralRE   = regexp.MustCompile(`(?is)\bset_config\s*\(\s*'app\.platform_scope'\s*,\s*'([^']*)'`)
	pgCompositeFKSetNullBareRE = regexp.MustCompile(`(?is)\bFOREIGN\s+KEY\s*\([^)]*,[^)]*\)\s*REFERENCES\s+[^(]+\([^)]+\)\s*ON\s+DELETE\s+SET\s+NULL(?:\s*[^(\s]|$)`)
	pgPolicyStmtRE             = regexp.MustCompile(`(?is)\b(?:CREATE|ALTER)\s+POLICY\b[^;]*`)
	pgScopeHelperWrappedRE     = regexp.MustCompile(`(?is)\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?(?:app_platform_scope|app_tenant_id|app_user_id)\s*\(\s*\)(?:\s+AS\s+(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_$]*))?\s*\)`)
	pgScopeHelperBareRE        = regexp.MustCompile(`(?is)(?:^|[^A-Za-z0-9_$."'])(?:(?:"public"|public)\s*\.\s*)?(app_platform_scope|app_tenant_id|app_user_id)\s*\(\s*\)`)
	pgScopeHelperNestedRE      = regexp.MustCompile(`(?is)\(\s*SELECT\s+\(\s*SELECT\s+(?:(?:"public"|public)\s*\.\s*)?(?:app_platform_scope|app_tenant_id|app_user_id)\s*\(\s*\)`)
)

const rlsInitPlanEnforcedAfterVersion = "20261230030000"

func redactQuotedIdentsExceptPublic(sql string) string {
	if !strings.ContainsRune(sql, '"') {
		return sql
	}
	var b strings.Builder
	b.Grow(len(sql))
	for i := 0; i < len(sql); {
		if sql[i] != '"' {
			b.WriteByte(sql[i])
			i++
			continue
		}
		start := i
		i++
		for i < len(sql) {
			if sql[i] == '"' {
				if i+1 < len(sql) && sql[i+1] == '"' {
					i += 2
					continue
				}
				i++
				break
			}
			i++
		}
		if ident := sql[start:i]; ident == `"public"` {
			b.WriteString(ident)
		} else {
			b.WriteString("__ident__")
		}
	}
	return b.String()
}

func hasUnwrappedScopeHelper(sql string) bool {
	scrubbed := redactQuotedIdentsExceptPublic(sql)
	if pgScopeHelperNestedRE.MatchString(scrubbed) {
		return true
	}
	masked := pgScopeHelperWrappedRE.ReplaceAllString(scrubbed, " __initplan_ok__ ")
	return pgScopeHelperBareRE.MatchString(masked)
}

func findUnwrappedPolicyScopeHelpers(upCode string) []string {
	var bad []string
	for _, stmt := range pgPolicyStmtRE.FindAllString(upCode, -1) {
		if hasUnwrappedScopeHelper(stmt) {
			bad = append(bad, strings.Join(strings.Fields(stmt), " "))
		}
	}
	return bad
}

func isDollarTagStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c >= 0x80
}

func isDollarTagCont(c byte) bool {
	return isDollarTagStart(c) || (c >= '0' && c <= '9')
}

func matchDollarQuoteTag(src string, start int) (string, bool) {
	if start >= len(src) || src[start] != '$' {
		return "", false
	}
	if start > 0 && isSQLIdentByte(src[start-1]) {
		return "", false
	}
	j := start + 1
	if j < len(src) && src[j] == '$' {
		return "$$", true
	}
	if j >= len(src) || !isDollarTagStart(src[j]) {
		return "", false
	}
	j++
	for j < len(src) && isDollarTagCont(src[j]) {
		j++
	}
	if j < len(src) && src[j] == '$' {
		return src[start : j+1], true
	}
	return "", false
}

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
		case src[i] == '"':
			b.WriteByte(src[i])
			i++
			for i < len(src) {
				if src[i] == ';' {
					b.WriteByte(' ')
				} else {
					b.WriteByte(src[i])
				}
				if src[i] == '"' {
					if i+1 < len(src) && src[i+1] == '"' {
						b.WriteByte(src[i+1])
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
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
		case src[i] == '$':
			if tag, ok := matchDollarQuoteTag(src, i); ok {
				bodyStart := i + len(tag)
				if endRel := strings.Index(src[bodyStart:], tag); endRel >= 0 {
					i = bodyStart + endRel + len(tag)
				} else {
					i = len(src)
				}
				b.WriteString("''")
			} else {
				b.WriteByte(src[i])
				i++
			}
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

var allowLegacyPlatformScopeTrue = map[string]bool{
	"20261015161847_lifecycle_policy_scope_references.sql": true,
	"20261019180000_snapshot_pack_owner.sql":               true,
	"20261212120000_project_delete_cascades.sql":           true,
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
		"00009_river.sql": true,
	}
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
		if ver, _, ok := strings.Cut(name, "_"); ok && len(ver) == 14 && ver > rlsInitPlanEnforcedAfterVersion {
			for _, stmt := range findUnwrappedPolicyScopeHelpers(upCode) {
				t.Errorf("%s: RLS policy calls app_platform_scope()/app_tenant_id()/app_user_id() without scalar InitPlan wrapper (or double-wraps it); wrap as (SELECT app_platform_scope()) / (SELECT app_tenant_id()) / (SELECT app_user_id()): %s", name, stmt)
			}
		}
	}
}

func TestQueriesWrapScopeHelpersInInitPlan(t *testing.T) {
	files, err := filepath.Glob("queries/*.sql")
	if err != nil {
		t.Fatalf("glob queries: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no SQL query files found")
	}
	slices.Sort(files)
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		code := stripSQLCommentsAndStrings(string(raw))
		if hasUnwrappedScopeHelper(code) {
			t.Errorf("%s: calls app_platform_scope()/app_tenant_id()/app_user_id() without scalar InitPlan wrapper (or double-wraps it); wrap as (SELECT app_platform_scope()) / (SELECT app_tenant_id()) / (SELECT app_user_id())", f)
		}
	}
}

func TestRLSInitPlanGuardBoundaryMatrix(t *testing.T) {
	badPolicies := []struct {
		name string
		sql  string
	}{
		{
			name: "bare_platform_scope_create_policy",
			sql:  "CREATE POLICY foo_scope ON foo USING (app_platform_scope() OR tenant_id = (SELECT app_tenant_id()));",
		},
		{
			name: "bare_tenant_id_create_policy",
			sql:  "CREATE POLICY foo_scope ON foo USING ((SELECT app_platform_scope()) OR tenant_id = app_tenant_id());",
		},
		{
			name: "bare_user_id_select_policy",
			sql:  "CREATE POLICY foo_self ON foo FOR SELECT USING (user_id = app_user_id());",
		},
		{
			name: "bare_with_check_insert_policy",
			sql:  "CREATE POLICY foo_ins ON foo FOR INSERT WITH CHECK (app_platform_scope() OR tenant_id = app_tenant_id());",
		},
		{
			name: "bare_alter_policy_multiline",
			sql:  "ALTER POLICY foo_scope ON public.foo\n  USING ((SELECT app_platform_scope())\n    OR tenant_id = public.app_tenant_id());",
		},
		{
			name: "quoted_public_schema_bare",
			sql:  `CREATE POLICY foo_scope ON foo USING ("public".app_platform_scope());`,
		},
		{
			name: "double_wrapped_initplan",
			sql:  "CREATE POLICY foo_scope ON foo USING ((SELECT (SELECT app_platform_scope())));",
		},
		{
			name: "comment_string_smuggling",
			sql:  "SELECT '--'; CREATE POLICY foo_scope ON foo USING (app_platform_scope());",
		},
		{
			name: "mixed_wrapped_and_bare_in_subquery",
			sql:  "CREATE POLICY foo_scope ON foo FOR SELECT USING ((tenant_id = (SELECT app_tenant_id())) OR plan_id = (SELECT t.plan_id FROM tenants t WHERE t.id = app_tenant_id()));",
		},
		{
			name: "semicolon_inside_dollar_quote_before_bare_helper",
			sql:  "CREATE POLICY foo_scope ON foo USING (tag = $$a;b$$ AND app_tenant_id() = tenant_id);",
		},
		{
			name: "semicolon_inside_tagged_dollar_quote_with_inner_double_dollar",
			sql:  "CREATE POLICY foo_scope ON foo USING (tag = $tag$a;$$b$tag$ AND app_platform_scope());",
		},
		{
			name: "positional_param_not_confused_with_dollar_quote",
			sql:  "CREATE POLICY foo_scope ON foo USING (id = $1 AND other = $2 AND tenant_id = app_tenant_id());",
		},
		{
			name: "quoted_ident_with_quote_or_dollar_before_bare_helper",
			sql:  `CREATE POLICY foo_scope ON foo USING ("a'$$;b" = 'ok' AND tenant_id = app_tenant_id());`,
		},
	}
	for _, tc := range badPolicies {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			upCode := stripSQLCommentsAndStrings(tc.sql)
			if got := findUnwrappedPolicyScopeHelpers(upCode); len(got) == 0 {
				t.Fatalf("expected guard to reject %s:\n%s", tc.name, tc.sql)
			}
		})
	}

	goodPolicies := []struct {
		name string
		sql  string
	}{
		{
			name: "wrapped_standard_all",
			sql:  "CREATE POLICY foo_scope ON foo USING ((SELECT app_platform_scope()) OR tenant_id = (SELECT app_tenant_id()));",
		},
		{
			name: "wrapped_schema_qualified_with_alias",
			sql:  `ALTER POLICY foo_scope ON public.foo USING (( SELECT public.app_platform_scope() AS app_platform_scope) OR (tenant_id = ( SELECT "public".app_tenant_id() AS app_tenant_id)));`,
		},
		{
			name: "wrapped_case_insensitive_multiline",
			sql:  "CREATE POLICY foo_scope ON foo FOR SELECT\n  USING (user_id = (\n    select app_user_id()\n  ));",
		},
		{
			name: "constant_true_and_false_policies",
			sql:  "CREATE POLICY foo_ins ON foo FOR INSERT WITH CHECK (true); CREATE POLICY foo_upd ON foo FOR UPDATE USING (tenant_id = app_pool_tenant() AND (SELECT app_tenant_id()) IS NOT NULL AND app_pool_target_readable(target_id)) WITH CHECK (false);",
		},
		{
			name: "other_schema_or_prefix_identifier_not_matched",
			sql:  "CREATE POLICY foo_scope ON foo USING (other.app_tenant_id() = tenant_id AND my_app_platform_scope() AND app_user_id_v2() = user_id);",
		},
		{
			name: "comment_and_string_literals_ignored",
			sql:  "-- CREATE POLICY foo ON bar USING (app_platform_scope());\n/* app_tenant_id() */\nCREATE POLICY foo_scope ON foo USING ((SELECT app_platform_scope()) OR note = 'app_tenant_id()');",
		},
		{
			name: "untagged_dollar_quoted_literal_ignored",
			sql:  "CREATE POLICY foo_scope ON foo USING ((SELECT app_platform_scope()) OR note = $$app_tenant_id()$$);",
		},
		{
			name: "tagged_dollar_quoted_literal_with_inner_double_dollar_ignored",
			sql:  "CREATE POLICY foo_scope ON foo USING ((SELECT app_platform_scope()) OR note = $tag$x $$ app_platform_scope() app_user_id()$tag$);",
		},
		{
			name: "case_sensitive_tagged_dollar_quote_ignored",
			sql:  "CREATE POLICY foo_scope ON foo USING ((SELECT app_platform_scope()) OR note = $TAG$a $tag$ app_tenant_id() $TAG$);",
		},
		{
			name: "identifier_containing_dollars_not_treated_as_dollar_quote",
			sql:  "CREATE POLICY foo_scope ON foo USING (foo$bar$baz = 'x' AND (SELECT app_tenant_id()) = tenant_id);",
		},
		{
			name: "double_quoted_ident_containing_helper_or_nested_initplan_ignored",
			sql:  `CREATE POLICY foo_scope ON foo USING ("x (SELECT app_tenant_id()) y" = 'ok' AND "app_tenant_id()" = 'a' AND "(SELECT (SELECT app_platform_scope()))" = 'b' AND "a""b app_user_id()" = 'c' AND (SELECT app_tenant_id()) = tenant_id);`,
		},
	}
	for _, tc := range goodPolicies {
		t.Run("accept_"+tc.name, func(t *testing.T) {
			upCode := stripSQLCommentsAndStrings(tc.sql)
			if got := findUnwrappedPolicyScopeHelpers(upCode); len(got) != 0 {
				t.Fatalf("unexpected guard rejection for %s: %v", tc.name, got)
			}
		})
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
	for _, line := range strings.Split(raw, "\n") {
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
		sums[name] = digest
	}
	return sums, nil
}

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
