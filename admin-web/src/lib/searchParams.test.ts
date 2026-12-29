import { describe, expect, it } from "vite-plus/test";

import {
  type CustomImageFilters,
  customImageSearch,
  deriveTemplateCatalogVisibility,
  newCustomImageSearch,
  patchTemplateCatalogFilters,
  TEMPLATE_CATALOG_FILTERS,
} from "~/features/custom-images/search";
import { instanceSearch } from "~/features/instances/search";
import { optionalSearchString } from "~/lib/searchParams";

describe("URL search param coercion & fallback boundary matrix", () => {
  it.each([
    ["valid string", "python-uv", "python-uv"],
    ["padded string", "  cim_1  ", "cim_1"],
    ["empty string", "", undefined],
    ["whitespace only", "   ", undefined],
    ["numeric param (?template=123)", 123, "123"],
    ["boolean true (?preset=true)", true, "true"],
    ["boolean false", false, "false"],
    ["duplicate array (?template=a&template=b)", ["a", "b"], undefined],
    ["null", null, undefined],
    ["undefined", undefined, undefined],
    ["plain object", { a: 1 }, undefined],
  ])("optionalSearchString handles %s", (_label, input, expected) => {
    expect(optionalSearchString().parse(input)).toBe(expected);
  });

  it("parses malformed instanceSearch params without throwing", () => {
    expect(
      instanceSearch.parse({
        create: true,
        template: 123,
        project: ["p1", "p2"],
        q: true,
      }),
    ).toEqual({
      create: true,
      template: "123",
      project: undefined,
      q: "true",
      state: undefined,
      owner: undefined,
      target: undefined,
      target_id: undefined,
      cursor: undefined,
    });

    expect(
      instanceSearch.parse({
        create: "invalid",
        template: ["a", "b"],
      }),
    ).toMatchObject({
      create: undefined,
      template: undefined,
    });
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
