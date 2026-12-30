import { describe, expect, it } from "vite-plus/test";

import type { CustomImageBuild, Vulnerability } from "~/features/custom-images/api";
import { revisionTargets } from "~/features/custom-images/publish";
import {
  BLOCK_THRESHOLDS,
  clampToFloor,
  dbAgeDays,
  filterFindings,
  findingBlocks,
  parseScanSummary,
  rescanAllowed,
  sortFindings,
  sortedFindings,
  thresholdAllowed,
  waiveState,
} from "~/features/custom-images/scan";

const vuln = (over: Partial<Vulnerability>): Vulnerability => ({
  id: "CVE-2024-0001",
  pkg: "openssl",
  installed: "3.0.0",
  fixed: "3.0.1",
  severity: "HIGH",
  status: "fixed",
  layer: "added",
  target: "debian",
  type: "debian",
  title: "a bug",
  ...over,
});

describe("thresholdAllowed", () => {
  it.each([
    ["CRITICAL", ["LOW", "MEDIUM", "HIGH", "CRITICAL"]],
    ["HIGH", ["LOW", "MEDIUM", "HIGH"]],
    ["LOW", ["LOW"]],
    ["NONE", ["LOW", "MEDIUM", "HIGH", "CRITICAL", "NONE"]],
  ] as const)("floor %s", (floor, allowed) => {
    expect(BLOCK_THRESHOLDS.filter((t) => thresholdAllowed(t, floor))).toEqual(allowed);
  });
});

describe("clampToFloor", () => {
  const policy = {
    require_project_approval: false,
    scan_block_severity: "NONE",
    scan_block_unfixed: false,
    allow_scan_waiver: true,
  } as const;

  it("tightens every looser item to the floor", () => {
    expect(
      clampToFloor(policy, { block_severity: "HIGH", block_unfixed: true, allow_waiver: false }),
    ).toEqual({
      require_project_approval: false,
      scan_block_severity: "HIGH",
      scan_block_unfixed: true,
      allow_scan_waiver: false,
    });
  });

  it("keeps a policy that is already stricter", () => {
    const strict = { ...policy, scan_block_severity: "LOW", scan_block_unfixed: true } as const;
    expect(
      clampToFloor(strict, {
        block_severity: "CRITICAL",
        block_unfixed: false,
        allow_waiver: true,
      }),
    ).toEqual(strict);
  });
});

describe("waiveState", () => {
  const blocked = {
    status: "rejected",
    scan_status: "blocked",
    error_code: "IMAGE_SCAN_BLOCKED",
  } as const;
  const failed = {
    status: "rejected",
    scan_status: "failed",
    error_code: "IMAGE_SCAN_FAILED",
  } as const;
  const passed = { status: "succeeded", scan_status: "passed", error_code: "" } as const;
  const waived = { status: "succeeded", scan_status: "waived", error_code: "" } as const;
  const allow = { block_severity: "CRITICAL", block_unfixed: false, allow_waiver: true } as const;
  const deny = { ...allow, allow_waiver: false } as const;

  it.each([
    ["blocked, tenant admin, allowed", blocked, true, allow, allow, "available"],
    ["scan failed", failed, true, allow, allow, "scan_failed"],
    ["passed", passed, true, allow, allow, "not_blocked"],
    ["already waived", waived, true, allow, allow, "not_blocked"],
    ["project admin", blocked, false, allow, allow, "not_admin"],
    ["platform floor forbids", blocked, true, deny, deny, "disabled"],
    ["tenant policy forbids", blocked, true, deny, allow, "disabled"],
  ] as const)("%s", (_name, build, isTenantAdmin, effective, platformFloor, want) => {
    expect(waiveState(build, { isTenantAdmin, effective, platformFloor }).kind).toBe(want);
  });

  it("names who forbids the waiver", () => {
    expect(
      waiveState(blocked, { isTenantAdmin: true, effective: deny, platformFloor: deny }),
    ).toEqual({ kind: "disabled", by: "platform" });
    expect(
      waiveState(blocked, { isTenantAdmin: true, effective: deny, platformFloor: allow }),
    ).toEqual({ kind: "disabled", by: "tenant" });
  });
});

