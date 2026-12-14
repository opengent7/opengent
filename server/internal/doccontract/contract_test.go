package doccontract_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cubesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/opensandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/space"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
)

func repoRoot() string {
	return filepath.Clean(filepath.Join("..", "..", ".."))
}

func extractContractBlock(t *testing.T, relPath, name string) string {
	t.Helper()
	full := filepath.Join(repoRoot(), relPath)
	raw, err := os.ReadFile(full)
	if err != nil {
		t.Fatalf("read %s: %v", full, err)
	}
	startMarker := fmt.Sprintf("<!-- doccontract:%s:start -->", name)
	endMarker := fmt.Sprintf("<!-- doccontract:%s:end -->", name)
	s := string(raw)
	start := strings.Index(s, startMarker)
	if start < 0 {
		t.Fatalf("%s: missing marker %s", relPath, startMarker)
	}
	rest := s[start+len(startMarker):]
	end := strings.Index(rest, endMarker)
	if end < 0 {
		t.Fatalf("%s: missing marker %s", relPath, endMarker)
	}
	return strings.TrimSpace(rest[:end])
}

func parseMarkdownTable(block string) [][]string {
	var rows [][]string
	for line := range strings.Lines(block) {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "|") || !strings.HasSuffix(trimmed, "|") {
			continue
		}
		inner := strings.TrimSuffix(strings.TrimPrefix(trimmed, "|"), "|")
		parts := strings.Split(inner, "|")
		cells := make([]string, len(parts))
		isSep := true
		for i, p := range parts {
			c := strings.TrimSpace(p)
			cells[i] = c
			stripped := strings.Trim(c, "-: ")
			if stripped != "" {
				isSep = false
			}
		}
		if isSep {
			continue
		}
		rows = append(rows, cells)
	}
	if len(rows) > 0 {
		// Drop header row.
		return rows[1:]
	}
	return nil
}

func stripBackticks(s string) string {
	return strings.Trim(strings.TrimSpace(s), "`")
}

func parseBacktickList(cell string) []string {
	var out []string
	for part := range strings.SplitSeq(cell, ",") {
		v := stripBackticks(part)
		if v == "" || v == "—" || v == "-" {
			continue
		}
		out = append(out, v)
	}
	return out
}

func boolWord(b bool) string {
	if b {
		return "是"
	}
	return "否"
}

