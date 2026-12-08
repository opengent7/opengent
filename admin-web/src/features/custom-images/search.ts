import { z } from "zod";

import { IMAGE_SCOPES, IMAGE_STATUSES } from "~/features/custom-images/api";
import { FINDING_SORTS, SEVERITIES } from "~/features/custom-images/scan";

export const CUSTOM_IMAGE_LIST_TABS = ["images", "policy"] as const;
export type CustomImageListTab = (typeof CUSTOM_IMAGE_LIST_TABS)[number];

export const customImageSearch = z.object({
  tab: z.enum(CUSTOM_IMAGE_LIST_TABS).catch("images").default("images"),
  project: z.string().optional(),
  scope: z.enum(IMAGE_SCOPES).optional().catch(undefined),
  status: z.enum(IMAGE_STATUSES).optional().catch(undefined),
  q: z.string().optional(),
  approval: z.enum(["pending"]).optional().catch(undefined),
});
export type CustomImageFilters = z.infer<typeof customImageSearch>;

export const IMAGE_TABS = ["spec", "revisions", "builds", "instances", "settings"] as const;
export type ImageTab = (typeof IMAGE_TABS)[number];

export const BUILD_TABS = ["overview", "scan"] as const;
export type BuildTab = (typeof BUILD_TABS)[number];

export const buildSearch = z.object({
  tab: z.enum(BUILD_TABS).catch("overview").default("overview"),
  severity: z.enum(SEVERITIES).optional().catch(undefined),
  layer: z.enum(["base", "added"]).optional().catch(undefined),
  fixable: z.boolean().optional().catch(undefined),
  q: z.string().optional().catch(undefined),
  sort: z.enum(FINDING_SORTS).optional().catch(undefined),
});
export type BuildSearch = z.infer<typeof buildSearch>;
export type FindingSearch = Omit<BuildSearch, "tab">;
