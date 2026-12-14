import { createFileRoute, stripSearchParams, useLocation } from "@tanstack/react-router";
import { z } from "zod";

import { SystemSettingsPage } from "~/features/platform/components/SystemSettingsPage";
import { SYSTEM_SETTINGS_TABS } from "~/features/platform/search";

export const Route = createFileRoute("/_app/platform/settings")({
  validateSearch: z.object({
    tab: z.enum(SYSTEM_SETTINGS_TABS).catch("general").default("general"),
  }),
  search: { middlewares: [stripSearchParams({ tab: "general" as const })] },
  component: SystemSettingsRoute,
});

function SystemSettingsRoute() {
  const { tab } = Route.useSearch();
  const location = useLocation({
    select: (l) => ({ hash: l.hash, key: l.state.__TSR_key ?? l.href }),
  });
  const navigate = Route.useNavigate();
  return (
    <SystemSettingsPage
      tab={tab}
      hash={location.hash}
      scrollKey={location.key}
      onTabChange={(next) => void navigate({ search: { tab: next }, replace: true })}
    />
  );
}