describe("rescanAllowed", () => {
  it.each([
    ["succeeded", "passed", "img", true],
    ["built", "pending", "img", true],
    ["rejected", "blocked", "img", true],
    ["rejected", "failed", "img", true],
    ["rejected", "pending", "img", false],
    ["succeeded", "passed", "", false],
    ["pruned", "passed", "img", false],
    ["scanning", "pending", "", false],
  ] as const)("%s / %s", (status, scan_status, image_ref, want) => {
    expect(rescanAllowed({ status, scan_status, image_ref })).toBe(want);
  });
});

describe("findings", () => {
  const items = [
    vuln({ id: "CVE-1", pkg: "zlib", severity: "LOW", layer: "base" }),
    vuln({ id: "CVE-2", pkg: "lodash", severity: "CRITICAL", fixed: "" }),
    vuln({ id: "GHSA-3", pkg: "axios", severity: "CRITICAL", layer: "base" }),
    vuln({ id: "CVE-4", pkg: "lodash", severity: "CRITICAL", title: "Prototype pollution" }),
  ];

  it("sorts by severity with added layers first, or by package / ID", () => {
    expect(sortFindings(items, "severity").map((v) => v.id)).toEqual([
      "CVE-2",
      "CVE-4",
      "GHSA-3",
      "CVE-1",
    ]);
    expect(sortFindings(items, "package").map((v) => v.id)).toEqual([
      "GHSA-3",
      "CVE-2",
      "CVE-4",
      "CVE-1",
    ]);
    expect(sortFindings(items, "id").map((v) => v.id)).toEqual([
      "CVE-1",
      "CVE-2",
      "CVE-4",
      "GHSA-3",
    ]);
  });

  it("filters by severity, layer, fix and text", () => {
    expect(filterFindings(items, { severity: "CRITICAL" }).map((v) => v.id)).toEqual([
      "CVE-2",
      "GHSA-3",
      "CVE-4",
    ]);
    expect(filterFindings(items, { layer: "base" }).map((v) => v.id)).toEqual(["CVE-1", "GHSA-3"]);
    expect(filterFindings(items, { fixable: true }).map((v) => v.id)).not.toContain("CVE-2");
    expect(filterFindings(items, { q: "prototype" }).map((v) => v.id)).toEqual(["CVE-4"]);
    expect(filterFindings(items, { q: "LODASH", layer: "added" })).toHaveLength(2);
  });

  it("marks only added-layer findings at the threshold as blocking", () => {
    const p = { block_severity: "HIGH", block_unfixed: false, allow_waiver: true } as const;
    const unfixed = vuln({ severity: "CRITICAL", fixed: "" });
    expect(findingBlocks(vuln({ severity: "CRITICAL" }), p)).toBe(true);
    expect(findingBlocks(vuln({ severity: "MEDIUM" }), p)).toBe(false);
    expect(findingBlocks(vuln({ severity: "CRITICAL", layer: "base" }), p)).toBe(false);
    expect(findingBlocks(unfixed, p)).toBe(false);
    expect(findingBlocks(unfixed, { ...p, block_unfixed: true })).toBe(true);
    expect(findingBlocks(vuln({ severity: "UNKNOWN" }), { ...p, block_severity: "LOW" })).toBe(
      false,
    );
    expect(findingBlocks(vuln({ severity: "CRITICAL" }), { ...p, block_severity: "NONE" })).toBe(
      false,
    );
  });
});

