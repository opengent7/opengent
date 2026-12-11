import { createFileRoute, redirect, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { can } from "~/features/access/permissions";
import { instanceSearch } from "~/features/instances/search";
import { ProjectDetailPage } from "~/features/projects/components/ProjectDetailPage";
import { normalizeProjectTab, PROJECT_TABS } from "~/features/projects/search";
import { useShellStore } from "~/features/shell/store";

export const Route = createFileRoute("/_app/t/$tenantSlug/projects/$projectId")({
  validateSearch: instanceSearch.extend({
    tab: z.preprocess(normalizeProjectTab, z.enum(PROJECT_TABS)).default("overview"),
  }),
  search: { middlewares: [stripSearchParams({ tab: "overview" as const })] },
  beforeLoad: ({ context, params, preload }) => {
    if (!can(context.access, "project.manage", { projectId: params.projectId })) {
      if (!preload) useShellStore.getState().notifyPermissionDenied();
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
