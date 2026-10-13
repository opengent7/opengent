import { createFileRoute, useNavigate } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { requireCan } from "~/features/access/guard";
import { InstancesTable } from "~/features/instances/components/InstancesTable";
import { instanceSearch } from "~/features/instances/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/instances/")({
  validateSearch: instanceSearch,
  beforeLoad: requireCan("instances.view"),
  component: InstancesRoute,
});

function InstancesRoute() {
  const { t } = useTranslation("nav");
  const { tenantSlug } = Route.useParams();
  const search = Route.useSearch();
  const navigate = useNavigate({ from: Route.fullPath });
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("items.instances")} description={t("descriptions.instances")} />
      <InstancesTable
        tenant={tenantSlug}
        filters={search}
        onFiltersChange={(f) => void navigate({ search: f, replace: true })}
      />
    </div>
  );
}