describe("parseScanSummary", () => {
  it("tolerates missing fields", () => {
    expect(parseScanSummary({})).toMatchObject({
      added: { CRITICAL: 0, HIGH: 0, MEDIUM: 0, LOW: 0, UNKNOWN: 0 },
      blocking: 0,
      dbStale: false,
      policy: undefined,
    });
  });

  it("reads counts, policy and database freshness", () => {
    const s = parseScanSummary({
      added: { CRITICAL: 1 },
      base: { HIGH: 3, MEDIUM: "x" },
      blocking: 1,
      policy: { block_severity: "CRITICAL", block_unfixed: false, allow_waiver: false },
      db_stale: true,
      java_db: false,
      error: "",
    });
    expect(s.added.CRITICAL).toBe(1);
    expect(s.base).toMatchObject({ HIGH: 3, MEDIUM: 0 });
    expect(s.policy?.allow_waiver).toBe(false);
    expect(s).toMatchObject({ dbStale: true, javaDB: false, error: undefined });
  });

  it("computes the database age in days", () => {
    expect(dbAgeDays(new Date("2026-10-01T00:00:00Z"), new Date("2026-10-09T12:00:00Z"))).toBe(8);
    expect(dbAgeDays(new Date("2026-10-10T00:00:00Z"), new Date("2026-10-09T12:00:00Z"))).toBe(0);
  });
});

describe("revisionTargets", () => {
  const b = (over: Partial<CustomImageBuild>): CustomImageBuild => ({
    id: "cib",
    custom_image_id: "cim",
    revision: 1,
    runtime_version_id: "rtv_1",
    base_image_ref: "",
    platform: "linux/amd64",
    trigger: "manual",
    status: "succeeded",
    error_code: "",
    error: "",
    image_ref: "",
    added_bytes: 0,
    scan_status: "passed",
    scan_summary: {},
    verification_status: "skipped",
    stripped_files: [],
    log_bytes: 0,
    log_truncated: false,
    created_at: "",
    updated_at: "",
    ...over,
  });
  const runtimes = [
    { id: "rtv_1", version: "rt-1.9.0", is_default: false },
    { id: "rtv_2", version: "rt-1.10.0", is_default: true },
    { id: "rtv_3", version: "rt-1.10.1", is_default: false },
  ];

  it("groups the newest builds per Runtime version and architecture, default first", () => {
    const targets = revisionTargets(
      [
        b({ id: "b5", runtime_version_id: "rtv_2", status: "building", scan_status: "pending" }),
        b({ id: "b4", runtime_version_id: "rtv_2" }),
        b({ id: "b3", runtime_version_id: "rtv_1", platform: "linux/arm64", status: "failed" }),
        b({ id: "b2", runtime_version_id: "rtv_1" }),
        b({ id: "b1", runtime_version_id: "rtv_9" }),
        b({ id: "b0", revision: 2, runtime_version_id: "rtv_3" }),
      ],
      1,
      runtimes,
    );
    expect(
      targets.map((x) => [x.runtime, x.platform, x.latest?.id, x.succeeded?.id, x.isDefault]),
    ).toEqual([
      ["rt-1.10.0", "linux/amd64", "b5", "b4", true],
      ["rt-1.10.1", undefined, undefined, undefined, false],
      ["rt-1.9.0", "linux/amd64", "b2", "b2", false],
      ["rt-1.9.0", "linux/arm64", "b3", undefined, false],
    ]);
  });
});

it("reuses sorted report indexes across filters and sort switches", () => {
  const items = Array.from({ length: 100000 }, (_, i) => vuln({ id: String(100000 - i) }));
  const sorted = sortedFindings(items, "id");
  expect(sortedFindings(items, "severity")).not.toBe(sorted);
  expect(sortedFindings(items, "id")).toBe(sorted);
  expect(filterFindings(sorted, { q: "99999" })).toEqual(
    sortFindings(filterFindings(items, { q: "99999" }), "id"),
  );
  expect(sortedFindings(items.slice(1), "id")).not.toBe(sorted);
});

