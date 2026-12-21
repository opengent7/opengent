import type { components } from "@opengent/sdk";

import { formatBytes, formatNumber } from "~/lib/format";

export function formatResources(r: components["schemas"]["InstanceResources"]): string {
  return `${formatNumber(r.cpu_millis / 1000)} vCPU / ${formatBytes(r.memory_bytes)} / ${formatBytes(r.disk_bytes)}`;
}
