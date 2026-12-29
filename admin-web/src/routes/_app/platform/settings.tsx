import { createFileRoute, stripSearchParams, useLocation } from "@tanstack/react-router";

import { SystemSettingsPage } from "~/features/platform/components/SystemSettingsPage";
import { SYSTEM_SETTINGS_TABS } from "~/features/platform/search";
import { defineSearchSchema, parseEnum } from "~/lib/searchParams";

export const Route = createFileRoute("/_app/platform/settings")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(SYSTEM_SETTINGS_TABS, raw.tab, "general"),
  })),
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
