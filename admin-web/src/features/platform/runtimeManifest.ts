import type { components } from "@opengent/sdk";

import type { RuntimeFeature } from "~/features/platform/runtimeFeatures";

type RuntimeManifest = components["schemas"]["RuntimeManifest"];

export const RUNTIME_IMAGE_RE = /^[^@\s]+@sha256:[0-9a-f]{64}$/;
export const RUNTIME_VERSION_RE = /^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$/;

export function isValidRuntimeVersion(raw: string): boolean {
  const v = raw.trim();
  return RUNTIME_VERSION_RE.test(v) && v.toLowerCase() !== "latest";
}

export type ManifestValidationIssue =
  | { code: "syntax"; detail: string }
  | {
      code:
        | "notObject"
        | "schema"
        | "version"
        | "t3_version"
        | "features"
        | "runtime_agent_version"
        | "min_client_version"
        | "variant"
        | "cli_order"
        | "clis"
        | "settings_defaults_digest"
        | "t3_v2_migrations"
        | "controlled_access_v2";
    };

export type ParseOfflineManifestResult =
  | { ok: true; value?: RuntimeManifest }
  | { ok: false; issues: ManifestValidationIssue[] };

export function parseOfflineManifest(raw: string): ParseOfflineManifestResult {
  const trimmed = raw.trim();
  if (!trimmed) return { ok: true };
  let parsed: unknown;
  try {
    parsed = JSON.parse(trimmed);
  } catch (err) {
    return {
      ok: false,
      issues: [{ code: "syntax", detail: err instanceof Error ? err.message : String(err) }],
    };
  }
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
    return { ok: false, issues: [{ code: "notObject" }] };
  }
  const obj = parsed as Record<string, unknown>;
  const issues: ManifestValidationIssue[] = [];

  if (obj.schema !== 1) issues.push({ code: "schema" });
  if (typeof obj.version !== "string" || !isValidRuntimeVersion(obj.version)) {
    issues.push({ code: "version" });
  }
  if (typeof obj.t3_version !== "string" || !RUNTIME_VERSION_RE.test(obj.t3_version.trim())) {
    issues.push({ code: "t3_version" });
  }
  if (
    !Array.isArray(obj.features) ||
    !obj.features.every((f): f is RuntimeFeature => typeof f === "string")
  ) {
    issues.push({ code: "features" });
  }
  if (
    obj.runtime_agent_version !== undefined &&
    (typeof obj.runtime_agent_version !== "string" ||
      (obj.runtime_agent_version.trim() !== "" &&
        !RUNTIME_VERSION_RE.test(obj.runtime_agent_version.trim())))
  ) {
    issues.push({ code: "runtime_agent_version" });
  }
  if (
    obj.min_client_version !== undefined &&
    (typeof obj.min_client_version !== "string" ||
      (obj.min_client_version.trim() !== "" &&
        !RUNTIME_VERSION_RE.test(obj.min_client_version.trim())))
  ) {
    issues.push({ code: "min_client_version" });
  }
  if (obj.variant !== undefined && typeof obj.variant !== "string") {
    issues.push({ code: "variant" });
  }
  if (
    obj.cli_order !== undefined &&
    (!Array.isArray(obj.cli_order) ||
      !obj.cli_order.every(
        (item): item is string => typeof item === "string" && item.trim() !== "",
      ))
  ) {
    issues.push({ code: "cli_order" });
  }
  if (obj.clis !== undefined) {
    if (
      !obj.clis ||
      typeof obj.clis !== "object" ||
      Array.isArray(obj.clis) ||
      !Object.values(obj.clis).every((v) => typeof v === "string")
    ) {
      issues.push({ code: "clis" });
    }
  }
  if (
    obj.settings_defaults_digest !== undefined &&
    typeof obj.settings_defaults_digest !== "string"
  ) {
    issues.push({ code: "settings_defaults_digest" });
  }
  if (
    obj.t3_v2_migrations !== undefined &&
    (!Array.isArray(obj.t3_v2_migrations) ||
      !obj.t3_v2_migrations.every(
        (n): n is number => typeof n === "number" && Number.isInteger(n) && n > 0,
      ))
  ) {
    issues.push({ code: "t3_v2_migrations" });
  }
  if (obj.controlled_access_v2 !== undefined && typeof obj.controlled_access_v2 !== "boolean") {
    issues.push({ code: "controlled_access_v2" });
  }

  if (issues.length > 0) return { ok: false, issues };

  const manifest: RuntimeManifest = {
    schema: 1,
    version: (obj.version as string).trim(),
    t3_version: (obj.t3_version as string).trim(),
    features: obj.features as RuntimeFeature[],
  };
  if (typeof obj.runtime_agent_version === "string" && obj.runtime_agent_version.trim() !== "") {
    manifest.runtime_agent_version = obj.runtime_agent_version.trim();
  }
  if (typeof obj.min_client_version === "string") {
    manifest.min_client_version = obj.min_client_version.trim();
  }
  if (typeof obj.variant === "string" && obj.variant.trim() !== "") {
    manifest.variant = obj.variant.trim();
  }
  if (Array.isArray(obj.cli_order)) {
    manifest.cli_order = obj.cli_order as string[];
  }
  if (obj.clis !== undefined) {
    manifest.clis = obj.clis as Record<string, string>;
  }
  if (
    typeof obj.settings_defaults_digest === "string" &&
    obj.settings_defaults_digest.trim() !== ""
  ) {
    manifest.settings_defaults_digest = obj.settings_defaults_digest.trim();
  }
  if (Array.isArray(obj.t3_v2_migrations)) {
    manifest.t3_v2_migrations = obj.t3_v2_migrations as number[];
  }
  if (typeof obj.controlled_access_v2 === "boolean") {
    manifest.controlled_access_v2 = obj.controlled_access_v2;
  }
  return { ok: true, value: manifest };
}
