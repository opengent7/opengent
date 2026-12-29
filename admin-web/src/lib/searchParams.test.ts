import { describe, expect, it } from "vite-plus/test";

import {
  buildSearch,
  type CustomImageFilters,
  customImageSearch,
  deriveTemplateCatalogVisibility,
  newCustomImageSearch,
  patchTemplateCatalogFilters,
  TEMPLATE_CATALOG_FILTERS,
} from "~/features/custom-images/search";
import { instanceSearch } from "~/features/instances/search";
import { operationSearch } from "~/features/operations/search";
import {
  forceReasonSchema,
  signupRequestsSearch,
  verificationSettingsSchema,
} from "~/features/platform/verification";
import { usageSearch, validUsageRange } from "~/features/usage/search";
import {
  defineSearchSchema,
  isValidIsoDate,
  optionalSearchString,
  parseBoolean,
  parseEnum,
  parseIntInRange,
  parseIsoDate,
  parseLiteral,
  parseNumberEnum,
  parseOptionalString,
  parseRefinedString,
  parseString,
  parseStringArray,
  parseTrimmedString,
} from "~/lib/searchParams";

describe("zero-dep searchParams primitives boundary matrix", () => {
  it.each([
    ["valid string", "python-uv", "python-uv"],
    ["padded string", "  cim_1  ", "cim_1"],
    ["empty string", "", undefined],
    ["whitespace only", "   \t\n ", undefined],
    ["numeric param (?template=123)", 123, "123"],
    ["zero", 0, "0"],
    ["boolean true (?preset=true)", true, "true"],
    ["boolean false", false, "false"],
    ["duplicate array (?template=a&template=b)", ["a", "b"], undefined],
    ["null", null, undefined],
    ["undefined", undefined, undefined],
    ["plain object", { a: 1 }, undefined],
  ])("optionalSearchString & parseTrimmedString handle %s", (_label, input, expected) => {
    expect(optionalSearchString().parse(input)).toBe(expected);
    expect(parseTrimmedString(input)).toBe(expected);
  });

  it.each([
    ["normal string", "abc", "abc"],
    ["empty string preserved", "", ""],
    [
      "xss payload string stays raw string",
      "<script>alert(1)</script>",
      "<script>alert(1)</script>",
    ],
    ["number rejected", 123, undefined],
    ["boolean rejected", true, undefined],
    ["array rejected", ["a"], undefined],
    ["object rejected", {}, undefined],
    ["null rejected", null, undefined],
    ["undefined rejected", undefined, undefined],
  ])("parseOptionalString handles %s", (_label, input, expected) => {
    expect(parseOptionalString(input)).toBe(expected);
  });

  it.each([
    ["valid string", "hello", "fallback", "hello"],
    ["empty string", "", "fallback", ""],
    ["number falls back", 42, "fallback", "fallback"],
    ["undefined falls back", undefined, "", ""],
    ["null falls back", null, "fb", "fb"],
    ["array falls back", ["x"], "fb", "fb"],
  ])("parseString handles %s", (_label, input, fallback, expected) => {
    expect(parseString(input, fallback)).toBe(expected);
  });

  it("parseEnum handles valid values, invalid/garbage values, prototype keys, and defaults", () => {
    const TABS = ["alpha", "beta"] as const;
    expect(parseEnum(TABS, "alpha")).toBe("alpha");
    expect(parseEnum(TABS, "beta", "alpha")).toBe("beta");
    expect(parseEnum(TABS, "gamma")).toBeUndefined();
    expect(parseEnum(TABS, "gamma", "alpha")).toBe("alpha");
    expect(parseEnum(TABS, "__proto__", "alpha")).toBe("alpha");
    expect(parseEnum(TABS, "constructor")).toBeUndefined();
    expect(parseEnum(TABS, "")).toBeUndefined();
    expect(parseEnum(TABS, 123, "alpha")).toBe("alpha");
    expect(parseEnum(TABS, ["alpha"], "alpha")).toBe("alpha");
    expect(parseEnum(TABS, null)).toBeUndefined();
    expect(parseEnum(TABS, "<script>", "alpha")).toBe("alpha");
  });

  it("parseLiteral handles exact matches and fallbacks", () => {
    expect(parseLiteral("S256", "S256", "S256")).toBe("S256");
    expect(parseLiteral("S256", "plain", "S256")).toBe("S256");
    expect(parseLiteral("S256", undefined, "S256")).toBe("S256");
    expect(parseLiteral("S256", 256, "S256")).toBe("S256");
  });

  it.each([
    ["true", true, true],
    ["false", false, false],
    ["string true rejected", "true", undefined],
    ["string false rejected", "false", undefined],
    ["number 1 rejected", 1, undefined],
    ["null rejected", null, undefined],
    ["array rejected", [true], undefined],
    ["undefined rejected", undefined, undefined],
  ])("parseBoolean handles %s", (_label, input, expected) => {
    expect(parseBoolean(input)).toBe(expected);
  });

  it.each([
    ["single string coerced to array", "running", ["running"]],
    ["string array preserved", ["running", "stopped"], ["running", "stopped"]],
    ["empty array preserved", [], []],
    ["mixed array rejected", ["running", 123], undefined],
    ["number rejected", 123, undefined],
    ["boolean rejected", true, undefined],
    ["object rejected", { a: "b" }, undefined],
    ["null rejected", null, undefined],
    ["undefined rejected", undefined, undefined],
  ])("parseStringArray handles %s", (_label, input, expected) => {
    expect(parseStringArray(input)).toEqual(expected);
  });

  it.each([
    ["in-range number", 50, 1, 100, undefined, 50],
    ["lower bound", 1, 1, 100, undefined, 1],
    ["upper bound", 100, 1, 100, undefined, 100],
    ["in-range numeric string", " 42 ", 1, 100, undefined, 42],
    ["below min falls back", 0, 1, 100, 10, 10],
    ["above max falls back", 101, 1, 100, 10, 10],
    ["float rejected", 12.5, 1, 100, undefined, undefined],
    ["float string rejected", "12.5", 1, 100, 5, 5],
    ["empty string rejected", "", 0, 100, undefined, undefined],
    ["whitespace rejected", "   ", 0, 100, 7, 7],
    ["NaN rejected", Number.NaN, 0, 100, 7, 7],
    ["Infinity rejected", Number.POSITIVE_INFINITY, 0, 100, 7, 7],
    ["boolean rejected", true, 0, 100, undefined, undefined],
    ["array rejected", [7], 0, 100, 7, 7],
    ["garbage string rejected", "12px", 0, 100, undefined, undefined],
  ])("parseIntInRange handles %s", (_label, input, min, max, fallback, expected) => {
    if (fallback === undefined) {
      expect(parseIntInRange(input, min, max)).toBe(expected);
    } else {
      expect(parseIntInRange(input, min, max, fallback)).toBe(expected);
    }
  });

  it.each([
    ["exact 7", 7, 7],
    ["exact 30", 30, 30],
    ["string 30", "30", 30],
    ["padded string 30", " 30 ", 30],
    ["unsupported 14", 14, 7],
    ["empty string", "", 7],
    ["boolean true", true, 7],
    ["array", [30], 7],
    ["object", {}, 7],
    ["garbage", "<svg>", 7],
    ["null", null, 7],
    ["undefined", undefined, 7],
  ])("parseNumberEnum([7, 30]) handles %s", (_label, input, expected) => {
    expect(parseNumberEnum([7, 30] as const, input, 7)).toBe(expected);
  });

  it.each([
    ["valid normal date", "2026-10-19", true],
    ["leap year Feb 29 (2024)", "2024-02-29", true],
    ["century leap year Feb 29 (2000)", "2000-02-29", true],
    ["non-leap year Feb 29 (2026)", "2026-02-29", false],
    ["century non-leap year Feb 29 (1900)", "1900-02-29", false],
    ["April 31 invalid", "2026-04-31", false],
    ["month 0 invalid", "2026-00-10", false],
    ["month 13 invalid", "2026-13-01", false],
    ["day 0 invalid", "2026-01-00", false],
    ["missing zero padding", "2026-1-5", false],
    ["with timestamp rejected", "2026-10-19T00:00:00Z", false],
    ["XSS garbage rejected", "2026-01-01<script>", false],
    ["number rejected", 20261019, false],
    ["empty string rejected", "", false],
    ["null rejected", null, false],
  ])("isValidIsoDate & parseIsoDate handle %s", (_label, input, valid) => {
    expect(isValidIsoDate(input)).toBe(valid);
    expect(parseIsoDate(input)).toBe(valid ? input : undefined);
  });

  it("parseRefinedString validates predicate and rejects non-strings", () => {
    expect(parseRefinedString("UTC", (s) => s === "UTC")).toBe("UTC");
    expect(parseRefinedString("Mars/Olympus", (s) => s === "UTC")).toBeUndefined();
    expect(parseRefinedString(123, () => true)).toBeUndefined();
  });

  it("defineSearchSchema guards against non-object inputs gracefully", () => {
    const schema = defineSearchSchema((raw) => ({ q: parseOptionalString(raw.q) }));
    expect(schema.parse({ q: "ok" })).toEqual({ q: "ok" });
    expect(schema.parse(null as unknown as Record<string, unknown>)).toEqual({ q: undefined });
  });
});

