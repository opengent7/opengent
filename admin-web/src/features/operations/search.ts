import { z } from "zod";

export const OPERATION_STATUSES = ["pending", "running", "succeeded", "failed"] as const;
export const OPERATION_ACTOR_TYPES = ["user", "system"] as const;

export type OperationStatusFilter = (typeof OPERATION_STATUSES)[number];
export type OperationActorTypeFilter = (typeof OPERATION_ACTOR_TYPES)[number];

export const operationSearch = z.object({
  status: z.enum(OPERATION_STATUSES).optional().catch(undefined),
  project: z.string().optional().catch(undefined),
  actor_type: z.enum(OPERATION_ACTOR_TYPES).optional().catch(undefined),
  cursor: z.string().optional().catch(undefined),
});

export type OperationSearch = z.infer<typeof operationSearch>;
