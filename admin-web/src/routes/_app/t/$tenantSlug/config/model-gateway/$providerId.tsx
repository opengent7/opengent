import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { ProviderDetailPage } from "~/features/model-gateway/components/ProviderDetailPage";
import { PROVIDER_TABS } from "~/features/model-gateway/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway/$providerId")({
  validateSearch: z.object({
    tab: z.enum(PROVIDER_TABS).optional().catch(undefined),
  }),
  component: ProviderRoute,
});

function ProviderRoute() {
  const { tenantSlug, providerId } = Route.useParams();
  const { tab } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <ProviderDetailPage
      tenant={tenantSlug}
      providerId={providerId}
      tab={tab}
      onTabChange={(next) => void navigate({ search: { tab: next }, replace: true })}
    />
  );
}
