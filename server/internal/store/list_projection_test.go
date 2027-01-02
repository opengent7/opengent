package store

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func findNamedSQLQuery(t *testing.T, path, name string) string {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // 测试读取仓库内的查询文件
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	prefix := "-- name: " + name + " "
	for _, chunk := range sqlQuerySplitRE.Split(string(raw), -1)[1:] {
		q := "-- name: " + chunk
		if strings.HasPrefix(q, prefix) {
			return q
		}
	}
	t.Fatalf("query %q not found in %s", name, path)
	return ""
}

func extractProjectedColumns(t *testing.T, query string) []string {
	t.Helper()
	var sqlLines []string
	for _, line := range strings.Split(query, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}
		sqlLines = append(sqlLines, line)
	}
	items, ok := extractSelectProjectionItems(strings.Join(sqlLines, "\n"))
	if !ok || len(items) == 0 {
		t.Fatalf("failed to parse SELECT projection:\n%s", query)
	}
	cols := make([]string, 0, len(items))
	for _, item := range items {
		expr, alias := splitProjectionAlias(item)
		col := strings.TrimSpace(alias)
		if col == "" {
			col = strings.TrimSpace(expr)
		}
		if dot := strings.LastIndex(col, "."); dot >= 0 {
			col = strings.TrimSpace(col[dot+1:])
		}
		cols = append(cols, strings.ToLower(col))
	}
	return cols
}

