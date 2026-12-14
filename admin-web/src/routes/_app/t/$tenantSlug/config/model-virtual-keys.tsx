import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { requireCan } from "~/features/access/guard";
import { TenantModelKeysPage } from "~/features/model-keys/components/TenantModelKeysPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/model-virtual-keys")({
  validateSearch: z.object({
    project: z.string().optional(),
    user: z.string().optional(),
    cursor: z.string().optional(),
  }),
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
