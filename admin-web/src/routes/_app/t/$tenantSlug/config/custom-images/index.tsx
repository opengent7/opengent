import { createFileRoute, stripSearchParams, useNavigate } from "@tanstack/react-router";

import { customImagesQuery } from "~/features/custom-images/api";
import { CustomImagesPage } from "~/features/custom-images/components/CustomImagesPage";
import { customImageSearch } from "~/features/custom-images/search";
import { tenantProjectsQuery } from "~/features/tenants/api";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/custom-images/")({
  validateSearch: customImageSearch,
  search: {
    middlewares: [
      stripSearchParams({
        tab: "images" as const,
        catalog: "all" as const,
        view: "cards" as const,
      }),
    ],
  },
  loaderDeps: ({ search }) => ({ project: search.project }),
  loader: ({ context, params, deps }) => {
    const { queryClient } = context;
    const { tenantSlug } = params;
    void queryClient.prefetchQuery(customImagesQuery(tenantSlug, deps.project));
    void queryClient.prefetchQuery(tenantProjectsQuery(tenantSlug));
  },
  component: CustomImagesRoute,
});

function CustomImagesRoute() {
  const { tenantSlug } = Route.useParams();
  const search = Route.useSearch();
  const navigate = useNavigate({ from: Route.fullPath });
  return (
    <CustomImagesPage
      tenant={tenantSlug}
      filters={search}
      onFiltersChange={(f) => void navigate({ search: f, replace: true })}
    />
  );
}
