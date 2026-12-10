import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { setCurrentTenant } from "~/api/client";
import { MyLlmUsagePage } from "~/features/usage/components/MyLlmUsagePage";
import {
  LLM_ERROR_CLASSES,
  LLM_GRANULARITIES,
  LLM_REQUEST_STATUSES,
} from "~/features/usage/search";
import { setCurrentTimeZone } from "~/lib/format";

export const Route = createFileRoute("/_app/account/llm-usage")({
  validateSearch: z.object({
    tenant: z.string().optional().catch(undefined),
    from: z.string().optional().catch(undefined),
    to: z.string().optional().catch(undefined),
    granularity: z.enum(LLM_GRANULARITIES).optional().catch(undefined),
    model: z.string().optional().catch(undefined),
    status: z.enum(LLM_REQUEST_STATUSES).optional().catch(undefined),
    error_class: z.enum(LLM_ERROR_CLASSES).optional().catch(undefined),
    retried: z.boolean().optional().catch(undefined),
    cursor: z.string().optional().catch(undefined),
  }),
  beforeLoad: ({ context }) => {
    setCurrentTenant(undefined);
    setCurrentTimeZone(context.me.user.timezone);
  },
  component: MyLlmUsageRoute,
});

function MyLlmUsageRoute() {
  const search = Route.useSearch();
  return <MyLlmUsagePage search={search} />;
}
