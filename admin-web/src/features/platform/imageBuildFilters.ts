import type { components } from "@opengent/sdk";

export type PlatformImageBuild = components["schemas"]["PlatformImageBuild"];
export type ImageBuildStatus = PlatformImageBuild["status"];

export const BUILD_STATUS_GROUPS = {
  active: ["queued", "preparing", "building", "scanning", "publishing", "verifying"],
  unsuccessful: ["failed", "rejected", "cancelled"],
} as const satisfies Record<string, readonly ImageBuildStatus[]>;
export type BuildStatusGroup = keyof typeof BUILD_STATUS_GROUPS;

export const IMAGE_BUILD_STATUSES = [
  "queued",
  "preparing",
  "building",
  "scanning",
  "publishing",
  "verifying",
  "built",
  "succeeded",
  "failed",
  "rejected",
  "cancelled",
  "pruned",
] as const satisfies readonly ImageBuildStatus[];

export const BUILD_STATUS_FILTERS = [
  ...(Object.keys(BUILD_STATUS_GROUPS) as BuildStatusGroup[]),
  ...IMAGE_BUILD_STATUSES,
] as const;
export type BuildStatusFilter = (typeof BUILD_STATUS_FILTERS)[number];
