import { z } from "zod";

import { IMAGE_SCOPES, IMAGE_STATUSES } from "~/features/custom-images/api";
import { FINDING_SORTS, SEVERITIES } from "~/features/custom-images/scan";

/** 自定义镜像列表的筛选（URL search params，可分享）。项目筛选由服务端执行，其余在页面中执行。 */
export const customImageSearch = z.object({
  project: z.string().optional(),
  scope: z.enum(IMAGE_SCOPES).optional().catch(undefined),
  status: z.enum(IMAGE_STATUSES).optional().catch(undefined),
  q: z.string().optional(),
  /** 只看有待审批修订的镜像（审批待办，租户管理员）。 */
  approval: z.enum(["pending"]).optional().catch(undefined),
});
export type CustomImageFilters = z.infer<typeof customImageSearch>;

export const IMAGE_TABS = ["spec", "revisions", "builds", "instances", "settings"] as const;
export type ImageTab = (typeof IMAGE_TABS)[number];

export const BUILD_TABS = ["overview", "scan"] as const;
export type BuildTab = (typeof BUILD_TABS)[number];

/** 构建详情的标签页与漏洞明细的筛选（URL search params，可分享）；排序缺省按严重级别。 */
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