func TestOptInSwitchesDocContract(t *testing.T) {
	block := extractContractBlock(t, "docs/runtime/spec-opt-in-switches.md", "switches")
	rows := parseMarkdownTable(block)
	if len(rows) == 0 {
		t.Fatal("spec-opt-in-switches.md: empty switches table")
	}

	byKey := make(map[string][]string, len(rows))
	for _, r := range rows {
		if len(r) < 4 {
			t.Fatalf("spec-opt-in-switches.md: malformed row %v", r)
		}
		key := strings.TrimSpace(r[0])
		if _, dup := byKey[key]; dup {
			t.Fatalf("spec-opt-in-switches.md: duplicate switch key %q", key)
		}
		byKey[key] = r
	}

	mg := domain.DefaultModelGatewaySettings()
	pp := domain.DefaultPlatformProviderPolicy()
	sec := domain.DefaultSecurityPolicy()

	wantDefaults := map[string]string{
		"`allow_body_capture`":                        strconv.FormatBool(mg.AllowBodyCapture),
		"`allow_otlp_body_export`":                    strconv.FormatBool(mg.AllowOTLPBodyExport),
		"`allow_pii_audit_records`":                   strconv.FormatBool(mg.AllowPIIAuditRecords),
		"`allow_upstream_error_echo`":                 strconv.FormatBool(mg.AllowUpstreamErrorEcho),
		"`allow_policy_system_prompt`":                strconv.FormatBool(mg.AllowPolicySystemPrompt),
		"`allow_policy_regex`":                        strconv.FormatBool(mg.AllowPolicyRegex),
		"`allow_provider_plugins`":                    strconv.FormatBool(mg.AllowProviderPlugins),
		"`allow_subscription_providers`":              strconv.FormatBool(mg.AllowSubscriptionProviders),
		"`allow_tenant_subscription_plugin_approval`": strconv.FormatBool(mg.AllowTenantSubscriptionPluginApproval),
		"`provider_plugin_allowed_specs`":             "[]",
		"`body_capture_max_bytes`":                    strconv.Itoa(mg.BodyCaptureMaxBytes),
		"`body_capture_retention_days`":               strconv.Itoa(mg.BodyCaptureRetentionDays),
		"`model_gateway_body_capture`":                strconv.FormatBool(sec.ModelGatewayBodyCapture),
		"`eval_body_capture`":                         strconv.FormatBool(sec.EvalBodyCapture),
		"`model_gateway_pii_audit_records`":           strconv.FormatBool(sec.ModelGatewayPIIAuditRecords),
		"`model_gateway_upstream_error_echo`":         strconv.FormatBool(sec.ModelGatewayUpstreamErrorEcho),
		"`model_gateway_policy_system_prompt`":        strconv.FormatBool(sec.ModelGatewayPolicySystemPrompt),
		"`model_gateway_policy_regex`":                strconv.FormatBool(sec.ModelGatewayPolicyRegex),
		"`model_gateway_provider_plugins`":            strconv.FormatBool(sec.ModelGatewayProviderPlugins),
		"`model_gateway_subscription_providers`":      strconv.FormatBool(sec.ModelGatewaySubscriptionProviders),
		"`subscription_plugin_approvals`":             "[]",
		"`include_bodies`":                            "false",
		"`allow_personal_provider_login` (平台)":        strconv.FormatBool(pp.AllowPersonalProviderLogin),
		"`allowed_personal_login_drivers`":            "[]",
		"`allow_personal_provider_login` (租户)":        strconv.FormatBool(sec.AllowPersonalProviderLogin),
		"`personal_login_drivers`":                    "[]",
		"`allow_member_provider_requests`":            strconv.FormatBool(sec.AllowMemberProviderRequests),
		"`skill_scan_high_action`":                    sec.EffectiveSkillScanHighAction(),
		"`mcp_stdio_scan_high_action`":                sec.EffectiveMCPStdioScanHighAction(),
	}

	if len(mg.ProviderPluginAllowedSpecs) != 0 {
		t.Fatalf("DefaultModelGatewaySettings().ProviderPluginAllowedSpecs must default empty, got %v", mg.ProviderPluginAllowedSpecs)
	}
	if len(pp.AllowedPersonalLoginDrivers) != 0 || len(sec.PersonalLoginDrivers) != 0 {
		t.Fatalf("personal login driver allowlists must default empty")
	}

	for key, wantDef := range wantDefaults {
		row, ok := byKey[key]
		if !ok {
			t.Errorf("spec-opt-in-switches.md: missing required switch %s", key)
			continue
		}
		gotDef := stripBackticks(row[2])
		if gotDef != wantDef {
			t.Errorf("spec-opt-in-switches.md: %s default = %q, want %q", key, gotDef, wantDef)
		}
	}

	wantBytesRange := fmt.Sprintf("%d..%d", domain.MinBodyCaptureMaxBytes, domain.MaxBodyCaptureMaxBytes)
	if got := stripBackticks(byKey["`body_capture_max_bytes`"][3]); got != wantBytesRange {
		t.Errorf("spec-opt-in-switches.md: body_capture_max_bytes range = %q, want %q", got, wantBytesRange)
	}
	wantRetentionRange := fmt.Sprintf("%d..%d", domain.MinBodyCaptureRetentionDays, domain.MaxBodyCaptureRetentionDays)
	if got := stripBackticks(byKey["`body_capture_retention_days`"][3]); got != wantRetentionRange {
		t.Errorf("spec-opt-in-switches.md: body_capture_retention_days range = %q, want %q", got, wantRetentionRange)
	}

	// Reflection guard: ensure any future opt-in switch added to Go domain structs cannot skip spec-opt-in-switches.md.
	docJSONKeys := make(map[string]bool, len(rows))
	for _, r := range rows {
		raw := strings.TrimSpace(r[0])
		if first := strings.Index(raw, "`"); first >= 0 {
			if rest := raw[first+1:]; strings.Contains(rest, "`") {
				docJSONKeys[rest[:strings.Index(rest, "`")]] = true
			}
		}
	}
	preD129LegacyFields := map[string]bool{
		"new_tenant_allow_model_virtual_keys": true,
		"personal_tokens_manage_model_keys":   true,
		"audit_virtual_key_requests":          true,
		"effort_rounding":                     true,
		// Internal D-142 retention-fencing epochs (server-managed in JSONB, not API-exposed opt-in switches).
		"body_capture_epoch":        true,
		"pii_audit_epoch":           true,
		"upstream_error_echo_epoch": true,
	}
	tenantInternalEpochFields := map[string]bool{
		"model_gateway_body_capture_epoch":        true,
		"eval_body_capture_epoch":                 true,
		"model_gateway_pii_audit_epoch":           true,
		"model_gateway_upstream_error_echo_epoch": true,
	}
	checkStructFields := func(v any, skip map[string]bool) {
		typ := reflect.TypeOf(v)
		for i := range typ.NumField() {
			f := typ.Field(i)
			tag := f.Tag.Get("json")
			if tag == "" || tag == "-" {
				continue
			}
			name := strings.Split(tag, ",")[0]
			if skip[name] {
				continue
			}
			if !docJSONKeys[name] {
				t.Errorf("spec-opt-in-switches.md: Go struct %s.%s (json:%q) is missing from the doccontract switches table",
					typ.Name(), f.Name, name)
			}
		}
	}
	checkStructFields(mg, preD129LegacyFields)
	checkStructFields(domain.ModelGatewayD129Switches{}, tenantInternalEpochFields)
	checkStructFields(pp, nil)
	checkStructFields(domain.ProviderPolicySwitches{}, nil)
}

