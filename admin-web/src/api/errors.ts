import { OpenGentApiError } from "@opengent/sdk";

import { i18n } from "~/i18n";

function detailString(details: unknown, key: string): string {
  if (!details || typeof details !== "object") return "";
  const v = (details as Record<string, unknown>)[key];
  return typeof v === "string" ? v : "";
}

function detailNumber(details: unknown, key: string): number | undefined {
  if (!details || typeof details !== "object") return undefined;
  const v = (details as Record<string, unknown>)[key];
  return typeof v === "number" && Number.isFinite(v) ? v : undefined;
}

export const KNOWN_ERROR_FIELDS: ReadonlySet<string> = new Set([
  "Idempotency-Key",
  "Last-Event-ID",
  "access",
  "access_mode",
  "account",
  "account_label",
  "accounts",
  "acknowledge_egress_losses",
  "acp_key",
  "actions.inject_system_prompt",
  "actions.set_reasoning_effort",
  "actor_type",
  "admin.email",
  "admin.name",
  "affinity_mode",
  "after_seq",
  "agent",
  "agent_constraints",
  "agent_driver",
  "agent_id",
  "agent_keys",
  "agent_version",
  "agent_versions",
  "allow_dedicated_management",
  "allowed_personal_login_drivers",
  "allowed_project_ids",
  "api_key",
  "api_server",
  "applicable_agents",
  "arm_key",
  "auth_header",
  "auth_kind",
  "auto_promote",
  "backend_model",
  "backend_route_ref",
  "backend_version",
  "base_api",
  "base_url",
  "bindable_t3code_env_names",
  "bindings",
  "body",
  "body_capture_max_bytes",
  "body_capture_retention_days",
  "branding",
  "budget_usd_daily",
  "budget_usd_monthly",
  "ca_pem",
  "callback_url",
  "caller_kind",
  "canary_percent",
  "capture_enabled",
  "channel",
  "cidr",
  "clear_price",
  "cli_source",
  "client_id",
  "client_secret",
  "code_challenge",
  "code_challenge_method",
  "compatible_runtime",
  "conditions.prompt_regexes",
  "config",
  "config.headers",
  "config.secret",
  "confirm_slug",
  "content",
  "content_routing.decision_model.backend_model",
  "content_routing.decision_model.hints",
  "content_routing.decision_model.protocol",
  "content_routing.decision_model.provider_id",
  "content_routing.decision_model.timeout_ms",
  "content_routing.rules",
  "context_tokens",
  "continuation_model_mismatch",
  "conversion",
  "credential.api_key",
  "credential_mode",
  "custom_image_id",
  "data",
  "days",
  "decision_reason",
  "dedicated_attestation",
  "default",
  "default_locale",
  "default_quotas",
  "default_role",
  "default_timezone",
  "delivery_mode",
  "description",
  "display_name",
  "domain",
  "domains",
  "drain_only",
  "driver",
  "effort",
  "effort_rounding",
  "egress_mode",
  "email",
  "enabled_by_default",
  "endpoint",
  "enterprise_host",
  "env_name",
  "error_class",
  "eval_approval_id",
  "events",
  "expected_config_version",
  "expected_sha256",
  "expected_version",
  "expires_in_days",
  "external_scope_ref",
  "features",
  "file_name",
  "first_token_timeout_sec",
  "flow_kind",
  "from",
  "grantee_id",
  "granularity",
  "group_by",
  "groups_claim",
  "headers",
  "hidden_drivers",
  "host",
  "host_key_fingerprint",
  "hours",
  "id",
  "ide_extension_gallery_url",
  "ide_extension_marketplace",
  "ide_terminal_env",
  "image",
  "image_build",
  "include_bodies",
  "inference_api_key",
  "inference_base_url",
  "insecure_skip_tls_verify",
  "instance",
  "instance_class",
  "instance_id",
  "instance_ids",
  "integrity",
  "issuer",
  "items",
  "k8s_credential",
  "key",
  "kind",
  "kubeconfig",
  "label",
  "labels",
  "last_event_id",
  "level",
  "limits",
  "limits.max_concurrency",
  "limits.max_rpm",
  "locale",
  "logo_asset_id",
  "maintenance_window",
  "managed_mode",
  "management_api_key",
  "management_base_url",
  "management_scope",
  "manifest",
  "manual_member_ref",
  "max_projects",
  "max_turns",
  "mcp_stdio_scan_high_action",
  "mcp_transport",
  "member_index",
  "members",
  "min_client_version",
  "min_sandbox_level",
  "mode",
  "model",
  "model_gateway_auto_group_min_providers",
  "model_gateway_auto_group_strategy",
  "model_gateway_default_models",
  "model_gateway_defaults",
  "model_gateway_pii_config",
  "model_gateway_restart_changes",
  "model_gateway_unrouted_keys",
  "model_key_issuers",
  "model_patterns",
  "model_slug",
  "model_sync",
  "model_virtual_key_max_ttl_days",
  "model_virtual_key_member_limit",
  "models",
  "name",
  "name_override",
  "op",
  "org_id",
  "overlap_hours",
  "owner_id",
  "package",
  "packages",
  "page_token",
  "password",
  "patience_sec",
  "percent",
  "personal_login_drivers",
  "pii_masking_override",
  "pinned_version",
  "platform",
  "platform_entry",
  "platform_entry_migration",
  "plugin",
  "plugin_key",
  "plugin_options",
  "policy",
  "port",
  "preferences",
  "price.currency",
  "price_rate",
  "private_key",
  "project_id",
  "project_ids",
  "prompt",
  "prompt_text",
  "protocol",
  "protocols",
  "provider",
  "provider_id",
  "provider_plugin_allowed_specs",
  "quota_overrides",
  "range",
  "reason",
  "rebuild_snapshot_fallback",
  "reconcile_quota_per_unit",
  "reconcile_scope",
  "redirect_uri",
  "relay_settings",
  "release",
  "remote",
  "remote.builtin_web_search.base_url",
  "remote.delivery_mode",
  "remote.headers",
  "remote.oauth",
  "remote.oauth.authorization_url",
  "remote.url",
  "request_id",
  "requested_mode",
  "result",
  "revision",
  "role",
  "role_mappings",
  "rollout",
  "rotation_delete_original_key",
  "route_group_id",
  "route_group_ids",
  "route_protocol_override",
  "rule",
  "runtime_agent_version",
  "runtime_version_id",
  "sandbox",
  "sandbox.data_processor",
  "sandbox.driver",
  "sandbox.endpoint",
  "sandbox.options",
  "sandbox.platform_entry_migration",
  "sandbox.region",
  "sandbox.sandbox_url",
  "sandbox.settings",
  "sandbox_credential",
  "sandbox_credential.api_key",
  "sandbox_settings",
  "sandbox_upgrade_apply",
  "scan_block_severity",
  "scope",
  "scopes",
  "secret_id",
  "secret_ids",
  "secret_refs",
  "service",
  "session_id",
  "session_restart_warning_minutes",
  "settings",
  "signin",
  "single_upstream_account",
  "sink_mode",
  "skill_scan_high_action",
  "slug",
  "source.commit",
  "source.url",
  "spec",
  "start_wait",
  "start_wait_seconds",
  "state",
  "status",
  "status_code",
  "stdio",
  "strategy",
  "subscription_plugin_approvals",
  "t3_version",
  "tail",
  "target_id",
  "task_prompt",
  "tenant_default_status",
  "tenant_id",
  "tenant_name",
  "tenant_slug",
  "text",
  "timezone",
  "to",
  "token",
  "token_name",
  "tools",
  "tos_accepted",
  "tos_ack",
  "ttl_days",
  "type",
  "tz",
  "upgrade_policy",
  "upstream_base_url",
  "upstream_config",
  "upstream_config.aws_api_mode",
  "upstream_config.aws_auth_mode",
  "upstream_config.aws_region",
  "upstream_config.azure_api_version",
  "upstream_config.azure_deployment",
  "upstream_config.gcp_auth_mode",
  "upstream_config.gcp_location",
  "upstream_config.gcp_project_id",
  "upstream_config.gcp_publisher",
  "upstream_config.plugin_id",
  "upstream_config.plugin_npm",
  "upstream_config.plugin_provider_id",
  "upstream_provider",
  "url",
  "use_standard_image",
  "user_id",
  "username",
  "value",
  "verification",
  "verification.owner_id",
  "verification.project_id",
  "version",
  "version_policy",
  "version_policy.auto_discover",
  "version_policy.auto_publish",
  "version_policy.cooldown_hours",
  "version_policy.range",
  "version_range",
  "visibility",
]);

