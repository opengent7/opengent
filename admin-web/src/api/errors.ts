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

export function errorMessage(err: unknown): string {
  if (err instanceof OpenGentApiError) {
    const reason = detailString(err.details, "reason");
    const field = detailString(err.details, "field");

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
    if (err.code === "PROVIDER_PLUGIN_NOT_ALLOWED" && reason) {
      const detailKey = `common:errors.details.providerPlugin.${reason}`;
      if (i18n.exists(detailKey)) return String(i18n.t(detailKey as never));
    }
    if (err.code === "CONFLICT") {
      if (field === "config.headers" || field === "headers") {
        return i18n.t("common:errors.details.originChangeHeaders");
      }
      if (field === "config.secret") {
        return i18n.t("common:errors.details.originChangeSecret");
      }
    }
    if (err.code === "INVALID_ARGUMENT" && reason) {
      if (reason === "metadata") {
        return i18n.t("common:errors.codes.ADDRESS_NOT_ALLOWED");
      }
      const envName = detailString(err.details, "env_name");
      if (reason === "managed_model_env") {
        return envName
          ? i18n.t("common:errors.details.managedModelEnvNamed", { env: envName })
          : i18n.t("common:errors.details.managedModelEnv");
      }
      if (reason === "reserved_env_name") {
        return envName
          ? i18n.t("common:errors.details.reservedEnvNameNamed", { env: envName })
          : i18n.t("common:errors.details.reservedEnvName");
      }
    }
    if (err.code === "INVALID_STATE" && reason) {
      if (reason === "plugin_in_use") {
        const count = detailNumber(err.details, "providers") ?? 1;
        return i18n.t("common:errors.details.pluginInUse", { count });
      }
      const detailKey = `common:errors.details.invalidState.${reason}`;
      if (i18n.exists(detailKey)) return String(i18n.t(detailKey as never));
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
