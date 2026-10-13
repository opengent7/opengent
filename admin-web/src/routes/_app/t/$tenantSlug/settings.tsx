import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import {
  SETTINGS_TABS,
  TenantSettingsPage,
} from "~/features/settings/components/TenantSettingsPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/settings")({
  validateSearch: z.object({ tab: z.enum(SETTINGS_TABS).catch("general").default("general") }),
  search: { middlewares: [stripSearchParams({ tab: "general" as const })] },
  beforeLoad: requireCan("settings.view"),
  component: SettingsRoute,
});

function SettingsRoute() {
  return <TenantSettingsPage tenant={Route.useParams().tenantSlug} tab={Route.useSearch().tab} />;
}
