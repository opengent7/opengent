import { describe, expect, it } from "vite-plus/test";

import { ratio, usageOf } from "~/features/config/quota";

describe("quota", () => {
  const u = {
    instances: 3,
    running_instances: 1,
    cpu_millis: 2500,
    memory_bytes: 6 * 1024 ** 3,
    disk_bytes: 40 * 1024 ** 3,
  };
  it("converts usage to quota units", () => {
    expect(usageOf(u, "cpu_cores")).toBe(2.5);
    expect(usageOf(u, "memory_gib")).toBe(6);
    expect(usageOf(u, "storage_gib")).toBe(40);
  });
  it("computes the ratio", () => {
    expect(ratio(3, undefined)).toBeNull();
    expect(ratio(3, 4)).toBe(0.75);
    expect(ratio(5, 4)).toBe(1);
    expect(ratio(0, 0)).toBe(0);
  });
});
