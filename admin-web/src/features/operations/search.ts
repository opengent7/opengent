import {
  defineSearchSchema,
  type InferSearch,
  parseEnum,
  parseOptionalString,
} from "~/lib/searchParams";

export const OPERATION_STATUSES = ["pending", "running", "succeeded", "failed"] as const;
export const OPERATION_ACTOR_TYPES = ["user", "system"] as const;

export type OperationStatusFilter = (typeof OPERATION_STATUSES)[number];
export type OperationActorTypeFilter = (typeof OPERATION_ACTOR_TYPES)[number];

export const operationSearch = defineSearchSchema((raw) => ({
  status: parseEnum(OPERATION_STATUSES, raw.status),
  project: parseOptionalString(raw.project),
  actor_type: parseEnum(OPERATION_ACTOR_TYPES, raw.actor_type),
  cursor: parseOptionalString(raw.cursor),
}));

export type OperationSearch = InferSearch<typeof operationSearch>;
