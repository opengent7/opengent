import { createFileRoute, redirect, stripSearchParams } from "@tanstack/react-router";

import { can } from "~/features/access/permissions";
import { instanceSearch } from "~/features/instances/search";
import { projectMembersQuery, projectQuery } from "~/features/projects/api";
import { ProjectDetailPage } from "~/features/projects/components/ProjectDetailPage";
import { normalizeProjectTab } from "~/features/projects/search";
import { useShellStore } from "~/features/shell/store";
import { defineSearchSchema, parseEnum } from "~/lib/searchParams";

const OAUTH_RESULTS = ["ok", "error"] as const;

export const Route = createFileRoute("/_app/t/$tenantSlug/projects/$projectId")({
  validateSearch: defineSearchSchema((raw) => ({
    ...instanceSearch.parse(raw),
    tab: normalizeProjectTab(raw.tab),
    oauth: parseEnum(OAUTH_RESULTS, raw.oauth),
  })),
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
  loaderDeps: ({ search }) => ({ tab: search.tab }),
  loader: ({ context, params, deps, preload }) => {
    if (preload) return;
    const { queryClient } = context;
    const { tenantSlug, projectId } = params;
    void queryClient.prefetchQuery(projectQuery(tenantSlug, projectId));
    if (deps.tab === "members") {
      void queryClient.prefetchQuery(projectMembersQuery(tenantSlug, projectId));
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
