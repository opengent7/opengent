import { z } from "zod";

import { IMAGE_SCOPES, IMAGE_STATUSES } from "~/features/custom-images/api";

/** 自定义镜像列表的筛选（URL search params，可分享）。项目筛选由服务端执行，其余在页面中执行。 */
export const customImageSearch = z.object({
  project: z.string().optional(),
  scope: z.enum(IMAGE_SCOPES).optional().catch(undefined),
  status: z.enum(IMAGE_STATUSES).optional().catch(undefined),
  q: z.string().optional(),
});
export type CustomImageFilters = z.infer<typeof customImageSearch>;

export const IMAGE_TABS = ["spec", "revisions", "builds", "settings"] as const;
export type ImageTab = (typeof IMAGE_TABS)[number];
