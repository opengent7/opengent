import { createFileRoute, redirect, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { TenantSettingsPage } from "~/features/settings/components/TenantSettingsPage";
import { LEGACY_SETTINGS_TABS, type SettingsTab } from "~/features/settings/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/settings")({
  validateSearch: z.object({
    tab: z.enum(LEGACY_SETTINGS_TABS).catch("general").default("general"),
  }),
  search: { middlewares: [stripSearchParams({ tab: "general" as const })] },
  beforeLoad: (ctx) => {
    requireCan("settings.view")(ctx);
    if (ctx.context.tenant.status === "deleting" && !ctx.context.me.user.is_super_admin) {
      return;
    }
    const { tab } = ctx.search;
    if (tab === "images") {
      throw redirect({
        to: "/t/$tenantSlug/config/custom-images",
        params: { tenantSlug: ctx.params.tenantSlug },
        search: { tab: "policy" },
        replace: true,
      });
    }
    if (tab === "plan") {
      throw redirect({
        to: "/t/$tenantSlug/config/quotas",
        params: { tenantSlug: ctx.params.tenantSlug },
        replace: true,
      });
    }
  },
  component: SettingsRoute,
});

function SettingsRoute() {
  const { tenantSlug } = Route.useParams();
  const rawTab = Route.useSearch().tab;
  const tab: SettingsTab = rawTab === "images" || rawTab === "plan" ? "general" : rawTab;
  return <TenantSettingsPage key={tenantSlug} tenant={tenantSlug} tab={tab} />;
}
