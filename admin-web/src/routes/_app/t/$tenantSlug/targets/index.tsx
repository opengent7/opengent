import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { TargetsPage } from "~/features/machines/components/TargetsPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/targets/")({
  validateSearch: z
    .object({
      q: z.string().optional().catch(undefined),
      type: z.string().optional().catch(undefined),
      driver: z.string().optional().catch(undefined),
    })
    .transform((s) => ({
      ...s,
      driver: !s.type || s.type === "sandbox" ? s.driver : undefined,
    })),
  component: TargetsRoute,
});

function TargetsRoute() {
  const { tenantSlug } = Route.useParams();
  const search = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <TargetsPage
      tenant={tenantSlug}
      search={search}
      onSearchChange={(next) =>
        void navigate({
          search: {
            q: next.q || undefined,
            type: next.type && next.type !== "all" ? next.type : undefined,
            driver: next.driver && next.driver !== "all" ? next.driver : undefined,
          },
          replace: true,
        })
      }
    />
  );
}
