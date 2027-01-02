import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { instanceClassesQuery, lifecyclePoliciesQuery } from "~/features/config/api";
import { LifecyclePage } from "~/features/config/components/LifecyclePage";
import { targetsQuery } from "~/features/machines/api";
import { tenantProjectsQuery } from "~/features/tenants/api";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/lifecycle")({
  beforeLoad: requireCan("config.view"),
  preloadStaleTime: 0,
  loader: ({ context, params, preload }) => {
    if (preload) return;
    const { queryClient } = context;
    const { tenantSlug } = params;
    void queryClient.prefetchQuery(lifecyclePoliciesQuery(tenantSlug));
    void queryClient.prefetchQuery(tenantProjectsQuery(tenantSlug));
    void queryClient.prefetchQuery(targetsQuery(tenantSlug));
    void queryClient.prefetchQuery(instanceClassesQuery(tenantSlug));
  },
  component: () => <LifecyclePage tenant={Route.useParams().tenantSlug} />,
});
