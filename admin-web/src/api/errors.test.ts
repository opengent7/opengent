import { ErrorCodes, OpenGentApiError } from "@opengent/sdk";
import { describe, expect, it } from "vite-plus/test";

import { API_ONLY_FIELDS, errorMessage, fieldLabel, KNOWN_ERROR_FIELDS } from "~/api/errors";
import { i18n, LOCALES } from "~/i18n";

describe("errorMessage", () => {
  it.each(LOCALES)("translates every contract error code in %s", (locale) => {
    const { codes } = (
      i18n.getResourceBundle(locale, "common") as { errors: { codes: Record<string, string> } }
    ).errors;
    expect(Object.keys(ErrorCodes).filter((code) => !codes[code])).toEqual([]);
  });

  it("falls back to the generic message for codes from a newer server", () => {
    const err = new OpenGentApiError(400, "SOMETHING_NEW", "x");
    expect(errorMessage(err)).toBe(errorMessage(new Error("x")));
  });

  it("formats detail-aware messages for skillscan block, plugin allowlist, origin change conflict, and plugin in-use", () => {
    const scanErr = new OpenGentApiError(409, "SKILL_SCAN_BLOCKED", "blocked", {
      score: 95,
      findings_count: 3,
    });
    expect(errorMessage(scanErr)).toContain("95");
    expect(errorMessage(scanErr)).toContain("3");

    const mcpScanErr = new OpenGentApiError(409, "MCP_SCAN_BLOCKED", "blocked", {
      score: 65,
      findings_count: 2,
    });
    expect(errorMessage(mcpScanErr)).toContain("65");
    expect(errorMessage(mcpScanErr)).toContain("2");
    expect(errorMessage(mcpScanErr)).not.toBe(errorMessage(scanErr));

    const allowErr = new OpenGentApiError(403, "PROVIDER_PLUGIN_NOT_ALLOWED", "not allowed", {
      reason: "spec_not_in_allowlist",
    });
    expect(errorMessage(allowErr)).not.toBe(errorMessage(new Error("fallback")));

    const headersErr = new OpenGentApiError(409, "CONFLICT", "origin changed", {
      field: "config.headers",
    });
    expect(errorMessage(headersErr)).not.toBe(
      errorMessage(new OpenGentApiError(409, "CONFLICT", "generic")),
    );

    const inUseErr = new OpenGentApiError(409, "INVALID_STATE", "in use", {
      reason: "plugin_in_use",
      providers: 2,
    });
    expect(errorMessage(inUseErr)).toContain("2");

    const managedEnvErr = new OpenGentApiError(400, "INVALID_ARGUMENT", "managed model env", {
      field: "secret_ids",
      reason: "managed_model_env",
      env_name: "OPENAI_API_KEY",
    });
    expect(errorMessage(managedEnvErr)).toContain("OPENAI_API_KEY");
    expect(errorMessage(managedEnvErr)).not.toBe(
      errorMessage(new OpenGentApiError(400, "INVALID_ARGUMENT", "generic")),
    );

    const metadataErr = new OpenGentApiError(400, "INVALID_ARGUMENT", "cloud metadata blocked", {
      field: "cidr",
      reason: "metadata",
    });
    expect(errorMessage(metadataErr)).toBe(
      errorMessage(new OpenGentApiError(400, "ADDRESS_NOT_ALLOWED", "metadata")),
    );
    expect(errorMessage(metadataErr)).not.toBe(
      errorMessage(new OpenGentApiError(400, "INVALID_ARGUMENT", "generic")),
    );

    const evalPlatformOff = new OpenGentApiError(409, "INVALID_STATE", "platform off", {
      field: "capture_enabled",
      reason: "eval_capture_platform_disabled",
    });
    const evalTenantOff = new OpenGentApiError(409, "INVALID_STATE", "tenant off", {
      field: "capture_enabled",
      reason: "eval_capture_tenant_disabled",
    });
    const genericState = errorMessage(new OpenGentApiError(409, "INVALID_STATE", "generic"));
    expect(errorMessage(evalPlatformOff)).not.toBe(genericState);
    expect(errorMessage(evalTenantOff)).not.toBe(genericState);
    expect(errorMessage(evalPlatformOff)).not.toBe(errorMessage(evalTenantOff));
  });

  it("formats structured details for rate limits, lockouts, quotas, fields, permissions, and plugin eval blocks", () => {
    const rateErr = new OpenGentApiError(429, "RATE_LIMITED", "slow down", {
      retry_after_seconds: 12,
    });
    expect(errorMessage(rateErr)).toContain("12");

    const lockErr = new OpenGentApiError(429, "ACCOUNT_LOCKED", "locked", {
      retry_after_seconds: 45,
    });
    expect(errorMessage(lockErr)).toContain("45");

    const quotaErr = new OpenGentApiError(403, "QUOTA_EXCEEDED", "quota", {
      quota: "custom_images",
      limit: 20,
    });
    expect(errorMessage(quotaErr)).toContain("20");
    expect(errorMessage(quotaErr)).not.toBe(
      errorMessage(new OpenGentApiError(403, "QUOTA_EXCEEDED", "generic")),
    );

    const unknownQuotaErr = new OpenGentApiError(403, "QUOTA_EXCEEDED", "raw", {
      quota: "secret_internal_token",
    });
    expect(errorMessage(unknownQuotaErr)).not.toContain("secret_internal_token");

    const fieldErr = new OpenGentApiError(400, "INVALID_ARGUMENT", "bad", {
      field: "project_id",
    });
    expect(errorMessage(fieldErr)).toContain("「项目」");

    const conflictErr = new OpenGentApiError(409, "CONFLICT", "dup", {
      field: "slug",
    });
    expect(errorMessage(conflictErr)).toContain("「标识」");

    const permErr = new OpenGentApiError(403, "PERMISSION_DENIED", "denied", {
      reason: "super_admin_read_only",
    });
    expect(errorMessage(permErr)).not.toBe(
      errorMessage(new OpenGentApiError(403, "PERMISSION_DENIED", "generic")),
    );

    const revokedApproval = new OpenGentApiError(403, "PROVIDER_PLUGIN_NOT_ALLOWED", "revoked", {
      reason: "approval_revoked",
    });
    const digestChanged = new OpenGentApiError(403, "PROVIDER_PLUGIN_NOT_ALLOWED", "changed", {
      reason: "digest_changed",
    });
    const genericPlugin = errorMessage(
      new OpenGentApiError(403, "PROVIDER_PLUGIN_NOT_ALLOWED", "generic"),
    );
    expect(errorMessage(revokedApproval)).not.toBe(genericPlugin);
    expect(errorMessage(digestChanged)).not.toBe(genericPlugin);
    expect(errorMessage(revokedApproval)).not.toBe(errorMessage(digestChanged));

    const indexedErr = new OpenGentApiError(400, "INVALID_ARGUMENT", "bad member", {
      field: "members[0].provider_id",
    });
    expect(errorMessage(indexedErr)).toContain("「第 1 个成员的供应商」");

    for (const [field, label] of [
      ["upstream_base_url", "上游地址"],
      ["upstream_config.aws_region", "AWS 区域"],
      ["model_slug", "对外模型名"],
      ["affinity_mode", "会话粘连"],
      ["to", "结束日期"],
      ["version_policy", "版本策略"],
      ["version_policy.range", "平台版本范围（SemVer）"],
      ["version_policy.auto_publish", "自动发布通道"],
      ["version_policy.cooldown_hours", "冷却时长（小时）"],
      ["credential.api_key", "API Key"],
      ["accounts[2]", "第 3 个账户"],
      ["Idempotency-Key", "Idempotency-Key"],
    ] as const) {
      expect(
        errorMessage(new OpenGentApiError(400, "INVALID_ARGUMENT", "bad", { field })),
      ).toContain(`「${label}」`);
    }

    const reservedKnown = new OpenGentApiError(400, "INVALID_ARGUMENT", "reserved", {
      field: "secret_ids",
      reason: "reserved_env_name",
      env_name: "T3CODE_CODEX_LAUNCH_ARGS",
    });
    expect(errorMessage(reservedKnown)).toContain("T3CODE_CODEX_LAUNCH_ARGS");
  });

  it("blocks unregistered fields, unknown env_names, unknown reasons, non-finite numbers, and raw messages", () => {
    const genericInvalid = errorMessage(new OpenGentApiError(400, "INVALID_ARGUMENT", "raw"));
    const genericConflict = errorMessage(new OpenGentApiError(409, "CONFLICT", "raw"));
    const genericRate = errorMessage(new OpenGentApiError(429, "RATE_LIMITED", "raw"));
    const genericLock = errorMessage(new OpenGentApiError(429, "ACCOUNT_LOCKED", "raw"));
    const genericScan = errorMessage(new OpenGentApiError(409, "SKILL_SCAN_BLOCKED", "raw"));
    const genericPerm = errorMessage(new OpenGentApiError(403, "PERMISSION_DENIED", "raw"));
    const genericPlugin = errorMessage(
      new OpenGentApiError(403, "PROVIDER_PLUGIN_NOT_ALLOWED", "raw"),
    );
    const genericState = errorMessage(new OpenGentApiError(409, "INVALID_STATE", "raw"));

    const badCharsField = new OpenGentApiError(400, "INVALID_ARGUMENT", "bad", {
      field: "foo<script>alert(1)</script>",
    });
    expect(errorMessage(badCharsField)).toBe(genericInvalid);
    expect(errorMessage(badCharsField)).not.toContain("script");

    const unregisteredInvalid = new OpenGentApiError(400, "INVALID_ARGUMENT", "bad", {
      field: "unregistered_secret_field",
    });
    expect(errorMessage(unregisteredInvalid)).toBe(genericInvalid);
    expect(errorMessage(unregisteredInvalid)).not.toContain("unregistered_secret_field");

    const unregisteredConflict = new OpenGentApiError(409, "CONFLICT", "dup", {
      field: "custom_internal_key",
    });
    expect(errorMessage(unregisteredConflict)).toBe(genericConflict);
    expect(errorMessage(unregisteredConflict)).not.toContain("custom_internal_key");

    const unregisteredIndexed = new OpenGentApiError(400, "INVALID_ARGUMENT", "bad", {
      field: "members[0].secret_token",
    });
    expect(errorMessage(unregisteredIndexed)).toBe(genericInvalid);
    expect(errorMessage(unregisteredIndexed)).not.toContain("secret_token");

    const unknownManagedEnv = new OpenGentApiError(400, "INVALID_ARGUMENT", "raw", {
      reason: "managed_model_env",
      env_name: "CUSTOM_SECRET_API_KEY",
    });
    expect(errorMessage(unknownManagedEnv)).toBe(i18n.t("common:errors.details.managedModelEnv"));
    expect(errorMessage(unknownManagedEnv)).not.toContain("CUSTOM_SECRET_API_KEY");

    const unknownReservedEnv = new OpenGentApiError(400, "INVALID_ARGUMENT", "raw", {
      reason: "reserved_env_name",
      env_name: "T3CODE_ARBITRARY_SECRET",
    });
    expect(errorMessage(unknownReservedEnv)).toBe(i18n.t("common:errors.details.reservedEnvName"));
    expect(errorMessage(unknownReservedEnv)).not.toContain("T3CODE_ARBITRARY_SECRET");

    expect(
      errorMessage(
        new OpenGentApiError(403, "PERMISSION_DENIED", "raw", { reason: "unknown_reason" }),
      ),
    ).toBe(genericPerm);
    expect(
      errorMessage(
        new OpenGentApiError(403, "PROVIDER_PLUGIN_NOT_ALLOWED", "raw", {
          reason: "unknown_reason",
        }),
      ),
    ).toBe(genericPlugin);
    expect(
      errorMessage(new OpenGentApiError(409, "INVALID_STATE", "raw", { reason: "unknown_reason" })),
    ).toBe(genericState);

    expect(
      errorMessage(
        new OpenGentApiError(429, "RATE_LIMITED", "raw", { retry_after_seconds: Number.NaN }),
      ),
    ).toBe(genericRate);
    expect(
      errorMessage(
        new OpenGentApiError(429, "ACCOUNT_LOCKED", "raw", {
          retry_after_seconds: Number.POSITIVE_INFINITY,
        }),
      ),
    ).toBe(genericLock);
    expect(
      errorMessage(new OpenGentApiError(429, "RATE_LIMITED", "raw", { retry_after_seconds: 0 })),
    ).toBe(genericRate);
    expect(
      errorMessage(
        new OpenGentApiError(409, "SKILL_SCAN_BLOCKED", "raw", {
          score: Number.NaN,
          findings_count: 3,
        }),
      ),
    ).toBe(genericScan);

    const rawMsgErr = new OpenGentApiError(500, "INTERNAL", "pg: password=super-secret-xyz");
    expect(errorMessage(rawMsgErr)).not.toContain("super-secret-xyz");
    expect(errorMessage(rawMsgErr)).not.toContain("pg:");
  });

  it("formats newly added structured reasons and whitelisted fields", () => {
    const genericState = errorMessage(new OpenGentApiError(409, "INVALID_STATE", "generic"));
    for (const reason of ["target_has_instances", "eval_trials_reference"]) {
      expect(
        errorMessage(new OpenGentApiError(409, "INVALID_STATE", "blocked", { reason })),
      ).not.toBe(genericState);
    }

    for (const [field, label] of [
      ["arm_key", "对比组标识"],
      ["eval_approval_id", "插件审批 ID"],
      ["prompt_text", "提示词"],
      ["remote.builtin_web_search.base_url", "Base URL"],
    ] as const) {
      expect(
        errorMessage(new OpenGentApiError(400, "INVALID_ARGUMENT", "bad", { field })),
      ).toContain(`「${label}」`);
    }

    const genericConflict = errorMessage(new OpenGentApiError(409, "CONFLICT", "raw"));
    expect(
      errorMessage(new OpenGentApiError(409, "CONFLICT", "MULTI_CLOUD_V1_NOT_ENABLED")),
    ).not.toBe(genericConflict);
    expect(
      errorMessage(
        new OpenGentApiError(409, "CONFLICT", "SAME_OR_UNPROVEN_PHYSICAL_HOST_USE_REBUILD"),
      ),
    ).not.toBe(genericConflict);
    expect(
      errorMessage(
        new OpenGentApiError(403, "PERMISSION_DENIED", "TENANT_CLOUD_ACCOUNT_ADMIN_REQUIRED"),
      ),
    ).not.toBe(errorMessage(new OpenGentApiError(403, "PERMISSION_DENIED", "raw")));
  });

  it("gives every known field a form label unless only API callers can send it", () => {
    const sameAsName = new Set(["kubeconfig"]);
    const missing = [...KNOWN_ERROR_FIELDS].filter(
      (field) =>
        !API_ONLY_FIELDS.has(field) && !sameAsName.has(field) && fieldLabel(field) === field,
    );
    expect(missing).toEqual([]);
    expect([...API_ONLY_FIELDS].filter((field) => fieldLabel(field) !== field)).toEqual([]);
    expect([...API_ONLY_FIELDS].filter((field) => !KNOWN_ERROR_FIELDS.has(field))).toEqual([]);
    for (const item of [
      ...[
        "id",
        "provider_id",
        "account_id",
        "backend_model",
        "protocol",
        "weight",
        "priority",
        "enabled",
      ].map((f) => `members[0].${f}`),
      ...["auth_kind", "account_label", "api_key", "weight", "priority", "enabled"].map(
        (f) => `accounts[0].${f}`,
      ),
      ...[
        "model_slug",
        "backend_model",
        "backend_route_ref",
        "display_name",
        "protocols",
        "context_tokens",
      ].map((f) => `models[0].${f}`),
    ]) {
      expect(fieldLabel(item), item).not.toMatch(/[a-z]_[a-z]|的id$/);
    }
  });
});