describe("scan.ts sort & search boundary matrix", () => {
  const severityRank: Record<Vulnerability["severity"], number> = {
    CRITICAL: 4,
    HIGH: 3,
    MEDIUM: 2,
    LOW: 1,
    UNKNOWN: 0,
  };

  function naiveLocaleSort(
    items: readonly Vulnerability[],
    by: "severity" | "package" | "id",
  ): Vulnerability[] {
    const bySev = (a: Vulnerability, b: Vulnerability) =>
      (severityRank[b.severity] ?? 0) - (severityRank[a.severity] ?? 0);
    const byLayer = (a: Vulnerability, b: Vulnerability) =>
      a.layer === b.layer ? 0 : a.layer === "added" ? -1 : 1;
    const byPkg = (a: Vulnerability, b: Vulnerability) => a.pkg.localeCompare(b.pkg);
    const byId = (a: Vulnerability, b: Vulnerability) => a.id.localeCompare(b.id);
    const cmp = {
      severity: (a: Vulnerability, b: Vulnerability) =>
        bySev(a, b) || byLayer(a, b) || byPkg(a, b) || byId(a, b),
      package: (a: Vulnerability, b: Vulnerability) => byPkg(a, b) || bySev(a, b) || byId(a, b),
      id: (a: Vulnerability, b: Vulnerability) => byId(a, b) || byPkg(a, b),
    }[by];
    return items.toSorted(cmp);
  }

  function buildMatrixItems(n: number): Vulnerability[] {
    const sevs: Vulnerability["severity"][] = ["CRITICAL", "HIGH", "MEDIUM", "LOW", "UNKNOWN"];
    const prefixes = ["openssl", "OpenSSL", "@types/node", "zlib-ng", "lib_ssl", "axios"];
    return Array.from({ length: n }, (_, i) =>
      vuln({
        id:
          i % 3 === 0
            ? `GHSA-${String((i * 199) % 9999).padStart(4, "0")}`
            : `CVE-202${i % 6}-${String((i * 7919) % 99999).padStart(5, "0")}`,
        pkg: `${prefixes[i % prefixes.length]}-${i % 17}`,
        severity: sevs[i % sevs.length]!,
        layer: i % 2 === 0 ? "added" : "base",
        fixed: i % 4 === 0 ? "" : "1.2.3",
        title: `Issue #${i} in ${prefixes[i % prefixes.length]}`,
      }),
    );
  }

  it.each([0, 1, 5000, 10000])(
    "matches bare localeCompare sort parity and filter accuracy for N=%i CVEs",
    (n) => {
      const items = buildMatrixItems(n);
      for (const mode of ["severity", "package", "id"] as const) {
        const fast = sortFindings(items, mode);
        const expected = naiveLocaleSort(items, mode);
        expect(fast).toHaveLength(n);
        expect(fast.map((v) => `${v.id}|${v.pkg}|${v.severity}|${v.layer}`)).toEqual(
          expected.map((v) => `${v.id}|${v.pkg}|${v.severity}|${v.layer}`),
        );
      }

      const filtered = filterFindings(items, { q: "  @TYPES/NODE-2 ", fixable: true });
      const naiveFiltered = items.filter(
        (v) =>
          v.fixed !== "" &&
          (v.id.toLowerCase().includes("@types/node-2") ||
            v.pkg.toLowerCase().includes("@types/node-2") ||
            v.title.toLowerCase().includes("@types/node-2")),
      );
      expect(filtered).toEqual(naiveFiltered);
    },
  );

  it("handles WeakMap search cache for repeated queries, in-place mutated objects, and cloned objects", () => {
    const mutable = vuln({ id: "CVE-2025-0001", pkg: "AlphaPkg", title: "Original Title" });
    const clone = { ...mutable };
    const list = [mutable];

    expect(filterFindings(list, { q: "alphapkg" })).toEqual([mutable]);
    expect(filterFindings(list, { q: "original" })).toEqual([mutable]);
    expect(filterFindings(list, { q: "mutated" })).toEqual([]);

    mutable.pkg = "BetaPkg";
    mutable.title = "Mutated Advisory";
    mutable.id = "GHSA-9999";
    expect(filterFindings(list, { q: "alphapkg" })).toEqual([]);
    expect(filterFindings(list, { q: "betapkg" })).toEqual([mutable]);
    expect(filterFindings(list, { q: "mutated" })).toEqual([mutable]);
    expect(filterFindings(list, { q: "ghsa-9999" })).toEqual([mutable]);

    expect(filterFindings([clone], { q: "alphapkg" })).toEqual([clone]);
    expect(filterFindings([clone], { q: "betapkg" })).toEqual([]);
  });

  it("invalidates sortedFindings cache on in-place array mutations (push, splice, element replacement) and protects cached arrays from caller mutation", () => {
    const a = vuln({ id: "CVE-2025-0002", pkg: "b-pkg", severity: "MEDIUM", layer: "base" });
    const b = vuln({ id: "CVE-2025-0003", pkg: "c-pkg", severity: "LOW", layer: "base" });
    const items = [a, b];

    const first = sortedFindings(items, "id");
    expect(first.map((v) => v.id)).toEqual(["CVE-2025-0002", "CVE-2025-0003"]);
    expect(Object.isFrozen(first)).toBe(true);
    expect(() => (first as Vulnerability[]).push(a)).toThrow(TypeError);

    const pushed = vuln({
      id: "CVE-2025-0001",
      pkg: "a-pkg",
      severity: "CRITICAL",
      layer: "added",
    });
    items.push(pushed);
    const afterPush = sortedFindings(items, "id");
    expect(afterPush).not.toBe(first);
    expect(afterPush.map((v) => v.id)).toEqual(["CVE-2025-0001", "CVE-2025-0002", "CVE-2025-0003"]);

    items.splice(1, 1);
    const afterSplice = sortedFindings(items, "id");
    expect(afterSplice).not.toBe(afterPush);
    expect(afterSplice.map((v) => v.id)).toEqual(["CVE-2025-0001", "CVE-2025-0002"]);

    const replacement = vuln({
      id: "CVE-2025-0000",
      pkg: "0-pkg",
      severity: "HIGH",
      layer: "added",
    });
    items[0] = replacement;
    const afterReplace = sortedFindings(items, "id");
    expect(afterReplace).not.toBe(afterSplice);
    expect(afterReplace.map((v) => v.id)).toEqual(["CVE-2025-0000", "CVE-2025-0001"]);
  });

  it.each([
    [
      "severity",
      "severity" as const,
      { id: "CVE-1", pkg: "mid-pkg", severity: "HIGH" as const, layer: "base" as const },
      { id: "CVE-2", pkg: "zzz-pkg", severity: "LOW" as const, layer: "base" as const },
      (v: Vulnerability) => {
        v.severity = "CRITICAL";
      },
      ["CVE-2", "CVE-1"],
    ],
    [
      "layer",
      "severity" as const,
      { id: "CVE-1", pkg: "aaa-pkg", severity: "HIGH" as const, layer: "base" as const },
      { id: "CVE-2", pkg: "zzz-pkg", severity: "HIGH" as const, layer: "base" as const },
      (v: Vulnerability) => {
        v.layer = "added";
      },
      ["CVE-2", "CVE-1"],
    ],
    [
      "pkg",
      "package" as const,
      { id: "CVE-1", pkg: "mid-pkg", severity: "HIGH" as const, layer: "base" as const },
      { id: "CVE-2", pkg: "zzz-pkg", severity: "LOW" as const, layer: "base" as const },
      (v: Vulnerability) => {
        v.pkg = "aaa-pkg";
      },
      ["CVE-2", "CVE-1"],
    ],
    [
      "id",
      "id" as const,
      { id: "CVE-1", pkg: "mid-pkg", severity: "HIGH" as const, layer: "base" as const },
      { id: "CVE-2", pkg: "zzz-pkg", severity: "LOW" as const, layer: "base" as const },
      (v: Vulnerability) => {
        v.id = "CVE-0";
      },
      ["CVE-0", "CVE-1"],
    ],
  ])(
    "invalidates sortedFindings cache when an item's %s is mutated in place",
    (_field, sortBy, firstOver, secondOver, mutate, expectedIds) => {
      const first = vuln(firstOver);
      const second = vuln(secondOver);
      const items = [first, second];

      const before = sortedFindings(items, sortBy);
      expect(before.map((v) => v.id)).toEqual(["CVE-1", "CVE-2"]);

      mutate(second);
      const after = sortedFindings(items, sortBy);
      expect(after).not.toBe(before);
      expect(after.map((v) => v.id)).toEqual(expectedIds);
    },
  );
});
