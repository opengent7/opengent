import { createFileRoute, redirect, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { can } from "~/features/access/permissions";
import { instanceSearch } from "~/features/instances/search";
import { allRouteGroupsQuery } from "~/features/model-gateway/api";
import { projectMembersQuery, projectQuery } from "~/features/projects/api";
import { ProjectDetailPage } from "~/features/projects/components/ProjectDetailPage";
import { normalizeProjectTab, PROJECT_TABS } from "~/features/projects/search";
import { useShellStore } from "~/features/shell/store";

export const Route = createFileRoute("/_app/t/$tenantSlug/projects/$projectId")({
  validateSearch: instanceSearch.extend({
    tab: z.preprocess(normalizeProjectTab, z.enum(PROJECT_TABS)).default("overview"),
    oauth: z.enum(["ok", "error"]).optional().catch(undefined),
  }),
  search: { middlewares: [stripSearchParams({ tab: "overview" as const })] },
  beforeLoad: ({ context, params, preload }) => {
    if (!can(context.access, "project.manage", { projectId: params.projectId })) {
      if (!preload) useShellStore.getState().notifyPermissionDenied();
      const target = can(context.access, "projects.view")
        ? "/t/$tenantSlug/projects"
        : "/t/$tenantSlug";
      throw redirect({ to: target, params: { tenantSlug: params.tenantSlug } });
    }
  },
  preloadStaleTime: 0,
  loader: ({ context, params, preload }) => {
    const { queryClient, access } = context;
    const { tenantSlug, projectId } = params;
    void queryClient.prefetchQuery(projectQuery(tenantSlug, projectId));
    if (preload) return;
    void queryClient.prefetchQuery(projectMembersQuery(tenantSlug, projectId));
    if (can(access, "model_gateway.manage")) {
      void queryClient.prefetchQuery(allRouteGroupsQuery(tenantSlug));
    }
  },
  component: ProjectRoute,
});

function ProjectRoute() {
  const { tenantSlug, projectId } = Route.useParams();
  const { tab, oauth, ...instanceFilters } = Route.useSearch();
  return (
    <ProjectDetailPage
      tenant={tenantSlug}
      projectId={projectId}
      tab={tab}
      oauth={oauth}
      instanceFilters={instanceFilters}
    />
  );
}
