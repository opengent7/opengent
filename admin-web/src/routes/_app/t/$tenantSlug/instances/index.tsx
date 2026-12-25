import { createFileRoute, useNavigate } from "@tanstack/react-router";
import { PlusIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { Button } from "~/components/ui/button";
import { requireCan } from "~/features/access/guard";
import { CreateInstanceDialog } from "~/features/instances/components/CreateInstanceDialog";
import { InstancesTable } from "~/features/instances/components/InstancesTable";
import { instanceSearch } from "~/features/instances/search";
import { useCurrentTenant } from "~/features/shell/context";

export const Route = createFileRoute("/_app/t/$tenantSlug/instances/")({
  validateSearch: instanceSearch,
  beforeLoad: requireCan("instances.view"),
  component: InstancesRoute,
});

function InstancesRoute() {
  const { t } = useTranslation(["nav", "instances"]);
  const { tenantSlug } = Route.useParams();
  const search = Route.useSearch();
  const navigate = useNavigate({ from: Route.fullPath });
  const currentTenant = useCurrentTenant();
  const creating = Boolean(search.create);

  const handleCreateOpenChange = (open: boolean) => {
    if (open === creating) return;
    if (open) {
      void navigate({ search: { ...search, create: true }, replace: true });
      return;
    }
    const { create: _create, ...rest } = search;
    void navigate({ search: rest, replace: true });
  };

  const filters = {
    ...search,
    target: search.target ?? search.target_id,
    target_id: undefined,
  };

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.instances")}
        actions={
          <Button onClick={() => handleCreateOpenChange(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("instances:create.button")}
          </Button>
        }
      />
      <InstancesTable
        tenant={tenantSlug}
        filters={filters}
        onFiltersChange={(f) =>
          void navigate({ search: { ...f, target_id: undefined }, replace: true })
        }
        onCreateInstance={() => handleCreateOpenChange(true)}
      />
      <CreateInstanceDialog
        tenant={tenantSlug}
        tenantId={currentTenant?.id ?? tenantSlug}
        open={creating}
        onOpenChange={handleCreateOpenChange}
      />
    </div>
  );
}
