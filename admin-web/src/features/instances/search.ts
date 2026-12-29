import { z } from "zod";

import { optionalSearchString } from "~/lib/searchParams";

export const instanceSearch = z.object({
  project: optionalSearchString(),
  state: z
    .preprocess((v) => (typeof v === "string" ? [v] : v), z.array(z.string()))
    .optional()
    .catch(undefined),
  owner: optionalSearchString(),
  target: optionalSearchString(),
  target_id: optionalSearchString(),
  q: optionalSearchString(),
  cursor: optionalSearchString(),
  create: z.boolean().optional().catch(undefined),
  template: optionalSearchString(),
});
