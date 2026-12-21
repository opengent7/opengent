import type { components } from "@opengent/sdk";

import { formatBytes, formatNumber } from "~/lib/format";

type Limits = components["schemas"]["SandboxResourceLimits"];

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