func TestLifecyclePolicyDocContract(t *testing.T) {
	block := extractContractBlock(t, "docs/runtime/spec-lifecycle-policy.md", "lifecycle")
	rows := parseMarkdownTable(block)
	if len(rows) == 0 {
		t.Fatal("spec-lifecycle-policy.md: empty lifecycle table")
	}

	def := domain.PlatformLifecycleDefaults()
	findRow := func(prefix string) []string {
		for _, r := range rows {
			if strings.HasPrefix(r[0], prefix) {
				return r
			}
		}
		t.Fatalf("spec-lifecycle-policy.md: missing row starting with %q", prefix)
		return nil
	}

	checkDefault := func(field, want string) {
		r := findRow("`" + field + "`")
		if !strings.Contains(r[1], "`"+want+"`") {
			t.Errorf("spec-lifecycle-policy.md: %s default cell %q does not contain `%s`", field, r[1], want)
		}
	}

	checkDefault("idle_timeout_minutes", strconv.FormatInt(def.IdleTimeoutMinutes, 10))
	checkDefault("member_adjustable", strconv.FormatBool(def.MemberAdjustable))
	checkDefault("keep_awake_max_hours", strconv.FormatInt(def.KeepAwakeMaxHours, 10))
	checkDefault("member_pin_allowed", strconv.FormatBool(def.MemberPinAllowed))
	checkDefault("deletion_grace_hours", strconv.FormatInt(def.DeletionGraceHours, 10))
	checkDefault("pending_approval_hold_minutes", strconv.FormatInt(def.PendingApprovalHoldMinutes, 10))
	checkDefault("hibernate_grace_seconds", strconv.FormatInt(def.HibernateGraceSeconds, 10))

	reclaimRow := findRow("`reclaim_after_days`")
	for _, want := range []string{
		strconv.FormatInt(def.ReclaimAfterDays, 10),
		strconv.FormatBool(def.SnapshotOnReclaim),
		strconv.FormatInt(def.ArchiveRetentionDays, 10),
	} {
		if !strings.Contains(reclaimRow[1], "`"+want+"`") {
			t.Errorf("spec-lifecycle-policy.md: reclaim defaults %q missing `%s`", reclaimRow[1], want)
		}
	}
	snapRow := findRow("`snapshot_interval_hours`")
	if !strings.Contains(snapRow[1], "`"+strconv.FormatInt(def.SnapshotIntervalHours, 10)+"`") ||
		!strings.Contains(snapRow[1], "`"+strconv.FormatInt(def.SnapshotRetain, 10)+"`") {
		t.Errorf("spec-lifecycle-policy.md: snapshot schedule defaults %q mismatch (%d, %d)",
			snapRow[1], def.SnapshotIntervalHours, def.SnapshotRetain)
	}
}

