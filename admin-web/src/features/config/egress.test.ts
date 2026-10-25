import { describe, expect, it } from "vite-plus/test";

import { classifyTarget, looksPrivate, parsePorts } from "~/features/config/egress";
import { localDateTimeToRFC3339, setCurrentTimeZone } from "~/lib/format";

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
    ["_dmarc.example.com", "domain"],
    ["example.xn--p1ai", "domain"],
    ["intranet", "domain"],
    ["Registry.NPMjs.org", "domain"],
    ["-bad.example.com", null],
    ["example.com.", null],
    ["a.*.example.com", null],
    [`${"a".repeat(63)}.com`, "domain"],
    [`${"a".repeat(64)}.com`, null],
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

describe("localDateTimeToRFC3339", () => {
  it("interprets the same wall time in the configured user or tenant time zone", () => {
    setCurrentTimeZone("America/New_York", "Asia/Shanghai");
    expect(localDateTimeToRFC3339("2026-10-15T09:30")).toBe("2026-10-15T13:30:00.000Z");

    setCurrentTimeZone(undefined, "Asia/Shanghai");
    expect(localDateTimeToRFC3339("2026-10-15T09:30")).toBe("2026-10-15T01:30:00.000Z");
  });

  it("omits malformed dates and wall times skipped by daylight saving", () => {
    expect(localDateTimeToRFC3339()).toBeUndefined();
    expect(localDateTimeToRFC3339("2026-02-30T09:30", "UTC")).toBeUndefined();
    expect(localDateTimeToRFC3339("2026-03-08T02:30", "America/New_York")).toBeUndefined();
  });
});