func TestHotListQueriesNarrowProjections(t *testing.T) {
	t.Parallel()

	t.Run("ListCustomImageBuildsPage omits scan_findings and layers", func(t *testing.T) {
		t.Parallel()
		query := findNamedSQLQuery(t, "queries/custom_images.sql", "ListCustomImageBuildsPage")
		cols := extractProjectedColumns(t, query)

		if slices.Contains(cols, "*") {
			t.Fatalf("ListCustomImageBuildsPage must not use SELECT *:\n%s", query)
		}
		for _, forbidden := range []string{"scan_findings", "layers"} {
			if slices.Contains(cols, forbidden) {
				t.Errorf("ListCustomImageBuildsPage must omit large JSONB column %q", forbidden)
			}
		}

		wantCols := []string{
			"id", "project_id", "custom_image_id", "revision", "runtime_version_id",
			"base_image_ref", "platform", "trigger", "status", "error_code", "error",
			"image_ref", "image_tag", "added_bytes", "scan_status", "scan_summary",
			"scan_db_version", "scan_waiver", "scanned_at", "verification_status",
			"verification_id", "source_build_id", "stripped_files", "log_bytes",
			"log_truncated", "build_seconds", "started_at", "finished_at",
			"created_by", "created_at", "updated_at",
		}
		if !slices.Equal(cols, wantCols) {
			t.Errorf("ListCustomImageBuildsPage columns = %v (count=%d), want %v (count=%d)", cols, len(cols), wantCols, len(wantCols))
		}

		wideFields := reflect.TypeOf(sqlc.CustomImageBuild{}).NumField()
		narrowType := reflect.TypeOf(sqlc.ListCustomImageBuildsPageRow{})
		if narrowType.NumField() != len(wantCols) {
			t.Errorf("sqlc.ListCustomImageBuildsPageRow field count = %d, want %d", narrowType.NumField(), len(wantCols))
		}
		if narrowType.NumField() >= wideFields {
			t.Errorf("narrow row field count (%d) should be strictly less than full model (%d)", narrowType.NumField(), wideFields)
		}
		for _, forbiddenField := range []string{"ScanFindings", "Layers"} {
			if _, ok := narrowType.FieldByName(forbiddenField); ok {
				t.Errorf("sqlc.ListCustomImageBuildsPageRow must not contain field %q", forbiddenField)
			}
		}

		getQuery := findNamedSQLQuery(t, "queries/custom_images.sql", "GetCustomImageBuild")
		getCols := extractProjectedColumns(t, getQuery)
		if !slices.Equal(getCols, []string{"*"}) {
			t.Errorf("GetCustomImageBuild should remain untouched (SELECT *), got %v", getCols)
		}
	})

	t.Run("ListModelGatewayProviders omits last_sync_models", func(t *testing.T) {
		t.Parallel()
		query := findNamedSQLQuery(t, "queries/model_gateway.sql", "ListModelGatewayProviders")
		cols := extractProjectedColumns(t, query)

		if slices.Contains(cols, "*") {
			t.Fatalf("ListModelGatewayProviders must not use SELECT *:\n%s", query)
		}
		if slices.Contains(cols, "last_sync_models") {
			t.Errorf("ListModelGatewayProviders must omit large JSONB column last_sync_models")
		}

		wantCols := []string{
			"id", "plugin_key", "plugin_version", "provider_kind", "name", "conversion",
			"upstream_provider", "upstream_base_url", "upstream_config",
			"base_api", "chat_base_url", "responses_base_url", "anthropic_base_url", "gemini_base_url",
			"models_url", "auth_header", "fetch_models", "backend_version",
			"inference_base_url", "inference_secret_id", "management_base_url", "management_secret_id",
			"external_scope_ref", "status", "allowed_project_ids",
			"model_sync", "auto_disable_missing", "disable_on_empty_list", "notify_email",
			"last_synced_at", "last_sync_result", "effort_rounding",
			"price_rate", "count_free", "use_first", "no_stand_in",
			"management_scope", "management_identity", "management_result", "management_checked_at",
			"dedicated_attested_by", "dedicated_attested_at",
			"reconcile_quota_per_unit", "reconcile_scope", "rotation_delete_original_key", "single_upstream_account",
			"created_at", "updated_at",
		}
		if !slices.Equal(cols, wantCols) {
			t.Errorf("ListModelGatewayProviders columns = %v (count=%d), want %v (count=%d)", cols, len(cols), wantCols, len(wantCols))
		}

		wideFields := reflect.TypeOf(sqlc.ModelGatewayProvider{}).NumField()
		narrowType := reflect.TypeOf(sqlc.ListModelGatewayProvidersRow{})
		if narrowType.NumField() != len(wantCols) {
			t.Errorf("sqlc.ListModelGatewayProvidersRow field count = %d, want %d", narrowType.NumField(), len(wantCols))
		}
		if narrowType.NumField() >= wideFields {
			t.Errorf("narrow row field count (%d) should be strictly less than full model (%d)", narrowType.NumField(), wideFields)
		}
		if _, ok := narrowType.FieldByName("LastSyncModels"); ok {
			t.Errorf("sqlc.ListModelGatewayProvidersRow must not contain field LastSyncModels")
		}

		getQuery := findNamedSQLQuery(t, "queries/model_gateway.sql", "GetModelGatewayProvider")
		getCols := extractProjectedColumns(t, getQuery)
		if !slices.Equal(getCols, []string{"*"}) {
			t.Errorf("GetModelGatewayProvider should remain untouched (SELECT *), got %v", getCols)
		}
	})

	t.Run("ListTargetK8sCredentialsByTargets omits credential_enc and check_result", func(t *testing.T) {
		t.Parallel()
		query := findNamedSQLQuery(t, "queries/targets.sql", "ListTargetK8sCredentialsByTargets")
		cols := extractProjectedColumns(t, query)

		if slices.Contains(cols, "*") {
			t.Fatalf("ListTargetK8sCredentialsByTargets must not use SELECT *:\n%s", query)
		}
		for _, forbidden := range []string{"credential_enc", "check_result"} {
			if slices.Contains(cols, forbidden) {
				t.Errorf("ListTargetK8sCredentialsByTargets must omit column %q", forbidden)
			}
		}

		wantCols := []string{"target_id", "healthy"}
		if !slices.Equal(cols, wantCols) {
			t.Errorf("ListTargetK8sCredentialsByTargets columns = %v (count=%d), want %v (count=%d)", cols, len(cols), wantCols, len(wantCols))
		}

		wideFields := reflect.TypeOf(sqlc.TargetK8sCredential{}).NumField()
		narrowType := reflect.TypeOf(sqlc.ListTargetK8sCredentialsByTargetsRow{})
		if narrowType.NumField() != len(wantCols) {
			t.Errorf("sqlc.ListTargetK8sCredentialsByTargetsRow field count = %d, want %d", narrowType.NumField(), len(wantCols))
		}
		if narrowType.NumField() >= wideFields {
			t.Errorf("narrow row field count (%d) should be strictly less than full model (%d)", narrowType.NumField(), wideFields)
		}
		for _, forbiddenField := range []string{"CredentialEnc", "CheckResult"} {
			if _, ok := narrowType.FieldByName(forbiddenField); ok {
				t.Errorf("sqlc.ListTargetK8sCredentialsByTargetsRow must not contain field %q", forbiddenField)
			}
		}

		getQuery := findNamedSQLQuery(t, "queries/targets.sql", "GetTargetK8sCredential")
		getCols := extractProjectedColumns(t, getQuery)
		if !slices.Equal(getCols, []string{"*"}) {
			t.Errorf("GetTargetK8sCredential should remain untouched (SELECT *), got %v", getCols)
		}
	})

	t.Run("ListEvalRecordedFixturesBySuite omits encrypted_fixture", func(t *testing.T) {
		t.Parallel()
		query := findNamedSQLQuery(t, "queries/eval_capture.sql", "ListEvalRecordedFixturesBySuite")
		cols := extractProjectedColumns(t, query)

		if slices.Contains(cols, "*") {
			t.Fatalf("ListEvalRecordedFixturesBySuite must not use SELECT *:\n%s", query)
		}
		if slices.Contains(cols, "encrypted_fixture") {
			t.Errorf("ListEvalRecordedFixturesBySuite must omit ciphertext column encrypted_fixture")
		}

		wantCols := []string{
			"id", "tenant_id", "suite_id", "source_trial_id", "source_kind", "name",
			"secret_scan_status", "secret_scan_findings", "approved_by", "approved_at",
			"fixture_digest", "created_by", "created_at", "updated_at",
		}
		if !slices.Equal(cols, wantCols) {
			t.Errorf("ListEvalRecordedFixturesBySuite columns = %v (count=%d), want %v (count=%d)", cols, len(cols), wantCols, len(wantCols))
		}

		wideFields := reflect.TypeOf(sqlc.EvalRecordedFixture{}).NumField()
		narrowType := reflect.TypeOf(sqlc.ListEvalRecordedFixturesBySuiteRow{})
		if narrowType.NumField() != len(wantCols) {
			t.Errorf("sqlc.ListEvalRecordedFixturesBySuiteRow field count = %d, want %d", narrowType.NumField(), len(wantCols))
		}
		if narrowType.NumField() >= wideFields {
			t.Errorf("narrow row field count (%d) should be strictly less than full model (%d)", narrowType.NumField(), wideFields)
		}
		if _, ok := narrowType.FieldByName("EncryptedFixture"); ok {
			t.Errorf("sqlc.ListEvalRecordedFixturesBySuiteRow must not contain field EncryptedFixture")
		}

		getQuery := findNamedSQLQuery(t, "queries/eval_capture.sql", "GetEvalRecordedFixture")
		getCols := extractProjectedColumns(t, getQuery)
		if !slices.Contains(getCols, "encrypted_fixture") {
			t.Errorf("GetEvalRecordedFixture should preserve encrypted_fixture, got %v", getCols)
		}
	})

	t.Run("ListAlertChannels omits config_enc", func(t *testing.T) {
		t.Parallel()
		query := findNamedSQLQuery(t, "queries/wave2d_alerts_otlp.sql", "ListAlertChannels")
		cols := extractProjectedColumns(t, query)

		if slices.Contains(cols, "*") {
			t.Fatalf("ListAlertChannels must not use SELECT *:\n%s", query)
		}
		if slices.Contains(cols, "config_enc") {
			t.Errorf("ListAlertChannels must omit ciphertext column config_enc")
		}

		wantCols := []string{
			"id", "tenant_id", "name", "channel_type", "enabled", "events",
			"config_meta", "created_by", "created_at", "updated_at",
		}
		if !slices.Equal(cols, wantCols) {
			t.Errorf("ListAlertChannels columns = %v (count=%d), want %v (count=%d)", cols, len(cols), wantCols, len(wantCols))
		}

		wideFields := reflect.TypeOf(sqlc.AlertChannel{}).NumField()
		narrowType := reflect.TypeOf(sqlc.ListAlertChannelsRow{})
		if narrowType.NumField() != len(wantCols) {
			t.Errorf("sqlc.ListAlertChannelsRow field count = %d, want %d", narrowType.NumField(), len(wantCols))
		}
		if narrowType.NumField() >= wideFields {
			t.Errorf("narrow row field count (%d) should be strictly less than full model (%d)", narrowType.NumField(), wideFields)
		}
		if _, ok := narrowType.FieldByName("ConfigEnc"); ok {
			t.Errorf("sqlc.ListAlertChannelsRow must not contain field ConfigEnc")
		}

		getQuery := findNamedSQLQuery(t, "queries/wave2d_alerts_otlp.sql", "GetAlertChannel")
		getCols := extractProjectedColumns(t, getQuery)
		if !slices.Equal(getCols, []string{"*"}) {
			t.Errorf("GetAlertChannel should remain untouched (SELECT *), got %v", getCols)
		}
		enabledQuery := findNamedSQLQuery(t, "queries/wave2d_alerts_otlp.sql", "ListEnabledAlertChannelsForEvent")
		enabledCols := extractProjectedColumns(t, enabledQuery)
		if !slices.Equal(enabledCols, []string{"*"}) {
			t.Errorf("ListEnabledAlertChannelsForEvent should remain untouched (SELECT *), got %v", enabledCols)
		}
	})

	t.Run("ListTenantOTLPExporters omits headers_enc", func(t *testing.T) {
		t.Parallel()
		query := findNamedSQLQuery(t, "queries/wave2d_alerts_otlp.sql", "ListTenantOTLPExporters")
		cols := extractProjectedColumns(t, query)

		if slices.Contains(cols, "*") {
			t.Fatalf("ListTenantOTLPExporters must not use SELECT *:\n%s", query)
		}
		if slices.Contains(cols, "headers_enc") {
			t.Errorf("ListTenantOTLPExporters must omit ciphertext column headers_enc")
		}

		wantCols := []string{
			"id", "tenant_id", "name", "endpoint", "protocol", "enabled",
			"headers_meta", "export_traces", "export_metrics", "include_bodies",
			"created_by", "created_at", "updated_at",
		}
		if !slices.Equal(cols, wantCols) {
			t.Errorf("ListTenantOTLPExporters columns = %v (count=%d), want %v (count=%d)", cols, len(cols), wantCols, len(wantCols))
		}

		wideFields := reflect.TypeOf(sqlc.TenantOtlpExporter{}).NumField()
		narrowType := reflect.TypeOf(sqlc.ListTenantOTLPExportersRow{})
		if narrowType.NumField() != len(wantCols) {
			t.Errorf("sqlc.ListTenantOTLPExportersRow field count = %d, want %d", narrowType.NumField(), len(wantCols))
		}
		if narrowType.NumField() >= wideFields {
			t.Errorf("narrow row field count (%d) should be strictly less than full model (%d)", narrowType.NumField(), wideFields)
		}
		if _, ok := narrowType.FieldByName("HeadersEnc"); ok {
			t.Errorf("sqlc.ListTenantOTLPExportersRow must not contain field HeadersEnc")
		}

		getQuery := findNamedSQLQuery(t, "queries/wave2d_alerts_otlp.sql", "GetTenantOTLPExporter")
		getCols := extractProjectedColumns(t, getQuery)
		if !slices.Equal(getCols, []string{"*"}) {
			t.Errorf("GetTenantOTLPExporter should remain untouched (SELECT *), got %v", getCols)
		}
		enabledQuery := findNamedSQLQuery(t, "queries/wave2d_alerts_otlp.sql", "ListEnabledTenantOTLPExporters")
		enabledCols := extractProjectedColumns(t, enabledQuery)
		if !slices.Equal(enabledCols, []string{"*"}) {
			t.Errorf("ListEnabledTenantOTLPExporters should remain untouched (SELECT *), got %v", enabledCols)
		}
	})

	t.Run("ListTargetNodeStatusSummariesByTargets omits wide node JSONB columns and keeps ListTargetNodesByTargets intact", func(t *testing.T) {
		t.Parallel()
		query := findNamedSQLQuery(t, "queries/targets.sql", "ListTargetNodeStatusSummariesByTargets")
		cols := extractProjectedColumns(t, query)

		if slices.Contains(cols, "*") {
			t.Fatalf("ListTargetNodeStatusSummariesByTargets must not use SELECT *:\n%s", query)
		}
		for _, forbidden := range []string{"cluster", "capacity", "used", "external", "hostname", "agent_version"} {
			if slices.Contains(cols, forbidden) {
				t.Errorf("ListTargetNodeStatusSummariesByTargets must omit column %q", forbidden)
			}
		}

		wantCols := []string{"target_id", "last_heartbeat_at", "cordoned", "firewall_status"}
		if !slices.Equal(cols, wantCols) {
			t.Errorf("ListTargetNodeStatusSummariesByTargets columns = %v (count=%d), want %v (count=%d)", cols, len(cols), wantCols, len(wantCols))
		}
		if !strings.Contains(query, "WHERE tenant_id = sqlc.arg('tenant_id') AND target_id = ANY(sqlc.arg('target_ids')::text[])") {
			t.Errorf("ListTargetNodeStatusSummariesByTargets must match ListTargetNodesByTargets WHERE predicate:\n%s", query)
		}
		if !strings.Contains(query, "ORDER BY target_id, created_at, id") {
			t.Errorf("ListTargetNodeStatusSummariesByTargets must match ListTargetNodesByTargets ORDER BY:\n%s", query)
		}

		wideFields := reflect.TypeOf(sqlc.TargetNode{}).NumField()
		narrowType := reflect.TypeOf(sqlc.ListTargetNodeStatusSummariesByTargetsRow{})
		if narrowType.NumField() != len(wantCols) {
			t.Errorf("sqlc.ListTargetNodeStatusSummariesByTargetsRow field count = %d, want %d", narrowType.NumField(), len(wantCols))
		}
		if narrowType.NumField() >= wideFields {
			t.Errorf("narrow row field count (%d) should be strictly less than full model (%d)", narrowType.NumField(), wideFields)
		}
		for _, forbiddenField := range []string{"Cluster", "Capacity", "Used", "External"} {
			if _, ok := narrowType.FieldByName(forbiddenField); ok {
				t.Errorf("sqlc.ListTargetNodeStatusSummariesByTargetsRow must not contain field %q", forbiddenField)
			}
		}

		fullNodesQuery := findNamedSQLQuery(t, "queries/targets.sql", "ListTargetNodesByTargets")
		fullNodesCols := extractProjectedColumns(t, fullNodesQuery)
		if !slices.Equal(fullNodesCols, []string{"*"}) {
			t.Errorf("ListTargetNodesByTargets should remain untouched (SELECT *), got %v", fullNodesCols)
		}
	})

	t.Run("ListTargetSandboxConfigsByTargets omits credential_enc and projects has_credential", func(t *testing.T) {
		t.Parallel()
		query := findNamedSQLQuery(t, "queries/targets.sql", "ListTargetSandboxConfigsByTargets")
		cols := extractProjectedColumns(t, query)

		if slices.Contains(cols, "*") {
			t.Fatalf("ListTargetSandboxConfigsByTargets must not use SELECT *:\n%s", query)
		}
		if slices.Contains(cols, "credential_enc") {
			t.Errorf("ListTargetSandboxConfigsByTargets must omit ciphertext column credential_enc")
		}
		wantExpr := "coalesce(octet_length(credential_enc) > 0 OR key_last4 <> '', false)::boolean AS has_credential"
		if !strings.Contains(query, wantExpr) {
			t.Errorf("ListTargetSandboxConfigsByTargets must use exact readiness expression %q:\n%s", wantExpr, query)
		}

		wantCols := []string{
			"target_id", "tenant_id", "driver", "hosting", "endpoint", "region", "data_processor", "max_concurrency",
			"key_last4", "check_result", "checked_at", "healthy", "created_by", "created_at", "updated_at",
			"sandbox_url", "egress_policy", "platform_entry", "options", "egress_mode", "platform_entry_migration",
			"settings", "extra_options", "configuration_revision", "credential_revision",
			"current_credential_version_id", "credential_changed_at", "has_credential",
		}
		if !slices.Equal(cols, wantCols) {
			t.Errorf("ListTargetSandboxConfigsByTargets columns = %v (count=%d), want %v (count=%d)", cols, len(cols), wantCols, len(wantCols))
		}

		wideFields := reflect.TypeOf(sqlc.TargetSandboxConfig{}).NumField()
		narrowType := reflect.TypeOf(sqlc.ListTargetSandboxConfigsByTargetsRow{})
		if narrowType.NumField() != len(wantCols) {
			t.Errorf("sqlc.ListTargetSandboxConfigsByTargetsRow field count = %d, want %d", narrowType.NumField(), len(wantCols))
		}
		if narrowType.NumField() != wideFields {
			t.Errorf("sqlc.ListTargetSandboxConfigsByTargetsRow field count (%d) should match TargetSandboxConfig (%d) with HasCredential replacing CredentialEnc", narrowType.NumField(), wideFields)
		}
		if _, ok := narrowType.FieldByName("CredentialEnc"); ok {
			t.Errorf("sqlc.ListTargetSandboxConfigsByTargetsRow must not contain field CredentialEnc")
		}
		if _, ok := narrowType.FieldByName("HasCredential"); !ok {
			t.Errorf("sqlc.ListTargetSandboxConfigsByTargetsRow must contain field HasCredential")
		}

		getQuery := findNamedSQLQuery(t, "queries/targets.sql", "GetTargetSandboxConfig")
		getCols := extractProjectedColumns(t, getQuery)
		if !slices.Equal(getCols, []string{"*"}) {
			t.Errorf("GetTargetSandboxConfig should remain untouched (SELECT *), got %v", getCols)
		}
	})

	t.Run("ListInstanceSecretBindingViews omits value_enc and keeps runtime ListInstanceSecretBindings and ListTenantSecrets intact", func(t *testing.T) {
		t.Parallel()
		query := findNamedSQLQuery(t, "queries/secrets.sql", "ListInstanceSecretBindingViews")
		cols := extractProjectedColumns(t, query)

		if slices.Contains(cols, "*") {
			t.Fatalf("ListInstanceSecretBindingViews must not use SELECT *:\n%s", query)
		}
		for _, forbidden := range []string{"value_enc", "tenant_id", "value_version", "project_ref_id", "bound_destination", "aad_version"} {
			if slices.Contains(cols, forbidden) {
				t.Errorf("ListInstanceSecretBindingViews must omit column %q", forbidden)
			}
		}

		wantCols := []string{
			"id", "scope", "project_id", "owner_id", "name", "type", "env_name", "file_name",
			"description", "last4", "allowed_project_ids", "created_by", "created_at", "updated_at", "purpose",
		}
		if !slices.Equal(cols, wantCols) {
			t.Errorf("ListInstanceSecretBindingViews columns = %v (count=%d), want %v (count=%d)", cols, len(cols), wantCols, len(wantCols))
		}

		wideFields := reflect.TypeOf(sqlc.Secret{}).NumField()
		narrowType := reflect.TypeOf(sqlc.ListInstanceSecretBindingViewsRow{})
		if narrowType.NumField() != len(wantCols) {
			t.Errorf("sqlc.ListInstanceSecretBindingViewsRow field count = %d, want %d", narrowType.NumField(), len(wantCols))
		}
		if narrowType.NumField() >= wideFields {
			t.Errorf("narrow row field count (%d) should be strictly less than full model (%d)", narrowType.NumField(), wideFields)
		}
		if _, ok := narrowType.FieldByName("ValueEnc"); ok {
			t.Errorf("sqlc.ListInstanceSecretBindingViewsRow must not contain field ValueEnc")
		}
		if _, ok := narrowType.FieldByName("Purpose"); !ok {
			t.Errorf("sqlc.ListInstanceSecretBindingViewsRow must contain field Purpose")
		}

		runtimeQuery := findNamedSQLQuery(t, "queries/secrets.sql", "ListInstanceSecretBindings")
		runtimeCols := extractProjectedColumns(t, runtimeQuery)
		if !slices.Equal(runtimeCols, []string{"*"}) {
			t.Errorf("ListInstanceSecretBindings should remain untouched (SELECT s.*), got %v", runtimeCols)
		}

		tenantSecretsQuery := findNamedSQLQuery(t, "queries/secrets.sql", "ListTenantSecrets")
		tenantSecretsCols := extractProjectedColumns(t, tenantSecretsQuery)
		if !slices.Equal(tenantSecretsCols, []string{"*"}) {
			t.Errorf("ListTenantSecrets should remain untouched (SELECT *), got %v", tenantSecretsCols)
		}
	})

	t.Run("GetSubscriptionAccountQuotaForUpdate and UpdateSubscriptionAccountQuotaExec stay narrow without secret columns", func(t *testing.T) {
		t.Parallel()
		query := findNamedSQLQuery(t, "queries/model_gateway_subscriptions.sql", "GetSubscriptionAccountQuotaForUpdate")
		cols := extractProjectedColumns(t, query)

		if slices.Contains(cols, "*") {
			t.Fatalf("GetSubscriptionAccountQuotaForUpdate must not use SELECT *:\n%s", query)
		}
		for _, forbidden := range []string{"value_enc", "secret_value_enc", "secret_id", "upstream_provider", "secret_bound_destination", "secret_aad_version"} {
			if slices.Contains(cols, forbidden) {
				t.Errorf("GetSubscriptionAccountQuotaForUpdate must omit column %q", forbidden)
			}
		}
		lowerQuery := strings.ToLower(query)
		if strings.Contains(lowerQuery, "join ") {
			t.Errorf("GetSubscriptionAccountQuotaForUpdate must not join providers or secrets:\n%s", query)
		}
		if !strings.Contains(lowerQuery, "for update") {
			t.Errorf("GetSubscriptionAccountQuotaForUpdate must keep FOR UPDATE locking:\n%s", query)
		}

		wantCols := []string{"observed_at", "quota_snapshot", "plan_type"}
		if !slices.Equal(cols, wantCols) {
			t.Errorf("GetSubscriptionAccountQuotaForUpdate columns = %v (count=%d), want %v (count=%d)", cols, len(cols), wantCols, len(wantCols))
		}

		wideType := reflect.TypeOf(sqlc.GetSubscriptionAccountForUpdateRow{})
		narrowType := reflect.TypeOf(sqlc.GetSubscriptionAccountQuotaForUpdateRow{})
		if narrowType.NumField() != len(wantCols) {
			t.Errorf("sqlc.GetSubscriptionAccountQuotaForUpdateRow field count = %d, want %d", narrowType.NumField(), len(wantCols))
		}
		if narrowType.NumField() >= wideType.NumField() {
			t.Errorf("narrow quota row field count (%d) must be strictly less than GetSubscriptionAccountForUpdateRow (%d)", narrowType.NumField(), wideType.NumField())
		}
		for _, forbiddenField := range []string{"SecretValueEnc", "SecretID", "UpstreamProvider", "SecretBoundDestination", "SecretAadVersion"} {
			if _, ok := narrowType.FieldByName(forbiddenField); ok {
				t.Errorf("sqlc.GetSubscriptionAccountQuotaForUpdateRow must not contain field %q", forbiddenField)
			}
		}

		execQuery := findNamedSQLQuery(t, "queries/model_gateway_subscriptions.sql", "UpdateSubscriptionAccountQuotaExec")
		if !strings.HasPrefix(execQuery, "-- name: UpdateSubscriptionAccountQuotaExec :exec") {
			t.Errorf("UpdateSubscriptionAccountQuotaExec must be :exec:\n%s", execQuery)
		}
		if strings.Contains(strings.ToLower(execQuery), "returning") {
			t.Errorf("UpdateSubscriptionAccountQuotaExec must omit RETURNING:\n%s", execQuery)
		}

		fullLockQuery := findNamedSQLQuery(t, "queries/model_gateway_subscriptions.sql", "GetSubscriptionAccountForUpdate")
		if !strings.Contains(fullLockQuery, "s.value_enc AS secret_value_enc") {
			t.Errorf("GetSubscriptionAccountForUpdate should remain intact for token refresh:\n%s", fullLockQuery)
		}
		fullUpdateQuery := findNamedSQLQuery(t, "queries/model_gateway_subscriptions.sql", "UpdateSubscriptionAccountQuota")
		if !strings.Contains(strings.ToLower(fullUpdateQuery), "returning *") {
			t.Errorf("UpdateSubscriptionAccountQuota should remain intact for callers reading returned account:\n%s", fullUpdateQuery)
		}
	})
}