describe("URL search param coercion & fallback boundary matrix", () => {
  it("parses malformed instanceSearch params without throwing", () => {
    expect(
      instanceSearch.parse({
        create: true,
        template: 123,
        project: ["p1", "p2"],
        q: true,
        state: "running",
      }),
    ).toEqual({
      create: true,
      template: "123",
      project: undefined,
      q: "true",
      state: ["running"],
      owner: undefined,
      target: undefined,
      target_id: undefined,
      cursor: undefined,
    });

    expect(
      instanceSearch.parse({
        create: "invalid",
        template: ["a", "b"],
        state: [1, 2],
      }),
    ).toMatchObject({
      create: undefined,
      template: undefined,
      state: undefined,
    });
  });

  it("parses usageSearch, operationSearch, buildSearch, and signupRequestsSearch across valid and malformed inputs", () => {
    expect(
      usageSearch.parse({
        view: "bogus",
        llm_group_by: 42,
        group_by: "member",
        tz: "Invalid/Zone",
        llm_retried: "yes",
        llm_status: "succeeded",
        llm_error_class: "nope",
      }),
    ).toEqual({
      view: "resources",
      llm_group_by: "member",
      group_by: "member",
      from: undefined,
      to: undefined,
      tz: undefined,
      project_id: undefined,
      cursor: undefined,
      llm_cursor: undefined,
      llm_view: "report",
      llm_granularity: undefined,
      llm_user: undefined,
      llm_model: undefined,
      llm_status: "succeeded",
      llm_provider: undefined,
      llm_route_group: undefined,
      llm_virtual_key: undefined,
      llm_error_class: undefined,
      llm_retried: undefined,
      req_cursor: undefined,
      bc_provider: undefined,
      bc_cursor: undefined,
    });

    expect(usageSearch.parse({ tz: "Asia/Shanghai", llm_retried: true })).toMatchObject({
      tz: "Asia/Shanghai",
      llm_retried: true,
    });

    expect(validUsageRange("2026-09-20", "2026-10-19")).toBe(true);
    expect(validUsageRange("2026-02-29", "2026-03-01")).toBe(false);
    expect(validUsageRange("2026-10-20", "2026-10-19")).toBe(false);
    expect(validUsageRange("2025-01-01", "2026-01-02")).toBe(false);

    expect(
      operationSearch.parse({ status: "running", actor_type: "bad", project: "prj_1" }),
    ).toEqual({
      status: "running",
      project: "prj_1",
      actor_type: undefined,
      cursor: undefined,
    });

    expect(
      buildSearch.parse({ tab: "scan", severity: "HIGH", layer: "bad", fixable: true, q: 99 }),
    ).toEqual({
      tab: "scan",
      severity: "HIGH",
      layer: undefined,
      fixable: true,
      q: "99",
      sort: undefined,
    });

    expect(signupRequestsSearch.parse({ status: "bogus", cursor: 123 })).toEqual({
      status: "pending_approval",
      cursor: undefined,
    });
    expect(signupRequestsSearch.parse({ status: "all", cursor: "tok_2" })).toEqual({
      status: "all",
      cursor: "tok_2",
    });
  });

  it("preserves verificationSettingsSchema and forceReasonSchema validation rules", () => {
    expect(forceReasonSchema.safeParse("  urgent patch  ").success).toBe(true);
    expect(forceReasonSchema.safeParse("   ").success).toBe(false);
    expect(forceReasonSchema.safeParse("a".repeat(501)).success).toBe(false);
    expect(forceReasonSchema.safeParse(123).success).toBe(false);

    expect(verificationSettingsSchema.shape.instance_class.safeParse("").success).toBe(true);
    expect(verificationSettingsSchema.shape.instance_class.safeParse("   ").success).toBe(false);
    expect(verificationSettingsSchema.shape.instance_class.safeParse(" gpu-a100.v1 ").success).toBe(
      true,
    );
    expect(verificationSettingsSchema.shape.instance_class.safeParse("-bad").success).toBe(false);
    expect(
      verificationSettingsSchema.safeParse({
        tenant_id: "t1",
        project_id: "p1",
        owner_id: "u1",
        instance_class: "",
      }).success,
    ).toBe(true);
    expect(
      verificationSettingsSchema.safeParse({
        tenant_id: "",
        project_id: "p1",
        owner_id: "u1",
        instance_class: "",
      }).success,
    ).toBe(false);
  });

  it("parses malformed newCustomImageSearch and customImageSearch params safely", () => {
    expect(newCustomImageSearch.parse({ preset: true, project: 42, from: 99 })).toEqual({
      preset: "true",
      project: "42",
      from: "99",
    });
    expect(
      newCustomImageSearch.parse({ preset: ["a", "b"], project: "", from: ["x", "y"] }),
    ).toEqual({
      preset: undefined,
      project: undefined,
      from: undefined,
    });

    expect(
      customImageSearch.parse({
        catalog: "bogus",
        view: 99,
        status: "nope",
        project: ["a", "b"],
        q: 123,
      }),
    ).toEqual({
      tab: "images",
      catalog: "all",
      view: "cards",
      project: undefined,
      scope: undefined,
      status: undefined,
      q: "123",
      approval: undefined,
    });
  });
});

