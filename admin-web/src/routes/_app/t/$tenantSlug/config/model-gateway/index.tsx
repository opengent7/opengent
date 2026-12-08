import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { ProvidersPage } from "~/features/model-gateway/components/ProvidersPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway/")({
  validateSearch: z.object({
    cursor: z.string().optional(),
    drawer: z.enum(["plugins", "settings"]).optional().catch(undefined),
  }),
  component: ModelGatewayRoute,
});

function ModelGatewayRoute() {
  const { tenantSlug } = Route.useParams();
  const { cursor, drawer } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <ProvidersPage
      tenant={tenantSlug}
      cursor={cursor}
      pluginsOpen={drawer === "plugins" ? true : undefined}
      onPluginsOpenChange={(open) => {
        if (!open && drawer === "plugins") {
          void navigate({ search: { cursor, drawer: undefined }, replace: true });
        }
      }}
      settingsOpen={drawer === "settings" ? true : undefined}
      onSettingsOpenChange={(open) => {
        if (!open && drawer === "settings") {
          void navigate({ search: { cursor, drawer: undefined }, replace: true });
        }
      }}
    />
  );
}
