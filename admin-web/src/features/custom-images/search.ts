import {
  FINDING_SORTS,
  IMAGE_SCOPES,
  IMAGE_STATUSES,
  SEVERITIES,
} from "~/features/custom-images/constants";
import {
  defineSearchSchema,
  type InferSearch,
  parseBoolean,
  parseEnum,
  parseTrimmedString,
} from "~/lib/searchParams";

export const CUSTOM_IMAGE_LIST_TABS = ["images", "policy"] as const;
export type CustomImageListTab = (typeof CUSTOM_IMAGE_LIST_TABS)[number];

export const TEMPLATE_CATALOG_FILTERS = ["all", "presets", "custom"] as const;
export type TemplateCatalogFilter = (typeof TEMPLATE_CATALOG_FILTERS)[number];

export const TEMPLATE_VIEW_MODES = ["cards", "table"] as const;
export type TemplateViewMode = (typeof TEMPLATE_VIEW_MODES)[number];

const APPROVAL_FILTERS = ["pending"] as const;
const FINDING_LAYERS = ["base", "added"] as const;

export const customImageSearch = defineSearchSchema((raw) => ({
  tab: parseEnum(CUSTOM_IMAGE_LIST_TABS, raw.tab, "images"),
  catalog: parseEnum(TEMPLATE_CATALOG_FILTERS, raw.catalog, "all"),
  view: parseEnum(TEMPLATE_VIEW_MODES, raw.view, "cards"),
  project: parseTrimmedString(raw.project),
  scope: parseEnum(IMAGE_SCOPES, raw.scope),
  status: parseEnum(IMAGE_STATUSES, raw.status),
  q: parseTrimmedString(raw.q),
  approval: parseEnum(APPROVAL_FILTERS, raw.approval),
}));
export type CustomImageFilters = InferSearch<typeof customImageSearch>;

export const newCustomImageSearch = defineSearchSchema((raw) => ({
  project: parseTrimmedString(raw.project),
  preset: parseTrimmedString(raw.preset),
  from: parseTrimmedString(raw.from),
}));
export type NewCustomImageSearch = InferSearch<typeof newCustomImageSearch>;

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

export const buildSearch = defineSearchSchema((raw) => ({
  tab: parseEnum(BUILD_TABS, raw.tab, "overview"),
  severity: parseEnum(SEVERITIES, raw.severity),
  layer: parseEnum(FINDING_LAYERS, raw.layer),
  fixable: parseBoolean(raw.fixable),
  q: parseTrimmedString(raw.q),
  sort: parseEnum(FINDING_SORTS, raw.sort),
}));
export type BuildSearch = InferSearch<typeof buildSearch>;
export type FindingSearch = Omit<BuildSearch, "tab">;