const KNOWN_INDEXED_FIELD_PATTERNS: readonly RegExp[] = [
  /^members\[\d{1,4}\](?:\.(?:id|provider_id|account_id|backend_model|protocol|weight|priority|enabled))?$/,
  /^accounts\[\d{1,4}\](?:\.(?:auth_kind|account_label|api_key|weight|priority|enabled))?$/,
  /^models\[\d{1,4}\](?:\.(?:model_slug|backend_model|backend_route_ref|display_name|protocols|context_tokens))?$/,
];

const KNOWN_MANAGED_MODEL_ENV_NAMES: ReadonlySet<string> = new Set([
  "ANTHROPIC_BASE_URL",
  "ANTHROPIC_AUTH_TOKEN",
  "ANTHROPIC_API_KEY",
  "ANTHROPIC_MODEL",
  "OPENAI_BASE_URL",
  "OPENAI_API_KEY",
]);

const KNOWN_RESERVED_ENV_NAMES: ReadonlySet<string> = new Set([
  "PATH",
  "HOME",
  "USER",
  "SHELL",
  "PWD",
  "LANG",
  "TERM",
  "LD_PRELOAD",
  "LD_LIBRARY_PATH",
  "NODE_OPTIONS",
  "T3CODE_CODEX_LAUNCH_ARGS",
]);

