import { createFileRoute } from "@tanstack/react-router";

import { isTenantAdmin } from "~/features/access/permissions";
import { breakGlassGrantsQuery } from "~/features/breakGlass/api";
import { effectivePolicyQuery } from "~/features/config/api";
import {
  instanceAgentVersionsQuery,
  instanceOperationsQuery,
  instanceQuery,
  instanceRuntimesQuery,
  instanceSnapshotsQuery,
} from "~/features/instances/api";
import { InstanceDetailPage } from "~/features/instances/components/InstanceDetailPage";
import { targetsQuery } from "~/features/machines/api";
import { tenantProjectsQuery } from "~/features/tenants/api";

export const Route = createFileRoute("/_app/t/$tenantSlug/instances/$instanceId")({
  preloadStaleTime: 0,
  loader: ({ context, params, preload }) => {
    const { queryClient, tenant, access } = context;
    const { tenantSlug, instanceId } = params;
    void queryClient.prefetchQuery(instanceQuery(tenantSlug, instanceId));
    if (preload) return;
    void queryClient.prefetchQuery(tenantProjectsQuery(tenantSlug));
    void queryClient.prefetchQuery(targetsQuery(tenantSlug));
    void queryClient.prefetchQuery(instanceRuntimesQuery(tenant.id));
    void queryClient.prefetchQuery(instanceAgentVersionsQuery(tenantSlug, instanceId));
    void queryClient.prefetchInfiniteQuery(instanceSnapshotsQuery(tenantSlug, instanceId));
    void queryClient.prefetchInfiniteQuery(instanceOperationsQuery(tenantSlug, instanceId, false));
    void queryClient.prefetchQuery(breakGlassGrantsQuery(tenant.id, instanceId));
    if (isTenantAdmin(access) || access.managedProjectIds.length > 0) {
      void queryClient.prefetchQuery(effectivePolicyQuery(tenantSlug, { instance_id: instanceId }));
    }
  },
  component: InstanceRoute,
});

function InstanceRoute() {
  const { tenantSlug, instanceId } = Route.useParams();
  return <InstanceDetailPage tenant={tenantSlug} instanceId={instanceId} />;
}
