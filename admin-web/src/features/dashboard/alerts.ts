import type { components } from "@opengent/sdk";

type Node = components["schemas"]["Node"] & { target: { id: string; name: string } };
type InstanceCounts = components["schemas"]["InstanceStats"]["by_state"];

export type Alert =
  | { kind: "nodeOffline"; target: string; node: string }
  | { kind: "capacity"; target: string; percent: number }
  | { kind: "failedInstances"; count: number }
  | { kind: "pendingDeletion"; count: number }
  | { kind: "pendingEgress"; count: number };

/** 容量告警阈值（需求文档 §10.2.1：目标容量 > 85%）。 */
export const CAPACITY_ALERT = 0.85;

/** 每台机器的已分配 / 容量（CPU 与内存取较高者）。 */
export function targetUtilization(
  nodes: Node[],
): { target: { id: string; name: string }; cpu: number; memory: number }[] {
  const by = new Map<
    string,
    { target: { id: string; name: string }; used: [number, number]; cap: [number, number] }
  >();
  for (const n of nodes) {
    const e = by.get(n.target.id) ?? { target: n.target, used: [0, 0], cap: [0, 0] };
    e.used[0] += n.used.cpu_millis;
    e.used[1] += n.used.memory_bytes;
    e.cap[0] += n.capacity.cpu_millis;
    e.cap[1] += n.capacity.memory_bytes;
    by.set(n.target.id, e);
  }
  return [...by.values()].map((e) => ({
    target: e.target,
    cpu: e.cap[0] ? e.used[0] / e.cap[0] : 0,
    memory: e.cap[1] ? e.used[1] / e.cap[1] : 0,
  }));
}

/** 概览告警：节点离线、容量 > 85%、失败或不可用的实例、待删除实例、待审批的出站申请。 */
export function dashboardAlerts(
  nodes: Node[],
  instancesByState: InstanceCounts,
  pendingEgress: number,
): Alert[] {
  const out: Alert[] = [];
  for (const n of nodes) {
    if (n.status === "not_ready")
      out.push({ kind: "nodeOffline", target: n.target.name, node: n.hostname || n.id });
  }
  for (const u of targetUtilization(nodes)) {
    const p = Math.max(u.cpu, u.memory);
    if (p > CAPACITY_ALERT)
      out.push({ kind: "capacity", target: u.target.name, percent: Math.round(p * 100) });
  }
  const count = (state: string) => instancesByState[state] ?? 0;
  const failed = count("failed") + count("unavailable");
  if (failed > 0) out.push({ kind: "failedInstances", count: failed });
  const deleting = count("delete_pending");
  if (deleting > 0) out.push({ kind: "pendingDeletion", count: deleting });
  if (pendingEgress > 0) out.push({ kind: "pendingEgress", count: pendingEgress });
  return out;
}
