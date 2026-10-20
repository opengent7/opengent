import type { components } from "@opengent/sdk";

import { POOL_TENANT } from "~/features/machines/api";

type Target = components["schemas"]["Target"];
type SandboxLevel = Target["min_sandbox_level"];

/** 资源池机器可选的最低沙箱等级（至少 gVisor）。 */
export const POOL_SANDBOX_LEVELS: SandboxLevel[] = ["gvisor", "kata"];

/**
 * 资源池机器上实例的实际沙箱等级：max(规格等级, gvisor)，Kata 保持 Kata（需求文档 §6.8.7，D-072）。
 * 只用于展示，实际等级由调度器决定。
 */
export function poolSandboxLevel(level: SandboxLevel): SandboxLevel {
  return level === "kata" ? "kata" : "gvisor";
}

/**
 * 是否以只读方式展示资源池机器：服务端对资源池租户名下的机器一律返回 pool=true，包括超级管理员以 platform-pool
 * 为租户头管理它们的时候（只是那时不脱敏）。只有在其他租户的视图里它才是只读的。
 */
export function isReadOnlyPool(target: Pick<Target, "pool">, tenant: string): boolean {
  return target.pool && tenant !== POOL_TENANT;
}

/** 当前租户是否就是资源池租户（超级管理员在平台区管理资源池机器）。 */
export const isPoolTenant = (tenant: string) => tenant === POOL_TENANT;
