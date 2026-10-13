import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { TenantsPage } from "~/features/platform/components/TenantsPage";

export const Route = createFileRoute("/_app/platform/tenants")({
  validateSearch: z.object({ cursor: z.string().optional() }),
  component: () => <TenantsPage cursor={Route.useSearch().cursor} />,
});
