import type { components } from "@opengent/sdk";

import { POOL_TENANT } from "~/features/machines/api";

type Target = components["schemas"]["Target"];
type SandboxLevel = Target["min_sandbox_level"];

export const POOL_SANDBOX_LEVELS: SandboxLevel[] = ["gvisor", "kata"];

export function poolSandboxLevel(level: SandboxLevel): SandboxLevel {
  return level === "kata" ? "kata" : "gvisor";
}

export function isReadOnlyPool(target: Pick<Target, "pool">, tenant: string): boolean {
  return target.pool && tenant !== POOL_TENANT;
}

export const isPoolTenant = (tenant: string) => tenant === POOL_TENANT;