function safeField(details: unknown): string {
  const field = detailString(details, "field");
  if (!field) return "";
  if (KNOWN_ERROR_FIELDS.has(field)) return field;
  return KNOWN_INDEXED_FIELD_PATTERNS.some((re) => re.test(field)) ? field : "";
}

export const API_ONLY_FIELDS: ReadonlySet<string> = new Set([
  "Idempotency-Key",
  "Last-Event-ID",
  "actor_type",
  "after_seq",
  "body",
  "code_challenge",
  "code_challenge_method",
  "data",
  "drain_only",
  "expected_config_version",
  "expected_sha256",
  "expected_version",
  "flow_kind",
  "id",
  "items",
  "last_event_id",
  "member_index",
  "op",
  "page_token",
  "request_id",
  "requested_mode",
  "service",
  "session_id",
  "signin",
  "start_wait",
  "start_wait_seconds",
  "status_code",
  "tail",
]);

export function fieldLabel(field: string): string {
  const indexed = /^(members|accounts|models)\[(\d+)\](?:\.(\w+))?$/.exec(field);
  if (indexed) {
    const [, list, index, name] = indexed;
    const item = i18n.t(
      `common:errors.indexedFields.${list as "members" | "accounts" | "models"}`,
      {
        n: Number(index) + 1,
      },
    );
    return name && name !== "id"
      ? i18n.t("common:errors.indexedFields.withField", { item, field: fieldLabel(name) })
      : item;
  }
  const last = field.slice(field.lastIndexOf(".") + 1);
  for (const name of [field.replaceAll(".", "_"), last]) {
    const key = `common:errors.fields.${name}`;
    if (i18n.exists(key)) return String(i18n.t(key as never));
  }
  return field;
}

const REASON_DETAIL_NAMESPACES: Readonly<Record<string, string>> = {
  PROVIDER_PLUGIN_NOT_ALLOWED: "providerPlugin",
  PERMISSION_DENIED: "permissionDenied",
  CONFLICT: "conflict",
  INVALID_ARGUMENT: "invalidArgument",
  INVALID_STATE: "invalidState",
  UNAVAILABLE: "unavailable",
  IMAGE_APPROVAL_REQUIRED: "imageApprovalRequired",
};

const KNOWN_MULTI_CLOUD_MESSAGES: Readonly<Record<string, readonly string[]>> = {
  CONFLICT: [
    "MULTI_CLOUD_V1_NOT_ENABLED",
    "RECONCILIATION_PENDING",
    "UNBOUND_N1_TOKENS_DRAINING",
    "MULTI_CLOUD_V1_RESOURCES_NOT_DRAINED",
    "BOUND_N_TOKENS_DRAINING",
    "SAME_TARGET_USE_REBUILD",
    "SAME_OR_UNPROVEN_PHYSICAL_HOST_USE_REBUILD",
    "TRACK2B_MIGRATION_DESTINATION_FORBIDDEN",
    "TRACK2B_ZERO_RPO_CAPTURE_UNSUPPORTED",
    "INSTANCE_MIGRATION_IN_PROGRESS",
    "INSTANCE_NOT_PLACED",
    "EXPLICIT_SNAPSHOT_NOT_AVAILABLE",
    "TRANSITION_DISPATCH_REVISION_MISMATCH",
    "TRANSITION_ALREADY_RECONCILED_OR_STALE",
    "FRESH_CREATE_GRANT_NOT_MATCHING",
    "PLACEMENT_ALREADY_TERMINAL",
    "PLACEMENT_NOT_RECLAIMABLE",
    "NODE_LEASE_NOT_QUARANTINED",
  ],
  PERMISSION_DENIED: ["TENANT_CLOUD_ACCOUNT_ADMIN_REQUIRED"],
};

function multiCloudMessage(code: string, message: string): string | undefined {
  const allowed = KNOWN_MULTI_CLOUD_MESSAGES[code];
  if (!allowed || !allowed.includes(message)) return undefined;
  const key = `common:errors.details.multiCloud.${message}`;
  return i18n.exists(key) ? String(i18n.t(key as never)) : undefined;
}

function reasonDetailMessage(code: string, reason: string): string | undefined {
  if (!reason) return undefined;
  const ns = REASON_DETAIL_NAMESPACES[code];
  if (!ns) return undefined;
  const detailKey = `common:errors.details.${ns}.${reason}`;
  return i18n.exists(detailKey) ? String(i18n.t(detailKey as never)) : undefined;
}

