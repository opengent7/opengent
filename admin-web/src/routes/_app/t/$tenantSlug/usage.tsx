import { createFileRoute, useNavigate } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { UsagePage } from "~/features/usage/components/UsagePage";
import { usageSearch } from "~/features/usage/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/usage")({
  validateSearch: usageSearch,
  beforeLoad: requireCan("usage.view"),
  component: UsageRoute,
});

function UsageRoute() {
  const navigate = useNavigate({ from: Route.fullPath });
  return (
    <UsagePage
      access={Route.useRouteContext().access}
      search={Route.useSearch()}
      onSearch={(search) => void navigate({ search, replace: true })}
    />
  );
}
