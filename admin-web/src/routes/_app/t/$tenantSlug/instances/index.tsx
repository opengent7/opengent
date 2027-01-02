import { createFileRoute, Link, useNavigate } from "@tanstack/react-router";
import { PlusIcon, TemplateIcon } from "~/components/icons";
import { lazy, Suspense } from "react";
import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { Button } from "~/components/ui/button";
import { Skeleton } from "~/components/ui/skeleton";
import { requireCan } from "~/features/access/guard";
import { useCan } from "~/features/access/useCan";
import { instancesQuery } from "~/features/instances/api";
import { InstancesTable } from "~/features/instances/components/InstancesTable";
import { instanceSearch } from "~/features/instances/search";
import { targetsQuery } from "~/features/machines/api";
import { useCurrentTenant } from "~/features/shell/context";
import { tenantProjectsQuery } from "~/features/tenants/api";

const LazyCreateInstanceWorkspace = lazy(() =>
  import("~/features/instances/components/CreateInstanceDialog").then((m) => ({
    default: m.CreateInstanceWorkspace,
  })),
);

export const Route = createFileRoute("/_app/t/$tenantSlug/instances/")({
  validateSearch: instanceSearch,
  beforeLoad: requireCan("instances.view"),
  preloadStaleTime: 0,
  loaderDeps: ({ search: { create: _create, template: _template, target_id, ...filters } }) => ({
    ...filters,
    target: filters.target ?? target_id,
  }),
  loader: ({ context, params, deps, preload }) => {
    if (preload) return;
    const { queryClient } = context;
    const { tenantSlug } = params;
    const filters = deps;
    void queryClient.prefetchQuery(instancesQuery(tenantSlug, filters));
    void queryClient.prefetchQuery(tenantProjectsQuery(tenantSlug));
    void queryClient.prefetchQuery(targetsQuery(tenantSlug));
  },
  component: InstancesRoute,
});

function InstancesRoute() {
  const { t } = useTranslation(["nav", "instances"]);
  const { tenantSlug } = Route.useParams();
  const search = Route.useSearch();
  const navigate = useNavigate({ from: Route.fullPath });
  const currentTenant = useCurrentTenant();
  const canViewTemplates = useCan("custom_images.view");
  const creating = Boolean(search.create);

  const handleCreateOpenChange = (open: boolean) => {
    if (open === creating) return;
    if (open) {
      void navigate({ search: { ...search, create: true }, replace: true });
      return;
    }
    const { create: _create, template: _template, ...rest } = search;
    void navigate({ search: rest, replace: true });
  };

  const filters = Route.useLoaderDeps();

  if (creating) {
    return (
      <Suspense fallback={<Skeleton className="h-96 w-full" />}>
        <LazyCreateInstanceWorkspace
          tenant={tenantSlug}
          tenantId={currentTenant?.id ?? tenantSlug}
          initialProject={search.project}
          initialTemplate={search.template}
          onCancel={() => handleCreateOpenChange(false)}
        />
      </Suspense>
    );
  }

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.instances")}
        actions={
          <>
            {canViewTemplates ? (
              <Button
                variant="outline"
                nativeButton={false}
                render={
                  <Link
                    to="/t/$tenantSlug/config/custom-images"
                    params={{ tenantSlug }}
                    search={search.project ? { project: search.project } : {}}
                  />
                }
              >
                <TemplateIcon data-icon="inline-start" />
                {t("instances:create.browseTemplates")}
              </Button>
            ) : null}
            <Button onClick={() => handleCreateOpenChange(true)}>
              <PlusIcon data-icon="inline-start" />
              {t("instances:create.button")}
            </Button>
          </>
        }
      />
      <InstancesTable
        tenant={tenantSlug}
        filters={filters}
        onFiltersChange={(patch) =>
          void navigate({
            search: (prev) => ({
              ...prev,
              target: prev.target ?? prev.target_id,
              target_id: undefined,
              ...patch,
            }),
            replace: true,
          })
        }
        onCreateInstance={() => handleCreateOpenChange(true)}
        emptyCreateVariant="outline"
      />
    </div>
  );
}
