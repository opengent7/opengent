import { z } from "zod";

/** SemVer 与版本顺序由控制面统一校验。 */
export const desktopPolicySchema = z.object({
  recommended_version: z.string(),
  minimum_version: z.string(),
});
