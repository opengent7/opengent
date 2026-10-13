import { z } from "zod";

/** 实例筛选的 URL 参数（实例页与项目详情的实例标签页共用）。 */
export const instanceSearch = z.object({
  project: z.string().optional(),
  // 单个状态的链接（?state=running）与多个状态（数组）都接受。
  state: z
    .preprocess((v) => (typeof v === "string" ? [v] : v), z.array(z.string()))
    .optional()
    .catch(undefined),
  owner: z.string().optional(),
  target: z.string().optional(),
  q: z.string().optional(),
  cursor: z.string().optional(),
});
