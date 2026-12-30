import { createFileRoute, redirect, useNavigate } from "@tanstack/react-router";

import { can } from "~/features/access/permissions";
import { operationsListQuery } from "~/features/operations/api";
import { OperationsPage } from "~/features/operations/components/OperationsPage";
import { operationSearch } from "~/features/operations/search";
import { useShellStore } from "~/features/shell/store";
import { tenantProjectsQuery } from "~/features/tenants/api";

export const Route = createFileRoute("/_app/t/$tenantSlug/operations/")({
  validateSearch: operationSearch,
  beforeLoad: ({ context, preload }) => {
    if (!can(context.access, "instances.view") && !can(context.access, "projects.view")) {
      if (!preload) useShellStore.getState().notifyPermissionDenied();
      throw redirect({ to: "/t/$tenantSlug", params: { tenantSlug: context.access.tenant.slug } });
    }
  },
  loaderDeps: ({ search }) => ({
    status: search.status,
    project: search.project,
    actor_type: search.actor_type,
    cursor: search.cursor,
  }),
  loader: ({ context, params, deps }) => {
    const { queryClient } = context;
    const { tenantSlug } = params;
    void queryClient.prefetchQuery(
      operationsListQuery(
        tenantSlug,
        { status: deps.status, project: deps.project, actor_type: deps.actor_type },
        deps.cursor,
      ),
    );
    void queryClient.prefetchQuery(tenantProjectsQuery(tenantSlug));
  },
  component: OperationsRoute,
});

function OperationsRoute() {
  const { tenantSlug } = Route.useParams();
  const search = Route.useSearch();
  const navigate = useNavigate({ from: Route.fullPath });
  return (
    <OperationsPage
      tenant={tenantSlug}
      search={search}
      onSearchChange={(next) => void navigate({ search: next, replace: true })}
    />
  );
}
