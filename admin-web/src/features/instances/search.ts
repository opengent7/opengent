import { z } from "zod";

export const instanceSearch = z.object({
  project: z.string().optional(),
  state: z
    .preprocess((v) => (typeof v === "string" ? [v] : v), z.array(z.string()))
    .optional()
    .catch(undefined),
  owner: z.string().optional(),
  target: z.string().optional(),
  target_id: z.string().optional(),
  q: z.string().optional(),
  cursor: z.string().optional(),
  create: z.boolean().optional().catch(undefined),
});
