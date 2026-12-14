import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { TenantsPage } from "~/features/platform/components/TenantsPage";

export const Route = createFileRoute("/_app/platform/tenants")({
  validateSearch: z.object({
    q: z.string().optional(),
    status: z.enum(["active", "suspended", "deleting"]).optional().catch(undefined),
    plan: z.string().optional(),
    cursor: z.string().optional(),
  }),
  component: () => <TenantsPage search={Route.useSearch()} />,
});
