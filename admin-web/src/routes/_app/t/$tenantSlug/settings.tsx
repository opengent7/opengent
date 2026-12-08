import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { TenantSettingsPage } from "~/features/settings/components/TenantSettingsPage";
import { SETTINGS_TABS } from "~/features/settings/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/settings")({
  validateSearch: z.object({ tab: z.enum(SETTINGS_TABS).catch("general").default("general") }),
  search: { middlewares: [stripSearchParams({ tab: "general" as const })] },
  beforeLoad: requireCan("settings.view"),
  component: SettingsRoute,
});

function SettingsRoute() {
  const { tenantSlug } = Route.useParams();
  return <TenantSettingsPage key={tenantSlug} tenant={tenantSlug} tab={Route.useSearch().tab} />;
}
