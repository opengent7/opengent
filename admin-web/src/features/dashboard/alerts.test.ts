import { describe, expect, it } from "vite-plus/test";

import { dashboardAlerts, targetUtilization } from "~/features/dashboard/alerts";

const GiB = 1024 ** 3;
const node = (id: string, target: string, over: Record<string, unknown> = {}) =>
  ({
    id,
    hostname: id,
    status: "ready",
    target: { id: target, name: target },
    capacity: { cpu_millis: 8000, memory_bytes: 16 * GiB, disk_bytes: 0 },
    used: { cpu_millis: 2000, memory_bytes: 4 * GiB, disk_bytes: 0 },
    ...over,
  }) as never;

describe("dashboard alerts", () => {
  it("aggregates utilization per target", () => {
    const u = targetUtilization([
      node("a", "t1"),
      node("b", "t1", { used: { cpu_millis: 8000, memory_bytes: 0, disk_bytes: 0 } }),
    ]);
    expect(u).toEqual([{ target: { id: "t1", name: "t1" }, cpu: 10000 / 16000, memory: 4 / 32 }]);
  });

  it("reports offline nodes, busy targets and instance problems", () => {
    const nodes = [
      node("a", "t1", { status: "not_ready" }),
      node("b", "t2", { used: { cpu_millis: 7200, memory_bytes: 4 * GiB, disk_bytes: 0 } }),
    ];
    const instances = [
      { state: "failed" },
      { state: "delete_pending" },
      { state: "running" },
    ] as never[];
    expect(dashboardAlerts(nodes, instances, 2)).toEqual([
      { kind: "nodeOffline", target: "t1", node: "a" },
      { kind: "capacity", target: "t2", percent: 90 },
      { kind: "failedInstances", count: 1 },
      { kind: "pendingDeletion", count: 1 },
      { kind: "pendingEgress", count: 2 },
    ]);
  });
});
