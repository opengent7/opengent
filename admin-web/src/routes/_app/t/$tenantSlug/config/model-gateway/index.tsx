import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { ProvidersPage } from "~/features/model-gateway/components/ProvidersPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-gateway/")({
  validateSearch: z.object({
    cursor: z.string().optional(),
    q: z.string().optional(),
    drawer: z.enum(["plugins", "settings", "magpie-plugins"]).optional().catch(undefined),
  }),
  component: ModelGatewayRoute,
});

function ModelGatewayRoute() {
  const { tenantSlug } = Route.useParams();
  const { cursor, q, drawer } = Route.useSearch();
  const navigate = Route.useNavigate();
  const setDrawer = (next: "plugins" | "settings" | "magpie-plugins" | undefined) => {
    void navigate({ search: { cursor, q, drawer: next }, replace: true });
  };
  return (
    <ProvidersPage
      tenant={tenantSlug}
      cursor={cursor}
      q={q}
      onQueryChange={(nextQ) =>
        void navigate({ search: { cursor: undefined, q: nextQ, drawer }, replace: true })
      }
      magpiePluginsOpen={drawer === "magpie-plugins"}
      onMagpiePluginsOpenChange={(open) => setDrawer(open ? "magpie-plugins" : undefined)}
      pluginsOpen={drawer === "plugins"}
      onPluginsOpenChange={(open) => setDrawer(open ? "plugins" : undefined)}
      settingsOpen={drawer === "settings"}
      onSettingsOpenChange={(open) => setDrawer(open ? "settings" : undefined)}
    />
  );
}