describe("template catalog filter visibility & normalization matrix", () => {
  it("never produces a blank result area across all catalog and filter combinations", () => {
    const filterVariants: Array<
      Pick<CustomImageFilters, "project" | "scope" | "status" | "approval">
    > = [
      {},
      { project: "prj_1" },
      { scope: "tenant" },
      { status: "active" },
      { approval: "pending" },
      { project: "prj_1", scope: "project", status: "deprecated", approval: "pending" },
    ];

    for (const catalog of TEMPLATE_CATALOG_FILTERS) {
      for (const variant of filterVariants) {
        const vis = deriveTemplateCatalogVisibility({ catalog, ...variant });
        expect(vis.showPresets || vis.showCustom).toBe(true);
        if (catalog === "presets") {
          expect(vis).toEqual({ showPresets: true, showCustom: false });
        }
        if (catalog === "custom") {
          expect(vis).toEqual({ showPresets: false, showCustom: true });
        }
      }
    }
  });

  it("strips private-only filters when switching to presets and switches to custom when approval filter is applied from presets", () => {
    const filtered: CustomImageFilters = {
      tab: "images",
      catalog: "all",
      view: "cards",
      project: "prj_1",
      scope: "tenant",
      status: "active",
      approval: "pending",
      q: "py",
    };

    const presetsState = patchTemplateCatalogFilters(filtered, { catalog: "presets" });
    expect(presetsState).toEqual({
      tab: "images",
      catalog: "presets",
      view: "cards",
      project: undefined,
      scope: undefined,
      status: undefined,
      approval: undefined,
      q: "py",
    });

    const fromPresetsApproval = patchTemplateCatalogFilters(presetsState, {
      approval: "pending",
    });
    expect(fromPresetsApproval.catalog).toBe("custom");
    expect(fromPresetsApproval.approval).toBe("pending");
  });
});
