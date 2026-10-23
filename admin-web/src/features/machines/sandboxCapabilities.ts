import type { components } from "@opengent/sdk";

import { formatBytes, formatNumber } from "~/lib/format";

type Limits = components["schemas"]["SandboxResourceLimits"];

/** 是否声明了任何单实例资源上限（0 为不限，M7-1）。 */
export function hasLimits(l: Limits): boolean {
  return l.max_cpu_millis > 0 || l.max_memory_bytes > 0 || l.max_disk_bytes > 0;
}

/** 把资源上限格式化为 "4 vCPU · 8 GiB · 10 GiB"（只列出有上限的项；磁盘与内存按当前语言格式化）。 */
export function formatLimits(l: Limits): string {
  const parts: string[] = [];
  if (l.max_cpu_millis > 0) parts.push(`${formatNumber(l.max_cpu_millis / 1000)} vCPU`);
  if (l.max_memory_bytes > 0) parts.push(formatBytes(l.max_memory_bytes));
  if (l.max_disk_bytes > 0) parts.push(formatBytes(l.max_disk_bytes));
  return parts.join(" · ");
}
