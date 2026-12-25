import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { ProjectsPage } from "~/features/projects/components/ProjectsPage";
import { tenantProjectsQuery } from "~/features/tenants/api";

export const Route = createFileRoute("/_app/t/$tenantSlug/projects/")({
  validateSearch: z.object({
    q: z.string().catch("").default(""),
    status: z.enum(["all", "active", "archived"]).catch("all").default("all"),
  }),
  search: { middlewares: [stripSearchParams({ q: "", status: "all" as const })] },
  beforeLoad: requireCan("projects.view"),
  loader: ({ context, params }) => {
    void context.queryClient.prefetchQuery(tenantProjectsQuery(params.tenantSlug));
  },
  component: ProjectsRoute,
});

function ProjectsRoute() {
  const { q, status } = Route.useSearch();
  return <ProjectsPage q={q} status={status} />;
}
