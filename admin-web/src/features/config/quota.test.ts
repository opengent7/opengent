import { describe, expect, it } from "vite-plus/test";

import { PROJECT_QUOTA_KEYS, QUOTA_KEYS, ratio, usageOf } from "~/features/config/quota";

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
    // 项目自用镜像数：成员用量中省略，按 0 计。
    expect(usageOf(u, "custom_images")).toBe(0);
    expect(usageOf({ ...u, custom_images: 2 }, "custom_images")).toBe(2);
  });
  it("only project quotas edit custom_images", () => {
    expect(QUOTA_KEYS).not.toContain("custom_images");
    expect(PROJECT_QUOTA_KEYS).toEqual([...QUOTA_KEYS, "custom_images"]);
  });
  it("computes the ratio", () => {
    expect(ratio(3, undefined)).toBeNull();
    expect(ratio(3, 4)).toBe(0.75);
    expect(ratio(5, 4)).toBe(1);
    expect(ratio(0, 0)).toBe(0);
  });
});
