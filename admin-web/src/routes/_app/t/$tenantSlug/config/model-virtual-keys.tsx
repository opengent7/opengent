import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { TenantModelKeysPage } from "~/features/model-keys/components/TenantModelKeysPage";
import { defineSearchSchema, parseOptionalString } from "~/lib/searchParams";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-virtual-keys")({
  validateSearch: defineSearchSchema((raw) => ({
    project: parseOptionalString(raw.project),
    user: parseOptionalString(raw.user),
    cursor: parseOptionalString(raw.cursor),
  })),
  beforeLoad: requireCan("model_gateway.manage"),
  component: ModelVirtualKeysRoute,
});

function ModelVirtualKeysRoute() {
  const { project, user, cursor } = Route.useSearch();
  return (
    <TenantModelKeysPage
      tenant={Route.useParams().tenantSlug}
      projectId={project}
      userId={user}
      cursor={cursor}
    />
  );
}
