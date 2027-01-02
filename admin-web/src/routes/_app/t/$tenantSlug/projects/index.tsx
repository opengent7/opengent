import { createFileRoute, stripSearchParams } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { ProjectsPage } from "~/features/projects/components/ProjectsPage";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { defineSearchSchema, parseEnum, parseString } from "~/lib/searchParams";

const PROJECT_STATUS_FILTERS = ["all", "active", "archived"] as const;

export const Route = createFileRoute("/_app/t/$tenantSlug/projects/")({
  validateSearch: defineSearchSchema((raw) => ({
    q: parseString(raw.q, ""),
    status: parseEnum(PROJECT_STATUS_FILTERS, raw.status, "all"),
  })),
  search: { middlewares: [stripSearchParams({ q: "", status: "all" as const })] },
  beforeLoad: requireCan("projects.view"),
  preloadStaleTime: 0,
  loader: ({ context, params, preload }) => {
    if (preload) return;
    void context.queryClient.prefetchQuery(tenantProjectsQuery(params.tenantSlug));
  },
  component: ProjectsRoute,
});

function ProjectsRoute() {
  const { q, status } = Route.useSearch();
  return <ProjectsPage q={q} status={status} />;
}