export function errorMessage(err: unknown): string {
  if (err instanceof OpenGentApiError) {
    const reason = detailString(err.details, "reason");
    const field = safeField(err.details);
    const retryAfter = detailNumber(err.details, "retry_after_seconds");

    if (err.code === "SKILL_SCAN_BLOCKED") {
      const score = detailNumber(err.details, "score");
      const count = detailNumber(err.details, "findings_count");
      if (score !== undefined && count !== undefined) {
        return i18n.t("common:errors.details.skillScanBlocked", { score, count });
      }
    }
    if (err.code === "MCP_SCAN_BLOCKED") {
      const score = detailNumber(err.details, "score");
      const count = detailNumber(err.details, "findings_count");
      if (score !== undefined && count !== undefined) {
        return i18n.t("common:errors.details.mcpScanBlocked", { score, count });
      }
    }
    if (err.code === "RATE_LIMITED" && retryAfter !== undefined && retryAfter > 0) {
      return i18n.t("common:errors.details.rateLimitedRetryAfter", {
        seconds: Math.ceil(retryAfter),
      });
    }
    if (err.code === "ACCOUNT_LOCKED" && retryAfter !== undefined && retryAfter > 0) {
      return i18n.t("common:errors.details.accountLockedRetryAfter", {
        seconds: Math.ceil(retryAfter),
      });
    }
    if (err.code === "QUOTA_EXCEEDED") {
      const quotaKey = detailString(err.details, "quota") || detailString(err.details, "resource");
      const quotaI18nKey = quotaKey ? `common:errors.details.quotas.${quotaKey}` : "";
      const quotaLabel =
        quotaI18nKey && i18n.exists(quotaI18nKey) ? String(i18n.t(quotaI18nKey as never)) : "";
      const limit = detailNumber(err.details, "limit");
      if (quotaLabel && limit !== undefined) {
        return i18n.t("common:errors.details.quotaExceededNamedLimit", {
          quota: quotaLabel,
          limit,
        });
      }
      if (quotaLabel) {
        return i18n.t("common:errors.details.quotaExceededNamed", { quota: quotaLabel });
      }
      if (limit !== undefined) {
        return i18n.t("common:errors.details.quotaExceededLimit", { limit });
      }
    }
    if (err.code === "INVALID_ARGUMENT" && reason === "metadata") {
      return i18n.t("common:errors.codes.ADDRESS_NOT_ALLOWED");
    }
    if (err.code === "INVALID_STATE" && reason === "plugin_in_use") {
      const count = detailNumber(err.details, "providers") ?? 1;
      return i18n.t("common:errors.details.pluginInUse", { count });
    }
    const reasonMsg = reasonDetailMessage(err.code, reason);
    if (reasonMsg) return reasonMsg;
    const multiCloudMsg = multiCloudMessage(err.code, err.message);
    if (multiCloudMsg) return multiCloudMsg;
    if (err.code === "CONFLICT") {
      if (field === "config.headers" || field === "headers") {
        return i18n.t("common:errors.details.originChangeHeaders");
      }
      if (field === "config.secret") {
        return i18n.t("common:errors.details.originChangeSecret");
      }
      if (field) {
        return i18n.t("common:errors.details.conflictField", { field: fieldLabel(field) });
      }
    }
    if (err.code === "INVALID_ARGUMENT") {
      const envName = detailString(err.details, "env_name");
      if (reason === "managed_model_env") {
        return KNOWN_MANAGED_MODEL_ENV_NAMES.has(envName)
          ? i18n.t("common:errors.details.managedModelEnvNamed", { env: envName })
          : i18n.t("common:errors.details.managedModelEnv");
      }
      if (reason === "reserved_env_name") {
        return KNOWN_RESERVED_ENV_NAMES.has(envName)
          ? i18n.t("common:errors.details.reservedEnvNameNamed", { env: envName })
          : i18n.t("common:errors.details.reservedEnvName");
      }
      if (field) {
        return i18n.t("common:errors.details.invalidArgumentField", {
          field: fieldLabel(field),
        });
      }
    }

    const key = `common:errors.codes.${err.code}`;
    return i18n.exists(key) ? i18n.t(key as never) : i18n.t("common:errors.generic");
  }
  if (err instanceof TypeError) return i18n.t("common:errors.network");
  return i18n.t("common:errors.generic");
}

export function errorRequestId(err: unknown): string | undefined {
  return err instanceof OpenGentApiError ? err.requestId : undefined;
}

export function isApiError(err: unknown, ...codes: string[]): err is OpenGentApiError {
  return err instanceof OpenGentApiError && (codes.length === 0 || codes.includes(err.code));
}
