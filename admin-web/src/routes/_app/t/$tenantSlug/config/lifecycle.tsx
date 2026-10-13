import { createFileRoute } from "@tanstack/react-router";

import { SectionPlaceholder } from "~/components/SectionPlaceholder";
import { requireCan } from "~/features/access/guard";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/lifecycle")({
  beforeLoad: requireCan("config.view"),
  component: () => <SectionPlaceholder navKey="lifecycle" />,
});