func TestProviderCatalogDocContract(t *testing.T) {
	block := extractContractBlock(t, "docs/runtime/arch-capabilities.md", "providers")
	rows := parseMarkdownTable(block)
	catalog := domain.ProviderCatalog()
	if len(rows) != len(catalog) {
		t.Fatalf("arch-capabilities.md: provider table has %d rows, domain.ProviderCatalog() has %d", len(rows), len(catalog))
	}

	byDriver := make(map[string][]string, len(rows))
	for _, r := range rows {
		if len(r) < 8 {
			t.Fatalf("arch-capabilities.md: malformed provider row %v", r)
		}
		byDriver[stripBackticks(r[0])] = r
	}

	for _, def := range catalog {
		row, ok := byDriver[def.Driver]
		if !ok {
			t.Errorf("arch-capabilities.md: missing provider driver %q", def.Driver)
			continue
		}
		if got := strings.TrimSpace(row[1]); got != def.DisplayName {
			t.Errorf("driver %s: display name = %q, want %q", def.Driver, got, def.DisplayName)
		}
		if got := stripBackticks(row[2]); got != def.Category {
			t.Errorf("driver %s: category = %q, want %q", def.Driver, got, def.Category)
		}
		if got := strings.TrimSpace(row[3]); got != boolWord(def.PreinstalledByDefault) {
			t.Errorf("driver %s: preinstalled = %q, want %q", def.Driver, got, boolWord(def.PreinstalledByDefault))
		}
		if got := strings.TrimSpace(row[4]); got != boolWord(def.DefaultEnabled) {
			t.Errorf("driver %s: default_enabled = %q, want %q", def.Driver, got, boolWord(def.DefaultEnabled))
		}
		gotProtos := parseBacktickList(row[5])
		wantProtos := slices.Clone(def.SupportedProtocols)
		slices.Sort(gotProtos)
		slices.Sort(wantProtos)
		if !slices.Equal(gotProtos, wantProtos) {
			t.Errorf("driver %s: protocols = %v, want %v", def.Driver, gotProtos, wantProtos)
		}
		wantWrapper := def.WrapperPath
		if wantWrapper == "" {
			wantWrapper = "—"
		}
		if got := stripBackticks(row[6]); got != wantWrapper {
			t.Errorf("driver %s: wrapper_path = %q, want %q", def.Driver, got, wantWrapper)
		}
		if got := strings.TrimSpace(row[7]); got != boolWord(def.SupportsPersonalLogin) {
			t.Errorf("driver %s: supports_personal_login = %q, want %q", def.Driver, got, boolWord(def.SupportsPersonalLogin))
		}
	}
}

func TestModelGatewayProtocolsDocContract(t *testing.T) {
	block := extractContractBlock(t, "docs/runtime/arch-model-gateway.md", "mg-protocols")
	want := []string{
		domain.GatewayProtocolAnthropic,
		domain.GatewayProtocolChat,
		domain.GatewayProtocolResponses,
		domain.GatewayProtocolGemini,
	}
	for _, proto := range want {
		if !strings.Contains(block, "`"+proto+"`") {
			t.Errorf("arch-model-gateway.md: mg-protocols block missing `%s`", proto)
		}
	}
}

func TestSandboxDriversDocContract(t *testing.T) {
	block := extractContractBlock(t, "docs/runtime/arch-provider.md", "sandbox-drivers")
	rows := parseMarkdownTable(block)

	drivers := []struct {
		key string
		drv sandbox.Driver
	}{
		{domain.SandboxDriverOpenSandbox, &opensandbox.Driver{}},
		{domain.SandboxDriverE2B, &e2b.Driver{}},
		{domain.SandboxDriverCubeSandbox, &cubesandbox.Driver{}},
		{domain.SandboxDriverSpace, &space.Driver{}},
		{domain.SandboxDriverDaytona, &daytona.Driver{}},
		{domain.SandboxDriverVercel, &vercel.Driver{}},
	}
	if len(rows) != len(drivers) {
		t.Fatalf("arch-provider.md: sandbox-drivers table has %d rows, want %d", len(rows), len(drivers))
	}

	byDriver := make(map[string][]string, len(rows))
	for _, r := range rows {
		if len(r) < 6 {
			t.Fatalf("arch-provider.md: malformed sandbox row %v", r)
		}
		byDriver[stripBackticks(r[0])] = r
	}

	for _, item := range drivers {
		row, ok := byDriver[item.key]
		if !ok {
			t.Errorf("arch-provider.md: missing sandbox driver %q", item.key)
			continue
		}
		gotHostings := parseBacktickList(row[1])
		wantHostings := slices.Clone(domain.SandboxHostings(item.key))
		slices.Sort(gotHostings)
		slices.Sort(wantHostings)
		if !slices.Equal(gotHostings, wantHostings) {
			t.Errorf("sandbox %s: hostings = %v, want %v", item.key, gotHostings, wantHostings)
		}

		caps := sandbox.CapabilitiesFor(item.drv, sandbox.Target{Driver: item.key})
		if got := stripBackticks(row[2]); got != string(caps.Persistence) {
			t.Errorf("sandbox %s: Persistence = %q, want %q", item.key, got, caps.Persistence)
		}
		wantHibernate := "stop"
		if caps.Hibernate == provider.HibernatePause {
			wantHibernate = "pause"
		}
		if got := stripBackticks(row[3]); got != wantHibernate {
			t.Errorf("sandbox %s: Hibernate = %q, want %q", item.key, got, wantHibernate)
		}
		if got := stripBackticks(row[4]); got != strconv.FormatBool(caps.CustomImage) {
			t.Errorf("sandbox %s: CustomImage = %q, want %v", item.key, got, caps.CustomImage)
		}
	}
}

