import { describe, expect, it } from "vite-plus/test";

import { classifyTarget, looksPrivate, parsePorts } from "~/features/config/egress";

describe("egress helpers", () => {
  it.each([
    ["registry.npmjs.org", "domain"],
    ["*.githubusercontent.com", "domain"],
    ["10.0.0.0/8", "cidr"],
    ["203.0.113.7", "cidr"],
    ["300.1.1.1", null],
    ["2001:db8::/32", "cidr"],
    ["not a host", null],
    ["*.", null],
  ])("%s", (v, want) => {
    expect(classifyTarget(v)).toBe(want);
  });

  it("flags private ranges", () => {
    expect(looksPrivate("10.1.0.0/16")).toBe(true);
    expect(looksPrivate("172.20.0.1")).toBe(true);
    expect(looksPrivate("172.32.0.1")).toBe(false);
    expect(looksPrivate("203.0.113.0/24")).toBe(false);
  });

  it("parses ports", () => {
    expect(parsePorts("")).toEqual([]);
    expect(parsePorts("443, 8443")).toEqual([443, 8443]);
    expect(parsePorts("0")).toBeNull();
    expect(parsePorts("http")).toBeNull();
  });
});
