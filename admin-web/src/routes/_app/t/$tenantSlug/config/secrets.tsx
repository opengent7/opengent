import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { SecretsPage } from "~/features/config/components/SecretsPage";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/secrets")({
  beforeLoad: requireCan("config.view"),
  component: SecretsRoute,
});

function SecretsRoute() {
  return <SecretsPage tenant={Route.useParams().tenantSlug} />;
}
