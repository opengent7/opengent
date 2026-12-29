import { z } from "zod";

import {
  FINDING_SORTS,
  IMAGE_SCOPES,
  IMAGE_STATUSES,
  SEVERITIES,
} from "~/features/custom-images/constants";
import { optionalSearchString } from "~/lib/searchParams";

export const CUSTOM_IMAGE_LIST_TABS = ["images", "policy"] as const;
export type CustomImageListTab = (typeof CUSTOM_IMAGE_LIST_TABS)[number];

export const TEMPLATE_CATALOG_FILTERS = ["all", "presets", "custom"] as const;
export type TemplateCatalogFilter = (typeof TEMPLATE_CATALOG_FILTERS)[number];

export const TEMPLATE_VIEW_MODES = ["cards", "table"] as const;
export type TemplateViewMode = (typeof TEMPLATE_VIEW_MODES)[number];

export const customImageSearch = z.object({
  tab: z.enum(CUSTOM_IMAGE_LIST_TABS).catch("images").default("images"),
  catalog: z.enum(TEMPLATE_CATALOG_FILTERS).catch("all").default("all"),
  view: z.enum(TEMPLATE_VIEW_MODES).catch("cards").default("cards"),
  project: optionalSearchString(),
  scope: z.enum(IMAGE_SCOPES).optional().catch(undefined),
  status: z.enum(IMAGE_STATUSES).optional().catch(undefined),
  q: optionalSearchString(),
  approval: z.enum(["pending"]).optional().catch(undefined),
});
export type CustomImageFilters = z.infer<typeof customImageSearch>;

export const newCustomImageSearch = z.object({
  project: optionalSearchString(),
  preset: optionalSearchString(),
  from: optionalSearchString(),
});
export type NewCustomImageSearch = z.infer<typeof newCustomImageSearch>;

export function hasCustomOnlyFilters(
  filters: Pick<CustomImageFilters, "project" | "scope" | "status" | "approval">,
): boolean {
  return Boolean(filters.project || filters.scope || filters.status || filters.approval);
}

export function deriveTemplateCatalogVisibility(
  filters: Pick<CustomImageFilters, "catalog" | "project" | "scope" | "status" | "approval">,
): { showPresets: boolean; showCustom: boolean } {
  const catalog: TemplateCatalogFilter = filters.catalog ?? "all";
  const customOnly = hasCustomOnlyFilters(filters);
  if (catalog === "presets") {
    return { showPresets: true, showCustom: false };
  }
  if (catalog === "custom") {
    return { showPresets: false, showCustom: true };
  }
  return { showPresets: !customOnly, showCustom: true };
}

export function patchTemplateCatalogFilters(
  current: CustomImageFilters,
  patch: Partial<CustomImageFilters>,
): CustomImageFilters {
  const next: CustomImageFilters = { ...current, ...patch };
  if (patch.catalog === "presets") {
    return {
      ...next,
      project: undefined,
      scope: undefined,
      status: undefined,
      approval: undefined,
    };
  }
  if (
    current.catalog === "presets" &&
    patch.catalog === undefined &&
    (patch.project !== undefined ||
      patch.scope !== undefined ||
      patch.status !== undefined ||
      patch.approval !== undefined)
  ) {
    return { ...next, catalog: "custom" };
  }
  return next;
}

export const IMAGE_TABS = ["spec", "revisions", "builds", "instances", "settings"] as const;
export type ImageTab = (typeof IMAGE_TABS)[number];

export const BUILD_TABS = ["overview", "scan"] as const;
export type BuildTab = (typeof BUILD_TABS)[number];

export const buildSearch = z.object({
  tab: z.enum(BUILD_TABS).catch("overview").default("overview"),
  severity: z.enum(SEVERITIES).optional().catch(undefined),
  layer: z.enum(["base", "added"]).optional().catch(undefined),
  fixable: z.boolean().optional().catch(undefined),
  q: optionalSearchString(),
  sort: z.enum(FINDING_SORTS).optional().catch(undefined),
});
export type BuildSearch = z.infer<typeof buildSearch>;
export type FindingSearch = Omit<BuildSearch, "tab">;
