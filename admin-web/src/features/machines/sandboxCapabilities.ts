import type { components } from "@opengent/sdk";

import { isApiError } from "~/api/errors";
import { formatBytes, formatNumber } from "~/lib/format";

type Limits = components["schemas"]["SandboxResourceLimits"];
type SandboxCapabilities = components["schemas"]["SandboxCapabilities"];
type SandboxCheck = components["schemas"]["SandboxCheck"];
type SandboxConfigurationSchema = components["schemas"]["SandboxConfigurationSchema"];
type SandboxDriver = components["schemas"]["SandboxDriver"];

export type SandboxRevision = Pick<
  components["schemas"]["UpdateTargetRequest"],
  "expected_driver" | "if_configuration_revision"
>;

export const STRICT_CHECK_REASONS = [
  "daytona_network_tier_unknown",
  "daytona_registry_permission",
  "vercel_plan_unknown",
] as const;

export function strictCheckReason(
  error: string | undefined,
): (typeof STRICT_CHECK_REASONS)[number] | null {
  if (!error) return null;
  return STRICT_CHECK_REASONS.find((r) => error.startsWith(`${r}:`)) ?? null;
}

export function extractSandboxCheckError(err: unknown): SandboxCheck | null {
  if (!isApiError(err, "INVALID_ARGUMENT")) return null;
  const details = err.details as { field?: string; check?: SandboxCheck } | undefined;
  if (!details?.check) return null;
  return details.field === "sandbox_credential" || details.field === "api_key"
    ? details.check
    : null;
}

export function sameConfigurationSchema(
  a: SandboxConfigurationSchema | undefined,
  b: SandboxConfigurationSchema | undefined,
): boolean {
  if (a === b) return true;
  if (!a || !b) return false;
  if (
    a.uses_traffic_url !== b.uses_traffic_url ||
    a.allows_cluster_egress !== b.allows_cluster_egress ||
    a.private_http_allowed !== b.private_http_allowed ||
    a.saas_requires_https !== b.saas_requires_https ||
    a.supports_templates !== b.supports_templates ||
    a.supports_session_cap !== b.supports_session_cap ||
    a.supports_snapshot_settings !== b.supports_snapshot_settings ||
    a.supports_resource_shape !== b.supports_resource_shape ||
    a.requires_public_entry !== b.requires_public_entry
  ) {
    return false;
  }
  const aSpecs = a.option_specs;
  const bSpecs = b.option_specs;
  if (aSpecs === bSpecs) return true;
  if (!Array.isArray(aSpecs) || !Array.isArray(bSpecs) || aSpecs.length !== bSpecs.length) {
    return false;
  }
  for (let i = 0; i < aSpecs.length; i += 1) {
    const x = aSpecs[i];
    const y = bSpecs[i];
    if (x === y) continue;
    if (
      !x ||
      !y ||
      x.key !== y.key ||
      x.label !== y.label ||
      x.storage !== y.storage ||
      x.required !== y.required ||
      x.addressing !== y.addressing ||
      x.max_length !== y.max_length ||
      x.format !== y.format
    ) {
      return false;
    }
  }
  return true;
}

export function isStaleSandboxRevision(error: unknown) {
  return (
    isApiError(error, "CONFLICT") && error.details?.reason === "configuration_revision_mismatch"
  );
}

export function sandboxRevision(
  config: components["schemas"]["SandboxTargetConfig"],
): SandboxRevision {
  return config.configuration_revision === undefined
    ? {}
    : { expected_driver: config.driver, if_configuration_revision: config.configuration_revision };
}

export const SANDBOX_CAPABILITY_FLAGS = [
  "ephemeral",
  "fork",
  "warm_pool",
  "egress_profiles",
  "exec",
  "port_preview",
  "user_isolation",
] as const;

export type SandboxCapabilityFlag = (typeof SANDBOX_CAPABILITY_FLAGS)[number];

export function hasLimits(l: Limits): boolean {
  return l.max_cpu_millis > 0 || l.max_memory_bytes > 0 || l.max_disk_bytes > 0;
}

export function formatLimits(l: Limits): string {
  const parts: string[] = [];
  if (l.max_cpu_millis > 0) parts.push(`${formatNumber(l.max_cpu_millis / 1000)} vCPU`);
  if (l.max_memory_bytes > 0) parts.push(formatBytes(l.max_memory_bytes));
  if (l.max_disk_bytes > 0) parts.push(formatBytes(l.max_disk_bytes));
  return parts.join(" / ");
}

export function enabledSandboxCapabilities(
  capabilities: Partial<SandboxCapabilities> | undefined,
): SandboxCapabilityFlag[] {
  if (!capabilities) return [];
  return SANDBOX_CAPABILITY_FLAGS.filter((key) => capabilities[key] === true);
}

export function sandboxDriverDisplayName(
  driver: string,
  drivers?: readonly Pick<SandboxDriver, "driver" | "display_name">[],
  fallback?: (driver: string) => string | undefined,
): string {
  const matched = drivers?.find((d) => d.driver === driver);
  if (matched?.display_name?.trim()) return matched.display_name.trim();
  const localized = fallback?.(driver);
  if (localized) return localized;
  return driver;
}

export function driverFitsResources(
  limits: Limits,
  resources: { cpu_millis: number; memory_bytes: number; disk_bytes: number },
): boolean {
  if (limits.max_cpu_millis > 0 && resources.cpu_millis > limits.max_cpu_millis) return false;
  if (limits.max_memory_bytes > 0 && resources.memory_bytes > limits.max_memory_bytes) return false;
  if (limits.max_disk_bytes > 0 && resources.disk_bytes > limits.max_disk_bytes) return false;
  return true;
}
