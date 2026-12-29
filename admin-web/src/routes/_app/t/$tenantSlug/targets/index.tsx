import { createFileRoute } from "@tanstack/react-router";

import { TargetsPage } from "~/features/machines/components/TargetsPage";
import { defineSearchSchema, parseOptionalString } from "~/lib/searchParams";

export const Route = createFileRoute("/_app/t/$tenantSlug/targets/")({
  validateSearch: defineSearchSchema((raw) => {
    const q = parseOptionalString(raw.q);
    const type = parseOptionalString(raw.type);
    const driver = parseOptionalString(raw.driver);
    return {
      q,
      type,
      driver: !type || type === "sandbox" ? driver : undefined,
    };
  }),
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
