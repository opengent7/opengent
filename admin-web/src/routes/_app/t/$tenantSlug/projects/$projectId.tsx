import { createFileRoute, redirect, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { can } from "~/features/access/permissions";
import { ProjectDetailPage } from "~/features/projects/components/ProjectDetailPage";
import { PROJECT_TABS } from "~/features/projects/search";
import { instanceSearch } from "~/features/instances/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/projects/$projectId")({
  validateSearch: instanceSearch.extend({
    tab: z.enum(PROJECT_TABS).catch("overview").default("overview"),
  }),
  // 默认值不写进 URL。
  search: { middlewares: [stripSearchParams({ tab: "overview" as const })] },
  beforeLoad: ({ context, params }) => {
    if (!can(context.access, "project.manage", { projectId: params.projectId })) {
      throw redirect({ to: "/t/$tenantSlug/projects", params: { tenantSlug: params.tenantSlug } });
    }
  },
  component: ProjectRoute,
});

function ProjectRoute() {
  const { tenantSlug, projectId } = Route.useParams();
  const { tab, ...instanceFilters } = Route.useSearch();
  return (
    <ProjectDetailPage
      tenant={tenantSlug}
      projectId={projectId}
      tab={tab}
      instanceFilters={instanceFilters}
    />
  );
}