// TestBulkDeleteCopyRespectsZeroGraceDefault guards against B-01 regressions where bulk-delete UI copy
// unconditionally promises grace-period undo even though platform DeletionGraceHours defaults to 0 (D-100).
func TestBulkDeleteCopyRespectsZeroGraceDefault(t *testing.T) {
	if domain.PlatformLifecycleDefaults().DeletionGraceHours != 0 {
		t.Skip("platform default DeletionGraceHours is non-zero")
	}

	type bulkLocale struct {
		Bulk struct {
			Delete struct {
				Description string `json:"description"`
			} `json:"delete"`
			Hibernate struct {
				Description string `json:"description"`
			} `json:"hibernate"`
		} `json:"bulk"`
	}

	checks := []struct {
		locale      string
		mustContain []string
		mustAvoid   []string
	}{
		{
			locale:      "zh-CN",
			mustContain: []string{"默认立即", "仅当"},
			mustAvoid:   []string{"宽限期内可以撤销"},
		},
		{
			locale:      "en-US",
			mustContain: []string{"By default", "only"},
			mustAvoid:   []string{"Deletion can be undone within the grace period."},
		},
	}

	for _, tc := range checks {
		p := filepath.Join(repoRoot(), "admin-web", "src", "i18n", "locales", tc.locale, "instances.json")
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		var parsed bulkLocale
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("unmarshal %s: %v", p, err)
		}
		desc := parsed.Bulk.Delete.Description
		for _, sub := range tc.mustContain {
			if !strings.Contains(desc, sub) {
				t.Errorf("%s bulk.delete.description missing %q: %q", tc.locale, sub, desc)
			}
		}
		for _, bad := range tc.mustAvoid {
			if strings.Contains(desc, bad) {
				t.Errorf("%s bulk.delete.description contains unconditional grace promise %q: %q", tc.locale, bad, desc)
			}
		}
		if parsed.Bulk.Hibernate.Description == "" {
			t.Errorf("%s bulk.hibernate.description must not be empty", tc.locale)
		}
	}
}

func TestMCPDisabledToolsEnforcementCopy(t *testing.T) {
	type capLocale struct {
		MCP struct {
			DisabledTools struct {
				Help string `json:"help"`
			} `json:"disabledTools"`
		} `json:"mcp"`
	}
	checks := []struct {
		locale      string
		mustContain []string
	}{
		{locale: "zh-CN", mustContain: []string{"Gateway 代理", "直连", "stdio", "尽力"}},
		{locale: "en-US", mustContain: []string{"Gateway proxy", "direct", "stdio", "best-effort"}},
	}
	for _, tc := range checks {
		p := filepath.Join(repoRoot(), "admin-web", "src", "i18n", "locales", tc.locale, "capabilities.json")
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		var parsed capLocale
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("unmarshal %s: %v", p, err)
		}
		for _, sub := range tc.mustContain {
			if !strings.Contains(parsed.MCP.DisabledTools.Help, sub) {
				t.Errorf("%s mcp.disabledTools.help missing %q: %q", tc.locale, sub, parsed.MCP.DisabledTools.Help)
			}
		}
	}
}

func TestActiveDocsAvoidNonexistentErrorCodes(t *testing.T) {
	forbidden := []string{"INSTANCE_HIBERNATED"}
	for _, dir := range []string{"docs/runtime", "docs/design"} {
		entries, err := os.ReadDir(filepath.Join(repoRoot(), dir))
		if err != nil {
			t.Fatalf("readdir %s: %v", dir, err)
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			rel := filepath.Join(dir, e.Name())
			raw, err := os.ReadFile(filepath.Join(repoRoot(), rel))
			if err != nil {
				t.Fatalf("read %s: %v", rel, err)
			}
			s := string(raw)
			for _, bad := range forbidden {
				if strings.Contains(s, bad) {
					t.Errorf("%s references nonexistent error code %q (use INSTANCE_UNAVAILABLE with state=hibernated)", rel, bad)
				}
			}
		}
	}
}
