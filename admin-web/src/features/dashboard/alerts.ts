import type { components } from "@opengent/sdk";

type Node = components["schemas"]["Node"] & { target: { id: string; name: string } };
type InstanceCounts = components["schemas"]["InstanceStats"]["by_state"];

export type Alert =
  | { kind: "nodeOffline"; target: string; node: string }
  | { kind: "capacity"; target: string; percent: number }
  | { kind: "failedInstances"; count: number }
  | { kind: "pendingDeletion"; count: number }
  | { kind: "pendingEgress"; count: number };

export const CAPACITY_ALERT = 0.85;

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
