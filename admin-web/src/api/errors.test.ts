import { ErrorCodes, OpenGentApiError } from "@opengent/sdk";
import { describe, expect, it } from "vite-plus/test";

import { errorMessage } from "~/api/errors";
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
});
