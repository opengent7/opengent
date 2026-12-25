import type { components } from "@opengent/sdk";

import { isApiError } from "~/api/errors";
import { formatBytes, formatNumber } from "~/lib/format";

type Limits = components["schemas"]["SandboxResourceLimits"];
type SandboxCapabilities = components["schemas"]["SandboxCapabilities"];
type SandboxDriver = components["schemas"]["SandboxDriver"];

export type SandboxRevision = Pick<
  components["schemas"]["UpdateTargetRequest"],
  "expected_driver" | "if_configuration_revision"
>;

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
