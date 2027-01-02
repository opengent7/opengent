import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { instanceClassesQuery } from "~/features/config/api";
import { InstanceClassesPage } from "~/features/config/components/InstanceClassesPage";
import { tenantProjectsQuery } from "~/features/tenants/api";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/instance-classes")({
  beforeLoad: requireCan("config.view"),
  preloadStaleTime: 0,
  loader: ({ context, params, preload }) => {
    if (preload) return;
    const { queryClient } = context;
    const { tenantSlug } = params;
    void queryClient.prefetchQuery(instanceClassesQuery(tenantSlug));
    void queryClient.prefetchQuery(tenantProjectsQuery(tenantSlug));
  },
  component: () => <InstanceClassesPage tenant={Route.useParams().tenantSlug} />,
});
