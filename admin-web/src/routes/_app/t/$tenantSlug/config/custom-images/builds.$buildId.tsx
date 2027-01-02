import { createFileRoute, stripSearchParams } from "@tanstack/react-router";

import { allRuntimesQuery, buildQuery } from "~/features/custom-images/api";
import { BuildDetailPage } from "~/features/custom-images/components/BuildDetailPage";
import { buildSearch } from "~/features/custom-images/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/custom-images/builds/$buildId")({
  validateSearch: buildSearch,
  search: { middlewares: [stripSearchParams({ tab: "overview" as const })] },
  preloadStaleTime: 0,
  loader: ({ context, params, preload }) => {
    if (!context?.queryClient) return;
    const { queryClient } = context;
    const { tenantSlug, buildId } = params;
    void queryClient.prefetchQuery(buildQuery(tenantSlug, buildId));
    if (preload) return;
    void queryClient.prefetchQuery(allRuntimesQuery(tenantSlug));
  },
  component: BuildRoute,
});

function BuildRoute() {
  const { tenantSlug, buildId } = Route.useParams();
  const search = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <BuildDetailPage
      tenant={tenantSlug}
      buildId={buildId}
      search={search}
      onSearchChange={(next) => void navigate({ search: next, replace: true })}
    />
  );
}
