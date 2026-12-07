import { z } from "zod";

export const desktopPolicySchema = z.object({
  recommended_version: z.string(),
  minimum_version: z.string(),
});
