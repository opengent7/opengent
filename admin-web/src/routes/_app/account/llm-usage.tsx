import { createFileRoute } from "@tanstack/react-router";

import { MyLlmUsagePage } from "~/features/usage/components/MyLlmUsagePage";
import {
  LLM_ERROR_CLASSES,
  LLM_GRANULARITIES,
  LLM_REQUEST_STATUSES,
} from "~/features/usage/search";
import {
  defineSearchSchema,
  parseBoolean,
  parseEnum,
  parseOptionalString,
} from "~/lib/searchParams";

export const Route = createFileRoute("/_app/account/llm-usage")({
  validateSearch: defineSearchSchema((raw) => ({
    tenant: parseOptionalString(raw.tenant),
    from: parseOptionalString(raw.from),
    to: parseOptionalString(raw.to),
    granularity: parseEnum(LLM_GRANULARITIES, raw.granularity),
    model: parseOptionalString(raw.model),
    virtual_key: parseOptionalString(raw.virtual_key),
    status: parseEnum(LLM_REQUEST_STATUSES, raw.status),
    error_class: parseEnum(LLM_ERROR_CLASSES, raw.error_class),
    retried: parseBoolean(raw.retried),
    cursor: parseOptionalString(raw.cursor),
  })),
  component: MyLlmUsageRoute,
});

function MyLlmUsageRoute() {
  const search = Route.useSearch();
  return <MyLlmUsagePage search={search} />;
}
